// Package runner orchestrates Answerbit Agent API runs, streaming resume, cancellation, and local state.
package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
)

const (
	cancelGracePeriod = 5 * time.Second
	maxListedBrands   = 5
)

// Callbacks receives live lifecycle events from the runner without coupling it to terminal UI.
type Callbacks struct {
	OnFrame     func(agui.Frame)
	OnTextDelta func(delta string)
	OnReconnect func(attempt int, cursor int64, delay time.Duration)
	OnInfo      func(format string, args ...any)
	OnWarn      func(format string, args ...any)
}

// Service coordinates Agent API calls with local thread history and receipt persistence.
type Service struct {
	Client   *client.Client
	State    *state.Store
	Resolved config.Resolved
}

// StartParams configures a new or continued agent run.
type StartParams struct {
	Question       string
	BrandID        string
	ThreadID       string
	ContinueLatest bool
	RunID          string
	IdempotencyKey string
	Async          bool
	SaveReceipt    string
	Callbacks      Callbacks
}

// WaitParams configures following an existing agent run to completion.
type WaitParams struct {
	RunID          string
	AfterCursor    int64
	SaveReceipt    string
	CancelOnSignal bool
	Callbacks      Callbacks
}

// Outcome returns the finalized receipt and canonical error (if the run failed or was canceled).
type Outcome struct {
	Receipt *state.RunReceipt
	Run     client.AgentRun
	Err     error
}

// Start creates an agent run and either returns immediately (Async) or follows it to completion.
func (s *Service) Start(ctx context.Context, params StartParams) (*Outcome, error) {
	threadID := params.ThreadID
	if params.ContinueLatest && threadID == "" {
		latest, err := s.State.LatestThread(s.Resolved.Profile)
		if errors.Is(err, state.ErrThreadNotFound) {
			return nil, exitcode.WithHint(
				exitcode.Usage,
				fmt.Sprintf("no recent local thread found in profile %q to continue", s.Resolved.Profile),
				"start a conversation first with `answerbit run \"<question>\" --brand <brand_id>`",
			)
		}
		if err != nil {
			return nil, err
		}
		threadID = latest.ThreadID
	}
	threadRec, err := s.prepareThread(ctx, threadID)
	if err != nil {
		return nil, err
	}

	brandID, err := s.resolveBrandID(ctx, params.BrandID, threadRec)
	if err != nil {
		return nil, err
	}
	if params.BrandID != "" && threadRec.BrandID != "" && brandID != threadRec.BrandID {
		return nil, exitcode.WithHint(
			exitcode.Usage,
			fmt.Sprintf("thread %q is bound to brand %s, cannot switch to brand %s",
				threadRec.ThreadID, threadRec.BrandID, brandID),
			"omit --brand to reuse the thread's brand, or omit --thread to start a new thread",
		)
	}
	threadRec.BrandID = brandID

	runID := params.RunID
	if runID == "" {
		runID = state.NewPrefixedID("run")
	}
	idemKey := params.IdempotencyKey
	if idemKey == "" {
		idemKey = state.NewPrefixedID("idem")
	}

	userMsg := state.Message{
		ID:      state.NewPrefixedID("msg"),
		Role:    "user",
		Content: params.Question,
	}
	reqMessages := make([]client.AgentMessage, 0, len(threadRec.Messages)+1)
	for _, m := range threadRec.Messages {
		reqMessages = append(reqMessages, client.AgentMessage{
			ID:      m.ID,
			Role:    m.Role,
			Content: m.Content,
		})
	}
	reqMessages = append(reqMessages, client.AgentMessage{
		ID:      userMsg.ID,
		Role:    userMsg.Role,
		Content: userMsg.Content,
	})

	startedAt := time.Now().UTC()
	created, err := s.Client.CreateAgentRun(ctx, client.CreateAgentRunRequest{
		ThreadID:        threadRec.ThreadID,
		RunID:           runID,
		ProtocolVersion: client.ProtocolVersionAGUI,
		ForwardedProps:  client.AgentForwardedProps{BrandID: brandID},
		Messages:        reqMessages,
	}, idemKey)
	if err != nil {
		return nil, err
	}

	runData := created.Data
	if runData.ConversationID != "" {
		threadRec.ConversationID = runData.ConversationID
	}
	// Record the pending turn immediately so async runs or interrupted sessions can sync cleanly later.
	threadRec.PendingTurn = &state.PendingTurn{
		RunID:       runData.RunID,
		UserMessage: userMsg,
	}
	threadRec.UpdatedAt = time.Now().UTC()
	if serr := s.State.SaveThread(threadRec); serr != nil {
		warn(params.Callbacks, "save local thread state: %v", serr)
	}

	if params.Async {
		receipt := s.buildReceipt(runData, threadRec.ThreadID, nil, 0, startedAt, time.Time{})
		s.persistReceipt(receipt, params.SaveReceipt, params.Callbacks)
		return &Outcome{Receipt: receipt, Run: runData}, nil
	}

	return s.followAndFinalize(ctx, followParams{
		runID:          runData.RunID,
		threadID:       threadRec.ThreadID,
		initialRun:     runData,
		startedAt:      startedAt,
		saveReceipt:    params.SaveReceipt,
		cancelOnSignal: true,
		callbacks:      params.Callbacks,
	}), nil
}

// Wait follows an existing run until completion and commits any matching pending local thread turn.
func (s *Service) Wait(ctx context.Context, params WaitParams) (*Outcome, error) {
	startedAt := time.Now().UTC()
	initial, err := s.Client.GetAgentRun(ctx, params.RunID)
	if err != nil {
		return nil, err
	}
	threadID := deref(initial.Data.ThreadID)
	if initial.Data.IsTerminal() {
		receipt := s.buildReceipt(initial.Data, threadID, nil, 0, startedAt, time.Now().UTC())
		s.syncPendingTurn(threadID, initial.Data, receipt.Answer, params.Callbacks)
		s.persistReceipt(receipt, params.SaveReceipt, params.Callbacks)
		return &Outcome{
			Receipt: receipt,
			Run:     initial.Data,
			Err:     terminalError(initial.Data, nil),
		}, nil
	}

	return s.followAndFinalize(ctx, followParams{
		runID:          initial.Data.RunID,
		threadID:       threadID,
		afterCursor:    params.AfterCursor,
		initialRun:     initial.Data,
		startedAt:      startedAt,
		saveReceipt:    params.SaveReceipt,
		cancelOnSignal: params.CancelOnSignal,
		callbacks:      params.Callbacks,
	}), nil
}

// Get fetches a run snapshot and commits any matching pending local thread turn once terminal.
func (s *Service) Get(ctx context.Context, runID string) (client.AgentRun, error) {
	resp, err := s.Client.GetAgentRun(ctx, runID)
	if err != nil {
		return client.AgentRun{}, err
	}
	if resp.Data.IsTerminal() {
		s.syncPendingTurn(deref(resp.Data.ThreadID), resp.Data, deref(resp.Data.Answer), Callbacks{})
	}
	return resp.Data, nil
}

// Cancel requests cancellation for runID and clears any matching pending turn once canceled.
func (s *Service) Cancel(ctx context.Context, runID string) (client.AgentRun, error) {
	resp, err := s.Client.CancelAgentRun(ctx, runID)
	if err != nil {
		return client.AgentRun{}, err
	}
	if resp.Data.IsTerminal() {
		s.syncPendingTurn(deref(resp.Data.ThreadID), resp.Data, "", Callbacks{})
	}
	return resp.Data, nil
}

func (s *Service) prepareThread(
	ctx context.Context,
	threadID string,
) (*state.ThreadRecord, error) {
	if threadID == "" {
		return &state.ThreadRecord{
			ThreadID: state.NewPrefixedID("thr"),
			Profile:  s.Resolved.Profile,
			BaseURL:  s.Resolved.BaseURL,
		}, nil
	}
	rec, err := s.State.LoadThread(s.Resolved.Profile, threadID)
	if errors.Is(err, state.ErrThreadNotFound) {
		return nil, exitcode.WithHint(
			exitcode.Usage,
			fmt.Sprintf("local history for thread %q not found in profile %q", threadID, s.Resolved.Profile),
			"start a new thread without --thread, or specify a thread created by this CLI profile",
		)
	}
	if err != nil {
		return nil, err
	}
	if rec.PendingTurn != nil {
		if err := s.reconcilePendingTurn(ctx, rec); err != nil {
			return nil, err
		}
	}
	return rec, nil
}

// reconcilePendingTurn synchronizes a prior async turn before continuing the same thread.
func (s *Service) reconcilePendingTurn(ctx context.Context, rec *state.ThreadRecord) error {
	pending := rec.PendingTurn
	snap, err := s.Client.GetAgentRun(ctx, pending.RunID)
	if err != nil {
		return err
	}
	if !snap.Data.IsTerminal() {
		return exitcode.WithHint(
			exitcode.Usage,
			fmt.Sprintf("thread %q still has an active run %s", rec.ThreadID, pending.RunID),
			fmt.Sprintf("run `answerbit runs wait %s` or `answerbit runs cancel %s` first",
				pending.RunID, pending.RunID),
		)
	}
	answer := ""
	if snap.Data.Status == client.RunStatusCompleted {
		answer = deref(snap.Data.Answer)
	}
	if err := s.State.CommitPendingTurn(
		rec.Profile, rec.ThreadID, pending.RunID, snap.Data.ConversationID, answer,
	); err != nil {
		return err
	}
	refreshed, err := s.State.LoadThread(rec.Profile, rec.ThreadID)
	if err != nil {
		return err
	}
	*rec = *refreshed
	return nil
}

func (s *Service) resolveBrandID(
	ctx context.Context,
	explicitBrand string,
	threadRec *state.ThreadRecord,
) (string, error) {
	if explicitBrand != "" {
		return s.resolveBrandSelector(ctx, explicitBrand)
	}
	if threadRec != nil && threadRec.BrandID != "" {
		return threadRec.BrandID, nil
	}
	if s.Resolved.DefaultBrandID != "" {
		return s.resolveBrandSelector(ctx, s.Resolved.DefaultBrandID)
	}

	ws, err := s.Client.GetWorkspace(ctx)
	if err != nil {
		return "", err
	}
	switch len(ws.Data.Brands) {
	case 0:
		return "", exitcode.New(exitcode.Auth, "no accessible brands found for the current OpenAPI key")
	case 1:
		return ws.Data.Brands[0].ID, nil
	default:
		return "", multipleBrandsError(ws.Data.Brands, "multiple brands are accessible")
	}
}

// resolveBrandSelector accepts either an exact numeric brand ID or a unique brand name/alias
// resolved against GET /api/v1/workspace.
func (s *Service) resolveBrandSelector(ctx context.Context, selector string) (string, error) {
	raw := strings.TrimSpace(selector)
	if raw == "" || isAllDigits(raw) {
		return raw, nil
	}
	ws, err := s.Client.GetWorkspace(ctx)
	if err != nil {
		// Fall back to raw selector when workspace metadata is unavailable (e.g. minimal mocks).
		return raw, nil //nolint:nilerr // Intentional fallback when workspace lookup fails.
	}
	for _, b := range ws.Data.Brands {
		if b.ID == raw {
			return b.ID, nil
		}
	}
	needle := strings.ToLower(raw)
	var exact []client.WorkspaceBrand
	var partial []client.WorkspaceBrand
	for _, b := range ws.Data.Brands {
		name := strings.ToLower(strings.TrimSpace(b.Name))
		alias := ""
		if b.Alias != nil {
			alias = strings.ToLower(strings.TrimSpace(*b.Alias))
		}
		if name == needle || (alias != "" && alias == needle) {
			exact = append(exact, b)
			continue
		}
		if strings.Contains(name, needle) || (alias != "" && strings.Contains(alias, needle)) {
			partial = append(partial, b)
		}
	}
	if len(exact) == 1 {
		return exact[0].ID, nil
	}
	if len(exact) > 1 {
		return "", multipleBrandsError(exact, fmt.Sprintf("brand name %q matched multiple brands", raw))
	}
	if len(partial) == 1 {
		return partial[0].ID, nil
	}
	if len(partial) > 1 {
		return "", multipleBrandsError(partial, fmt.Sprintf("brand selector %q is ambiguous", raw))
	}
	return "", exitcode.WithHint(
		exitcode.Usage,
		fmt.Sprintf("brand %q not found in accessible workspace brands", raw),
		"run `answerbit workspace --query <name>` to list accessible brand IDs and names",
	)
}

func multipleBrandsError(brands []client.WorkspaceBrand, prefix string) error {
	limit := min(len(brands), maxListedBrands)
	choices := make([]string, 0, limit)
	for _, b := range brands[:limit] {
		choices = append(choices, fmt.Sprintf("%s (%s)", b.ID, b.Name))
	}
	summary := strings.Join(choices, ", ")
	if extra := len(brands) - limit; extra > 0 {
		summary = fmt.Sprintf("%s, and %d more", summary, extra)
	}
	return exitcode.WithHint(
		exitcode.Usage,
		fmt.Sprintf("%s (%s); specify --brand", prefix, summary),
		"pass --brand <brand_id_or_name>, set ANSWERBIT_BRAND_ID, or run `answerbit workspace`",
	)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

type followParams struct {
	runID          string
	threadID       string
	afterCursor    int64
	initialRun     client.AgentRun
	startedAt      time.Time
	saveReceipt    string
	cancelOnSignal bool
	callbacks      Callbacks
}

func (s *Service) followAndFinalize(ctx context.Context, params followParams) *Outcome {
	acc := agui.NewAccumulator()
	lastCursor, _, followErr := s.Client.FollowAgentRun(ctx, params.runID, client.FollowOptions{
		AfterCursor: params.afterCursor,
		OnFrame: func(frame agui.Frame) error {
			acc.Apply(frame)
			if params.callbacks.OnFrame != nil {
				params.callbacks.OnFrame(frame)
			}
			if frame.Event.Type == agui.EventTextMessageContent &&
				frame.Event.SubagentRunID == "" &&
				frame.Event.Delta != "" &&
				params.callbacks.OnTextDelta != nil {
				params.callbacks.OnTextDelta(frame.Event.Delta)
			}
			return nil
		},
		OnReconnect: params.callbacks.OnReconnect,
	})

	finalRun := params.initialRun
	if finalRun.RunID == "" {
		finalRun.RunID = params.runID
	}

	if ctx.Err() != nil && params.cancelOnSignal {
		if params.callbacks.OnInfo != nil {
			params.callbacks.OnInfo("interrupt received; canceling run %s...", params.runID)
		}
		cancelCtx, cancel := context.WithTimeout(context.Background(), cancelGracePeriod)
		defer cancel()
		if canceled, cerr := s.Client.CancelAgentRun(cancelCtx, params.runID); cerr == nil {
			finalRun = canceled.Data
		} else {
			warn(params.callbacks, "cancel request failed: %v", cerr)
		}
		receipt := s.buildReceipt(finalRun, params.threadID, acc, lastCursor, params.startedAt, time.Now().UTC())
		s.syncPendingTurn(receipt.ThreadID, finalRun, "", params.callbacks)
		s.persistReceipt(receipt, params.saveReceipt, params.callbacks)
		return &Outcome{
			Receipt: receipt,
			Run:     finalRun,
			Err:     exitcode.Wrap(exitcode.Canceled, "run canceled", ctx.Err()),
		}
	}

	snapCtx, cancel := context.WithTimeout(context.Background(), cancelGracePeriod)
	defer cancel()
	if snap, err := s.Client.GetAgentRun(snapCtx, params.runID); err == nil {
		finalRun = snap.Data
	}

	receipt := s.buildReceipt(finalRun, params.threadID, acc, lastCursor, params.startedAt, time.Now().UTC())
	if finalRun.IsTerminal() {
		answer := ""
		if finalRun.Status == client.RunStatusCompleted {
			answer = receipt.Answer
		}
		s.syncPendingTurn(receipt.ThreadID, finalRun, answer, params.callbacks)
	}
	s.persistReceipt(receipt, params.saveReceipt, params.callbacks)

	runErr := terminalError(finalRun, acc)
	if followErr != nil && !finalRun.IsTerminal() {
		runErr = followErr
	}
	return &Outcome{
		Receipt: receipt,
		Run:     finalRun,
		Err:     runErr,
	}
}

func (s *Service) syncPendingTurn(threadID string, run client.AgentRun, answer string, cb Callbacks) {
	if threadID == "" {
		return
	}
	if err := s.State.CommitPendingTurn(
		s.Resolved.Profile, threadID, run.RunID, run.ConversationID, answer,
	); err != nil {
		warn(cb, "commit local thread state: %v", err)
	}
}

func (s *Service) persistReceipt(receipt *state.RunReceipt, explicitPath string, cb Callbacks) {
	if _, err := s.State.SaveReceipt(receipt); err != nil {
		warn(cb, "save receipt: %v", err)
	}
	if explicitPath != "" {
		if err := state.WriteReceiptToPath(explicitPath, receipt); err != nil {
			warn(cb, "write receipt %s: %v", explicitPath, err)
		}
	}
}

func (s *Service) buildReceipt(
	run client.AgentRun,
	fallbackThreadID string,
	acc *agui.Accumulator,
	lastCursor int64,
	startedAt time.Time,
	finishedAt time.Time,
) *state.RunReceipt {
	threadID := fallbackThreadID
	if run.ThreadID != nil && *run.ThreadID != "" {
		threadID = *run.ThreadID
	} else if acc != nil && acc.ThreadID != "" {
		threadID = acc.ThreadID
	}

	answer := ""
	if run.Answer != nil && *run.Answer != "" {
		answer = *run.Answer
	} else if acc != nil {
		answer = acc.Answer()
	}

	errorCode := ""
	if run.ErrorCode != nil && *run.ErrorCode != "" {
		errorCode = *run.ErrorCode
	} else if acc != nil && acc.RunErrorCode != "" {
		errorCode = acc.RunErrorCode
	}

	credits := run.ConfirmedCredits
	var (
		toolsUsed []string
		usage     *state.TokenUsage
	)
	if acc != nil {
		toolsUsed = acc.ToolsUsed()
		if acc.LastCursor > lastCursor {
			lastCursor = acc.LastCursor
		}
		if credits == nil {
			credits = acc.ConfirmedCredits()
		}
		if u := acc.Usage(); u != nil {
			usage = &state.TokenUsage{
				InputTokens:       u.InputTokens,
				OutputTokens:      u.OutputTokens,
				CachedInputTokens: u.CachedInputTokens,
				TotalTokens:       u.TotalTokens,
			}
		}
	}

	receipt := &state.RunReceipt{
		RunID:            run.RunID,
		ThreadID:         threadID,
		ConversationID:   run.ConversationID,
		BrandID:          run.BrandID,
		Status:           run.Status,
		Answer:           answer,
		ErrorCode:        errorCode,
		ConfirmedCredits: credits,
		Usage:            usage,
		ToolsUsed:        toolsUsed,
		LastCursor:       lastCursor,
		Profile:          s.Resolved.Profile,
		BaseURL:          s.Resolved.BaseURL,
		StartedAt:        startedAt,
	}
	if !finishedAt.IsZero() {
		ts := finishedAt
		receipt.FinishedAt = &ts
		receipt.DurationMS = finishedAt.Sub(startedAt).Milliseconds()
	}
	return receipt
}

func terminalError(run client.AgentRun, acc *agui.Accumulator) error {
	if acc != nil && acc.RunErrorCode != "" {
		msg := acc.RunErrorMessage
		if msg == "" {
			msg = fmt.Sprintf("agent run failed (%s)", acc.RunErrorCode)
		}
		return exitcode.New(client.MapRunErrorCode(acc.RunErrorCode), msg)
	}
	switch run.Status {
	case client.RunStatusCompleted:
		return nil
	case client.RunStatusCancelled:
		return exitcode.New(exitcode.Canceled, fmt.Sprintf("agent run %s was cancelled", run.RunID))
	case client.RunStatusFailed:
		code := deref(run.ErrorCode)
		msg := fmt.Sprintf("agent run %s failed", run.RunID)
		if code != "" {
			msg = fmt.Sprintf("agent run %s failed (%s)", run.RunID, code)
		}
		return exitcode.New(client.MapRunErrorCode(code), msg)
	default:
		return nil
	}
}

func warn(cb Callbacks, format string, args ...any) {
	if cb.OnWarn != nil {
		cb.OnWarn(format, args...)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
