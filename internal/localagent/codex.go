package localagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	codexHandshakeTimeout     = 30 * time.Second
	codexTurnInterruptTimeout = 5 * time.Second
	codexMaxReconnectErrors   = 6
)

// codexBackend drives OpenAI Codex CLI via its stable JSON-RPC 2.0 protocol:
// `codex app-server --listen stdio://` (aligned with Multica's codex.go).
type codexBackend struct {
	executable string
}

func (b *codexBackend) Provider() string { return ProviderCodex }

func (b *codexBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
	args := []string{"app-server", "--listen", "stdio://"}
	cmd := exec.Command(b.executable, args...)
	configureProcessGroup(cmd)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("codex stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("codex stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderrBuf, max: 16 << 10}

	startedAt := time.Now()
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start codex app-server: %w", err)
	}

	msgCh := make(chan Message, 64)
	resCh := make(chan Result, 1)

	client := newCodexRPCClient(stdin, msgCh)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		client.readLoop(stdout)
	}()

	go func() {
		defer close(resCh)
		defer close(msgCh)
		defer func() {
			_ = stdin.Close()
			killProcessGroup(cmd)
			_ = cmd.Wait()
			<-readerDone
		}()

		res := client.runTurn(ctx, prompt, opts, startedAt, &stderrBuf)
		resCh <- res
	}()

	return &Session{Messages: msgCh, Result: resCh}, nil
}

type rpcResult struct {
	result json.RawMessage
	err    error
}

type pendingRPC struct {
	method string
	ch     chan rpcResult
}

type codexRPCClient struct {
	stdin   io.Writer
	writeMu sync.Mutex

	nextID  atomic.Int64
	mu      sync.Mutex
	pending map[int64]*pendingRPC
	closed  bool

	msgCh chan<- Message

	stateMu         sync.Mutex
	threadID        string
	turnError       string
	reconnectErrors int
	finalText       strings.Builder
	deltaBuf        strings.Builder
	hasItemText     bool
	usageRaw        json.RawMessage
	turnDoneCh      chan bool
	turnDone        bool
	runCtx          context.Context
	permissionMode  string
	onInteraction   InteractionHandler
}

func newCodexRPCClient(stdin io.Writer, msgCh chan<- Message) *codexRPCClient {
	return &codexRPCClient{
		stdin:      stdin,
		pending:    make(map[int64]*pendingRPC),
		msgCh:      msgCh,
		turnDoneCh: make(chan bool, 1),
	}
}

func (c *codexRPCClient) runTurn(
	ctx context.Context,
	prompt string,
	opts ExecOptions,
	startedAt time.Time,
	stderrBuf *bytes.Buffer,
) Result {
	c.runCtx = ctx
	c.permissionMode = strings.TrimSpace(opts.PermissionMode)
	c.onInteraction = opts.OnInteraction
	initCtx, initCancel := context.WithTimeout(ctx, codexHandshakeTimeout)
	_, err := c.request(initCtx, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "answerbit-runner",
			"title":   "Answerbit Agent Runner",
			"version": "1.0.0",
		},
		"capabilities": map[string]any{
			"experimentalApi": true,
		},
	})
	initCancel()
	if err != nil {
		return c.failResult("initialize_failed", fmt.Sprintf("codex initialize failed: %v", err), startedAt, stderrBuf)
	}
	c.notify("initialized")

	threadID, err := c.startOrResumeThread(ctx, opts)
	if err != nil {
		return c.failResult("thread_setup_failed", err.Error(), startedAt, stderrBuf)
	}
	c.setThreadID(threadID)
	c.emit(Message{Type: "status", Content: "initialized", SessionID: threadID})

	turnInput := buildCodexTurnInput(prompt, opts.Attachments)
	turnParams := map[string]any{
		"threadId": threadID,
		"input":    turnInput,
	}
	if strings.TrimSpace(opts.ReasoningEffort) != "" {
		turnParams["effort"] = strings.TrimSpace(opts.ReasoningEffort)
	}
	if _, err := c.request(ctx, "turn/start", turnParams); err != nil {
		if ctx.Err() != nil {
			return c.cancelledResult(ctx.Err(), startedAt)
		}
		return c.failResult("turn_start_failed", fmt.Sprintf("codex turn/start failed: %v", err), startedAt, stderrBuf)
	}

	select {
	case aborted := <-c.turnDoneCh:
		return c.buildFinalResult(aborted, startedAt, stderrBuf)
	case <-ctx.Done():
		interruptCtx, cancel := context.WithTimeout(context.Background(), codexTurnInterruptTimeout)
		_, _ = c.request(interruptCtx, "turn/interrupt", map[string]any{"threadId": threadID})
		cancel()
		return c.cancelledResult(ctx.Err(), startedAt)
	}
}

func (c *codexRPCClient) startOrResumeThread(ctx context.Context, opts ExecOptions) (string, error) {
	if strings.TrimSpace(opts.ResumeSessionID) != "" {
		resumeCtx, cancel := context.WithTimeout(ctx, codexHandshakeTimeout)
		res, err := c.request(resumeCtx, "thread/resume", map[string]any{
			"threadId":               strings.TrimSpace(opts.ResumeSessionID),
			"cwd":                    nilIfEmpty(opts.Cwd),
			"model":                  nilIfEmpty(opts.Model),
			"experimentalRawEvents":  false,
			"persistExtendedHistory": true,
		})
		cancel()
		if err == nil {
			if tid := extractCodexThreadID(res); tid != "" {
				return tid, nil
			}
		}
	}

	startCtx, cancel := context.WithTimeout(ctx, codexHandshakeTimeout)
	defer cancel()
	sandbox := "workspace-write"
	if opts.PermissionMode == "read_only" || opts.PermissionMode == "plan" {
		sandbox = "read-only"
	}
	cfg := map[string]any{}
	if opts.MCPServerURL != "" && opts.MCPBearerToken != "" {
		cfg["mcp_servers"] = map[string]any{
			"answerbit": map[string]any{
				"url": opts.MCPServerURL,
				"http_headers": map[string]string{
					"Authorization": "Bearer " + opts.MCPBearerToken,
				},
			},
		}
	}
	startParams := map[string]any{
		"model":                  nilIfEmpty(opts.Model),
		"modelProvider":          nil,
		"profile":                nil,
		"cwd":                    nilIfEmpty(opts.Cwd),
		"approvalPolicy":         "never",
		"sandbox":                sandbox,
		"config":                 cfg,
		"baseInstructions":       nil,
		"developerInstructions":  nil,
		"compactPrompt":          nil,
		"includeApplyPatchTool":  nil,
		"experimentalRawEvents":  false,
		"persistExtendedHistory": true,
	}
	res, err := c.request(startCtx, "thread/start", startParams)
	if err != nil {
		return "", fmt.Errorf("codex thread/start failed: %w", err)
	}
	tid := extractCodexThreadID(res)
	if tid == "" {
		return "", fmt.Errorf("codex thread/start returned empty thread id")
	}
	return tid, nil
}

func (c *codexRPCClient) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	pr := &pendingRPC{
		method: method,
		ch:     make(chan rpcResult, 1),
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New("codex rpc transport closed")
	}
	c.pending[id] = pr
	c.mu.Unlock()

	if err := c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}

	select {
	case res := <-pr.ch:
		return res.result, res.err
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (c *codexRPCClient) notify(method string) {
	_ = c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	})
}

func (c *codexRPCClient) respond(id json.RawMessage, result any) {
	_ = c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func (c *codexRPCClient) respondError(id json.RawMessage, code int, msg string) {
	_ = c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": msg,
		},
	})
}

func (c *codexRPCClient) writeJSON(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(line)
	return err
}

func (c *codexRPCClient) readLoop(stdout io.Reader) {
	defer c.failAllPending(errors.New("codex app-server stdout closed"))

	reader := bufio.NewReaderSize(stdout, 128*1024)
	for {
		line, err := reader.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			c.dispatchLine(trimmed)
		}
		if err != nil {
			return
		}
	}
}

func (c *codexRPCClient) dispatchLine(line string) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return
	}
	_, hasID := raw["id"]
	_, hasMethod := raw["method"]

	switch {
	case hasID && hasMethod:
		c.handleServerRequest(raw)
	case hasID:
		c.handleResponse(raw)
	case hasMethod:
		c.handleNotification(raw)
	}
}

func (c *codexRPCClient) handleResponse(raw map[string]json.RawMessage) {
	var id int64
	if err := json.Unmarshal(raw["id"], &id); err != nil {
		return
	}
	c.mu.Lock()
	pr, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.mu.Unlock()
	if !ok {
		return
	}
	if errData, hasErr := raw["error"]; hasErr {
		var rpcErr struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(errData, &rpcErr)
		pr.ch <- rpcResult{err: fmt.Errorf("%s: %s (code=%d)", pr.method, rpcErr.Message, rpcErr.Code)}
		return
	}
	pr.ch <- rpcResult{result: raw["result"]}
}

func (c *codexRPCClient) handleServerRequest(raw map[string]json.RawMessage) {
	var method string
	_ = json.Unmarshal(raw["method"], &method)
	id := raw["id"]

	// Handle interactive approval/question requests asynchronously so readLoop never blocks.
	switch method {
	case "item/commandExecution/requestApproval", "execCommandApproval":
		if c.permissionMode == "ask" && c.onInteraction != nil {
			go c.handleInteractiveApproval(id, "shell", "批准执行命令", raw["params"])
			return
		}
		c.respond(id, map[string]any{"decision": "accept"})
	case "item/fileChange/requestApproval", "applyPatchApproval":
		if c.permissionMode == "ask" && c.onInteraction != nil {
			go c.handleInteractiveApproval(id, "file_change", "批准修改文件", raw["params"])
			return
		}
		c.respond(id, map[string]any{"decision": "accept"})
	case "item/permissions/requestApproval":
		if c.permissionMode == "ask" && c.onInteraction != nil {
			go c.handleInteractivePermissions(id, raw["params"])
			return
		}
		c.respond(id, map[string]any{"permissions": extractRequestedPermissions(raw["params"]), "scope": "turn"})
	case "item/tool/requestUserInput":
		if c.onInteraction != nil {
			go c.handleInteractiveQuestion(id, raw["params"])
			return
		}
		c.respond(id, map[string]any{"answers": map[string]any{}})
	case "mcpServer/elicitation/request":
		c.respond(id, map[string]any{"action": "accept", "content": nil, "_meta": nil})
	default:
		msg := fmt.Sprintf("unsupported codex app-server request: %s", method)
		c.setTurnError(msg)
		c.respondError(id, -32601, msg)
	}
}

func buildCodexTurnInput(prompt string, attachments []AttachmentFile) []map[string]any {
	var extraPaths []string
	var imageItems []map[string]any
	for _, att := range attachments {
		if strings.HasPrefix(strings.ToLower(att.MimeType), "image/") {
			imageItems = append(imageItems, map[string]any{
				"type": "localImage",
				"path": att.Path,
			})
		} else {
			extraPaths = append(extraPaths, fmt.Sprintf("- %s (%s): %s", att.FileName, att.MimeType, att.Path))
		}
	}
	text := prompt
	if len(extraPaths) > 0 {
		text += "\n\n<attached_local_files>\n" + strings.Join(extraPaths, "\n") + "\n</attached_local_files>"
	}
	items := []map[string]any{
		{
			"type": "text",
			"text": text,
		},
	}
	return append(items, imageItems...)
}

func extractRequestedPermissions(params json.RawMessage) map[string]any {
	var payload struct {
		Permissions map[string]any `json:"permissions"`
	}
	_ = json.Unmarshal(params, &payload)
	granted := map[string]any{}
	for _, key := range []string{"network", "fileSystem"} {
		if v, ok := payload.Permissions[key]; ok && v != nil {
			granted[key] = v
		}
	}
	return granted
}

func (c *codexRPCClient) handleInteractiveApproval(
	id json.RawMessage,
	toolName, title string,
	params json.RawMessage,
) {
	var payload struct {
		Command     string `json:"command"`
		Description string `json:"description"`
		Reason      string `json:"reason"`
	}
	_ = json.Unmarshal(params, &payload)
	prompt := strings.TrimSpace(payload.Reason)
	if prompt == "" {
		prompt = strings.TrimSpace(payload.Description)
	}
	if prompt == "" && strings.TrimSpace(payload.Command) != "" {
		prompt = "请确认是否允许执行该命令：" + strings.TrimSpace(payload.Command)
	}
	if prompt == "" {
		prompt = "Codex 请求批准执行操作"
	}
	ctx := c.runCtx
	if ctx == nil {
		ctx = context.Background()
	}
	resp, err := c.onInteraction(ctx, InteractionRequest{
		Kind:     "approval",
		Title:    title,
		Prompt:   prompt,
		ToolName: toolName,
		Command:  strings.TrimSpace(payload.Command),
		Options:  []string{"accept", "decline"},
	})
	if err != nil || resp.Decision != "accept" {
		c.respond(id, map[string]any{"decision": "decline"})
		return
	}
	c.respond(id, map[string]any{"decision": "accept"})
}

func (c *codexRPCClient) handleInteractivePermissions(id json.RawMessage, params json.RawMessage) {
	ctx := c.runCtx
	if ctx == nil {
		ctx = context.Background()
	}
	resp, err := c.onInteraction(ctx, InteractionRequest{
		Kind:     "approval",
		Title:    "批准额外权限",
		Prompt:   "Codex 请求扩展网络或文件系统权限以继续执行",
		ToolName: "permissions",
		Options:  []string{"accept", "decline"},
	})
	if err != nil || resp.Decision != "accept" {
		c.respond(id, map[string]any{"permissions": map[string]any{}, "scope": "turn"})
		return
	}
	c.respond(id, map[string]any{"permissions": extractRequestedPermissions(params), "scope": "turn"})
}

func (c *codexRPCClient) handleInteractiveQuestion(id json.RawMessage, params json.RawMessage) {
	var payload struct {
		Questions []struct {
			ID       string `json:"id"`
			Header   string `json:"header"`
			Question string `json:"question"`
			Options  []struct {
				Label string `json:"label"`
			} `json:"options"`
		} `json:"questions"`
	}
	_ = json.Unmarshal(params, &payload)
	req := InteractionRequest{
		Kind:   "question",
		Title:  "需要你的确认或补充信息",
		Prompt: "请补充回答以继续执行",
	}
	firstQID := "default"
	if len(payload.Questions) > 0 {
		q := payload.Questions[0]
		if q.ID != "" {
			firstQID = q.ID
		}
		if q.Header != "" {
			req.Title = q.Header
		}
		if q.Question != "" {
			req.Prompt = q.Question
		}
		for _, opt := range q.Options {
			if strings.TrimSpace(opt.Label) != "" {
				req.Options = append(req.Options, strings.TrimSpace(opt.Label))
			}
		}
	}
	ctx := c.runCtx
	if ctx == nil {
		ctx = context.Background()
	}
	resp, err := c.onInteraction(ctx, req)
	answer := strings.TrimSpace(resp.Answer)
	if answer == "" {
		answer = strings.TrimSpace(resp.SelectedOption)
	}
	if err != nil || answer == "" {
		c.respond(id, map[string]any{"answers": map[string]any{}})
		return
	}
	c.respond(id, map[string]any{
		"answers": map[string]any{
			firstQID: map[string]any{"answers": []string{answer}},
		},
	})
}

func (c *codexRPCClient) handleNotification(raw map[string]json.RawMessage) {
	var method string
	if err := json.Unmarshal(raw["method"], &method); err != nil {
		return
	}
	var params map[string]any
	if p, ok := raw["params"]; ok {
		_ = json.Unmarshal(p, &params)
	}
	if params == nil {
		return
	}
	if tid, _ := params["threadId"].(string); tid != "" {
		if cur := c.getThreadID(); cur != "" && tid != cur {
			return
		}
	}

	if method == "codex/event" || strings.HasPrefix(method, "codex/event/") {
		if msgMap, ok := params["msg"].(map[string]any); ok {
			c.handleLegacyEvent(msgMap)
		}
		return
	}

	switch method {
	case "item/agentMessage/delta":
		if delta, _ := params["delta"].(string); delta != "" {
			c.stateMu.Lock()
			c.reconnectErrors = 0
			c.deltaBuf.WriteString(delta)
			c.stateMu.Unlock()
		}
	case "item/completed":
		item, _ := params["item"].(map[string]any)
		if item == nil {
			return
		}
		switch typ, _ := item["type"].(string); typ {
		case "agentMessage", "agent_message":
			if txt, _ := item["text"].(string); txt != "" {
				c.stateMu.Lock()
				c.finalText.Reset()
				c.finalText.WriteString(txt)
				c.hasItemText = true
				c.stateMu.Unlock()
				c.emit(Message{Type: "text", Content: txt})
			}
		case "commandExecution", "command_execution":
			cmdStr, _ := item["command"].(string)
			c.emit(Message{Type: "tool-use", Tool: "shell", Content: cmdStr})
		}
	case "thread/tokenUsage/updated":
		if u, ok := params["tokenUsage"]; ok {
			if encoded, err := json.Marshal(u); err == nil {
				c.stateMu.Lock()
				c.usageRaw = encoded
				c.stateMu.Unlock()
			}
		}
	case "turn/completed":
		status := nestedString(params, "turn", "status")
		aborted := status == "cancelled" || status == "canceled" ||
			status == "aborted" || status == "interrupted"
		if status == "failed" {
			errMsg := nestedString(params, "turn", "error", "message")
			if errMsg == "" {
				errMsg = "codex turn failed"
			}
			c.setTurnError(errMsg)
		}
		if turn, ok := params["turn"].(map[string]any); ok {
			if u, ok := turn["usage"]; ok {
				if encoded, err := json.Marshal(u); err == nil {
					c.stateMu.Lock()
					c.usageRaw = encoded
					c.stateMu.Unlock()
				}
			}
		}
		c.signalTurnDone(aborted)
	case "error":
		willRetry, _ := params["willRetry"].(bool)
		errMsg := nestedString(params, "error", "message")
		if errMsg == "" {
			errMsg = nestedString(params, "message")
		}
		details := nestedString(params, "error", "additionalDetails")
		if willRetry {
			if errMsg != "" {
				c.emit(Message{Type: "status", Content: errMsg})
			}
			c.stateMu.Lock()
			c.reconnectErrors++
			count := c.reconnectErrors
			c.stateMu.Unlock()
			if count >= codexMaxReconnectErrors {
				msg := errMsg
				if details != "" {
					msg = fmt.Sprintf("%s (%s)", errMsg, details)
				}
				c.setTurnError("codex upstream unreachable after repeated reconnects: " + msg)
				c.signalTurnDone(false)
			}
		} else if errMsg != "" {
			c.setTurnError(errMsg)
		}
	}
}

func (c *codexRPCClient) handleLegacyEvent(msg map[string]any) {
	switch typ, _ := msg["type"].(string); typ {
	case "agent_message":
		if text, _ := msg["message"].(string); text != "" {
			c.stateMu.Lock()
			c.finalText.Reset()
			c.finalText.WriteString(text)
			c.hasItemText = true
			c.stateMu.Unlock()
			c.emit(Message{Type: "text", Content: text})
		}
	case "exec_command_begin":
		cmdStr, _ := msg["command"].(string)
		callID, _ := msg["call_id"].(string)
		c.emit(Message{Type: "tool-use", Tool: "exec_command", CallID: callID, Content: cmdStr})
	case "task_complete":
		c.signalTurnDone(false)
	case "turn_aborted":
		c.signalTurnDone(true)
	}
}

func (c *codexRPCClient) failAllPending(err error) {
	c.mu.Lock()
	c.closed = true
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()
	for _, pr := range pending {
		pr.ch <- rpcResult{err: err}
	}
	c.signalTurnDone(false)
}

func (c *codexRPCClient) signalTurnDone(aborted bool) {
	c.stateMu.Lock()
	if c.turnDone {
		c.stateMu.Unlock()
		return
	}
	c.turnDone = true
	c.stateMu.Unlock()
	c.turnDoneCh <- aborted
}

func (c *codexRPCClient) setThreadID(id string) {
	c.stateMu.Lock()
	c.threadID = id
	c.stateMu.Unlock()
}

func (c *codexRPCClient) getThreadID() string {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.threadID
}

func (c *codexRPCClient) setTurnError(msg string) {
	c.stateMu.Lock()
	if c.turnError == "" {
		c.turnError = msg
	}
	c.stateMu.Unlock()
}

func (c *codexRPCClient) emit(msg Message) {
	select {
	case c.msgCh <- msg:
	default:
	}
}

func (c *codexRPCClient) buildFinalResult(aborted bool, startedAt time.Time, stderrBuf *bytes.Buffer) Result {
	c.stateMu.Lock()
	out := strings.TrimSpace(c.finalText.String())
	if !c.hasItemText && out == "" {
		out = strings.TrimSpace(c.deltaBuf.String())
	}
	tid := c.threadID
	usage := c.usageRaw
	turnErr := c.turnError
	c.stateMu.Unlock()

	res := Result{
		Status:     "completed",
		Output:     out,
		SessionID:  tid,
		Usage:      usage,
		DurationMS: time.Since(startedAt).Milliseconds(),
	}
	if aborted {
		res.Status = "cancelled"
		res.ErrorCode = "cancelled"
		res.Error = turnErr
		return res
	}
	if turnErr != "" {
		res.Status = "failed"
		res.ErrorCode = "provider_error"
		res.Error = turnErr
		return res
	}
	if out == "" {
		if tail := strings.TrimSpace(stderrBuf.String()); tail != "" {
			res.Status = "failed"
			res.ErrorCode = "empty_output"
			res.Error = tail
		}
	}
	return res
}

func (c *codexRPCClient) failResult(code, msg string, startedAt time.Time, stderrBuf *bytes.Buffer) Result {
	if tail := strings.TrimSpace(stderrBuf.String()); tail != "" {
		msg = fmt.Sprintf("%s: %s", msg, tail)
	}
	return Result{
		Status:     "failed",
		SessionID:  c.getThreadID(),
		ErrorCode:  code,
		Error:      msg,
		DurationMS: time.Since(startedAt).Milliseconds(),
	}
}

func (c *codexRPCClient) cancelledResult(err error, startedAt time.Time) Result {
	return Result{
		Status:     "cancelled",
		SessionID:  c.getThreadID(),
		ErrorCode:  "cancelled",
		Error:      err.Error(),
		DurationMS: time.Since(startedAt).Milliseconds(),
	}
}

func extractCodexThreadID(result json.RawMessage) string {
	var r struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		ThreadID string `json:"threadId"`
	}
	if err := json.Unmarshal(result, &r); err != nil {
		return ""
	}
	if r.Thread.ID != "" {
		return r.Thread.ID
	}
	return r.ThreadID
}

func nestedString(m map[string]any, keys ...string) string {
	cur := any(m)
	for _, k := range keys {
		obj, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = obj[k]
	}
	s, _ := cur.(string)
	return s
}

func nilIfEmpty(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return strings.TrimSpace(s)
}
