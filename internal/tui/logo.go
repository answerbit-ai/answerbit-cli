package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

// Pixel color indices derived directly from Answerbit-logo.svg:
//
//	#6366F1 rounded square with three progressively shorter, softer white bars:
//	- top bar:    #FFFFFF (100% white)
//	- middle bar: #C1C2F9 (60% white over #6366F1)
//	- bottom bar: #A1A3F7 (40% white over #6366F1)
const (
	pxEmpty  = '.'
	pxBg     = 'B'
	pxBar1   = '1'
	pxBar2   = '2'
	pxBar3   = '3'
	brandHex = "#6366F1"
	bar1Hex  = "#FFFFFF"
	bar2Hex  = "#C1C2F9"
	bar3Hex  = "#A1A3F7"
)

// iconGrid is a 10x10 pixel matrix representing Answerbit-logo.svg.
// Rendered as 10 columns x 5 terminal rows using Unicode half-blocks (▀/▄/█)
// so it forms a crisp square icon in monospace terminals.
var iconGrid = [10]string{
	".BBBBBBBB.",
	"BBBBBBBBBB",
	"BB111111BB",
	"BBBBBBBBBB",
	"BB22222BBB",
	"BBBBBBBBBB",
	"BB3333BBBB",
	"BBBBBBBBBB",
	"BBBBBBBBBB",
	".BBBBBBBB.",
}

// RenderPixelIcon renders the Answerbit geometric pixel icon (10 cols x 5 rows).
func RenderPixelIcon() string {
	rows := make([]string, 0, len(iconGrid)/2)
	for y := 0; y < len(iconGrid); y += 2 {
		topRow := iconGrid[y]
		botRow := iconGrid[y+1]
		var line strings.Builder
		for x := 0; x < len(topRow); x++ {
			line.WriteString(renderHalfBlockCell(topRow[x], botRow[x]))
		}
		rows = append(rows, line.String())
	}
	return strings.Join(rows, "\n")
}

// RenderMiniIcon renders a compact single-line 3-bar Answerbit emblem for the top header bar.
func RenderMiniIcon() string {
	bg := lipgloss.Color(brandHex)
	s1 := lipgloss.NewStyle().Background(bg).Foreground(lipgloss.Color(bar1Hex)).Render("▀")
	s2 := lipgloss.NewStyle().Background(bg).Foreground(lipgloss.Color(bar2Hex)).Render("▀")
	s3 := lipgloss.NewStyle().Background(bg).Foreground(lipgloss.Color(bar3Hex)).Render("▄")
	return s1 + s2 + s3
}

func renderHalfBlockCell(top, bot byte) string {
	if top == pxEmpty && bot == pxEmpty {
		return " "
	}
	if top == bot {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(pixelColor(top))).Render("█")
	}
	if top == pxEmpty {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(pixelColor(bot))).Render("▄")
	}
	if bot == pxEmpty {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(pixelColor(top))).Render("▀")
	}
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(pixelColor(top))).
		Background(lipgloss.Color(pixelColor(bot))).
		Render("▀")
}

func pixelColor(code byte) string {
	switch code {
	case pxBar1:
		return bar1Hex
	case pxBar2:
		return bar2Hex
	case pxBar3:
		return bar3Hex
	default:
		return brandHex
	}
}

// GradientText renders text with a smooth horizontal 1D color gradient using lipgloss.Blend1D.
func GradientText(text string, bold bool, fromHex, toHex string) string {
	runes := []rune(text)
	if len(runes) == 0 {
		return ""
	}
	if len(runes) == 1 {
		st := lipgloss.NewStyle().Foreground(lipgloss.Color(fromHex))
		if bold {
			st = st.Bold(true)
		}
		return st.Render(text)
	}
	ramp := lipgloss.Blend1D(len(runes), lipgloss.Color(fromHex), lipgloss.Color(toHex))
	var b strings.Builder
	for i, r := range runes {
		st := lipgloss.NewStyle().Foreground(ramp[i])
		if bold {
			st = st.Bold(true)
		}
		b.WriteString(st.Render(string(r)))
	}
	return b.String()
}

// WelcomeInfo carries metadata shown inside the landing welcome banner.
type WelcomeInfo struct {
	Version       string
	Profile       string
	BaseURL       string
	WorkspaceName string
	BrandLabel    string
	CreditsLabel  string
	NeedsBrand    bool
	AuthMissing   bool
}

// RenderWelcomeBanner renders the Answerbit landing hero with pixel logo, gradient wordmark,
// active workspace/brand/credit summary, and quick slash-command hints.
func RenderWelcomeBanner(st Styles, info WelcomeInfo, width int) string {
	icon := RenderPixelIcon()

	ver := info.Version
	if ver == "" {
		ver = "dev"
	}
	wordmark := GradientText("ANSWERBIT", true, "#6366F1", "#38BDF8") +
		"  " + st.Muted.Render("GEO Agent CLI · "+ver)

	metaLines := []string{
		wordmark,
		st.Muted.Render(fmt.Sprintf("Profile   %s  ·  %s", info.Profile, info.BaseURL)),
	}
	if info.AuthMissing {
		metaLines = append(metaLines,
			st.Warn.Render("Auth      not configured — run `answerbit auth login --api-key <key>`"),
		)
	} else {
		ws := info.WorkspaceName
		if ws == "" {
			ws = "loading…"
		}
		brand := info.BrandLabel
		if brand == "" {
			if info.NeedsBrand {
				brand = st.Warn.Render("not selected (press Ctrl+B or /brand)")
			} else {
				brand = st.Muted.Render("resolving…")
			}
		} else {
			brand = st.Primary.Bold(true).Render(brand)
		}
		metaLines = append(metaLines,
			st.Subtle.Render("Workspace ")+st.Text.Render(ws),
			st.Subtle.Render("Brand     ")+brand,
		)
		if info.CreditsLabel != "" {
			metaLines = append(metaLines, st.Subtle.Render("Credits   ")+st.Success.Render(info.CreditsLabel))
		}
	}

	rightCol := strings.Join(metaLines, "\n")
	hero := lipgloss.JoinHorizontal(lipgloss.Center, icon, "   ", rightCol)

	cardW := min(max(width-2, 48), 88)
	innerW := max(cardW-st.WelcomeCard.GetHorizontalFrameSize(), 30)
	tips := strings.Join([]string{
		st.Muted.Render("Ask any GEO visibility, citation, ranking, or competitor question below."),
		st.Primary.Render("/brand") + st.Muted.Render(" switch  ·  ") +
			st.Primary.Render("/threads") + st.Muted.Render(" history  ·  ") +
			st.Primary.Render("/new") + st.Muted.Render(" fresh chat  ·  ") +
			st.Primary.Render("Ctrl+T") + st.Muted.Render(" thinking  ·  ") +
			st.Primary.Render("Ctrl+C") + st.Muted.Render(" quit"),
	}, "\n")

	card := st.WelcomeCard.Width(cardW).Render(
		strings.Join([]string{
			hero,
			st.Separator.Render(strings.Repeat(output.IconSeparator, innerW)),
			tips,
		}, "\n\n"),
	)
	if width > 0 {
		lines := strings.Split(card, "\n")
		for i, ln := range lines {
			if lipgloss.Width(ln) > width {
				lines[i] = ansi.Truncate(ln, width, "")
			}
		}
		return strings.Join(lines, "\n")
	}
	return card
}
