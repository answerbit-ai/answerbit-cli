package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
)

const (
	followMaxRetries    = 5
	initialRetryBackoff = 500 * time.Millisecond
	maxRetryBackoff     = 5 * time.Second
)

// FollowOptions configures resilient SSE event consumption with automatic cursor resume.
type FollowOptions struct {
	AfterCursor int64
	MaxRetries  int
	BaseBackoff time.Duration
	OnFrame     func(agui.Frame) error
	OnReconnect func(attempt int, cursor int64, delay time.Duration)
}

// CreateAgentRun submits a RunAgentInput asynchronously (202 Accepted).
// Transient 429/5xx retries are handled once by doHTTPWithRetry when Idempotency-Key is set.
func (c *Client) CreateAgentRun(
	ctx context.Context,
	req CreateAgentRunRequest,
	idempotencyKey string,
) (*AgentRunResponse, error) {
	if req.ProtocolVersion == "" {
		req.ProtocolVersion = ProtocolVersionAGUI
	}
	headers := map[string]string{}
	if idempotencyKey != "" {
		headers["Idempotency-Key"] = idempotencyKey
	}

	var resp AgentRunResponse
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/agent/runs", req, headers, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetAgentRun queries the canonical status and final result of an agent run.
func (c *Client) GetAgentRun(ctx context.Context, runID string) (*AgentRunResponse, error) {
	path := "/api/v1/agent/runs/" + url.PathEscape(runID)
	var resp AgentRunResponse
	if err := c.doJSON(ctx, http.MethodGet, path, nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// CancelAgentRun requests cancellation for an active agent run.
func (c *Client) CancelAgentRun(ctx context.Context, runID string) (*AgentRunResponse, error) {
	path := "/api/v1/agent/runs/" + url.PathEscape(runID) + "/cancel"
	var resp AgentRunResponse
	if err := c.doJSON(ctx, http.MethodPost, path, nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// StreamAgentRunEvents opens a single SSE subscription from afterCursor (via Last-Event-ID).
func (c *Client) StreamAgentRunEvents(
	ctx context.Context,
	runID string,
	afterCursor int64,
	onFrame func(agui.Frame) error,
) error {
	path := "/api/v1/agent/runs/" + url.PathEscape(runID) + "/events"
	headers := map[string]string{}
	if afterCursor > 0 {
		headers["Last-Event-ID"] = strconv.FormatInt(afterCursor, 10)
	}
	req, err := c.newRequest(ctx, http.MethodGet, path, nil, "text/event-stream", headers)
	if err != nil {
		return err
	}
	resp, err := c.streamClient.Do(req)
	if err != nil {
		return MapError(fmt.Errorf("stream %s: %w", path, err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return MapError(decodeAPIError(resp))
	}
	return agui.ParseSSE(ctx, resp.Body, onFrame)
}

// FollowAgentRun subscribes to a run's AG-UI event stream and resumes automatically via Last-Event-ID.
func (c *Client) FollowAgentRun(ctx context.Context, runID string, opts FollowOptions) (int64, bool, error) {
	maxRetries := opts.MaxRetries
	if maxRetries <= 0 {
		maxRetries = followMaxRetries
	}
	baseBackoff := opts.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = initialRetryBackoff
	}

	cursor := opts.AfterCursor
	terminal := false
	consecutiveFailures := 0

	for {
		progressed := false
		err := c.StreamAgentRunEvents(ctx, runID, cursor, func(frame agui.Frame) error {
			if frame.Cursor > cursor {
				cursor = frame.Cursor
				progressed = true
			}
			if frame.Event.IsTerminal() {
				terminal = true
			}
			if opts.OnFrame != nil {
				return opts.OnFrame(frame)
			}
			return nil
		})
		if terminal {
			return cursor, true, nil
		}
		if ctx.Err() != nil {
			return cursor, false, MapError(ctx.Err())
		}

		// If the cursor is no longer available, check whether the run already reached a terminal state.
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == ErrCodeAgentCursorUnavail {
			if runResp, gerr := c.GetAgentRun(ctx, runID); gerr == nil && runResp.Data.IsTerminal() {
				return cursor, true, nil
			}
			return cursor, false, err
		}
		if err != nil && !isRetryableTransportError(err) {
			return cursor, false, err
		}

		// Stream closed cleanly without a terminal event or hit a transient transport drop.
		if progressed {
			consecutiveFailures = 0
		}
		consecutiveFailures++
		if consecutiveFailures > maxRetries {
			// Fall back to a canonical snapshot check before surfacing the interruption.
			if runResp, gerr := c.GetAgentRun(ctx, runID); gerr == nil && runResp.Data.IsTerminal() {
				return cursor, true, nil
			}
			if err != nil {
				return cursor, false, err
			}
			return cursor, false, fmt.Errorf("agent event stream closed before terminal event (last cursor %d)", cursor)
		}

		delay := retryDelay(err, min(baseBackoff<<(consecutiveFailures-1), maxRetryBackoff))
		if opts.OnReconnect != nil {
			opts.OnReconnect(consecutiveFailures, cursor, delay)
		}
		if serr := sleepWithContext(ctx, delay); serr != nil {
			return cursor, false, MapError(serr)
		}
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
