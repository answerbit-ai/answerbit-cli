// Package cli implements the Answerbit Cobra command tree and command options.
package cli

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/mcpclient"
	"github.com/answerbit-ai/answerbit-cli/internal/oauth"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/runner"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
)

// GlobalFlags holds persistent flags shared across all CLI commands.
type GlobalFlags struct {
	Profile string
	BaseURL string
	JSON    bool
	Quiet   bool
	Verbose bool
}

// Factory wires shared dependencies into every CLI command without package-level globals.
type Factory struct {
	IO           output.IOStreams
	ConfigDir    string
	Flags        GlobalFlags
	HTTPClient   *http.Client
	StreamClient *http.Client
	OpenBrowser  func(string) error
}

// NewDefaultFactory builds a Factory backed by process stdio and default XDG config directories.
func NewDefaultFactory() (*Factory, error) {
	dir, err := config.DefaultDir()
	if err != nil {
		return nil, err
	}
	return &Factory{
		IO:        output.DefaultIOStreams(),
		ConfigDir: dir,
	}, nil
}

// ConfigStore returns the configuration store for this factory.
func (f *Factory) ConfigStore() *config.Store {
	return config.NewStore(f.ConfigDir)
}

// StateStore returns the local thread and receipt state store for this factory.
func (f *Factory) StateStore() *state.Store {
	return state.NewStore(f.ConfigDir)
}

// ResolveConfig merges global flags, environment variables, saved profiles, and defaults.
func (f *Factory) ResolveConfig(extra config.Overrides) (config.Resolved, error) {
	ov := config.Overrides{
		Profile:     firstNonEmpty(extra.Profile, f.Flags.Profile),
		BaseURL:     firstNonEmpty(extra.BaseURL, f.Flags.BaseURL),
		APIKey:      extra.APIKey,
		RunnerToken: extra.RunnerToken,
		BrandID:     extra.BrandID,
	}
	resolved, err := f.ConfigStore().Resolve(ov)
	if err != nil {
		return config.Resolved{}, exitcode.Wrap(exitcode.Usage, err.Error(), err)
	}
	return resolved, nil
}

// NewClient constructs a configured OpenAPI v1 client using resolved settings.
func (f *Factory) NewClient(resolved config.Resolved) (*client.Client, error) {
	return client.New(client.Options{
		BaseURL:      resolved.BaseURL,
		APIKey:       resolved.APIKey,
		HTTPClient:   f.HTTPClient,
		StreamClient: f.StreamClient,
	})
}

// NewRunnerClient constructs a /runner/v1/* client authenticated with a device Runner Token (artk_...).
func (f *Factory) NewRunnerClient(resolved config.Resolved) (*client.Client, error) {
	if strings.TrimSpace(resolved.RunnerToken) == "" {
		return nil, exitcode.WithHint(
			exitcode.Auth,
			"no Runner device token configured",
			"run `answerbit runner join --token <pairing_code>` or set ANSWERBIT_RUNNER_TOKEN",
		)
	}
	return client.New(client.Options{
		BaseURL:           resolved.BaseURL,
		APIKey:            resolved.RunnerToken,
		AllowedPathPrefix: "/runner/v1",
		HTTPClient:        f.HTTPClient,
		StreamClient:      f.StreamClient,
	})
}

// NewAnonymousRunnerClient constructs an unauthenticated /runner/v1/* client for pairing code exchange.
func (f *Factory) NewAnonymousRunnerClient(resolved config.Resolved) (*client.Client, error) {
	return client.New(client.Options{
		BaseURL:           resolved.BaseURL,
		AllowAnonymous:    true,
		AllowedPathPrefix: "/runner/v1",
		HTTPClient:        f.HTTPClient,
		StreamClient:      f.StreamClient,
	})
}

// NewMCPClient constructs an OAuth-authenticated Streamable HTTP MCP client for /mcp.
// It automatically refreshes expiring tokens and persists rotated credentials to config.json.
func (f *Factory) NewMCPClient(resolved config.Resolved) (*mcpclient.Client, error) {
	if resolved.OAuth == nil || (strings.TrimSpace(resolved.OAuth.AccessToken) == "" &&
		strings.TrimSpace(resolved.OAuth.RefreshToken) == "") {
		return nil, exitcode.WithHint(
			exitcode.Auth,
			"no OAuth token configured for Answerbit MCP",
			"run `answerbit auth login --oauth` or set ANSWERBIT_OAUTH_TOKEN",
		)
	}

	var (
		mu    sync.Mutex
		creds = resolved.OAuth.Clone()
	)
	isProfileBacked := strings.HasPrefix(resolved.OAuthSource, "profile:")
	provider := func(ctx context.Context, forceRefresh bool) (string, error) {
		mu.Lock()
		defer mu.Unlock()

		needsRefresh := forceRefresh || creds.IsExpired(time.Now().UTC(), 60*time.Second)
		if !needsRefresh && strings.TrimSpace(creds.AccessToken) != "" {
			return creds.AccessToken, nil
		}
		if strings.TrimSpace(creds.RefreshToken) == "" {
			if forceRefresh || strings.TrimSpace(creds.AccessToken) == "" {
				return "", exitcode.WithHint(
					exitcode.Auth,
					"OAuth access token is expired and cannot be refreshed automatically",
					"run `answerbit auth login --oauth` to sign in again",
				)
			}
			return creds.AccessToken, nil
		}

		refreshed, err := oauth.Refresh(ctx, f.HTTPClient, creds, resolved.BaseURL)
		if err != nil {
			return "", exitcode.WithHint(
				exitcode.Auth,
				"refresh OAuth token: "+err.Error(),
				"run `answerbit auth login --oauth` to sign in again",
			)
		}
		creds = refreshed
		if isProfileBacked {
			_ = f.ConfigStore().SaveProfileOAuth(resolved.Profile, resolved.BaseURL, creds)
		}
		return creds.AccessToken, nil
	}

	return mcpclient.New(mcpclient.Options{
		BaseURL:       resolved.BaseURL,
		TokenProvider: provider,
		HTTPClient:    f.HTTPClient,
	})
}

// NewRunner constructs a configured agent runner service using resolved settings.
func (f *Factory) NewRunner(extra config.Overrides) (*runner.Service, error) {
	resolved, err := f.ResolveConfig(extra)
	if err != nil {
		return nil, err
	}
	apiClient, err := f.NewClient(resolved)
	if err != nil {
		return nil, err
	}
	return &runner.Service{
		Client:   apiClient,
		State:    f.StateStore(),
		Resolved: resolved,
	}, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
