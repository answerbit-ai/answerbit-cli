package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/runner"
)

func (m *Model) openBrandPicker() {
	items := make([]pickerItem, 0, len(m.brands))
	for _, b := range m.brands {
		sub := b.ID
		if len(b.MonitorModels) > 0 {
			sub += " · " + strings.Join(b.MonitorModels, ", ")
		}
		alias := ""
		if b.Alias != nil {
			alias = *b.Alias
		}
		items = append(items, pickerItem{
			ID:       b.ID,
			Title:    b.Name,
			Subtitle: sub,
			Search:   alias,
		})
	}
	m.picker = newPickerModal(
		pickerBrand,
		"Select Brand",
		"No accessible brands found for this API key.",
		items,
		m.brandID,
	)
}

func (m *Model) openToolPicker() {
	items := make([]pickerItem, 0, len(m.mcpTools))
	for _, t := range m.mcpTools {
		mode := "read"
		if t.IsWrite() {
			mode = "write"
		}
		desc := strings.TrimSpace(t.Description)
		if idx := strings.IndexByte(desc, '\n'); idx >= 0 {
			desc = desc[:idx]
		}
		items = append(items, pickerItem{
			ID:       t.Name,
			Title:    t.Name,
			Subtitle: fmt.Sprintf("[%s] %s", mode, desc),
			Search:   t.Description,
		})
	}
	m.picker = newPickerModal(
		pickerTool,
		"Answerbit MCP Tools",
		"No MCP tools returned by /mcp.",
		items,
		"",
	)
}

func (m *Model) loadMCPToolsCmd() tea.Cmd {
	mc := m.opts.MCPClient
	parentCtx := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
		defer cancel()
		tools, err := mc.ListTools(ctx)
		return mcpToolsLoadedMsg{tools: tools, err: err}
	}
}

func (m *Model) openThreadPicker() {
	var items []pickerItem
	if m.opts.StateStore != nil {
		if recs, err := m.opts.StateStore.ListThreads(m.opts.Resolved.Profile, 50); err == nil {
			for _, rec := range recs {
				preview := threadPreview(rec, 44)
				turns := len(rec.Messages) / 2
				sub := fmt.Sprintf("%s · %d turns · %s",
					shortID(rec.ThreadID), turns, rec.UpdatedAt.UTC().Format("01-02 15:04"))
				items = append(items, pickerItem{
					ID:       rec.ThreadID,
					Title:    preview,
					Subtitle: sub,
					Search:   rec.BrandID + " " + rec.ThreadID,
				})
			}
		}
	}
	m.picker = newPickerModal(
		pickerThread,
		"Resume Thread",
		"No local threads saved for this profile yet.",
		items,
		m.threadID,
	)
}

func (m *Model) submitPrompt(question string) tea.Cmd {
	if m.opts.Runner == nil {
		return m.showToast("Not authenticated — run `answerbit auth login --api-key <key>` first")
	}
	if m.brandID == "" && len(m.brands) > 1 {
		m.pendingPrompt = question
		m.openBrandPicker()
		return m.showToast("Select a brand to send your question")
	}

	m.systemNote = ""
	m.promptHistory = append(m.promptHistory, question)
	turn := newChatTurn(question)
	m.turns = append(m.turns, turn)
	m.running = true
	m.follow = true
	m.mdDirty = false
	m.input.Blur()
	m.relayout()
	m.refreshViewport()

	runCtx, cancel := context.WithCancel(m.ctx)
	m.runCancel = cancel
	ch := make(chan tea.Msg, 128)
	m.runCh = ch

	svc := m.opts.Runner
	params := runner.StartParams{
		Question: question,
		BrandID:  m.brandID,
		ThreadID: m.threadID,
		Callbacks: runner.Callbacks{
			OnFrame: func(frame agui.Frame) {
				ch <- runFrameMsg{frame: frame}
			},
			OnTextDelta: func(delta string) {
				ch <- runDeltaMsg{delta: delta}
			},
			OnReconnect: func(attempt int, cursor int64, delay time.Duration) {
				ch <- runInfoMsg{
					text: fmt.Sprintf("reconnecting (attempt %d, cursor %d, %s)…",
						attempt, cursor, output.FormatDuration(delay)),
				}
			},
			OnInfo: func(format string, args ...any) {
				ch <- runInfoMsg{text: fmt.Sprintf(format, args...)}
			},
			OnWarn: func(format string, args ...any) {
				ch <- runInfoMsg{text: fmt.Sprintf(format, args...)}
			},
		},
	}

	go func() {
		defer close(ch)
		outcome, err := svc.Start(runCtx, params)
		ch <- runFinishedMsg{outcome: outcome, err: err}
	}()

	return tea.Batch(
		m.spin.Tick,
		mdFlushTickCmd(),
		waitRunEventCmd(ch),
	)
}

func (m *Model) handleRunFinished(msg runFinishedMsg) tea.Cmd {
	m.running = false
	m.runCh = nil
	if m.runCancel != nil {
		m.runCancel()
		m.runCancel = nil
	}
	m.mdDirty = false
	m.input.Focus()

	turn := m.activeTurn()
	if turn != nil {
		turn.Running = false
		turn.finishOpenThinking()
		turn.markRunningStepsDone()

		if msg.outcome != nil && msg.outcome.Receipt != nil {
			rec := msg.outcome.Receipt
			turn.RunID = rec.RunID
			turn.Credits = rec.ConfirmedCredits
			turn.DurationMS = rec.DurationMS
			if rec.Usage != nil {
				turn.Tokens = rec.Usage.TotalTokens
				m.totalTokens += rec.Usage.TotalTokens
			}
			if rec.ThreadID != "" {
				m.threadID = rec.ThreadID
			}
			if rec.BrandID != "" && m.brandID == "" {
				m.brandID = rec.BrandID
				m.resolveBrandName()
			}
			if rec.Answer != "" && turn.Answer.Len() == 0 {
				turn.Answer.WriteString(rec.Answer)
			}
			if rec.Status == client.RunStatusCancelled {
				turn.Cancelled = true
			}
		}

		finalErr := msg.err
		if finalErr == nil && msg.outcome != nil {
			finalErr = msg.outcome.Err
		}
		if finalErr != nil {
			if turn.Cancelled || strings.Contains(strings.ToLower(finalErr.Error()), "cancel") {
				turn.Cancelled = true
			} else if turn.ErrorMsg == "" {
				turn.ErrorMsg = finalErr.Error()
			}
		}
	}

	m.relayout()
	m.refreshViewport()
	return tea.Batch(textarea.Blink, m.refreshCreditsCmd())
}

func waitRunEventCmd(ch <-chan tea.Msg) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		msg, ok := <-ch
		if !ok {
			return nil
		}
		return msg
	}
}

func mdFlushTickCmd() tea.Cmd {
	return tea.Tick(mdFlushInterval, func(t time.Time) tea.Msg {
		return mdFlushTickMsg(t)
	})
}
