package agentrunner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	gitArtifactTimeout = 3 * time.Second
	maxChangedFiles    = 100
)

// ChangedFile describes one local file touched during a runner task.
type ChangedFile struct {
	Path    string `json:"path"`
	Status  string `json:"status"`
	Added   int    `json:"added,omitempty"`
	Deleted int    `json:"deleted,omitempty"`
}

// TaskArtifacts summarizes local workspace artifacts produced by a task.
type TaskArtifacts struct {
	GitBranch    string        `json:"git_branch,omitempty"`
	WorktreePath string        `json:"worktree_path,omitempty"`
	ChangedFiles []ChangedFile `json:"changed_files,omitempty"`
	TotalAdded   int           `json:"total_added,omitempty"`
	TotalDeleted int           `json:"total_deleted,omitempty"`
}

// readGitBranch resolves the current Git branch by reading .git/HEAD without spawning git.
func readGitBranch(dir string) string {
	gitPath := filepath.Join(dir, ".git")
	info, err := os.Stat(gitPath)
	if err != nil {
		return ""
	}
	headPath := filepath.Join(gitPath, "HEAD")
	if !info.IsDir() {
		raw, readErr := os.ReadFile(gitPath)
		if readErr != nil {
			return ""
		}
		line := strings.TrimSpace(string(raw))
		if !strings.HasPrefix(line, "gitdir:") {
			return ""
		}
		target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		headPath = filepath.Join(target, "HEAD")
	}
	headRaw, err := os.ReadFile(headPath)
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(headRaw))
	const refPrefix = "ref: refs/heads/"
	if strings.HasPrefix(head, refPrefix) {
		return strings.TrimPrefix(head, refPrefix)
	}
	if len(head) >= 8 {
		return head[:8]
	}
	return head
}

func collectGitArtifacts(ctx context.Context, dir string) json.RawMessage {
	return collectGitArtifactsWithWorktree(ctx, dir, "")
}

func collectGitArtifactsWithWorktree(ctx context.Context, dir, worktreePath string) json.RawMessage {
	branch := readGitBranch(dir)
	if branch == "" && worktreePath == "" {
		return nil
	}
	art := TaskArtifacts{
		GitBranch:    branch,
		WorktreePath: worktreePath,
	}

	gitCtx, cancel := context.WithTimeout(ctx, gitArtifactTimeout)
	defer cancel()

	statusOut, err := exec.CommandContext(gitCtx, "git", "-C", dir, "status", "--porcelain").Output()
	if err != nil {
		encoded, _ := json.Marshal(art)
		return encoded
	}

	numstatMap := map[string][2]int{}
	if diffOut, diffErr := exec.CommandContext(gitCtx, "git", "-C", dir, "diff", "--numstat", "HEAD").Output(); diffErr == nil {
		for _, line := range strings.Split(string(diffOut), "\n") {
			parts := strings.Split(line, "\t")
			if len(parts) < 3 {
				continue
			}
			added, _ := strconv.Atoi(parts[0])
			deleted, _ := strconv.Atoi(parts[1])
			numstatMap[strings.TrimSpace(parts[2])] = [2]int{added, deleted}
		}
	}

	for _, line := range strings.Split(string(statusOut), "\n") {
		if len(line) < 4 {
			continue
		}
		code := strings.TrimSpace(line[:2])
		filePath := strings.TrimSpace(line[3:])
		if idx := strings.LastIndex(filePath, " -> "); idx >= 0 {
			filePath = strings.TrimSpace(filePath[idx+4:])
		}
		if filePath == "" {
			continue
		}
		stat := numstatMap[filePath]
		art.ChangedFiles = append(art.ChangedFiles, ChangedFile{
			Path:    filePath,
			Status:  normalizeGitStatus(code),
			Added:   stat[0],
			Deleted: stat[1],
		})
		art.TotalAdded += stat[0]
		art.TotalDeleted += stat[1]
		if len(art.ChangedFiles) >= maxChangedFiles {
			break
		}
	}

	encoded, err := json.Marshal(art)
	if err != nil {
		return nil
	}
	return encoded
}

func normalizeGitStatus(code string) string {
	switch {
	case strings.Contains(code, "?"):
		return "untracked"
	case strings.Contains(code, "A"):
		return "added"
	case strings.Contains(code, "D"):
		return "deleted"
	case strings.Contains(code, "R"):
		return "renamed"
	default:
		return "modified"
	}
}
