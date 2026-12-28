//go:build windows

package agentrunner

import (
	"fmt"
	"os/exec"
	"strings"
)

const windowsTaskName = "AnswerbitAgentRunner"

// ServiceInstallOptions configures OS background service registration for the runner.
type ServiceInstallOptions struct {
	BinaryPath string
	Args       []string
	LogDir     string
}

// InstallBackgroundService registers a Windows Scheduled Task running at user logon.
func InstallBackgroundService(opts ServiceInstallOptions) (string, error) {
	cmdParts := make([]string, 0, len(opts.Args)+1)
	cmdParts = append(cmdParts, `"`+opts.BinaryPath+`"`)
	for _, a := range opts.Args {
		if strings.ContainsAny(a, " \t") {
			cmdParts = append(cmdParts, `"`+a+`"`)
		} else {
			cmdParts = append(cmdParts, a)
		}
	}
	taskCmd := strings.Join(cmdParts, " ")
	out, err := exec.Command(
		"schtasks", "/Create", "/F",
		"/SC", "ONLOGON",
		"/TN", windowsTaskName,
		"/TR", taskCmd,
	).CombinedOutput()
	if err != nil {
		return windowsTaskName, fmt.Errorf("schtasks create failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	_ = exec.Command("schtasks", "/Run", "/TN", windowsTaskName).Run()
	return windowsTaskName, nil
}

// UninstallBackgroundService removes the Windows Scheduled Task.
func UninstallBackgroundService() (string, error) {
	_ = exec.Command("schtasks", "/End", "/TN", windowsTaskName).Run()
	out, err := exec.Command("schtasks", "/Delete", "/F", "/TN", windowsTaskName).CombinedOutput()
	if err != nil {
		return windowsTaskName, fmt.Errorf("schtasks delete failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return windowsTaskName, nil
}
