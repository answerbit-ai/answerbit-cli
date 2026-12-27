package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/mcpclient"
	"github.com/answerbit-ai/answerbit-cli/internal/oauth"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

func TestOAuthLoginMCPToolsSchemaCallAndLogoutIsolation(t *testing.T) {
	t.Setenv(config.EnvAPIKey, "")
	t.Setenv(config.EnvOAuthToken, "")
	t.Setenv(config.EnvBaseURL, "")
	t.Setenv(config.EnvProfile, "")
	t.Setenv(config.EnvBrandID, "")

	var (
		mu                sync.Mutex
		lastChallenge     string
		lastCallArgs      map[string]any
		validOAuthTokens  = map[string]bool{"oauth-tok-1": true, "oauth-tok-2": true}
		refreshedOnServer bool
	)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/workspace":
			if r.Header.Get("Authorization") != "Bearer sk-openapi-only-123456" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.WorkspaceResponse{
				Data: client.WorkspaceData{
					Workspace: client.Workspace{ID: "ws_1", Name: "Acme"},
					Brands:    []client.WorkspaceBrand{{ID: "b1", Name: "Acme Brand"}},
				},
			})

		case "/api/v1/workspace/credits":
			if r.Header.Get("Authorization") != "Bearer sk-openapi-only-123456" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.WorkspaceCreditsResponse{
				Data: client.WorkspaceCreditsData{
					WorkspaceID:      "ws_1",
					WorkspaceCredits: &client.WorkspaceCredit{Available: 5000},
				},
			})

		case "/.well-known/oauth-protected-resource/mcp":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(oauth.ProtectedResourceMetadata{
				Resource:               srv.URL + "/mcp",
				AuthorizationServers:   []string{srv.URL + "/geo"},
				ScopesSupported:        []string{"geo:read", "geo:write"},
				BearerMethodsSupported: []string{"header"},
			})

		case "/.well-known/oauth-authorization-server/geo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(oauth.AuthorizationServerMetadata{
				Issuer:                            srv.URL + "/geo",
				AuthorizationEndpoint:             srv.URL + "/geo/oauth/authorize",
				TokenEndpoint:                     srv.URL + "/geo/oauth/token",
				RegistrationEndpoint:              srv.URL + "/geo/oauth/register",
				ResponseTypesSupported:            []string{"code"},
				GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
				CodeChallengeMethodsSupported:     []string{"S256"},
				TokenEndpointAuthMethodsSupported: []string{"none"},
				ScopesSupported:                   []string{"geo:read", "geo:write"},
			})

		case "/geo/oauth/register":
			var req oauth.RegistrationRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(oauth.RegistrationResponse{
				ClientID:     "client_cli_1",
				RedirectURIs: req.RedirectURIs,
			})

		case "/geo/oauth/token":
			_ = r.ParseForm()
			w.Header().Set("Content-Type", "application/json")
			switch r.FormValue("grant_type") {
			case "authorization_code":
				sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
				gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
				mu.Lock()
				want := lastChallenge
				mu.Unlock()
				if gotChallenge != want {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(oauth.TokenResponse{
					AccessToken:  "oauth-tok-1",
					RefreshToken: "oauth-ref-1",
					TokenType:    "Bearer",
					ExpiresIn:    3600,
					Scope:        "geo:read geo:write",
				})
			case "refresh_token":
				mu.Lock()
				refreshedOnServer = true
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(oauth.TokenResponse{
					AccessToken:  "oauth-tok-2",
					RefreshToken: "oauth-ref-2",
					TokenType:    "Bearer",
					ExpiresIn:    3600,
					Scope:        "geo:read geo:write",
				})
			}

		case "/mcp":
			auth := r.Header.Get("Authorization")
			tok := strings.TrimPrefix(auth, "Bearer ")
			if strings.HasPrefix(tok, "sk-") {
				t.Errorf("/mcp unexpectedly received an OpenAPI key!")
			}
			mu.Lock()
			ok := validOAuthTokens[tok]
			mu.Unlock()
			if !ok {
				w.Header().Set("WWW-Authenticate",
					`Bearer resource_metadata="`+srv.URL+`/.well-known/oauth-protected-resource/mcp"`)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32000,"message":"expired","data":{"code":"AUTH_REQUIRED","message":"expired"}}}`))
				return
			}

			var rpc struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			w.Header().Set("Content-Type", "application/json")

			switch rpc.Method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"protocolVersion": mcpclient.ProtocolVersion,
						"serverInfo":      map[string]any{"name": "answerbit-geomcp", "version": "1.0.0"},
					},
				})
			case "tools/list":
				readTrue := true
				readFalse := false
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"tools": []mcpclient.Tool{
							{
								Name:        "list_workspaces",
								Description: "List authorized workspaces",
								InputSchema: json.RawMessage(`{"type":"object","properties":{"page":{"type":"object","description":"Pagination options"}}}`),
								Annotations: &mcpclient.ToolAnnotations{ReadOnlyHint: &readTrue},
							},
							{
								Name:        "manage_prompts",
								Description: "Prepare or commit prompt creation",
								InputSchema: json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["prepare","commit"]},"confirmation_token":{"type":"string","description":"Token from prepare"}}}`),
								Annotations: &mcpclient.ToolAnnotations{ReadOnlyHint: &readFalse},
							},
						},
					},
				})
			case "tools/call":
				var params struct {
					Name      string         `json:"name"`
					Arguments map[string]any `json:"arguments"`
				}
				_ = json.Unmarshal(rpc.Params, &params)
				mu.Lock()
				lastCallArgs = params.Arguments
				mu.Unlock()

				if params.Name == "manage_prompts" && params.Arguments["action"] == "prepare" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpc.ID,
						"result": map[string]any{
							"structuredContent": map[string]any{
								"status":             "prepared",
								"confirmation_token": "tok_confirm_789",
							},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"tool":   params.Name,
							"status": "committed",
						},
					},
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfgDir := t.TempDir()
	execWithBrowser := func(stdin string, args ...string) (string, string, error) {
		var outBuf, errBuf bytes.Buffer
		f := &Factory{
			IO: output.IOStreams{
				In:     strings.NewReader(stdin),
				Out:    &outBuf,
				ErrOut: &errBuf,
			},
			ConfigDir:    cfgDir,
			HTTPClient:   srv.Client(),
			StreamClient: srv.Client(),
			OpenBrowser: func(authURL string) error {
				parsed, err := url.Parse(authURL)
				if err != nil {
					return err
				}
				q := parsed.Query()
				mu.Lock()
				lastChallenge = q.Get("code_challenge")
				mu.Unlock()
				cb := q.Get("redirect_uri") + "?code=ok_code&state=" + url.QueryEscape(q.Get("state"))
				go func() {
					resp, err := http.Get(cb)
					if err == nil {
						_ = resp.Body.Close()
					}
				}()
				return nil
			},
		}
		cmd := NewRootCommand(f)
		cmd.SetArgs(args)
		err := cmd.ExecuteContext(context.Background())
		return outBuf.String(), errBuf.String(), err
	}

	// 1. Login with OpenAPI key first, then login with OAuth on the same profile.
	if _, _, err := execWithBrowser("", "auth", "login", "--base-url", srv.URL, "--api-key", "sk-openapi-only-123456"); err != nil {
		t.Fatalf("api-key login failed: %v", err)
	}
	oauthOut, _, err := execWithBrowser("", "auth", "login", "--oauth", "--base-url", srv.URL)
	if err != nil {
		t.Fatalf("oauth login failed: %v", err)
	}
	if !strings.Contains(oauthOut, "answerbit-geomcp") {
		t.Fatalf("expected MCP server in oauth login output, got: %s", oauthOut)
	}

	// 2. Both credentials coexist and doctor passes both checks.
	docOut, _, err := execWithBrowser("", "doctor", "--json")
	if err != nil || !strings.Contains(docOut, `"ok": true`) || !strings.Contains(docOut, `"mcp_endpoint"`) {
		t.Fatalf("doctor failed: err=%v out=%s", err, docOut)
	}

	// 3. Dynamic tools listing, filtering, and schema inspection.
	toolsOut, _, err := execWithBrowser("", "tools", "--write-only")
	if err != nil || !strings.Contains(toolsOut, "manage_prompts") || strings.Contains(toolsOut, "list_workspaces") {
		t.Fatalf("tools --write-only unexpected: err=%v out=%s", err, toolsOut)
	}
	schemaOut, _, err := execWithBrowser("", "schema", "manage_prompts")
	if err != nil || !strings.Contains(schemaOut, "confirmation_token") || !strings.Contains(schemaOut, "prepare|commit") {
		t.Fatalf("schema output unexpected: err=%v out=%s", err, schemaOut)
	}

	// 4. Call with --input-file + --arg dot paths + prepare/commit write flow.
	inputFile := filepath.Join(t.TempDir(), "args.json")
	if err := os.WriteFile(inputFile, []byte(`{"brand_id":"2075208852843794432"}`), 0o600); err != nil {
		t.Fatalf("write input file: %v", err)
	}
	prepOut, prepErr, err := execWithBrowser("",
		"call", "manage_prompts",
		"--input-file", inputFile,
		"--arg", "action=prepare",
		"--arg", "page.limit=10",
		"--arg", "snowflake=2075208852843794432",
	)
	if err != nil {
		t.Fatalf("call prepare failed: %v", err)
	}
	if !strings.Contains(prepOut, "tok_confirm_789") {
		t.Fatalf("expected confirmation_token in stdout, got: %s", prepOut)
	}
	if !strings.Contains(prepErr, "answerbit call manage_prompts --arg action=commit --arg confirmation_token=tok_confirm_789") {
		t.Fatalf("expected commit guidance on stderr, got: %s", prepErr)
	}
	mu.Lock()
	gotPage, _ := lastCallArgs["page"].(map[string]any)
	gotSnowflake := lastCallArgs["snowflake"]
	mu.Unlock()
	if gotPage == nil || gotPage["limit"] != float64(10) {
		t.Fatalf("expected nested page.limit=10, got %+v", lastCallArgs)
	}
	if gotSnowflake != "2075208852843794432" {
		t.Fatalf("expected 19-digit snowflake ID preserved as string, got %T (%v)", gotSnowflake, gotSnowflake)
	}

	// 5. Commit write action using returned confirmation_token.
	commitOut, _, err := execWithBrowser("",
		"call", "manage_prompts", "--arg", "action=commit", "--arg", "confirmation_token=tok_confirm_789")
	if err != nil || !strings.Contains(commitOut, `"committed"`) {
		t.Fatalf("call commit failed: err=%v out=%s", err, commitOut)
	}

	// 6. Force token expiry on disk and verify automatic refresh persists rotated token.
	store := config.NewStore(cfgDir)
	cfg, _ := store.Load()
	cfg.Profiles["default"].OAuth.ExpiresAt = time.Now().UTC().Add(-time.Minute)
	_ = store.Save(cfg)

	if _, _, err := execWithBrowser("", "tools", "--json"); err != nil {
		t.Fatalf("tools after token expiry failed: %v", err)
	}
	mu.Lock()
	didRefresh := refreshedOnServer
	mu.Unlock()
	if !didRefresh {
		t.Fatal("expected CLI to auto-refresh expired OAuth token")
	}
	cfgAfter, _ := store.Load()
	if cfgAfter.Profiles["default"].OAuth.AccessToken != "oauth-tok-2" ||
		cfgAfter.Profiles["default"].APIKey != "sk-openapi-only-123456" {
		t.Fatalf("expected rotated OAuth token persisted while preserving APIKey: %+v", cfgAfter.Profiles["default"])
	}

	// 7. Logout --oauth clears only OAuth and preserves OpenAPI key.
	if _, _, err := execWithBrowser("", "auth", "logout", "--oauth"); err != nil {
		t.Fatalf("auth logout --oauth failed: %v", err)
	}
	cfgFinal, _ := store.Load()
	if cfgFinal.Profiles["default"].OAuth != nil || cfgFinal.Profiles["default"].APIKey != "sk-openapi-only-123456" {
		t.Fatalf("expected --oauth logout to preserve APIKey, got %+v", cfgFinal.Profiles["default"])
	}
}
