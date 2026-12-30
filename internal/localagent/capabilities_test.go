package localagent

import (
	"encoding/json"
	"testing"
)

func TestParseCodexModelList(t *testing.T) {
	raw := json.RawMessage(`{
		"data": [
			{
				"id": "gpt-5.4",
				"model": "gpt-5.4",
				"displayName": "GPT-5.4",
				"isDefault": true,
				"supportedReasoningEfforts": [
					{"reasoningEffort": "low"},
					{"reasoningEffort": "high"}
				]
			},
			{
				"id": "hidden-model",
				"hidden": true
			}
		]
	}`)
	models, def, levels := parseCodexModelList(raw)
	if len(models) != 1 {
		t.Fatalf("expected 1 visible model, got %d", len(models))
	}
	if def != "gpt-5.4" {
		t.Fatalf("expected default gpt-5.4, got %q", def)
	}
	if len(levels) != 2 || levels[0] != "low" || levels[1] != "high" {
		t.Fatalf("unexpected reasoning levels: %v", levels)
	}
}

func TestExtractClaudeModelsFromSettingsEnv(t *testing.T) {
	settings := []claudeSettingsFile{
		{
			Env: map[string]string{
				"ANTHROPIC_MODEL":                "deepseek-flash",
				"ANTHROPIC_DEFAULT_OPUS_MODEL":   "deepseek-v4-pro",
				"ANTHROPIC_DEFAULT_SONNET_MODEL": "deepseek-flash",
				"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "deepseek-flash",
			},
		},
	}
	models, def := extractClaudeModels(settings, func(string) string { return "" }, []string{"low", "medium", "high"})
	if def != "deepseek-flash" {
		t.Fatalf("expected default deepseek-flash, got %q", def)
	}
	if len(models) != 2 {
		t.Fatalf("expected 2 deduplicated models, got %d (%+v)", len(models), models)
	}
	if models[0].ID != "deepseek-flash" || !models[0].Default {
		t.Fatalf("unexpected first model: %+v", models[0])
	}
	if models[1].ID != "deepseek-v4-pro" {
		t.Fatalf("unexpected second model: %+v", models[1])
	}
}

func TestExtractClaudeModelsFallsBackToAliasesWhenUnconfigured(t *testing.T) {
	models, def := extractClaudeModels(nil, func(string) string { return "" }, []string{"low", "medium", "high"})
	if def != "sonnet" || len(models) != 3 {
		t.Fatalf("expected 3 CLI alias models with sonnet default, got def=%q models=%+v", def, models)
	}
}

func TestParseAntigravityModelList(t *testing.T) {
	raw := "Fetching available models...\n" +
		"\r⠋ Fetching available models...\rgemini-4-neon-high            Gemini Neon (High)\n" +
		"gemini-4-carbon-medium\tGemini Carbon (Medium)\n"
	models, def := parseAntigravityModelList(raw)
	if len(models) != 2 {
		t.Fatalf("expected 2 models, got %d (%+v)", len(models), models)
	}
	if def != "gemini-4-neon-high" || models[0].Label != "Gemini Neon (High)" {
		t.Fatalf("unexpected first model: def=%q model=%+v", def, models[0])
	}
	if models[1].ID != "gemini-4-carbon-medium" || models[1].Label != "Gemini Carbon (Medium)" {
		t.Fatalf("unexpected second model: %+v", models[1])
	}
}

func TestParseCursorModelList(t *testing.T) {
	raw := "Available models:\nauto - Auto (default)\nclaude-4-sonnet - Claude 4 Sonnet\n"
	models, def := parseCursorModelList(raw)
	if len(models) != 2 || def != "auto" {
		t.Fatalf("expected 2 cursor models with auto default, got def=%q models=%+v", def, models)
	}
}

func TestDefaultCapabilitiesNoFakeModels(t *testing.T) {
	for _, provider := range AllProviders {
		caps := defaultCapabilities(provider, "stream-json", "1.0.0")
		if len(caps.Models) != 0 {
			t.Fatalf("provider %s should not hardcode fake models: %+v", provider, caps.Models)
		}
		if len(caps.PermissionModes) == 0 {
			t.Fatalf("provider %s missing permission modes", provider)
		}
	}
}
