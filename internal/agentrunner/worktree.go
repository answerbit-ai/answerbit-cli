package agentrunner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const worktreeCmdTimeout = 15 * time.Second

type worktreeHandle struct {
	repoDir      string
	worktreePath string
	branchName   string
}

// prepareWorktree creates an isolated git worktree under os.TempDir() so multiple tasks
// can safely modify the same repository concurrently without touching the user's checkout.
func prepareWorktree(ctx context.Context, repoDir, taskID string) (*worktreeHandle, error) {
	if readGitBranch(repoDir) == "" {
		return nil, fmt.Errorf("directory %q is not a git repository", repoDir)
	}
	root := filepath.Join(os.TempDir(), "answerbit-worktrees")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("create worktree root: %w", err)
	}
	safeID := sanitizeWorktreeToken(taskID)
	branch := "answerbit/task-" + safeID
	target := filepath.Join(root, "task-"+safeID)

	wtCtx, cancel := context.WithTimeout(ctx, worktreeCmdTimeout)
	defer cancel()
	out, err := exec.CommandContext(
		wtCtx,
		"git", "-C", repoDir,
		"worktree", "add", "-b", branch, target, "HEAD",
	).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git worktree add failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return &worktreeHandle{
		repoDir:      repoDir,
		worktreePath: target,
		branchName:   branch,
	}, nil
}

// CleanupIfClean removes the worktree and temporary branch if the task produced no local changes;
// when changes exist, the worktree is preserved so the user can review or merge it.
func (h *worktreeHandle) CleanupIfClean(ctx context.Context) (preserved bool) {
	if h == nil {
		return false
	}
	wtCtx, cancel := context.WithTimeout(ctx, worktreeCmdTimeout)
	defer cancel()

	statusOut, err := exec.CommandContext(wtCtx, "git", "-C", h.worktreePath, "status", "--porcelain").Output()
	if err == nil && strings.TrimSpace(string(statusOut)) != "" {
		return true
	}
	// Also check if the agent committed directly to the temporary branch.
	aheadOut, aheadErr := exec.CommandContext(
		wtCtx, "git", "-C", h.worktreePath, "rev-list", "--count", "HEAD", "^ORIG_HEAD",
	).Output()
	if aheadErr == nil && strings.TrimSpace(string(aheadOut)) != "" && strings.TrimSpace(string(aheadOut)) != "0" {
		return true
	}

	_ = exec.CommandContext(wtCtx, "git", "-C", h.repoDir, "worktree", "remove", "--force", h.worktreePath).Run()
	_ = exec.CommandContext(wtCtx, "git", "-C", h.repoDir, "branch", "-D", h.branchName).Run()
	return false
}

func sanitizeWorktreeToken(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return b.String()
}
