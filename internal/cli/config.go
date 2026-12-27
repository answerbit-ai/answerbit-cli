package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
)

func newConfigCommand(f *Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "config",
		GroupID: groupSetup,
		Short:   "View or update local CLI profile preferences",
	}
	cmd.AddCommand(
		newConfigShowCommand(f),
		newConfigSetBrandCommand(f),
	)
	return cmd
}

func newConfigShowCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Display effective resolved configuration for the active profile",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			resolved, err := f.ResolveConfig(config.Overrides{})
			if err != nil {
				return err
			}
			oauthMasked := ""
			oauthScope := ""
			if resolved.OAuth != nil && (resolved.OAuth.AccessToken != "" || resolved.OAuth.RefreshToken != "") {
				oauthMasked = config.MaskSecret(resolved.OAuth.AccessToken)
				oauthScope = resolved.OAuth.Scope
			}
			view := map[string]any{
				"profile":            resolved.Profile,
				"base_url":           resolved.BaseURL,
				"base_url_source":    resolved.BaseURLSource,
				"api_key_masked":     config.MaskSecret(resolved.APIKey),
				"api_key_source":     resolved.APIKeySource,
				"oauth_token_masked": oauthMasked,
				"oauth_source":       resolved.OAuthSource,
				"oauth_scope":        oauthScope,
				"default_brand_id":   resolved.DefaultBrandID,
				"brand_source":       resolved.BrandSource,
				"config_path":        f.ConfigStore().Path(),
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, view)
			}
			pairs := []output.KV{
				{Key: "Profile", Value: resolved.Profile},
				{Key: "Base URL", Value: fmt.Sprintf("%s (%s)", resolved.BaseURL, resolved.BaseURLSource)},
			}
			if resolved.APIKey != "" {
				pairs = append(pairs, output.KV{
					Key:   "OpenAPI Key",
					Value: fmt.Sprintf("%s (%s)", config.MaskSecret(resolved.APIKey), resolved.APIKeySource),
				})
			} else {
				pairs = append(pairs, output.KV{Key: "OpenAPI Key", Value: "not configured"})
			}
			if oauthMasked != "" {
				detail := resolved.OAuthSource
				if oauthScope != "" {
					detail += ", scope=" + oauthScope
				}
				pairs = append(pairs, output.KV{
					Key:   "MCP OAuth",
					Value: fmt.Sprintf("%s (%s)", oauthMasked, detail),
				})
			} else {
				pairs = append(pairs, output.KV{Key: "MCP OAuth", Value: "not configured"})
			}
			if resolved.DefaultBrandID != "" {
				pairs = append(pairs, output.KV{
					Key:   "Default Brand",
					Value: fmt.Sprintf("%s (%s)", resolved.DefaultBrandID, resolved.BrandSource),
				})
			} else {
				pairs = append(pairs, output.KV{Key: "Default Brand", Value: "not set"})
			}
			pairs = append(pairs, output.KV{Key: "Config File", Value: f.ConfigStore().Path()})
			return output.RenderKeyValues(f.IO, pairs)
		},
	}
}

func newConfigSetBrandCommand(f *Factory) *cobra.Command {
	var clear bool
	cmd := &cobra.Command{
		Use:   "set-brand [brand_id]",
		Short: "Set or clear the default brand ID for the active profile",
		Example: "  answerbit config set-brand 2075208852843794432\n" +
			"  answerbit config set-brand --clear",
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return runConfigSetBrand(f, args, clear)
		},
	}
	cmd.Flags().BoolVar(&clear, "clear", false, "Clear the default brand ID from the active profile")
	return cmd
}

func runConfigSetBrand(f *Factory, args []string, clear bool) error {
	brandID := ""
	if !clear {
		if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
			return exitcode.WithHint(
				exitcode.Usage,
				"a <brand_id> argument is required (or pass --clear)",
				"run `answerbit workspace` to list accessible brand IDs",
			)
		}
		brandID = strings.TrimSpace(args[0])
		if err := state.ValidateClientID(brandID); err != nil {
			return exitcode.Wrap(exitcode.Usage, err.Error(), err)
		}
	}

	store := f.ConfigStore()
	cfg, err := store.Load()
	if err != nil {
		return err
	}
	profileName := firstNonEmpty(
		strings.TrimSpace(f.Flags.Profile),
		strings.TrimSpace(os.Getenv(config.EnvProfile)),
		strings.TrimSpace(cfg.CurrentProfile),
		config.DefaultProfile,
	)
	if err := config.ValidateProfileName(profileName); err != nil {
		return exitcode.Wrap(exitcode.Usage, err.Error(), err)
	}
	prof := cfg.Profiles[profileName]
	if prof == nil {
		prof = &config.Profile{BaseURL: config.DefaultBaseURL}
		cfg.Profiles[profileName] = prof
	}
	prof.DefaultBrandID = brandID
	if err := store.Save(cfg); err != nil {
		return err
	}

	if f.Flags.JSON {
		return output.WriteJSON(f.IO.Out, map[string]any{
			"profile":          profileName,
			"default_brand_id": brandID,
		})
	}
	theme := output.NewTheme(output.ColorEnabled(f.IO.IsOutTTY))
	if brandID == "" {
		_, _ = fmt.Fprintf(f.IO.Out, "%s Cleared default brand for profile %q\n", theme.Success("✓"), profileName)
		return nil
	}
	_, _ = fmt.Fprintf(f.IO.Out, "%s Set default brand for profile %q to %s\n",
		theme.Success("✓"), profileName, theme.Bold(brandID))
	return nil
}
