package state

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestThreadAndReceiptPersistence(t *testing.T) {
	store := NewStore(t.TempDir())

	if _, err := store.LoadThread("default", "thr_missing"); !errors.Is(err, ErrThreadNotFound) {
		t.Fatalf("expected ErrThreadNotFound, got %v", err)
	}

	threadID := NewPrefixedID("thr")
	if err := ValidateClientID(threadID); err != nil {
		t.Fatalf("generated thread ID invalid: %v", err)
	}
	if !strings.HasPrefix(threadID, "thr_") {
		t.Fatalf("unexpected thread prefix: %s", threadID)
	}

	rec := &ThreadRecord{
		ThreadID:       threadID,
		Profile:        "default",
		BaseURL:        "https://answerbit.qq.com",
		BrandID:        "101",
		ConversationID: "9001",
		UpdatedAt:      time.Now().UTC().Truncate(time.Second),
		Messages: []Message{
			{ID: "msg_1", Role: "user", Content: "Hello"},
			{ID: "msg_2", Role: "assistant", Content: "Hi there"},
		},
	}
	if err := store.SaveThread(rec); err != nil {
		t.Fatalf("save thread: %v", err)
	}
	loaded, err := store.LoadThread("default", threadID)
	if err != nil {
		t.Fatalf("load thread: %v", err)
	}
	if loaded.BrandID != "101" || len(loaded.Messages) != 2 || loaded.Messages[1].Content != "Hi there" {
		t.Fatalf("unexpected loaded thread: %+v", loaded)
	}

	credits := int64(12)
	receipt := &RunReceipt{
		RunID:            NewPrefixedID("run"),
		ThreadID:         threadID,
		BrandID:          "101",
		Status:           "completed",
		Answer:           "Done",
		ConfirmedCredits: &credits,
		StartedAt:        time.Now().UTC(),
	}
	savedPath, err := store.SaveReceipt(receipt)
	if err != nil {
		t.Fatalf("save receipt: %v", err)
	}
	if !strings.HasSuffix(savedPath, receipt.RunID+".json") {
		t.Fatalf("unexpected receipt path: %s", savedPath)
	}

	explicitPath := filepath.Join(t.TempDir(), "custom-receipt.json")
	if err := WriteReceiptToPath(explicitPath, receipt); err != nil {
		t.Fatalf("write explicit receipt: %v", err)
	}

	if err := ValidateClientID("../bad"); err == nil {
		t.Fatal("expected invalid client ID error")
	}

	// CommitPendingTurn appends user+assistant on success and clears pending turn.
	rec.PendingTurn = &PendingTurn{
		RunID:       "run_pending",
		UserMessage: Message{ID: "msg_3", Role: "user", Content: "Follow-up"},
	}
	if err := store.SaveThread(rec); err != nil {
		t.Fatalf("save pending thread: %v", err)
	}
	if err := store.CommitPendingTurn("default", threadID, "run_pending", "9001", "Answer 2"); err != nil {
		t.Fatalf("commit pending turn: %v", err)
	}
	after, err := store.LoadThread("default", threadID)
	if err != nil {
		t.Fatalf("reload committed thread: %v", err)
	}
	if after.PendingTurn != nil || len(after.Messages) != 4 || after.Messages[3].Content != "Answer 2" {
		t.Fatalf("unexpected committed thread: %+v", after)
	}

	// ListReceipts sorts newest-first and honors limit.
	newer := &RunReceipt{
		RunID:     NewPrefixedID("run"),
		ThreadID:  threadID,
		BrandID:   "101",
		Status:    "completed",
		StartedAt: receipt.StartedAt.Add(time.Minute),
	}
	if _, err := store.SaveReceipt(newer); err != nil {
		t.Fatalf("save newer receipt: %v", err)
	}
	listed, err := store.ListReceipts(1)
	if err != nil || len(listed) != 1 || listed[0].RunID != newer.RunID {
		t.Fatalf("expected newest receipt first, got %+v (err=%v)", listed, err)
	}
}
