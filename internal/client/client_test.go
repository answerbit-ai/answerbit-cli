package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
)

func TestClientRouteAndCredentialIsolation(t *testing.T) {
	c, err := New(Options{
		BaseURL: "https://answerbit.qq.com",
		APIKey:  "sk-unit-test-key",
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.newRequest(context.Background(), http.MethodPost, "/mcp", nil, "", nil); err == nil {
		t.Fatal("expected OpenAPI client to refuse /mcp route")
	}
	req, err := c.newRequest(context.Background(), http.MethodGet, "/api/v1/workspace", nil, "application/json", nil)
	if err != nil {
		t.Fatalf("newRequest /api/v1/workspace: %v", err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer sk-unit-test-key" {
		t.Fatalf("unexpected Authorization header: %q", got)
	}
	if got := req.Header.Get("X-API-Key"); got != "" {
		t.Fatalf("client must not send mixed X-API-Key header, got %q", got)
	}
}

func TestCreateAgentRunIdempotentRetry(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if r.Header.Get("Idempotency-Key") != "idem_1" {
			t.Errorf("expected Idempotency-Key idem_1, got %q", r.Header.Get("Idempotency-Key"))
		}
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("expected Accept application/json, got %q", r.Header.Get("Accept"))
		}
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"HTTP_SERVICE_UNAVAILABLE","message":"busy"},"meta":{"request_id":"req_1"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(AgentRunResponse{
			Data: AgentRun{
				RunID:          "run_1",
				ConversationID: "55",
				BrandID:        "10",
				Status:         RunStatusRunning,
			},
		})
	}))
	defer srv.Close()

	c, err := New(Options{
		BaseURL:    srv.URL,
		APIKey:     "sk-retry-key",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	resp, err := c.CreateAgentRun(context.Background(), CreateAgentRunRequest{
		ThreadID:       "thr_1",
		RunID:          "run_1",
		ForwardedProps: AgentForwardedProps{BrandID: "10"},
		Messages:       []AgentMessage{{ID: "m1", Role: "user", Content: "ping"}},
	}, "idem_1")
	if err != nil {
		t.Fatalf("CreateAgentRun failed after retry: %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts.Load())
	}
	if resp.Data.RunID != "run_1" {
		t.Fatalf("unexpected run response: %+v", resp.Data)
	}
}

func TestFollowAgentRunResumesWithLastEventID(t *testing.T) {
	var streamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := streamCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if call == 1 {
			if r.Header.Get("Last-Event-ID") != "" {
				t.Errorf("first call should not send Last-Event-ID, got %q", r.Header.Get("Last-Event-ID"))
			}
			_, _ = w.Write([]byte(
				"id: 1\ndata: {\"type\":\"RUN_STARTED\",\"threadId\":\"thr_1\",\"runId\":\"run_1\"}\n\n" +
					"id: 2\ndata: {\"type\":\"TEXT_MESSAGE_CONTENT\",\"messageId\":\"m1\",\"delta\":\"Part 1 \"}\n\n",
			))
			return
		}
		if got := r.Header.Get("Last-Event-ID"); got != "2" {
			t.Errorf("resume call expected Last-Event-ID=2, got %q", got)
		}
		_, _ = w.Write([]byte(
			"id: 3\ndata: {\"type\":\"TEXT_MESSAGE_CONTENT\",\"messageId\":\"m1\",\"delta\":\"Part 2\"}\n\n" +
				"id: 4\ndata: {\"type\":\"RUN_FINISHED\",\"threadId\":\"thr_1\",\"runId\":\"run_1\",\"outcome\":\"success\"}\n\n",
		))
	}))
	defer srv.Close()

	c, err := New(Options{
		BaseURL:      srv.URL,
		APIKey:       "sk-stream-key",
		HTTPClient:   srv.Client(),
		StreamClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	acc := agui.NewAccumulator()
	var reconnects int
	cursor, terminal, err := c.FollowAgentRun(context.Background(), "run_1", FollowOptions{
		BaseBackoff: 5 * time.Millisecond,
		OnFrame: func(frame agui.Frame) error {
			acc.Apply(frame)
			return nil
		},
		OnReconnect: func(_ int, _ int64, _ time.Duration) {
			reconnects++
		},
	})
	if err != nil {
		t.Fatalf("FollowAgentRun failed: %v", err)
	}
	if !terminal || cursor != 4 || reconnects != 1 {
		t.Fatalf("unexpected resume state: terminal=%v cursor=%d reconnects=%d", terminal, cursor, reconnects)
	}
	if got := acc.Answer(); got != "Part 1 Part 2" {
		t.Fatalf("expected combined answer without duplicates, got %q", got)
	}
}

func TestErrorCodeMapping(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		code     string
		wantExit int
	}{
		{name: "unauthorized", status: http.StatusUnauthorized, code: ErrCodeKeyRequired, wantExit: exitcode.Auth},
		{name: "revoked", status: http.StatusForbidden, code: ErrCodeAccessRevoked, wantExit: exitcode.Auth},
		{name: "credits", status: http.StatusPaymentRequired, code: ErrCodeInsufficientCredits, wantExit: exitcode.InsufficientCredits},
		{name: "timeout", status: http.StatusGatewayTimeout, code: ErrCodeAgentRunTimeout, wantExit: exitcode.Canceled},
		{name: "bad_request", status: http.StatusBadRequest, code: ErrCodeHTTPBadRequest, wantExit: exitcode.Usage},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mapped := MapError(&APIError{StatusCode: tc.status, Code: tc.code, Message: "fail"})
			if got := exitcode.FromError(mapped); got != tc.wantExit {
				t.Fatalf("expected exit %d, got %d", tc.wantExit, got)
			}
		})
	}
}

func TestFollowAgentRunDoesNotRetryDecodeError(t *testing.T) {
	var streamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		streamCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("id: 1\ndata: {not-valid-json}\n\n"))
	}))
	defer srv.Close()

	c, err := New(Options{
		BaseURL:      srv.URL,
		APIKey:       "sk-decode-key",
		HTTPClient:   srv.Client(),
		StreamClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	var reconnects int
	_, terminal, err := c.FollowAgentRun(context.Background(), "run_1", FollowOptions{
		BaseBackoff: time.Millisecond,
		OnReconnect: func(_ int, _ int64, _ time.Duration) {
			reconnects++
		},
	})
	if err == nil || terminal {
		t.Fatalf("expected decode error without terminal state, got terminal=%v err=%v", terminal, err)
	}
	if streamCalls.Load() != 1 || reconnects != 0 {
		t.Fatalf("decode error must not trigger retries: calls=%d reconnects=%d", streamCalls.Load(), reconnects)
	}
}

func TestClientBlocksCrossOriginRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("credential leaked across origin redirect")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/api/v1/workspace", http.StatusFound)
	}))
	defer srv.Close()

	c, err := New(Options{
		BaseURL: srv.URL,
		APIKey:  "sk-secret-do-not-leak",
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if _, err := c.GetWorkspace(context.Background()); err == nil {
		t.Fatal("expected cross-origin redirect to be refused")
	}
}

func TestCreateAgentRunRetriesRateLimitWithRetryAfter(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"HTTP_TOO_MANY_REQUESTS","message":"slow down"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(AgentRunResponse{
			Data: AgentRun{RunID: "run_rl", BrandID: "1", Status: RunStatusRunning},
		})
	}))
	defer srv.Close()

	c, err := New(Options{
		BaseURL:    srv.URL,
		APIKey:     "sk-rl-key",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	resp, err := c.CreateAgentRun(context.Background(), CreateAgentRunRequest{
		ThreadID:       "thr_rl",
		RunID:          "run_rl",
		ForwardedProps: AgentForwardedProps{BrandID: "1"},
		Messages:       []AgentMessage{{ID: "m1", Role: "user", Content: "ping"}},
	}, "idem_rl")
	if err != nil {
		t.Fatalf("expected retry after 429 to succeed: %v", err)
	}
	if attempts.Load() != 2 || resp.Data.RunID != "run_rl" {
		t.Fatalf("unexpected retry outcome: attempts=%d run=%+v", attempts.Load(), resp.Data)
	}
}
