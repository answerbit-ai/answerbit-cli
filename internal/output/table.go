package output

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
)

// RenderHeader writes a minimal Crush-inspired single-line header on TTYs or a clean line on pipes.
func RenderHeader(streams IOStreams, title string, meta ...string) {
	theme := NewTheme(ColorEnabled(streams.IsOutTTY))
	parts := make([]string, 0, len(meta))
	for _, m := range meta {
		if trimmed := strings.TrimSpace(m); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) == 0 {
		_, _ = fmt.Fprintf(streams.Out, "%s %s\n", theme.Accent(IconAgent), theme.Bold(title))
		return
	}
	suffix := strings.Join(parts, " · ")
	_, _ = fmt.Fprintf(streams.Out, "%s %s  %s\n",
		theme.Accent(IconAgent), theme.Bold(title), theme.Muted(suffix))
}

// RenderTable writes a borderless header-rule table on interactive TTYs or a clean tabwriter table on pipes.
func RenderTable(streams IOStreams, headers []string, rows [][]string) error {
	if !ColorEnabled(streams.IsOutTTY) {
		tw := NewTabWriter(streams.Out)
		_, _ = fmt.Fprintln(tw, strings.Join(headers, "\t"))
		for _, row := range rows {
			_, _ = fmt.Fprintln(tw, strings.Join(row, "\t"))
		}
		return tw.Flush()
	}

	theme := NewTheme(true)
	p := theme.Palette()
	statusCol := -1
	modeCol := -1
	for i, h := range headers {
		switch strings.ToUpper(strings.TrimSpace(h)) {
		case "STATUS":
			statusCol = i
		case "MODE":
			modeCol = i
		}
	}

	displayRows := make([][]string, len(rows))
	for i, row := range rows {
		copied := make([]string, len(row))
		copy(copied, row)
		if statusCol >= 0 && statusCol < len(copied) {
			copied[statusCol] = decorateStatusCell(copied[statusCol])
		}
		displayRows[i] = copied
	}

	headerStyle := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color(p.FgSubtle)).
		Padding(0, 2, 0, 0)
	cellStyle := lipgloss.NewStyle().Padding(0, 2, 0, 0)

	tbl := table.New().
		Border(lipgloss.NormalBorder()).
		BorderTop(false).
		BorderBottom(false).
		BorderLeft(false).
		BorderRight(false).
		BorderColumn(false).
		BorderRow(false).
		BorderHeader(true).
		BorderStyle(theme.separator).
		Headers(headers...).
		Rows(displayRows...).
		StyleFunc(func(row, col int) lipgloss.Style {
			if row == table.HeaderRow {
				return headerStyle
			}
			if col == statusCol && row >= 0 && row < len(rows) && col < len(rows[row]) {
				switch strings.ToLower(strings.TrimSpace(rows[row][col])) {
				case "completed", "active", "ok", "pass":
					return cellStyle.Foreground(lipgloss.Color(p.Success))
				case "running", "in_progress":
					return cellStyle.Foreground(lipgloss.Color(p.Primary))
				case "warn":
					return cellStyle.Foreground(lipgloss.Color(p.Warning))
				case "failed", "fail", "error":
					return cellStyle.Foreground(lipgloss.Color(p.Error))
				case "cancelled", "canceled", "skipped":
					return cellStyle.Foreground(lipgloss.Color(p.FgMuted))
				}
			}
			if col == modeCol && row >= 0 && row < len(rows) && col < len(rows[row]) {
				switch strings.ToLower(strings.TrimSpace(rows[row][col])) {
				case "write", "limited":
					return cellStyle.Foreground(lipgloss.Color(p.Warning))
				case "read", "unlimited":
					return cellStyle.Foreground(lipgloss.Color(p.FgMuted))
				}
			}
			return cellStyle
		})

	// Only constrain table width for 2-3 column layouts with a long trailing description column
	// (such as doctor or workspace). Multi-column ID listings stay unwrapped so headers never collapse to "…".
	if len(headers) <= 3 && streams.OutWidth > 40 {
		tbl = tbl.Width(min(streams.OutWidth, 132))
	}
	_, err := fmt.Fprintln(streams.Out, tbl.Render())
	return err
}

func decorateStatusCell(raw string) string {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "completed", "active", "ok", "pass":
		return IconSuccess + " " + s
	case "running", "in_progress":
		return IconPending + " " + s
	case "warn":
		return IconWarn + " " + s
	case "failed", "fail", "error":
		return IconError + " " + s
	case "cancelled", "canceled", "skipped":
		return IconSeparator + " " + s
	default:
		return raw
	}
}

// KV represents a key-value pair for aligned metadata views.
type KV struct {
	Key   string
	Value string
}

// RenderKeyValues renders aligned key-value pairs with subtle labels on TTYs.
func RenderKeyValues(streams IOStreams, pairs []KV) error {
	tw := NewTabWriter(streams.Out)
	theme := NewTheme(ColorEnabled(streams.IsOutTTY))
	for _, pair := range pairs {
		_, _ = fmt.Fprintf(tw, "%s\t%s\n", theme.Subtle(pair.Key+":"), pair.Value)
	}
	return tw.Flush()
}
