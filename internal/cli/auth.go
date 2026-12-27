package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/oauth"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

func newAuthCommand(f *Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "auth",
		GroupID: groupSetup,
		Short:   "Manage Answerbit OpenAPI keys, MCP OAuth 2.1 tokens, and profiles",
	}
	cmd.AddCommand(
		newAuthLoginCommand(f),
		newAuthStatusCommand(f),
		newAuthSwitchCommand(f),
		newAuthLogoutCommand(f),
	)
	return cmd
}

type authLoginOptions struct {
	factory     *Factory
	apiKey      string
	apiKeyStdin bool
	brandID     string
	oauthMode   bool
	remote      bool
	noBrowser   bool
	scope       string
	noVerify    bool
}

func newAuthLoginCommand(f *Factory) *cobra.Command {
	opts := &authLoginOptions{factory: f}
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Authenticate with an OpenAPI key (/api/v1/*) or OAuth 2.1 (/mcp)",
		Long: "Configure credentials for Answerbit CLI:\n" +
			"  • OpenAPI key (--api-key / --api-key-stdin): used exclusively for /api/v1/* (run, runs, workspace, credits)\n" +
			"  • OAuth 2.1 (--oauth [--remote]): used exclusively for /mcp (tools, schema, call)",
		Example: "  answerbit auth login --api-key sk-...\n" +
			"  echo \"$ANSWERBIT_API_KEY\" | answerbit auth login --api-key-stdin\n" +
			"  answerbit auth login --oauth\n" +
			"  answerbit auth login --oauth --remote\n" +
			"  answerbit auth login --profile staging --base-url https://staging.example.com --oauth",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.complete(); err != nil {
				return err
			}
			if err := opts.validate(); err != nil {
				return err
			}
			return opts.run(cmd.Context())
		},
	}

	cmd.Flags().StringVar(&opts.apiKey, "api-key", "", "OpenAPI key (sk-...) for /api/v1/* requests")
	cmd.Flags().BoolVar(&opts.apiKeyStdin, "api-key-stdin", false, "Read the OpenAPI key from stdin")
	cmd.Flags().StringVar(&opts.brandID, "brand", "", "Default brand ID for this profile")
	cmd.Flags().BoolVar(&opts.oauthMode, "oauth", false, "Authenticate via OAuth 2.1 PKCE for /mcp")
	cmd.Flags().BoolVar(&opts.remote, "remote", false, "Use headless copy-paste callback flow (with --oauth)")
	cmd.Flags().BoolVar(&opts.noBrowser, "no-browser", false, "Do not launch a local browser automatically (with --oauth)")
	cmd.Flags().StringVar(&opts.scope, "scope", "", "Space- or comma-separated OAuth scopes (defaults to server scopes)")
	cmd.Flags().BoolVar(&opts.noVerify, "no-verify", false, "Save credentials without verifying connectivity")
	return cmd
}

func (o *authLoginOptions) complete() error {
	if o.apiKeyStdin {
		raw, err := io.ReadAll(io.LimitReader(o.factory.IO.In, 4096))
		if err != nil {
			return exitcode.Wrap(exitcode.Usage, "read API key from stdin", err)
		}
		o.apiKey = strings.TrimSpace(string(raw))
	} else {
		o.apiKey = strings.TrimSpace(o.apiKey)
	}
	o.brandID = strings.TrimSpace(o.brandID)
	o.scope = strings.TrimSpace(o.scope)
	return nil
}

func (o *authLoginOptions) validate() error {
	hasAPIKey := o.apiKey != "" || o.apiKeyStdin
	if o.oauthMode && hasAPIKey {
		return exitcode.New(exitcode.Usage, "--oauth and --api-key/--api-key-stdin cannot be combined in one command")
	}
	if !o.oauthMode && (o.remote || o.noBrowser || o.scope != "") {
		return exitcode.New(exitcode.Usage, "--remote, --no-browser, and --scope require --oauth")
	}
	if !o.oauthMode && o.apiKey == "" {
		return exitcode.WithHint(
			exitcode.Usage,
			"an authentication method is required",
			"pass --api-key <key> (or --api-key-stdin) for OpenAPI/Agent, or --oauth for MCP",
		)
	}
	return nil
}

func (o *authLoginOptions) run(ctx context.Context) error {
	store := o.factory.ConfigStore()
	cfg, err := store.Load()
	if err != nil {
		return err
	}
	profileName := firstNonEmpty(
		strings.TrimSpace(o.factory.Flags.Profile),
		strings.TrimSpace(os.Getenv(config.EnvProfile)),
		strings.TrimSpace(cfg.CurrentProfile),
		config.DefaultProfile,
	)
	if err := config.ValidateProfileName(profileName); err != nil {
		return exitcode.Wrap(exitcode.Usage, err.Error(), err)
	}

	existing := cfg.Profiles[profileName]
	baseURL := firstNonEmpty(
		strings.TrimSpace(o.factory.Flags.BaseURL),
		strings.TrimSpace(os.Getenv(config.EnvBaseURL)),
	)
	if baseURL == "" && existing != nil {
		baseURL = existing.BaseURL
	}
	if baseURL == "" {
		baseURL = config.DefaultBaseURL
	}
	normalizedURL, err := config.NormalizeBaseURL(baseURL)
	if err != nil {
		return exitcode.Wrap(exitcode.Usage, err.Error(), err)
	}

	if o.oauthMode {
		return o.runOAuthLogin(ctx, store, cfg, profileName, normalizedURL, existing)
	}
	return o.runAPIKeyLogin(ctx, store, cfg, profileName, normalizedURL, existing)
}

func (o *authLoginOptions) runAPIKeyLogin(
	ctx context.Context,
	store *config.Store,
	cfg *config.File,
	profileName, normalizedURL string,
	existing *config.Profile,
) error {
	defaultBrand := o.brandID
	if defaultBrand == "" && existing != nil {
		defaultBrand = existing.DefaultBrandID
	}
	var preservedOAuth *config.OAuthCredentials
	if existing != nil {
		preservedOAuth = existing.OAuth.Clone()
	}

	var workspace *client.WorkspaceData
	if !o.noVerify {
		apiClient, err := o.factory.NewClient(config.Resolved{
			Profile: profileName,
			BaseURL: normalizedURL,
			APIKey:  o.apiKey,
		})
		if err != nil {
			return err
		}
		resp, err := apiClient.GetWorkspace(ctx)
		if err != nil {
			return err
		}
		workspace = &resp.Data
		if defaultBrand == "" && len(workspace.Brands) == 1 {
			defaultBrand = workspace.Brands[0].ID
		}
	}

	cfg.CurrentProfile = profileName
	cfg.Profiles[profileName] = &config.Profile{
		BaseURL:        normalizedURL,
		APIKey:         o.apiKey,
		DefaultBrandID: defaultBrand,
		OAuth:          preservedOAuth,
	}
	if err := store.Save(cfg); err != nil {
		return err
	}

	type loginResult struct {
		Profile        string `json:"profile"`
		BaseURL        string `json:"base_url"`
		APIKeyMasked   string `json:"api_key_masked"`
		DefaultBrandID string `json:"default_brand_id,omitempty"`
		Verified       bool   `json:"verified"`
		WorkspaceID    string `json:"workspace_id,omitempty"`
		WorkspaceName  string `json:"workspace_name,omitempty"`
		BrandCount     int    `json:"brand_count,omitempty"`
		ConfigPath     string `json:"config_path"`
	}
	res := loginResult{
		Profile:        profileName,
		BaseURL:        normalizedURL,
		APIKeyMasked:   config.MaskSecret(o.apiKey),
		DefaultBrandID: defaultBrand,
		Verified:       workspace != nil,
		ConfigPath:     store.Path(),
	}
	if workspace != nil {
		res.WorkspaceID = workspace.Workspace.ID
		res.WorkspaceName = workspace.Workspace.Name
		res.BrandCount = len(workspace.Brands)
	}

	if o.factory.Flags.JSON {
		return output.WriteJSON(o.factory.IO.Out, res)
	}
	theme := output.NewTheme(output.ColorEnabled(o.factory.IO.IsOutTTY))
	_, _ = fmt.Fprintf(o.factory.IO.Out, "%s Logged in to profile %q %s\n",
		theme.Success(output.IconSuccess), res.Profile, theme.Muted("("+res.BaseURL+")"))
	pairs := []output.KV{
		{Key: "API key", Value: res.APIKeyMasked},
	}
	if workspace != nil {
		pairs = append(pairs, output.KV{
			Key: "Workspace",
			Value: fmt.Sprintf("%s (%s), %d accessible brand(s)",
				workspace.Workspace.Name, workspace.Workspace.ID, len(workspace.Brands)),
		})
	}
	if res.DefaultBrandID != "" {
		pairs = append(pairs, output.KV{Key: "Default brand", Value: res.DefaultBrandID})
	}
	return output.RenderKeyValues(o.factory.IO, pairs)
}

func (o *authLoginOptions) runOAuthLogin(
	ctx context.Context,
	store *config.Store,
	cfg *config.File,
	profileName, normalizedURL string,
	existing *config.Profile,
) error {
	var scopes []string
	if o.scope != "" {
		for _, part := range strings.FieldsFunc(o.scope, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t'
		}) {
			if s := strings.TrimSpace(part); s != "" {
				scopes = append(scopes, s)
			}
		}
	}

	creds, err := oauth.Login(ctx, oauth.LoginOptions{
		BaseURL:     normalizedURL,
		Scopes:      scopes,
		Remote:      o.remote,
		NoBrowser:   o.noBrowser,
		HTTPClient:  o.factory.HTTPClient,
		In:          o.factory.IO.In,
		ErrOut:      o.factory.IO.ErrOut,
		OpenBrowser: o.factory.OpenBrowser,
	})
	if err != nil {
		return exitcode.Wrap(exitcode.Auth, err.Error(), err)
	}

	var mcpServer string
	if !o.noVerify {
		mc, merr := o.factory.NewMCPClient(config.Resolved{
			Profile:     profileName,
			BaseURL:     normalizedURL,
			OAuth:       creds,
			OAuthSource: "profile:" + profileName,
		})
		if merr != nil {
			return merr
		}
		info, ierr := mc.Initialize(ctx)
		if ierr != nil {
			return ierr
		}
		mcpServer = strings.TrimSpace(info.ServerName + " " + info.ServerVersion)
	}

	prof := &config.Profile{
		BaseURL: normalizedURL,
		OAuth:   creds,
	}
	if existing != nil {
		prof.APIKey = existing.APIKey
		prof.DefaultBrandID = existing.DefaultBrandID
	}
	cfg.CurrentProfile = profileName
	cfg.Profiles[profileName] = prof
	if err := store.Save(cfg); err != nil {
		return err
	}

	type oauthLoginResult struct {
		Profile           string `json:"profile"`
		BaseURL           string `json:"base_url"`
		AccessTokenMasked string `json:"access_token_masked"`
		HasRefreshToken   bool   `json:"has_refresh_token"`
		Scope             string `json:"scope,omitempty"`
		ExpiresAt         string `json:"expires_at,omitempty"`
		MCPServer         string `json:"mcp_server,omitempty"`
		ConfigPath        string `json:"config_path"`
	}
	res := oauthLoginResult{
		Profile:           profileName,
		BaseURL:           normalizedURL,
		AccessTokenMasked: config.MaskSecret(creds.AccessToken),
		HasRefreshToken:   creds.RefreshToken != "",
		Scope:             creds.Scope,
		MCPServer:         mcpServer,
		ConfigPath:        store.Path(),
	}
	if !creds.ExpiresAt.IsZero() {
		res.ExpiresAt = creds.ExpiresAt.UTC().Format(time.RFC3339)
	}

	if o.factory.Flags.JSON {
		return output.WriteJSON(o.factory.IO.Out, res)
	}
	theme := output.NewTheme(output.ColorEnabled(o.factory.IO.IsOutTTY))
	_, _ = fmt.Fprintf(o.factory.IO.Out, "%s Authorized Answerbit MCP for profile %q %s\n",
		theme.Success(output.IconSuccess), res.Profile, theme.Muted("("+res.BaseURL+"/mcp)"))
	pairs := []output.KV{
		{Key: "OAuth Token", Value: res.AccessTokenMasked},
	}
	if res.Scope != "" {
		pairs = append(pairs, output.KV{Key: "Scope", Value: res.Scope})
	}
	if res.ExpiresAt != "" {
		pairs = append(pairs, output.KV{Key: "Expires At", Value: res.ExpiresAt})
	}
	if res.MCPServer != "" {
		pairs = append(pairs, output.KV{Key: "MCP Server", Value: res.MCPServer})
	}
	return output.RenderKeyValues(o.factory.IO, pairs)
}

type authStatusOptions struct {
	factory *Factory
	verify  bool
}

func newAuthStatusCommand(f *Factory) *cobra.Command {
	opts := &authStatusOptions{factory: f}
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show active profile, endpoint, OpenAPI key, and MCP OAuth status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return opts.run(cmd.Context())
		},
	}
	cmd.Flags().BoolVar(&opts.verify, "verify", false, "Verify configured credentials against /api/v1/workspace and /mcp")
	return cmd
}

func (o *authStatusOptions) run(ctx context.Context) error {
	resolved, err := o.factory.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}

	cfgFile, _ := o.factory.ConfigStore().Load()
	var profiles []string
	if cfgFile != nil {
		profiles = cfgFile.ProfileNames()
	}

	type statusView struct {
		Profile            string   `json:"profile"`
		Profiles           []string `json:"profiles,omitempty"`
		BaseURL            string   `json:"base_url"`
		BaseURLSource      string   `json:"base_url_source"`
		Authenticated      bool     `json:"authenticated"`
		APIKeyMasked       string   `json:"api_key_masked,omitempty"`
		APIKeySource       string   `json:"api_key_source,omitempty"`
		OAuthAuthenticated bool     `json:"oauth_authenticated"`
		OAuthTokenMasked   string   `json:"oauth_token_masked,omitempty"`
		OAuthSource        string   `json:"oauth_source,omitempty"`
		OAuthScope         string   `json:"oauth_scope,omitempty"`
		OAuthExpiresAt     string   `json:"oauth_expires_at,omitempty"`
		OAuthRefreshable   bool     `json:"oauth_refreshable,omitempty"`
		DefaultBrandID     string   `json:"default_brand_id,omitempty"`
		BrandSource        string   `json:"brand_source,omitempty"`
		ConfigPath         string   `json:"config_path"`
		Verified           bool     `json:"verified,omitempty"`
		WorkspaceID        string   `json:"workspace_id,omitempty"`
		WorkspaceName      string   `json:"workspace_name,omitempty"`
		MCPVerified        bool     `json:"mcp_verified,omitempty"`
		MCPServer          string   `json:"mcp_server,omitempty"`
	}

	view := statusView{
		Profile:        resolved.Profile,
		Profiles:       profiles,
		BaseURL:        resolved.BaseURL,
		BaseURLSource:  resolved.BaseURLSource,
		Authenticated:  resolved.APIKey != "",
		APIKeyMasked:   config.MaskSecret(resolved.APIKey),
		APIKeySource:   resolved.APIKeySource,
		DefaultBrandID: resolved.DefaultBrandID,
		BrandSource:    resolved.BrandSource,
		ConfigPath:     o.factory.ConfigStore().Path(),
	}
	if resolved.OAuth != nil && (resolved.OAuth.AccessToken != "" || resolved.OAuth.RefreshToken != "") {
		view.OAuthAuthenticated = true
		view.OAuthTokenMasked = config.MaskSecret(resolved.OAuth.AccessToken)
		view.OAuthSource = resolved.OAuthSource
		view.OAuthScope = resolved.OAuth.Scope
		view.OAuthRefreshable = resolved.OAuth.RefreshToken != ""
		if !resolved.OAuth.ExpiresAt.IsZero() {
			view.OAuthExpiresAt = resolved.OAuth.ExpiresAt.UTC().Format(time.RFC3339)
		}
	}

	if o.verify {
		if !view.Authenticated && !view.OAuthAuthenticated {
			return exitcode.WithHint(
				exitcode.Auth,
				"no credentials configured to verify",
				"run `answerbit auth login --api-key <key>` or `answerbit auth login --oauth`",
			)
		}
		if view.Authenticated {
			apiClient, err := o.factory.NewClient(resolved)
			if err != nil {
				return err
			}
			ws, err := apiClient.GetWorkspace(ctx)
			if err != nil {
				return err
			}
			view.Verified = true
			view.WorkspaceID = ws.Data.Workspace.ID
			view.WorkspaceName = ws.Data.Workspace.Name
		}
		if view.OAuthAuthenticated {
			mc, err := o.factory.NewMCPClient(resolved)
			if err != nil {
				return err
			}
			info, err := mc.Initialize(ctx)
			if err != nil {
				return err
			}
			view.MCPVerified = true
			view.MCPServer = strings.TrimSpace(info.ServerName + " " + info.ServerVersion)
		}
	}

	if o.factory.Flags.JSON {
		return output.WriteJSON(o.factory.IO.Out, view)
	}

	pairs := []output.KV{
		{Key: "Profile", Value: view.Profile},
		{Key: "Base URL", Value: fmt.Sprintf("%s (%s)", view.BaseURL, view.BaseURLSource)},
	}
	if len(view.Profiles) > 1 {
		pairs = append(pairs, output.KV{Key: "Saved Profiles", Value: strings.Join(view.Profiles, ", ")})
	}
	if view.Authenticated {
		pairs = append(pairs, output.KV{
			Key:   "OpenAPI Key",
			Value: fmt.Sprintf("%s (%s)", view.APIKeyMasked, view.APIKeySource),
		})
	} else {
		pairs = append(pairs, output.KV{Key: "OpenAPI Key", Value: "not configured"})
	}
	if view.OAuthAuthenticated {
		meta := []string{view.OAuthSource}
		if view.OAuthScope != "" {
			meta = append(meta, "scope="+view.OAuthScope)
		}
		if view.OAuthRefreshable {
			meta = append(meta, "auto-refresh")
		}
		pairs = append(pairs, output.KV{
			Key:   "MCP OAuth",
			Value: fmt.Sprintf("%s (%s)", view.OAuthTokenMasked, strings.Join(meta, ", ")),
		})
	} else {
		pairs = append(pairs, output.KV{Key: "MCP OAuth", Value: "not configured"})
	}
	if view.DefaultBrandID != "" {
		pairs = append(pairs, output.KV{
			Key:   "Default Brand",
			Value: fmt.Sprintf("%s (%s)", view.DefaultBrandID, view.BrandSource),
		})
	}
	if view.Verified {
		pairs = append(pairs, output.KV{
			Key:   "Workspace",
			Value: fmt.Sprintf("%s (%s)", view.WorkspaceName, view.WorkspaceID),
		})
	}
	if view.MCPVerified {
		pairs = append(pairs, output.KV{Key: "MCP Server", Value: view.MCPServer})
	}
	pairs = append(pairs, output.KV{Key: "Config File", Value: view.ConfigPath})
	return output.RenderKeyValues(o.factory.IO, pairs)
}

func newAuthSwitchCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:               "switch <profile>",
		Short:             "Switch the active configuration profile",
		ValidArgsFunction: completeProfileNames(f),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return exitcode.New(exitcode.Usage, "exactly one <profile> argument is required")
			}
			if err := config.ValidateProfileName(strings.TrimSpace(args[0])); err != nil {
				return exitcode.Wrap(exitcode.Usage, err.Error(), err)
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error {
			target := strings.TrimSpace(args[0])
			store := f.ConfigStore()
			cfg, err := store.Load()
			if err != nil {
				return err
			}
			if _, ok := cfg.Profiles[target]; !ok {
				available := cfg.ProfileNames()
				hint := fmt.Sprintf("create it first with `answerbit auth login --profile %s --api-key <key>`", target)
				if len(available) > 0 {
					hint = fmt.Sprintf("available profiles: %s", strings.Join(available, ", "))
				}
				return exitcode.WithHint(exitcode.Usage, fmt.Sprintf("profile %q not found", target), hint)
			}
			cfg.CurrentProfile = target
			if err := store.Save(cfg); err != nil {
				return err
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, map[string]any{
					"current_profile": target,
					"base_url":        cfg.Profiles[target].BaseURL,
				})
			}
			theme := output.NewTheme(output.ColorEnabled(f.IO.IsOutTTY))
			_, _ = fmt.Fprintf(f.IO.Out, "%s Switched active profile to %q (%s)\n",
				theme.Success(output.IconSuccess), target, cfg.Profiles[target].BaseURL)
			return nil
		},
	}
}

type authLogoutOptions struct {
	factory    *Factory
	all        bool
	onlyAPIKey bool
	onlyOAuth  bool
}

func newAuthLogoutCommand(f *Factory) *cobra.Command {
	opts := &authLogoutOptions{factory: f}
	cmd := &cobra.Command{
		Use:   "logout",
		Short: "Remove saved OpenAPI keys and/or MCP OAuth credentials",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return opts.run()
		},
	}
	cmd.Flags().BoolVar(&opts.all, "all", false, "Remove saved credentials from all profiles")
	cmd.Flags().BoolVar(&opts.onlyAPIKey, "api-key", false, "Remove only saved OpenAPI keys")
	cmd.Flags().BoolVar(&opts.onlyOAuth, "oauth", false, "Remove only saved MCP OAuth tokens")
	return cmd
}

func (o *authLogoutOptions) run() error {
	store := o.factory.ConfigStore()
	cfg, err := store.Load()
	if err != nil {
		return err
	}

	clearAPIKey := !o.onlyOAuth || o.onlyAPIKey
	clearOAuth := !o.onlyAPIKey || o.onlyOAuth

	targets := make([]string, 0, 1)
	if o.all {
		targets = cfg.ProfileNames()
	} else {
		profileName := firstNonEmpty(
			strings.TrimSpace(o.factory.Flags.Profile),
			strings.TrimSpace(os.Getenv(config.EnvProfile)),
			strings.TrimSpace(cfg.CurrentProfile),
			config.DefaultProfile,
		)
		targets = append(targets, profileName)
	}

	cleared := make([]string, 0, len(targets))
	for _, name := range targets {
		prof := cfg.Profiles[name]
		if prof == nil {
			continue
		}
		changed := false
		if clearAPIKey && prof.APIKey != "" {
			prof.APIKey = ""
			changed = true
		}
		if clearOAuth && prof.OAuth != nil {
			prof.OAuth = nil
			changed = true
		}
		if changed {
			cleared = append(cleared, name)
		}
	}

	if err := store.Save(cfg); err != nil {
		return err
	}

	envKeySet := strings.TrimSpace(os.Getenv(config.EnvAPIKey)) != ""
	envOAuthSet := strings.TrimSpace(os.Getenv(config.EnvOAuthToken)) != ""
	if o.factory.Flags.JSON {
		return output.WriteJSON(o.factory.IO.Out, map[string]any{
			"cleared_profiles":  cleared,
			"env_key_present":   envKeySet,
			"env_oauth_present": envOAuthSet,
		})
	}
	if len(cleared) == 0 {
		_, _ = fmt.Fprintln(o.factory.IO.Out, "No saved credentials found to remove.")
	} else {
		_, _ = fmt.Fprintf(o.factory.IO.Out, "Removed saved credentials from profile(s): %s\n", strings.Join(cleared, ", "))
	}
	if clearAPIKey && envKeySet {
		_, _ = fmt.Fprintf(o.factory.IO.ErrOut,
			"note: %s is still set in your shell environment\n", config.EnvAPIKey)
	}
	if clearOAuth && envOAuthSet {
		_, _ = fmt.Fprintf(o.factory.IO.ErrOut,
			"note: %s is still set in your shell environment\n", config.EnvOAuthToken)
	}
	return nil
}
