package localagent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	codexModelProbeTimeout = 8 * time.Second
	cliModelProbeTimeout   = 15 * time.Second
	maxProbedModels        = 60
)

var (
	ansiEscapeRe     = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
	twoOrMoreSpaceRe = regexp.MustCompile(`\s{2,}`)
)

// ModelOption describes one selectable model exposed by a local agent CLI provider.
type ModelOption struct {
	ID              string   `json:"id"`
	Label           string   `json:"label"`
	Default         bool     `json:"default,omitempty"`
	ReasoningLevels []string `json:"reasoning_levels,omitempty"`
}

// ProviderCapabilities describes structured capabilities reported by a local runner.
type ProviderCapabilities struct {
	Protocol              string        `json:"protocol"`
	MinVersion            string        `json:"min_version,omitempty"`
	DefaultModel          string        `json:"default_model,omitempty"`
	Models                []ModelOption `json:"models,omitempty"`
	ReasoningLevels       []string      `json:"reasoning_levels,omitempty"`
	PermissionModes       []string      `json:"permission_modes,omitempty"`
	DefaultPermissionMode string        `json:"default_permission_mode,omitempty"`
	SupportsResume        bool          `json:"supports_resume"`
	SupportsMCPInject     bool          `json:"supports_mcp_inject"`
	SupportsWorktree      bool          `json:"supports_worktree"`
	AuthReady             *bool         `json:"auth_ready,omitempty"`
	AuthHint              string        `json:"auth_hint,omitempty"`
}

func probeProviderCapabilities(
	ctx context.Context,
	provider, binPath, protocol, minRequired string,
) json.RawMessage {
	caps := defaultCapabilities(provider, protocol, minRequired)
	caps.SupportsWorktree = true
	authReady, authHint := probeProviderAuth(provider)
	caps.AuthReady = &authReady
	caps.AuthHint = authHint

	switch provider {
	case ProviderCodex:
		if binPath != "" {
			if models, defModel, levels := probeCodexModels(ctx, binPath); len(models) > 0 {
				caps.Models = limitProbedModels(models)
				if defModel != "" {
					caps.DefaultModel = defModel
				}
				if len(levels) > 0 {
					caps.ReasoningLevels = levels
				}
			}
		}
	case ProviderClaude:
		models, defModel := probeClaudeModels(caps.ReasoningLevels)
		if len(models) > 0 {
			caps.Models = limitProbedModels(models)
			caps.DefaultModel = defModel
		}
	case ProviderAntigravity:
		if binPath != "" {
			if models, defModel := probeAntigravityModels(ctx, binPath); len(models) > 0 {
				caps.Models = limitProbedModels(models)
				caps.DefaultModel = defModel
			}
		}
	case ProviderCursor:
		if binPath != "" {
			models, defModel, unauthHint := probeCursorModels(ctx, binPath)
			if unauthHint != "" {
				ready := false
				caps.AuthReady = &ready
				caps.AuthHint = unauthHint
			} else if len(models) > 0 {
				caps.Models = limitProbedModels(models)
				caps.DefaultModel = defModel
			}
		}
	}
	encoded, _ := json.Marshal(caps)
	return encoded
}

func limitProbedModels(models []ModelOption) []ModelOption {
	if len(models) > maxProbedModels {
		return models[:maxProbedModels]
	}
	return models
}

type claudeSettingsFile struct {
	Model string            `json:"model"`
	Env   map[string]string `json:"env"`
}

func probeClaudeModels(levels []string) ([]ModelOption, string) {
	home, _ := os.UserHomeDir()
	var settings []claudeSettingsFile
	if home != "" {
		// settings.local.json overrides settings.json when both exist.
		for _, rel := range [][]string{
			{".claude", "settings.local.json"},
			{".claude", "settings.json"},
		} {
			raw, err := os.ReadFile(filepath.Join(append([]string{home}, rel...)...))
			if err != nil || len(raw) == 0 {
				continue
			}
			var parsed claudeSettingsFile
			if json.Unmarshal(raw, &parsed) == nil {
				settings = append(settings, parsed)
			}
		}
	}
	return extractClaudeModels(settings, os.Getenv, levels)
}

func extractClaudeModels(
	settings []claudeSettingsFile,
	getenv func(string) string,
	levels []string,
) ([]ModelOption, string) {
	envModelKeys := []struct {
		key     string
		nameKey string
	}{
		{"ANTHROPIC_MODEL", ""},
		{"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL_NAME"},
		{"ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL_NAME"},
		{"ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL_NAME"},
		{"ANTHROPIC_DEFAULT_FABLE_MODEL", "ANTHROPIC_DEFAULT_FABLE_MODEL_NAME"},
		{"CLAUDE_CODE_SUBAGENT_MODEL", ""},
	}

	seen := map[string]struct{}{}
	var (
		models       []ModelOption
		defaultModel string
	)
	addModel := func(id, label string, isDefault bool) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if isDefault && defaultModel == "" {
			defaultModel = id
		}
		if _, exists := seen[id]; exists {
			return
		}
		seen[id] = struct{}{}
		label = strings.TrimSpace(label)
		if label == "" {
			label = id
		}
		models = append(models, ModelOption{
			ID:              id,
			Label:           label,
			ReasoningLevels: levels,
		})
	}

	// 1. Process environment overrides first.
	if getenv != nil {
		if m := strings.TrimSpace(getenv("ANTHROPIC_MODEL")); m != "" {
			addModel(m, m, true)
		}
		for _, pair := range envModelKeys[1:] {
			if m := strings.TrimSpace(getenv(pair.key)); m != "" {
				name := ""
				if pair.nameKey != "" {
					name = strings.TrimSpace(getenv(pair.nameKey))
				}
				addModel(m, name, false)
			}
		}
	}

	// 2. Local settings files (~/.claude/settings.local.json, ~/.claude/settings.json).
	for _, s := range settings {
		if m := strings.TrimSpace(s.Model); m != "" {
			addModel(m, m, true)
		}
		for i, pair := range envModelKeys {
			if m := strings.TrimSpace(s.Env[pair.key]); m != "" {
				name := ""
				if pair.nameKey != "" {
					name = strings.TrimSpace(s.Env[pair.nameKey])
				}
				addModel(m, name, i == 0)
			}
		}
	}

	// 3. When no custom models are configured locally, expose Claude CLI's built-in aliases
	//    rather than hardcoding versioned IDs that may be outdated or unavailable.
	if len(models) == 0 {
		models = []ModelOption{
			{ID: "sonnet", Label: "Sonnet (CLI Alias)", Default: true, ReasoningLevels: levels},
			{ID: "opus", Label: "Opus (CLI Alias)", ReasoningLevels: levels},
			{ID: "haiku", Label: "Haiku (CLI Alias)", ReasoningLevels: []string{"low", "medium"}},
		}
		return models, "sonnet"
	}

	if defaultModel == "" {
		defaultModel = models[0].ID
	}
	for i := range models {
		models[i].Default = models[i].ID == defaultModel
	}
	return models, defaultModel
}

func probeAntigravityModels(ctx context.Context, binPath string) ([]ModelOption, string) {
	probeCtx, cancel := context.WithTimeout(ctx, cliModelProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, binPath, "models")
	configureProcessGroup(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return nil, ""
	}
	return parseAntigravityModelList(string(out))
}

func parseAntigravityModelList(raw string) ([]ModelOption, string) {
	seen := map[string]struct{}{}
	var models []ModelOption
	for _, rawLine := range strings.Split(raw, "\n") {
		// Spinner writes '\r' before the final line content; keep only the last segment.
		if idx := strings.LastIndex(rawLine, "\r"); idx >= 0 {
			rawLine = rawLine[idx+1:]
		}
		line := strings.TrimSpace(ansiEscapeRe.ReplaceAllString(rawLine, ""))
		if line == "" || strings.HasPrefix(strings.ToLower(line), "fetching ") || strings.HasPrefix(strings.ToLower(line), "error:") {
			continue
		}
		var parts []string
		if strings.Contains(line, "\t") {
			parts = strings.SplitN(line, "\t", 2)
		} else {
			parts = twoOrMoreSpaceRe.Split(line, 2)
		}
		if len(parts) < 2 {
			continue
		}
		id := strings.TrimSpace(parts[0])
		label := strings.TrimSpace(parts[1])
		if id == "" || strings.ContainsAny(id, " \t") {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		models = append(models, ModelOption{
			ID:    id,
			Label: label,
		})
	}
	if len(models) == 0 {
		return nil, ""
	}
	models[0].Default = true
	return models, models[0].ID
}

func probeCursorModels(ctx context.Context, binPath string) ([]ModelOption, string, string) {
	probeCtx, cancel := context.WithTimeout(ctx, cliModelProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, binPath, "models")
	configureProcessGroup(cmd)
	out, err := cmd.CombinedOutput()
	text := string(out)
	lower := strings.ToLower(text)
	if strings.Contains(lower, "authentication required") || strings.Contains(lower, "not authenticated") {
		return nil, "", "run `agent login` locally to authenticate Cursor CLI"
	}
	if err != nil && len(out) == 0 {
		return nil, "", ""
	}
	models, def := parseCursorModelList(text)
	return models, def, ""
}

func parseCursorModelList(raw string) ([]ModelOption, string) {
	seen := map[string]struct{}{}
	var (
		models       []ModelOption
		defaultModel string
	)
	for _, rawLine := range strings.Split(raw, "\n") {
		if idx := strings.LastIndex(rawLine, "\r"); idx >= 0 {
			rawLine = rawLine[idx+1:]
		}
		line := strings.TrimSpace(ansiEscapeRe.ReplaceAllString(rawLine, ""))
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "available models") ||
			strings.HasPrefix(lower, "error:") ||
			strings.HasPrefix(lower, "loading") ||
			strings.HasPrefix(lower, "tip:") {
			continue
		}
		isDefault := strings.Contains(lower, "(default)") || strings.Contains(lower, "(current)")
		id := ""
		label := ""
		if idx := strings.Index(line, " - "); idx > 0 {
			id = strings.TrimSpace(line[:idx])
			label = strings.TrimSpace(line[idx+3:])
		} else if parts := twoOrMoreSpaceRe.Split(line, 2); len(parts) == 2 {
			id = strings.TrimSpace(parts[0])
			label = strings.TrimSpace(parts[1])
		} else if !strings.Contains(line, " ") {
			id = line
			label = line
		} else {
			continue
		}
		id = strings.TrimLeft(id, "*•- ")
		if id == "" || strings.ContainsAny(id, " \t") {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		if label == "" {
			label = id
		}
		if isDefault && defaultModel == "" {
			defaultModel = id
		}
		models = append(models, ModelOption{
			ID:      id,
			Label:   label,
			Default: isDefault,
		})
	}
	if len(models) == 0 {
		return nil, ""
	}
	if defaultModel == "" {
		defaultModel = models[0].ID
		models[0].Default = true
	}
	return models, defaultModel
}

func probeProviderAuth(provider string) (bool, string) {
	home, _ := os.UserHomeDir()
	exists := func(parts ...string) bool {
		if home == "" {
			return false
		}
		_, err := os.Stat(filepath.Join(append([]string{home}, parts...)...))
		return err == nil
	}
	switch provider {
	case ProviderClaude:
		if os.Getenv("ANTHROPIC_API_KEY") != "" || exists(".claude.json") || exists(".claude", "settings.json") {
			return true, ""
		}
		return false, "run `claude` once locally to sign in"
	case ProviderCodex:
		if os.Getenv("OPENAI_API_KEY") != "" || exists(".codex", "auth.json") || exists(".codex", "config.toml") {
			return true, ""
		}
		return false, "run `codex login` locally to authenticate"
	default:
		return true, ""
	}
}

func defaultCapabilities(provider, protocol, minRequired string) ProviderCapabilities {
	base := ProviderCapabilities{
		Protocol:              protocol,
		MinVersion:            minRequired,
		PermissionModes:       []string{"auto", "ask", "plan", "read_only"},
		DefaultPermissionMode: "auto",
		SupportsResume:        true,
	}
	switch provider {
	case ProviderClaude, ProviderCodeBuddy:
		base.ReasoningLevels = []string{"low", "medium", "high"}
		base.SupportsMCPInject = true
	case ProviderCodex:
		base.ReasoningLevels = []string{"low", "medium", "high", "xhigh"}
		base.SupportsMCPInject = true
	}
	return base
}

type codexModelListResp struct {
	Data []struct {
		ID                        string `json:"id"`
		Model                     string `json:"model"`
		DisplayName               string `json:"displayName"`
		Hidden                    bool   `json:"hidden"`
		IsDefault                 bool   `json:"isDefault"`
		SupportedReasoningEfforts []struct {
			ReasoningEffort string `json:"reasoningEffort"`
		} `json:"supportedReasoningEfforts"`
	} `json:"data"`
}

func probeCodexModels(ctx context.Context, binPath string) ([]ModelOption, string, []string) {
	probeCtx, cancel := context.WithTimeout(ctx, codexModelProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, binPath, "app-server", "--listen", "stdio://")
	configureProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", nil
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, "", nil
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, "", nil
	}
	defer func() {
		_ = stdin.Close()
		killProcessGroup(cmd)
		_ = cmd.Wait()
	}()

	writeReq := func(id int, method string, params any) error {
		payload, marshalErr := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
			"params":  params,
		})
		if marshalErr != nil {
			return marshalErr
		}
		_, writeErr := fmt.Fprintf(stdin, "%s\n", payload)
		return writeErr
	}

	if err := writeReq(1, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "answerbit-probe", "version": "1.0.0"},
		"capabilities": map[string]any{"experimentalApi": true},
	}); err != nil {
		return nil, "", nil
	}
	if err := writeReq(2, "model/list", map[string]any{}); err != nil {
		return nil, "", nil
	}

	reader := bufio.NewReaderSize(stdout, 64*1024)
	for probeCtx.Err() == nil {
		line, readErr := reader.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			var env struct {
				ID     *int            `json:"id"`
				Result json.RawMessage `json:"result"`
			}
			if json.Unmarshal([]byte(trimmed), &env) == nil && env.ID != nil && *env.ID == 2 && len(env.Result) > 0 {
				return parseCodexModelList(env.Result)
			}
		}
		if readErr != nil {
			break
		}
	}
	return nil, "", nil
}

func parseCodexModelList(raw json.RawMessage) ([]ModelOption, string, []string) {
	var parsed codexModelListResp
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, "", nil
	}
	var (
		models       []ModelOption
		defaultModel string
		levelSet     = map[string]struct{}{}
		allLevels    []string
	)
	for _, item := range parsed.Data {
		if item.Hidden {
			continue
		}
		id := strings.TrimSpace(item.Model)
		if id == "" {
			id = strings.TrimSpace(item.ID)
		}
		if id == "" {
			continue
		}
		label := strings.TrimSpace(item.DisplayName)
		if label == "" {
			label = id
		}
		var efforts []string
		for _, e := range item.SupportedReasoningEfforts {
			lvl := strings.TrimSpace(e.ReasoningEffort)
			if lvl == "" {
				continue
			}
			efforts = append(efforts, lvl)
			if _, seen := levelSet[lvl]; !seen {
				levelSet[lvl] = struct{}{}
				allLevels = append(allLevels, lvl)
			}
		}
		if item.IsDefault && defaultModel == "" {
			defaultModel = id
		}
		models = append(models, ModelOption{
			ID:              id,
			Label:           label,
			Default:         item.IsDefault,
			ReasoningLevels: efforts,
		})
	}
	if defaultModel == "" && len(models) > 0 {
		defaultModel = models[0].ID
		models[0].Default = true
	}
	return models, defaultModel, allLevels
}
