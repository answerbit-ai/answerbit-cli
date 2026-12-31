package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/version"
)

const (
	defaultRESTTimeout = 30 * time.Second
	maxErrorBodyBytes  = 64 * 1024
	maxRedirects       = 5
	maxRetryAfterWait  = 10 * time.Second
	maxHTTPRetries     = 2
)

// Options configures an OpenAPI v1 Client instance.
type Options struct {
	BaseURL           string
	APIKey            string
	AllowAnonymous    bool
	AllowedPathPrefix string
	UserAgent         string
	HTTPClient        *http.Client
	StreamClient      *http.Client
}

// Client communicates with a single isolated Answerbit HTTP surface (/api/v1/* or /runner/v1/*).
type Client struct {
	baseURL           string
	apiKey            string
	allowedPathPrefix string
	userAgent         string
	restClient        *http.Client
	streamClient      *http.Client
}

// New creates a validated OpenAPI v1 Client.
func New(opts Options) (*Client, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		return nil, exitcode.New(exitcode.Usage, "base URL is required")
	}
	parsedBase, err := url.Parse(baseURL)
	if err != nil || (parsedBase.Scheme != "http" && parsedBase.Scheme != "https") || parsedBase.Host == "" {
		return nil, exitcode.New(exitcode.Usage, fmt.Sprintf("invalid base URL %q", baseURL))
	}
	apiKey := strings.TrimSpace(opts.APIKey)
	if apiKey == "" && !opts.AllowAnonymous {
		return nil, exitcode.WithHint(
			exitcode.Auth,
			"no OpenAPI key configured",
			"run `answerbit auth login --api-key <key>` or set ANSWERBIT_API_KEY",
		)
	}
	ua := opts.UserAgent
	if ua == "" {
		ua = "answerbit-cli/" + version.Version
	}

	redirectPolicy := sameOriginRedirectPolicy(parsedBase)
	restClient := opts.HTTPClient
	if restClient == nil {
		restClient = &http.Client{
			Timeout:       defaultRESTTimeout,
			Transport:     newTransport(defaultRESTTimeout),
			CheckRedirect: redirectPolicy,
		}
	}
	streamClient := opts.StreamClient
	if streamClient == nil {
		// Stream requests rely on context cancellation/timeout rather than a fixed client timeout.
		streamClient = &http.Client{
			Transport:     newTransport(defaultRESTTimeout),
			CheckRedirect: redirectPolicy,
		}
	}

	allowedPrefix := strings.TrimSpace(opts.AllowedPathPrefix)
	if allowedPrefix == "" {
		allowedPrefix = "/api/v1/"
	}
	return &Client{
		baseURL:           baseURL,
		apiKey:            apiKey,
		allowedPathPrefix: allowedPrefix,
		userAgent:         ua,
		restClient:        restClient,
		streamClient:      streamClient,
	}, nil
}

// BaseURL returns the normalized Answerbit API base URL configured on this client.
func (c *Client) BaseURL() string {
	return c.baseURL
}

// APIKey returns the OpenAPI bearer credential configured on this client.
func (c *Client) APIKey() string {
	return c.apiKey
}

// sameOriginRedirectPolicy prevents leaking OpenAPI credentials on cross-origin or HTTPS->HTTP redirects.
func sameOriginRedirectPolicy(origin *url.URL) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		if !strings.EqualFold(req.URL.Scheme, origin.Scheme) ||
			!strings.EqualFold(req.URL.Host, origin.Host) {
			return fmt.Errorf("refusing cross-origin redirect to %s://%s", req.URL.Scheme, req.URL.Host)
		}
		return nil
	}
}

func newTransport(headerTimeout time.Duration) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// GetWorkspace fetches the workspace context and accessible brands for the current OpenAPI key.
func (c *Client) GetWorkspace(ctx context.Context) (*WorkspaceResponse, error) {
	var resp WorkspaceResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/workspace", nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// GetWorkspaceCredits fetches workspace and brand credit balances for the current OpenAPI key.
func (c *Client) GetWorkspaceCredits(ctx context.Context) (*WorkspaceCreditsResponse, error) {
	var resp WorkspaceCreditsResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/workspace/credits", nil, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) newRequest(
	ctx context.Context,
	method string,
	path string,
	body io.Reader,
	accept string,
	extraHeaders map[string]string,
) (*http.Request, error) {
	// Enforce route isolation: never mix credentials across /api/v1/* and /runner/v1/*.
	if !strings.HasPrefix(path, c.allowedPathPrefix) {
		return nil, fmt.Errorf("client refuses path %q outside allowed prefix %q", path, c.allowedPathPrefix)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("build HTTP request %s %s: %w", method, path, err)
	}
	// Never mix credentials: send only a single Authorization Bearer header when configured.
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	req.Header.Set("User-Agent", c.userAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	return req, nil
}

func (c *Client) doJSON(
	ctx context.Context,
	method string,
	path string,
	payload any,
	headers map[string]string,
	out any,
) error {
	var bodyBytes []byte
	if payload != nil {
		var err error
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode request body: %w", err)
		}
	}
	resp, err := c.doHTTPWithRetry(ctx, method, path, bodyBytes, "application/json", headers)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxRawResponseBytes))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxRawResponseBytes)).Decode(out); err != nil {
		return fmt.Errorf("decode response from %s %s: %w", method, path, err)
	}
	return nil
}

func debugHTTP(format string, args ...any) {
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("ANSWERBIT_DEBUG")), "http") {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "[debug:http] "+format+"\n", args...)
}

// doHTTPWithRetry executes an HTTP request and retries transient 429/5xx responses only for
// safe/idempotent requests (GET or requests carrying an Idempotency-Key).
func (c *Client) doHTTPWithRetry(
	ctx context.Context,
	method string,
	path string,
	bodyBytes []byte,
	accept string,
	headers map[string]string,
) (*http.Response, error) {
	idempotent := method == http.MethodGet || hasHeader(headers, "Idempotency-Key")
	maxAttempts := 1
	if idempotent {
		maxAttempts = 1 + maxHTTPRetries
	}

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		var body io.Reader
		if len(bodyBytes) > 0 {
			body = bytes.NewReader(bodyBytes)
		}
		req, err := c.newRequest(ctx, method, path, body, accept, headers)
		if err != nil {
			return nil, err
		}
		start := time.Now()
		debugHTTP("--> %s %s%s (attempt %d/%d, auth=Bearer <redacted>)",
			method, c.baseURL, path, attempt, maxAttempts)
		resp, err := c.restClient.Do(req)
		if err != nil {
			debugHTTP("<-- %s %s ERR (%s): %v", method, path, time.Since(start).Round(time.Millisecond), err)
			lastErr = MapError(fmt.Errorf("request %s %s: %w", method, path, err))
			if attempt < maxAttempts && isRetryableTransportError(err) {
				if waitErr := sleepWithContext(ctx, time.Duration(attempt)*300*time.Millisecond); waitErr != nil {
					return nil, MapError(waitErr)
				}
				continue
			}
			return nil, lastErr
		}
		debugHTTP("<-- %s %s %d (%s, request_id=%s)",
			method, path, resp.StatusCode, time.Since(start).Round(time.Millisecond), resp.Header.Get("X-Request-Id"))
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		apiErr := decodeAPIError(resp)
		_ = resp.Body.Close()
		lastErr = MapError(apiErr)
		if attempt < maxAttempts && isRetryableTransportError(apiErr) {
			delay := retryDelay(apiErr, time.Duration(attempt)*400*time.Millisecond)
			if waitErr := sleepWithContext(ctx, delay); waitErr != nil {
				return nil, MapError(waitErr)
			}
			continue
		}
		return nil, lastErr
	}
	return nil, lastErr
}

func hasHeader(headers map[string]string, name string) bool {
	for k, v := range headers {
		if strings.EqualFold(strings.TrimSpace(k), name) && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

func decodeAPIError(resp *http.Response) *APIError {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	apiErr := &APIError{
		StatusCode: resp.StatusCode,
		RequestID:  resp.Header.Get("X-Request-Id"),
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
	}
	var env ErrorResponse
	if len(raw) > 0 && json.Unmarshal(raw, &env) == nil && (env.Error.Code != "" || env.Error.Message != "") {
		apiErr.Code = env.Error.Code
		apiErr.Message = env.Error.Message
		apiErr.Details = env.Error.Details
		if env.Meta.RequestID != "" {
			apiErr.RequestID = env.Meta.RequestID
		}
		return apiErr
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		text = http.StatusText(resp.StatusCode)
	}
	apiErr.Message = text
	return apiErr
}

func parseRetryAfter(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if ts, err := http.ParseTime(raw); err == nil {
		if d := time.Until(ts); d > 0 {
			return d
		}
	}
	return 0
}

// MapError converts transport or API errors into typed exitcode.Error values.
func MapError(err error) error {
	if err == nil {
		return nil
	}
	var coded *exitcode.Error
	if errors.As(err, &coded) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return exitcode.Wrap(exitcode.Canceled, err.Error(), err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}

	switch apiErr.Code {
	case ErrCodeKeyRequired, ErrCodeHTTPUnauthorized, ErrCodeHTTPForbidden, ErrCodeAccessRevoked:
		return exitcode.Wrap(exitcode.Auth, apiErr.Error(), apiErr)
	case ErrCodeInsufficientCredits:
		return exitcode.Wrap(exitcode.InsufficientCredits, apiErr.Error(), apiErr)
	case ErrCodeAgentRunCancelled, ErrCodeAgentRunTimeout:
		return exitcode.Wrap(exitcode.Canceled, apiErr.Error(), apiErr)
	case ErrCodeHTTPBadRequest, ErrCodeIdempotencyKeyInval, ErrCodeAmbiguousCredentials:
		return exitcode.Wrap(exitcode.Usage, apiErr.Error(), apiErr)
	}

	switch apiErr.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return exitcode.Wrap(exitcode.Auth, apiErr.Error(), apiErr)
	case http.StatusBadRequest:
		return exitcode.Wrap(exitcode.Usage, apiErr.Error(), apiErr)
	default:
		return exitcode.Wrap(exitcode.General, apiErr.Error(), apiErr)
	}
}

// MapRunErrorCode maps a terminal AG-UI RUN_ERROR or AgentRun.error_code to an exit code.
func MapRunErrorCode(code string) int {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case ErrCodeAccessRevoked, ErrCodeKeyRequired, ErrCodeHTTPUnauthorized, ErrCodeHTTPForbidden:
		return exitcode.Auth
	case ErrCodeInsufficientCredits:
		return exitcode.InsufficientCredits
	case ErrCodeAgentRunCancelled, ErrCodeAgentRunTimeout:
		return exitcode.Canceled
	default:
		return exitcode.General
	}
}

func isRetryableTransportError(err error) bool {
	if err == nil ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, agui.ErrDecode) {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusTooManyRequests ||
			apiErr.StatusCode == http.StatusBadGateway ||
			apiErr.StatusCode == http.StatusServiceUnavailable ||
			apiErr.StatusCode == http.StatusGatewayTimeout
	}
	return true
}

func retryDelay(err error, fallback time.Duration) time.Duration {
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
		return min(apiErr.RetryAfter, maxRetryAfterWait)
	}
	return fallback
}
