package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/updater"
)

func TestAPICommandAndRouteIsolation(t *testing.T) {
	t.Setenv(config.EnvAPIKey, "sk-api-escape-hatch-123456")
	t.Setenv(config.EnvBaseURL, "")
	t.Setenv(config.EnvProfile, "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-api-escape-hatch-123456" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"method":          r.Method,
			"path":            r.URL.Path,
			"query":           r.URL.RawQuery,
			"idempotency_key": r.Header.Get("Idempotency-Key"),
			"custom_header":   r.Header.Get("X-Trace-Tag"),
		})
	}))
	defer srv.Close()

	h := &testHarness{configDir: t.TempDir(), server: srv}

	// 1. Shorthand path automatically prefixes /api/v1/.
	out, _, err := h.exec(context.Background(), "",
		"api", "GET", "prompts",
		"--query", "brand_id=42",
		"-H", "X-Trace-Tag: smoke",
		"--base-url", srv.URL,
	)
	if err != nil {
		t.Fatalf("api GET shorthand failed: %v", err)
	}
	if !strings.Contains(out, `"/api/v1/prompts"`) ||
		!strings.Contains(out, `"brand_id=42"`) ||
		!strings.Contains(out, `"smoke"`) {
		t.Fatalf("unexpected api GET output: %s", out)
	}

	// 2. POST with JSON body and Idempotency-Key succeeds.
	postOut, _, err := h.exec(context.Background(), "",
		"api", "POST", "/api/v1/reports/overview",
		"-d", `{"brand_id":"42"}`,
		"--idempotency-key", "idem_99",
		"--base-url", srv.URL,
	)
	if err != nil || !strings.Contains(postOut, `"idem_99"`) {
		t.Fatalf("api POST failed: err=%v out=%s", err, postOut)
	}

	// 3. Guardrails refuse /mcp, /geo/*, path traversal, and auth header overrides.
	blockedCases := [][]string{
		{"api", "GET", "/mcp", "--base-url", srv.URL},
		{"api", "GET", "/geo/oauth/token", "--base-url", srv.URL},
		{"api", "GET", "/api/v1/../mcp", "--base-url", srv.URL},
		{"api", "GET", "/api/v1/workspace", "-H", "Authorization: Bearer override", "--base-url", srv.URL},
		{"api", "GET", "/api/v1/workspace", "-H", "X-API-Key: override", "--base-url", srv.URL},
	}
	for _, args := range blockedCases {
		if _, _, err := h.exec(context.Background(), "", args...); exitcode.FromError(err) != exitcode.Usage {
			t.Fatalf("expected usage error for %v, got %v", args, err)
		}
	}
}

func TestInitSkillInstallAndUpgradeCheck(t *testing.T) {
	t.Setenv(config.EnvAPIKey, "")
	t.Setenv(config.EnvOAuthToken, "")

	var tarBuf bytes.Buffer
	gz := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gz)
	content := []byte("# Answerbit Skill\n")
	_ = tw.WriteHeader(&tar.Header{
		Name:     "answerbit-mcp-main/skills/answerbit/SKILL.md",
		Typeflag: tar.TypeReg,
		Mode:     0o644,
		Size:     int64(len(content)),
	})
	_, _ = tw.Write(content)
	_ = tw.Close()
	_ = gz.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/skill.tar.gz":
			_, _ = w.Write(tarBuf.Bytes())
		case "/repos/answerbit-ai/answerbit-cli/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(updater.Release{
				TagName: "v0.9.0",
				HTMLURL: "https://github.com/answerbit-ai/answerbit-cli/releases/tag/v0.9.0",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	h := &testHarness{configDir: t.TempDir(), server: srv}
	skillDir := filepath.Join(t.TempDir(), "custom-skill")

	initOut, _, err := h.exec(context.Background(), "",
		"init", "--skip-auth",
		"--skill-dir", skillDir,
		"--skill-archive-url", srv.URL+"/skill.tar.gz",
		"--json",
	)
	if err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if !strings.Contains(initOut, `"SKILL.md"`) {
		t.Fatalf("expected SKILL.md in init output: %s", initOut)
	}
	if _, err := os.Stat(filepath.Join(skillDir, "SKILL.md")); err != nil {
		t.Fatalf("expected SKILL.md written to %s: %v", skillDir, err)
	}

	upgOut, _, err := h.exec(context.Background(), "",
		"upgrade", "--check", "--api-url", srv.URL, "--json",
	)
	if err != nil {
		t.Fatalf("upgrade --check failed: %v", err)
	}
	if !strings.Contains(upgOut, `"latest_version": "v0.9.0"`) ||
		!strings.Contains(upgOut, `"update_available": true`) {
		t.Fatalf("unexpected upgrade --check output: %s", upgOut)
	}

	// Verify --version shorthand works on root command.
	verOut, _, err := h.exec(context.Background(), "", "--version")
	if err != nil || !strings.Contains(verOut, "answerbit ") {
		t.Fatalf("root --version failed: err=%v out=%s", err, verOut)
	}
}
