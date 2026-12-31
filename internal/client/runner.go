package client

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const runnerTaskTokenHeader = "X-Runner-Task-Token"

// RunnerProviderSpec describes one locally probed CLI provider during runner registration.
type RunnerProviderSpec struct {
	Provider     string          `json:"provider"`
	CLIVersion   string          `json:"cli_version,omitempty"`
	Capabilities json.RawMessage `json:"capabilities,omitempty"`
}

// RegisterRunnerRequest registers or updates agent runners for the authenticated user.
type RegisterRunnerRequest struct {
	MachineKey    string               `json:"machine_key"`
	MachineName   string               `json:"machine_name,omitempty"`
	OS            string               `json:"os,omitempty"`
	Arch          string               `json:"arch,omitempty"`
	DaemonVersion string               `json:"daemon_version,omitempty"`
	Providers     []RunnerProviderSpec `json:"providers"`
}

// RunnerView mirrors the cloud-side registered agent runner descriptor.
type RunnerView struct {
	RunnerID      string          `json:"runner_id"`
	MachineKey    string          `json:"machine_key"`
	MachineName   string          `json:"machine_name"`
	OS            string          `json:"os"`
	Arch          string          `json:"arch"`
	Provider      string          `json:"provider"`
	CLIVersion    string          `json:"cli_version,omitempty"`
	DaemonVersion string          `json:"daemon_version,omitempty"`
	Status        string          `json:"status"`
	Capabilities  json.RawMessage `json:"capabilities,omitempty"`
	LastSeenAt    time.Time       `json:"last_seen_at"`
}

// RegisterRunnerResponse wraps POST /runner/v1/register data.
type RegisterRunnerResponse struct {
	Data struct {
		Runners []RunnerView `json:"runners"`
	} `json:"data"`
}

// ListRunnersResponse wraps GET /runner/v1 data.
type ListRunnersResponse struct {
	Data struct {
		Runners []RunnerView `json:"runners"`
	} `json:"data"`
}

// RunnerSignal is a lightweight server-to-runner wakeup event delivered over SSE.
type RunnerSignal struct {
	Type      string          `json:"type"`
	RunnerID  int64           `json:"runner_id,omitempty"`
	TaskID    int64           `json:"task_id,omitempty"`
	RequestID string          `json:"request_id,omitempty"`
	Path      string          `json:"path,omitempty"`
	Name      string          `json:"name,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Timestamp int64           `json:"timestamp"`
}

// RunnerTaskAttachment describes one cloud attachment bound to a dispatched task.
type RunnerTaskAttachment struct {
	AttachmentID string `json:"attachment_id"`
	FileName     string `json:"file_name"`
	MimeType     string `json:"mime_type"`
	SizeBytes    int64  `json:"size_bytes"`
}

// RunnerInteractionRequest reports a paused approval or question prompt to the cloud server.
type RunnerInteractionRequest struct {
	InteractionID string   `json:"interaction_id,omitempty"`
	Kind          string   `json:"kind"`
	Title         string   `json:"title,omitempty"`
	Prompt        string   `json:"prompt"`
	ToolName      string   `json:"tool_name,omitempty"`
	Command       string   `json:"command,omitempty"`
	Options       []string `json:"options,omitempty"`
}

// RunnerInteractionPending mirrors the server-assigned pending interaction descriptor.
type RunnerInteractionPending struct {
	InteractionID   string   `json:"interaction_id"`
	Kind            string   `json:"kind"`
	Title           string   `json:"title,omitempty"`
	Prompt          string   `json:"prompt"`
	ToolName        string   `json:"tool_name,omitempty"`
	Command         string   `json:"command,omitempty"`
	Options         []string `json:"options,omitempty"`
	CreatedAtUnixMs int64    `json:"created_at_unix_ms"`
}

// RunnerInteractionResponse carries the user's approval decision or answer back from cloud.
type RunnerInteractionResponse struct {
	InteractionID     string `json:"interaction_id"`
	Decision          string `json:"decision"`
	Answer            string `json:"answer,omitempty"`
	SelectedOption    string `json:"selected_option,omitempty"`
	RespondedAtUnixMs int64  `json:"responded_at_unix_ms"`
}

// RunnerDirEntry describes one subdirectory returned to the cloud directory browser.
type RunnerDirEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsGitRepo bool   `json:"is_git_repo,omitempty"`
	GitBranch string `json:"git_branch,omitempty"`
}

// RespondFSListRequest sends the result of a cloud-initiated fs:list directory browse.
type RespondFSListRequest struct {
	RequestID   string           `json:"request_id"`
	CurrentPath string           `json:"current_path"`
	ParentPath  string           `json:"parent_path,omitempty"`
	GitBranch   string           `json:"git_branch,omitempty"`
	Entries     []RunnerDirEntry `json:"entries"`
	Error       string           `json:"error,omitempty"`
}

// RunnerTaskEvent is a single progress/transcript item reported by the runner.
type RunnerTaskEvent struct {
	Seq       int64           `json:"seq"`
	Type      string          `json:"type"`
	Content   string          `json:"content,omitempty"`
	Tool      string          `json:"tool,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	Timestamp int64           `json:"timestamp,omitempty"`
}

// RunnerTaskView mirrors a cloud-dispatched agent runner task.
type RunnerTaskView struct {
	TaskID            string                 `json:"task_id"`
	ThreadID          string                 `json:"thread_id,omitempty"`
	RunnerID          string                 `json:"runner_id"`
	Status            string                 `json:"status"`
	Prompt            string                 `json:"prompt"`
	Model             string                 `json:"model,omitempty"`
	ReasoningEffort   string                 `json:"reasoning_effort,omitempty"`
	PermissionMode    string                 `json:"permission_mode,omitempty"`
	IsolationMode     string                 `json:"isolation_mode,omitempty"`
	InjectMCP         *bool                  `json:"inject_mcp,omitempty"`
	TimeoutSeconds    int32                  `json:"timeout_seconds,omitempty"`
	CwdHint           string                 `json:"cwd_hint,omitempty"`
	ResumeSessionID   string                 `json:"resume_session_id,omitempty"`
	ProviderSessionID string                 `json:"provider_session_id,omitempty"`
	OutputSummary     string                 `json:"output_summary,omitempty"`
	Events            []RunnerTaskEvent      `json:"events,omitempty"`
	Usage             json.RawMessage        `json:"usage,omitempty"`
	Artifacts         json.RawMessage        `json:"artifacts,omitempty"`
	Attachments       []RunnerTaskAttachment `json:"attachments,omitempty"`
	ErrorCode         string                 `json:"error_code,omitempty"`
	ErrorMessage      string                 `json:"error_message,omitempty"`
}

// ClaimedRunnerTask carries a claimed task and its single-use task token.
type ClaimedRunnerTask struct {
	Task      RunnerTaskView `json:"task"`
	TaskToken string         `json:"task_token"`
}

// CompleteRunnerTaskRequest finalizes an agent runner task on the cloud server.
type CompleteRunnerTaskRequest struct {
	Status            string          `json:"status"`
	OutputSummary     string          `json:"output_summary,omitempty"`
	Usage             json.RawMessage `json:"usage,omitempty"`
	Artifacts         json.RawMessage `json:"artifacts,omitempty"`
	ProviderSessionID string          `json:"provider_session_id,omitempty"`
	ErrorCode         string          `json:"error_code,omitempty"`
	ErrorMessage      string          `json:"error_message,omitempty"`
}

// ExchangePairingCodeRequest exchanges a one-time pairing code (artp_...) for a Runner device token.
type ExchangePairingCodeRequest struct {
	PairingCode string `json:"pairing_code"`
	DeviceName  string `json:"device_name,omitempty"`
	MachineKey  string `json:"machine_key,omitempty"`
}

// ExchangePairingCodeResult holds the issued Runner device token (artk_...).
type ExchangePairingCodeResult struct {
	TokenID     string `json:"token_id"`
	RunnerToken string `json:"runner_token"`
	TokenPrefix string `json:"token_prefix"`
	DeviceName  string `json:"device_name,omitempty"`
	MachineKey  string `json:"machine_key,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
}

type exchangePairingCodeResponse struct {
	Data ExchangePairingCodeResult `json:"data"`
}

// ExchangeRunnerPairingCode consumes a one-time pairing code at POST /runner/v1/auth/exchange.
func (c *Client) ExchangeRunnerPairingCode(
	ctx context.Context,
	req ExchangePairingCodeRequest,
) (*ExchangePairingCodeResult, error) {
	var resp exchangePairingCodeResponse
	if err := c.doJSON(ctx, http.MethodPost, "/runner/v1/auth/exchange", req, nil, &resp); err != nil {
		return nil, err
	}
	return &resp.Data, nil
}

// RegisterRunners registers the runner's discovered CLI providers.
func (c *Client) RegisterRunners(ctx context.Context, req RegisterRunnerRequest) ([]RunnerView, error) {
	var resp RegisterRunnerResponse
	if err := c.doJSON(ctx, http.MethodPost, "/runner/v1/register", req, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Data.Runners, nil
}

// ListRunners lists all registered agent runners for the authenticated user.
func (c *Client) ListRunners(ctx context.Context) ([]RunnerView, error) {
	var resp ListRunnersResponse
	if err := c.doJSON(ctx, http.MethodGet, "/runner/v1", nil, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Data.Runners, nil
}

// HeartbeatRunners refreshes liveness and status for the active runner IDs.
func (c *Client) HeartbeatRunners(ctx context.Context, runnerIDs []string, status string) error {
	payload := map[string]any{
		"runner_ids": runnerIDs,
		"status":     status,
	}
	return c.doJSON(ctx, http.MethodPost, "/runner/v1/heartbeat", payload, nil, nil)
}

// ClaimRunnerTask atomically claims the next queued task for any of runnerIDs.
// Returns (nil, nil) when no queued task is available (HTTP 204).
func (c *Client) ClaimRunnerTask(ctx context.Context, runnerIDs []string) (*ClaimedRunnerTask, error) {
	bodyBytes, err := json.Marshal(map[string]any{
		"runner_ids": runnerIDs,
	})
	if err != nil {
		return nil, err
	}
	resp, err := c.doHTTPWithRetry(
		ctx,
		http.MethodPost,
		"/runner/v1/tasks/claim",
		bodyBytes,
		"application/json",
		nil,
	)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	var env struct {
		Data ClaimedRunnerTask `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&env); err != nil {
		return nil, fmt.Errorf("decode claimed runner task: %w", err)
	}
	return &env.Data, nil
}

// StartRunnerTask transitions a claimed task to running.
func (c *Client) StartRunnerTask(ctx context.Context, taskID, taskToken string) error {
	path := "/runner/v1/tasks/" + url.PathEscape(taskID) + "/start"
	headers := map[string]string{
		runnerTaskTokenHeader: taskToken,
	}
	return c.doJSON(ctx, http.MethodPost, path, nil, headers, nil)
}

// ReportRunnerEvents flushes batched progress events and renews the task lease.
func (c *Client) ReportRunnerEvents(
	ctx context.Context,
	taskID, taskToken, providerSessionID string,
	events []RunnerTaskEvent,
) error {
	path := "/runner/v1/tasks/" + url.PathEscape(taskID) + "/events"
	headers := map[string]string{
		runnerTaskTokenHeader: taskToken,
	}
	payload := map[string]any{
		"provider_session_id": providerSessionID,
		"events":              events,
	}
	return c.doJSON(ctx, http.MethodPost, path, payload, headers, nil)
}

// CompleteRunnerTask submits the terminal status and output summary for a task.
func (c *Client) CompleteRunnerTask(
	ctx context.Context,
	taskID, taskToken string,
	req CompleteRunnerTaskRequest,
) error {
	path := "/runner/v1/tasks/" + url.PathEscape(taskID) + "/complete"
	headers := map[string]string{
		runnerTaskTokenHeader: taskToken,
	}
	return c.doJSON(ctx, http.MethodPost, path, req, headers, nil)
}

// RespondRunnerFSList sends local directory listing results back to the cloud server.
func (c *Client) RespondRunnerFSList(ctx context.Context, req RespondFSListRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/runner/v1/fs/respond", req, nil, nil)
}

// StreamRunnerSignals listens to GET /runner/v1/stream SSE wakeup events until EOF or ctx cancel.
func (c *Client) StreamRunnerSignals(ctx context.Context, onSignal func(RunnerSignal)) error {
	req, err := c.newRequest(ctx, http.MethodGet, "/runner/v1/stream", nil, "text/event-stream", nil)
	if err != nil {
		return err
	}
	resp, err := c.streamClient.Do(req)
	if err != nil {
		return MapError(fmt.Errorf("stream /runner/v1/stream: %w", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return MapError(decodeAPIError(resp))
	}

	reader := bufio.NewReaderSize(resp.Body, 32*1024)
	var dataLines []string
	flush := func() {
		if len(dataLines) == 0 {
			return
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		var sig RunnerSignal
		if err := json.Unmarshal([]byte(payload), &sig); err == nil && sig.Type != "" && onSignal != nil {
			onSignal(sig)
		}
	}
	for {
		line, err := reader.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			flush()
		} else if strings.HasPrefix(trimmed, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
		}
		if err != nil {
			if err == io.EOF {
				flush()
				return nil
			}
			return err
		}
	}
}
