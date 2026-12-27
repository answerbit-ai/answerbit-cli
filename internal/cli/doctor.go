package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

type doctorCheck struct {
	Name       string `json:"name"`
	Status     string `json:"status"` // "pass", "warn", "fail", "skipped"
	Detail     string `json:"detail"`
	Hint       string `json:"hint,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

type doctorReport struct {
	OK      bool          `json:"ok"`
	Profile string        `json:"profile"`
	BaseURL string        `json:"base_url"`
	Checks  []doctorCheck `json:"checks"`
}

func newDoctorCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:     "doctor",
		GroupID: groupSetup,
		Short:   "Check local configuration, OpenAPI connectivity, MCP OAuth, and credit health",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDoctor(cmd.Context(), f)
		},
	}
}

func runDoctor(ctx context.Context, f *Factory) error {
	resolved, err := f.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}

	report := doctorReport{
		OK:      true,
		Profile: resolved.Profile,
		BaseURL: resolved.BaseURL,
	}
	var failErr error

	hasAPIKey := resolved.APIKey != ""
	hasOAuth := resolved.OAuth != nil &&
		(strings.TrimSpace(resolved.OAuth.AccessToken) != "" || strings.TrimSpace(resolved.OAuth.RefreshToken) != "")

	// 1. Check config file permissions.
	cfgPath := f.ConfigStore().Path()
	report.Checks = append(report.Checks, checkConfigPermissions(cfgPath))

	// 2. Check OpenAPI key and /api/v1/* health.
	switch {
	case hasAPIKey:
		report.Checks = append(report.Checks, doctorCheck{
			Name:   "openapi_key",
			Status: "pass",
			Detail: fmt.Sprintf("%s (%s)", config.MaskSecret(resolved.APIKey), resolved.APIKeySource),
		})
		checks, cerr := checkOpenAPIHealth(ctx, f, resolved)
		report.Checks = append(report.Checks, checks...)
		if cerr != nil {
			report.OK = false
			failErr = cerr
		}
	case hasOAuth:
		report.Checks = append(report.Checks, doctorCheck{
			Name:   "openapi_key",
			Status: "skipped",
			Detail: "not configured (optional for MCP-only usage)",
			Hint:   "run `answerbit auth login --api-key <key>` for Agent/OpenAPI commands",
		})
	default:
		report.OK = false
		report.Checks = append(report.Checks, doctorCheck{
			Name:   "openapi_key",
			Status: "fail",
			Detail: "no OpenAPI key configured",
			Hint:   "run `answerbit auth login --api-key <key>` or `answerbit auth login --oauth`",
		})
		failErr = exitcode.WithHint(
			exitcode.Auth,
			"doctor failed: no OpenAPI key or OAuth token configured",
			"run `answerbit auth login --api-key <key>` or `answerbit auth login --oauth`",
		)
	}

	// 3. Check MCP OAuth token and /mcp connectivity.
	if hasOAuth {
		detail := fmt.Sprintf("%s (%s", config.MaskSecret(resolved.OAuth.AccessToken), resolved.OAuthSource)
		if resolved.OAuth.Scope != "" {
			detail += ", scope=" + resolved.OAuth.Scope
		}
		detail += ")"
		report.Checks = append(report.Checks, doctorCheck{
			Name:   "mcp_oauth",
			Status: "pass",
			Detail: detail,
		})
		check, merr := checkMCPHealth(ctx, f, resolved)
		report.Checks = append(report.Checks, check)
		if merr != nil {
			report.OK = false
			if failErr == nil {
				failErr = merr
			}
		}
	} else {
		report.Checks = append(report.Checks, doctorCheck{
			Name:   "mcp_oauth",
			Status: "skipped",
			Detail: "not configured (optional for OpenAPI-only usage)",
			Hint:   "run `answerbit auth login --oauth` for MCP tools/schema/call",
		})
	}

	if f.Flags.JSON {
		if err := output.WriteJSON(f.IO.Out, report); err != nil {
			return err
		}
		return failErr
	}

	output.RenderHeader(f.IO, "Answerbit Doctor", report.Profile, report.BaseURL)
	_, _ = fmt.Fprintln(f.IO.Out)

	rows := make([][]string, 0, len(report.Checks))
	for _, c := range report.Checks {
		detail := c.Detail
		if c.Hint != "" {
			detail = fmt.Sprintf("%s (%s)", detail, c.Hint)
		}
		rows = append(rows, []string{c.Name, c.Status, detail})
	}
	if err := output.RenderTable(f.IO, []string{"CHECK", "STATUS", "DETAIL"}, rows); err != nil {
		return err
	}
	return failErr
}

func checkOpenAPIHealth(ctx context.Context, f *Factory, resolved config.Resolved) ([]doctorCheck, error) {
	apiClient, cerr := f.NewClient(resolved)
	if cerr != nil {
		return []doctorCheck{{
			Name:   "workspace_api",
			Status: "fail",
			Detail: cerr.Error(),
		}}, cerr
	}

	var (
		checks  []doctorCheck
		failErr error
	)
	start := time.Now()
	ws, werr := apiClient.GetWorkspace(ctx)
	rtt := time.Since(start).Milliseconds()
	if werr != nil {
		failErr = werr
		checks = append(checks, doctorCheck{
			Name:       "workspace_api",
			Status:     "fail",
			Detail:     werr.Error(),
			DurationMS: rtt,
		})
	} else {
		plan := "unknown"
		if ws.Data.Subscription != nil {
			plan = fmt.Sprintf("%s/%s", ws.Data.Subscription.Plan, ws.Data.Subscription.Status)
		}
		checks = append(checks, doctorCheck{
			Name:   "workspace_api",
			Status: "pass",
			Detail: fmt.Sprintf("%s (%d brands, plan=%s, %dms)",
				ws.Data.Workspace.Name, len(ws.Data.Brands), plan, rtt),
			DurationMS: rtt,
		})
	}

	cStart := time.Now()
	creds, crErr := apiClient.GetWorkspaceCredits(ctx)
	cRTT := time.Since(cStart).Milliseconds()
	if crErr != nil {
		checks = append(checks, doctorCheck{
			Name:       "credits_api",
			Status:     "warn",
			Detail:     crErr.Error(),
			DurationMS: cRTT,
		})
	} else if wc := creds.Data.WorkspaceCredits; wc != nil {
		status := "pass"
		hint := ""
		if wc.Available <= 0 {
			status = "warn"
			hint = "workspace available credits are depleted"
		}
		checks = append(checks, doctorCheck{
			Name:       "credits_api",
			Status:     status,
			Detail:     fmt.Sprintf("available=%d frozen=%d (%dms)", wc.Available, wc.Frozen, cRTT),
			Hint:       hint,
			DurationMS: cRTT,
		})
	} else {
		checks = append(checks, doctorCheck{
			Name:       "credits_api",
			Status:     "pass",
			Detail:     fmt.Sprintf("brand-scoped key (%d brands, %dms)", len(creds.Data.Brands), cRTT),
			DurationMS: cRTT,
		})
	}
	return checks, failErr
}

func checkMCPHealth(ctx context.Context, f *Factory, resolved config.Resolved) (doctorCheck, error) {
	mc, err := f.NewMCPClient(resolved)
	if err != nil {
		return doctorCheck{
			Name:   "mcp_endpoint",
			Status: "fail",
			Detail: err.Error(),
		}, err
	}
	start := time.Now()
	info, err := mc.Initialize(ctx)
	if err != nil {
		return doctorCheck{
			Name:       "mcp_endpoint",
			Status:     "fail",
			Detail:     err.Error(),
			DurationMS: time.Since(start).Milliseconds(),
		}, err
	}
	tools, terr := mc.ListTools(ctx)
	rtt := time.Since(start).Milliseconds()
	if terr != nil {
		return doctorCheck{
			Name:       "mcp_endpoint",
			Status:     "warn",
			Detail:     fmt.Sprintf("%s initialized, but tools/list failed: %v", info.ServerName, terr),
			DurationMS: rtt,
		}, nil
	}
	return doctorCheck{
		Name:       "mcp_endpoint",
		Status:     "pass",
		Detail:     fmt.Sprintf("%s %s (%d tools, %dms)", info.ServerName, info.ServerVersion, len(tools), rtt),
		DurationMS: rtt,
	}, nil
}

func checkConfigPermissions(path string) doctorCheck {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return doctorCheck{
			Name:   "config_file",
			Status: "pass",
			Detail: fmt.Sprintf("%s (not created yet; env-only mode)", path),
		}
	}
	if err != nil {
		return doctorCheck{
			Name:   "config_file",
			Status: "warn",
			Detail: err.Error(),
		}
	}
	perm := info.Mode().Perm()
	if perm&0o077 != 0 {
		return doctorCheck{
			Name:   "config_file",
			Status: "warn",
			Detail: fmt.Sprintf("%s has permissive mode %04o", path, perm),
			Hint:   fmt.Sprintf("run `chmod 600 %s`", path),
		}
	}
	return doctorCheck{
		Name:   "config_file",
		Status: "pass",
		Detail: fmt.Sprintf("%s (mode %04o)", path, perm),
	}
}
