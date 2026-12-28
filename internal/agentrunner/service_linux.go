//go:build linux

package agentrunner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/answerbit-ai/answerbit-cli/internal/fsutil"
)

const systemdUnitName = "answerbit-runner.service"

// ServiceInstallOptions configures OS background service registration for the runner.
type ServiceInstallOptions struct {
	BinaryPath string
	Args       []string
	LogDir     string
}

// InstallBackgroundService installs and enables a systemd --user service for answerbit runner.
func InstallBackgroundService(opts ServiceInstallOptions) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	unitPath := filepath.Join(home, ".config", "systemd", "user", systemdUnitName)
	parts := make([]string, 0, len(opts.Args)+1)
	parts = append(parts, quoteSystemdArg(opts.BinaryPath))
	for _, a := range opts.Args {
		parts = append(parts, quoteSystemdArg(a))
	}
	unit := fmt.Sprintf(`[Unit]
Description=Answerbit Self-Hosted Agent Runner
After=network-online.target

[Service]
Type=simple
ExecStart=%s
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
`, strings.Join(parts, " "))

	if err := fsutil.WriteFileAtomic(unitPath, []byte(unit), 0o755, 0o644); err != nil {
		return "", fmt.Errorf("write systemd user unit: %w", err)
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	if out, err := exec.Command("systemctl", "--user", "enable", "--now", systemdUnitName).CombinedOutput(); err != nil {
		return unitPath, fmt.Errorf("systemctl enable failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return unitPath, nil
}

// UninstallBackgroundService disables and removes the systemd --user unit.
func UninstallBackgroundService() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	unitPath := filepath.Join(home, ".config", "systemd", "user", systemdUnitName)
	_ = exec.Command("systemctl", "--user", "disable", "--now", systemdUnitName).Run()
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return unitPath, fmt.Errorf("remove systemd user unit: %w", err)
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	return unitPath, nil
}

func quoteSystemdArg(s string) string {
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}
