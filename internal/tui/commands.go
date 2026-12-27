package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

// slashCommand describes an interactive TUI command triggered with a leading "/".
type slashCommand struct {
	Name        string
	Description string
	Shortcut    string
}

func defaultSlashCommands() []slashCommand {
	return []slashCommand{
		{Name: "/brand", Description: "Switch target brand", Shortcut: "Ctrl+B"},
		{Name: "/threads", Description: "Browse & resume saved threads", Shortcut: ""},
		{Name: "/tools", Description: "Browse live Answerbit MCP tools (/mcp)", Shortcut: ""},
		{Name: "/new", Description: "Start a fresh conversation", Shortcut: "Ctrl+L"},
		{Name: "/credits", Description: "Refresh workspace & brand credits", Shortcut: ""},
		{Name: "/thinking", Description: "Expand or collapse reasoning blocks", Shortcut: "Ctrl+T"},
		{Name: "/copy", Description: "Copy the latest answer (raw Markdown)", Shortcut: ""},
		{Name: "/help", Description: "Show keyboard shortcuts & commands", Shortcut: ""},
		{Name: "/quit", Description: "Exit Answerbit CLI", Shortcut: "Ctrl+C"},
	}
}

func filterSlashCommands(commands []slashCommand, rawInput string) []slashCommand {
	trimmed := strings.TrimSpace(rawInput)
	if !strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, "\n") {
		return nil
	}
	needle := strings.ToLower(strings.Fields(trimmed)[0])
	matches := make([]slashCommand, 0, len(commands))
	for _, cmd := range commands {
		if strings.HasPrefix(strings.ToLower(cmd.Name), needle) {
			matches = append(matches, cmd)
		}
	}
	if len(matches) > 0 || needle == "/" {
		return matches
	}
	sub := strings.TrimPrefix(needle, "/")
	for _, cmd := range commands {
		if strings.Contains(strings.ToLower(cmd.Description), sub) {
			matches = append(matches, cmd)
		}
	}
	return matches
}

func renderSlashPopup(st Styles, matches []slashCommand, selected int, width int) string {
	if len(matches) == 0 {
		return ""
	}
	boxW := min(max(width-2, 40), 76)
	innerW := max(boxW-st.SlashBox.GetHorizontalFrameSize(), 20)

	lines := make([]string, 0, len(matches))
	for i, cmd := range matches {
		name := fmt.Sprintf("%-11s", cmd.Name)
		right := ""
		if cmd.Shortcut != "" {
			right = "  " + cmd.Shortcut
		}
		descWidth := max(innerW-lipgloss.Width(name)-lipgloss.Width(right)-3, 10)
		desc := ansi.Truncate(cmd.Description, descWidth, "…")
		row := " " + name + " " + desc + right
		if lipgloss.Width(row) < innerW {
			row += strings.Repeat(" ", innerW-lipgloss.Width(row))
		}
		if i == selected {
			lines = append(lines, st.SlashSelected.Render(ansi.Truncate(row, innerW, "…")))
		} else {
			styled := " " + st.Primary.Render(name) + " " + st.Subtle.Render(desc) + st.Muted.Render(right)
			lines = append(lines, ansi.Truncate(styled, innerW, "…"))
		}
	}
	return st.SlashBox.Width(boxW).Render(strings.Join(lines, "\n"))
}

type pickerKind int

const (
	pickerNone pickerKind = iota
	pickerBrand
	pickerThread
	pickerTool
)

// pickerItem represents one selectable row inside a modal picker dialog.
type pickerItem struct {
	ID       string
	Title    string
	Subtitle string
	Search   string
}

type pickerModal struct {
	kind     pickerKind
	title    string
	emptyMsg string
	items    []pickerItem
	filtered []pickerItem
	query    string
	selected int
	offset   int
}

func newPickerModal(kind pickerKind, title, emptyMsg string, items []pickerItem, currentID string) *pickerModal {
	p := &pickerModal{
		kind:     kind,
		title:    title,
		emptyMsg: emptyMsg,
		items:    items,
	}
	p.applyFilter()
	for i, it := range p.filtered {
		if it.ID == currentID {
			p.selected = i
			p.ensureVisible(maxPickerVisibleRows)
			break
		}
	}
	return p
}

const maxPickerVisibleRows = 10

func (p *pickerModal) applyFilter() {
	needle := strings.ToLower(strings.TrimSpace(p.query))
	if needle == "" {
		p.filtered = append([]pickerItem(nil), p.items...)
	} else {
		p.filtered = p.filtered[:0]
		for _, it := range p.items {
			hay := strings.ToLower(it.Title + " " + it.Subtitle + " " + it.ID + " " + it.Search)
			if strings.Contains(hay, needle) {
				p.filtered = append(p.filtered, it)
			}
		}
	}
	if p.selected >= len(p.filtered) {
		p.selected = max(len(p.filtered)-1, 0)
	}
	if p.selected < 0 {
		p.selected = 0
	}
	p.ensureVisible(maxPickerVisibleRows)
}

func (p *pickerModal) move(delta int) {
	if len(p.filtered) == 0 {
		return
	}
	p.selected = (p.selected + delta + len(p.filtered)) % len(p.filtered)
	p.ensureVisible(maxPickerVisibleRows)
}

func (p *pickerModal) ensureVisible(maxRows int) {
	if p.selected < p.offset {
		p.offset = p.selected
	}
	if p.selected >= p.offset+maxRows {
		p.offset = p.selected - maxRows + 1
	}
	if p.offset < 0 {
		p.offset = 0
	}
}

func (p *pickerModal) current() (pickerItem, bool) {
	if len(p.filtered) == 0 || p.selected < 0 || p.selected >= len(p.filtered) {
		return pickerItem{}, false
	}
	return p.filtered[p.selected], true
}

func (p *pickerModal) render(st Styles, termWidth, termHeight int) string {
	boxW := min(max(termWidth-6, 44), 84)
	innerW := max(boxW-st.DialogBox.GetHorizontalFrameSize(), 24)
	maxRows := min(maxPickerVisibleRows, max(termHeight-12, 4))
	p.ensureVisible(maxRows)

	countLabel := fmt.Sprintf("%d/%d", len(p.filtered), len(p.items))
	titleLine := st.DialogTitle.Render(output.IconAgent+" "+p.title) + "  " + st.Muted.Render(countLabel)

	queryText := p.query
	if queryText == "" {
		queryText = st.Muted.Render("type to filter…")
	} else {
		queryText = st.Text.Render(queryText) + st.Primary.Render("▎")
	}
	searchLine := st.Subtle.Render("Filter: ") + queryText
	divider := st.Separator.Render(strings.Repeat(output.IconSeparator, innerW))

	var bodyLines []string
	if len(p.filtered) == 0 {
		msg := p.emptyMsg
		if p.query != "" {
			msg = fmt.Sprintf("No matches for %q", p.query)
		}
		bodyLines = append(bodyLines, st.Muted.Render(msg))
	} else {
		end := min(p.offset+maxRows, len(p.filtered))
		for i := p.offset; i < end; i++ {
			it := p.filtered[i]
			prefix := "  "
			if i == p.selected {
				prefix = output.IconArrow + " "
			}
			lineText := prefix + it.Title
			if it.Subtitle != "" {
				lineText += "  " + it.Subtitle
			}
			if i == p.selected {
				truncated := ansi.Truncate(lineText, innerW, "…")
				if w := lipgloss.Width(truncated); w < innerW {
					truncated += strings.Repeat(" ", innerW-w)
				}
				bodyLines = append(bodyLines, st.DialogSelected.Render(truncated))
			} else {
				styled := prefix + st.Text.Render(it.Title)
				if it.Subtitle != "" {
					styled += "  " + st.Muted.Render(it.Subtitle)
				}
				bodyLines = append(bodyLines, ansi.Truncate(styled, innerW, "…"))
			}
		}
	}

	footer := st.Muted.Render("↑/↓ navigate · Enter select · Esc close")
	content := strings.Join([]string{
		titleLine,
		searchLine,
		divider,
		strings.Join(bodyLines, "\n"),
		divider,
		footer,
	}, "\n")

	return st.DialogBox.Width(boxW).Render(content)
}
