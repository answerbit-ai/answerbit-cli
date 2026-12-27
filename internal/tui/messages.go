package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

const stepTimerThreshold = 400 * time.Millisecond

type stepStatus int

const (
	stepRunning stepStatus = iota
	stepDone
	stepError
)

type stepKind int

const (
	stepTool stepKind = iota
	stepSubagent
)

// stepItem represents a tool invocation or nested subagent execution inside an assistant turn.
type stepItem struct {
	ID          string
	Kind        stepKind
	Name        string
	Count       int
	Status      stepStatus
	StartedAt   time.Time
	Elapsed     time.Duration
	Progress    string
	ArgsPreview string
	ErrorMsg    string
	Children    []*stepItem
	ChildByID   map[string]*stepItem
	Completed   bool
	SubagentID  string
	argsBuf     strings.Builder
}

// chatTurn represents one user prompt and its corresponding Answerbit agent execution timeline.
type chatTurn struct {
	UserText string

	Thinking        strings.Builder
	ThinkingStarted time.Time
	ThinkingElapsed time.Duration
	ThinkingActive  bool
	ThinkingDone    bool

	Steps       []*stepItem
	toolByID    map[string]*stepItem
	subagentMap map[string]*stepItem

	Answer strings.Builder
	md     cachedMarkdown

	Running     bool
	Cancelled   bool
	RunID       string
	StatusLabel string
	ErrorMsg    string
	Credits     *int64
	Tokens      int64
	DurationMS  int64
	StartedAt   time.Time
}

type cachedMarkdown struct {
	src      string
	width    int
	rendered string
}

func newChatTurn(userText string) *chatTurn {
	return &chatTurn{
		UserText:    userText,
		Running:     true,
		StartedAt:   time.Now(),
		toolByID:    make(map[string]*stepItem),
		subagentMap: make(map[string]*stepItem),
	}
}

func newCompletedTurn(userText, assistantText string) *chatTurn {
	t := &chatTurn{
		UserText:    userText,
		Running:     false,
		toolByID:    make(map[string]*stepItem),
		subagentMap: make(map[string]*stepItem),
	}
	t.Answer.WriteString(assistantText)
	return t
}

// ApplyFrame folds an AG-UI protocol frame into the turn's execution timeline.
func (t *chatTurn) ApplyFrame(frame agui.Frame) {
	ev := frame.Event
	switch ev.Type {
	case agui.EventRunStarted:
		if ev.RunID != "" {
			t.RunID = ev.RunID
		}
	case agui.EventReasoningStart:
		if !t.ThinkingActive {
			t.ThinkingActive = true
			t.ThinkingDone = false
			t.ThinkingStarted = time.Now()
		}
	case agui.EventReasoningMessageContent:
		if !t.ThinkingActive {
			t.ThinkingActive = true
			t.ThinkingStarted = time.Now()
		}
		t.Thinking.WriteString(ev.Delta)
	case agui.EventReasoningEnd:
		if t.ThinkingActive {
			t.ThinkingElapsed += time.Since(t.ThinkingStarted)
			t.ThinkingActive = false
			t.ThinkingDone = true
		}
	case agui.EventSubagentStarted:
		t.finishOpenThinking()
		item := &stepItem{
			ID:        ev.SubagentRunID,
			Kind:      stepSubagent,
			Name:      ev.SubagentName,
			Count:     1,
			Status:    stepRunning,
			StartedAt: time.Now(),
			ChildByID: make(map[string]*stepItem),
		}
		if item.Name == "" {
			item.Name = ev.SubagentRunID
		}
		t.Steps = append(t.Steps, item)
		if ev.SubagentRunID != "" {
			t.subagentMap[ev.SubagentRunID] = item
		}
	case agui.EventSubagentFinished:
		if item, ok := t.subagentMap[ev.SubagentRunID]; ok {
			item.Status = stepDone
			item.Completed = true
			item.Elapsed = time.Since(item.StartedAt)
			for _, child := range item.Children {
				if child.Status == stepRunning {
					child.Status = stepDone
					child.Completed = true
					child.Elapsed = time.Since(child.StartedAt)
				}
			}
		}
	case agui.EventSubagentError:
		if item, ok := t.subagentMap[ev.SubagentRunID]; ok {
			item.Status = stepError
			item.Completed = true
			item.Elapsed = time.Since(item.StartedAt)
			item.ErrorMsg = strings.TrimSpace(ev.Message)
		}
	case agui.EventToolCallStart:
		t.finishOpenThinking()
		if ev.ToolCallName == "" {
			return
		}
		t.recordToolStart(ev)
	case agui.EventToolCallArgs:
		if item, ok := t.toolByID[ev.ToolCallID]; ok && ev.Delta != "" {
			item.argsBuf.WriteString(ev.Delta)
		}
	case agui.EventToolCallEnd, agui.EventToolCallResult:
		if item, ok := t.toolByID[ev.ToolCallID]; ok {
			if item.argsBuf.Len() > 0 {
				if preview := agui.SummarizeToolArgs(item.argsBuf.String()); preview != "" {
					item.ArgsPreview = preview
				}
				item.argsBuf.Reset()
			}
			if item.Status == stepRunning {
				item.Status = stepDone
				item.Completed = true
				item.Elapsed = time.Since(item.StartedAt)
			}
		}
	case agui.EventActivitySnapshot:
		if prog, ok := ev.DecodeToolProgress(); ok {
			item := t.toolByID[prog.ToolCallID]
			if item != nil && prog.Total > 0 {
				unit := ""
				if prog.Unit != "" {
					unit = " " + prog.Unit
				}
				item.Progress = fmt.Sprintf("%d/%d%s", prog.Completed, prog.Total, unit)
			}
		}
	case agui.EventTextMessageStart:
		if ev.SubagentRunID == "" {
			t.finishOpenThinking()
			t.markRunningStepsDone()
		}
	case agui.EventRunFinished:
		t.finishOpenThinking()
		t.markRunningStepsDone()
		t.Running = false
	case agui.EventRunError:
		t.finishOpenThinking()
		t.Running = false
		t.ErrorMsg = strings.TrimSpace(ev.Message)
		if ev.Code != "" && t.ErrorMsg != "" {
			t.ErrorMsg = fmt.Sprintf("[%s] %s", ev.Code, t.ErrorMsg)
		} else if ev.Code != "" {
			t.ErrorMsg = ev.Code
		}
	}
}

func (t *chatTurn) recordToolStart(ev agui.Event) {
	if ev.SubagentRunID != "" {
		if parent, ok := t.subagentMap[ev.SubagentRunID]; ok {
			if n := len(parent.Children); n > 0 && parent.Children[n-1].Name == ev.ToolCallName {
				last := parent.Children[n-1]
				last.Count++
				last.Status = stepRunning
				if ev.ToolCallID != "" {
					t.toolByID[ev.ToolCallID] = last
				}
				return
			}
			child := &stepItem{
				ID:         ev.ToolCallID,
				Kind:       stepTool,
				Name:       ev.ToolCallName,
				Count:      1,
				Status:     stepRunning,
				StartedAt:  time.Now(),
				SubagentID: ev.SubagentRunID,
			}
			parent.Children = append(parent.Children, child)
			if ev.ToolCallID != "" {
				t.toolByID[ev.ToolCallID] = child
			}
			return
		}
	}

	if n := len(t.Steps); n > 0 &&
		t.Steps[n-1].Kind == stepTool &&
		t.Steps[n-1].Name == ev.ToolCallName {
		last := t.Steps[n-1]
		last.Count++
		last.Status = stepRunning
		if ev.ToolCallID != "" {
			t.toolByID[ev.ToolCallID] = last
		}
		return
	}
	item := &stepItem{
		ID:        ev.ToolCallID,
		Kind:      stepTool,
		Name:      ev.ToolCallName,
		Count:     1,
		Status:    stepRunning,
		StartedAt: time.Now(),
	}
	t.Steps = append(t.Steps, item)
	if ev.ToolCallID != "" {
		t.toolByID[ev.ToolCallID] = item
	}
}

func (t *chatTurn) finishOpenThinking() {
	if t.ThinkingActive {
		t.ThinkingElapsed += time.Since(t.ThinkingStarted)
		t.ThinkingActive = false
		t.ThinkingDone = true
	}
}

func (t *chatTurn) markRunningStepsDone() {
	for _, s := range t.Steps {
		if s.Status == stepRunning {
			s.Status = stepDone
			s.Completed = true
			s.Elapsed = time.Since(s.StartedAt)
		}
		for _, c := range s.Children {
			if c.Status == stepRunning {
				c.Status = stepDone
				c.Completed = true
				c.Elapsed = time.Since(c.StartedAt)
			}
		}
	}
}

// Render renders a single user+assistant turn cleanly constrained to width columns.
func (t *chatTurn) Render(st Styles, width int, spinGlyph string, expandThinking bool) string {
	if width < 24 {
		width = 24
	}
	var sections []string

	// 1. User prompt block with left Indigo accent bar (inspired by Crush & Claude Code).
	sections = append(sections, renderUserBlock(st, t.UserText, width))

	// 2. Thinking block (live preview while active; collapsible summary once finished).
	if block := t.renderThinkingBlock(st, width, spinGlyph, expandThinking); block != "" {
		sections = append(sections, block)
	}

	// 3. Tool calls & nested subagent execution tree.
	if len(t.Steps) > 0 {
		sections = append(sections, t.renderSteps(st, width, spinGlyph))
	}

	// 4. Assistant streaming Markdown body or live status indicator.
	answer := t.Answer.String()
	switch {
	case answer != "":
		rendered := t.renderAnswerMarkdown(answer, width-2)
		header := st.Primary.Render(output.IconAgent) + " " + st.Subtle.Bold(true).Render("Answerbit")
		if t.Running {
			header += "  " + st.Primary.Render(spinGlyph) + " " + st.Muted.Render("streaming…")
		}
		sections = append(sections, header+"\n"+strings.TrimRight(rendered, "\n"))
	case t.Running:
		label := "working…"
		if t.StatusLabel != "" {
			label = t.StatusLabel
		} else if t.ThinkingActive {
			label = "reasoning…"
		} else if len(t.Steps) > 0 {
			label = "running tools…"
		}
		sections = append(sections,
			st.Primary.Render(spinGlyph)+" "+st.Subtle.Render(label))
	}

	// 5. Error or cancellation notice.
	if t.ErrorMsg != "" {
		sections = append(sections,
			st.Error.Bold(true).Render(output.IconError+" Error: ")+st.Error.Render(t.ErrorMsg))
	} else if t.Cancelled {
		sections = append(sections,
			st.Warn.Render(output.IconSeparator+" Cancelled"))
	}

	// 6. Quiet metadata footer once finished.
	if !t.Running && t.ErrorMsg == "" && !t.Cancelled {
		if meta := t.formatFooterMeta(); meta != "" {
			sections = append(sections, st.Muted.Render(output.IconAgent+" "+meta))
		}
	}

	return strings.Join(sections, "\n\n")
}

func renderUserBlock(st Styles, text string, width int) string {
	wrapped := lipgloss.NewStyle().Width(max(width-4, 20)).Render(strings.TrimSpace(text))
	lines := strings.Split(wrapped, "\n")
	out := make([]string, 0, len(lines))
	bar := st.UserBar.Render("▌")
	for i, ln := range lines {
		if i == 0 {
			out = append(out, bar+" "+st.UserText.Render(ln))
		} else {
			out = append(out, bar+" "+st.UserText.Render(ln))
		}
	}
	return strings.Join(out, "\n")
}

func (t *chatTurn) renderThinkingBlock(st Styles, width int, spinGlyph string, expand bool) string {
	raw := strings.TrimSpace(t.Thinking.String())
	if !t.ThinkingActive && !t.ThinkingDone && raw == "" {
		return ""
	}
	elapsed := t.ThinkingElapsed
	if t.ThinkingActive {
		elapsed += time.Since(t.ThinkingStarted)
	}

	var header string
	if t.ThinkingActive {
		header = st.Primary.Render(spinGlyph) + " " +
			st.Subtle.Render("Thinking…") + "  " +
			st.Muted.Render(output.FormatDuration(elapsed))
	} else {
		arrow := "▸"
		if expand {
			arrow = "▾"
		}
		durText := ""
		if elapsed >= stepTimerThreshold {
			durText = " for " + output.FormatDuration(elapsed)
		}
		hint := ""
		if raw != "" {
			if expand {
				hint = "  " + st.Muted.Render("[Ctrl+T collapse]")
			} else {
				hint = "  " + st.Muted.Render("[Ctrl+T expand]")
			}
		}
		header = st.Muted.Render(arrow+" Thought"+durText) + hint
	}

	if raw == "" {
		return header
	}
	if !t.ThinkingActive && !expand {
		return header
	}

	innerW := max(width-4, 20)
	wrapped := lipgloss.NewStyle().Width(innerW).Render(raw)
	lines := strings.Split(wrapped, "\n")
	if t.ThinkingActive && !expand && len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	if expand && len(lines) > 24 {
		hidden := len(lines) - 24
		lines = append([]string{fmt.Sprintf("… (%d earlier lines)", hidden)}, lines[len(lines)-24:]...)
	}

	bar := st.ThinkingBar.Render(output.IconBorder)
	out := make([]string, 0, len(lines)+1)
	out = append(out, header)
	for _, ln := range lines {
		out = append(out, "  "+bar+" "+st.ThinkingText.Render(ln))
	}
	return strings.Join(out, "\n")
}

func (t *chatTurn) renderSteps(st Styles, width int, spinGlyph string) string {
	lines := make([]string, 0, len(t.Steps)*2)
	for _, s := range t.Steps {
		lines = append(lines, renderStepLine(st, s, width, spinGlyph, ""))
		for i, child := range s.Children {
			branch := "  ├─ "
			if i == len(s.Children)-1 {
				branch = "  └─ "
			}
			lines = append(lines, renderStepLine(st, child, width, spinGlyph, branch))
		}
	}
	return strings.Join(lines, "\n")
}

func renderStepLine(st Styles, s *stepItem, width int, spinGlyph, branch string) string {
	var icon string
	switch s.Status {
	case stepRunning:
		icon = st.Primary.Render(spinGlyph)
	case stepDone:
		icon = st.Success.Render(output.IconSuccess)
	case stepError:
		icon = st.Error.Render(output.IconError)
	}

	name := s.Name
	if s.Kind == stepSubagent {
		name = "subagent · " + name
	}

	var b strings.Builder
	if branch != "" {
		b.WriteString(st.Separator.Render(branch))
	}
	b.WriteString(icon)
	b.WriteString(" ")
	if s.Kind == stepSubagent {
		b.WriteString(st.Accent.Render(name))
	} else {
		b.WriteString(st.StepName.Render(name))
	}
	if s.Count > 1 {
		b.WriteString(" ")
		b.WriteString(st.StepMeta.Render(fmt.Sprintf("×%d", s.Count)))
	}
	if s.ArgsPreview != "" {
		b.WriteString("  ")
		b.WriteString(st.StepMeta.Render(s.ArgsPreview))
	}
	if s.Progress != "" {
		b.WriteString("  ")
		b.WriteString(st.Primary.Render(s.Progress))
	}
	elapsed := s.Elapsed
	if s.Status == stepRunning {
		elapsed = time.Since(s.StartedAt)
	}
	if elapsed >= stepTimerThreshold {
		b.WriteString("  ")
		b.WriteString(st.StepMeta.Render(output.FormatDuration(elapsed)))
	}
	if s.ErrorMsg != "" {
		b.WriteString("  ")
		b.WriteString(st.Error.Render(s.ErrorMsg))
	}

	line := b.String()
	if lipgloss.Width(line) > width {
		return ansi.Truncate(line, width, "…")
	}
	return line
}

func (t *chatTurn) renderAnswerMarkdown(src string, width int) string {
	if width < 40 {
		width = 40
	}
	if t.md.src == src && t.md.width == width && t.md.rendered != "" {
		return t.md.rendered
	}
	rendered := output.RenderMarkdown(src, width)
	t.md = cachedMarkdown{
		src:      src,
		width:    width,
		rendered: rendered,
	}
	return rendered
}

func (t *chatTurn) formatFooterMeta() string {
	parts := make([]string, 0, 4)
	if t.DurationMS > 0 {
		parts = append(parts, output.FormatDuration(time.Duration(t.DurationMS)*time.Millisecond))
	}
	if t.Tokens > 0 {
		parts = append(parts, output.FormatTokens(t.Tokens)+" tokens")
	}
	if t.Credits != nil {
		parts = append(parts, fmt.Sprintf("%d credits", *t.Credits))
	}
	if t.RunID != "" {
		parts = append(parts, t.RunID)
	}
	return strings.Join(parts, " · ")
}
