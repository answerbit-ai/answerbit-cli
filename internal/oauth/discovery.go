package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const maxDiscoveryBodyBytes = 1 << 20

var resourceMetadataPattern = regexp.MustCompile(`(?i)resource_metadata="([^"]+)"`)

// ProtectedResourceMetadata represents RFC 9728 OAuth protected resource metadata.
type ProtectedResourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

// AuthorizationServerMetadata represents RFC 8414 OAuth authorization server metadata.
type AuthorizationServerMetadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	ScopesSupported                   []string `json:"scopes_supported"`
}

// DiscoveryResult combines protected resource and authorization server metadata for /mcp.
type DiscoveryResult struct {
	Resource ProtectedResourceMetadata
	Server   AuthorizationServerMetadata
}

// Discover resolves RFC 9728 protected resource metadata and RFC 8414 authorization server metadata
// for <baseURL>/mcp.
func Discover(ctx context.Context, httpClient *http.Client, baseURL string) (*DiscoveryResult, error) {
	if httpClient == nil {
		httpClient = defaultHTTPClient()
	}
	base, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return nil, fmt.Errorf("invalid base URL %q", baseURL)
	}

	prmURLs := buildProtectedResourceCandidates(ctx, httpClient, base)
	var prm ProtectedResourceMetadata
	var prmErr error
	foundPRM := false
	for _, candidate := range prmURLs {
		if err := fetchJSON(ctx, httpClient, candidate, &prm); err == nil &&
			len(prm.AuthorizationServers) > 0 {
			foundPRM = true
			break
		} else {
			prmErr = err
		}
	}
	if !foundPRM {
		return nil, fmt.Errorf("discover OAuth protected resource metadata: %w", prmErr)
	}

	issuerRaw := strings.TrimSpace(prm.AuthorizationServers[0])
	asURLs, err := buildAuthServerCandidates(issuerRaw)
	if err != nil {
		return nil, err
	}
	var asMeta AuthorizationServerMetadata
	var asErr error
	foundAS := false
	for _, candidate := range asURLs {
		if err := fetchJSON(ctx, httpClient, candidate, &asMeta); err == nil &&
			asMeta.AuthorizationEndpoint != "" && asMeta.TokenEndpoint != "" {
			foundAS = true
			break
		} else {
			asErr = err
		}
	}
	if !foundAS {
		return nil, fmt.Errorf("discover OAuth authorization server metadata for %s: %w", issuerRaw, asErr)
	}
	if len(asMeta.CodeChallengeMethodsSupported) > 0 &&
		!slices.Contains(asMeta.CodeChallengeMethodsSupported, "S256") {
		return nil, fmt.Errorf("authorization server %s does not advertise PKCE S256", asMeta.Issuer)
	}
	return &DiscoveryResult{
		Resource: prm,
		Server:   asMeta,
	}, nil
}

func buildProtectedResourceCandidates(ctx context.Context, httpClient *http.Client, base *url.URL) []string {
	candidates := make([]string, 0, 3)
	// Probe POST /mcp first to honor an explicit RFC 9728 WWW-Authenticate resource_metadata hint.
	mcpURL := base.String() + "/mcp"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, strings.NewReader("{}"))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if resp, rerr := httpClient.Do(req); rerr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if challenge := resp.Header.Get("WWW-Authenticate"); challenge != "" {
				if match := resourceMetadataPattern.FindStringSubmatch(challenge); len(match) == 2 {
					if hint := strings.TrimSpace(match[1]); hint != "" {
						candidates = append(candidates, hint)
					}
				}
			}
		}
	}

	origin := base.Scheme + "://" + base.Host
	fallbacks := []string{
		origin + "/.well-known/oauth-protected-resource/mcp",
		origin + "/.well-known/oauth-protected-resource",
	}
	for _, fb := range fallbacks {
		if !slices.Contains(candidates, fb) {
			candidates = append(candidates, fb)
		}
	}
	return candidates
}

// buildAuthServerCandidates follows RFC 8414 section 3 (insertion before issuer path) plus
// appended-path and root fallbacks for compatibility.
func buildAuthServerCandidates(issuerRaw string) ([]string, error) {
	parsed, err := url.Parse(strings.TrimRight(issuerRaw, "/"))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return nil, fmt.Errorf("invalid OAuth issuer %q", issuerRaw)
	}
	origin := parsed.Scheme + "://" + parsed.Host
	path := strings.TrimRight(parsed.Path, "/")
	candidates := make([]string, 0, 3)
	if path != "" {
		candidates = append(candidates,
			origin+"/.well-known/oauth-authorization-server"+path,
			origin+path+"/.well-known/oauth-authorization-server",
		)
	}
	root := origin + "/.well-known/oauth-authorization-server"
	if !slices.Contains(candidates, root) {
		candidates = append(candidates, root)
	}
	return candidates, nil
}

func fetchJSON(ctx context.Context, httpClient *http.Client, targetURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return fmt.Errorf("create request %s: %w", targetURL, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", targetURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryBodyBytes))
	if err != nil {
		return fmt.Errorf("read %s: %w", targetURL, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GET %s returned HTTP %d", targetURL, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode %s: %w", targetURL, err)
	}
	return nil
}
