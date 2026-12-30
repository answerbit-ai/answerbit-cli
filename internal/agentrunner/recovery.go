package agentrunner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/fsutil"
)

const activeTasksFile = "runner_active_tasks.json"

type activeTaskRecord struct {
	TaskID    string    `json:"task_id"`
	TaskToken string    `json:"task_token"`
	RunnerID  string    `json:"runner_id"`
	StartedAt time.Time `json:"started_at"`
}

// activeTaskTracker persists in-flight tasks on disk so an unexpected daemon crash or restart
// immediately finalizes orphaned tasks on the next startup instead of waiting for lease expiry.
type activeTaskTracker struct {
	mu    sync.Mutex
	path  string
	tasks map[string]activeTaskRecord
}

func newActiveTaskTracker(configDir string) *activeTaskTracker {
	t := &activeTaskTracker{
		path:  filepath.Join(configDir, activeTasksFile),
		tasks: make(map[string]activeTaskRecord),
	}
	t.load()
	return t
}

func (t *activeTaskTracker) load() {
	raw, err := os.ReadFile(t.path)
	if err != nil || len(raw) == 0 {
		return
	}
	var list []activeTaskRecord
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	for _, item := range list {
		if item.TaskID != "" && item.TaskToken != "" {
			t.tasks[item.TaskID] = item
		}
	}
}

func (t *activeTaskTracker) persistLocked() {
	if len(t.tasks) == 0 {
		_ = os.Remove(t.path)
		return
	}
	list := make([]activeTaskRecord, 0, len(t.tasks))
	for _, item := range t.tasks {
		list = append(list, item)
	}
	encoded, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	_ = fsutil.WriteFileAtomic(t.path, encoded, 0o700, 0o600)
}

func (t *activeTaskTracker) Track(taskID, taskToken, runnerID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tasks[taskID] = activeTaskRecord{
		TaskID:    taskID,
		TaskToken: taskToken,
		RunnerID:  runnerID,
		StartedAt: time.Now().UTC(),
	}
	t.persistLocked()
}

func (t *activeTaskTracker) Untrack(taskID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.tasks[taskID]; !ok {
		return
	}
	delete(t.tasks, taskID)
	t.persistLocked()
}

// RecoverOrphans drains any tasks left over from a previous crash and reports them failed.
func (t *activeTaskTracker) RecoverOrphans(
	ctx context.Context,
	api *client.Client,
	reports *reportQueue,
	logf func(string, ...any),
) {
	t.mu.Lock()
	if len(t.tasks) == 0 {
		t.mu.Unlock()
		return
	}
	orphans := make([]activeTaskRecord, 0, len(t.tasks))
	for _, item := range t.tasks {
		orphans = append(orphans, item)
	}
	t.tasks = make(map[string]activeTaskRecord)
	t.persistLocked()
	t.mu.Unlock()

	for _, item := range orphans {
		req := client.CompleteRunnerTaskRequest{
			Status:       "failed",
			ErrorCode:    "runner_restarted",
			ErrorMessage: "local agent runner restarted before task finished",
		}
		repCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		err := api.CompleteRunnerTask(repCtx, item.TaskID, item.TaskToken, req)
		cancel()
		if err != nil {
			logf("recover orphan task %s failed: %v", item.TaskID, err)
			if !isNonRetryableReportError(err) {
				reports.Enqueue(item.TaskID, item.TaskToken, req)
			}
			continue
		}
		logf("recovered orphan task %s from previous daemon session", item.TaskID)
	}
}
