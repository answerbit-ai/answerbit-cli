// Package updater checks and applies verified self-updates from GitHub Releases.
package updater

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/fsutil"
)

const (
	// DefaultRepo is the official GitHub repository publishing answerbit-cli releases.
	DefaultRepo = "answerbit-ai/answerbit-cli"
	// DefaultAPIBaseURL is the GitHub REST API root used for release lookups.
	DefaultAPIBaseURL = "https://api.github.com"

	defaultTimeout      = 60 * time.Second
	maxReleaseJSONBytes = 2 << 20
	maxArchiveBytes     = 128 << 20
	maxBinaryBytes      = 128 << 20
)

// Release describes a GitHub release and its downloadable assets.
type Release struct {
	TagName string  `json:"tag_name"`
	HTMLURL string  `json:"html_url"`
	Assets  []Asset `json:"assets"`
}

// Asset describes a single downloadable file attached to a GitHub release.
type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// CheckOptions configures release discovery and comparison.
type CheckOptions struct {
	Repo           string
	APIBaseURL     string
	CurrentVersion string
	TargetVersion  string
	GOOS           string
	GOARCH         string
	HTTPClient     *http.Client
}

// CheckResult reports whether a newer release is available for the target platform.
type CheckResult struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version"`
	UpdateAvailable bool   `json:"update_available"`
	ReleaseURL      string `json:"release_url,omitempty"`
	AssetName       string `json:"asset_name,omitempty"`
	AssetURL        string `json:"asset_url,omitempty"`
	ChecksumsURL    string `json:"checksums_url,omitempty"`
}

// Check queries GitHub Releases for the latest (or requested) version and resolves matching assets.
func Check(ctx context.Context, opts CheckOptions) (*CheckResult, error) {
	repo := strings.TrimSpace(opts.Repo)
	if repo == "" {
		repo = DefaultRepo
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = DefaultAPIBaseURL
	}
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := opts.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: defaultTimeout}
	}

	releaseURL := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
	if target := strings.TrimSpace(opts.TargetVersion); target != "" {
		if !strings.HasPrefix(target, "v") {
			target = "v" + target
		}
		releaseURL = fmt.Sprintf("%s/repos/%s/releases/tags/%s", apiBase, repo, target)
	}

	rel, err := fetchRelease(ctx, hc, releaseURL)
	if err != nil {
		return nil, err
	}

	assetName := ExpectedAssetName(rel.TagName, goos, goarch)
	res := &CheckResult{
		CurrentVersion:  opts.CurrentVersion,
		LatestVersion:   rel.TagName,
		UpdateAvailable: IsNewerVersion(opts.CurrentVersion, rel.TagName),
		ReleaseURL:      rel.HTMLURL,
		AssetName:       assetName,
	}
	for _, a := range rel.Assets {
		switch a.Name {
		case assetName:
			res.AssetURL = a.BrowserDownloadURL
		case "checksums.txt":
			res.ChecksumsURL = a.BrowserDownloadURL
		}
	}
	return res, nil
}

// Apply downloads the release archive, verifies its SHA256 digest against checksums.txt,
// extracts the answerbit binary, and atomically replaces execPath.
func Apply(ctx context.Context, hc *http.Client, check *CheckResult, execPath string) error {
	if check == nil || check.AssetURL == "" {
		return fmt.Errorf("release %s does not include asset %q", check.LatestVersion, check.AssetName)
	}
	if check.ChecksumsURL == "" {
		return fmt.Errorf("release %s is missing checksums.txt; refusing unverified install", check.LatestVersion)
	}
	if hc == nil {
		hc = &http.Client{Timeout: defaultTimeout}
	}

	checksumsRaw, err := downloadBytes(ctx, hc, check.ChecksumsURL, maxReleaseJSONBytes)
	if err != nil {
		return fmt.Errorf("download checksums.txt: %w", err)
	}
	expectedHash, err := lookupChecksum(checksumsRaw, check.AssetName)
	if err != nil {
		return err
	}

	archiveBytes, err := downloadBytes(ctx, hc, check.AssetURL, maxArchiveBytes)
	if err != nil {
		return fmt.Errorf("download %s: %w", check.AssetName, err)
	}

	sum := sha256.Sum256(archiveBytes)
	actualHash := hex.EncodeToString(sum[:])
	if !strings.EqualFold(actualHash, expectedHash) {
		return fmt.Errorf("SHA256 mismatch for %s: expected %s, got %s",
			check.AssetName, expectedHash, actualHash)
	}

	binName := "answerbit"
	if strings.HasSuffix(check.AssetName, ".zip") {
		binName = "answerbit.exe"
	}
	binBytes, err := extractBinary(check.AssetName, archiveBytes, binName)
	if err != nil {
		return err
	}

	resolvedExec := execPath
	if target, err := filepath.EvalSymlinks(execPath); err == nil {
		resolvedExec = target
	}
	return replaceExecutable(resolvedExec, binBytes, runtime.GOOS == "windows")
}

// replaceExecutable atomically replaces targetPath. On Windows, a running .exe cannot be
// overwritten directly, so it is moved aside to targetPath.old before writing the new binary.
func replaceExecutable(targetPath string, binBytes []byte, isWindows bool) error {
	mode := os.FileMode(0o755)
	if info, err := os.Stat(targetPath); err == nil {
		mode = info.Mode().Perm() | 0o100
	}

	if !isWindows {
		if err := fsutil.WriteFileAtomic(targetPath, binBytes, 0o755, mode); err != nil {
			return fmt.Errorf("replace binary %s: %w", targetPath, err)
		}
		return nil
	}

	backupPath := targetPath + ".old"
	_ = os.Remove(backupPath)
	if err := os.Rename(targetPath, backupPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("move running binary aside to %s: %w", backupPath, err)
	}
	if err := fsutil.WriteFileAtomic(targetPath, binBytes, 0o755, mode); err != nil {
		// Best-effort rollback so the user is never left without a working binary.
		_ = os.Rename(backupPath, targetPath)
		return fmt.Errorf("write replacement binary %s: %w", targetPath, err)
	}
	return nil
}

// ExpectedAssetName matches .goreleaser.yaml: answerbit_<version_without_v>_<os>_<arch>.(tar.gz|zip).
func ExpectedAssetName(tagName, goos, goarch string) string {
	ver := strings.TrimPrefix(strings.TrimSpace(tagName), "v")
	ext := "tar.gz"
	if goos == "windows" {
		ext = "zip"
	}
	return fmt.Sprintf("answerbit_%s_%s_%s.%s", ver, goos, goarch, ext)
}

// IsNewerVersion compares semantic versions and treats non-semver builds ("dev") as upgradable.
func IsNewerVersion(current, latest string) bool {
	curNums, curOK := parseSemver(current)
	latNums, latOK := parseSemver(latest)
	if !latOK {
		return false
	}
	if !curOK {
		return true
	}
	for i := 0; i < 3; i++ {
		if latNums[i] != curNums[i] {
			return latNums[i] > curNums[i]
		}
	}
	return false
}

func parseSemver(raw string) ([3]int, bool) {
	var out [3]int
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func fetchRelease(ctx context.Context, hc *http.Client, targetURL string) (*Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build release request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "answerbit-cli")

	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch release metadata: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseJSONBytes))
	if err != nil {
		return nil, fmt.Errorf("read release metadata: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("no release found at %s", targetURL)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GitHub release API returned HTTP %d", resp.StatusCode)
	}
	var rel Release
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("decode release metadata: %w", err)
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return nil, fmt.Errorf("release metadata missing tag_name")
	}
	return &rel, nil
}

func downloadBytes(ctx context.Context, hc *http.Client, targetURL string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "answerbit-cli")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, targetURL)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("downloaded file exceeds size limit of %d bytes", limit)
	}
	return data, nil
}

func lookupChecksum(checksums []byte, filename string) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(checksums))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && strings.TrimPrefix(fields[1], "*") == filename {
			return fields[0], nil
		}
	}
	return "", fmt.Errorf("checksums.txt does not contain an entry for %s", filename)
}

func extractBinary(archiveName string, raw []byte, binaryName string) ([]byte, error) {
	if strings.HasSuffix(archiveName, ".zip") {
		return extractFromZip(raw, binaryName)
	}
	return extractFromTarGz(raw, binaryName)
}

func extractFromTarGz(raw []byte, binaryName string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("open gzip archive: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if path.Base(hdr.Name) != binaryName {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBinaryBytes+1))
		if err != nil {
			return nil, fmt.Errorf("extract %s: %w", binaryName, err)
		}
		if int64(len(data)) > maxBinaryBytes {
			return nil, fmt.Errorf("extracted binary exceeds size limit")
		}
		return data, nil
	}
	return nil, fmt.Errorf("binary %q not found in release archive", binaryName)
}

func extractFromZip(raw []byte, binaryName string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("open zip archive: %w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || path.Base(f.Name) != binaryName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open %s in zip: %w", binaryName, err)
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxBinaryBytes+1))
		_ = rc.Close()
		if err != nil {
			return nil, fmt.Errorf("extract %s: %w", binaryName, err)
		}
		if int64(len(data)) > maxBinaryBytes {
			return nil, fmt.Errorf("extracted binary exceeds size limit")
		}
		return data, nil
	}
	return nil, fmt.Errorf("binary %q not found in zip archive", binaryName)
}
