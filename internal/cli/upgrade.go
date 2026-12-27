package cli

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/updater"
	"github.com/answerbit-ai/answerbit-cli/internal/version"
)

type upgradeOptions struct {
	factory       *Factory
	checkOnly     bool
	force         bool
	targetVersion string
	apiBaseURL    string
}

func newUpgradeCommand(f *Factory) *cobra.Command {
	opts := &upgradeOptions{factory: f}
	cmd := &cobra.Command{
		Use:     "upgrade",
		GroupID: groupSetup,
		Short:   "Check for and install the latest verified Answerbit CLI release",
		Long: "Download the matching release archive from GitHub Releases, verify its SHA256 digest " +
			"against checksums.txt, and atomically replace the current binary.",
		Example: "  answerbit upgrade\n" +
			"  answerbit upgrade --check\n" +
			"  answerbit upgrade --version v0.1.0",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return opts.run(cmd.Context())
		},
	}

	cmd.Flags().BoolVar(&opts.checkOnly, "check", false, "Check for updates without installing")
	cmd.Flags().BoolVar(&opts.force, "force", false, "Reinstall even if already on the latest version")
	cmd.Flags().StringVar(&opts.targetVersion, "version", "", "Install a specific release tag (e.g. v0.1.0)")
	cmd.Flags().StringVar(&opts.apiBaseURL, "api-url", "", "Override GitHub Releases API base URL")
	_ = cmd.Flags().MarkHidden("api-url")
	return cmd
}

func (o *upgradeOptions) run(ctx context.Context) error {
	check, err := updater.Check(ctx, updater.CheckOptions{
		APIBaseURL:     strings.TrimSpace(o.apiBaseURL),
		CurrentVersion: version.Version,
		TargetVersion:  strings.TrimSpace(o.targetVersion),
		HTTPClient:     o.factory.HTTPClient,
	})
	if err != nil {
		return err
	}

	type upgradeResult struct {
		CurrentVersion  string `json:"current_version"`
		LatestVersion   string `json:"latest_version"`
		UpdateAvailable bool   `json:"update_available"`
		Upgraded        bool   `json:"upgraded"`
		BinaryPath      string `json:"binary_path,omitempty"`
		ReleaseURL      string `json:"release_url,omitempty"`
	}
	res := upgradeResult{
		CurrentVersion:  check.CurrentVersion,
		LatestVersion:   check.LatestVersion,
		UpdateAvailable: check.UpdateAvailable,
		ReleaseURL:      check.ReleaseURL,
	}

	shouldInstall := !o.checkOnly && (check.UpdateAvailable || o.force || strings.TrimSpace(o.targetVersion) != "")
	if shouldInstall {
		execPath, err := os.Executable()
		if err != nil {
			return fmt.Errorf("locate current executable: %w", err)
		}
		if err := updater.Apply(ctx, o.factory.HTTPClient, check, execPath); err != nil {
			return err
		}
		res.Upgraded = true
		res.BinaryPath = execPath
	}

	if o.factory.Flags.JSON {
		return output.WriteJSON(o.factory.IO.Out, res)
	}

	theme := output.NewTheme(output.ColorEnabled(o.factory.IO.IsOutTTY))
	switch {
	case res.Upgraded:
		_, _ = fmt.Fprintf(o.factory.IO.Out, "%s Upgraded Answerbit CLI %s %s %s\n",
			theme.Success(output.IconSuccess),
			theme.Muted(res.CurrentVersion),
			theme.Muted(output.IconArrow),
			theme.Bold(res.LatestVersion))
		_, _ = fmt.Fprintf(o.factory.IO.Out, "  %s\n", theme.Muted(res.BinaryPath))
	case o.checkOnly && res.UpdateAvailable:
		_, _ = fmt.Fprintf(o.factory.IO.Out, "%s Update available: %s %s %s\n",
			theme.Accent(output.IconAgent),
			theme.Muted(res.CurrentVersion),
			theme.Muted(output.IconArrow),
			theme.Bold(res.LatestVersion))
		_, _ = fmt.Fprintf(o.factory.IO.Out, "  Run `answerbit upgrade` to install.\n")
	default:
		_, _ = fmt.Fprintf(o.factory.IO.Out, "%s Answerbit CLI is up to date (%s)\n",
			theme.Success(output.IconSuccess), theme.Bold(res.CurrentVersion))
	}
	return nil
}
