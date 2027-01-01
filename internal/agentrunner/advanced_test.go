package agentrunner

import (
	"encoding/json"
	"testing"
	"time"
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
