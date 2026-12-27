package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

func (m *Model) relayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	composerOuterW := max(m.width-2, 30)
	composerInnerW := max(composerOuterW-m.st.ComposerBox.GetHorizontalFrameSize(), 20)
	m.input.SetWidth(composerInnerW)

	headerH := 2
	composerH := m.input.Height() + m.st.ComposerBox.GetVerticalFrameSize()
	slashH := 0
	if len(m.slashMatches) > 0 && !m.running {
		slashH = len(m.slashMatches) + m.st.SlashBox.GetVerticalFrameSize()
	}
	statusH := 1
	vpH := max(m.height-headerH-composerH-slashH-statusH, 5)
	m.vp.SetWidth(max(m.width-2, 30))
	m.vp.SetHeight(vpH)
}

func (m *Model) refreshViewport() {
	contentW := max(m.width-4, 30)
	var blocks []string

	if len(m.turns) == 0 {
		blocks = append(blocks, RenderWelcomeBanner(m.st, WelcomeInfo{
			Version:       m.opts.Version,
			Profile:       m.opts.Resolved.Profile,
			BaseURL:       m.opts.Resolved.BaseURL,
			WorkspaceName: m.workspaceName,
			BrandLabel:    m.brandDisplayLabel(),
			CreditsLabel:  m.creditsLabel,
			NeedsBrand:    len(m.brands) > 1 && m.brandID == "",
			AuthMissing:   m.opts.Client == nil && m.workspaceName == "",
		}, contentW))
	} else {
		spinGlyph := m.spin.View()
		for _, turn := range m.turns {
			blocks = append(blocks, turn.Render(m.st, contentW, spinGlyph, m.expandThinking))
		}
	}

	if m.systemNote != "" {
		blocks = append(blocks, m.st.Muted.Render(m.systemNote))
	}

	m.vp.SetContent(strings.Join(blocks, "\n\n"))
	if m.follow {
		m.vp.GotoBottom()
	}
}

// View composes the top header, scrollable conversation viewport, composer/slash popup,
// optional modal picker, and bottom status bar into a Bubble Tea v2 View.
func (m *Model) View() tea.View {
	if !m.ready {
		v := tea.NewView("")
		v.AltScreen = true
		return v
	}

	header := m.renderHeader()
	body := lipgloss.NewStyle().Padding(0, 1).Render(m.vp.View())
	composer := m.renderComposer()
	status := m.renderStatusBar()

	screen := lipgloss.JoinVertical(lipgloss.Left, header, body, composer, status)

	if m.picker != nil {
		dialog := m.picker.render(m.st, m.width, m.height)
		screen = lipgloss.Place(
			m.width, m.height,
			lipgloss.Center, lipgloss.Center,
			dialog,
		)
	}

	v := tea.NewView(screen)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "Answerbit CLI"
	if m.running {
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarIndeterminate, 0)
	}
	return v
}

func (m *Model) renderHeader() string {
	left := RenderMiniIcon() + " " + GradientText("Answerbit", true, "#6366F1", "#38BDF8")
	if brand := m.brandDisplayLabel(); brand != "" {
		left += "  " + m.st.HeaderPill.Render(brand)
	} else if m.opts.Client != nil && len(m.brands) > 1 {
		left += "  " + m.st.Warn.Render("select brand (Ctrl+B)")
	}

	rightParts := make([]string, 0, 3)
	if m.threadID != "" {
		rightParts = append(rightParts, shortID(m.threadID))
	}
	if m.creditsAvail != nil {
		rightParts = append(rightParts, output.FormatCommas(*m.creditsAvail)+" credits")
	}
	if m.opts.Resolved.Profile != "" && m.opts.Resolved.Profile != config.DefaultProfile {
		rightParts = append(rightParts, m.opts.Resolved.Profile)
	}
	right := m.st.Muted.Render(strings.Join(rightParts, " · "))

	innerW := max(m.width-m.st.HeaderBar.GetHorizontalFrameSize(), 20)
	gap := max(innerW-lipgloss.Width(left)-lipgloss.Width(right), 1)
	row := left + strings.Repeat(" ", gap) + right
	if lipgloss.Width(row) > innerW {
		row = ansi.Truncate(row, innerW, "…")
	}
	return m.st.HeaderBar.Width(m.width).Render(row)
}

func (m *Model) renderComposer() string {
	boxW := max(m.width-2, 30)
	style := m.st.ComposerActive
	content := m.input.View()
	if m.running {
		style = m.st.ComposerBox
		content = m.st.Primary.Render(m.spin.View()) + " " +
			m.st.Subtle.Render("Agent is running…") + "  " +
			m.st.Muted.Render("press Ctrl+C to cancel")
	}
	box := lipgloss.NewStyle().Padding(0, 1).Render(style.Width(boxW).Render(content))
	if len(m.slashMatches) > 0 && !m.running {
		popup := lipgloss.NewStyle().Padding(0, 1).Render(
			renderSlashPopup(m.st, m.slashMatches, m.slashSelected, m.width),
		)
		return lipgloss.JoinVertical(lipgloss.Left, popup, box)
	}
	return box
}

func (m *Model) renderStatusBar() string {
	var left string
	switch {
	case m.toast != "":
		left = m.st.Success.Render(output.IconSuccess+" ") + m.st.Subtle.Render(m.toast)
	case m.running:
		left = m.st.Muted.Render("Ctrl+C cancel · Ctrl+T thinking · PgUp/PgDn scroll")
	default:
		left = m.st.Muted.Render("Enter send · / commands · Ctrl+B brand · Ctrl+T thinking · Ctrl+L new · Ctrl+C quit")
	}

	var rightParts []string
	if m.totalTokens > 0 {
		rightParts = append(rightParts, output.FormatTokens(m.totalTokens)+" tokens")
	}
	if !m.follow && len(m.turns) > 0 {
		rightParts = append(rightParts, "scrolled")
	}
	right := m.st.Muted.Render(strings.Join(rightParts, " · "))

	innerW := max(m.width-m.st.StatusBar.GetHorizontalFrameSize(), 20)
	gap := max(innerW-lipgloss.Width(left)-lipgloss.Width(right), 1)
	line := left + strings.Repeat(" ", gap) + right
	if lipgloss.Width(line) > innerW {
		line = ansi.Truncate(line, innerW, "…")
	}
	return m.st.StatusBar.Width(m.width).Render(line)
}
