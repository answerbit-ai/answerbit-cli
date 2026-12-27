package output

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
)

func TestProgressRendererFoldsConsecutiveTools(t *testing.T) {
	var buf bytes.Buffer
	r := NewProgressRenderer(&buf, false, false, false)
	defer r.Close()

	for i := 0; i < 4; i++ {
		r.OnFrame(agui.Frame{Event: agui.Event{
			Type:         agui.EventToolCallStart,
			ToolCallID:   "tc",
			ToolCallName: "brand_overview_metrics",
		}})
		r.OnFrame(agui.Frame{Event: agui.Event{
			Type:       agui.EventToolCallEnd,
			ToolCallID: "tc",
		}})
	}
	r.OnFrame(agui.Frame{Event: agui.Event{
		Type:         agui.EventToolCallStart,
		ToolCallID:   "tc2",
		ToolCallName: "geo_trends",
	}})
	r.OnFrame(agui.Frame{Event: agui.Event{Type: agui.EventRunFinished}})
	r.Flush()

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 folded lines, got %d: %q", len(lines), buf.String())
	}
	if !strings.HasPrefix(lines[0], "brand_overview_metrics ×4") {
		t.Fatalf("expected folded ×4 line, got %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "geo_trends") {
		t.Fatalf("expected geo_trends line, got %q", lines[1])
	}
	if strings.Contains(buf.String(), "\x1b[") {
		t.Fatalf("non-TTY stderr must not contain ANSI escape codes: %q", buf.String())
	}
}

func TestProgressRendererTTYSpinnerCleanShutdown(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	var buf bytes.Buffer
	r := NewProgressRenderer(&buf, true, false, false)
	r.OnFrame(agui.Frame{Event: agui.Event{
		Type:         agui.EventToolCallStart,
		ToolCallID:   "tc1",
		ToolCallName: "brand_overview_metrics",
	}})
	r.OnDraftDelta("Generating report...")
	time.Sleep(100 * time.Millisecond)
	r.Close()
	r.Close() // Idempotent close must not panic.

	if !strings.Contains(buf.String(), "brand_overview_metrics") {
		t.Fatalf("expected tool name in TTY progress output, got %q", buf.String())
	}
}

func TestTextStreamWriterLiveAndMarkdownModes(t *testing.T) {
	var out bytes.Buffer
	flushed := 0
	w := NewTextStreamWriter(&out, TextStreamOptions{
		BeforeFirst: func() { flushed++ },
	})

	w.WriteDelta("Hello ")
	w.WriteDelta("world")
	w.Finish("Hello world")

	if flushed != 1 {
		t.Fatalf("expected beforeFirst called once, got %d", flushed)
	}
	if out.String() != "Hello world\n" {
		t.Fatalf("expected single streamed answer with trailing newline, got %q", out.String())
	}

	// Markdown buffered mode renders via Glamour on Finish.
	var mdOut bytes.Buffer
	draftCount := 0
	wMD := NewTextStreamWriter(&mdOut, TextStreamOptions{
		RenderMarkdown: true,
		TermWidth:      80,
		OnDraftDelta:   func(string) { draftCount++ },
	})
	wMD.WriteDelta("## Summary\n\n| Metric | Value |\n|---|---|\n| Mention | 30% |")
	if mdOut.Len() != 0 || draftCount != 1 {
		t.Fatalf("expected buffered draft before Finish, out=%q draftCount=%d", mdOut.String(), draftCount)
	}
	wMD.Finish("## Summary\n\n| Metric | Value |\n|---|---|\n| Mention | 30% |")
	if !strings.Contains(mdOut.String(), "Summary") || !strings.Contains(mdOut.String(), "30%") {
		t.Fatalf("expected rendered Markdown content, got %q", mdOut.String())
	}
}

func TestRenderTableRespectsPipeVsTTY(t *testing.T) {
	var pipeBuf bytes.Buffer
	if err := RenderTable(IOStreams{Out: &pipeBuf, IsOutTTY: false},
		[]string{"ID", "STATUS"}, [][]string{{"1", "completed"}}); err != nil {
		t.Fatalf("pipe RenderTable: %v", err)
	}
	if strings.Contains(pipeBuf.String(), "\x1b[") || !strings.Contains(pipeBuf.String(), "completed") {
		t.Fatalf("unexpected pipe table output: %q", pipeBuf.String())
	}

	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	var ttyBuf bytes.Buffer
	if err := RenderTable(IOStreams{Out: &ttyBuf, IsOutTTY: true, OutWidth: 80},
		[]string{"ID", "STATUS"}, [][]string{{"1", "completed"}}); err != nil {
		t.Fatalf("tty RenderTable: %v", err)
	}
	if !strings.Contains(ttyBuf.String(), "✓ completed") ||
		!strings.Contains(ttyBuf.String(), "─") ||
		strings.Contains(ttyBuf.String(), "╭") {
		t.Fatalf("expected borderless header-rule Charm table on TTY, got %q", ttyBuf.String())
	}
}

func TestRenderMarkdownUsesUnifiedStyleAndFormatters(t *testing.T) {
	rendered := RenderMarkdown("# Title\n\n> Quoted\n\n- Item A\n", 80)
	if !strings.Contains(rendered, "Title") ||
		!strings.Contains(rendered, IconBorder) ||
		!strings.Contains(rendered, IconBullet) {
		t.Fatalf("expected custom markdown glyphs in rendered output, got %q", rendered)
	}
	if got := FormatTokens(14250); got != "14.2k" {
		t.Fatalf("FormatTokens(14250) = %q, want 14.2k", got)
	}
	if got := FormatDuration(65 * time.Second); got != "1m5s" {
		t.Fatalf("FormatDuration(65s) = %q, want 1m5s", got)
	}
}

func TestWriteErrorJSONEnvelope(t *testing.T) {
	var errBuf bytes.Buffer
	streams := IOStreams{ErrOut: &errBuf}
	apiErr := &client.APIError{
		StatusCode: 429,
		Code:       "HTTP_TOO_MANY_REQUESTS",
		Message:    "rate limited",
		RequestID:  "req_99",
		RetryAfter: 3 * time.Second,
	}
	wrapped := exitcode.Wrap(exitcode.General, apiErr.Error(), apiErr)
	WriteError(streams, wrapped, true)

	var env ErrorEnvelope
	if err := json.Unmarshal(errBuf.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal json error: %v (raw=%s)", err, errBuf.String())
	}
	if env.Error.Code != "HTTP_TOO_MANY_REQUESTS" ||
		env.Error.RequestID != "req_99" ||
		env.Error.RetryAfterMS != 3000 ||
		env.Error.ExitCode != exitcode.General {
		t.Fatalf("unexpected error envelope: %+v", env)
	}
}
