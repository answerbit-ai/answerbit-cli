package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/mcpclient"
	"github.com/answerbit-ai/answerbit-cli/internal/runner"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
	"github.com/answerbit-ai/answerbit-cli/internal/tui"
	"github.com/answerbit-ai/answerbit-cli/internal/version"
)

type chatOptions struct {
	factory        *Factory
	brandID        string
	threadID       string
	continueLatest bool
}

func newChatCommand(f *Factory) *cobra.Command {
	opts := &chatOptions{factory: f}
	cmd := &cobra.Command{
		Use:     "chat",
		GroupID: groupCore,
		Short:   "Start the interactive full-screen Answerbit Agent workspace",
		Long: "Launch an interactive multi-turn terminal workspace with Answerbit's GEO Agent, " +
			"live reasoning and tool-call timelines, streaming Markdown, and slash commands (/brand, /threads, /new).",
		Example: "  answerbit\n" +
			"  answerbit chat --brand 12345\n" +
			"  answerbit chat -c\n" +
			"  answerbit chat --thread thr_...",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return opts.run(cmd.Context())
		},
	}

	cmd.Flags().StringVar(&opts.brandID, "brand", "", "Target brand ID (env: ANSWERBIT_BRAND_ID)")
	cmd.Flags().StringVar(&opts.threadID, "thread", "", "Resume a saved local thread ID")
	cmd.Flags().BoolVarP(&opts.continueLatest, "continue", "c", false, "Resume the most recent local thread")
	return cmd
}

func (o *chatOptions) run(ctx context.Context) error {
	if !o.factory.IO.IsInTTY || !o.factory.IO.IsOutTTY {
		return exitcode.WithHint(
			exitcode.Usage,
			"interactive chat requires a TTY terminal",
			"use `answerbit run \"<question>\"` for non-interactive or piped automation",
		)
	}
	if o.continueLatest && strings.TrimSpace(o.threadID) != "" {
		return exitcode.New(exitcode.Usage, "--continue and --thread cannot be used together")
	}

	threadID := strings.TrimSpace(o.threadID)
	if threadID != "" {
		if err := state.ValidateClientID(threadID); err != nil {
			return exitcode.Wrap(exitcode.Usage, err.Error(), err)
		}
	}

	resolved, err := o.factory.ResolveConfig(config.Overrides{BrandID: strings.TrimSpace(o.brandID)})
	if err != nil {
		return err
	}

	var (
		apiClient     *client.Client
		mcpClient     *mcpclient.Client
		runnerSvc     *runner.Service
		initialThread *state.ThreadRecord
	)
	store := o.factory.StateStore()
	if resolved.APIKey != "" {
		apiClient, err = o.factory.NewClient(resolved)
		if err != nil {
			return err
		}
		runnerSvc = &runner.Service{
			Client:   apiClient,
			State:    store,
			Resolved: resolved,
		}
	}
	if resolved.OAuth != nil && (resolved.OAuth.AccessToken != "" || resolved.OAuth.RefreshToken != "") {
		mcpClient, _ = o.factory.NewMCPClient(resolved)
	}

	switch {
	case o.continueLatest:
		rec, err := store.LatestThread(resolved.Profile)
		if errors.Is(err, state.ErrThreadNotFound) {
			return exitcode.WithHint(
				exitcode.Usage,
				fmt.Sprintf("no previous thread found for profile %q", resolved.Profile),
				"start a new session with `answerbit chat`",
			)
		}
		if err != nil {
			return err
		}
		initialThread = rec
		threadID = rec.ThreadID
	case threadID != "":
		rec, err := store.LoadThread(resolved.Profile, threadID)
		if err != nil && !errors.Is(err, state.ErrThreadNotFound) {
			return err
		}
		initialThread = rec
	}

	return tui.Run(ctx, tui.Options{
		Version:       version.Version,
		Resolved:      resolved,
		Client:        apiClient,
		MCPClient:     mcpClient,
		Runner:        runnerSvc,
		StateStore:    store,
		BrandID:       strings.TrimSpace(o.brandID),
		ThreadID:      threadID,
		InitialThread: initialThread,
	})
}
