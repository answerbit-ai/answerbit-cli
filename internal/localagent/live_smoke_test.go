package localagent

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestLiveLocalCLIsSmoke(t *testing.T) {
	if os.Getenv("ANSWERBIT_LIVE_CLI_SMOKE") != "1" {
		t.Skip("set ANSWERBIT_LIVE_CLI_SMOKE=1 to run live smoke tests against installed CLIs")
	}

	probed := Probe(context.Background(), nil)
	if len(probed) == 0 {
		t.Fatal("no local CLIs discovered")
	}

	workDir := t.TempDir()
	for _, cli := range probed {
		cli := cli
		t.Run(cli.Provider, func(t *testing.T) {
			t.Parallel()
			backend, err := NewBackend(cli.Provider, cli.Executable)
			if err != nil {
				t.Fatalf("NewBackend: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()

			sess, err := backend.Execute(
				ctx,
				"Reply with exactly the single word PONG and nothing else. Do not run any tools.",
				ExecOptions{
					Cwd:     workDir,
					Timeout: 90 * time.Second,
				},
			)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			var msgCount int
			for range sess.Messages {
				msgCount++
			}
			res := <-sess.Result
			t.Logf(
				"provider=%s status=%s duration=%dms msgs=%d session=%q output=%q usage=%s err=%q",
				cli.Provider,
				res.Status,
				res.DurationMS,
				msgCount,
				res.SessionID,
				res.Output,
				string(res.Usage),
				res.Error,
			)
			if res.Status != "completed" || res.Output == "" {
				t.Fatalf("live smoke failed for %s: %+v", cli.Provider, res)
			}
		})
	}
}
