package localagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// streamJSONBackend drives Claude Code and CodeBuddy CLIs using their native
// `-p --output-format stream-json --verbose --permission-mode bypassPermissions`
// protocol (aligned with Multica's claude.go and codebuddy.go).
type streamJSONBackend struct {
	provider   string
	executable string
}

func (b *streamJSONBackend) Provider() string { return b.provider }

func (b *streamJSONBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
	permMode := "bypassPermissions"
	if opts.PermissionMode == "plan" || opts.PermissionMode == "read_only" {
		permMode = "plan"
	}
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--permission-mode", permMode,
	}
	if b.provider == ProviderCodeBuddy {
		// CodeBuddy requires one argument per disallowed tool (variadic flag).
		args = append(args, "--disallowedTools", "AskUserQuestion", "EnterPlanMode", "ExitPlanMode")
	} else {
		args = append(args, "--disallowedTools", "AskUserQuestion")
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if b.provider == ProviderClaude && opts.ReasoningEffort != "" {
		args = append(args, "--effort", opts.ReasoningEffort)
	}
	if opts.MCPConfigPath != "" {
		args = append(args, "--mcp-config", opts.MCPConfigPath)
	}
	if opts.ResumeSessionID != "" {
		args = append(args, "--resume", opts.ResumeSessionID)
	}

	cmd := exec.CommandContext(ctx, b.executable, args...)
	configureProcessGroup(cmd)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	// Scrub nested Claude Code session env vars so running inside Claude Code never fails.
	cmd.Env = scrubbedEnv([]string{"CLAUDECODE"}, []string{"CLAUDECODE_"})

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("%s stdin pipe: %w", b.provider, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("%s stdout pipe: %w", b.provider, err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderrBuf, max: 16 << 10}

	startedAt := time.Now()
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start %s: %w", b.provider, err)
	}

	// Write prompt on stdin in a separate goroutine to avoid pipe deadlocks on large prompts.
	go func() {
		_, _ = io.WriteString(stdin, prompt)
		_ = stdin.Close()
	}()

	msgCh := make(chan Message, 64)
	resCh := make(chan Result, 1)

	go func() {
		defer close(resCh)
		defer close(msgCh)

		stopWatch := watchCancellation(ctx, cmd)
		defer stopWatch()

		var (
			finalText  strings.Builder
			sessionID  string
			usageRaw   json.RawMessage
			isError    bool
			resultText string
		)

		reader := bufio.NewReaderSize(stdout, 128*1024)
		for {
			line, readErr := reader.ReadString('\n')
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				var ev map[string]any
				if err := json.Unmarshal([]byte(trimmed), &ev); err == nil {
					if sid, _ := ev["session_id"].(string); sid != "" && sessionID == "" {
						sessionID = sid
					}
					typ, _ := ev["type"].(string)
					switch typ {
					case "system":
						msgCh <- Message{Type: "status", Content: "initialized", SessionID: sessionID}
					case "assistant":
						extractAssistantBlocks(ev, msgCh, &finalText)
					case "result":
						if sid, _ := ev["session_id"].(string); sid != "" {
							sessionID = sid
						}
						if rt, _ := ev["result"].(string); rt != "" {
							resultText = rt
						}
						if ie, _ := ev["is_error"].(bool); ie {
							isError = true
						}
						if u, ok := ev["usage"]; ok {
							if encoded, err := json.Marshal(u); err == nil {
								usageRaw = encoded
							}
						}
					}
				}
			}
			if readErr != nil {
				break
			}
		}

		waitErr := cmd.Wait()
		output := strings.TrimSpace(resultText)
		if output == "" {
			output = strings.TrimSpace(finalText.String())
		}
		res := Result{
			Status:     "completed",
			Output:     output,
			SessionID:  sessionID,
			Usage:      usageRaw,
			DurationMS: time.Since(startedAt).Milliseconds(),
		}
		switch {
		case ctx.Err() != nil:
			res.Status = "cancelled"
			res.ErrorCode = "cancelled"
			res.Error = ctx.Err().Error()
		case isError:
			res.Status = "failed"
			res.ErrorCode = "provider_error"
			res.Error = output
		case waitErr != nil:
			res.Status = "failed"
			res.ErrorCode = "process_exit"
			if tail := strings.TrimSpace(stderrBuf.String()); tail != "" {
				res.Error = fmt.Sprintf("%v: %s", waitErr, tail)
			} else {
				res.Error = waitErr.Error()
			}
		}
		resCh <- res
	}()

	return &Session{Messages: msgCh, Result: resCh}, nil
}

func extractAssistantBlocks(ev map[string]any, msgCh chan<- Message, finalText *strings.Builder) {
	msgObj, _ := ev["message"].(map[string]any)
	if msgObj == nil {
		return
	}
	blocks, _ := msgObj["content"].([]any)
	for _, raw := range blocks {
		block, _ := raw.(map[string]any)
		if block == nil {
			continue
		}
		switch btype, _ := block["type"].(string); btype {
		case "text":
			if txt, _ := block["text"].(string); txt != "" {
				finalText.Reset()
				finalText.WriteString(txt)
				msgCh <- Message{Type: "text", Content: txt}
			}
		case "tool_use":
			name, _ := block["name"].(string)
			callID, _ := block["id"].(string)
			var inputRaw json.RawMessage
			if inp, ok := block["input"]; ok {
				if b, err := json.Marshal(inp); err == nil {
					inputRaw = b
				}
			}
			msgCh <- Message{
				Type:   "tool-use",
				Tool:   name,
				CallID: callID,
				Data:   inputRaw,
			}
		}
	}
}
