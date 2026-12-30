package agentrunner

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/answerbit-ai/answerbit-cli/internal/localagent"
)

type mcpInjection struct {
	configPath  string
	serverURL   string
	bearerToken string
	cleanup     func()
}

// prepareMCPInjection builds a non-destructive, per-task AnswerBit MCP injection config
// without touching the user's global ~/.claude.json or ~/.codex/config.toml.
func prepareMCPInjection(provider, baseURL, apiKey string) mcpInjection {
	noop := mcpInjection{cleanup: func() {}}
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	trimmedKey := strings.TrimSpace(apiKey)
	if trimmedBase == "" || trimmedKey == "" {
		return noop
	}
	mcpURL := trimmedBase + "/mcp"

	switch provider {
	case localagent.ProviderClaude, localagent.ProviderCodeBuddy:
		payload, err := json.Marshal(map[string]any{
			"mcpServers": map[string]any{
				"answerbit": map[string]any{
					"type": "http",
					"url":  mcpURL,
					"headers": map[string]string{
						"Authorization": "Bearer " + trimmedKey,
					},
				},
			},
		})
		if err != nil {
			return noop
		}
		tmp, err := os.CreateTemp("", "answerbit-mcp-*.json")
		if err != nil {
			return noop
		}
		path := tmp.Name()
		_ = tmp.Chmod(0o600)
		if _, writeErr := tmp.Write(payload); writeErr != nil {
			_ = tmp.Close()
			_ = os.Remove(path)
			return noop
		}
		_ = tmp.Close()
		return mcpInjection{
			configPath: path,
			cleanup:    func() { _ = os.Remove(path) },
		}
	case localagent.ProviderCodex:
		return mcpInjection{
			serverURL:   mcpURL,
			bearerToken: trimmedKey,
			cleanup:     func() {},
		}
	default:
		return noop
	}
}
