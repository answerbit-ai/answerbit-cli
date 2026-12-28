package agentrunner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/fsutil"
)

const (
	pendingReportsFilename = "pending_runner_reports.json"
	reportRetryInterval    = 10 * time.Second
	maxReportAttempts      = 30
)

type pendingReport struct {
	TaskID    string                           `json:"task_id"`
	TaskToken string                           `json:"task_token"`
	Request   client.CompleteRunnerTaskRequest `json:"request"`
	Attempts  int                              `json:"attempts"`
	CreatedAt time.Time                        `json:"created_at"`
}

// reportQueue persists failed terminal task reports on disk and retries them until
// the cloud server confirms delivery (aligned with Multica's terminal_report_queue.go).
type reportQueue struct {
	path string
	mu   sync.Mutex
	list []pendingReport
}

func newReportQueue(configDir string) *reportQueue {
	q := &reportQueue{
		path: filepath.Join(configDir, pendingReportsFilename),
	}
	q.load()
	return q
}

func (q *reportQueue) load() {
	raw, err := os.ReadFile(q.path)
	if err != nil {
		return
	}
	var items []pendingReport
	if err := json.Unmarshal(raw, &items); err == nil {
		q.list = items
	}
}

func (q *reportQueue) saveLocked() {
	if len(q.list) == 0 {
		_ = os.Remove(q.path)
		return
	}
	raw, err := json.MarshalIndent(q.list, "", "  ")
	if err != nil {
		return
	}
	_ = fsutil.WriteFileAtomic(q.path, raw, 0o700, 0o600)
}

func (q *reportQueue) Enqueue(taskID, taskToken string, req client.CompleteRunnerTaskRequest) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.list {
		if q.list[i].TaskID == taskID {
			q.list[i].Request = req
			q.list[i].TaskToken = taskToken
			q.saveLocked()
			return
		}
	}
	q.list = append(q.list, pendingReport{
		TaskID:    taskID,
		TaskToken: taskToken,
		Request:   req,
		CreatedAt: time.Now().UTC(),
	})
	q.saveLocked()
}

func (q *reportQueue) Flush(ctx context.Context, apiClient *client.Client, logf func(string, ...any)) {
	q.mu.Lock()
	snapshot := append([]pendingReport(nil), q.list...)
	q.mu.Unlock()
	if len(snapshot) == 0 {
		return
	}

	remaining := make([]pendingReport, 0, len(snapshot))
	for _, item := range snapshot {
		sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := apiClient.CompleteRunnerTask(sendCtx, item.TaskID, item.TaskToken, item.Request)
		cancel()
		if err == nil {
			logf("replayed queued terminal report for task %s", item.TaskID)
			continue
		}
		if isNonRetryableReportError(err) {
			logf("dropping non-retryable terminal report for task %s: %v", item.TaskID, err)
			continue
		}
		item.Attempts++
		if item.Attempts >= maxReportAttempts {
			logf("dropping terminal report for task %s after %d attempts: %v", item.TaskID, item.Attempts, err)
			continue
		}
		remaining = append(remaining, item)
	}

	q.mu.Lock()
	q.list = remaining
	q.saveLocked()
	q.mu.Unlock()
}

func isNonRetryableReportError(err error) bool {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 && apiErr.StatusCode != 429
	}
	return false
}
