//go:build darwin

package agentrunner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/answerbit-ai/answerbit-cli/internal/fsutil"
)

const launchAgentLabel = "com.answerbit.runner"

// ServiceInstallOptions configures OS background service registration for the runner.
type ServiceInstallOptions struct {
	BinaryPath string
	Args       []string
	LogDir     string
}

// InstallBackgroundService installs and loads a macOS user LaunchAgent for answerbit runner.
func InstallBackgroundService(opts ServiceInstallOptions) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	plistPath := filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
	logDir := opts.LogDir
	if logDir == "" {
		logDir = filepath.Join(home, ".answerbit", "logs")
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return "", fmt.Errorf("create log dir: %w", err)
	}

	programArgs := make([]string, 0, len(opts.Args)+1)
	programArgs = append(programArgs, xmlEscape(opts.BinaryPath))
	for _, a := range opts.Args {
		programArgs = append(programArgs, xmlEscape(a))
	}
	var argXML strings.Builder
	for _, a := range programArgs {
		argXML.WriteString("    <string>" + a + "</string>\n")
	}

	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
%s  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, launchAgentLabel, argXML.String(), xmlEscape(filepath.Join(logDir, "runner.out.log")), xmlEscape(filepath.Join(logDir, "runner.err.log")))

	if err := fsutil.WriteFileAtomic(plistPath, []byte(plist), 0o755, 0o644); err != nil {
		return "", fmt.Errorf("write LaunchAgent plist: %w", err)
	}
	_ = exec.Command("launchctl", "unload", plistPath).Run()
	if out, err := exec.Command("launchctl", "load", "-w", plistPath).CombinedOutput(); err != nil {
		return plistPath, fmt.Errorf("launchctl load failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return plistPath, nil
}

// UninstallBackgroundService unloads and removes the macOS user LaunchAgent.
func UninstallBackgroundService() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	plistPath := filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
	_ = exec.Command("launchctl", "unload", "-w", plistPath).Run()
	if err := os.Remove(plistPath); err != nil && !os.IsNotExist(err) {
		return plistPath, fmt.Errorf("remove LaunchAgent plist: %w", err)
	}
	return plistPath, nil
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&apos;")
	return r.Replace(s)
}
