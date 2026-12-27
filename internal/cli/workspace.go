package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

func newWorkspaceCommand(f *Factory) *cobra.Command {
	var (
		query string
		limit int
	)
	cmd := &cobra.Command{
		Use:     "workspace",
		GroupID: groupOpenAPI,
		Short:   "Inspect the workspace and brands accessible to the current API key",
		Example: "  answerbit workspace\n" +
			"  answerbit workspace --query acme\n" +
			"  answerbit workspace --limit 20",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 0 {
				return exitcode.New(exitcode.Usage, "--limit must be zero or positive")
			}
			return runWorkspace(cmd.Context(), f, strings.TrimSpace(query), limit)
		},
	}
	cmd.Flags().StringVar(&query, "query", "", "Filter brands by case-insensitive ID, name, or alias substring")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of brands to display (0 shows all)")
	return cmd
}

func runWorkspace(ctx context.Context, f *Factory, query string, limit int) error {
	resolved, err := f.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}
	apiClient, err := f.NewClient(resolved)
	if err != nil {
		return err
	}
	resp, err := apiClient.GetWorkspace(ctx)
	if err != nil {
		return err
	}

	ws := resp.Data
	totalBrands := len(ws.Brands)
	if query != "" {
		ws.Brands = filterWorkspaceBrands(ws.Brands, query)
	}
	matchedCount := len(ws.Brands)
	if limit > 0 && len(ws.Brands) > limit {
		ws.Brands = ws.Brands[:limit]
	}

	if f.Flags.JSON {
		return output.WriteJSON(f.IO.Out, ws)
	}

	theme := output.NewTheme(output.ColorEnabled(f.IO.IsOutTTY))
	countMeta := fmt.Sprintf("%d brands", totalBrands)
	if query != "" {
		countMeta = fmt.Sprintf("%d of %d brands matched", matchedCount, totalBrands)
	}
	output.RenderHeader(f.IO, ws.Workspace.Name, ws.Workspace.ID, countMeta)

	if ws.Subscription != nil {
		pairs := []output.KV{
			{
				Key: "Plan",
				Value: fmt.Sprintf("%s %s",
					theme.Bold(ws.Subscription.Plan),
					theme.Muted(fmt.Sprintf("(%s, expires %s)",
						ws.Subscription.Status, ws.Subscription.ExpiresAt.UTC().Format("2006-01-02"))),
				),
			},
		}
		if err := output.RenderKeyValues(f.IO, pairs); err != nil {
			return err
		}
	}

	if len(ws.Brands) == 0 {
		if query != "" {
			_, _ = fmt.Fprintf(f.IO.Out, "\nNo accessible brands matched %q.\n", query)
		} else {
			_, _ = fmt.Fprintln(f.IO.Out, "\nNo accessible brands found for this API key.")
		}
		return nil
	}

	_, _ = fmt.Fprintln(f.IO.Out)
	nameMax := 28
	modelsMax := max(min(f.IO.OutWidth, 132)-21-nameMax-6, 24)
	rows := make([][]string, 0, len(ws.Brands))
	for _, b := range ws.Brands {
		models := strings.Join(b.MonitorModels, ", ")
		if models == "" {
			models = "-"
		}
		name := b.Name
		if f.IO.IsOutTTY {
			name = output.TruncateWords(name, nameMax)
			models = output.TruncateWords(models, modelsMax)
		}
		rows = append(rows, []string{b.ID, name, models})
	}
	if err := output.RenderTable(f.IO, []string{"BRAND ID", "NAME", "MODELS"}, rows); err != nil {
		return err
	}
	if limit > 0 && matchedCount > limit {
		_, _ = fmt.Fprintf(f.IO.Out, "%s\n",
			theme.Muted(fmt.Sprintf("Showing %d of %d brands. Use --query or --limit 0 to see more.",
				len(ws.Brands), matchedCount)))
	}
	return nil
}

func newCreditsCommand(f *Factory) *cobra.Command {
	var (
		query string
		limit int
	)
	cmd := &cobra.Command{
		Use:     "credits",
		GroupID: groupOpenAPI,
		Short:   "Show remaining workspace and brand credit balances",
		Example: "  answerbit credits\n" +
			"  answerbit credits --query acme\n" +
			"  answerbit credits --limit 20",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 0 {
				return exitcode.New(exitcode.Usage, "--limit must be zero or positive")
			}
			return runCredits(cmd.Context(), f, strings.TrimSpace(query), limit)
		},
	}
	cmd.Flags().StringVar(&query, "query", "", "Filter brand credits by case-insensitive brand ID or name substring")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of brand credit rows to display (0 shows all)")
	return cmd
}

func runCredits(ctx context.Context, f *Factory, query string, limit int) error {
	resolved, err := f.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}
	apiClient, err := f.NewClient(resolved)
	if err != nil {
		return err
	}
	resp, err := apiClient.GetWorkspaceCredits(ctx)
	if err != nil {
		return err
	}

	brandNames := make(map[string]string)
	if !f.Flags.JSON {
		// Best-effort brand name lookup so human tables show readable names alongside snowflake IDs.
		if wsResp, werr := apiClient.GetWorkspace(ctx); werr == nil {
			for _, b := range wsResp.Data.Brands {
				brandNames[b.ID] = b.Name
			}
		}
	}

	data := resp.Data
	if query != "" {
		data.Brands = filterBrandCredits(data.Brands, brandNames, query)
	}
	matchedCount := len(data.Brands)
	if limit > 0 && len(data.Brands) > limit {
		data.Brands = data.Brands[:limit]
	}

	if f.Flags.JSON {
		return output.WriteJSON(f.IO.Out, data)
	}

	theme := output.NewTheme(output.ColorEnabled(f.IO.IsOutTTY))
	pairs := []output.KV{
		{Key: "Workspace ID", Value: data.WorkspaceID},
	}
	if wc := data.WorkspaceCredits; wc != nil {
		summary := fmt.Sprintf("available=%d frozen=%d used=%d granted=%d",
			wc.Available, wc.Frozen, wc.CurrentPeriod.Used, wc.CurrentPeriod.Granted)
		if f.IO.IsOutTTY {
			summary = fmt.Sprintf("%s available  ·  %s frozen  ·  %s used / %s granted",
				theme.Success(output.FormatCommas(wc.Available)),
				output.FormatCommas(wc.Frozen),
				output.FormatCommas(wc.CurrentPeriod.Used),
				output.FormatCommas(wc.CurrentPeriod.Granted),
			)
		}
		pairs = append(pairs, output.KV{Key: "Workspace Credits", Value: summary})
		if wc.NextExpiring != nil {
			expVal := fmt.Sprintf("%s on %s",
				output.FormatCommas(wc.NextExpiring.Amount),
				wc.NextExpiring.ExpiresAt.UTC().Format("2006-01-02"))
			pairs = append(pairs, output.KV{Key: "Next Expiring", Value: expVal})
		}
	}
	if err := output.RenderKeyValues(f.IO, pairs); err != nil {
		return err
	}

	if len(data.Brands) == 0 {
		return nil
	}

	_, _ = fmt.Fprintln(f.IO.Out)
	hasNames := len(brandNames) > 0
	rows := make([][]string, 0, len(data.Brands))
	for _, b := range data.Brands {
		usedStr := fmt.Sprintf("%d", b.Used)
		frozenStr := fmt.Sprintf("%d", b.Frozen)
		if f.IO.IsOutTTY {
			usedStr = output.FormatCommas(b.Used)
			frozenStr = output.FormatCommas(b.Frozen)
		}
		availStr := formatOptInt64(b.Available, f.IO.IsOutTTY)
		limitStr := formatOptInt64(b.Limit, f.IO.IsOutTTY)
		if hasNames {
			name := brandNames[b.BrandID]
			if name == "" {
				name = "-"
			}
			if f.IO.IsOutTTY {
				name = output.TruncateWords(name, 24)
			}
			rows = append(rows, []string{b.BrandID, name, b.Mode, availStr, usedStr, frozenStr, limitStr})
		} else {
			rows = append(rows, []string{b.BrandID, b.Mode, availStr, usedStr, frozenStr, limitStr})
		}
	}

	headers := []string{"BRAND ID", "MODE", "AVAILABLE", "USED", "FROZEN", "LIMIT"}
	if hasNames {
		headers = []string{"BRAND ID", "BRAND NAME", "MODE", "AVAILABLE", "USED", "FROZEN", "LIMIT"}
	}
	if err := output.RenderTable(f.IO, headers, rows); err != nil {
		return err
	}
	if limit > 0 && matchedCount > limit {
		_, _ = fmt.Fprintf(f.IO.Out, "%s\n",
			theme.Muted(fmt.Sprintf("Showing %d of %d brands. Use --query or --limit 0 to see more.",
				len(data.Brands), matchedCount)))
	}
	return nil
}

func filterWorkspaceBrands(brands []client.WorkspaceBrand, query string) []client.WorkspaceBrand {
	needle := strings.ToLower(query)
	out := make([]client.WorkspaceBrand, 0, len(brands))
	for _, b := range brands {
		if strings.Contains(strings.ToLower(b.ID), needle) ||
			strings.Contains(strings.ToLower(b.Name), needle) ||
			(b.Alias != nil && strings.Contains(strings.ToLower(*b.Alias), needle)) {
			out = append(out, b)
		}
	}
	return out
}

func filterBrandCredits(
	brands []client.BrandCredit,
	brandNames map[string]string,
	query string,
) []client.BrandCredit {
	needle := strings.ToLower(query)
	out := make([]client.BrandCredit, 0, len(brands))
	for _, b := range brands {
		name := strings.ToLower(brandNames[b.BrandID])
		if strings.Contains(strings.ToLower(b.BrandID), needle) ||
			(name != "" && strings.Contains(name, needle)) {
			out = append(out, b)
		}
	}
	return out
}

func formatOptInt64(v *int64, commas bool) string {
	if v == nil {
		return "unlimited"
	}
	if commas {
		return output.FormatCommas(*v)
	}
	return fmt.Sprintf("%d", *v)
}
