package output

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
)

// Minimal monochrome/semantic glyphs inspired by Charm Crush.
const (
	IconPending   = "●"
	IconSuccess   = "✓"
	IconError     = "×"
	IconWarn      = "!"
	IconAgent     = "◇"
	IconArrow     = "→"
	IconBullet    = "•"
	IconBorder    = "│"
	IconSeparator = "─"
)

// Palette defines Answerbit's semantic terminal color tokens.
// Every output component (tables, progress, Markdown, errors) derives its styling from this palette.
type Palette struct {
	IsLight   bool
	Primary   string
	Accent    string
	FgSubtle  string
	FgMuted   string
	Separator string
	Success   string
	Warning   string
	Error     string
	CodeBg    string
}

// DefaultPalette returns a dark- or light-adapted Answerbit palette based on COLORFGBG
// without emitting OSC terminal queries.
func DefaultPalette() Palette {
	if isLightTerminal() {
		return Palette{
			IsLight:   true,
			Primary:   "#4F46E5",
			Accent:    "#4338CA",
			FgSubtle:  "#4B5563",
			FgMuted:   "#6B7280",
			Separator: "#D1D5DB",
			Success:   "#059669",
			Warning:   "#D97706",
			Error:     "#DC2626",
			CodeBg:    "#F3F4F6",
		}
	}
	return Palette{
		IsLight:   false,
		Primary:   "#818CF8",
		Accent:    "#A5B4FC",
		FgSubtle:  "#9CA3AF",
		FgMuted:   "#6B7280",
		Separator: "#374151",
		Success:   "#34D399",
		Warning:   "#FBBF24",
		Error:     "#F87171",
		CodeBg:    "#1F2937",
	}
}

func isLightTerminal() bool {
	raw := strings.TrimSpace(os.Getenv("COLORFGBG"))
	if raw == "" {
		return false
	}
	parts := strings.Split(raw, ";")
	bg, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil {
		return false
	}
	// Standard ANSI light background indices are 7 (white) and 15 (bright white).
	return bg == 7 || bg == 15
}

// Theme encapsulates Answerbit's calm-neutral terminal styles built from a single Palette.
// When color is disabled, every helper returns plain unstyled text with zero ANSI sequences.
type Theme struct {
	enabled bool
	palette Palette

	accent    lipgloss.Style
	subtle    lipgloss.Style
	muted     lipgloss.Style
	ok        lipgloss.Style
	warn      lipgloss.Style
	err       lipgloss.Style
	bold      lipgloss.Style
	separator lipgloss.Style
}

// NewTheme builds a Theme that emits ANSI styling only when enabled is true.
func NewTheme(enabled bool) Theme {
	p := DefaultPalette()
	return Theme{
		enabled:   enabled,
		palette:   p,
		accent:    lipgloss.NewStyle().Foreground(lipgloss.Color(p.Primary)),
		subtle:    lipgloss.NewStyle().Foreground(lipgloss.Color(p.FgSubtle)),
		muted:     lipgloss.NewStyle().Foreground(lipgloss.Color(p.FgMuted)),
		ok:        lipgloss.NewStyle().Foreground(lipgloss.Color(p.Success)),
		warn:      lipgloss.NewStyle().Foreground(lipgloss.Color(p.Warning)),
		err:       lipgloss.NewStyle().Foreground(lipgloss.Color(p.Error)),
		bold:      lipgloss.NewStyle().Bold(true),
		separator: lipgloss.NewStyle().Foreground(lipgloss.Color(p.Separator)),
	}
}

// Palette returns the active semantic color tokens.
func (t Theme) Palette() Palette {
	return t.palette
}

// Accent renders text in Answerbit's primary indigo tone.
func (t Theme) Accent(s string) string {
	if !t.enabled {
		return s
	}
	return t.accent.Render(s)
}

// Subtle renders secondary labels and table headers.
func (t Theme) Subtle(s string) string {
	if !t.enabled {
		return s
	}
	return t.subtle.Render(s)
}

// Muted renders low-emphasis metadata such as durations, IDs, and hints.
func (t Theme) Muted(s string) string {
	if !t.enabled {
		return s
	}
	return t.muted.Render(s)
}

// Success renders positive status text or checkmarks.
func (t Theme) Success(s string) string {
	if !t.enabled {
		return s
	}
	return t.ok.Render(s)
}

// Warn renders warning text or indicators.
func (t Theme) Warn(s string) string {
	if !t.enabled {
		return s
	}
	return t.warn.Render(s)
}

// Error renders red error text.
func (t Theme) Error(s string) string {
	if !t.enabled {
		return s
	}
	return t.err.Render(s)
}

// ErrorLabel renders bold red error labels.
func (t Theme) ErrorLabel(s string) string {
	if !t.enabled {
		return s
	}
	return t.err.Bold(true).Render(s)
}

// Bold renders emphasized text.
func (t Theme) Bold(s string) string {
	if !t.enabled {
		return s
	}
	return t.bold.Render(s)
}

// Divider renders a subtle horizontal rule of the requested column width.
func (t Theme) Divider(width int) string {
	if width <= 0 {
		width = 24
	}
	rule := strings.Repeat(IconSeparator, width)
	if !t.enabled {
		return rule
	}
	return t.separator.Render(rule)
}

// Status applies semantic color to known run or health statuses.
func (t Theme) Status(status string) string {
	if !t.enabled {
		return status
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "active", "ok", "pass":
		return t.ok.Render(IconSuccess + " " + status)
	case "running", "in_progress":
		return t.accent.Render(IconPending + " " + status)
	case "warn":
		return t.warn.Render(IconWarn + " " + status)
	case "failed", "error", "fail":
		return t.err.Render(IconError + " " + status)
	case "cancelled", "canceled", "skipped":
		return t.muted.Render(IconSeparator + " " + status)
	default:
		return status
	}
}

// FormatDuration formats a duration concisely for terminal progress and footer lines.
func FormatDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	mins := int(d / time.Minute)
	secs := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm%ds", mins, secs)
}

// FormatTokens formats token counts compactly (e.g. 842, 14.2k, 1.3m).
func FormatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fm", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}
