package tui

import (
	"charm.land/lipgloss/v2"

	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

// Styles centralizes every Lip Gloss style used by the interactive TUI.
// All colors derive from output.DefaultPalette so TUI and one-shot commands share one design language.
type Styles struct {
	Palette output.Palette

	Primary   lipgloss.Style
	Accent    lipgloss.Style
	Text      lipgloss.Style
	Subtle    lipgloss.Style
	Muted     lipgloss.Style
	Success   lipgloss.Style
	Warn      lipgloss.Style
	Error     lipgloss.Style
	Separator lipgloss.Style

	HeaderBar   lipgloss.Style
	HeaderPill  lipgloss.Style
	WelcomeCard lipgloss.Style

	UserBar      lipgloss.Style
	UserText     lipgloss.Style
	ThinkingBar  lipgloss.Style
	ThinkingText lipgloss.Style
	StepName     lipgloss.Style
	StepMeta     lipgloss.Style

	ComposerBox    lipgloss.Style
	ComposerActive lipgloss.Style
	SlashBox       lipgloss.Style
	SlashSelected  lipgloss.Style
	DialogBox      lipgloss.Style
	DialogTitle    lipgloss.Style
	DialogSelected lipgloss.Style
	StatusBar      lipgloss.Style
}

// NewStyles constructs the TUI style bundle from Answerbit's semantic palette.
func NewStyles() Styles {
	p := output.DefaultPalette()

	surfaceBg := "#161822"
	selectedBg := "#252941"
	pillBg := "#1F2437"
	if p.IsLight {
		surfaceBg = "#F8FAFC"
		selectedBg = "#E0E7FF"
		pillBg = "#EEF2FF"
	}

	return Styles{
		Palette: p,

		Primary:   lipgloss.NewStyle().Foreground(lipgloss.Color(p.Primary)),
		Accent:    lipgloss.NewStyle().Foreground(lipgloss.Color(p.Accent)),
		Text:      lipgloss.NewStyle(),
		Subtle:    lipgloss.NewStyle().Foreground(lipgloss.Color(p.FgSubtle)),
		Muted:     lipgloss.NewStyle().Foreground(lipgloss.Color(p.FgMuted)),
		Success:   lipgloss.NewStyle().Foreground(lipgloss.Color(p.Success)),
		Warn:      lipgloss.NewStyle().Foreground(lipgloss.Color(p.Warning)),
		Error:     lipgloss.NewStyle().Foreground(lipgloss.Color(p.Error)),
		Separator: lipgloss.NewStyle().Foreground(lipgloss.Color(p.Separator)),

		HeaderBar: lipgloss.NewStyle().
			Padding(0, 1).
			Border(lipgloss.NormalBorder(), false, false, true, false).
			BorderForeground(lipgloss.Color(p.Separator)),
		HeaderPill: lipgloss.NewStyle().
			Background(lipgloss.Color(pillBg)).
			Foreground(lipgloss.Color(p.Primary)).
			Padding(0, 1).
			Bold(true),
		WelcomeCard: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(p.Separator)).
			Padding(1, 2),

		UserBar: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.Primary)).
			Bold(true),
		UserText: lipgloss.NewStyle().
			Bold(true),
		ThinkingBar: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.Separator)),
		ThinkingText: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.FgMuted)).
			Italic(true),
		StepName: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.FgSubtle)),
		StepMeta: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.FgMuted)),

		ComposerBox: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(p.Separator)).
			Padding(0, 1),
		ComposerActive: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(p.Primary)).
			Padding(0, 1),
		SlashBox: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(p.Separator)).
			Background(lipgloss.Color(surfaceBg)).
			Padding(0, 1),
		SlashSelected: lipgloss.NewStyle().
			Background(lipgloss.Color(selectedBg)).
			Foreground(lipgloss.Color(p.Primary)).
			Bold(true),
		DialogBox: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color(p.Primary)).
			Background(lipgloss.Color(surfaceBg)).
			Padding(1, 2),
		DialogTitle: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.Primary)).
			Bold(true),
		DialogSelected: lipgloss.NewStyle().
			Background(lipgloss.Color(selectedBg)).
			Foreground(lipgloss.Color(p.Primary)).
			Bold(true),
		StatusBar: lipgloss.NewStyle().
			Padding(0, 1).
			Foreground(lipgloss.Color(p.FgMuted)),
	}
}
