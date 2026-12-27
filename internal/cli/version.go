package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/version"
)

func newVersionCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:     "version",
		GroupID: groupSetup,
		Short:   "Print CLI version and build metadata",
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			info := version.Current()
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, info)
			}
			_, _ = fmt.Fprintf(f.IO.Out, "answerbit %s (commit=%s, built=%s, %s, %s)\n",
				info.Version, info.Commit, info.Date, info.GoVersion, info.Platform)
			return nil
		},
	}
}
