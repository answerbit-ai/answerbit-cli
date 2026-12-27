package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
)

func TestPixelIconAndWelcomeBannerDimensions(t *testing.T) {
	icon := RenderPixelIcon()
	lines := strings.Split(icon, "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 half-block rows for 10x10 pixel icon, got %d", len(lines))
	}
	for i, ln := range lines {
		if w := lipgloss.Width(ln); w != 10 {
			t.Fatalf("row %d expected width 10, got %d", i, w)
		}
	}

	st := NewStyles()
	for _, width := range []int{64, 80, 120} {
		banner := RenderWelcomeBanner(st, WelcomeInfo{
			Version:       "v0.1.0",
			Profile:       "default",
			BaseURL:       config.DefaultBaseURL,
			WorkspaceName: "Acme Geo",
			BrandLabel:    "Acme",
			CreditsLabel:  "25,000 available",
		}, width)
		if !strings.Contains(banner, "Acme Geo") || !strings.Contains(banner, "25,000 available") {
			t.Fatalf("welcome banner missing metadata at width %d: %s", width, banner)
		}
		for _, ln := range strings.Split(banner, "\n") {
			if got := lipgloss.Width(ln); got > width {
				t.Fatalf("welcome banner line exceeded width %d (got %d): %q", width, got, ln)
			}
		}
	}
}

func TestChatTurnTimelineAndNestedSubagentRendering(t *testing.T) {
	turn := newChatTurn("Compare visibility across models")
	turn.ApplyFrame(agui.Frame{Event: agui.Event{
		Type:  agui.EventRunStarted,
		RunID: "run_1",
	}})
	turn.ApplyFrame(agui.Frame{Event: agui.Event{Type: agui.EventReasoningStart}})
	turn.ApplyFrame(agui.Frame{Event: agui.Event{
		Type:  agui.EventReasoningMessageContent,
		Delta: "Checking brand metrics first.",
	}})
	turn.ApplyFrame(agui.Frame{Event: agui.Event{Type: agui.EventReasoningEnd}})

	// Consecutive identical tool calls fold cleanly.
	turn.ApplyFrame(agui.Frame{Event: agui.Event{
		Type:         agui.EventToolCallStart,
		ToolCallID:   "tc1",
		ToolCallName: "brand_overview",
	}})
	turn.ApplyFrame(agui.Frame{Event: agui.Event{
		Type:         agui.EventToolCallStart,
		ToolCallID:   "tc2",
		ToolCallName: "brand_overview",
	}})
	turn.ApplyFrame(agui.Frame{Event: agui.Event{
		Type:       agui.EventToolCallEnd,
		ToolCallID: "tc2",
	}})

	// Nested subagent with child tool.
	turn.ApplyFrame(agui.Frame{Event: agui.Event{
		Type:          agui.EventSubagentStarted,
		SubagentRunID: "sub_1",
		SubagentName:  "deep_analysis",
	}})
	turn.ApplyFrame(agui.Frame{Event: agui.Event{
		Type:          agui.EventToolCallStart,
		SubagentRunID: "sub_1",
		ToolCallID:    "tc_sub",
		ToolCallName:  "fetch_citations",
	}})
	turn.ApplyFrame(agui.Frame{Event: agui.Event{
		Type:          agui.EventSubagentFinished,
		SubagentRunID: "sub_1",
	}})

	turn.Answer.WriteString("## Summary\n\nVisibility rose **+3.2%**.")
	turn.ApplyFrame(agui.Frame{Event: agui.Event{Type: agui.EventRunFinished}})
	credits := int64(5)
	turn.Credits = &credits
	turn.Tokens = 14200
	turn.DurationMS = 8500

	st := NewStyles()
	collapsed := turn.Render(st, 90, "⠋", false)
	if !strings.Contains(collapsed, "brand_overview") ||
		!strings.Contains(collapsed, "×2") ||
		!strings.Contains(collapsed, "subagent · deep_analysis") ||
		!strings.Contains(collapsed, "fetch_citations") ||
		!strings.Contains(collapsed, "14.2k tokens") ||
		!strings.Contains(collapsed, "5 credits") {
		t.Fatalf("unexpected collapsed turn render:\n%s", collapsed)
	}
	if strings.Contains(collapsed, "Checking brand metrics first.") {
		t.Fatalf("thinking text should be collapsed by default:\n%s", collapsed)
	}

	expanded := turn.Render(st, 90, "⠋", true)
	if !strings.Contains(expanded, "Checking brand metrics first.") {
		t.Fatalf("expanded thinking should include reasoning content:\n%s", expanded)
	}
}

func TestSlashFilterAndModelPickerFlow(t *testing.T) {
	cmds := defaultSlashCommands()
	if got := filterSlashCommands(cmds, "/br"); len(got) != 1 || got[0].Name != "/brand" {
		t.Fatalf("expected /brand match for /br, got %+v", got)
	}
	if got := filterSlashCommands(cmds, "hello world"); len(got) != 0 {
		t.Fatalf("plain text should not match slash commands: %+v", got)
	}

	m := NewModel(context.Background(), Options{
		Version: "dev",
		Resolved: config.Resolved{
			Profile: "default",
			BaseURL: config.DefaultBaseURL,
		},
	})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(bootstrapMsg{
		workspace: &client.WorkspaceData{
			Workspace: client.Workspace{ID: "ws_1", Name: "Demo Workspace"},
			Brands: []client.WorkspaceBrand{
				{ID: "b1", Name: "Alpha Brand"},
				{ID: "b2", Name: "Beta Brand"},
			},
		},
		credits: &client.WorkspaceCreditsData{
			WorkspaceCredits: &client.WorkspaceCredit{Available: 123456},
		},
	})

	view := m.View()
	if !view.AltScreen {
		t.Fatal("expected AltScreen enabled on TUI view")
	}
	if !strings.Contains(view.Content, "Demo Workspace") || !strings.Contains(view.Content, "123,456") {
		t.Fatalf("expected workspace and credits in view:\n%s", view.Content)
	}

	// Open brand picker, filter for Beta, select it.
	m.executeSlashCommand("/brand")
	if m.picker == nil || m.picker.kind != pickerBrand {
		t.Fatal("expected brand picker to open")
	}
	m.picker.query = "beta"
	m.picker.applyFilter()
	item, ok := m.picker.current()
	if !ok || item.ID != "b2" {
		t.Fatalf("expected Beta Brand selected after filter, got %+v ok=%v", item, ok)
	}
	m.applyPickerSelection(pickerBrand, item)
	m.picker = nil
	if m.brandID != "b2" || m.brandName != "Beta Brand" {
		t.Fatalf("expected active brand updated to b2/Beta Brand, got %q/%q", m.brandID, m.brandName)
	}
}
