package agui

import (
	"context"
	"strings"
	"testing"
)

func TestParseSSEAndAccumulator(t *testing.T) {
	stream := strings.Join([]string{
		": keep-alive",
		"",
		"id: 10",
		`data: {"type":"RUN_STARTED","threadId":"thr_1","runId":"run_1","protocolVersion":"1.0"}`,
		"",
		"id: 11",
		`data: {"type":"TOOL_CALL_START","toolCallId":"tc_1","toolCallName":"get_brand_overview"}`,
		"",
		"id: 12",
		`data: {"type":"TEXT_MESSAGE_CONTENT","messageId":"m_sub","delta":"internal subagent text","subagentRunId":"sub_1"}`,
		"",
		"id: 13",
		`data: {"type":"TEXT_MESSAGE_CONTENT","messageId":"m_1","delta":"Hello "}`,
		"",
		"id: 14",
		`data: {"type":"TEXT_MESSAGE_CONTENT","messageId":"m_1","delta":"world!"}`,
		"",
		"id: 15",
		`data: {"type":"ACTIVITY_SNAPSHOT","messageId":"act_1","activityType":"TOOL_PROGRESS","content":{"toolCallId":"tc_1","operation":"query_metrics","status":"running","completed":3,"total":5,"unit":"platforms"}}`,
		"",
		"id: 16",
		`data: {"type":"SUBAGENT_FINISHED","subagentRunId":"sub_1","outcome":{"type":"success"}}`,
		"",
		"id: 17",
		`data: {"type":"RUN_FINISHED","threadId":"thr_1","runId":"run_1","outcome":{"type":"success"},"result":{"confirmed_credits":11},"usage":[{"inputTokens":100,"outputTokens":20,"cachedInputTokens":50,"totalTokens":120},{"inputTokens":40,"outputTokens":10,"totalTokens":50}]}`,
		"",
	}, "\r\n")

	acc := NewAccumulator()
	var (
		sawProgress     bool
		finishedOutcome string
	)
	err := ParseSSE(context.Background(), strings.NewReader(stream), func(frame Frame) error {
		acc.Apply(frame)
		if prog, ok := frame.Event.DecodeToolProgress(); ok {
			if prog.Operation == "query_metrics" && prog.Completed == 3 && prog.Total == 5 {
				sawProgress = true
			}
		}
		if frame.Event.Type == EventRunFinished {
			finishedOutcome = frame.Event.OutcomeType()
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ParseSSE failed: %v", err)
	}
	if !sawProgress {
		t.Fatal("expected TOOL_PROGRESS snapshot to decode")
	}
	if finishedOutcome != "success" {
		t.Fatalf("expected object outcome type \"success\", got %q", finishedOutcome)
	}
	if acc.LastCursor != 17 || !acc.Terminal || !acc.Finished {
		t.Fatalf("unexpected accumulator terminal state: %+v", acc)
	}
	if credits := acc.ConfirmedCredits(); credits == nil || *credits != 11 {
		t.Fatalf("expected confirmed_credits=11 from RUN_FINISHED, got %v", credits)
	}
	usage := acc.Usage()
	if usage == nil || usage.InputTokens != 140 || usage.OutputTokens != 30 ||
		usage.CachedInputTokens != 50 || usage.TotalTokens != 170 {
		t.Fatalf("unexpected aggregated token usage: %+v", usage)
	}
	if got := acc.Answer(); got != "Hello world!" {
		t.Fatalf("expected top-level answer only, got %q", got)
	}
	tools := acc.ToolsUsed()
	if len(tools) != 1 || tools[0] != "get_brand_overview" {
		t.Fatalf("unexpected tools used: %v", tools)
	}
}

func TestAccumulatorRunError(t *testing.T) {
	stream := "id: 21\ndata: {\"type\":\"RUN_ERROR\",\"runId\":\"run_2\",\"code\":\"ACCESS_REVOKED\",\"message\":\"access revoked\"}\n\n"
	acc := NewAccumulator()
	if err := ParseSSE(context.Background(), strings.NewReader(stream), func(frame Frame) error {
		acc.Apply(frame)
		return nil
	}); err != nil {
		t.Fatalf("ParseSSE failed: %v", err)
	}
	if !acc.Terminal || acc.Finished {
		t.Fatalf("expected terminal error state, got %+v", acc)
	}
	if acc.RunErrorCode != "ACCESS_REVOKED" || acc.RunErrorMessage != "access revoked" {
		t.Fatalf("unexpected error fields: code=%q msg=%q", acc.RunErrorCode, acc.RunErrorMessage)
	}
}
