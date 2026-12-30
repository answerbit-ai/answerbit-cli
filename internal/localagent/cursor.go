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

// cursorBackend drives Cursor Agent CLI (`cursor-agent -p --output-format stream-json --yolo`),
// delivering the prompt over stdin to avoid argv limits (aligned with Multica's cursor.go).
type cursorBackend struct {
	executable string
}

func (b *cursorBackend) Provider() string { return ProviderCursor }

func (b *cursorBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
	args := []string{
		"-p",
		"--output-format", "stream-json",
	}
	if opts.PermissionMode != "read_only" && opts.PermissionMode != "plan" {
		args = append(args, "--yolo")
	}
	if opts.Cwd != "" {
		args = append(args, "--workspace", opts.Cwd)
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if opts.ResumeSessionID != "" {
		args = append(args, "--resume", opts.ResumeSessionID)
	}

	cmd := exec.CommandContext(ctx, b.executable, args...)
	configureProcessGroup(cmd)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("cursor stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("cursor stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderrBuf, max: 16 << 10}

	startedAt := time.Now()
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start cursor-agent: %w", err)
	}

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
					switch typ, _ := ev["type"].(string); typ {
					case "system":
						msgCh <- Message{Type: "status", Content: "initialized", SessionID: sessionID}
					case "assistant":
						extractAssistantBlocks(ev, msgCh, &finalText)
					case "tool_call":
						if tc, ok := ev["tool_call"].(map[string]any); ok {
							for name := range tc {
								msgCh <- Message{Type: "tool-use", Tool: name}
								break
							}
						}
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
