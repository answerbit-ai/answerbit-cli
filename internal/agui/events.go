// Package agui parses AG-UI Server-Sent Event streams and tracks run execution state.
package agui

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Standard AG-UI event type constants emitted by Answerbit Agent API.
const (
	EventRunStarted              = "RUN_STARTED"
	EventRunFinished             = "RUN_FINISHED"
	EventRunError                = "RUN_ERROR"
	EventStepStarted             = "STEP_STARTED"
	EventStepFinished            = "STEP_FINISHED"
	EventTextMessageStart        = "TEXT_MESSAGE_START"
	EventTextMessageContent      = "TEXT_MESSAGE_CONTENT"
	EventTextMessageEnd          = "TEXT_MESSAGE_END"
	EventReasoningStart          = "REASONING_START"
	EventReasoningMessageStart   = "REASONING_MESSAGE_START"
	EventReasoningMessageContent = "REASONING_MESSAGE_CONTENT"
	EventReasoningMessageEnd     = "REASONING_MESSAGE_END"
	EventReasoningEnd            = "REASONING_END"
	EventToolCallStart           = "TOOL_CALL_START"
	EventToolCallArgs            = "TOOL_CALL_ARGS"
	EventToolCallEnd             = "TOOL_CALL_END"
	EventToolCallResult          = "TOOL_CALL_RESULT"
	EventSubagentStarted         = "SUBAGENT_STARTED"
	EventSubagentFinished        = "SUBAGENT_FINISHED"
	EventSubagentError           = "SUBAGENT_ERROR"
	EventActivitySnapshot        = "ACTIVITY_SNAPSHOT"
	EventActivityDelta           = "ACTIVITY_DELTA"
)

// ActivityTypeToolProgress identifies structured tool execution progress snapshots.
const ActivityTypeToolProgress = "TOOL_PROGRESS"

// ErrDecode indicates an AG-UI SSE event payload could not be decoded.
var ErrDecode = errors.New("decode AG-UI SSE event")

// TokenUsage mirrors the AG-UI token usage entry attached to RUN_FINISHED / RUN_ERROR.
type TokenUsage struct {
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	CachedInputTokens int64 `json:"cachedInputTokens,omitempty"`
	TotalTokens       int64 `json:"totalTokens"`
}

// Frame represents a single decoded SSE frame carrying an AG-UI event payload.
type Frame struct {
	Cursor int64
	Raw    json.RawMessage
	Event  Event
}

// Event captures the union of fields emitted across AG-UI event types.
type Event struct {
	Type            string          `json:"type"`
	ThreadID        string          `json:"threadId,omitempty"`
	RunID           string          `json:"runId,omitempty"`
	ProtocolVersion string          `json:"protocolVersion,omitempty"`
	MessageID       string          `json:"messageId,omitempty"`
	Role            string          `json:"role,omitempty"`
	Delta           string          `json:"delta,omitempty"`
	Content         json.RawMessage `json:"content,omitempty"`
	Code            string          `json:"code,omitempty"`
	Message         string          `json:"message,omitempty"`
	Outcome         json.RawMessage `json:"outcome,omitempty"`
	Result          json.RawMessage `json:"result,omitempty"`
	Usage           []TokenUsage    `json:"usage,omitempty"`
	ToolCallID      string          `json:"toolCallId,omitempty"`
	ToolCallName    string          `json:"toolCallName,omitempty"`
	SubagentRunID   string          `json:"subagentRunId,omitempty"`
	SubagentName    string          `json:"name,omitempty"`
	ActivityType    string          `json:"activityType,omitempty"`
	StepName        string          `json:"stepName,omitempty"`
}

// ToolProgress decodes the structured payload of ACTIVITY_SNAPSHOT(TOOL_PROGRESS).
type ToolProgress struct {
	ToolCallID string `json:"toolCallId"`
	Operation  string `json:"operation"`
	Status     string `json:"status"`
	Completed  int64  `json:"completed,omitempty"`
	Total      int64  `json:"total,omitempty"`
	Unit       string `json:"unit,omitempty"`
}

// IsTerminal reports whether the event marks the end of an agent run.
func (e Event) IsTerminal() bool {
	return e.Type == EventRunFinished || e.Type == EventRunError
}

// OutcomeType returns the discriminator from either a string or object outcome payload.
func (e Event) OutcomeType() string {
	if len(e.Outcome) == 0 {
		return ""
	}
	var asString string
	if err := json.Unmarshal(e.Outcome, &asString); err == nil {
		return asString
	}
	var asObj struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(e.Outcome, &asObj); err == nil {
		return asObj.Type
	}
	return ""
}

// ConfirmedCredits extracts result.confirmed_credits when present on RUN_FINISHED.
func (e Event) ConfirmedCredits() (*int64, bool) {
	if len(e.Result) == 0 {
		return nil, false
	}
	var payload struct {
		ConfirmedCredits *int64 `json:"confirmed_credits"`
	}
	if err := json.Unmarshal(e.Result, &payload); err != nil || payload.ConfirmedCredits == nil {
		return nil, false
	}
	return payload.ConfirmedCredits, true
}

// DecodeToolProgress attempts to decode e.Content as a ToolProgress payload.
func (e Event) DecodeToolProgress() (ToolProgress, bool) {
	if e.ActivityType != ActivityTypeToolProgress || len(e.Content) == 0 {
		return ToolProgress{}, false
	}
	var p ToolProgress
	if err := json.Unmarshal(e.Content, &p); err != nil {
		return ToolProgress{}, false
	}
	return p, true
}

// ParseSSE reads Server-Sent Events from r until EOF, handler error, or context cancellation.
func ParseSSE(ctx context.Context, r io.Reader, onFrame func(Frame) error) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var (
		cursor    int64
		dataLines []string
	)

	flush := func() error {
		if len(dataLines) == 0 {
			cursor = 0
			return nil
		}
		payload := strings.Join(dataLines, "\n")
		cur := cursor
		dataLines = dataLines[:0]
		cursor = 0

		var ev Event
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			return fmt.Errorf("%w: %w", ErrDecode, err)
		}
		return onFrame(Frame{
			Cursor: cur,
			Raw:    json.RawMessage(payload),
			Event:  ev,
		})
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read SSE stream: %w", err)
		}
		if line != "" {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if ferr := flush(); ferr != nil {
					return ferr
				}
			case strings.HasPrefix(line, ":"):
				// SSE comment / keep-alive heartbeat.
			case strings.HasPrefix(line, "id:"):
				rawID := strings.TrimSpace(strings.TrimPrefix(line, "id:"))
				if parsed, perr := strconv.ParseInt(rawID, 10, 64); perr == nil && parsed > 0 {
					cursor = parsed
				}
			case strings.HasPrefix(line, "data:"):
				value := strings.TrimPrefix(line, "data:")
				value = strings.TrimPrefix(value, " ")
				dataLines = append(dataLines, value)
			}
		}
		if errors.Is(err, io.EOF) {
			return flush()
		}
	}
}

// Accumulator aggregates observed AG-UI stream state across reconnects.
type Accumulator struct {
	ThreadID        string
	RunID           string
	LastCursor      int64
	Terminal        bool
	Finished        bool
	RunErrorCode    string
	RunErrorMessage string

	answerBuf        strings.Builder
	seenTools        map[string]struct{}
	toolsOrder       []string
	activeTools      map[string]string
	usage            *TokenUsage
	confirmedCredits *int64
}

// NewAccumulator initializes an empty AG-UI stream accumulator.
func NewAccumulator() *Accumulator {
	return &Accumulator{
		seenTools:   make(map[string]struct{}),
		activeTools: make(map[string]string),
	}
}

// Apply updates accumulator state with a single decoded Frame.
func (a *Accumulator) Apply(frame Frame) {
	if frame.Cursor > a.LastCursor {
		a.LastCursor = frame.Cursor
	}
	ev := frame.Event
	if ev.ThreadID != "" {
		a.ThreadID = ev.ThreadID
	}
	if ev.RunID != "" {
		a.RunID = ev.RunID
	}

	switch ev.Type {
	case EventTextMessageContent:
		// Only append top-level assistant output; subagent deltas belong to internal steps.
		if ev.SubagentRunID == "" && ev.Delta != "" {
			a.answerBuf.WriteString(ev.Delta)
		}
	case EventToolCallStart:
		if ev.ToolCallName != "" {
			if _, ok := a.seenTools[ev.ToolCallName]; !ok {
				a.seenTools[ev.ToolCallName] = struct{}{}
				a.toolsOrder = append(a.toolsOrder, ev.ToolCallName)
			}
			if ev.ToolCallID != "" {
				a.activeTools[ev.ToolCallID] = ev.ToolCallName
			}
		}
	case EventToolCallEnd, EventToolCallResult:
		delete(a.activeTools, ev.ToolCallID)
	case EventRunFinished:
		a.Terminal = true
		a.Finished = true
		a.recordUsage(ev.Usage)
		if credits, ok := ev.ConfirmedCredits(); ok {
			val := *credits
			a.confirmedCredits = &val
		}
	case EventRunError:
		a.Terminal = true
		a.RunErrorCode = ev.Code
		a.RunErrorMessage = ev.Message
		a.recordUsage(ev.Usage)
	}
}

func (a *Accumulator) recordUsage(entries []TokenUsage) {
	if len(entries) == 0 {
		return
	}
	var sum TokenUsage
	for _, u := range entries {
		sum.InputTokens += u.InputTokens
		sum.OutputTokens += u.OutputTokens
		sum.CachedInputTokens += u.CachedInputTokens
		sum.TotalTokens += u.TotalTokens
	}
	if sum.TotalTokens == 0 {
		sum.TotalTokens = sum.InputTokens + sum.OutputTokens
	}
	a.usage = &sum
}

// ToolName looks up the tool name recorded for toolCallID.
func (a *Accumulator) ToolName(toolCallID string) string {
	return a.activeTools[toolCallID]
}

// Answer returns the concatenated top-level assistant text observed so far.
func (a *Accumulator) Answer() string {
	return a.answerBuf.String()
}

// ToolsUsed returns the unique tool names invoked during the run in first-seen order.
func (a *Accumulator) ToolsUsed() []string {
	if len(a.toolsOrder) == 0 {
		return nil
	}
	out := make([]string, len(a.toolsOrder))
	copy(out, a.toolsOrder)
	return out
}

// Usage returns the aggregated token usage reported on terminal events, if present.
func (a *Accumulator) Usage() *TokenUsage {
	if a.usage == nil {
		return nil
	}
	cp := *a.usage
	return &cp
}

// ConfirmedCredits returns the confirmed credits embedded in RUN_FINISHED.result, if present.
func (a *Accumulator) ConfirmedCredits() *int64 {
	if a.confirmedCredits == nil {
		return nil
	}
	cp := *a.confirmedCredits
	return &cp
}
