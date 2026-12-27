// Package skill downloads and installs the official Answerbit Agent Skill from answerbit-ai/answerbit-mcp.
package skill

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/fsutil"
)

const (
	// DefaultArchiveURL is the official main-branch tarball of answerbit-ai/answerbit-mcp.
	DefaultArchiveURL = "https://github.com/answerbit-ai/answerbit-mcp/archive/refs/heads/main.tar.gz"
	// DefaultSkillSubpath is the skill directory inside answerbit-ai/answerbit-mcp.
	DefaultSkillSubpath = "skills/answerbit/"

	defaultDownloadTimeout = 45 * time.Second
	maxArchiveBytes        = 16 << 20
	maxSkillFileBytes      = 2 << 20
)

// InstallOptions controls where and how the Answerbit Agent Skill is installed.
type InstallOptions struct {
	ArchiveURL  string
	TargetDirs  []string
	HTTPClient  *http.Client
	SkillSubdir string
}

// InstallResult summarizes installed skill directories and file counts.
type InstallResult struct {
	SourceURL  string   `json:"source_url"`
	TargetDirs []string `json:"target_dirs"`
	Files      []string `json:"files"`
}

// DefaultTargetDirs resolves the standard local Agent Skill directories for the requested target mode
// ("auto", "agents", "claude", or "all").
func DefaultTargetDirs(target string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home directory: %w", err)
	}
	agentsDir := filepath.Join(home, ".agents", "skills", "answerbit")
	claudeDir := filepath.Join(home, ".claude", "skills", "answerbit")

	switch strings.ToLower(strings.TrimSpace(target)) {
	case "", "auto":
		dirs := []string{agentsDir}
		if info, err := os.Stat(filepath.Join(home, ".claude")); err == nil && info.IsDir() {
			dirs = append(dirs, claudeDir)
		}
		return dirs, nil
	case "agents":
		return []string{agentsDir}, nil
	case "claude":
		return []string{claudeDir}, nil
	case "all":
		return []string{agentsDir, claudeDir}, nil
	default:
		return nil, fmt.Errorf("unsupported --skill-target %q (use auto, agents, claude, or all)", target)
	}
}

// Install fetches the answerbit-mcp tarball and writes the skills/answerbit files atomically
// into every target directory.
func Install(ctx context.Context, opts InstallOptions) (*InstallResult, error) {
	archiveURL := strings.TrimSpace(opts.ArchiveURL)
	if archiveURL == "" {
		archiveURL = DefaultArchiveURL
	}
	subpath := strings.TrimSpace(opts.SkillSubdir)
	if subpath == "" {
		subpath = DefaultSkillSubpath
	}
	if !strings.HasSuffix(subpath, "/") {
		subpath += "/"
	}
	if len(opts.TargetDirs) == 0 {
		return nil, fmt.Errorf("at least one skill target directory is required")
	}

	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: defaultDownloadTimeout}
	}

	raw, err := fetchArchive(ctx, hc, archiveURL)
	if err != nil {
		return nil, err
	}
	files, err := extractSkillFiles(raw, subpath)
	if err != nil {
		return nil, err
	}
	if _, hasMain := files["SKILL.md"]; !hasMain {
		return nil, fmt.Errorf("skill archive did not contain %sSKILL.md", subpath)
	}

	relNames := make([]string, 0, len(files))
	for name := range files {
		relNames = append(relNames, name)
	}
	sort.Strings(relNames)

	cleanTargets := make([]string, 0, len(opts.TargetDirs))
	for _, dir := range opts.TargetDirs {
		absDir, err := filepath.Abs(dir)
		if err != nil {
			return nil, fmt.Errorf("resolve skill dir %s: %w", dir, err)
		}
		for _, rel := range relNames {
			dest := filepath.Join(absDir, filepath.FromSlash(rel))
			if !isWithinDir(absDir, dest) {
				return nil, fmt.Errorf("refusing path escape for %q", rel)
			}
			if err := fsutil.WriteFileAtomic(dest, files[rel], 0o755, 0o644); err != nil {
				return nil, fmt.Errorf("write skill file %s: %w", dest, err)
			}
		}
		cleanTargets = append(cleanTargets, absDir)
	}

	return &InstallResult{
		SourceURL:  archiveURL,
		TargetDirs: cleanTargets,
		Files:      relNames,
	}, nil
}

func fetchArchive(ctx context.Context, hc *http.Client, targetURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build skill download request: %w", err)
	}
	req.Header.Set("User-Agent", "answerbit-cli")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download skill archive: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("download skill archive returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxArchiveBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read skill archive: %w", err)
	}
	if int64(len(raw)) > maxArchiveBytes {
		return nil, fmt.Errorf("skill archive exceeds maximum size of %d bytes", maxArchiveBytes)
	}
	return raw, nil
}

func extractSkillFiles(raw []byte, subpath string) (map[string][]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("open skill gzip archive: %w", err)
	}
	defer func() { _ = gz.Close() }()

	files := make(map[string][]byte)
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read skill tar archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		// Strip the leading GitHub archive root directory (e.g. "answerbit-mcp-main/").
		cleanName := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		_, afterRoot, ok := strings.Cut(cleanName, "/")
		if !ok || !strings.HasPrefix(afterRoot, subpath) {
			continue
		}
		rel := strings.TrimPrefix(afterRoot, subpath)
		if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
			continue
		}
		base := path.Base(rel)
		if base == ".DS_Store" || strings.HasPrefix(base, "._") {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxSkillFileBytes+1))
		if err != nil {
			return nil, fmt.Errorf("extract skill file %s: %w", rel, err)
		}
		if int64(len(data)) > maxSkillFileBytes {
			return nil, fmt.Errorf("skill file %s exceeds maximum size", rel)
		}
		files[rel] = data
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no files found under %q in skill archive", subpath)
	}
	return files, nil
}

func isWithinDir(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
