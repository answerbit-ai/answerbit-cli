package skill

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallExtractsSkillFilesSafely(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	entries := map[string]string{
		"answerbit-mcp-main/skills/answerbit/SKILL.md":                 "# Answerbit Skill\n",
		"answerbit-mcp-main/skills/answerbit/references/tool-guide.md": "# Tool Guide\n",
		"answerbit-mcp-main/skills/answerbit/.DS_Store":                "ignore-me",
		"answerbit-mcp-main/README.md":                                 "repo readme",
		"answerbit-mcp-main/skills/answerbit/../../evil.txt":           "traversal",
	}
	for name, content := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(content)),
		}); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	_ = tw.Close()
	_ = gz.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()

	target := filepath.Join(t.TempDir(), "skills", "answerbit")
	res, err := Install(context.Background(), InstallOptions{
		ArchiveURL: srv.URL + "/main.tar.gz",
		TargetDirs: []string{target},
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if len(res.Files) != 2 {
		t.Fatalf("expected exactly 2 safe skill files, got %v", res.Files)
	}
	data, err := os.ReadFile(filepath.Join(target, "SKILL.md"))
	if err != nil || string(data) != "# Answerbit Skill\n" {
		t.Fatalf("unexpected SKILL.md: err=%v data=%q", err, string(data))
	}
	if _, err := os.Stat(filepath.Join(target, "references", "tool-guide.md")); err != nil {
		t.Fatalf("expected references/tool-guide.md installed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, ".DS_Store")); !os.IsNotExist(err) {
		t.Fatalf(".DS_Store should not be installed")
	}
}
