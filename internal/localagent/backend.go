// Package localagent discovers and executes local AI coding CLIs (Claude Code, CodeBuddy,
// Codex, Cursor, Antigravity) using their native non-interactive machine protocols.
package localagent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Supported local CLI agent provider identifiers.
const (
	ProviderClaude      = "claude"
	ProviderCodeBuddy   = "codebuddy"
	ProviderCodex       = "codex"
	ProviderCursor      = "cursor"
	ProviderAntigravity = "antigravity"
)

// AllProviders lists supported local CLI provider identifiers in discovery priority order.
var AllProviders = []string{
	ProviderClaude,
	ProviderCodeBuddy,
	ProviderCodex,
	ProviderCursor,
	ProviderAntigravity,
}

// ProbedCLI describes a locally discovered agent CLI executable and its protocol capabilities.
type ProbedCLI struct {
	Provider     string          `json:"provider"`
	Executable   string          `json:"executable"`
	Version      string          `json:"version"`
	Protocol     string          `json:"protocol"`
	Capabilities json.RawMessage `json:"capabilities,omitempty"`
}

// AttachmentFile describes a task attachment downloaded locally for a single run.
type AttachmentFile struct {
	AttachmentID string
	FileName     string
	MimeType     string
	Path         string
}

// InteractionRequest represents an in-flight approval or user-input prompt from a local CLI.
type InteractionRequest struct {
	Kind     string
	Title    string
	Prompt   string
	ToolName string
	Command  string
	Options  []string
}

// InteractionResponse carries the user's decision or answer back to a paused local CLI.
type InteractionResponse struct {
	InteractionID  string
	Decision       string
	Answer         string
	SelectedOption string
}

// InteractionHandler bridges a local CLI approval or question prompt to the cloud control plane.
type InteractionHandler func(ctx context.Context, req InteractionRequest) (InteractionResponse, error)

// ExecOptions controls a single non-interactive local CLI task run.
type ExecOptions struct {
	Cwd             string
	Model           string
	ReasoningEffort string
	PermissionMode  string
	ResumeSessionID string
	MCPConfigPath   string
	MCPServerURL    string
	MCPBearerToken  string
	Attachments     []AttachmentFile
	OnInteraction   InteractionHandler
	Timeout         time.Duration
}

// Message is a normalized streaming event emitted while a local CLI runs.
type Message struct {
	Type      string
	Content   string
	Tool      string
	CallID    string
	SessionID string
	Data      json.RawMessage
}

// Result is the terminal outcome of a local CLI run.
type Result struct {
	Status     string
	Output     string
	SessionID  string
	Usage      json.RawMessage
	ErrorCode  string
	Error      string
	DurationMS int64
}

// Session represents a running local CLI task.
type Session struct {
	Messages <-chan Message
	Result   <-chan Result
}

// Backend executes a single prompt against one local agent CLI provider.
type Backend interface {
	Provider() string
	Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error)
}

// NewBackend constructs the local CLI backend for the given provider and binary path.
func NewBackend(provider, executable string) (Backend, error) {
	switch provider {
	case ProviderClaude:
		return &streamJSONBackend{provider: ProviderClaude, executable: executable}, nil
	case ProviderCodeBuddy:
		return &streamJSONBackend{provider: ProviderCodeBuddy, executable: executable}, nil
	case ProviderCodex:
		return &codexBackend{executable: executable}, nil
	case ProviderCursor:
		return &cursorBackend{executable: executable}, nil
	case ProviderAntigravity:
		return &antigravityBackend{executable: executable}, nil
	default:
		return nil, fmt.Errorf("unsupported local agent provider: %q", provider)
	}
}

// Probe discovers installed, version-compatible local agent CLIs.
func Probe(ctx context.Context, allowlist []string) []ProbedCLI {
	allowed := make(map[string]struct{}, len(allowlist))
	for _, p := range allowlist {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			allowed[trimmed] = struct{}{}
		}
	}

	candidates := []struct {
		provider string
		binaries []string
		protocol string
	}{
		{provider: ProviderClaude, binaries: []string{"claude"}, protocol: "stream-json"},
		{provider: ProviderCodeBuddy, binaries: []string{"codebuddy"}, protocol: "stream-json"},
		{provider: ProviderCodex, binaries: []string{"codex"}, protocol: "app-server"},
		{provider: ProviderCursor, binaries: []string{"cursor-agent", "agent"}, protocol: "stream-json"},
		{provider: ProviderAntigravity, binaries: []string{"agy"}, protocol: "stream-json"},
	}

	var results []ProbedCLI
	for _, c := range candidates {
		if len(allowed) > 0 {
			if _, ok := allowed[c.provider]; !ok {
				continue
			}
		}
		binPath := findExecutable(c.binaries)
		if binPath == "" {
			continue
		}
		ver := probeVersion(ctx, binPath)
		ok, minRequired := CheckMinVersion(c.provider, ver)
		if !ok {
			continue
		}
		caps := probeProviderCapabilities(ctx, c.provider, binPath, c.protocol, minRequired)
		results = append(results, ProbedCLI{
			Provider:     c.provider,
			Executable:   binPath,
			Version:      ver,
			Protocol:     c.protocol,
			Capabilities: caps,
		})
	}
	return results
}

func findExecutable(names []string) string {
	for _, name := range names {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	loginPath := cachedLoginShellPATH()
	if loginPath == "" {
		return ""
	}
	for _, dir := range filepath.SplitList(loginPath) {
		for _, name := range names {
			candidate := filepath.Join(dir, name)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				if runtime.GOOS == "windows" || info.Mode()&0o111 != 0 {
					return candidate
				}
			}
		}
	}
	return ""
}

func probeVersion(ctx context.Context, binPath string) string {
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binPath, "--version")
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return ""
	}
	line := strings.TrimSpace(string(out))
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	return line
}

var (
	loginPathMu      sync.Mutex
	loginPathVal     string
	loginPathFetched time.Time
)

func cachedLoginShellPATH() string {
	if runtime.GOOS == "windows" {
		return ""
	}
	loginPathMu.Lock()
	defer loginPathMu.Unlock()
	if time.Since(loginPathFetched) < 30*time.Minute && loginPathVal != "" {
		return loginPathVal
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
		if _, err := os.Stat(shell); err != nil {
			shell = "/bin/bash"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, shell, "-ilc", "printf '%s' \"$PATH\"").Output()
	if err == nil && len(out) > 0 {
		loginPathVal = strings.TrimSpace(string(out))
		loginPathFetched = time.Now()
	}
	return loginPathVal
}

type limitedWriter struct {
	w   *bytes.Buffer
	max int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.w.Len() < l.max {
		remain := l.max - l.w.Len()
		if len(p) > remain {
			_, _ = l.w.Write(p[:remain])
		} else {
			_, _ = l.w.Write(p)
		}
	}
	return len(p), nil
}
