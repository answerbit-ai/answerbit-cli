package oauth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDiscoveryBrowserLoginRemoteLoginAndRefresh(t *testing.T) {
	var (
		lastCodeChallenge string
		lastRedirectURI   string
		lastClientID      string
	)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate",
				`Bearer resource_metadata="`+srv.URL+`/.well-known/oauth-protected-resource/mcp"`)
			w.WriteHeader(http.StatusUnauthorized)
		case "/.well-known/oauth-protected-resource/mcp":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ProtectedResourceMetadata{
				Resource:               srv.URL + "/mcp",
				AuthorizationServers:   []string{srv.URL + "/geo"},
				ScopesSupported:        []string{"geo:read", "geo:write"},
				BearerMethodsSupported: []string{"header"},
			})
		case "/.well-known/oauth-authorization-server/geo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(AuthorizationServerMetadata{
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
			var req RegistrationRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			lastClientID = "cli_registered_1"
			lastRedirectURI = req.RedirectURIs[0]
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(RegistrationResponse{
				ClientID:     lastClientID,
				RedirectURIs: req.RedirectURIs,
				ClientName:   req.ClientName,
			})
		case "/geo/oauth/token":
			_ = r.ParseForm()
			grant := r.FormValue("grant_type")
			w.Header().Set("Content-Type", "application/json")
			switch grant {
			case "authorization_code":
				verifier := r.FormValue("code_verifier")
				sum := sha256.Sum256([]byte(verifier))
				gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
				if gotChallenge != lastCodeChallenge {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"PKCE mismatch"}`))
					return
				}
				if r.FormValue("client_id") != lastClientID || r.FormValue("redirect_uri") != lastRedirectURI {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
					return
				}
				_ = json.NewEncoder(w).Encode(TokenResponse{
					AccessToken:  "oauth-access-1",
					RefreshToken: "oauth-refresh-1",
					TokenType:    "Bearer",
					ExpiresIn:    3600,
					Scope:        "geo:read geo:write",
				})
			case "refresh_token":
				if r.FormValue("refresh_token") != "oauth-refresh-1" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
					return
				}
				_ = json.NewEncoder(w).Encode(TokenResponse{
					AccessToken:  "oauth-access-2",
					RefreshToken: "oauth-refresh-2",
					TokenType:    "Bearer",
					ExpiresIn:    7200,
					Scope:        "geo:read geo:write",
				})
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Browser PKCE flow: simulate browser hitting the local callback URL immediately.
	var errOut bytes.Buffer
	creds, err := Login(context.Background(), LoginOptions{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
		ErrOut:     &errOut,
		OpenBrowser: func(authURL string) error {
			parsed, err := url.Parse(authURL)
			if err != nil {
				return err
			}
			q := parsed.Query()
			lastCodeChallenge = q.Get("code_challenge")
			cb := q.Get("redirect_uri") + "?code=auth_code_123&state=" + url.QueryEscape(q.Get("state"))
			go func() {
				resp, err := http.Get(cb)
				if err == nil {
					_ = resp.Body.Close()
				}
			}()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("browser OAuth login failed: %v", err)
	}
	if creds.AccessToken != "oauth-access-1" || creds.RefreshToken != "oauth-refresh-1" || creds.Scope != "geo:read geo:write" {
		t.Fatalf("unexpected credentials: %+v", creds)
	}

	// 2. Refresh token flow rotates access and refresh tokens.
	refreshed, err := Refresh(context.Background(), srv.Client(), creds, srv.URL)
	if err != nil {
		t.Fatalf("OAuth refresh failed: %v", err)
	}
	if refreshed.AccessToken != "oauth-access-2" || refreshed.RefreshToken != "oauth-refresh-2" {
		t.Fatalf("unexpected refreshed credentials: %+v", refreshed)
	}

	// 3. ParseCallbackInput validates state and rejects errors.
	if code, err := ParseCallbackInput("http://127.0.0.1:8787/callback?code=abc&state=s1", "s1"); err != nil || code != "abc" {
		t.Fatalf("expected code abc, got %q err=%v", code, err)
	}
	if _, err := ParseCallbackInput("http://127.0.0.1:8787/callback?code=abc&state=wrong", "s1"); err == nil {
		t.Fatal("expected state mismatch error")
	}
	if _, err := ParseCallbackInput("http://127.0.0.1:8787/callback?error=access_denied", "s1"); err == nil {
		t.Fatal("expected OAuth error rejection")
	}
	if code, err := ParseCallbackInput("raw_code_only", "s1"); err != nil || code != "raw_code_only" {
		t.Fatalf("expected bare code accepted, got %q err=%v", code, err)
	}
	if !strings.Contains(errOut.String(), "Waiting for callback") {
		t.Fatalf("expected callback wait prompt on stderr, got %q", errOut.String())
	}

	okHTML := renderCallbackHTML(true, "Done")
	if !strings.Contains(okHTML, "Answerbit") || !strings.Contains(okHTML, "replaceState") {
		t.Fatalf("unexpected success callback HTML: %s", okHTML)
	}
	errHTML := renderCallbackHTML(false, `<script>alert(1)</script>`)
	if strings.Contains(errHTML, "<script>alert(1)</script>") {
		t.Fatalf("callback HTML failed to escape error detail: %s", errHTML)
	}
}
