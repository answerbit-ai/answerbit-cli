package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/fsutil"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/runner"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
)

const (
	defaultRunTimeout = 15 * time.Minute
	maxStdinPrompt    = 1 << 20
)

type runOptions struct {
	factory        *Factory
	question       string
	brandID        string
	threadID       string
	continueLatest bool
	runID          string
	idempotencyKey string
	async          bool
	raw            bool
	outputPath     string
	saveReceipt    string
	timeout        time.Duration
}

func newRunCommand(f *Factory) *cobra.Command {
	opts := &runOptions{
		factory: f,
		timeout: defaultRunTimeout,
	}

	cmd := &cobra.Command{
		Use:     "run [question]",
		GroupID: groupCore,
		Short:   "Run the hosted Answerbit GEO Agent via OpenAPI",
		Long: "Submit a question to the hosted Answerbit GEO Agent (/api/v1/agent/runs), " +
			"follow its AG-UI event stream with automatic Last-Event-ID resume, " +
			"cancel cleanly on Ctrl+C, and persist local thread history and receipts.",
		Example: "  answerbit run \"Analyze our brand visibility trends over the last 30 days\" --brand 12345\n" +
			"  answerbit run \"Compare with top competitors\" -c\n" +
			"  answerbit run \"Generate weekly GEO report\" --brand 12345 -o report.md\n" +
			"  answerbit run \"Audit citation drops this week\" --brand 12345 --async --json\n" +
			"  echo \"Summarize top cited domains\" | answerbit run --brand 12345",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.complete(args); err != nil {
				return err
			}
			if err := opts.validate(); err != nil {
				return err
			}
			return opts.run(cmd.Context())
		},
	}

	cmd.Flags().StringVar(&opts.brandID, "brand", "", "Target brand ID (env: ANSWERBIT_BRAND_ID)")
	cmd.Flags().StringVar(&opts.threadID, "thread", "", "Continue an existing local thread ID")
	cmd.Flags().BoolVarP(&opts.continueLatest, "continue", "c", false, "Continue the most recent local thread")
	cmd.Flags().StringVar(&opts.runID, "run-id", "", "Explicit client run ID (defaults to generated UUID)")
	cmd.Flags().StringVar(&opts.idempotencyKey, "idempotency-key", "", "Idempotency key (defaults to generated UUID)")
	cmd.Flags().BoolVar(&opts.async, "async", false, "Return immediately after 202 Accepted without waiting")
	cmd.Flags().BoolVar(&opts.raw, "raw", false, "Stream raw Markdown directly to stdout without terminal styling")
	cmd.Flags().StringVarP(&opts.outputPath, "output", "o", "", "Write the final raw Markdown answer to a file")
	cmd.Flags().StringVar(&opts.saveReceipt, "save-receipt", "", "Write the final run receipt JSON to a specific file")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", defaultRunTimeout, "Overall timeout for the run (0 disables)")
	return cmd
}

func (o *runOptions) complete(args []string) error {
	switch {
	case len(args) == 1 && args[0] != "-":
		o.question = strings.TrimSpace(args[0])
	case len(args) == 1 && args[0] == "-", len(args) == 0 && !o.factory.IO.IsInTTY && o.factory.IO.In != nil:
		raw, err := io.ReadAll(io.LimitReader(o.factory.IO.In, maxStdinPrompt+1))
		if err != nil {
			return exitcode.Wrap(exitcode.Usage, "read question from stdin", err)
		}
		if len(raw) > maxStdinPrompt {
			return exitcode.New(exitcode.Usage, fmt.Sprintf("stdin prompt exceeds maximum size of %d bytes", maxStdinPrompt))
		}
		o.question = strings.TrimSpace(string(raw))
	}

	o.brandID = strings.TrimSpace(o.brandID)
	o.threadID = strings.TrimSpace(o.threadID)
	o.runID = strings.TrimSpace(o.runID)
	o.idempotencyKey = strings.TrimSpace(o.idempotencyKey)
	o.outputPath = strings.TrimSpace(o.outputPath)
	o.saveReceipt = strings.TrimSpace(o.saveReceipt)
	return nil
}

func (o *runOptions) validate() error {
	if o.question == "" {
		return exitcode.WithHint(
			exitcode.Usage,
			"a question prompt is required",
			"pass a prompt argument (e.g. `answerbit run \"Analyze brand visibility\"`) or pipe via stdin",
		)
	}
	if o.continueLatest && o.threadID != "" {
		return exitcode.New(exitcode.Usage, "--continue and --thread cannot be used together")
	}
	if o.threadID != "" {
		if err := state.ValidateClientID(o.threadID); err != nil {
			return exitcode.Wrap(exitcode.Usage, err.Error(), err)
		}
	}
	if o.runID != "" {
		if err := state.ValidateClientID(o.runID); err != nil {
			return exitcode.Wrap(exitcode.Usage, err.Error(), err)
		}
	}
	if o.timeout < 0 {
		return exitcode.New(exitcode.Usage, "--timeout must be zero or positive")
	}
	return nil
}

func (o *runOptions) run(ctx context.Context) error {
	if o.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
	}

	svc, err := o.factory.NewRunner(config.Overrides{BrandID: o.brandID})
	if err != nil {
		return err
	}

	renderer := output.NewProgressRenderer(
		o.factory.IO.ErrOut, o.factory.IO.IsErrTTY, o.factory.Flags.Quiet, o.factory.Flags.Verbose,
	)
	defer renderer.Close()

	textOut := newRunTextWriter(o.factory, renderer, o.raw)

	outcome, err := svc.Start(ctx, runner.StartParams{
		Question:       o.question,
		BrandID:        o.brandID,
		ThreadID:       o.threadID,
		ContinueLatest: o.continueLatest,
		RunID:          o.runID,
		IdempotencyKey: o.idempotencyKey,
		Async:          o.async,
		SaveReceipt:    o.saveReceipt,
		Callbacks:      buildRunnerCallbacks(renderer, textOut),
	})
	renderer.Flush()
	if err != nil {
		return err
	}
	if o.async {
		return emitAsyncResult(o.factory, outcome.Receipt)
	}
	return emitTerminalResult(o.factory, textOut, outcome.Receipt, o.outputPath, outcome.Err)
}

func newRunTextWriter(
	f *Factory,
	renderer *output.ProgressRenderer,
	raw bool,
) *output.TextStreamWriter {
	renderMD := !f.Flags.JSON && !raw && output.ColorEnabled(f.IO.IsOutTTY)
	return output.NewTextStreamWriter(f.IO.Out, output.TextStreamOptions{
		Disabled:       f.Flags.JSON,
		RenderMarkdown: renderMD,
		TermWidth:      f.IO.OutWidth,
		BeforeFirst:    renderer.Flush,
		OnDraftDelta:   renderer.OnDraftDelta,
	})
}

func buildRunnerCallbacks(
	renderer *output.ProgressRenderer,
	textOut *output.TextStreamWriter,
) runner.Callbacks {
	return runner.Callbacks{
		OnFrame: func(frame agui.Frame) {
			switch frame.Event.Type {
			case agui.EventTextMessageEnd:
				if frame.Event.SubagentRunID == "" {
					textOut.EnsureNewline()
				}
			case agui.EventRunFinished, agui.EventRunError:
				textOut.EnsureNewline()
			}
			renderer.OnFrame(frame)
		},
		OnTextDelta: textOut.WriteDelta,
		OnReconnect: renderer.OnReconnect,
		OnInfo:      renderer.Info,
		OnWarn: func(format string, args ...any) {
			renderer.Info("warning: "+format, args...)
		},
	}
}

func emitAsyncResult(f *Factory, receipt *state.RunReceipt) error {
	if f.Flags.JSON {
		return output.WriteJSON(f.IO.Out, receipt)
	}
	pairs := []output.KV{
		{Key: "Run ID", Value: receipt.RunID},
	}
	if receipt.ThreadID != "" {
		pairs = append(pairs, output.KV{Key: "Thread ID", Value: receipt.ThreadID})
	}
	pairs = append(pairs, output.KV{
		Key:   "Status",
		Value: output.NewTheme(output.ColorEnabled(f.IO.IsOutTTY)).Status(receipt.Status),
	})
	return output.RenderKeyValues(f.IO, pairs)
}

func emitTerminalResult(
	f *Factory,
	textOut *output.TextStreamWriter,
	receipt *state.RunReceipt,
	outputPath string,
	runErr error,
) error {
	if outputPath != "" && receipt.Answer != "" {
		content := receipt.Answer
		if !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		if err := fsutil.WriteFileAtomic(outputPath, []byte(content), 0o755, 0o644); err != nil {
			return fmt.Errorf("write output file %s: %w", outputPath, err)
		}
		if !f.Flags.Quiet {
			theme := output.NewTheme(output.ColorEnabled(f.IO.IsErrTTY))
			_, _ = fmt.Fprintf(f.IO.ErrOut, "%s %s\n",
				theme.Success(output.IconSuccess), theme.Muted("saved answer to "+outputPath))
		}
	}

	if f.Flags.JSON {
		if err := output.WriteJSON(f.IO.Out, receipt); err != nil {
			return err
		}
		return runErr
	}
	textOut.Finish(receipt.Answer)
	if !f.Flags.Quiet && runErr == nil {
		theme := output.NewTheme(output.ColorEnabled(f.IO.IsErrTTY))
		parts := make([]string, 0, 5)
		if receipt.DurationMS > 0 {
			dur := time.Duration(receipt.DurationMS) * time.Millisecond
			parts = append(parts, output.FormatDuration(dur))
		}
		if receipt.Usage != nil && receipt.Usage.TotalTokens > 0 {
			parts = append(parts, output.FormatTokens(receipt.Usage.TotalTokens)+" tokens")
		}
		if receipt.ConfirmedCredits != nil {
			parts = append(parts, fmt.Sprintf("%d credits", *receipt.ConfirmedCredits))
		}
		parts = append(parts, receipt.RunID)
		if f.Flags.Verbose && receipt.ThreadID != "" {
			parts = append(parts, "thread "+receipt.ThreadID)
		}
		if f.IO.IsErrTTY {
			_, _ = fmt.Fprintln(f.IO.ErrOut)
		}
		_, _ = fmt.Fprintf(f.IO.ErrOut, "%s %s\n",
			theme.Accent(output.IconAgent), theme.Muted(strings.Join(parts, " · ")))
	}
	return runErr
}
