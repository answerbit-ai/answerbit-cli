package agentrunner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/localagent"
)

type downloadedAttachments struct {
	dir   string
	files []localagent.AttachmentFile
}

func (d *downloadedAttachments) cleanup() {
	if d != nil && d.dir != "" {
		_ = os.RemoveAll(d.dir)
	}
}

func downloadTaskAttachments(
	ctx context.Context,
	apiClient *client.Client,
	taskID, taskToken string,
	attachments []client.RunnerTaskAttachment,
) (*downloadedAttachments, error) {
	if len(attachments) == 0 {
		return &downloadedAttachments{}, nil
	}
	dir, err := os.MkdirTemp("", "answerbit-att-*")
	if err != nil {
		return nil, fmt.Errorf("create attachment temp dir: %w", err)
	}
	_ = os.Chmod(dir, 0o700)
	out := &downloadedAttachments{
		dir:   dir,
		files: make([]localagent.AttachmentFile, 0, len(attachments)),
	}
	for i, att := range attachments {
		safeName := sanitizeLocalFileName(att.FileName, i)
		dest := filepath.Join(dir, fmt.Sprintf("%02d_%s", i+1, safeName))
		if err := apiClient.DownloadTaskAttachment(ctx, taskID, taskToken, att.AttachmentID, dest); err != nil {
			out.cleanup()
			return nil, fmt.Errorf("download attachment %s (%s): %w", att.AttachmentID, att.FileName, err)
		}
		out.files = append(out.files, localagent.AttachmentFile{
			AttachmentID: att.AttachmentID,
			FileName:     att.FileName,
			MimeType:     att.MimeType,
			Path:         dest,
		})
	}
	return out, nil
}

func sanitizeLocalFileName(raw string, idx int) string {
	base := strings.TrimSpace(filepath.Base(strings.ReplaceAll(raw, "\\", "/")))
	if base == "" || base == "." || base == "/" {
		return fmt.Sprintf("attachment_%d.bin", idx+1)
	}
	var b strings.Builder
	for _, r := range base {
		if r < 0x20 || r == '/' || r == '\\' || r == '\x7f' {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" {
		return fmt.Sprintf("attachment_%d.bin", idx+1)
	}
	return cleaned
}

func appendNonCodexAttachmentsPrompt(prompt string, provider string, files []localagent.AttachmentFile) string {
	if len(files) == 0 || provider == localagent.ProviderCodex {
		return prompt
	}
	var lines []string
	for _, f := range files {
		lines = append(lines, fmt.Sprintf("- %s (%s): %s", f.FileName, f.MimeType, f.Path))
	}
	return prompt + "\n\n<attached_local_files>\n" + strings.Join(lines, "\n") + "\n</attached_local_files>"
}
