package agentrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/localagent"
)

func TestUnitAgentRunnerRegisterClaimAndComplete(t *testing.T) {
	binDir := t.TempDir()
	fakeClaude := filepath.Join(binDir, "claude")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "2.1.0 (Claude Code)"
  exit 0
fi
echo '{"type":"system","session_id":"s-1"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"runner ok"}]}}'
echo '{"type":"result","result":"runner ok","is_error":false,"session_id":"s-1"}'
`
	if runtime.GOOS == "windows" {
		fakeClaude = filepath.Join(binDir, "claude.cmd")
		script = "@echo off\r\n" +
			"if \"%1\"==\"--version\" (\r\n" +
			"  echo 2.1.0 ^(Claude Code^)\r\n" +
			"  exit /b 0\r\n" +
			")\r\n" +
			"echo {\"type\":\"system\",\"session_id\":\"s-1\"}\r\n" +
			"echo {\"type\":\"assistant\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":\"runner ok\"}]}}\r\n" +
			"echo {\"type\":\"result\",\"result\":\"runner ok\",\"is_error\":false,\"session_id\":\"s-1\"}\r\n"
	}
	if err := os.WriteFile(fakeClaude, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var (
		mu          sync.Mutex
		claimedOnce bool
		started     bool
		eventsCount int
		completed   *client.CompleteRunnerTaskRequest
		doneCh      = make(chan struct{})
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/runner/v1/register":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"runners": []map[string]any{
						{
							"runner_id": "1001",
							"provider":  localagent.ProviderClaude,
							"status":    "online",
						},
					},
				},
			})
		case "/runner/v1/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		case "/runner/v1/tasks/claim":
			mu.Lock()
			already := claimedOnce
			claimedOnce = true
			mu.Unlock()
			if already {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"task": map[string]any{
						"task_id":   "5001",
						"runner_id": "1001",
						"status":    "claimed",
						"prompt":    "run check",
					},
					"task_token": "art_testtoken",
				},
			})
		case "/runner/v1/tasks/5001/start":
			mu.Lock()
			started = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"started":true}}`))
		case "/runner/v1/tasks/5001/events":
			var body struct {
				Events []client.RunnerTaskEvent `json:"events"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			eventsCount += len(body.Events)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"accepted":true}}`))
		case "/runner/v1/tasks/5001/complete":
			var body client.CompleteRunnerTaskRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			completed = &body
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"completed":true}}`))
			select {
			case <-doneCh:
			default:
				close(doneCh)
			}
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	apiClient, err := client.New(client.Options{
		BaseURL:           srv.URL,
		APIKey:            "artk_test",
		AllowedPathPrefix: "/runner/v1",
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}

	var logBuf bytes.Buffer
	svc, err := New(Options{
		Client:    apiClient,
		ConfigDir: t.TempDir(),
		Providers: []string{localagent.ProviderClaude},
		LogOut:    &logBuf,
	})
	if err != nil {
		t.Fatalf("agentrunner.New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- svc.Run(ctx)
	}()

	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatalf("timed out waiting for runner task completion; logs:\n%s", logBuf.String())
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("agentrunner.Run err = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !started || eventsCount == 0 || completed == nil ||
		completed.Status != "completed" || completed.OutputSummary != "runner ok" {
		t.Fatalf("unexpected runner execution state: started=%v events=%d completed=%+v",
			started, eventsCount, completed)
	}
}
