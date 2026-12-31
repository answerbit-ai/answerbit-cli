package agentrunner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/localagent"
)

func TestPathLockerSerializesSameDirAndCancelsWaiter(t *testing.T) {
	locker := newPathLocker()
	dir := t.TempDir()

	unlock1, err := locker.Lock(context.Background(), dir)
	if err != nil {
		t.Fatalf("first lock failed: %v", err)
	}

	waitCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := locker.Lock(waitCtx, dir); err == nil {
		t.Fatal("expected second lock on same dir to time out")
	}

	unlock1()
	unlock2, err := locker.Lock(context.Background(), dir)
	if err != nil {
		t.Fatalf("lock after release failed: %v", err)
	}
	unlock2()
}

func TestActiveTaskTrackerRecoverOrphans(t *testing.T) {
	var completedCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/runner/v1/tasks/1001/complete" {
			completedCount.Add(1)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	defer srv.Close()

	api, err := client.New(client.Options{
		BaseURL:           srv.URL,
		APIKey:            "artk_test",
		AllowedPathPrefix: "/runner/v1",
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	cfgDir := t.TempDir()
	tracker1 := newActiveTaskTracker(cfgDir)
	tracker1.Track("1001", "tok-abc", "r-1")

	tracker2 := newActiveTaskTracker(cfgDir)
	tracker2.RecoverOrphans(context.Background(), api, newReportQueue(cfgDir), func(string, ...any) {})
	if completedCount.Load() != 1 {
		t.Fatalf("expected 1 orphan recovery call, got %d", completedCount.Load())
	}
}

func TestReadGitBranchAndMCPInjection(t *testing.T) {
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/feat/demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readGitBranch(dir); got != "feat/demo" {
		t.Fatalf("expected feat/demo, got %q", got)
	}

	inj := prepareMCPInjection(localagent.ProviderClaude, "https://answerbit.qq.com", "sk-secret")
	if inj.configPath == "" {
		t.Fatal("expected temp mcp config path for claude")
	}
	raw, err := os.ReadFile(inj.configPath)
	if err != nil {
		t.Fatalf("read temp mcp config: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal temp mcp config: %v", err)
	}
	inj.cleanup()
	if _, err := os.Stat(inj.configPath); !os.IsNotExist(err) {
		t.Fatal("expected cleanup to remove temp mcp config file")
	}

	codexInj := prepareMCPInjection(localagent.ProviderCodex, "https://answerbit.qq.com/", "sk-secret")
	if codexInj.serverURL != "https://answerbit.qq.com/mcp" || codexInj.bearerToken != "sk-secret" {
		t.Fatalf("unexpected codex mcp injection: %+v", codexInj)
	}
}

func TestAwakeGuardAcquireRelease(t *testing.T) {
	guard := newAwakeGuard()
	r1 := guard.Acquire()
	r2 := guard.Acquire()
	r1()
	r2()
	// Idempotent double-release must not panic.
	r2()
}
