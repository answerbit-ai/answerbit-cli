package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
)

func newTestService(t *testing.T, srv *httptest.Server) *Service {
	t.Helper()
	apiClient, err := client.New(client.Options{
		BaseURL:      srv.URL,
		APIKey:       "sk-runner-unit-test-123456",
		HTTPClient:   srv.Client(),
		StreamClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	return &Service{
		Client: apiClient,
		State:  state.NewStore(t.TempDir()),
		Resolved: config.Resolved{
			Profile: "default",
			BaseURL: srv.URL,
			APIKey:  "sk-runner-unit-test-123456",
		},
	}
}

func TestResolveBrandSelectorByIDNameAliasAndAmbiguity(t *testing.T) {
	alias := "Loreal"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/workspace" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.WorkspaceResponse{
			Data: client.WorkspaceData{
				Workspace: client.Workspace{ID: "ws_1", Name: "Demo"},
				Brands: []client.WorkspaceBrand{
					{ID: "2075208852843794432", Name: "巴黎欧莱雅", Alias: &alias},
					{ID: "2117973442023133184", Name: "Chanel Fashion"},
					{ID: "2117988748904894464", Name: "Chanel Jewellery"},
				},
			},
		})
	}))
	defer srv.Close()

	svc := newTestService(t, srv)
	ctx := context.Background()

	// Exact numeric ID bypasses workspace lookup.
	id, err := svc.resolveBrandSelector(ctx, "2075208852843794432")
	if err != nil || id != "2075208852843794432" {
		t.Fatalf("numeric ID resolution failed: id=%q err=%v", id, err)
	}

	// Exact name and alias resolve uniquely.
	id, err = svc.resolveBrandSelector(ctx, "巴黎欧莱雅")
	if err != nil || id != "2075208852843794432" {
		t.Fatalf("exact name resolution failed: id=%q err=%v", id, err)
	}
	id, err = svc.resolveBrandSelector(ctx, "loreal")
	if err != nil || id != "2075208852843794432" {
		t.Fatalf("alias resolution failed: id=%q err=%v", id, err)
	}

	// Unique substring resolves cleanly.
	id, err = svc.resolveBrandSelector(ctx, "Fashion")
	if err != nil || id != "2117973442023133184" {
		t.Fatalf("unique substring resolution failed: id=%q err=%v", id, err)
	}

	// Ambiguous substring returns usage error listing candidates.
	if _, err := svc.resolveBrandSelector(ctx, "Chanel"); exitcode.FromError(err) != exitcode.Usage ||
		!strings.Contains(err.Error(), "Chanel Fashion") {
		t.Fatalf("expected ambiguity usage error for Chanel, got %v", err)
	}

	// Unknown brand name returns usage error.
	if _, err := svc.resolveBrandSelector(ctx, "NonExistentBrand"); exitcode.FromError(err) != exitcode.Usage {
		t.Fatalf("expected usage error for unknown brand, got %v", err)
	}
}

func TestStartReconcilesPendingTurnAndBlocksCrossBrandSwitch(t *testing.T) {
	var (
		mu          sync.Mutex
		createCount int
		lastReq     client.CreateAgentRunRequest
	)
	doneAnswer := "Pending async answer"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/agent/runs/run_prev":
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:          "run_prev",
					ConversationID: "conv_1",
					BrandID:        "1001",
					Status:         client.RunStatusCompleted,
					Answer:         &doneAnswer,
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs":
			var req client.CreateAgentRunRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			createCount++
			lastReq = req
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:          req.RunID,
					ConversationID: "conv_1",
					ThreadID:       &req.ThreadID,
					BrandID:        req.ForwardedProps.BrandID,
					Status:         client.RunStatusRunning,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := newTestService(t, srv)
	ctx := context.Background()

	// Seed a thread with an uncommitted pending async turn.
	seed := &state.ThreadRecord{
		ThreadID: "thr_reconcile",
		Profile:  "default",
		BaseURL:  srv.URL,
		BrandID:  "1001",
		PendingTurn: &state.PendingTurn{
			RunID: "run_prev",
			UserMessage: state.Message{
				ID:      "msg_1",
				Role:    "user",
				Content: "First question",
			},
		},
	}
	if err := svc.State.SaveThread(seed); err != nil {
		t.Fatalf("seed thread: %v", err)
	}

	// Switching brand on an existing thread must be rejected before creating a run.
	if _, err := svc.Start(ctx, StartParams{
		Question: "Cross brand",
		ThreadID: "thr_reconcile",
		BrandID:  "2002",
		Async:    true,
	}); exitcode.FromError(err) != exitcode.Usage {
		t.Fatalf("expected usage error when switching brand on thread, got %v", err)
	}

	// Continuing with the same thread reconciles pending turn and sends [user1, assistant1, user2].
	out, err := svc.Start(ctx, StartParams{
		Question: "Second question",
		ThreadID: "thr_reconcile",
		Async:    true,
	})
	if err != nil {
		t.Fatalf("Start continuation failed: %v", err)
	}
	if out.Receipt.Status != client.RunStatusRunning {
		t.Fatalf("expected running async receipt, got %+v", out.Receipt)
	}

	mu.Lock()
	gotCreateCount := createCount
	gotMsgs := lastReq.Messages
	mu.Unlock()
	if gotCreateCount != 1 || len(gotMsgs) != 3 ||
		gotMsgs[0].Content != "First question" ||
		gotMsgs[1].Content != "Pending async answer" ||
		gotMsgs[2].Content != "Second question" {
		t.Fatalf("unexpected reconciled messages: count=%d msgs=%+v", gotCreateCount, gotMsgs)
	}
}

func TestStartGracefulCancelAndCreateRetryBound(t *testing.T) {
	var (
		createAttempts atomic.Int32
		cancelCalled   atomic.Bool
		streamStarted  = make(chan struct{})
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs":
			attempt := createAttempts.Add(1)
			// Return transient 503 on first attempt to verify single-layer retry works cleanly.
			if attempt == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"code":"HTTP_503","message":"busy"}}`))
				return
			}
			var req client.CreateAgentRunRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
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
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("id: 1\ndata: {\"type\":\"RUN_STARTED\",\"runId\":\"run_cancel_1\"}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			close(streamStarted)
			<-r.Context().Done()
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/runs/run_cancel_1/cancel":
			cancelCalled.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.AgentRunResponse{
				Data: client.AgentRun{
					RunID:  "run_cancel_1",
					Status: client.RunStatusCancelled,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	svc := newTestService(t, srv)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-streamStarted
		cancel()
	}()

	outcome, err := svc.Start(ctx, StartParams{
		Question: "Long running task",
		BrandID:  "1001",
		RunID:    "run_cancel_1",
	})
	if err != nil {
		t.Fatalf("unexpected transport error from Start: %v", err)
	}
	if !cancelCalled.Load() {
		t.Fatal("expected runner to invoke POST /cancel on context cancellation")
	}
	if exitcode.FromError(outcome.Err) != exitcode.Canceled {
		t.Fatalf("expected Canceled exit code, got %v", outcome.Err)
	}
	if createAttempts.Load() != 2 {
		t.Fatalf("expected exactly 2 create attempts (1 transient 503 + 1 success), got %d", createAttempts.Load())
	}
}

func TestCreateAgentRunDoesNotNestRetries(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"HTTP_503","message":"overloaded"}}`))
	}))
	defer srv.Close()

	svc := newTestService(t, srv)
	_, err := svc.Start(context.Background(), StartParams{
		Question:       "Retry bound test",
		BrandID:        "1001",
		IdempotencyKey: "idem_bound_1",
		Async:          true,
	})
	if err == nil {
		t.Fatal("expected error when server always returns 503")
	}
	// Single-layer doHTTPWithRetry allows 1 initial + 2 retries = 3 total attempts (never 3x3=9).
	if got := attempts.Load(); got != 3 {
		t.Fatalf("expected exactly 3 total attempts, got %d", got)
	}
}
