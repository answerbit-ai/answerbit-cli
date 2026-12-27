package oauth

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/config"
)

const (
	defaultClientName     = "Answerbit CLI"
	defaultClientURI      = "https://github.com/answerbit-ai/answerbit-cli"
	defaultCallbackPath   = "/callback"
	defaultRemotePort     = 8787
	defaultOAuthTimeout   = 30 * time.Second
	defaultLoginWaitLimit = 5 * time.Minute
	maxOAuthResponseBytes = 1 << 20
)

// RegistrationRequest matches RFC 7591 dynamic client registration.
type RegistrationRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name,omitempty"`
	ClientURI               string   `json:"client_uri,omitempty"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

// RegistrationResponse carries the server-assigned public client identifier.
type RegistrationResponse struct {
	ClientID     string   `json:"client_id"`
	RedirectURIs []string `json:"redirect_uris"`
	ClientName   string   `json:"client_name,omitempty"`
}

// TokenResponse represents an RFC 6749 OAuth token endpoint response.
type TokenResponse struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int64  `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	Scope            string `json:"scope"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// TokenError indicates an OAuth protocol error returned by registration or token endpoints.
type TokenError struct {
	StatusCode  int
	Code        string
	Description string
}

func (e *TokenError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("oauth error (%s): %s", e.Code, e.Description)
	}
	if e.Code != "" {
		return fmt.Sprintf("oauth error: %s", e.Code)
	}
	return fmt.Sprintf("oauth request failed with HTTP %d", e.StatusCode)
}

// LoginOptions configures an interactive browser or headless remote OAuth 2.1 PKCE login.
type LoginOptions struct {
	BaseURL     string
	Scopes      []string
	Remote      bool
	NoBrowser   bool
	ClientName  string
	HTTPClient  *http.Client
	In          io.Reader
	ErrOut      io.Writer
	OpenBrowser func(string) error
}

// Login executes OAuth 2.1 discovery, dynamic client registration, PKCE S256 authorization,
// and authorization code exchange for Answerbit /mcp.
func Login(ctx context.Context, opts LoginOptions) (*config.OAuthCredentials, error) {
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = defaultHTTPClient()
	}
	disc, err := Discover(ctx, httpClient, opts.BaseURL)
	if err != nil {
		return nil, err
	}

	scopes := opts.Scopes
	if len(scopes) == 0 {
		scopes = disc.Resource.ScopesSupported
	}
	if len(scopes) == 0 {
		scopes = disc.Server.ScopesSupported
	}
	if len(scopes) == 0 {
		scopes = []string{"geo:read", "geo:write"}
	}

	pkce, err := GeneratePKCE()
	if err != nil {
		return nil, err
	}
	stateToken, err := GenerateState()
	if err != nil {
		return nil, err
	}

	clientName := strings.TrimSpace(opts.ClientName)
	if clientName == "" {
		clientName = defaultClientName
	}

	if opts.Remote {
		return loginRemote(ctx, httpClient, disc, scopes, pkce, stateToken, clientName, opts)
	}
	return loginBrowser(ctx, httpClient, disc, scopes, pkce, stateToken, clientName, opts)
}

func loginBrowser(
	ctx context.Context,
	httpClient *http.Client,
	disc *DiscoveryResult,
	scopes []string,
	pkce PKCE,
	stateToken string,
	clientName string,
	opts LoginOptions,
) (*config.OAuthCredentials, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("bind local OAuth callback listener: %w", err)
	}
	defer func() { _ = listener.Close() }()

	addr := listener.Addr().(*net.TCPAddr)
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d%s", addr.Port, defaultCallbackPath)

	reg, err := RegisterClient(ctx, httpClient, disc.Server.RegistrationEndpoint, redirectURI, clientName)
	if err != nil {
		return nil, err
	}

	authURL, err := BuildAuthorizeURL(AuthorizeParams{
		AuthorizationEndpoint: disc.Server.AuthorizationEndpoint,
		ClientID:              reg.ClientID,
		RedirectURI:           redirectURI,
		Scopes:                scopes,
		State:                 stateToken,
		CodeChallenge:         pkce.Challenge,
		Resource:              disc.Resource.Resource,
	})
	if err != nil {
		return nil, err
	}

	type callbackResult struct {
		code string
		err  error
	}
	resultCh := make(chan callbackResult, 1)
	var once sync.Once
	send := func(res callbackResult) {
		once.Do(func() { resultCh <- res })
	}

	mux := http.NewServeMux()
	mux.HandleFunc(defaultCallbackPath, func(w http.ResponseWriter, r *http.Request) {
		code, perr := ParseCallbackInput(r.URL.String(), stateToken)
		if perr != nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, renderCallbackHTML(false, perr.Error()))
			send(callbackResult{err: perr})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, renderCallbackHTML(
			true,
			"Authentication succeeded. You can close this tab and return to your terminal.",
		))
		send(callbackResult{code: code})
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = srv.Serve(listener)
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	errOut := opts.ErrOut
	if errOut == nil {
		errOut = io.Discard
	}
	if !opts.NoBrowser {
		opener := opts.OpenBrowser
		if opener == nil {
			opener = openBrowser
		}
		if err := opener(authURL); err != nil {
			_, _ = fmt.Fprintf(errOut, "Could not open browser automatically (%v).\n", err)
		}
	}
	_, _ = fmt.Fprintf(errOut,
		"Open this URL in your browser to authorize Answerbit MCP:\n  %s\n\nWaiting for callback on %s...\n",
		authURL, redirectURI)

	waitCtx, cancel := context.WithTimeout(ctx, defaultLoginWaitLimit)
	defer cancel()

	select {
	case <-waitCtx.Done():
		return nil, fmt.Errorf("OAuth login timed out or canceled: %w", waitCtx.Err())
	case res := <-resultCh:
		if res.err != nil {
			return nil, res.err
		}
		return exchangeAndBuildCredentials(ctx, httpClient, disc, reg.ClientID, redirectURI, res.code, pkce.Verifier)
	}
}

func loginRemote(
	ctx context.Context,
	httpClient *http.Client,
	disc *DiscoveryResult,
	scopes []string,
	pkce PKCE,
	stateToken string,
	clientName string,
	opts LoginOptions,
) (*config.OAuthCredentials, error) {
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d%s", defaultRemotePort, defaultCallbackPath)
	reg, err := RegisterClient(ctx, httpClient, disc.Server.RegistrationEndpoint, redirectURI, clientName)
	if err != nil {
		return nil, err
	}
	authURL, err := BuildAuthorizeURL(AuthorizeParams{
		AuthorizationEndpoint: disc.Server.AuthorizationEndpoint,
		ClientID:              reg.ClientID,
		RedirectURI:           redirectURI,
		Scopes:                scopes,
		State:                 stateToken,
		CodeChallenge:         pkce.Challenge,
		Resource:              disc.Resource.Resource,
	})
	if err != nil {
		return nil, err
	}

	errOut := opts.ErrOut
	if errOut == nil {
		errOut = io.Discard
	}
	_, _ = fmt.Fprintf(errOut,
		"1. Open this URL in any browser and approve access:\n   %s\n\n"+
			"2. After approving, the browser will redirect to %s?code=...&state=...\n"+
			"   Copy the full redirect URL (or just the code) and paste it below:\n> ",
		authURL, redirectURI)

	if opts.In == nil {
		return nil, fmt.Errorf("stdin reader is required for --remote OAuth login")
	}
	reader := bufio.NewReader(opts.In)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read OAuth callback input: %w", err)
	}
	code, err := ParseCallbackInput(line, stateToken)
	if err != nil {
		return nil, err
	}
	return exchangeAndBuildCredentials(ctx, httpClient, disc, reg.ClientID, redirectURI, code, pkce.Verifier)
}

// RegisterClient performs RFC 7591 public PKCE client registration.
func RegisterClient(
	ctx context.Context,
	httpClient *http.Client,
	registrationEndpoint string,
	redirectURI string,
	clientName string,
) (*RegistrationResponse, error) {
	if strings.TrimSpace(registrationEndpoint) == "" {
		return nil, fmt.Errorf("authorization server does not expose a dynamic registration_endpoint")
	}
	if httpClient == nil {
		httpClient = defaultHTTPClient()
	}
	payload := RegistrationRequest{
		RedirectURIs:            []string{redirectURI},
		ClientName:              clientName,
		ClientURI:               defaultClientURI,
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "none",
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode OAuth registration request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, registrationEndpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("create registration request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", registrationEndpoint, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read registration response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, decodeOAuthError(resp.StatusCode, body)
	}
	var out RegistrationResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode registration response: %w", err)
	}
	if strings.TrimSpace(out.ClientID) == "" {
		return nil, fmt.Errorf("OAuth registration response missing client_id")
	}
	return &out, nil
}

// AuthorizeParams holds parameters for constructing an OAuth 2.1 PKCE authorization URL.
type AuthorizeParams struct {
	AuthorizationEndpoint string
	ClientID              string
	RedirectURI           string
	Scopes                []string
	State                 string
	CodeChallenge         string
	Resource              string
}

// BuildAuthorizeURL creates the browser authorization URL with PKCE S256 and RFC 8707 resource.
func BuildAuthorizeURL(p AuthorizeParams) (string, error) {
	u, err := url.Parse(p.AuthorizationEndpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid authorization_endpoint %q", p.AuthorizationEndpoint)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.ClientID)
	q.Set("redirect_uri", p.RedirectURI)
	q.Set("state", p.State)
	q.Set("code_challenge", p.CodeChallenge)
	q.Set("code_challenge_method", "S256")
	if len(p.Scopes) > 0 {
		q.Set("scope", strings.Join(p.Scopes, " "))
	}
	if strings.TrimSpace(p.Resource) != "" {
		q.Set("resource", strings.TrimSpace(p.Resource))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Refresh exchanges a saved refresh token for a fresh access token and merges updated metadata.
func Refresh(
	ctx context.Context,
	httpClient *http.Client,
	existing *config.OAuthCredentials,
	baseURL string,
) (*config.OAuthCredentials, error) {
	if existing == nil || strings.TrimSpace(existing.RefreshToken) == "" {
		return nil, fmt.Errorf("no refresh token available")
	}
	if httpClient == nil {
		httpClient = defaultHTTPClient()
	}

	tokenEndpoint := strings.TrimSpace(existing.TokenEndpoint)
	resource := strings.TrimSpace(existing.Resource)
	if tokenEndpoint == "" && strings.TrimSpace(baseURL) != "" {
		disc, err := Discover(ctx, httpClient, baseURL)
		if err != nil {
			return nil, err
		}
		tokenEndpoint = disc.Server.TokenEndpoint
		if resource == "" {
			resource = disc.Resource.Resource
		}
	}
	if tokenEndpoint == "" {
		return nil, fmt.Errorf("missing OAuth token_endpoint for token refresh")
	}

	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", existing.RefreshToken)
	if strings.TrimSpace(existing.ClientID) != "" {
		form.Set("client_id", existing.ClientID)
	}
	if resource != "" {
		form.Set("resource", resource)
	}

	tok, err := postTokenForm(ctx, httpClient, tokenEndpoint, form)
	if err != nil {
		return nil, err
	}

	updated := existing.Clone()
	updated.AccessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		updated.RefreshToken = tok.RefreshToken
	}
	if tok.TokenType != "" {
		updated.TokenType = tok.TokenType
	}
	if tok.Scope != "" {
		updated.Scope = tok.Scope
	}
	if tok.ExpiresIn > 0 {
		updated.ExpiresAt = time.Now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	updated.TokenEndpoint = tokenEndpoint
	if resource != "" {
		updated.Resource = resource
	}
	return updated, nil
}

func exchangeAndBuildCredentials(
	ctx context.Context,
	httpClient *http.Client,
	disc *DiscoveryResult,
	clientID, redirectURI, code, verifier string,
) (*config.OAuthCredentials, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", clientID)
	form.Set("code_verifier", verifier)
	if strings.TrimSpace(disc.Resource.Resource) != "" {
		form.Set("resource", disc.Resource.Resource)
	}

	tok, err := postTokenForm(ctx, httpClient, disc.Server.TokenEndpoint, form)
	if err != nil {
		return nil, err
	}

	var expiresAt time.Time
	if tok.ExpiresIn > 0 {
		expiresAt = time.Now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	tokenType := tok.TokenType
	if tokenType == "" {
		tokenType = "Bearer"
	}
	return &config.OAuthCredentials{
		AccessToken:           tok.AccessToken,
		RefreshToken:          tok.RefreshToken,
		TokenType:             tokenType,
		Scope:                 tok.Scope,
		ExpiresAt:             expiresAt,
		ClientID:              clientID,
		RedirectURI:           redirectURI,
		Issuer:                disc.Server.Issuer,
		Resource:              disc.Resource.Resource,
		AuthorizationEndpoint: disc.Server.AuthorizationEndpoint,
		TokenEndpoint:         disc.Server.TokenEndpoint,
		RegistrationEndpoint:  disc.Server.RegistrationEndpoint,
	}, nil
}

func postTokenForm(
	ctx context.Context,
	httpClient *http.Client,
	tokenEndpoint string,
	form url.Values,
) (*TokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("create token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", tokenEndpoint, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read token response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, decodeOAuthError(resp.StatusCode, body)
	}
	var tok TokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, fmt.Errorf("decode token response: %w", err)
	}
	if tok.Error != "" {
		return nil, &TokenError{
			StatusCode:  resp.StatusCode,
			Code:        tok.Error,
			Description: tok.ErrorDescription,
		}
	}
	if strings.TrimSpace(tok.AccessToken) == "" {
		return nil, fmt.Errorf("OAuth token response missing access_token")
	}
	return &tok, nil
}

func decodeOAuthError(statusCode int, body []byte) error {
	var parsed struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		Message          string `json:"message"`
	}
	_ = json.Unmarshal(body, &parsed)
	desc := parsed.ErrorDescription
	if desc == "" {
		desc = parsed.Message
	}
	return &TokenError{
		StatusCode:  statusCode,
		Code:        parsed.Error,
		Description: desc,
	}
}

func defaultHTTPClient() *http.Client {
	return &http.Client{Timeout: defaultOAuthTimeout}
}

func openBrowser(targetURL string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", targetURL).Start()
	case "linux":
		return exec.Command("xdg-open", targetURL).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL).Start()
	default:
		return fmt.Errorf("unsupported OS %s", runtime.GOOS)
	}
}

//go:embed callback.html
var callbackHTMLRaw string

var callbackHTMLTmpl = template.Must(template.New("oauth-callback").Parse(callbackHTMLRaw))

func renderCallbackHTML(ok bool, detail string) string {
	data := struct {
		OK     bool
		Title  string
		Detail string
		Badge  string
		Footer string
	}{
		OK:     ok,
		Title:  "You’re signed in to Answerbit CLI",
		Detail: detail,
		Badge:  "Answerbit MCP · Connected",
		Footer: "Safe to close this window",
	}
	if !ok {
		data.Title = "Authorization could not be completed"
		data.Badge = "Answerbit MCP · Sign-in failed"
		data.Footer = "Return to your terminal and try again"
	}
	var buf bytes.Buffer
	if err := callbackHTMLTmpl.Execute(&buf, data); err != nil {
		return data.Title + ": " + detail
	}
	return buf.String()
}
