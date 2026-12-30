package agentrunner

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/localagent"
)

func TestInteractionWaiterDeliverAndCleanup(t *testing.T) {
	w := newInteractionWaiter()
	ch, cleanup := w.Register("int_abc123")
	defer cleanup()

	payload := json.RawMessage(`{"interaction_id":"int_abc123","decision":"accept","answer":"yes"}`)
	w.Deliver("int_abc123", payload)

	select {
	case resp := <-ch:
		if resp.InteractionID != "int_abc123" || resp.Decision != "accept" || resp.Answer != "yes" {
			t.Fatalf("unexpected interaction response: %+v", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for interaction response")
	}
}

func TestSanitizeLocalFileNameAndNonCodexPrompt(t *testing.T) {
	if got := sanitizeLocalFileName("../../etc/passwd", 0); got != "passwd" {
		t.Fatalf("expected basename passwd, got %q", got)
	}
	files := []localagent.AttachmentFile{
		{FileName: "ui.png", MimeType: "image/png", Path: "/tmp/01_ui.png"},
	}
	if out := appendNonCodexAttachmentsPrompt("fix ui", localagent.ProviderCodex, files); out != "fix ui" {
		t.Fatalf("codex prompt should not append non-codex block, got %q", out)
	}
	out := appendNonCodexAttachmentsPrompt("fix ui", localagent.ProviderClaude, files)
	if !strings.Contains(out, "<attached_local_files>") || !strings.Contains(out, "/tmp/01_ui.png") {
		t.Fatalf("expected attached_local_files block, got %q", out)
	}
}
