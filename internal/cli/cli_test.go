package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
)

type testHarness struct {
	configDir string
	server    *httptest.Server
}

func (h *testHarness) exec(ctx context.Context, stdin string, args ...string) (string, string, error) {
	var outBuf, errBuf bytes.Buffer
	f := &Factory{
		IO: output.IOStreams{
			In:       strings.NewReader(stdin),
			Out:      &outBuf,
			ErrOut:   &errBuf,
			IsInTTY:  false,
			IsOutTTY: false,
			IsErrTTY: false,
		},
		ConfigDir:    h.configDir,
		HTTPClient:   h.server.Client(),
		StreamClient: h.server.Client(),
	}
	cmd := NewRootCommand(f)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(ctx)
	return outBuf.String(), errBuf.String(), err
}

func TestAuthWorkspaceAndCreditsFlow(t *testing.T) {
	t.Setenv(config.EnvAPIKey, "")
	t.Setenv(config.EnvBaseURL, "")
	t.Setenv(config.EnvProfile, "")
	t.Setenv(config.EnvBrandID, "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-live-secret-9876543210" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"OPENAPI_KEY_REQUIRED","message":"unauthorized"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/workspace":
			_ = json.NewEncoder(w).Encode(client.WorkspaceResponse{
				Data: client.WorkspaceData{
					Workspace: client.Workspace{ID: "ws_1", Name: "Acme Geo"},
					Brands: []client.WorkspaceBrand{
						{ID: "brand_1", Name: "Acme", MonitorModels: []string{"chatgpt", "gemini"}},
					},
				},
			})
		case "/api/v1/workspace/credits":
			avail := int64(500)
			limit := int64(1000)
			_ = json.NewEncoder(w).Encode(client.WorkspaceCreditsResponse{
				Data: client.WorkspaceCreditsData{
					WorkspaceID: "ws_1",
					WorkspaceCredits: &client.WorkspaceCredit{
						Available: 2500,
						Frozen:    10,
						CurrentPeriod: client.WorkspaceCurrentCreditState{
							StartsAt: time.Now().UTC(),
							EndsAt:   time.Now().UTC().Add(24 * time.Hour),
							Granted:  3000,
							Used:     490,
						},
					},
					Brands: []client.BrandCredit{
						{BrandID: "brand_1", Mode: "limited", Available: &avail, Limit: &limit, Used: 500},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	h := &testHarness{configDir: t.TempDir(), server: srv}

	// Login via stdin avoids shell history and auto-selects the single accessible brand.
	stdout, _, err := h.exec(context.Background(), "sk-live-secret-9876543210\n",
		"auth", "login", "--base-url", srv.URL, "--api-key-stdin")
	if err != nil {
		t.Fatalf("auth login failed: %v", err)
	}
	if strings.Contains(stdout, "sk-live-secret-9876543210") {
		t.Fatalf("auth login leaked raw API key in stdout: %s", stdout)
	}
	if !strings.Contains(stdout, "Default brand:") || !strings.Contains(stdout, "brand_1") {
		t.Fatalf("expected auto-selected default brand, got: %s", stdout)
	}

	// Status masks the secret.
	statusOut, _, err := h.exec(context.Background(), "", "auth", "status", "--json")
	if err != nil {
		t.Fatalf("auth status failed: %v", err)
	}
	if strings.Contains(statusOut, "sk-live-secret-9876543210") {
		t.Fatalf("auth status leaked raw API key: %s", statusOut)
	}

	// Workspace and credits commands succeed cleanly.
	wsOut, _, err := h.exec(context.Background(), "", "workspace")
	if err != nil || !strings.Contains(wsOut, "brand_1") {
		t.Fatalf("workspace failed: err=%v out=%s", err, wsOut)
	}
	credOut, _, err := h.exec(context.Background(), "", "credits")
	if err != nil || !strings.Contains(credOut, "available=2500") {
		t.Fatalf("credits failed: err=%v out=%s", err, credOut)
	}

	// Logout clears saved credentials.
	if _, _, err := h.exec(context.Background(), "", "auth", "logout"); err != nil {
		t.Fatalf("auth logout failed: %v", err)
	}
	if _, _, err := h.exec(context.Background(), "", "workspace"); exitcode.FromError(err) != exitcode.Auth {
		t.Fatalf("expected auth exit code after logout, got %v", err)
	}
}

func TestRunMultiTurnContinuationAndReceipt(t *testing.T) {
	t.Setenv(config.EnvAPIKey, "sk-run-test-key-123456")
	t.Setenv(config.EnvProfile, "default")
	t.Setenv(config.EnvBrandID, "")

	var (
		mu       sync.Mutex
		requests []client.CreateAgentRunRequest
	)
	credits := int64(18)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs":
			var req client.CreateAgentRunRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			requests = append(requests, req)
			turn := len(requests)
			mu.Unlock()

			// On second turn, verify the CLI sent the exact [user, assistant, user] prefix.
			if turn == 2 {
				if len(req.Messages) != 3 ||
					req.Messages[0].Role != "user" ||
					req.Messages[1].Role != "assistant" ||
					req.Messages[1].Content != "Visibility is up 12%." ||
					req.Messages[2].Role != "user" ||
					req.Messages[2].Content != "Break down by model" {
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"error":{"code":"HTTP_CONFLICT","message":"history prefix mismatch"}}`))
					return
				}
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:          req.RunID,
					ConversationID: "conv_77",
					ThreadID:       &req.ThreadID,
					BrandID:        req.ForwardedProps.BrandID,
					Status:         client.RunStatusRunning,
				},
			})

		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			runID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/agent/runs/"), "/events")
			w.Header().Set("Content-Type", "text/event-stream")
			answer := "Visibility is up 12%."
			mu.Lock()
			if len(requests) == 2 {
				answer = "ChatGPT leads at 64%."
			}
			mu.Unlock()
			_, _ = w.Write([]byte(
				"id: 1\ndata: {\"type\":\"RUN_STARTED\",\"runId\":\"" + runID + "\"}\n\n" +
					"id: 2\ndata: {\"type\":\"TOOL_CALL_START\",\"toolCallId\":\"tc1\",\"toolCallName\":\"get_brand_overview\"}\n\n" +
					"id: 3\ndata: {\"type\":\"TEXT_MESSAGE_CONTENT\",\"messageId\":\"m1\",\"delta\":\"" + answer + "\"}\n\n" +
					"id: 4\ndata: {\"type\":\"RUN_FINISHED\",\"runId\":\"" + runID + "\",\"outcome\":\"success\"}\n\n",
			))

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/agent/runs/"):
			runID := strings.TrimPrefix(r.URL.Path, "/api/v1/agent/runs/")
			mu.Lock()
			turn := len(requests)
			lastReq := requests[turn-1]
			mu.Unlock()
			answer := "Visibility is up 12%."
			if turn == 2 {
				answer = "ChatGPT leads at 64%."
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:            runID,
					ConversationID:   "conv_77",
					ThreadID:         &lastReq.ThreadID,
					BrandID:          lastReq.ForwardedProps.BrandID,
					Status:           client.RunStatusCompleted,
					Answer:           &answer,
					ConfirmedCredits: &credits,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	h := &testHarness{configDir: t.TempDir(), server: srv}
	receiptPath := filepath.Join(t.TempDir(), "turn1.json")

	// Turn 1 with --json and --save-receipt.
	out1, errOut1, err := h.exec(context.Background(), "",
		"run", "How is visibility?", "--brand", "99", "--base-url", srv.URL,
		"--json", "--save-receipt", receiptPath)
	if err != nil {
		t.Fatalf("turn 1 failed: %v (stderr=%s)", err, errOut1)
	}
	if !strings.Contains(errOut1, "get_brand_overview") {
		t.Fatalf("expected tool progress on stderr, got: %s", errOut1)
	}

	var rec1 state.RunReceipt
	if err := json.Unmarshal([]byte(out1), &rec1); err != nil {
		t.Fatalf("decode turn 1 json stdout: %v (stdout=%s)", err, out1)
	}
	if rec1.Answer != "Visibility is up 12%." || rec1.ConfirmedCredits == nil || *rec1.ConfirmedCredits != 18 {
		t.Fatalf("unexpected turn 1 receipt: %+v", rec1)
	}
	if _, err := os.Stat(receiptPath); err != nil {
		t.Fatalf("expected explicit receipt file: %v", err)
	}

	// Turn 2 continues the same thread without repeating --brand.
	out2, _, err := h.exec(context.Background(), "",
		"run", "Break down by model", "--thread", rec1.ThreadID, "--base-url", srv.URL)
	if err != nil {
		t.Fatalf("turn 2 continuation failed: %v", err)
	}
	if strings.TrimSpace(out2) != "ChatGPT leads at 64%." {
		t.Fatalf("expected clean stdout answer, got %q", out2)
	}
}

func TestRunCancelsServerOnSignal(t *testing.T) {
	t.Setenv(config.EnvAPIKey, "sk-cancel-test-key-123456")

	var canceled atomicBool
	streamReady := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs":
			var req client.CreateAgentRunRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:   req.RunID,
					BrandID: req.ForwardedProps.BrandID,
					Status:  client.RunStatusRunning,
				},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("id: 1\ndata: {\"type\":\"RUN_STARTED\",\"runId\":\"r1\"}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			close(streamReady)
			<-r.Context().Done()
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			canceled.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:  "r1",
					Status: client.RunStatusCancelled,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	h := &testHarness{configDir: t.TempDir(), server: srv}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-streamReady
		cancel()
	}()

	_, _, err := h.exec(ctx, "", "run", "Long analysis", "--brand", "99", "--run-id", "r1", "--base-url", srv.URL)
	if exitcode.FromError(err) != exitcode.Canceled {
		t.Fatalf("expected canceled exit code (4), got %d (err=%v)", exitcode.FromError(err), err)
	}
	if !canceled.Load() {
		t.Fatal("expected CLI to call POST /api/v1/agent/runs/{id}/cancel on interrupt")
	}
}

func TestRunAccessRevokedAndInsufficientCreditsExitCodes(t *testing.T) {
	t.Setenv(config.EnvAPIKey, "sk-err-test-key-123456")

	for _, tc := range []struct {
		name     string
		errCode  string
		wantExit int
	}{
		{name: "access_revoked", errCode: client.ErrCodeAccessRevoked, wantExit: exitcode.Auth},
		{name: "insufficient_credits", errCode: client.ErrCodeInsufficientCredits, wantExit: exitcode.InsufficientCredits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs":
					var req client.CreateAgentRunRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusAccepted)
					_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
						Data: client.AgentRun{RunID: req.RunID, BrandID: "1", Status: client.RunStatusRunning},
					})
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte(
						"id: 1\ndata: {\"type\":\"RUN_ERROR\",\"runId\":\"r1\",\"code\":\"" + tc.errCode + "\",\"message\":\"stopped\"}\n\n",
					))
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/agent/runs/"):
					code := tc.errCode
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
						Data: client.AgentRun{RunID: "r1", BrandID: "1", Status: client.RunStatusFailed, ErrorCode: &code},
					})
				}
			}))
			defer srv.Close()

			h := &testHarness{configDir: t.TempDir(), server: srv}
			_, _, err := h.exec(context.Background(), "", "run", "Test", "--brand", "1", "--run-id", "r1", "--base-url", srv.URL)
			if got := exitcode.FromError(err); got != tc.wantExit {
				t.Fatalf("expected exit %d, got %d (err=%v)", tc.wantExit, got, err)
			}
		})
	}
}

func TestAsyncRunAndRunsWaitAndEvents(t *testing.T) {
	t.Setenv(config.EnvAPIKey, "sk-async-test-key-123456")

	var statusCalls int
	var mu sync.Mutex
	answer := "Async finished."

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs":
			var req client.CreateAgentRunRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{RunID: req.RunID, BrandID: "1", Status: client.RunStatusRunning},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(
				"id: 1\ndata: {\"type\":\"RUN_STARTED\",\"runId\":\"run_async\"}\n\n" +
					"id: 2\ndata: {\"type\":\"TEXT_MESSAGE_CONTENT\",\"messageId\":\"m1\",\"delta\":\"Async finished.\"}\n\n" +
					"id: 3\ndata: {\"type\":\"RUN_FINISHED\",\"runId\":\"run_async\",\"outcome\":\"success\"}\n\n",
			))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/agent/runs/run_async":
			mu.Lock()
			statusCalls++
			call := statusCalls
			mu.Unlock()
			status := client.RunStatusRunning
			var ans *string
			if call >= 2 {
				status = client.RunStatusCompleted
				ans = &answer
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{RunID: "run_async", BrandID: "1", Status: status, Answer: ans},
			})
		}
	}))
	defer srv.Close()

	h := &testHarness{configDir: t.TempDir(), server: srv}
	asyncOut, _, err := h.exec(context.Background(), "",
		"run", "Async task", "--brand", "1", "--run-id", "run_async", "--async", "--json", "--base-url", srv.URL)
	if err != nil {
		t.Fatalf("async run failed: %v", err)
	}
	var asyncRec state.RunReceipt
	if err := json.Unmarshal([]byte(asyncOut), &asyncRec); err != nil || asyncRec.Status != client.RunStatusRunning {
		t.Fatalf("unexpected async receipt: err=%v out=%s", err, asyncOut)
	}
	if strings.Contains(asyncOut, "finished_at") {
		t.Fatalf("async receipt should omit finished_at while running: %s", asyncOut)
	}

	waitOut, _, err := h.exec(context.Background(), "", "runs", "wait", "run_async", "--base-url", srv.URL)
	if err != nil || strings.TrimSpace(waitOut) != "Async finished." {
		t.Fatalf("runs wait failed: err=%v out=%q", err, waitOut)
	}

	eventsOut, _, err := h.exec(context.Background(), "", "runs", "events", "run_async", "--base-url", srv.URL)
	if err != nil || !strings.Contains(eventsOut, `"RUN_FINISHED"`) {
		t.Fatalf("runs events failed: err=%v out=%s", err, eventsOut)
	}

	listOut, _, err := h.exec(context.Background(), "", "runs", "list", "--json")
	if err != nil || !strings.Contains(listOut, "run_async") {
		t.Fatalf("runs list failed: err=%v out=%s", err, listOut)
	}
}

func TestAsyncRunThenWaitThenContinueThread(t *testing.T) {
	t.Setenv(config.EnvAPIKey, "sk-async-thread-key-123456")
	t.Setenv(config.EnvProfile, "default")

	var (
		mu       sync.Mutex
		requests []client.CreateAgentRunRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs":
			var req client.CreateAgentRunRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			requests = append(requests, req)
			turn := len(requests)
			mu.Unlock()
			if turn == 2 {
				if len(req.Messages) != 3 ||
					req.Messages[0].Content != "First async question" ||
					req.Messages[1].Content != "First async answer" ||
					req.Messages[2].Content != "Second question" {
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"error":{"code":"HTTP_CONFLICT","message":"history mismatch"}}`))
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:          req.RunID,
					ThreadID:       &req.ThreadID,
					ConversationID: "conv_async",
					BrandID:        req.ForwardedProps.BrandID,
					Status:         client.RunStatusRunning,
				},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
			mu.Lock()
			turn := len(requests)
			last := requests[turn-1]
			mu.Unlock()
			ans := "First async answer"
			if turn == 2 {
				ans = "Second answer"
			}
			_, _ = w.Write([]byte(
				"id: 1\ndata: {\"type\":\"RUN_STARTED\",\"threadId\":\"" + last.ThreadID + "\",\"runId\":\"" + last.RunID + "\"}\n\n" +
					"id: 2\ndata: {\"type\":\"TEXT_MESSAGE_CONTENT\",\"messageId\":\"m1\",\"delta\":\"" + ans + "\"}\n\n" +
					"id: 3\ndata: {\"type\":\"RUN_FINISHED\",\"threadId\":\"" + last.ThreadID + "\",\"runId\":\"" + last.RunID + "\",\"outcome\":{\"type\":\"success\"}}\n\n",
			))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/agent/runs/"):
			mu.Lock()
			turn := len(requests)
			last := requests[turn-1]
			mu.Unlock()
			ans := "First async answer"
			if turn == 2 {
				ans = "Second answer"
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:          last.RunID,
					ThreadID:       &last.ThreadID,
					ConversationID: "conv_async",
					BrandID:        last.ForwardedProps.BrandID,
					Status:         client.RunStatusCompleted,
					Answer:         &ans,
				},
			})
		}
	}))
	defer srv.Close()

	h := &testHarness{configDir: t.TempDir(), server: srv}
	asyncOut, _, err := h.exec(context.Background(), "",
		"run", "First async question", "--brand", "1", "--async", "--json", "--base-url", srv.URL)
	if err != nil {
		t.Fatalf("async submit failed: %v", err)
	}
	var rec state.RunReceipt
	if err := json.Unmarshal([]byte(asyncOut), &rec); err != nil {
		t.Fatalf("unmarshal async receipt: %v", err)
	}

	waitOut, _, err := h.exec(context.Background(), "", "runs", "wait", rec.RunID, "--base-url", srv.URL)
	if err != nil || strings.TrimSpace(waitOut) != "First async answer" {
		t.Fatalf("runs wait failed: err=%v out=%q", err, waitOut)
	}

	// Turn 2 continues the thread seamlessly because runs wait committed the pending turn.
	turn2Out, _, err := h.exec(context.Background(), "",
		"run", "Second question", "--thread", rec.ThreadID, "--base-url", srv.URL)
	if err != nil || strings.TrimSpace(turn2Out) != "Second answer" {
		t.Fatalf("continuation after async+wait failed: err=%v out=%q", err, turn2Out)
	}

	// Verify threads list & show reflect the saved dialogue.
	tlOut, _, err := h.exec(context.Background(), "", "threads", "list")
	if err != nil || !strings.Contains(tlOut, rec.ThreadID) {
		t.Fatalf("threads list failed: err=%v out=%s", err, tlOut)
	}
	tsOut, _, err := h.exec(context.Background(), "", "threads", "show", rec.ThreadID)
	if err != nil || !strings.Contains(tsOut, "Second answer") {
		t.Fatalf("threads show failed: err=%v out=%s", err, tsOut)
	}
}

func TestContinueOutputFileConfigSwitchAndDoctor(t *testing.T) {
	t.Setenv(config.EnvAPIKey, "")
	t.Setenv(config.EnvBaseURL, "")
	t.Setenv(config.EnvProfile, "")
	t.Setenv(config.EnvBrandID, "")

	var (
		mu       sync.Mutex
		requests []client.CreateAgentRunRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/workspace":
			_ = json.NewEncoder(w).Encode(client.WorkspaceResponse{
				Data: client.WorkspaceData{
					Workspace: client.Workspace{ID: "ws_1", Name: "Demo"},
					Brands: []client.WorkspaceBrand{
						{ID: "b1", Name: "Alpha"},
						{ID: "b2", Name: "Beta"},
					},
				},
			})
		case r.URL.Path == "/api/v1/workspace/credits":
			_ = json.NewEncoder(w).Encode(client.WorkspaceCreditsResponse{
				Data: client.WorkspaceCreditsData{
					WorkspaceID:      "ws_1",
					WorkspaceCredits: &client.WorkspaceCredit{Available: 1200, Frozen: 0},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs":
			var req client.CreateAgentRunRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			requests = append(requests, req)
			turn := len(requests)
			mu.Unlock()
			if turn == 2 && len(req.Messages) != 3 {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:    req.RunID,
					ThreadID: &req.ThreadID,
					BrandID:  req.ForwardedProps.BrandID,
					Status:   client.RunStatusRunning,
				},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
			mu.Lock()
			turn := len(requests)
			last := requests[turn-1]
			mu.Unlock()
			ans := "Turn 1 answer"
			if turn == 2 {
				ans = "Turn 2 continued"
			}
			_, _ = w.Write([]byte(
				"id: 1\ndata: {\"type\":\"RUN_STARTED\",\"threadId\":\"" + last.ThreadID + "\",\"runId\":\"" + last.RunID + "\"}\n\n" +
					"id: 2\ndata: {\"type\":\"TEXT_MESSAGE_CONTENT\",\"messageId\":\"m1\",\"delta\":\"" + ans + "\"}\n\n" +
					"id: 3\ndata: {\"type\":\"RUN_FINISHED\",\"threadId\":\"" + last.ThreadID + "\",\"runId\":\"" + last.RunID + "\",\"outcome\":{\"type\":\"success\"}}\n\n",
			))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/agent/runs/"):
			mu.Lock()
			turn := len(requests)
			last := requests[turn-1]
			mu.Unlock()
			ans := "Turn 1 answer"
			if turn == 2 {
				ans = "Turn 2 continued"
			}
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:    last.RunID,
					ThreadID: &last.ThreadID,
					BrandID:  last.ForwardedProps.BrandID,
					Status:   client.RunStatusCompleted,
					Answer:   &ans,
				},
			})
		}
	}))
	defer srv.Close()

	h := &testHarness{configDir: t.TempDir(), server: srv}

	// Login to two profiles, switch between them, and set default brand via config set-brand.
	if _, _, err := h.exec(context.Background(), "",
		"auth", "login", "--profile", "p1", "--base-url", srv.URL, "--api-key", "sk-profile-one-123456"); err != nil {
		t.Fatalf("login p1: %v", err)
	}
	if _, _, err := h.exec(context.Background(), "",
		"auth", "login", "--profile", "p2", "--base-url", srv.URL, "--api-key", "sk-profile-two-123456"); err != nil {
		t.Fatalf("login p2: %v", err)
	}
	if _, _, err := h.exec(context.Background(), "", "auth", "switch", "p1"); err != nil {
		t.Fatalf("auth switch p1: %v", err)
	}
	if _, _, err := h.exec(context.Background(), "", "config", "set-brand", "b2"); err != nil {
		t.Fatalf("config set-brand: %v", err)
	}

	// Doctor passes with JSON report.
	docOut, _, err := h.exec(context.Background(), "", "doctor", "--json")
	if err != nil || !strings.Contains(docOut, `"ok": true`) {
		t.Fatalf("doctor failed: err=%v out=%s", err, docOut)
	}

	// Turn 1 uses default brand b2 and saves output file via -o.
	outFile := filepath.Join(t.TempDir(), "report.md")
	if _, _, err := h.exec(context.Background(), "", "run", "First question", "-o", outFile); err != nil {
		t.Fatalf("turn 1 with -o failed: %v", err)
	}
	saved, err := os.ReadFile(outFile)
	if err != nil || strings.TrimSpace(string(saved)) != "Turn 1 answer" {
		t.Fatalf("unexpected -o file content: err=%v data=%q", err, string(saved))
	}

	// Turn 2 uses -c (--continue) without specifying --thread or --brand.
	contOut, _, err := h.exec(context.Background(), "", "run", "Follow up", "-c")
	if err != nil || strings.TrimSpace(contOut) != "Turn 2 continued" {
		t.Fatalf("run -c failed: err=%v out=%q", err, contOut)
	}
}

type atomicBool struct {
	mu sync.Mutex
	v  bool
}

func (b *atomicBool) Store(v bool) {
	b.mu.Lock()
	b.v = v
	b.mu.Unlock()
}

func (b *atomicBool) Load() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.v
}
