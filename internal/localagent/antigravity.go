package localagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const defaultAntigravityPrintTimeout = 30 * time.Minute

var agyConversationRe = regexp.MustCompile(
	`conversation=([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`,
)

type agyStreamEvent struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	StepUpdate     *struct {
		ConversationID string `json:"conversation_id"`
		StepIndex      int    `json:"step_index"`
		State          string `json:"state"`
		StepType       string `json:"step_type"`
		TextDelta      string `json:"text_delta"`
		ToolName       string `json:"tool_name"`
	} `json:"step_update"`
	Result *struct {
		ConversationID string          `json:"conversation_id"`
		Status         string          `json:"status"`
		Response       string          `json:"response"`
		Error          string          `json:"error"`
		Usage          json.RawMessage `json:"usage"`
	} `json:"result"`
}

// antigravityBackend drives Antigravity CLI (`agy`) via its native `--output-format stream-json`
// protocol, explicitly setting `--print-timeout` and capturing conversation UUID from stdout
// or `--log-file` (aligned with Multica's antigravity.go).
type antigravityBackend struct {
	executable string
}

func (b *antigravityBackend) Provider() string { return ProviderAntigravity }

func (b *antigravityBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
	logFile, err := os.CreateTemp("", "answerbit-agy-*.log")
	if err != nil {
		return nil, fmt.Errorf("create agy temp log file: %w", err)
	}
	logPath := logFile.Name()
	_ = logFile.Close()

	printTimeout := opts.Timeout
	if printTimeout <= 0 {
		printTimeout = defaultAntigravityPrintTimeout
	}

	args := []string{
		"-p", prompt,
		"--output-format", "stream-json",
		"--print-timeout", printTimeout.String(),
		"--log-file", logPath,
	}
	if opts.PermissionMode != "read_only" && opts.PermissionMode != "plan" {
		args = append(args, "--dangerously-skip-permissions")
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if opts.ResumeSessionID != "" {
		args = append(args, "--conversation", opts.ResumeSessionID)
	}
	if opts.Cwd != "" {
		args = append(args, "--add-dir", filepath.Clean(opts.Cwd))
	}

	cmd := exec.CommandContext(ctx, b.executable, args...)
	configureProcessGroup(cmd)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = os.Remove(logPath)
		return nil, fmt.Errorf("agy stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderrBuf, max: 16 << 10}

	startedAt := time.Now()
	if err := cmd.Start(); err != nil {
		_ = os.Remove(logPath)
		return nil, fmt.Errorf("start agy: %w", err)
	}

	msgCh := make(chan Message, 64)
	resCh := make(chan Result, 1)

	go func() {
		defer close(resCh)
		defer close(msgCh)
		defer func() { _ = os.Remove(logPath) }()

		stopWatch := watchCancellation(ctx, cmd)
		defer stopWatch()

		var (
			streamedText strings.Builder
			sessionID    string
			usageRaw     json.RawMessage
			resultText   string
			resultError  string
			resultStatus string
		)

		reader := bufio.NewReaderSize(stdout, 128*1024)
		for {
			line, readErr := reader.ReadString('\n')
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				var ev agyStreamEvent
				if err := json.Unmarshal([]byte(trimmed), &ev); err == nil && ev.Event != "" {
					if ev.ConversationID != "" {
						sessionID = ev.ConversationID
					}
					switch ev.Event {
					case "init":
						msgCh <- Message{Type: "status", Content: "initialized", SessionID: sessionID}
					case "step_update":
						if ev.StepUpdate != nil {
							if ev.StepUpdate.ConversationID != "" {
								sessionID = ev.StepUpdate.ConversationID
							}
							if ev.StepUpdate.StepType == "agent_response" && ev.StepUpdate.TextDelta != "" {
								streamedText.WriteString(ev.StepUpdate.TextDelta)
								msgCh <- Message{Type: "text", Content: ev.StepUpdate.TextDelta}
							} else if ev.StepUpdate.ToolName != "" && ev.StepUpdate.State == "ACTIVE" {
								msgCh <- Message{Type: "tool-use", Tool: ev.StepUpdate.ToolName}
							}
						}
					case "result":
						if ev.Result != nil {
							if ev.Result.ConversationID != "" {
								sessionID = ev.Result.ConversationID
							}
							resultStatus = ev.Result.Status
							resultText = ev.Result.Response
							resultError = ev.Result.Error
							if len(ev.Result.Usage) > 0 && string(ev.Result.Usage) != "null" {
								usageRaw = ev.Result.Usage
							}
						}
					}
				} else {
					if streamedText.Len() > 0 {
						streamedText.WriteByte('\n')
					}
					streamedText.WriteString(trimmed)
				}
			}
			if readErr != nil {
				break
			}
		}

		waitErr := cmd.Wait()
		if sessionID == "" {
			sessionID = extractAgyConversationID(logPath)
		}
		output := strings.TrimSpace(resultText)
		if output == "" {
			output = strings.TrimSpace(streamedText.String())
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
		case resultError != "" || (resultStatus != "" && resultStatus != "SUCCESS" && resultStatus != "completed"):
			res.Status = "failed"
			res.ErrorCode = "provider_error"
			if resultError != "" {
				res.Error = resultError
			} else {
				res.Error = fmt.Sprintf("agy finished with status %q", resultStatus)
			}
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

func extractAgyConversationID(logPath string) string {
	raw, err := os.ReadFile(logPath)
	if err != nil {
		return ""
	}
	matches := agyConversationRe.FindAllStringSubmatch(string(raw), -1)
	if len(matches) == 0 {
		return ""
	}
	return matches[len(matches)-1][1]
}
