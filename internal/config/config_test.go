package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestStoreSaveLoadAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "answerbit")
	store := NewStore(dir)

	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("load missing config: %v", err)
	}
	if cfg.CurrentProfile != DefaultProfile {
		t.Fatalf("expected default profile %q, got %q", DefaultProfile, cfg.CurrentProfile)
	}

	cfg.CurrentProfile = "staging"
	cfg.Profiles["staging"] = &Profile{
		BaseURL:        "https://staging.example.com",
		APIKey:         "sk-test-1234567890abcdef",
		DefaultBrandID: "42",
	}
	if err := store.Save(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	info, err := os.Stat(store.Path())
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected 0600 permissions, got %o", perm)
		}
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if loaded.CurrentProfile != "staging" {
		t.Fatalf("expected current profile staging, got %q", loaded.CurrentProfile)
	}
	got := loaded.Profiles["staging"]
	if got == nil || got.APIKey != "sk-test-1234567890abcdef" || got.DefaultBrandID != "42" {
		t.Fatalf("unexpected profile data: %+v", got)
	}
}

func TestResolvePrecedence(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	if err := store.Save(&File{
		CurrentProfile: "prod",
		Profiles: map[string]*Profile{
			"prod": {
				BaseURL:        "https://profile.example.com/",
				APIKey:         "sk-profile-111111111111",
				DefaultBrandID: "100",
			},
		},
	}); err != nil {
		t.Fatalf("save config: %v", err)
	}

	t.Setenv(EnvProfile, "")
	t.Setenv(EnvBaseURL, "https://env.example.com/")
	t.Setenv(EnvAPIKey, "sk-env-222222222222")
	t.Setenv(EnvBrandID, "200")

	resolved, err := store.Resolve(Overrides{
		BaseURL: "https://flag.example.com/",
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.BaseURL != "https://flag.example.com" || resolved.BaseURLSource != "flag" {
		t.Fatalf("unexpected base URL: %+v", resolved)
	}
	if resolved.APIKey != "sk-env-222222222222" || resolved.APIKeySource != "env:"+EnvAPIKey {
		t.Fatalf("unexpected API key resolution: %+v", resolved)
	}
	if resolved.DefaultBrandID != "200" || resolved.BrandSource != "env:"+EnvBrandID {
		t.Fatalf("unexpected brand resolution: %+v", resolved)
	}
}

func TestNormalizeBaseURLAndMaskSecret(t *testing.T) {
	got, err := NormalizeBaseURL("https://answerbit.qq.com///")
	if err != nil || got != DefaultBaseURL {
		t.Fatalf("expected %q, got %q (err=%v)", DefaultBaseURL, got, err)
	}
	if _, err := NormalizeBaseURL("ftp://example.com"); err == nil {
		t.Fatal("expected error for non-http scheme")
	}
	if _, err := NormalizeBaseURL("not-a-url"); err == nil {
		t.Fatal("expected error for missing scheme/host")
	}

	if got := MaskSecret("short"); got != "****" {
		t.Fatalf("expected ****, got %q", got)
	}
	if got := MaskSecret("sk-1234567890abcdef"); got != "sk-123...cdef" {
		t.Fatalf("unexpected mask: %q", got)
	}
	if err := ValidateProfileName("../escape"); err == nil {
		t.Fatal("expected path traversal profile name to fail")
	}
}
