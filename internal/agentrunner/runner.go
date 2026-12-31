// Package agentrunner runs the Answerbit self-hosted Agent Runner, bridging cloud tasks to local CLIs.
package agentrunner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/fsutil"
	"github.com/answerbit-ai/answerbit-cli/internal/localagent"
	"github.com/answerbit-ai/answerbit-cli/internal/version"
)

const (
	heartbeatInterval    = 30 * time.Second
	probeRefreshInterval = 10 * time.Minute
	leaseRenewPeriod     = 45 * time.Second
	eventFlushPeriod     = 150 * time.Millisecond
	maxFlushBytes        = 32 << 10
	claimThrottle        = time.Second
	defaultMaxConcurrent = 2
)

// Options configures an agent runner process.
type Options struct {
	Client         *client.Client
	ConfigDir      string
	MachineName    string
	Workdir        string
	Workspaces     []string
	Providers      []string
	MaxConcurrency int
	InjectMCP      bool
	MCPToken       string
	LogOut         io.Writer
}

// Service coordinates local CLI discovery, cloud registration, SSE wakeups, and task execution.
type Service struct {
	opts           Options
	machineKey     string
	workspaces     []WorkspaceEntry
	defaultWorkdir string
	slots          chan struct{}
	reports        *reportQueue
	activeTasks    *activeTaskTracker
	pathLocks      *pathLocker
	awake          *awakeGuard
	interactions   *interactionWaiter

	mu            sync.RWMutex
	runnerByID    map[string]localagent.ProbedCLI
	runnerIDs     []string
	runningCancel map[string]context.CancelFunc
	claimWakeCh   chan struct{}
}

// New creates a new agent runner Service.
func New(opts Options) (*Service, error) {
	if opts.LogOut == nil {
		opts.LogOut = io.Discard
	}
	if opts.MaxConcurrency <= 0 {
		opts.MaxConcurrency = defaultMaxConcurrent
	}
	workspaces, defaultWorkdir, err := resolveWorkspaces(opts.Workdir, opts.Workspaces)
	if err != nil {
		return nil, err
	}
	machineKey, err := LoadOrCreateMachineKey(opts.ConfigDir)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.MachineName) == "" {
		if h, err := os.Hostname(); err == nil && h != "" {
			opts.MachineName = h
		} else {
			opts.MachineName = machineKey
		}
	}
	return &Service{
		opts:           opts,
		machineKey:     machineKey,
		workspaces:     workspaces,
		defaultWorkdir: defaultWorkdir,
		slots:          make(chan struct{}, opts.MaxConcurrency),
		reports:        newReportQueue(opts.ConfigDir),
		activeTasks:    newActiveTaskTracker(opts.ConfigDir),
		pathLocks:      newPathLocker(),
		awake:          newAwakeGuard(),
		interactions:   newInteractionWaiter(),
		runnerByID:     make(map[string]localagent.ProbedCLI),
		runningCancel:  make(map[string]context.CancelFunc),
		claimWakeCh:    make(chan struct{}, 1),
	}, nil
}

// Run blocks until ctx is cancelled, maintaining cloud registration, SSE wakeups, and task execution.
func (s *Service) Run(ctx context.Context) error {
	probed := localagent.Probe(ctx, s.opts.Providers)
	if len(probed) == 0 {
		return fmt.Errorf("no supported agent CLIs found (install claude, codebuddy, codex, cursor, or agy)")
	}
	if err := s.register(ctx, probed); err != nil {
		return err
	}
	s.logf(
		"runner online: machine=%s (%s) providers=%d max_concurrency=%d inject_mcp=%v",
		s.opts.MachineName,
		s.machineKey,
		len(probed),
		s.opts.MaxConcurrency,
		s.opts.InjectMCP,
	)

	var wg sync.WaitGroup
	wg.Add(5)
	go func() {
		defer wg.Done()
		s.sseLoop(ctx)
	}()
	go func() {
		defer wg.Done()
		s.heartbeatLoop(ctx)
	}()
	go func() {
		defer wg.Done()
		s.claimLoop(ctx)
	}()
	go func() {
		defer wg.Done()
		s.reportFlushLoop(ctx)
	}()
	go func() {
		defer wg.Done()
		s.probeRefreshLoop(ctx)
	}()

	s.activeTasks.RecoverOrphans(ctx, s.opts.Client, s.reports, s.logf)
	s.reports.Flush(ctx, s.opts.Client, s.logf)
	s.triggerClaim()

	<-ctx.Done()
	s.cancelAllRunning()
	s.sendOfflineHeartbeat()
	wg.Wait()
	return nil
}

func (s *Service) register(ctx context.Context, probed []localagent.ProbedCLI) error {
	specs := make([]client.RunnerProviderSpec, 0, len(probed))
	byProvider := make(map[string]localagent.ProbedCLI, len(probed))
	for _, item := range probed {
		specs = append(specs, client.RunnerProviderSpec{
			Provider:     item.Provider,
			CLIVersion:   item.Version,
			Capabilities: mergeWorkspaceCapabilities(item.Capabilities, s.workspaces),
		})
		byProvider[item.Provider] = item
	}
	registered, err := s.opts.Client.RegisterRunners(ctx, client.RegisterRunnerRequest{
		MachineKey:    s.machineKey,
		MachineName:   s.opts.MachineName,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		DaemonVersion: version.Version,
		Providers:     specs,
	})
	if err != nil {
		return fmt.Errorf("register agent runners: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.runnerByID = make(map[string]localagent.ProbedCLI, len(registered))
	s.runnerIDs = make([]string, 0, len(registered))
	for _, rt := range registered {
		if cliInfo, ok := byProvider[rt.Provider]; ok {
			s.runnerByID[rt.RunnerID] = cliInfo
			s.runnerIDs = append(s.runnerIDs, rt.RunnerID)
			s.logf(
				"registered runner %s: provider=%s version=%s bin=%s",
				rt.RunnerID,
				rt.Provider,
				cliInfo.Version,
				cliInfo.Executable,
			)
		}
	}
	return nil
}

func (s *Service) sseLoop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := s.opts.Client.StreamRunnerSignals(ctx, func(sig client.RunnerSignal) {
			switch sig.Type {
			case "task:queued":
				s.triggerClaim()
			case "task:cancel":
				if sig.TaskID > 0 {
					s.cancelTask(strconv.FormatInt(sig.TaskID, 10))
				}
			case "fs:list":
				if sig.RequestID != "" {
					go s.handleFSList(ctx, sig)
				}
			case "fs:mkdir":
				if sig.RequestID != "" {
					go s.handleFSMkdir(ctx, sig)
				}
			case "runner:probe":
				go s.handleRemoteProbe(ctx)
			case "task:interaction_response":
				if sig.RequestID != "" {
					s.interactions.Deliver(sig.RequestID, sig.Payload)
				}
			}
		})
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.logf("SSE stream reconnecting in %s: %v", backoff, err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, 15*time.Second)
	}
}

func (s *Service) heartbeatLoop(ctx context.Context) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ids, status := s.currentHeartbeatState()
			if len(ids) == 0 {
				continue
			}
			if err := s.opts.Client.HeartbeatRunners(ctx, ids, status); err != nil {
				s.logf("heartbeat failed: %v", err)
			}
			s.triggerClaim()
		}
	}
}

func (s *Service) claimLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.claimWakeCh:
			s.drainClaimable(ctx)
			timer := time.NewTimer(claimThrottle)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (s *Service) drainClaimable(ctx context.Context) {
	for ctx.Err() == nil {
		if !s.tryAcquireSlot() {
			return
		}
		ids, _ := s.currentHeartbeatState()
		if len(ids) == 0 {
			s.releaseSlot()
			return
		}
		claimed, err := s.opts.Client.ClaimRunnerTask(ctx, ids)
		if err != nil {
			s.releaseSlot()
			s.logf("claim task failed: %v", err)
			return
		}
		if claimed == nil {
			s.releaseSlot()
			return
		}
		go func(c *client.ClaimedRunnerTask) {
			defer func() {
				s.releaseSlot()
				s.triggerClaim()
			}()
			s.executeTask(ctx, c)
		}(claimed)
	}
}

func (s *Service) executeTask(parentCtx context.Context, claimed *client.ClaimedRunnerTask) {
	task := claimed.Task
	token := claimed.TaskToken

	s.mu.RLock()
	cliInfo, ok := s.runnerByID[task.RunnerID]
	s.mu.RUnlock()
	if !ok {
		s.finishWithError(task.TaskID, token, "runner_missing", "claimed runner is no longer hosted by this process")
		return
	}

	var (
		taskCtx context.Context
		cancel  context.CancelFunc
	)
	if task.TimeoutSeconds > 0 {
		taskCtx, cancel = context.WithTimeout(parentCtx, time.Duration(task.TimeoutSeconds)*time.Second)
	} else {
		taskCtx, cancel = context.WithCancel(parentCtx)
	}
	s.registerRunning(task.TaskID, cancel)
	defer s.unregisterRunning(task.TaskID, cancel)

	cwd, err := resolveAllowedCwd(task.CwdHint, s.defaultWorkdir, s.workspaces)
	if err != nil {
		s.finishWithError(task.TaskID, token, "cwd_not_allowed", err.Error())
		return
	}
	releaseAwake := s.awake.Acquire()
	defer releaseAwake()

	execDir := cwd
	var wt *worktreeHandle
	if strings.EqualFold(strings.TrimSpace(task.IsolationMode), "worktree") {
		wt, err = prepareWorktree(taskCtx, cwd, task.TaskID)
		if err != nil {
			s.finishWithError(task.TaskID, token, "worktree_failed", err.Error())
			return
		}
		execDir = wt.worktreePath
	} else {
		unlockDir, lockErr := s.pathLocks.Lock(taskCtx, cwd)
		if lockErr != nil {
			s.finishWithError(task.TaskID, token, "cancelled", lockErr.Error())
			return
		}
		defer unlockDir()
	}

	s.activeTasks.Track(task.TaskID, token, task.RunnerID)
	defer s.activeTasks.Untrack(task.TaskID)

	if err := s.opts.Client.StartRunnerTask(taskCtx, task.TaskID, token); err != nil {
		if wt != nil {
			wt.CleanupIfClean(context.Background())
		}
		s.logf("start task %s failed: %v", task.TaskID, err)
		return
	}
	s.logf("running task %s via %s in %s", task.TaskID, cliInfo.Provider, execDir)

	backend, err := localagent.NewBackend(cliInfo.Provider, cliInfo.Executable)
	if err != nil {
		if wt != nil {
			wt.CleanupIfClean(context.Background())
		}
		s.finishWithError(task.TaskID, token, "unsupported_provider", err.Error())
		return
	}

	shouldInjectMCP := s.opts.InjectMCP
	if task.InjectMCP != nil {
		shouldInjectMCP = *task.InjectMCP
	}
	var mcpCfg mcpInjection
	if shouldInjectMCP {
		if strings.TrimSpace(s.opts.MCPToken) != "" {
			mcpCfg = prepareMCPInjection(cliInfo.Provider, s.opts.Client.BaseURL(), s.opts.MCPToken)
			defer mcpCfg.cleanup()
		} else {
			s.logf("skip Answerbit MCP injection for task %s: no OAuth MCP token configured", task.TaskID)
		}
	}

	downloaded, attErr := downloadTaskAttachments(taskCtx, s.opts.Client, task.TaskID, token, task.Attachments)
	if attErr != nil {
		if wt != nil {
			wt.CleanupIfClean(context.Background())
		}
		s.finishWithError(task.TaskID, token, "attachment_download_failed", attErr.Error())
		return
	}
	defer downloaded.cleanup()

	effectivePrompt := appendNonCodexAttachmentsPrompt(task.Prompt, cliInfo.Provider, downloaded.files)
	sess, err := backend.Execute(taskCtx, effectivePrompt, localagent.ExecOptions{
		Cwd:             execDir,
		Model:           strings.TrimSpace(task.Model),
		ReasoningEffort: strings.TrimSpace(task.ReasoningEffort),
		PermissionMode:  strings.TrimSpace(task.PermissionMode),
		ResumeSessionID: task.ResumeSessionID,
		MCPConfigPath:   mcpCfg.configPath,
		MCPServerURL:    mcpCfg.serverURL,
		MCPBearerToken:  mcpCfg.bearerToken,
		Attachments:     downloaded.files,
		OnInteraction:   s.makeInteractionHandler(task.TaskID, token),
		Timeout:         time.Duration(task.TimeoutSeconds) * time.Second,
	})
	if err != nil {
		if wt != nil {
			wt.CleanupIfClean(context.Background())
		}
		s.finishWithError(task.TaskID, token, "spawn_failed", err.Error())
		return
	}

	s.streamAndComplete(taskCtx, task.TaskID, token, execDir, wt, sess)
}

func (s *Service) streamAndComplete(
	ctx context.Context,
	taskID, token, cwd string,
	wt *worktreeHandle,
	sess *localagent.Session,
) {
	var (
		seq       int64
		buf       []client.RunnerTaskEvent
		bufBytes  int
		sessionID string
		firstSent bool
	)
	flush := func() {
		if len(buf) == 0 {
			return
		}
		reportCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.opts.Client.ReportRunnerEvents(reportCtx, taskID, token, sessionID, buf); err != nil {
			s.logf("report events for task %s failed: %v", taskID, err)
		}
		buf = buf[:0]
		bufBytes = 0
		firstSent = true
	}

	ticker := time.NewTicker(eventFlushPeriod)
	defer ticker.Stop()
	leaseTicker := time.NewTicker(leaseRenewPeriod)
	defer leaseTicker.Stop()

	for {
		select {
		case msg, ok := <-sess.Messages:
			if !ok {
				flush()
				res := <-sess.Result
				completeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if res.SessionID != "" {
					sessionID = res.SessionID
				}
				var (
					artifacts   json.RawMessage
					preservedWT string
				)
				if wt != nil {
					if wt.CleanupIfClean(completeCtx) {
						preservedWT = wt.worktreePath
						artifacts = collectGitArtifactsWithWorktree(completeCtx, cwd, preservedWT)
					} else {
						artifacts = collectGitArtifactsWithWorktree(completeCtx, wt.repoDir, "")
					}
				} else {
					artifacts = collectGitArtifactsWithWorktree(completeCtx, cwd, "")
				}
				completeReq := client.CompleteRunnerTaskRequest{
					Status:            res.Status,
					OutputSummary:     res.Output,
					Usage:             res.Usage,
					Artifacts:         artifacts,
					ProviderSessionID: sessionID,
					ErrorCode:         res.ErrorCode,
					ErrorMessage:      res.Error,
				}
				if err := s.opts.Client.CompleteRunnerTask(completeCtx, taskID, token, completeReq); err != nil {
					s.logf("complete task %s failed (queued for retry): %v", taskID, err)
					if !isNonRetryableReportError(err) {
						s.reports.Enqueue(taskID, token, completeReq)
					}
				}
				s.logf("finished task %s: status=%s duration=%dms", taskID, res.Status, res.DurationMS)
				return
			}
			if msg.SessionID != "" {
				sessionID = msg.SessionID
			}
			seq++
			ev := client.RunnerTaskEvent{
				Seq:       seq,
				Type:      msg.Type,
				Content:   msg.Content,
				Tool:      msg.Tool,
				CallID:    msg.CallID,
				Data:      msg.Data,
				Timestamp: time.Now().UTC().UnixMilli(),
			}
			buf = append(buf, ev)
			bufBytes += len(ev.Content) + len(ev.Data) + 64
			if !firstSent || bufBytes >= maxFlushBytes {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-leaseTicker.C:
			if len(buf) > 0 {
				flush()
				continue
			}
			renewCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			if err := s.opts.Client.ReportRunnerEvents(renewCtx, taskID, token, sessionID, nil); err != nil {
				s.logf("renew lease for task %s failed: %v", taskID, err)
			}
			cancel()
		case <-ctx.Done():
		}
	}
}

func (s *Service) finishWithError(taskID, token, code, msg string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req := client.CompleteRunnerTaskRequest{
		Status:       "failed",
		ErrorCode:    code,
		ErrorMessage: msg,
	}
	if err := s.opts.Client.CompleteRunnerTask(ctx, taskID, token, req); err != nil {
		s.logf("report failed task %s error (queued for retry): %v", taskID, err)
		if !isNonRetryableReportError(err) {
			s.reports.Enqueue(taskID, token, req)
		}
	}
}

func (s *Service) handleFSMkdir(ctx context.Context, sig client.RunnerSignal) {
	if sig.RunnerID > 0 {
		targetID := strconv.FormatInt(sig.RunnerID, 10)
		s.mu.RLock()
		_, hosted := s.runnerByID[targetID]
		s.mu.RUnlock()
		if !hosted {
			return
		}
	}
	cur, parent, entries, err := createAllowedDirectory(sig.Path, sig.Name, s.defaultWorkdir, s.workspaces)
	resp := client.RespondFSListRequest{
		RequestID:   sig.RequestID,
		CurrentPath: cur,
		ParentPath:  parent,
		GitBranch:   readGitBranch(cur),
		Entries:     entries,
	}
	if err != nil {
		resp.Error = err.Error()
	}
	respCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if sendErr := s.opts.Client.RespondRunnerFSList(respCtx, resp); sendErr != nil {
		s.logf("respond fs:mkdir %s failed: %v", sig.RequestID, sendErr)
	}
}

func (s *Service) handleRemoteProbe(ctx context.Context) {
	probed := localagent.Probe(ctx, s.opts.Providers)
	if len(probed) == 0 {
		return
	}
	if err := s.register(ctx, probed); err != nil {
		s.logf("remote probe re-register failed: %v", err)
		return
	}
	s.logf("remote probe refreshed %d provider(s)", len(probed))
}

func (s *Service) probeRefreshLoop(ctx context.Context) {
	ticker := time.NewTicker(probeRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.handleRemoteProbe(ctx)
		}
	}
}

func (s *Service) reportFlushLoop(ctx context.Context) {
	ticker := time.NewTicker(reportRetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.reports.Flush(ctx, s.opts.Client, s.logf)
		}
	}
}

func (s *Service) sendOfflineHeartbeat() {
	ids, _ := s.currentHeartbeatState()
	if len(ids) == 0 {
		return
	}
	offCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.opts.Client.HeartbeatRunners(offCtx, ids, "offline"); err != nil {
		s.logf("offline heartbeat failed: %v", err)
	}
}

func (s *Service) tryAcquireSlot() bool {
	select {
	case s.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *Service) releaseSlot() {
	select {
	case <-s.slots:
	default:
	}
}

func (s *Service) handleFSList(ctx context.Context, sig client.RunnerSignal) {
	// Only respond if this runner process hosts the requested runner_id (or runner_id is unspecified).
	if sig.RunnerID > 0 {
		targetID := strconv.FormatInt(sig.RunnerID, 10)
		s.mu.RLock()
		_, hosted := s.runnerByID[targetID]
		s.mu.RUnlock()
		if !hosted {
			return
		}
	}
	cur, parent, entries, err := listAllowedDirectories(sig.Path, s.defaultWorkdir, s.workspaces)
	resp := client.RespondFSListRequest{
		RequestID:   sig.RequestID,
		CurrentPath: cur,
		ParentPath:  parent,
		GitBranch:   readGitBranch(cur),
		Entries:     entries,
	}
	if err != nil {
		resp.Error = err.Error()
	}
	respCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if sendErr := s.opts.Client.RespondRunnerFSList(respCtx, resp); sendErr != nil {
		s.logf("respond fs:list %s failed: %v", sig.RequestID, sendErr)
	}
}

func (s *Service) triggerClaim() {
	select {
	case s.claimWakeCh <- struct{}{}:
	default:
	}
}

func (s *Service) currentHeartbeatState() ([]string, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, len(s.runnerIDs))
	copy(out, s.runnerIDs)
	status := "online"
	if len(s.runningCancel) > 0 {
		status = "busy"
	}
	return out, status
}

func (s *Service) registerRunning(taskID string, cancel context.CancelFunc) {
	s.mu.Lock()
	s.runningCancel[taskID] = cancel
	s.mu.Unlock()
}

func (s *Service) unregisterRunning(taskID string, cancel context.CancelFunc) {
	cancel()
	s.mu.Lock()
	delete(s.runningCancel, taskID)
	s.mu.Unlock()
}

func (s *Service) cancelTask(taskID string) {
	s.mu.RLock()
	cancel := s.runningCancel[taskID]
	s.mu.RUnlock()
	if cancel != nil {
		s.logf("received cancel signal for task %s", taskID)
		cancel()
	}
}

func (s *Service) cancelAllRunning() {
	s.mu.RLock()
	cancels := make([]context.CancelFunc, 0, len(s.runningCancel))
	for _, fn := range s.runningCancel {
		cancels = append(cancels, fn)
	}
	s.mu.RUnlock()
	for _, fn := range cancels {
		fn()
	}
}

func (s *Service) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(s.opts.LogOut, "[answerbit-runner] %s\n", fmt.Sprintf(format, args...))
}

// LoadOrCreateMachineKey returns the stable per-machine identifier stored in configDir.
func LoadOrCreateMachineKey(configDir string) (string, error) {
	path := filepath.Join(configDir, "machine_id")
	if raw, err := os.ReadFile(path); err == nil {
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" {
			return trimmed, nil
		}
	}
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate machine_id: %w", err)
	}
	key := "mch_" + hex.EncodeToString(buf)
	if err := fsutil.WriteFileAtomic(path, []byte(key+"\n"), 0o700, 0o600); err != nil {
		return "", fmt.Errorf("persist machine_id: %w", err)
	}
	return key, nil
}
