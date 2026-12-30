package agentrunner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
)

const maxListedDirs = 200

// WorkspaceEntry describes one local directory exposed by this Runner to the cloud control plane.
type WorkspaceEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// resolveWorkspaces returns the allowed root directories and default working directory.
// When neither --workdir nor --workspaces is provided, the user's home directory is used
// as the browsable root so the web UI can freely pick any project directory under $HOME.
func resolveWorkspaces(workdir string, rawWorkspaces []string) ([]WorkspaceEntry, string, error) {
	candidates := make([]string, 0, len(rawWorkspaces)+1)
	if trimmed := strings.TrimSpace(workdir); trimmed != "" {
		candidates = append(candidates, trimmed)
	}
	for _, raw := range rawWorkspaces {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			candidates = append(candidates, trimmed)
		}
	}
	if len(candidates) == 0 {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			cwd, cwdErr := os.Getwd()
			if cwdErr != nil {
				return nil, "", fmt.Errorf("resolve default workspace directory: %w", cwdErr)
			}
			candidates = append(candidates, cwd)
		} else {
			candidates = append(candidates, home)
		}
	}

	seen := make(map[string]struct{}, len(candidates))
	entries := make([]WorkspaceEntry, 0, len(candidates))
	for _, item := range candidates {
		absPath, err := expandAndAbsDir(item)
		if err != nil {
			return nil, "", err
		}
		if _, dup := seen[absPath]; dup {
			continue
		}
		seen[absPath] = struct{}{}
		entries = append(entries, WorkspaceEntry{
			Name: filepath.Base(absPath),
			Path: absPath,
		})
	}
	return entries, entries[0].Path, nil
}

func expandAndAbsDir(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory for %q: %w", raw, err)
		}
		if p == "~" {
			p = home
		} else {
			p = filepath.Join(home, p[2:])
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path %q: %w", raw, err)
	}
	abs = filepath.Clean(abs)
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("workspace directory %q not accessible: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace path %q is not a directory", abs)
	}
	return abs, nil
}

func resolveAllowedCwd(hint string, defaultDir string, allowed []WorkspaceEntry) (string, error) {
	trimmed := strings.TrimSpace(hint)
	if trimmed == "" {
		return defaultDir, nil
	}
	target, err := expandAndAbsDir(trimmed)
	if err != nil {
		return "", err
	}
	for _, ws := range allowed {
		if isPathWithin(target, ws.Path) {
			return target, nil
		}
	}
	allowedPaths := make([]string, 0, len(allowed))
	for _, ws := range allowed {
		allowedPaths = append(allowedPaths, ws.Path)
	}
	return "", fmt.Errorf(
		"cwd_hint %q is outside allowed runner workspaces (%s)",
		target,
		strings.Join(allowedPaths, ", "),
	)
}

func listAllowedDirectories(
	targetPath string,
	defaultDir string,
	allowed []WorkspaceEntry,
) (currentPath, parentPath string, entries []client.RunnerDirEntry, err error) {
	dir, err := resolveAllowedCwd(targetPath, defaultDir, allowed)
	if err != nil {
		return "", "", nil, err
	}
	parent := filepath.Dir(dir)
	if parent != dir {
		for _, ws := range allowed {
			if isPathWithin(parent, ws.Path) {
				parentPath = parent
				break
			}
		}
	}

	rawEntries, err := os.ReadDir(dir)
	if err != nil {
		return dir, parentPath, nil, fmt.Errorf("read directory %q: %w", dir, err)
	}
	entries = make([]client.RunnerDirEntry, 0, len(rawEntries))
	for _, de := range rawEntries {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !de.IsDir() {
			continue
		}
		fullPath := filepath.Join(dir, name)
		_, gitErr := os.Stat(filepath.Join(fullPath, ".git"))
		entries = append(entries, client.RunnerDirEntry{
			Name:      name,
			Path:      fullPath,
			IsGitRepo: gitErr == nil,
			GitBranch: readGitBranch(fullPath),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	if len(entries) > maxListedDirs {
		entries = entries[:maxListedDirs]
	}
	return dir, parentPath, entries, nil
}

func createAllowedDirectory(
	parentPath, name, defaultDir string,
	allowed []WorkspaceEntry,
) (createdPath, resolvedParent string, entries []client.RunnerDirEntry, err error) {
	dirName := strings.TrimSpace(name)
	if dirName == "" || dirName == "." || dirName == ".." || strings.ContainsAny(dirName, `/\`) {
		return "", "", nil, fmt.Errorf("invalid directory name %q", name)
	}
	parent, err := resolveAllowedCwd(parentPath, defaultDir, allowed)
	if err != nil {
		return "", "", nil, err
	}
	target := filepath.Join(parent, dirName)
	if !isPathWithin(target, parent) {
		return "", "", nil, fmt.Errorf("target path %q escapes parent %q", target, parent)
	}
	if err := os.Mkdir(target, 0o755); err != nil && !os.IsExist(err) {
		return "", "", nil, fmt.Errorf("create directory %q: %w", target, err)
	}
	cur, par, list, listErr := listAllowedDirectories(target, defaultDir, allowed)
	if listErr != nil {
		return target, parent, nil, listErr
	}
	return cur, par, list, nil
}

func isPathWithin(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func mergeWorkspaceCapabilities(base json.RawMessage, workspaces []WorkspaceEntry) json.RawMessage {
	merged := map[string]any{}
	if len(base) > 0 {
		_ = json.Unmarshal(base, &merged)
	}
	merged["workspaces"] = workspaces
	if len(workspaces) > 0 {
		merged["default_root"] = workspaces[0].Path
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return base
	}
	return encoded
}
