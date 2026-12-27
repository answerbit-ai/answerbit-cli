package cli

import (
	"context"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/config"
)

const completionTimeout = 3 * time.Second

func completeProfileNames(f *Factory) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		cfg, err := f.ConfigStore().Load()
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		out := make([]string, 0, len(cfg.Profiles))
		for _, name := range cfg.ProfileNames() {
			if strings.HasPrefix(name, toComplete) {
				out = append(out, name)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

func completeThreadIDs(f *Factory) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		resolved, err := f.ResolveConfig(config.Overrides{})
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		recs, err := f.StateStore().ListThreads(resolved.Profile, 30)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		out := make([]string, 0, len(recs))
		for _, rec := range recs {
			if strings.HasPrefix(rec.ThreadID, toComplete) {
				preview := latestUserPromptPreview(rec, 36)
				out = append(out, rec.ThreadID+"\t"+preview)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

func completeRunIDs(f *Factory) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		recs, err := f.StateStore().ListReceipts(30)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		out := make([]string, 0, len(recs))
		for _, rec := range recs {
			if strings.HasPrefix(rec.RunID, toComplete) {
				out = append(out, rec.RunID+"\t"+rec.Status)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

func completeMCPToolNames(f *Factory) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		resolved, err := f.ResolveConfig(config.Overrides{})
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		mc, err := f.NewMCPClient(resolved)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), completionTimeout)
		defer cancel()
		tools, err := mc.ListTools(ctx)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		out := make([]string, 0, len(tools))
		for _, t := range tools {
			if strings.HasPrefix(t.Name, toComplete) {
				out = append(out, t.Name+"\t"+firstLineClean(t.Description))
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}
