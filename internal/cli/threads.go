package cli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
)

func newThreadsCommand(f *Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "threads",
		GroupID: groupCore,
		Short:   "List or inspect locally stored conversation threads",
	}
	cmd.AddCommand(
		newThreadsListCommand(f),
		newThreadsShowCommand(f),
	)
	return cmd
}

func newThreadsListCommand(f *Factory) *cobra.Command {
	limit := 20
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List local conversation threads for the active profile",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if limit < 0 {
				return exitcode.New(exitcode.Usage, "--limit must be zero or positive")
			}
			return runThreadsList(f, limit)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "Maximum number of threads to display (0 shows all)")
	return cmd
}

func runThreadsList(f *Factory, limit int) error {
	resolved, err := f.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}
	records, err := f.StateStore().ListThreads(resolved.Profile, limit)
	if err != nil {
		return err
	}
	if f.Flags.JSON {
		if records == nil {
			records = []*state.ThreadRecord{}
		}
		return output.WriteJSON(f.IO.Out, records)
	}
	if len(records) == 0 {
		_, _ = fmt.Fprintf(f.IO.Out, "No local threads found for profile %q.\n", resolved.Profile)
		return nil
	}

	rows := make([][]string, 0, len(records))
	for _, rec := range records {
		turns := len(rec.Messages) / 2
		if rec.PendingTurn != nil {
			turns++
		}
		preview := latestUserPromptPreview(rec, 32)
		updated := "-"
		if !rec.UpdatedAt.IsZero() {
			updated = rec.UpdatedAt.UTC().Format("2006-01-02 15:04")
		}
		rows = append(rows, []string{
			rec.ThreadID,
			rec.BrandID,
			fmt.Sprintf("%d", turns),
			updated,
			preview,
		})
	}
	return output.RenderTable(f.IO, []string{"THREAD ID", "BRAND ID", "TURNS", "UPDATED (UTC)", "LAST PROMPT"}, rows)
}

func newThreadsShowCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:               "show <thread_id>",
		Short:             "Show saved dialogue history for a local thread",
		ValidArgsFunction: completeThreadIDs(f),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return exitcode.New(exitcode.Usage, "exactly one <thread_id> argument is required")
			}
			if err := state.ValidateClientID(strings.TrimSpace(args[0])); err != nil {
				return exitcode.Wrap(exitcode.Usage, err.Error(), err)
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error {
			return runThreadsShow(f, strings.TrimSpace(args[0]))
		},
	}
}

func runThreadsShow(f *Factory, threadID string) error {
	resolved, err := f.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}
	rec, err := f.StateStore().LoadThread(resolved.Profile, threadID)
	if errors.Is(err, state.ErrThreadNotFound) {
		return exitcode.WithHint(
			exitcode.Usage,
			fmt.Sprintf("thread %q not found in profile %q", threadID, resolved.Profile),
			"run `answerbit threads list` to view available local threads",
		)
	}
	if err != nil {
		return err
	}
	if f.Flags.JSON {
		return output.WriteJSON(f.IO.Out, rec)
	}

	pairs := []output.KV{
		{Key: "Thread ID", Value: rec.ThreadID},
		{Key: "Profile", Value: rec.Profile},
		{Key: "Brand ID", Value: rec.BrandID},
	}
	if rec.ConversationID != "" {
		pairs = append(pairs, output.KV{Key: "Conversation ID", Value: rec.ConversationID})
	}
	if !rec.UpdatedAt.IsZero() {
		pairs = append(pairs, output.KV{Key: "Updated At", Value: rec.UpdatedAt.UTC().Format(time.RFC3339)})
	}
	if err := output.RenderKeyValues(f.IO, pairs); err != nil {
		return err
	}

	theme := output.NewTheme(output.ColorEnabled(f.IO.IsOutTTY))
	renderMD := output.ColorEnabled(f.IO.IsOutTTY)
	for _, msg := range rec.Messages {
		_, _ = fmt.Fprintln(f.IO.Out)
		if msg.Role == "user" {
			_, _ = fmt.Fprintf(f.IO.Out, "%s %s\n", theme.Accent(output.IconPending), theme.Bold("You"))
			_, _ = fmt.Fprintln(f.IO.Out, msg.Content)
		} else {
			_, _ = fmt.Fprintf(f.IO.Out, "%s %s\n", theme.Success(output.IconAgent), theme.Bold("Answerbit"))
			body := msg.Content
			if renderMD {
				body = output.RenderMarkdown(body, f.IO.OutWidth)
			}
			_, _ = fmt.Fprintln(f.IO.Out, strings.TrimRight(body, "\n"))
		}
	}
	if rec.PendingTurn != nil {
		_, _ = fmt.Fprintln(f.IO.Out)
		_, _ = fmt.Fprintf(f.IO.Out, "%s %s %s\n%s\n",
			theme.Warn(output.IconPending), theme.Bold("You"),
			theme.Muted("(pending "+rec.PendingTurn.RunID+")"),
			rec.PendingTurn.UserMessage.Content)
	}
	return nil
}

func latestUserPromptPreview(rec *state.ThreadRecord, maxRunes int) string {
	text := ""
	if rec.PendingTurn != nil {
		text = rec.PendingTurn.UserMessage.Content
	}
	if text == "" {
		for i := len(rec.Messages) - 1; i >= 0; i-- {
			if rec.Messages[i].Role == "user" {
				text = rec.Messages[i].Content
				break
			}
		}
	}
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= maxRunes {
		if text == "" {
			return "-"
		}
		return text
	}
	return string(runes[:maxRunes-1]) + "…"
}
