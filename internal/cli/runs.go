package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/runner"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
)

func newRunsCommand(f *Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "runs",
		GroupID: groupCore,
		Short:   "List, inspect, stream, wait on, or cancel agent runs",
	}
	cmd.AddCommand(
		newRunsListCommand(f),
		newRunsGetCommand(f),
		newRunsEventsCommand(f),
		newRunsWaitCommand(f),
		newRunsCancelCommand(f),
	)
	return cmd
}

type runsListOptions struct {
	factory *Factory
	limit   int
}

func newRunsListCommand(f *Factory) *cobra.Command {
	opts := &runsListOptions{
		factory: f,
		limit:   20,
	}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List recent locally recorded run receipts",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if opts.limit < 0 {
				return exitcode.New(exitcode.Usage, "--limit must be zero or positive")
			}
			return opts.run()
		},
	}
	cmd.Flags().IntVar(&opts.limit, "limit", 20, "Maximum number of receipts to display (0 shows all)")
	return cmd
}

func (o *runsListOptions) run() error {
	receipts, err := o.factory.StateStore().ListReceipts(o.limit)
	if err != nil {
		return err
	}
	if o.factory.Flags.JSON {
		if receipts == nil {
			receipts = []*state.RunReceipt{}
		}
		return output.WriteJSON(o.factory.IO.Out, receipts)
	}
	if len(receipts) == 0 {
		_, _ = fmt.Fprintln(o.factory.IO.Out, "No local run receipts found.")
		return nil
	}
	rows := make([][]string, 0, len(receipts))
	for _, rec := range receipts {
		credits := "-"
		if rec.ConfirmedCredits != nil {
			credits = fmt.Sprintf("%d", *rec.ConfirmedCredits)
		}
		started := "-"
		if !rec.StartedAt.IsZero() {
			started = rec.StartedAt.UTC().Format("2006-01-02 15:04")
		}
		rows = append(rows, []string{
			rec.RunID, rec.BrandID, rec.Status, credits, started,
		})
	}
	return output.RenderTable(
		o.factory.IO,
		[]string{"RUN ID", "BRAND ID", "STATUS", "CREDITS", "STARTED (UTC)"},
		rows,
	)
}

func newRunsGetCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:               "get <run_id>",
		Short:             "Get the canonical status and result of an agent run",
		ValidArgsFunction: completeRunIDs(f),
		Args:              exactOneRunIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := f.NewRunner(config.Overrides{})
			if err != nil {
				return err
			}
			runData, err := svc.Get(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return printAgentRun(f, runData)
		},
	}
}

func newRunsCancelCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:               "cancel <run_id>",
		Short:             "Request cancellation of a running agent execution",
		ValidArgsFunction: completeRunIDs(f),
		Args:              exactOneRunIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, err := f.NewRunner(config.Overrides{})
			if err != nil {
				return err
			}
			runData, err := svc.Cancel(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return printAgentRun(f, runData)
		},
	}
}

type runsEventsOptions struct {
	factory     *Factory
	afterCursor int64
	timeout     time.Duration
}

func newRunsEventsCommand(f *Factory) *cobra.Command {
	opts := &runsEventsOptions{
		factory: f,
		timeout: defaultRunTimeout,
	}
	cmd := &cobra.Command{
		Use:               "events <run_id>",
		Short:             "Stream AG-UI events for an agent run as NDJSON",
		ValidArgsFunction: completeRunIDs(f),
		Long: "Subscribe to GET /api/v1/agent/runs/{run_id}/events and emit one JSON object per frame " +
			"to stdout with automatic Last-Event-ID resume.",
		Args: exactOneRunIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.afterCursor < 0 {
				return exitcode.New(exitcode.Usage, "--after must be zero or positive")
			}
			if opts.timeout < 0 {
				return exitcode.New(exitcode.Usage, "--timeout must be zero or positive")
			}
			return opts.run(cmd.Context(), args[0])
		},
	}
	cmd.Flags().Int64Var(&opts.afterCursor, "after", 0, "Resume strictly after this event cursor")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", defaultRunTimeout, "Stream timeout (0 disables)")
	return cmd
}

func (o *runsEventsOptions) run(ctx context.Context, runID string) error {
	if o.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
	}
	resolved, err := o.factory.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}
	apiClient, err := o.factory.NewClient(resolved)
	if err != nil {
		return err
	}

	renderer := output.NewProgressRenderer(
		o.factory.IO.ErrOut, o.factory.IO.IsErrTTY, o.factory.Flags.Quiet, o.factory.Flags.Verbose,
	)
	defer renderer.Close()

	enc := json.NewEncoder(o.factory.IO.Out)
	enc.SetEscapeHTML(false)

	type ndjsonFrame struct {
		Cursor int64           `json:"cursor,omitempty"`
		Event  json.RawMessage `json:"event"`
	}

	_, _, err = apiClient.FollowAgentRun(ctx, runID, client.FollowOptions{
		AfterCursor: o.afterCursor,
		OnFrame: func(frame agui.Frame) error {
			return enc.Encode(ndjsonFrame{
				Cursor: frame.Cursor,
				Event:  frame.Raw,
			})
		},
		OnReconnect: renderer.OnReconnect,
	})
	return err
}

type runsWaitOptions struct {
	factory     *Factory
	afterCursor int64
	timeout     time.Duration
	raw         bool
	outputPath  string
	saveReceipt string
}

func newRunsWaitCommand(f *Factory) *cobra.Command {
	opts := &runsWaitOptions{
		factory: f,
		timeout: defaultRunTimeout,
	}
	cmd := &cobra.Command{
		Use:               "wait <run_id>",
		Short:             "Follow an existing agent run until completion and emit the final result",
		ValidArgsFunction: completeRunIDs(f),
		Args:              exactOneRunIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.afterCursor < 0 {
				return exitcode.New(exitcode.Usage, "--after must be zero or positive")
			}
			if opts.timeout < 0 {
				return exitcode.New(exitcode.Usage, "--timeout must be zero or positive")
			}
			return opts.run(cmd.Context(), args[0])
		},
	}
	cmd.Flags().Int64Var(&opts.afterCursor, "after", 0, "Resume strictly after this event cursor")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", defaultRunTimeout, "Wait timeout (0 disables)")
	cmd.Flags().BoolVar(&opts.raw, "raw", false, "Stream raw Markdown directly to stdout without terminal styling")
	cmd.Flags().StringVarP(&opts.outputPath, "output", "o", "", "Write the final raw Markdown answer to a file")
	cmd.Flags().StringVar(&opts.saveReceipt, "save-receipt", "", "Write the final run receipt JSON to a specific file")
	return cmd
}

func (o *runsWaitOptions) run(ctx context.Context, runID string) error {
	if o.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
	}
	svc, err := o.factory.NewRunner(config.Overrides{})
	if err != nil {
		return err
	}

	renderer := output.NewProgressRenderer(
		o.factory.IO.ErrOut, o.factory.IO.IsErrTTY, o.factory.Flags.Quiet, o.factory.Flags.Verbose,
	)
	defer renderer.Close()

	textOut := newRunTextWriter(o.factory, renderer, o.raw)

	outcome, err := svc.Wait(ctx, runner.WaitParams{
		RunID:          runID,
		AfterCursor:    o.afterCursor,
		SaveReceipt:    o.saveReceipt,
		CancelOnSignal: false,
		Callbacks:      buildRunnerCallbacks(renderer, textOut),
	})
	renderer.Flush()
	if err != nil {
		return err
	}
	return emitTerminalResult(o.factory, textOut, outcome.Receipt, strings.TrimSpace(o.outputPath), outcome.Err)
}

func exactOneRunIDArg(_ *cobra.Command, args []string) error {
	if len(args) != 1 {
		return exitcode.New(exitcode.Usage, "exactly one <run_id> argument is required")
	}
	if err := state.ValidateClientID(strings.TrimSpace(args[0])); err != nil {
		return exitcode.Wrap(exitcode.Usage, err.Error(), err)
	}
	return nil
}

func printAgentRun(f *Factory, run client.AgentRun) error {
	if f.Flags.JSON {
		return output.WriteJSON(f.IO.Out, run)
	}
	theme := output.NewTheme(output.ColorEnabled(f.IO.IsOutTTY))
	pairs := []output.KV{
		{Key: "Run ID", Value: run.RunID},
	}
	if run.ThreadID != nil && *run.ThreadID != "" {
		pairs = append(pairs, output.KV{Key: "Thread ID", Value: *run.ThreadID})
	}
	if run.ConversationID != "" {
		pairs = append(pairs, output.KV{Key: "Conversation ID", Value: run.ConversationID})
	}
	if run.BrandID != "" {
		pairs = append(pairs, output.KV{Key: "Brand ID", Value: run.BrandID})
	}
	pairs = append(pairs, output.KV{Key: "Status", Value: theme.Status(run.Status)})
	if run.ConfirmedCredits != nil {
		pairs = append(pairs, output.KV{Key: "Credits", Value: fmt.Sprintf("%d", *run.ConfirmedCredits)})
	}
	if run.ErrorCode != nil && *run.ErrorCode != "" {
		pairs = append(pairs, output.KV{Key: "Error Code", Value: theme.ErrorLabel(*run.ErrorCode)})
	}
	if err := output.RenderKeyValues(f.IO, pairs); err != nil {
		return err
	}
	if run.Answer != nil && *run.Answer != "" {
		body := *run.Answer
		if output.ColorEnabled(f.IO.IsOutTTY) {
			body = output.RenderMarkdown(body, f.IO.OutWidth)
		}
		_, _ = fmt.Fprintf(f.IO.Out, "\n%s\n", strings.TrimRight(body, "\n"))
	}
	return nil
}
