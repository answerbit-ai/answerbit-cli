package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestTarGz(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name: name,
		Mode: 0o755,
		Size: int64(len(payload)),
	}); err != nil {
		t.Fatalf("tar header: %v", err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatalf("tar write: %v", err)
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestCheckApplyAndSHA256Rejection(t *testing.T) {
	newBin := []byte("#!/bin/sh\necho answerbit-v0.2.0\n")
	archive := buildTestTarGz(t, "answerbit", newBin)
	sum := sha256.Sum256(archive)
	validHash := hex.EncodeToString(sum[:])

	assetName := ExpectedAssetName("v0.2.0", "darwin", "arm64")
	corruptChecksum := false

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/answerbit-ai/answerbit-cli/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(Release{
				TagName: "v0.2.0",
				HTMLURL: srv.URL + "/releases/v0.2.0",
				Assets: []Asset{
					{Name: assetName, BrowserDownloadURL: srv.URL + "/download/" + assetName},
					{Name: "checksums.txt", BrowserDownloadURL: srv.URL + "/download/checksums.txt"},
				},
			})
		case "/download/" + assetName:
			_, _ = w.Write(archive)
		case "/download/checksums.txt":
			hash := validHash
			if corruptChecksum {
				hash = strings.Repeat("0", 64)
			}
			_, _ = w.Write([]byte(hash + "  " + assetName + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Version comparison works as expected.
	if !IsNewerVersion("v0.1.0", "v0.2.0") || IsNewerVersion("v0.2.0", "v0.2.0") || !IsNewerVersion("dev", "v0.1.0") {
		t.Fatal("unexpected IsNewerVersion results")
	}

	// 2. Check finds the newer release and resolves matching assets.
	check, err := Check(context.Background(), CheckOptions{
		APIBaseURL:     srv.URL,
		CurrentVersion: "v0.1.0",
		GOOS:           "darwin",
		GOARCH:         "arm64",
		HTTPClient:     srv.Client(),
	})
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if !check.UpdateAvailable || check.LatestVersion != "v0.2.0" || check.AssetURL == "" {
		t.Fatalf("unexpected CheckResult: %+v", check)
	}

	// 3. Corrupted checksum must refuse to overwrite the binary.
	execPath := filepath.Join(t.TempDir(), "answerbit")
	if err := os.WriteFile(execPath, []byte("old-binary"), 0o755); err != nil {
		t.Fatalf("seed old binary: %v", err)
	}
	corruptChecksum = true
	if err := Apply(context.Background(), srv.Client(), check, execPath); err == nil ||
		!strings.Contains(err.Error(), "SHA256 mismatch") {
		t.Fatalf("expected SHA256 mismatch error, got %v", err)
	}
	stillOld, _ := os.ReadFile(execPath)
	if string(stillOld) != "old-binary" {
		t.Fatalf("binary should remain untouched on checksum mismatch, got %q", string(stillOld))
	}

	// 4. Valid checksum atomically replaces the binary.
	corruptChecksum = false
	if err := Apply(context.Background(), srv.Client(), check, execPath); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	got, err := os.ReadFile(execPath)
	if err != nil || string(got) != string(newBin) {
		t.Fatalf("unexpected replaced binary: err=%v content=%q", err, string(got))
	}
}

func TestReplaceExecutableWindowsTwoStep(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "answerbit.exe")
	if err := os.WriteFile(target, []byte("old-exe"), 0o755); err != nil {
		t.Fatalf("seed old exe: %v", err)
	}
	if err := replaceExecutable(target, []byte("new-exe"), true); err != nil {
		t.Fatalf("windows two-step replace failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "new-exe" {
		t.Fatalf("expected new-exe at target, got %q err=%v", string(got), err)
	}
	old, err := os.ReadFile(target + ".old")
	if err != nil || string(old) != "old-exe" {
		t.Fatalf("expected old-exe preserved at .old, got %q err=%v", string(old), err)
	}
}
