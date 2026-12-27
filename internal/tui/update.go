package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"

	"github.com/answerbit-ai/answerbit-cli/internal/mcpclient"
)

// Update handles all Bubble Tea messages centrally.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = max(msg.Width, 40)
		m.height = max(msg.Height, 14)
		m.ready = true
		m.relayout()
		m.refreshViewport()
		return m, nil

	case bootstrapMsg:
		m.handleBootstrap(msg)
		m.relayout()
		m.refreshViewport()
		return m, nil

	case creditsLoadedMsg:
		if msg.err != nil {
			return m, m.showToast("failed to refresh credits: " + msg.err.Error())
		}
		m.applyCreditsData(msg.credits)
		return m, m.showToast("Credits: " + m.creditsLabel)

	case mcpToolsLoadedMsg:
		if msg.err != nil {
			return m, m.showToast("MCP tools error: " + msg.err.Error())
		}
		m.mcpTools = msg.tools
		m.openToolPicker()
		return m, nil

	case clearToastMsg:
		if msg.seq == m.toastSeq {
			m.toast = ""
		}
		return m, nil

	case spinner.TickMsg:
		if !m.running {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		m.refreshViewport()
		return m, cmd

	case mdFlushTickMsg:
		if !m.running {
			return m, nil
		}
		if m.mdDirty {
			m.mdDirty = false
			m.refreshViewport()
		}
		return m, mdFlushTickCmd()

	case runFrameMsg:
		if turn := m.activeTurn(); turn != nil {
			turn.ApplyFrame(msg.frame)
			m.refreshViewport()
		}
		return m, waitRunEventCmd(m.runCh)

	case runDeltaMsg:
		if turn := m.activeTurn(); turn != nil {
			turn.Answer.WriteString(msg.delta)
			m.mdDirty = true
		}
		return m, waitRunEventCmd(m.runCh)

	case runInfoMsg:
		if turn := m.activeTurn(); turn != nil {
			turn.StatusLabel = msg.text
			m.refreshViewport()
		}
		return m, waitRunEventCmd(m.runCh)

	case runFinishedMsg:
		return m, m.handleRunFinished(msg)

	case tea.MouseWheelMsg:
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		m.follow = m.vp.AtBottom()
		return m, cmd

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	if m.picker == nil && !m.running {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.syncSlashMatches()
		m.relayout()
		return m, cmd
	}
	return m, nil
}

func (m *Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// 1. Active modal picker intercepts all keys.
	if m.picker != nil {
		return m.handlePickerKey(msg)
	}

	// 2. Global shortcuts.
	switch key {
	case "ctrl+c":
		if m.running {
			if m.runCancel != nil {
				m.runCancel()
			}
			if turn := m.activeTurn(); turn != nil {
				turn.StatusLabel = "cancelling…"
				m.refreshViewport()
			}
			return m, m.showToast("Cancelling active run…")
		}
		if strings.TrimSpace(m.input.Value()) != "" {
			m.input.Reset()
			m.slashMatches = nil
			m.lastCtrlCAt = time.Now()
			m.relayout()
			return m, m.showToast("Cleared input · press Ctrl+C again to exit")
		}
		if !m.lastCtrlCAt.IsZero() && time.Since(m.lastCtrlCAt) <= 2*time.Second {
			return m, tea.Quit
		}
		m.lastCtrlCAt = time.Now()
		return m, m.showToast("Press Ctrl+C again within 2s to exit (or Ctrl+D / /quit)")

	case "ctrl+d":
		if !m.running && strings.TrimSpace(m.input.Value()) == "" {
			return m, tea.Quit
		}

	case "home":
		m.vp.GotoTop()
		m.follow = false
		return m, nil

	case "end":
		m.vp.GotoBottom()
		m.follow = true
		return m, nil

	case "ctrl+t":
		m.expandThinking = !m.expandThinking
		m.refreshViewport()
		if m.expandThinking {
			return m, m.showToast("Expanded reasoning blocks")
		}
		return m, m.showToast("Collapsed reasoning blocks")

	case "ctrl+b":
		if m.running {
			return m, m.showToast("Wait for current run to finish before switching brand")
		}
		m.openBrandPicker()
		return m, nil

	case "ctrl+l":
		if !m.running {
			return m, m.resetConversation()
		}

	case "pgup", "pgdown":
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		m.follow = m.vp.AtBottom()
		return m, cmd
	}

	// 3. Slash popup navigation when visible.
	if len(m.slashMatches) > 0 && !m.running {
		switch key {
		case "up":
			m.slashSelected = (m.slashSelected - 1 + len(m.slashMatches)) % len(m.slashMatches)
			return m, nil
		case "down":
			m.slashSelected = (m.slashSelected + 1) % len(m.slashMatches)
			return m, nil
		case "tab":
			picked := m.slashMatches[m.slashSelected].Name
			m.input.SetValue(picked)
			m.input.CursorEnd()
			m.syncSlashMatches()
			return m, nil
		case "esc":
			m.slashMatches = nil
			return m, nil
		case "enter":
			picked := m.slashMatches[m.slashSelected].Name
			m.input.Reset()
			m.slashMatches = nil
			m.relayout()
			return m, m.executeSlashCommand(picked)
		}
	}

	// 4. Composer submission, newline, and prompt history.
	if !m.running {
		switch key {
		case "enter":
			text := strings.TrimSpace(m.input.Value())
			if text == "" {
				return m, nil
			}
			m.input.Reset()
			m.slashMatches = nil
			m.historyIdx = -1
			m.relayout()
			if strings.HasPrefix(text, "/") {
				return m, m.executeSlashCommand(text)
			}
			return m, m.submitPrompt(text)

		case "alt+enter", "shift+enter", "ctrl+j":
			m.input.InsertString("\n")
			m.syncSlashMatches()
			m.relayout()
			return m, nil

		case "up":
			if strings.TrimSpace(m.input.Value()) == "" && len(m.promptHistory) > 0 {
				if m.historyIdx == -1 {
					m.historyIdx = len(m.promptHistory) - 1
				} else if m.historyIdx > 0 {
					m.historyIdx--
				}
				m.input.SetValue(m.promptHistory[m.historyIdx])
				m.input.CursorEnd()
				m.relayout()
				return m, nil
			}

		case "down":
			if m.historyIdx != -1 {
				if m.historyIdx < len(m.promptHistory)-1 {
					m.historyIdx++
					m.input.SetValue(m.promptHistory[m.historyIdx])
				} else {
					m.historyIdx = -1
					m.input.Reset()
				}
				m.input.CursorEnd()
				m.relayout()
				return m, nil
			}
		}

		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.syncSlashMatches()
		m.relayout()
		return m, cmd
	}

	return m, nil
}

func (m *Model) handlePickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "esc", "ctrl+c":
		m.picker = nil
		if m.pendingPrompt != "" {
			m.input.SetValue(m.pendingPrompt)
			m.input.CursorEnd()
			m.pendingPrompt = ""
			m.relayout()
		}
		return m, nil
	case "up", "ctrl+p":
		m.picker.move(-1)
		return m, nil
	case "down", "ctrl+n":
		m.picker.move(1)
		return m, nil
	case "enter":
		item, ok := m.picker.current()
		kind := m.picker.kind
		m.picker = nil
		if !ok {
			return m, nil
		}
		return m, m.applyPickerSelection(kind, item)
	case "backspace":
		if r := []rune(m.picker.query); len(r) > 0 {
			m.picker.query = string(r[:len(r)-1])
			m.picker.applyFilter()
		}
		return m, nil
	default:
		if k := msg.Key(); k.Text != "" {
			m.picker.query += k.Text
			m.picker.applyFilter()
		}
		return m, nil
	}
}

func (m *Model) applyPickerSelection(kind pickerKind, item pickerItem) tea.Cmd {
	switch kind {
	case pickerBrand:
		changed := m.brandID != item.ID
		m.brandID = item.ID
		m.brandName = item.Title
		if changed && m.threadID != "" {
			// Server enforces immutable brand per thread; start fresh thread when brand changes.
			m.threadID = ""
			m.turns = nil
			m.totalTokens = 0
		}
		m.refreshViewport()
		if queued := m.pendingPrompt; queued != "" {
			m.pendingPrompt = ""
			return tea.Batch(m.showToast("Switched brand to "+item.Title), m.submitPrompt(queued))
		}
		return m.showToast("Switched brand to " + item.Title)

	case pickerThread:
		if m.opts.StateStore == nil {
			return nil
		}
		rec, err := m.opts.StateStore.LoadThread(m.opts.Resolved.Profile, item.ID)
		if err != nil {
			return m.showToast("Failed to load thread: " + err.Error())
		}
		m.loadThreadRecord(rec)
		m.resolveBrandName()
		m.follow = true
		m.refreshViewport()
		return m.showToast("Loaded thread " + shortID(rec.ThreadID))

	case pickerTool:
		for _, t := range m.mcpTools {
			if t.Name == item.ID {
				mode := "read"
				if t.IsWrite() {
					mode = "write (prepare → commit)"
				}
				lines := []string{
					fmt.Sprintf("MCP Tool: %s [%s]", t.Name, mode),
					strings.TrimSpace(t.Description),
				}
				fields := mcpclient.FlattenInputSchema(t.InputSchema)
				if len(fields) > 0 {
					lines = append(lines, "Parameters:")
					limit := min(len(fields), 8)
					for _, f := range fields[:limit] {
						req := ""
						if f.Required {
							req = " (required)"
						}
						lines = append(lines, fmt.Sprintf("  • %s <%s>%s", f.Path, f.Type, req))
					}
					if len(fields) > limit {
						lines = append(lines, fmt.Sprintf("  … and %d more (run `answerbit schema %s`)",
							len(fields)-limit, t.Name))
					}
				}
				lines = append(lines,
					"Inspect:  answerbit schema "+t.Name,
					"Invoke:   answerbit call "+t.Name,
				)
				m.systemNote = strings.Join(lines, "\n")
				m.refreshViewport()
				return m.showToast("Inspected MCP tool " + t.Name)
			}
		}
	}
	return nil
}

func (m *Model) executeSlashCommand(raw string) tea.Cmd {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return nil
	}
	cmdName := strings.ToLower(fields[0])
	switch cmdName {
	case "/brand":
		if len(fields) > 1 {
			target := fields[1]
			for _, b := range m.brands {
				if b.ID == target || strings.EqualFold(b.Name, target) {
					return m.applyPickerSelection(pickerBrand, pickerItem{ID: b.ID, Title: b.Name})
				}
			}
			m.openBrandPicker()
			m.picker.query = strings.Join(fields[1:], " ")
			m.picker.applyFilter()
			return nil
		}
		m.openBrandPicker()
		return nil

	case "/threads":
		m.openThreadPicker()
		return nil

	case "/tools":
		if m.opts.MCPClient == nil {
			return m.showToast("MCP OAuth not configured — run `answerbit auth login --oauth`")
		}
		if len(m.mcpTools) > 0 {
			m.openToolPicker()
			return nil
		}
		return tea.Batch(m.showToast("Loading MCP tools…"), m.loadMCPToolsCmd())

	case "/new", "/clear":
		return m.resetConversation()

	case "/credits":
		return tea.Batch(m.showToast("Refreshing credits…"), m.refreshCreditsCmd())

	case "/thinking":
		m.expandThinking = !m.expandThinking
		m.refreshViewport()
		if m.expandThinking {
			return m.showToast("Expanded reasoning blocks")
		}
		return m.showToast("Collapsed reasoning blocks")

	case "/copy":
		ans := m.latestAnswer()
		if ans == "" {
			return m.showToast("No assistant answer to copy yet")
		}
		return tea.Batch(tea.SetClipboard(ans), m.showToast("Copied latest answer to clipboard"))

	case "/help":
		m.systemNote = strings.Join([]string{
			"Shortcuts: Enter send · Shift/Alt+Enter newline · Ctrl+B brand · " +
				"Ctrl+T thinking · Ctrl+L new · Ctrl+C cancel/quit",
			"Commands:  /brand · /threads · /tools · /new · /credits · /thinking · /copy · /help · /quit",
		}, "\n")
		m.refreshViewport()
		return nil

	case "/quit", "/exit":
		return tea.Quit

	default:
		return m.showToast(fmt.Sprintf("Unknown command %q — try /help", cmdName))
	}
}
