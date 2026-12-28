//go:build !windows

package localagent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFakeCLI(t *testing.T, name, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatalf("write fake CLI: %v", err)
	}
	return path
}

func TestUnitCheckMinVersion(t *testing.T) {
	if ok, _ := CheckMinVersion(ProviderCodex, "codex-cli 0.177.4"); !ok {
		t.Fatal("expected codex 0.177.4 to pass")
	}
	if ok, min := CheckMinVersion(ProviderCodex, "codex-cli 0.40.0"); ok || min != "0.100.0" {
		t.Fatalf("expected codex 0.40.0 to fail against 0.100.0, got ok=%v min=%q", ok, min)
	}
	if ok, _ := CheckMinVersion(ProviderClaude, "2.1.341 (Claude Code)"); !ok {
		t.Fatal("expected claude 2.1.341 to pass")
	}
	if ok, _ := CheckMinVersion(ProviderAntigravity, "1.6.3"); !ok {
		t.Fatal("expected agy 1.6.3 to pass")
	}
}

func TestUnitStreamJSONBackendClaudeAndCodeBuddy(t *testing.T) {
	fake := writeFakeCLI(t, "fake-claude", `
cat >/dev/null
echo '{"type":"system","session_id":"sess-42"}'
echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"c1","name":"bash","input":{"cmd":"ls"}},{"type":"text","text":"hello world"}]}}'
echo '{"type":"result","result":"hello world","is_error":false,"session_id":"sess-42","usage":{"input_tokens":10,"output_tokens":5}}'
`)
	b, err := NewBackend(ProviderClaude, fake)
	if err != nil {
		t.Fatalf("NewBackend: %v", err)
	}
	sess, err := b.Execute(context.Background(), "say hi", ExecOptions{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var msgs []Message
	for m := range sess.Messages {
		msgs = append(msgs, m)
	}
	res := <-sess.Result
	if res.Status != "completed" || res.Output != "hello world" || res.SessionID != "sess-42" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(msgs) < 3 {
		t.Fatalf("expected >=3 messages, got %d: %+v", len(msgs), msgs)
	}
}

func TestUnitCodexAppServerBackendHandshakeAndTurn(t *testing.T) {
	fake := writeFakeCLI(t, "fake-codex", `
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      echo '{"jsonrpc":"2.0","id":1,"result":{"serverInfo":{"name":"codex"}}}'
      ;;
    *'"method":"thread/start"'*)
      echo '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thr-99"}}}'
      ;;
    *'"method":"turn/start"'*)
      echo '{"jsonrpc":"2.0","id":3,"result":{"turn":{"id":"turn-1"}}}'
      echo '{"jsonrpc":"2.0","id":99,"method":"item/commandExecution/requestApproval","params":{"command":"ls"}}'
      ;;
    *'"decision":"accept"'*)
      echo '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"thr-99","item":{"type":"agentMessage","text":"codex app-server ok"}}}'
      echo '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr-99","turn":{"id":"turn-1","status":"completed","usage":{"input_tokens":20,"output_tokens":8}}}}'
      exit 0
      ;;
  esac
done
`)
	b, err := NewBackend(ProviderCodex, fake)
	if err != nil {
		t.Fatalf("NewBackend: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sess, err := b.Execute(ctx, "check", ExecOptions{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range sess.Messages {
	}
	res := <-sess.Result
	if res.Status != "completed" || res.Output != "codex app-server ok" || res.SessionID != "thr-99" {
		t.Fatalf("unexpected codex app-server result: %+v", res)
	}
}

func TestUnitCodexAppServerReconnectFailFast(t *testing.T) {
	fake := writeFakeCLI(t, "fake-codex-neterr", `
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      echo '{"jsonrpc":"2.0","id":1,"result":{"serverInfo":{"name":"codex"}}}'
      ;;
    *'"method":"thread/start"'*)
      echo '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thr-err"}}}'
      ;;
    *'"method":"turn/start"'*)
      echo '{"jsonrpc":"2.0","id":3,"result":{"turn":{"id":"turn-1"}}}'
      for i in 1 2 3 4 5 6; do
        echo '{"jsonrpc":"2.0","method":"error","params":{"threadId":"thr-err","willRetry":true,"error":{"message":"Reconnecting... waiting for network","additionalDetails":"Connection refused"}}}'
      done
      sleep 30
      ;;
  esac
done
`)
	b, err := NewBackend(ProviderCodex, fake)
	if err != nil {
		t.Fatalf("NewBackend: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sess, err := b.Execute(ctx, "check", ExecOptions{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range sess.Messages {
	}
	res := <-sess.Result
	if res.Status != "failed" || res.ErrorCode != "provider_error" {
		t.Fatalf("expected fail-fast provider_error, got %+v", res)
	}
}

func TestUnitCursorAndAntigravityBackends(t *testing.T) {
	fakeCursor := writeFakeCLI(t, "fake-cursor", `
cat >/dev/null
echo '{"type":"system","session_id":"cur-1"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"cursor ok"}]}}'
echo '{"type":"result","result":"cursor ok","is_error":false,"session_id":"cur-1"}'
`)
	cb, err := NewBackend(ProviderCursor, fakeCursor)
	if err != nil {
		t.Fatalf("NewBackend cursor: %v", err)
	}
	cs, err := cb.Execute(context.Background(), "hello", ExecOptions{})
	if err != nil {
		t.Fatalf("cursor Execute: %v", err)
	}
	for range cs.Messages {
	}
	if res := <-cs.Result; res.Status != "completed" || res.Output != "cursor ok" || res.SessionID != "cur-1" {
		t.Fatalf("unexpected cursor result: %+v", res)
	}

	fakeAgy := writeFakeCLI(t, "fake-agy", `
logfile=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--log-file" ]; then logfile="$2"; shift 2; else shift; fi
done
if [ -n "$logfile" ]; then
  echo "I1228 conversation=11111111-2222-3333-4444-555555555555 sent" > "$logfile"
fi
echo '{"event":"init","conversation_id":"11111111-2222-3333-4444-555555555555"}'
echo '{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"agy stream ok"}}'
echo '{"event":"result","result":{"conversation_id":"11111111-2222-3333-4444-555555555555","status":"SUCCESS","response":"agy stream ok","usage":{"input_tokens":5}}}'
`)
	ab, err := NewBackend(ProviderAntigravity, fakeAgy)
	if err != nil {
		t.Fatalf("NewBackend agy: %v", err)
	}
	as, err := ab.Execute(context.Background(), "hello", ExecOptions{})
	if err != nil {
		t.Fatalf("agy Execute: %v", err)
	}
	for range as.Messages {
	}
	if res := <-as.Result; res.Status != "completed" || res.Output != "agy stream ok" ||
		res.SessionID != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("unexpected agy result: %+v", res)
	}
}
