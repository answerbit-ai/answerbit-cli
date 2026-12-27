// Package state persists local conversation threads and run receipts.
package state

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/fsutil"
)

const (
	threadsDirName  = "threads"
	receiptsDirName = "receipts"
	dirPerm         = 0o700
	filePerm        = 0o600
)

// ErrThreadNotFound indicates no local conversation history exists for the given thread ID.
var ErrThreadNotFound = errors.New("local thread state not found")

var safeIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// Message mirrors a public user or assistant turn sent in AG-UI RunAgentInput.messages.
type Message struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Content string `json:"content"`
}

// PendingTurn tracks an in-flight asynchronous user prompt so runs wait/get can commit it on completion.
type PendingTurn struct {
	RunID       string  `json:"run_id"`
	UserMessage Message `json:"user_message"`
}

// ThreadRecord stores the public dialogue prefix required to continue an Agent API thread.
type ThreadRecord struct {
	ThreadID       string       `json:"thread_id"`
	Profile        string       `json:"profile"`
	BaseURL        string       `json:"base_url"`
	BrandID        string       `json:"brand_id"`
	ConversationID string       `json:"conversation_id,omitempty"`
	UpdatedAt      time.Time    `json:"updated_at"`
	Messages       []Message    `json:"messages"`
	PendingTurn    *PendingTurn `json:"pending_turn,omitempty"`
}

// TokenUsage captures aggregated token consumption reported by AG-UI terminal events.
type TokenUsage struct {
	InputTokens       int64 `json:"input_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
	CachedInputTokens int64 `json:"cached_input_tokens,omitempty"`
	TotalTokens       int64 `json:"total_tokens"`
}

// RunReceipt captures the canonical summary of a completed or interrupted CLI run.
type RunReceipt struct {
	RunID            string      `json:"run_id"`
	ThreadID         string      `json:"thread_id,omitempty"`
	ConversationID   string      `json:"conversation_id,omitempty"`
	BrandID          string      `json:"brand_id"`
	Status           string      `json:"status"`
	Answer           string      `json:"answer,omitempty"`
	ErrorCode        string      `json:"error_code,omitempty"`
	ConfirmedCredits *int64      `json:"confirmed_credits,omitempty"`
	Usage            *TokenUsage `json:"usage,omitempty"`
	ToolsUsed        []string    `json:"tools_used,omitempty"`
	LastCursor       int64       `json:"last_cursor,omitempty"`
	Profile          string      `json:"profile,omitempty"`
	BaseURL          string      `json:"base_url,omitempty"`
	StartedAt        time.Time   `json:"started_at"`
	FinishedAt       *time.Time  `json:"finished_at,omitempty"`
	DurationMS       int64       `json:"duration_ms,omitempty"`
}

// Store persists thread histories and run receipts under a base state directory.
type Store struct {
	dir string
}

// NewStore creates a state Store rooted at dir.
func NewStore(dir string) *Store {
	return &Store{dir: dir}
}

// ValidateClientID verifies an external thread ID, run ID, or message ID matches API rules.
func ValidateClientID(id string) error {
	if !safeIDPattern.MatchString(id) {
		return fmt.Errorf("invalid identifier %q: must be 1-128 chars matching [A-Za-z0-9_.:-]+", id)
	}
	return nil
}

// NewUUID generates a random RFC 4122 version 4 UUID string.
func NewUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand.Read only fails on catastrophic OS entropy failure.
		panic(fmt.Sprintf("generate random bytes: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	)
}

// NewPrefixedID builds a client-safe unique identifier such as "run_<uuid>" or "thr_<uuid>".
func NewPrefixedID(prefix string) string {
	return prefix + "_" + NewUUID()
}

// LoadThread loads the saved history for a thread within profile.
func (s *Store) LoadThread(profile, threadID string) (*ThreadRecord, error) {
	if err := ValidateClientID(threadID); err != nil {
		return nil, err
	}
	path := s.threadPath(profile, threadID)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrThreadNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read thread state %s: %w", path, err)
	}
	var rec ThreadRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("parse thread state %s: %w", path, err)
	}
	return &rec, nil
}

// SaveThread persists a thread record atomically with 0600 permissions.
func (s *Store) SaveThread(rec *ThreadRecord) error {
	if err := ValidateClientID(rec.ThreadID); err != nil {
		return err
	}
	return fsutil.WriteJSONAtomic(s.threadPath(rec.Profile, rec.ThreadID), rec, dirPerm, filePerm)
}

// ListThreads returns saved threads for profile sorted by UpdatedAt descending.
func (s *Store) ListThreads(profile string, limit int) ([]*ThreadRecord, error) {
	dir := filepath.Join(s.dir, threadsDirName, profile)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read threads directory %s: %w", dir, err)
	}
	records := make([]*ThreadRecord, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		var rec ThreadRecord
		if err := json.Unmarshal(data, &rec); err != nil || rec.ThreadID == "" {
			continue
		}
		records = append(records, &rec)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].UpdatedAt.Equal(records[j].UpdatedAt) {
			return records[i].ThreadID > records[j].ThreadID
		}
		return records[i].UpdatedAt.After(records[j].UpdatedAt)
	})
	if limit > 0 && len(records) > limit {
		records = records[:limit]
	}
	return records, nil
}

// LatestThread returns the most recently updated local thread for profile.
func (s *Store) LatestThread(profile string) (*ThreadRecord, error) {
	records, err := s.ListThreads(profile, 1)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, ErrThreadNotFound
	}
	return records[0], nil
}

// CommitPendingTurn resolves a pending async turn on threadID once runID finishes.
// When answer is non-empty, both the original user prompt and assistant answer are appended;
// otherwise (failed/canceled) the pending turn is cleared without corrupting history.
func (s *Store) CommitPendingTurn(
	profile, threadID, runID, conversationID, answer string,
) error {
	if threadID == "" || runID == "" {
		return nil
	}
	rec, err := s.LoadThread(profile, threadID)
	if errors.Is(err, ErrThreadNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if rec.PendingTurn == nil || rec.PendingTurn.RunID != runID {
		return nil
	}
	if conversationID != "" {
		rec.ConversationID = conversationID
	}
	if strings.TrimSpace(answer) != "" {
		rec.Messages = append(rec.Messages,
			rec.PendingTurn.UserMessage,
			Message{
				ID:      NewPrefixedID("msg"),
				Role:    "assistant",
				Content: answer,
			},
		)
	}
	rec.PendingTurn = nil
	rec.UpdatedAt = time.Now().UTC()
	return s.SaveThread(rec)
}

// SaveReceipt writes a run receipt to the default receipts directory and returns its path.
func (s *Store) SaveReceipt(receipt *RunReceipt) (string, error) {
	if err := ValidateClientID(receipt.RunID); err != nil {
		return "", err
	}
	path := filepath.Join(s.dir, receiptsDirName, receipt.RunID+".json")
	if err := fsutil.WriteJSONAtomic(path, receipt, dirPerm, filePerm); err != nil {
		return "", err
	}
	return path, nil
}

// ListReceipts loads saved run receipts sorted newest-first, capped at limit when limit > 0.
func (s *Store) ListReceipts(limit int) ([]*RunReceipt, error) {
	dir := filepath.Join(s.dir, receiptsDirName)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read receipts directory %s: %w", dir, err)
	}
	receipts := make([]*RunReceipt, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		var rec RunReceipt
		if err := json.Unmarshal(data, &rec); err != nil || rec.RunID == "" {
			continue
		}
		receipts = append(receipts, &rec)
	}
	sort.Slice(receipts, func(i, j int) bool {
		if receipts[i].StartedAt.Equal(receipts[j].StartedAt) {
			return receipts[i].RunID > receipts[j].RunID
		}
		return receipts[i].StartedAt.After(receipts[j].StartedAt)
	})
	if limit > 0 && len(receipts) > limit {
		receipts = receipts[:limit]
	}
	return receipts, nil
}

// WriteReceiptToPath writes a run receipt to a caller-selected file path.
func WriteReceiptToPath(path string, receipt *RunReceipt) error {
	return fsutil.WriteJSONAtomic(path, receipt, dirPerm, filePerm)
}

func (s *Store) threadPath(profile, threadID string) string {
	return filepath.Join(s.dir, threadsDirName, profile, threadID+".json")
}
