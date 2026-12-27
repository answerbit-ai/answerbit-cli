package output

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
)

const (
	ansiClear          = "\r\x1b[2K"
	spinnerInterval    = 80 * time.Millisecond
	toolTimerThreshold = 500 * time.Millisecond
)

var spinnerFrames = [...]string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// ProgressRenderer formats live AG-UI execution progress to stderr without polluting stdout.
// On interactive TTYs it renders a Crush-inspired inline spinner and folds consecutive tool calls.
type ProgressRenderer struct {
	mu      sync.Mutex
	w       io.Writer
	isTTY   bool
	theme   Theme
	quiet   bool
	verbose bool

	toolNames     map[string]string
	toolArgs      map[string]*strings.Builder
	subagents     map[string]string
	subagentStart map[string]time.Time
	startedAt     time.Time
	thinkingOut   bool

	pendingTool      string
	pendingToolID    string
	pendingToolArgs  string
	pendingToolCount int
	pendingStartedAt time.Time

	writingActive bool
	writingChars  int

	spinLabel string
	spinIdx   int
	spinStop  chan struct{}
	spinDone  chan struct{}
}

// NewProgressRenderer creates a progress renderer writing to errOut.
func NewProgressRenderer(errOut io.Writer, isTTY, quiet, verbose bool) *ProgressRenderer {
	return &ProgressRenderer{
		w:             errOut,
		isTTY:         isTTY,
		theme:         NewTheme(ColorEnabled(isTTY)),
		quiet:         quiet,
		verbose:       verbose,
		toolNames:     make(map[string]string),
		toolArgs:      make(map[string]*strings.Builder),
		subagents:     make(map[string]string),
		subagentStart: make(map[string]time.Time),
		startedAt:     time.Now(),
	}
}

// Info logs a concise status line to stderr unless quiet mode is enabled.
func (p *ProgressRenderer) Info(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.quiet {
		return
	}
	p.flushLocked()
	p.writeLineLocked(fmt.Sprintf(format, args...))
}

// OnReconnect reports a transient stream interruption and resume attempt to stderr.
func (p *ProgressRenderer) OnReconnect(attempt int, cursor int64, delay time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.quiet {
		return
	}
	p.flushLocked()
	msg := fmt.Sprintf("reconnecting stream (attempt %d, cursor %d, backoff %s)…",
		attempt, cursor, FormatDuration(delay))
	_, _ = fmt.Fprintf(p.w, "%s %s\n", p.theme.Warn("↻"), p.theme.Muted(msg))
}

// OnDraftDelta updates the inline spinner with live character count when stdout buffers for Markdown rendering.
func (p *ProgressRenderer) OnDraftDelta(delta string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.quiet || !p.isTTY || delta == "" {
		return
	}
	if !p.writingActive {
		p.flushToolLocked()
		p.writingActive = true
	}
	p.writingChars += utf8.RuneCountInString(delta)
	p.setSpinnerLocked(fmt.Sprintf("writing… %d chars", p.writingChars))
}

// Flush stops any active spinner and prints any folded pending tool summary cleanly.
func (p *ProgressRenderer) Flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.quiet {
		return
	}
	p.flushLocked()
}

// Close releases spinner resources cleanly. Safe to call multiple times.
func (p *ProgressRenderer) Close() {
	p.Flush()
}

// OnFrame renders human-readable progress milestones for an AG-UI frame.
func (p *ProgressRenderer) OnFrame(frame agui.Frame) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.quiet {
		return
	}
	ev := frame.Event
	switch ev.Type {
	case agui.EventRunStarted:
		if p.verbose {
			p.flushLocked()
			p.writeLineLocked(fmt.Sprintf("%s run started · %s", IconAgent, ev.RunID))
		}
	case agui.EventReasoningStart:
		if !p.thinkingOut {
			p.flushToolLocked()
			p.thinkingOut = true
			if p.isTTY {
				p.setSpinnerLocked("thinking…")
			} else {
				p.writeLineLocked("thinking...")
			}
		}
	case agui.EventToolCallStart:
		if ev.ToolCallID != "" && ev.ToolCallName != "" {
			p.toolNames[ev.ToolCallID] = ev.ToolCallName
			p.toolArgs[ev.ToolCallID] = &strings.Builder{}
		}
		if ev.ToolCallName != "" {
			p.recordToolLocked(ev.ToolCallID, ev.ToolCallName)
		}
	case agui.EventToolCallArgs:
		if b, ok := p.toolArgs[ev.ToolCallID]; ok && ev.Delta != "" {
			b.WriteString(ev.Delta)
		}
	case agui.EventToolCallEnd:
		if b, ok := p.toolArgs[ev.ToolCallID]; ok {
			if summary := agui.SummarizeToolArgs(b.String()); summary != "" && ev.ToolCallID == p.pendingToolID {
				p.pendingToolArgs = summary
				if p.isTTY {
					p.setSpinnerLocked(formatToolSpinnerLabel(p.pendingTool, p.pendingToolCount, p.pendingToolArgs))
				}
			}
			delete(p.toolArgs, ev.ToolCallID)
		}
	case agui.EventSubagentStarted:
		p.flushLocked()
		if ev.SubagentRunID != "" && ev.SubagentName != "" {
			p.subagents[ev.SubagentRunID] = ev.SubagentName
			p.subagentStart[ev.SubagentRunID] = time.Now()
		}
		if ev.SubagentName != "" {
			label := "subagent · " + ev.SubagentName
			if p.isTTY {
				p.setSpinnerLocked(label)
			} else {
				p.writeLineLocked(label)
			}
		}
	case agui.EventSubagentFinished:
		name := p.subagents[ev.SubagentRunID]
		if name == "" {
			name = ev.SubagentRunID
		}
		elapsed := time.Duration(0)
		if start, ok := p.subagentStart[ev.SubagentRunID]; ok {
			elapsed = time.Since(start)
		}
		if p.verbose {
			p.flushLocked()
			p.writeDoneItemLocked("subagent · "+name, "", 1, elapsed)
		}
		delete(p.subagents, ev.SubagentRunID)
		delete(p.subagentStart, ev.SubagentRunID)
	case agui.EventSubagentError:
		p.flushLocked()
		name := p.subagents[ev.SubagentRunID]
		if name == "" {
			name = ev.SubagentRunID
		}
		_, _ = fmt.Fprintf(p.w, "%s %s\n",
			p.theme.Error(IconError),
			fmt.Sprintf("subagent %s: %s", name, strings.TrimSpace(ev.Message)))
		delete(p.subagents, ev.SubagentRunID)
		delete(p.subagentStart, ev.SubagentRunID)
	case agui.EventActivitySnapshot:
		if prog, ok := ev.DecodeToolProgress(); ok {
			label := prog.Operation
			if label == "" {
				label = p.toolNames[prog.ToolCallID]
			}
			if prog.Total > 0 {
				unit := ""
				if prog.Unit != "" {
					unit = " " + prog.Unit
				}
				text := fmt.Sprintf("%s (%d/%d%s)", label, prog.Completed, prog.Total, unit)
				if p.isTTY {
					p.setSpinnerLocked(text)
				} else {
					p.flushLocked()
					p.writeLineLocked(text)
				}
			} else if label != "" && p.verbose {
				p.flushLocked()
				p.writeLineLocked(fmt.Sprintf("%s (%s)", label, prog.Status))
			}
		}
	case agui.EventTextMessageStart:
		if ev.SubagentRunID == "" {
			p.flushToolLocked()
		}
	case agui.EventRunFinished:
		p.flushLocked()
	case agui.EventRunError:
		p.flushLocked()
		_, _ = fmt.Fprintf(p.w, "%s %s\n",
			p.theme.Error(IconError),
			fmt.Sprintf("run error [%s]: %s", ev.Code, ev.Message))
	}
}

func (p *ProgressRenderer) recordToolLocked(callID, name string) {
	if p.pendingTool != "" && p.pendingTool != name {
		p.flushToolLocked()
	}
	if p.pendingTool == "" {
		p.pendingTool = name
		p.pendingToolID = callID
		p.pendingToolArgs = ""
		p.pendingToolCount = 1
		p.pendingStartedAt = time.Now()
	} else {
		p.pendingToolID = callID
		p.pendingToolCount++
	}
	if p.isTTY {
		p.setSpinnerLocked(formatToolSpinnerLabel(p.pendingTool, p.pendingToolCount, p.pendingToolArgs))
	}
}

func (p *ProgressRenderer) flushLocked() {
	p.flushToolLocked()
	if p.writingActive {
		p.stopSpinnerLocked(true)
		p.writingActive = false
		p.writingChars = 0
		return
	}
	p.stopSpinnerLocked(true)
}

func (p *ProgressRenderer) flushToolLocked() {
	if p.pendingTool == "" {
		return
	}
	name := p.pendingTool
	argsSummary := p.pendingToolArgs
	count := p.pendingToolCount
	elapsed := time.Since(p.pendingStartedAt)
	p.pendingTool = ""
	p.pendingToolID = ""
	p.pendingToolArgs = ""
	p.pendingToolCount = 0

	if p.isTTY {
		p.stopSpinnerLocked(true)
	}
	p.writeDoneItemLocked(name, argsSummary, count, elapsed)
}

func (p *ProgressRenderer) writeDoneItemLocked(name, argsSummary string, count int, elapsed time.Duration) {
	if !p.isTTY {
		line := name
		if count > 1 {
			line = fmt.Sprintf("%s ×%d", line, count)
		}
		if argsSummary != "" {
			line = fmt.Sprintf("%s (%s)", line, argsSummary)
		}
		if elapsed >= toolTimerThreshold {
			line = fmt.Sprintf("%s (%s)", line, FormatDuration(elapsed))
		}
		p.writeLineLocked(line)
		return
	}

	var b strings.Builder
	b.WriteString(p.theme.Success(IconSuccess))
	b.WriteString(" ")
	b.WriteString(p.theme.Subtle(name))
	if count > 1 {
		b.WriteString(" ")
		b.WriteString(p.theme.Muted(fmt.Sprintf("×%d", count)))
	}
	if argsSummary != "" {
		b.WriteString("  ")
		b.WriteString(p.theme.Muted(argsSummary))
	}
	if elapsed >= toolTimerThreshold {
		b.WriteString("  ")
		b.WriteString(p.theme.Muted(FormatDuration(elapsed)))
	}
	_, _ = fmt.Fprintln(p.w, b.String())
}

func (p *ProgressRenderer) setSpinnerLocked(label string) {
	p.spinLabel = label
	p.renderSpinnerFrameLocked()
	if p.spinStop != nil {
		return
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	p.spinStop = stopCh
	p.spinDone = doneCh
	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(spinnerInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				p.mu.Lock()
				if p.spinStop != stopCh {
					p.mu.Unlock()
					return
				}
				p.spinIdx = (p.spinIdx + 1) % len(spinnerFrames)
				p.renderSpinnerFrameLocked()
				p.mu.Unlock()
			}
		}
	}()
}

func (p *ProgressRenderer) stopSpinnerLocked(clearLine bool) {
	stopCh := p.spinStop
	doneCh := p.spinDone
	if stopCh == nil {
		return
	}
	p.spinStop = nil
	p.spinDone = nil
	p.spinLabel = ""
	close(stopCh)
	p.mu.Unlock()
	<-doneCh
	p.mu.Lock()
	if clearLine && p.isTTY {
		_, _ = io.WriteString(p.w, ansiClear)
	}
}

func (p *ProgressRenderer) renderSpinnerFrameLocked() {
	if !p.isTTY || p.spinLabel == "" {
		return
	}
	glyph := p.theme.Accent(spinnerFrames[p.spinIdx])
	_, _ = fmt.Fprintf(p.w, "%s%s %s", ansiClear, glyph, p.theme.Subtle(p.spinLabel))
}

func (p *ProgressRenderer) writeLineLocked(text string) {
	_, _ = fmt.Fprintln(p.w, p.theme.Muted(text))
}

func formatToolSpinnerLabel(name string, count int, argsSummary string) string {
	label := name
	if count > 1 {
		label = fmt.Sprintf("%s ×%d", label, count)
	}
	if argsSummary != "" {
		label = label + "  " + argsSummary
	}
	return label
}

// TextStreamWriter manages stdout assistant output in either live-streaming mode or buffered Markdown mode.
type TextStreamWriter struct {
	w              io.Writer
	disabled       bool
	renderMarkdown bool
	termWidth      int
	beforeFirst    func()
	onDraftDelta   func(string)
	written        int
	endedWithNL    bool
	draft          strings.Builder
}

// TextStreamOptions configures stdout assistant rendering behavior.
type TextStreamOptions struct {
	Disabled       bool
	RenderMarkdown bool
	TermWidth      int
	BeforeFirst    func()
	OnDraftDelta   func(string)
}

// NewTextStreamWriter creates a stdout writer supporting live raw streaming or TTY Markdown rendering.
func NewTextStreamWriter(out io.Writer, opts TextStreamOptions) *TextStreamWriter {
	return &TextStreamWriter{
		w:              out,
		disabled:       opts.Disabled,
		renderMarkdown: opts.RenderMarkdown,
		termWidth:      opts.TermWidth,
		beforeFirst:    opts.BeforeFirst,
		onDraftDelta:   opts.OnDraftDelta,
	}
}

// WriteDelta handles a top-level assistant text chunk.
func (t *TextStreamWriter) WriteDelta(delta string) {
	if t.disabled || delta == "" {
		return
	}
	if t.renderMarkdown {
		t.draft.WriteString(delta)
		if t.onDraftDelta != nil {
			t.onDraftDelta(delta)
		}
		return
	}
	if t.written == 0 && t.beforeFirst != nil {
		t.beforeFirst()
	}
	n, _ := io.WriteString(t.w, delta)
	t.written += n
	t.endedWithNL = strings.HasSuffix(delta, "\n")
}

// EnsureNewline appends a newline to stdout if live-streamed text did not end with one.
func (t *TextStreamWriter) EnsureNewline() {
	if t.disabled || t.renderMarkdown || t.written == 0 || t.endedWithNL {
		return
	}
	_, _ = io.WriteString(t.w, "\n")
	t.endedWithNL = true
}

// Finish flushes any buffered Markdown (rendered via Glamour on TTYs) or completes live streaming.
func (t *TextStreamWriter) Finish(fallbackAnswer string) {
	if t.disabled {
		return
	}
	if t.renderMarkdown {
		content := fallbackAnswer
		if content == "" {
			content = t.draft.String()
		}
		if content == "" {
			return
		}
		if t.beforeFirst != nil {
			t.beforeFirst()
		}
		rendered := RenderMarkdown(content, t.termWidth)
		if strings.HasSuffix(rendered, "\n") {
			_, _ = io.WriteString(t.w, rendered)
		} else {
			_, _ = fmt.Fprintln(t.w, rendered)
		}
		return
	}
	if t.written > 0 {
		t.EnsureNewline()
		return
	}
	if fallbackAnswer == "" {
		return
	}
	if t.beforeFirst != nil {
		t.beforeFirst()
	}
	if strings.HasSuffix(fallbackAnswer, "\n") {
		_, _ = io.WriteString(t.w, fallbackAnswer)
	} else {
		_, _ = fmt.Fprintln(t.w, fallbackAnswer)
	}
}
