package agentrunner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnitWorkspaceAllowlistAndCapabilities(t *testing.T) {
	root := t.TempDir()
	projA := filepath.Join(root, "backend3")
	subA := filepath.Join(projA, "application")
	outside := filepath.Join(root, "secret")
	for _, dir := range []string{projA, subA, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	entries, defDir, err := resolveWorkspaces(projA, []string{projA})
	if err != nil {
		t.Fatalf("resolveWorkspaces: %v", err)
	}
	if len(entries) != 1 || defDir != projA || entries[0].Name != "backend3" {
		t.Fatalf("unexpected workspaces: entries=%+v def=%q", entries, defDir)
	}

	gotDefault, err := resolveAllowedCwd("", defDir, entries)
	if err != nil || gotDefault != projA {
		t.Fatalf("empty hint should return default: got=%q err=%v", gotDefault, err)
	}
	gotSub, err := resolveAllowedCwd(subA, defDir, entries)
	if err != nil || gotSub != subA {
		t.Fatalf("subdir inside workspace should pass: got=%q err=%v", gotSub, err)
	}
	if _, err := resolveAllowedCwd(outside, defDir, entries); err == nil || !strings.Contains(err.Error(), "outside allowed") {
		t.Fatalf("outside dir must be rejected, got err=%v", err)
	}
	traversal := filepath.Join(projA, "..", "secret")
	if _, err := resolveAllowedCwd(traversal, defDir, entries); err == nil {
		t.Fatal("path traversal outside workspace must be rejected")
	}

	caps := mergeWorkspaceCapabilities(json.RawMessage(`{"protocol":"app-server"}`), entries)
	var decoded struct {
		Protocol   string           `json:"protocol"`
		Workspaces []WorkspaceEntry `json:"workspaces"`
	}
	if err := json.Unmarshal(caps, &decoded); err != nil {
		t.Fatalf("unmarshal caps: %v", err)
	}
	if decoded.Protocol != "app-server" || len(decoded.Workspaces) != 1 || decoded.Workspaces[0].Path != projA {
		t.Fatalf("unexpected merged capabilities: %+v", decoded)
	}

	if err := os.MkdirAll(filepath.Join(subA, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(projA, ".hidden"), 0o755); err != nil {
		t.Fatalf("mkdir .hidden: %v", err)
	}
	cur, parent, listed, err := listAllowedDirectories(projA, defDir, entries)
	if err != nil {
		t.Fatalf("listAllowedDirectories: %v", err)
	}
	if cur != projA || parent != "" || len(listed) != 1 || listed[0].Name != "application" || !listed[0].IsGitRepo {
		t.Fatalf("unexpected directory listing: cur=%q parent=%q entries=%+v", cur, parent, listed)
	}

	created, par, _, err := createAllowedDirectory(projA, "new-workspace", defDir, entries)
	if err != nil || created != filepath.Join(projA, "new-workspace") || par != projA {
		t.Fatalf("createAllowedDirectory failed: created=%q par=%q err=%v", created, par, err)
	}
	if _, _, _, err := createAllowedDirectory(projA, "../escape", defDir, entries); err == nil {
		t.Fatal("expected escape dir name to be rejected")
	}
}
