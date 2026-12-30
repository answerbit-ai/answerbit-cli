package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/version"
)

const (
	groupCore    = "core"
	groupMCP     = "mcp"
	groupOpenAPI = "openapi"
	groupSetup   = "setup"
)

// NewRootCommand constructs the top-level answerbit Cobra command and attaches all subcommands.
func NewRootCommand(f *Factory) *cobra.Command {
	var showVersion bool

	cmd := &cobra.Command{
		Use:   "answerbit",
		Short: "Official CLI for Answerbit GEO Agent, MCP, and OpenAPI",
		Long: "Answerbit CLI provides an interactive GEO Agent terminal workspace alongside " +
			"script-friendly commands for Agent runs (/api/v1/agent/*), dynamic MCP tools (/mcp), " +
			"and OpenAPI v1 data endpoints (/api/v1/*).",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if showVersion {
				info := version.Current()
				if f.Flags.JSON {
					return output.WriteJSON(f.IO.Out, info)
				}
				_, _ = fmt.Fprintf(f.IO.Out, "answerbit %s (commit=%s, built=%s, %s, %s)\n",
					info.Version, info.Commit, info.Date, info.GoVersion, info.Platform)
				return nil
			}
			if f.IO.IsInTTY && f.IO.IsOutTTY && !f.Flags.JSON {
				opts := &chatOptions{factory: f}
				return opts.run(cmd.Context())
			}
			return cmd.Help()
		},
	}

	cmd.SetIn(f.IO.In)
	cmd.SetOut(f.IO.Out)
	cmd.SetErr(f.IO.ErrOut)

	// Map Cobra flag/arg parse errors to exitcode.Usage (2) for deterministic automation.
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return exitcode.Wrap(exitcode.Usage, err.Error(), err)
	})

	cmd.AddGroup(
		&cobra.Group{ID: groupCore, Title: "Agent & Conversation Commands:"},
		&cobra.Group{ID: groupMCP, Title: "MCP Dynamic Tool Commands (OAuth 2.1):"},
		&cobra.Group{ID: groupOpenAPI, Title: "Workspace & OpenAPI v1 Commands:"},
		&cobra.Group{ID: groupSetup, Title: "Setup & Management Commands:"},
	)

	cmd.Flags().BoolVarP(&showVersion, "version", "V", false, "Print CLI version and build metadata")

	pf := cmd.PersistentFlags()
	pf.StringVar(&f.Flags.Profile, "profile", "", "Configuration profile name (env: ANSWERBIT_PROFILE)")
	pf.StringVar(&f.Flags.BaseURL, "base-url", "", "Override Answerbit API base URL (env: ANSWERBIT_BASE_URL)")
	pf.BoolVar(&f.Flags.JSON, "json", false, "Emit machine-readable JSON (including structured errors)")
	pf.BoolVarP(&f.Flags.Quiet, "quiet", "q", false, "Suppress progress messages on stderr")
	pf.BoolVarP(&f.Flags.Verbose, "verbose", "v", false, "Enable verbose progress logging on stderr")

	cmd.AddCommand(
		newChatCommand(f),
		newRunCommand(f),
		newRunsCommand(f),
		newThreadsCommand(f),
		newRunnerCommand(f),
		newKnowledgeCommand(f),
		newToolsCommand(f),
		newSchemaCommand(f),
		newCallCommand(f),
		newWorkspaceCommand(f),
		newCreditsCommand(f),
		newAPICommand(f),
		newInitCommand(f),
		newAuthCommand(f),
		newConfigCommand(f),
		newDoctorCommand(f),
		newUpgradeCommand(f),
		newVersionCommand(f),
	)

	return cmd
}

// PrintError writes a concise error message (or structured JSON error when --json is set) to stderr.
func PrintError(f *Factory, err error) {
	output.WriteError(f.IO, err, f.Flags.JSON)
}
