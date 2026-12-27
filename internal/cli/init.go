package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/skill"
)

type initOptions struct {
	factory         *Factory
	apiKey          string
	apiKeyStdin     bool
	brandID         string
	oauthMode       bool
	remote          bool
	noBrowser       bool
	skipAuth        bool
	skipSkill       bool
	skillTarget     string
	skillDir        string
	skillArchiveURL string
}

func newInitCommand(f *Factory) *cobra.Command {
	opts := &initOptions{
		factory:     f,
		skillTarget: "auto",
	}
	cmd := &cobra.Command{
		Use:     "init",
		GroupID: groupSetup,
		Short:   "Set up Answerbit CLI credentials and install the Answerbit Agent Skill",
		Long: "Bootstrap Answerbit CLI for interactive and AI coding-agent workflows:\n" +
			"  1. Configure or verify OpenAPI Key (/api/v1/*) and/or OAuth 2.1 (/mcp) credentials\n" +
			"  2. Install the official Answerbit Agent Skill from answerbit-ai/answerbit-mcp",
		Example: "  answerbit init\n" +
			"  answerbit init --api-key sk-... --brand 12345\n" +
			"  answerbit init --oauth\n" +
			"  answerbit init --skip-auth --skill-target all",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return opts.run(cmd.Context())
		},
	}

	cmd.Flags().StringVar(&opts.apiKey, "api-key", "", "Configure an OpenAPI key (sk-...) during init")
	cmd.Flags().BoolVar(&opts.apiKeyStdin, "api-key-stdin", false, "Read OpenAPI key from stdin during init")
	cmd.Flags().StringVar(&opts.brandID, "brand", "", "Default brand ID for this profile")
	cmd.Flags().BoolVar(&opts.oauthMode, "oauth", false, "Run OAuth 2.1 PKCE login for /mcp during init")
	cmd.Flags().BoolVar(&opts.remote, "remote", false, "Use headless copy-paste OAuth callback flow (with --oauth)")
	cmd.Flags().BoolVar(&opts.noBrowser, "no-browser", false, "Do not launch browser automatically (with --oauth)")
	cmd.Flags().BoolVar(&opts.skipAuth, "skip-auth", false, "Skip credential login step")
	cmd.Flags().BoolVar(&opts.skipSkill, "skip-skill", false, "Skip installing the Answerbit Agent Skill")
	cmd.Flags().StringVar(&opts.skillTarget, "skill-target", "auto",
		"Skill install target: auto (~/.agents + ~/.claude if present), agents, claude, or all")
	cmd.Flags().StringVar(&opts.skillDir, "skill-dir", "", "Install the skill into a custom directory")
	cmd.Flags().StringVar(&opts.skillArchiveURL, "skill-archive-url", "", "Override skill tarball URL")
	_ = cmd.Flags().MarkHidden("skill-archive-url")
	return cmd
}

func (o *initOptions) run(ctx context.Context) error {
	if !o.skipAuth {
		if strings.TrimSpace(o.apiKey) != "" || o.apiKeyStdin {
			loginOpts := &authLoginOptions{
				factory:     o.factory,
				apiKey:      o.apiKey,
				apiKeyStdin: o.apiKeyStdin,
				brandID:     o.brandID,
			}
			if err := loginOpts.complete(); err != nil {
				return err
			}
			if err := loginOpts.validate(); err != nil {
				return err
			}
			// Suppress inner login stdout when init emits a single unified summary.
			origJSON := o.factory.Flags.JSON
			o.factory.Flags.JSON = false
			origOut := o.factory.IO.Out
			o.factory.IO.Out = discardWriter{}
			err := loginOpts.run(ctx)
			o.factory.IO.Out = origOut
			o.factory.Flags.JSON = origJSON
			if err != nil {
				return err
			}
		}
		if o.oauthMode {
			oauthOpts := &authLoginOptions{
				factory:   o.factory,
				oauthMode: true,
				remote:    o.remote,
				noBrowser: o.noBrowser,
			}
			origJSON := o.factory.Flags.JSON
			o.factory.Flags.JSON = false
			origOut := o.factory.IO.Out
			o.factory.IO.Out = discardWriter{}
			err := oauthOpts.run(ctx)
			o.factory.IO.Out = origOut
			o.factory.Flags.JSON = origJSON
			if err != nil {
				return err
			}
		}
	}

	resolved, err := o.factory.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}

	var skillRes *skill.InstallResult
	if !o.skipSkill {
		var targetDirs []string
		if dir := strings.TrimSpace(o.skillDir); dir != "" {
			targetDirs = []string{dir}
		} else {
			targetDirs, err = skill.DefaultTargetDirs(o.skillTarget)
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err.Error(), err)
			}
		}
		skillRes, err = skill.Install(ctx, skill.InstallOptions{
			ArchiveURL: strings.TrimSpace(o.skillArchiveURL),
			TargetDirs: targetDirs,
			HTTPClient: o.factory.HTTPClient,
		})
		if err != nil {
			return fmt.Errorf("install Answerbit Agent Skill: %w", err)
		}
	}

	hasAPIKey := resolved.APIKey != ""
	hasOAuth := resolved.OAuth != nil &&
		(strings.TrimSpace(resolved.OAuth.AccessToken) != "" || strings.TrimSpace(resolved.OAuth.RefreshToken) != "")

	type initSummary struct {
		Profile           string               `json:"profile"`
		BaseURL           string               `json:"base_url"`
		OpenAPIConfigured bool                 `json:"openapi_configured"`
		OAuthConfigured   bool                 `json:"oauth_configured"`
		DefaultBrandID    string               `json:"default_brand_id,omitempty"`
		Skill             *skill.InstallResult `json:"skill,omitempty"`
	}
	summary := initSummary{
		Profile:           resolved.Profile,
		BaseURL:           resolved.BaseURL,
		OpenAPIConfigured: hasAPIKey,
		OAuthConfigured:   hasOAuth,
		DefaultBrandID:    resolved.DefaultBrandID,
		Skill:             skillRes,
	}

	if o.factory.Flags.JSON {
		return output.WriteJSON(o.factory.IO.Out, summary)
	}

	output.RenderHeader(o.factory.IO, "Answerbit CLI Setup", resolved.Profile, resolved.BaseURL)
	_, _ = fmt.Fprintln(o.factory.IO.Out)

	theme := output.NewTheme(output.ColorEnabled(o.factory.IO.IsOutTTY))
	rows := make([][]string, 0, 4)

	if hasAPIKey {
		rows = append(rows, []string{
			"openapi_key", "pass", fmt.Sprintf("%s (%s)", config.MaskSecret(resolved.APIKey), resolved.APIKeySource),
		})
	} else {
		rows = append(rows, []string{
			"openapi_key", "skipped", "run `answerbit auth login --api-key <key>` for Agent & Data API",
		})
	}

	if hasOAuth {
		rows = append(rows, []string{
			"mcp_oauth", "pass", fmt.Sprintf("%s (%s)", config.MaskSecret(resolved.OAuth.AccessToken), resolved.OAuthSource),
		})
	} else {
		rows = append(rows, []string{
			"mcp_oauth", "skipped", "run `answerbit auth login --oauth` for MCP tools/schema/call",
		})
	}

	if skillRes != nil {
		rows = append(rows, []string{
			"agent_skill", "pass", fmt.Sprintf("%d files → %s", len(skillRes.Files), strings.Join(skillRes.TargetDirs, ", ")),
		})
	} else {
		rows = append(rows, []string{"agent_skill", "skipped", "skipped via --skip-skill"})
	}

	if err := output.RenderTable(o.factory.IO, []string{"STEP", "STATUS", "DETAIL"}, rows); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(o.factory.IO.Out, "\n%s %s\n",
		theme.Accent(output.IconAgent),
		theme.Muted("Next: run `answerbit` for interactive chat, `answerbit doctor` to verify, "+
			"or `answerbit tools` for MCP."),
	)
	return nil
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
