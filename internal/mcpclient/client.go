package mcpclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/version"
)

const (
	defaultMCPTimeout = 60 * time.Second
	maxMCPBodyBytes   = 8 << 20
	maxListPages      = 20
)

// TokenProvider supplies a valid OAuth 2.1 Bearer access token for /mcp.
// When forceRefresh is true, the provider should refresh the token if possible.
type TokenProvider func(ctx context.Context, forceRefresh bool) (string, error)

// Options configures a Streamable HTTP MCP client.
type Options struct {
	BaseURL       string
	TokenProvider TokenProvider
	HTTPClient    *http.Client
	ClientName    string
	ClientVersion string
}

// Client invokes JSON-RPC 2.0 methods over Answerbit's /mcp Streamable HTTP endpoint.
type Client struct {
	endpoint      *url.URL
	tokenProvider TokenProvider
	httpClient    *http.Client
	clientName    string
	clientVersion string
	nextID        atomic.Int64
	sessionID     atomic.Value
	initMu        sync.Mutex
	initialized   bool
}

// New constructs a validated MCP client strictly scoped to <BaseURL>/mcp.
func New(opts Options) (*Client, error) {
	if opts.TokenProvider == nil {
		return nil, exitcode.WithHint(
			exitcode.Auth,
			"no OAuth token configured for Answerbit MCP",
			"run `answerbit auth login --oauth` or set ANSWERBIT_OAUTH_TOKEN",
		)
	}
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/"))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return nil, exitcode.New(exitcode.Usage, fmt.Sprintf("invalid base URL %q", opts.BaseURL))
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + mcpRoutePath
	parsed.RawQuery = ""
	parsed.Fragment = ""

	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout:       defaultMCPTimeout,
			CheckRedirect: sameOriginRedirectPolicy(parsed),
		}
	}

	name := strings.TrimSpace(opts.ClientName)
	if name == "" {
		name = "answerbit-cli"
	}
	ver := strings.TrimSpace(opts.ClientVersion)
	if ver == "" {
		ver = version.Version
	}
	return &Client{
		endpoint:      parsed,
		tokenProvider: opts.TokenProvider,
		httpClient:    httpClient,
		clientName:    name,
		clientVersion: ver,
	}, nil
}

// Initialize performs an MCP initialize handshake followed by notifications/initialized
// and returns server capabilities metadata.
func (c *Client) Initialize(ctx context.Context) (*ServerInfo, error) {
	params := map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]string{
			"name":    c.clientName,
			"version": c.clientVersion,
		},
	}
	raw, err := c.callRPC(ctx, "initialize", params)
	if err != nil {
		return nil, err
	}
	var resp struct {
		ProtocolVersion string `json:"protocolVersion"`
		Instructions    string `json:"instructions"`
		ServerInfo      struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("decode MCP initialize result: %w", err)
	}
	c.initMu.Lock()
	c.initialized = true
	c.initMu.Unlock()
	// Best-effort MCP notifications/initialized per Streamable HTTP spec.
	c.sendNotification(ctx, "notifications/initialized")
	return &ServerInfo{
		ProtocolVersion: resp.ProtocolVersion,
		ServerName:      resp.ServerInfo.Name,
		ServerVersion:   resp.ServerInfo.Version,
		Instructions:    resp.Instructions,
	}, nil
}

func (c *Client) ensureInitialized(ctx context.Context) error {
	c.initMu.Lock()
	done := c.initialized
	c.initMu.Unlock()
	if done {
		return nil
	}
	_, err := c.Initialize(ctx)
	return err
}

func (c *Client) sendNotification(ctx context.Context, method string) {
	token, err := c.tokenProvider(ctx, false)
	if err != nil || strings.TrimSpace(token) == "" || strings.HasPrefix(strings.TrimSpace(token), "sk-") {
		return
	}
	body, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
	}{
		JSONRPC: "2.0",
		Method:  method,
	})
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", ProtocolVersion)
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", c.clientName, c.clientVersion))
	if sid, ok := c.sessionID.Load().(string); ok && sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	resp, err := c.httpClient.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
}

// ListTools dynamically fetches all tools exposed by /mcp, following pagination cursors.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	if err := c.ensureInitialized(ctx); err != nil {
		return nil, err
	}
	var (
		all    []Tool
		cursor string
	)
	for page := 0; page < maxListPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.callRPC(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("decode MCP tools/list result: %w", err)
		}
		all = append(all, resp.Tools...)
		if resp.NextCursor == "" {
			break
		}
		cursor = resp.NextCursor
	}
	return all, nil
}

// GetTool resolves a single tool definition by exact name via tools/list.
func (c *Client) GetTool(ctx context.Context, name string) (*Tool, error) {
	target := strings.TrimSpace(name)
	tools, err := c.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	for i := range tools {
		if tools[i].Name == target {
			return &tools[i], nil
		}
	}
	return nil, exitcode.WithHint(
		exitcode.Usage,
		fmt.Sprintf("MCP tool %q not found", target),
		"run `answerbit tools` to list available tools",
	)
}

// CallTool invokes a named MCP tool with the provided JSON arguments map.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (*CallResult, error) {
	if err := c.ensureInitialized(ctx); err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.callRPC(ctx, "tools/call", map[string]any{
		"name":      strings.TrimSpace(name),
		"arguments": args,
	})
	if err != nil {
		return nil, err
	}
	var res CallResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("decode MCP tools/call result: %w", err)
	}
	return &res, nil
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcErrorObject `json:"error"`
}

type rpcErrorObject struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (c *Client) callRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	res, err := c.doRPCOnce(ctx, method, params, false)
	if err == nil {
		return res, nil
	}
	var mcpErr *MCPError
	if errors.As(err, &mcpErr) && (mcpErr.StatusCode == http.StatusUnauthorized || mcpErr.Code == "AUTH_REQUIRED") {
		// Retry once with a forced OAuth token refresh when the server rejects an expired access token.
		if retryRes, retryErr := c.doRPCOnce(ctx, method, params, true); retryErr == nil {
			return retryRes, nil
		} else {
			return nil, retryErr
		}
	}
	return nil, err
}

func (c *Client) doRPCOnce(
	ctx context.Context,
	method string,
	params any,
	forceRefresh bool,
) (json.RawMessage, error) {
	token, err := c.tokenProvider(ctx, forceRefresh)
	if err != nil {
		return nil, err
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, exitcode.WithHint(
			exitcode.Auth,
			"no OAuth token configured for Answerbit MCP",
			"run `answerbit auth login --oauth` or set ANSWERBIT_OAUTH_TOKEN",
		)
	}
	// Hard client-side guardrail: never send an OpenAPI key (sk-...) to /mcp.
	if strings.HasPrefix(token, "sk-") {
		return nil, exitcode.WithHint(
			exitcode.Auth,
			"OpenAPI keys (sk-...) cannot be used with /mcp",
			"run `answerbit auth login --oauth` to obtain an OAuth 2.1 Bearer token for MCP",
		)
	}

	reqBody, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      c.nextID.Add(1),
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, fmt.Errorf("encode MCP request %s: %w", method, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint.String(), bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("create MCP HTTP request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", ProtocolVersion)
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", c.clientName, c.clientVersion))
	if sid, ok := c.sessionID.Load().(string); ok && sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}

	start := time.Now()
	debugMCP("--> POST %s method=%s auth=Bearer <redacted>", c.endpoint.String(), method)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		debugMCP("<-- POST %s method=%s ERR (%s): %v",
			c.endpoint.String(), method, time.Since(start).Round(time.Millisecond), err)
		return nil, fmt.Errorf("POST %s (%s): %w", c.endpoint.String(), method, err)
	}
	defer resp.Body.Close()
	debugMCP("<-- POST %s method=%s %d (%s, request_id=%s)",
		c.endpoint.String(), method, resp.StatusCode,
		time.Since(start).Round(time.Millisecond), resp.Header.Get("X-Request-Id"))

	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		c.sessionID.Store(sid)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMCPBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("read MCP response (%s): %w", method, err)
	}
	reqID := strings.TrimSpace(resp.Header.Get("X-Request-Id"))

	rpcResp, parseErr := decodeRPCBody(resp.Header.Get("Content-Type"), body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if parseErr == nil && rpcResp.Error != nil {
			return nil, mapMCPError(resp.StatusCode, rpcResp.Error, reqID)
		}
		return nil, mapHTTPStatusError(resp.StatusCode, reqID, string(body))
	}
	if parseErr != nil {
		return nil, fmt.Errorf("decode MCP response (%s): %w", method, parseErr)
	}
	if rpcResp.Error != nil {
		return nil, mapMCPError(resp.StatusCode, rpcResp.Error, reqID)
	}
	return rpcResp.Result, nil
}

func decodeRPCBody(contentType string, body []byte) (rpcResponse, error) {
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		return decodeSSERPCBody(body)
	}
	var out rpcResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return rpcResponse{}, err
	}
	return out, nil
}

func decodeSSERPCBody(body []byte) (rpcResponse, error) {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64<<10), maxMCPBodyBytes)
	var (
		dataLines []string
		lastResp  rpcResponse
		found     bool
	)
	flush := func() {
		if len(dataLines) == 0 {
			return
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		var candidate rpcResponse
		if err := json.Unmarshal([]byte(payload), &candidate); err == nil &&
			(len(candidate.Result) > 0 || candidate.Error != nil) {
			lastResp = candidate
			found = true
		}
	}
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
	if !found {
		return rpcResponse{}, fmt.Errorf("no JSON-RPC payload found in SSE response")
	}
	return lastResp, nil
}

func mapMCPError(statusCode int, rpcErr *rpcErrorObject, headerReqID string) error {
	mcpErr := &MCPError{
		StatusCode:   statusCode,
		RPCErrorCode: rpcErr.Code,
		Message:      strings.TrimSpace(rpcErr.Message),
		RequestID:    headerReqID,
	}
	if len(rpcErr.Data) > 0 {
		var pub struct {
			Code              string `json:"code"`
			Message           string `json:"message"`
			Retryable         bool   `json:"retryable"`
			RetryAfterSeconds int64  `json:"retry_after_seconds"`
			RequestID         string `json:"request_id"`
		}
		if json.Unmarshal(rpcErr.Data, &pub) == nil {
			if pub.Code != "" {
				mcpErr.Code = pub.Code
			}
			if pub.Message != "" {
				mcpErr.Message = pub.Message
			}
			mcpErr.Retryable = pub.Retryable
			mcpErr.RetryAfterSeconds = pub.RetryAfterSeconds
			if pub.RequestID != "" {
				mcpErr.RequestID = pub.RequestID
			}
		}
	}

	switch mcpErr.Code {
	case "AUTH_REQUIRED":
		return &exitcode.Error{
			Code: exitcode.Auth,
			Msg:  mcpErr.Error(),
			Hint: "run `answerbit auth login --oauth` to re-authenticate for Answerbit MCP",
			Err:  mcpErr,
		}
	case "PERMISSION_DENIED":
		return exitcode.Wrap(exitcode.Auth, mcpErr.Error(), mcpErr)
	case "QUOTA_EXCEEDED":
		return exitcode.Wrap(exitcode.InsufficientCredits, mcpErr.Error(), mcpErr)
	case "INVALID_ARGUMENT":
		return exitcode.Wrap(exitcode.Usage, mcpErr.Error(), mcpErr)
	case "RATE_LIMITED":
		hint := "wait a moment and retry the MCP request"
		if mcpErr.RetryAfterSeconds > 0 {
			hint = fmt.Sprintf("retry after %ds", mcpErr.RetryAfterSeconds)
		}
		return &exitcode.Error{
			Code: exitcode.General,
			Msg:  mcpErr.Error(),
			Hint: hint,
			Err:  mcpErr,
		}
	}
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		return exitcode.Wrap(exitcode.Auth, mcpErr.Error(), mcpErr)
	}
	return exitcode.Wrap(exitcode.General, mcpErr.Error(), mcpErr)
}

func mapHTTPStatusError(statusCode int, reqID, rawBody string) error {
	mcpErr := &MCPError{
		StatusCode: statusCode,
		Message:    strings.TrimSpace(rawBody),
		RequestID:  reqID,
	}
	if statusCode == http.StatusUnauthorized {
		mcpErr.Code = "AUTH_REQUIRED"
		if mcpErr.Message == "" {
			mcpErr.Message = "OAuth token rejected by /mcp"
		}
		return &exitcode.Error{
			Code: exitcode.Auth,
			Msg:  mcpErr.Error(),
			Hint: "run `answerbit auth login --oauth` to obtain a fresh OAuth token",
			Err:  mcpErr,
		}
	}
	if statusCode == http.StatusForbidden {
		return exitcode.Wrap(exitcode.Auth, mcpErr.Error(), mcpErr)
	}
	return exitcode.Wrap(exitcode.General, mcpErr.Error(), mcpErr)
}

func debugMCP(format string, args ...any) {
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("ANSWERBIT_DEBUG")), "http") {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "[debug:mcp] "+format+"\n", args...)
}

func sameOriginRedirectPolicy(base *url.URL) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("stopped after %d redirects", len(via))
		}
		if base.Scheme == "https" && req.URL.Scheme != "https" {
			return fmt.Errorf("refusing redirect from https to %s", req.URL.Scheme)
		}
		if !strings.EqualFold(req.URL.Host, base.Host) {
			return fmt.Errorf("refusing cross-origin redirect to %s (credentials protected)", req.URL.Host)
		}
		return nil
	}
}
