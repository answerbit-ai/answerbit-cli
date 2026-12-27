// Package client implements the OpenAPI v1 HTTP and AG-UI SSE transport for Answerbit.
package client

import (
	"fmt"
	"strings"
	"time"
)

// ProtocolVersionAGUI is the AG-UI protocol version sent in RunAgentInput.
const ProtocolVersionAGUI = "1.0"

// Canonical AgentRun status values returned by Answerbit OpenAPI v1.
const (
	RunStatusRunning   = "running"
	RunStatusCompleted = "completed"
	RunStatusFailed    = "failed"
	RunStatusCancelled = "cancelled"
)

// Stable OpenAPI v1 machine error codes.
const (
	ErrCodeKeyRequired          = "OPENAPI_KEY_REQUIRED"
	ErrCodeAmbiguousCredentials = "AMBIGUOUS_CREDENTIALS"
	ErrCodeAccessRevoked        = "ACCESS_REVOKED"
	ErrCodeAgentRunActive       = "AGENT_RUN_ACTIVE"
	ErrCodeAgentRunCancelled    = "AGENT_RUN_CANCELLED"
	ErrCodeAgentRunInterrupted  = "AGENT_RUN_INTERRUPTED"
	ErrCodeAgentCursorUnavail   = "AGENT_CURSOR_UNAVAILABLE"
	ErrCodeAgentRunFailed       = "AGENT_RUN_FAILED"
	ErrCodeAgentRunTimeout      = "AGENT_RUN_TIMEOUT"
	ErrCodeInsufficientCredits  = "INSUFFICIENT_CREDITS"
	ErrCodeIdempotencyConflict  = "IDEMPOTENCY_CONFLICT"
	ErrCodeIdempotencyKeyInval  = "IDEMPOTENCY_KEY_INVALID"
	ErrCodeHTTPBadRequest       = "HTTP_BAD_REQUEST"
	ErrCodeHTTPUnauthorized     = "HTTP_UNAUTHORIZED"
	ErrCodeHTTPForbidden        = "HTTP_FORBIDDEN"
	ErrCodeHTTPNotFound         = "HTTP_NOT_FOUND"
)

// ResponseMeta carries tracing metadata returned by OpenAPI v1 responses.
type ResponseMeta struct {
	RequestID string `json:"request_id"`
}

// ErrorDetail is the structured error object in OpenAPI v1 error responses.
type ErrorDetail struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// ErrorResponse is the wire envelope for OpenAPI v1 errors.
type ErrorResponse struct {
	Error ErrorDetail  `json:"error"`
	Meta  ResponseMeta `json:"meta"`
}

// APIError represents an HTTP error response returned by the Answerbit API.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
	RequestID  string
	RetryAfter time.Duration
	Details    map[string]any
}

// Error implements the error interface without leaking credentials.
func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = fmt.Sprintf("HTTP %d", e.StatusCode)
	}
	var meta []string
	if e.Code != "" {
		meta = append(meta, e.Code)
	}
	if e.RetryAfter > 0 {
		meta = append(meta, "retry_after="+e.RetryAfter.Round(time.Second).String())
	}
	if e.RequestID != "" {
		meta = append(meta, "request_id="+e.RequestID)
	}
	if len(meta) > 0 {
		return fmt.Sprintf("%s (%s)", msg, strings.Join(meta, ", "))
	}
	return msg
}

// WorkspaceResponse is the envelope returned by GET /api/v1/workspace.
type WorkspaceResponse struct {
	Data WorkspaceData `json:"data"`
	Meta ResponseMeta  `json:"meta"`
}

// WorkspaceData contains the workspace profile, accessible brands, and optional subscription.
type WorkspaceData struct {
	Workspace    Workspace              `json:"workspace"`
	Brands       []WorkspaceBrand       `json:"brands"`
	Subscription *WorkspaceSubscription `json:"subscription"`
}

// Workspace describes the owning workspace for the API key.
type Workspace struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
	LogoURL     *string `json:"logo_url,omitempty"`
}

// WorkspaceBrand describes a brand accessible to the current API key.
type WorkspaceBrand struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Alias         *string  `json:"alias,omitempty"`
	Description   *string  `json:"description,omitempty"`
	LogoURL       *string  `json:"logo_url,omitempty"`
	MonitorModels []string `json:"monitor_models"`
	Websites      []string `json:"websites"`
}

// WorkspaceSubscription summarizes the workspace plan when workspace-level read is granted.
type WorkspaceSubscription struct {
	Plan      string    `json:"plan"`
	Status    string    `json:"status"`
	ExpiresAt time.Time `json:"expires_at"`
}

// WorkspaceCreditsResponse is the envelope returned by GET /api/v1/workspace/credits.
type WorkspaceCreditsResponse struct {
	Data WorkspaceCreditsData `json:"data"`
	Meta ResponseMeta         `json:"meta"`
}

// WorkspaceCreditsData holds workspace-level and brand-level credit balances.
type WorkspaceCreditsData struct {
	WorkspaceID      string           `json:"workspace_id"`
	WorkspaceCredits *WorkspaceCredit `json:"workspace_credits"`
	Brands           []BrandCredit    `json:"brands"`
}

// WorkspaceCredit represents the workspace credit pool balance.
type WorkspaceCredit struct {
	Available     int64                       `json:"available"`
	Frozen        int64                       `json:"frozen"`
	CurrentPeriod WorkspaceCurrentCreditState `json:"current_period"`
	NextExpiring  *NextExpiringCredit         `json:"next_expiring"`
}

// WorkspaceCurrentCreditState tracks grants and usage in the active billing period.
type WorkspaceCurrentCreditState struct {
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
	Granted  int64     `json:"granted"`
	Used     int64     `json:"used"`
}

// NextExpiringCredit reports the nearest expiring credit batch.
type NextExpiringCredit struct {
	Amount    int64     `json:"amount"`
	ExpiresAt time.Time `json:"expires_at"`
}

// CreditPeriod defines the start and end timestamps of a brand credit quota period.
type CreditPeriod struct {
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

// BrandCredit represents per-brand credit quota and consumption.
type BrandCredit struct {
	BrandID       string       `json:"brand_id"`
	Mode          string       `json:"mode"`
	Limit         *int64       `json:"limit"`
	Used          int64        `json:"used"`
	Frozen        int64        `json:"frozen"`
	Available     *int64       `json:"available"`
	CurrentPeriod CreditPeriod `json:"current_period"`
}

// AgentMessage represents a single dialogue entry in RunAgentInput.messages.
type AgentMessage struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Content string `json:"content"`
}

// AgentForwardedProps carries Answerbit-specific routing properties in RunAgentInput.
type AgentForwardedProps struct {
	BrandID string `json:"brand_id"`
}

// CreateAgentRunRequest matches OpenAPI v1 CreateAgentRunRequestV1 (AG-UI RunAgentInput).
type CreateAgentRunRequest struct {
	ThreadID        string              `json:"threadId"`
	RunID           string              `json:"runId"`
	ProtocolVersion string              `json:"protocolVersion,omitempty"`
	ForwardedProps  AgentForwardedProps `json:"forwardedProps"`
	Messages        []AgentMessage      `json:"messages"`
}

// AgentRunResponse is the envelope returned by agent run REST endpoints.
type AgentRunResponse struct {
	Data AgentRun     `json:"data"`
	Meta ResponseMeta `json:"meta"`
}

// AgentRun represents the canonical public state of an Agent API run.
type AgentRun struct {
	RunID            string  `json:"run_id"`
	ConversationID   string  `json:"conversation_id"`
	ThreadID         *string `json:"thread_id,omitempty"`
	BrandID          string  `json:"brand_id"`
	Status           string  `json:"status"`
	Answer           *string `json:"answer,omitempty"`
	ErrorCode        *string `json:"error_code,omitempty"`
	ConfirmedCredits *int64  `json:"confirmed_credits,omitempty"`
}

// IsTerminal reports whether the run has reached a final state.
func (r AgentRun) IsTerminal() bool {
	return r.Status == RunStatusCompleted || r.Status == RunStatusFailed || r.Status == RunStatusCancelled
}
