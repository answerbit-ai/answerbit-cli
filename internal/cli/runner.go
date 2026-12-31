package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/agentrunner"
	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/localagent"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

func newRunnerCommand(f *Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "runner",
		GroupID: groupCore,
		Short:   "Host self-managed AI coding CLIs (Claude Code, CodeBuddy, Codex, Cursor, Antigravity) for Answerbit",
		Long: "Run a lightweight self-hosted Agent Runner that discovers installed AI coding CLIs on " +
			"this machine, registers them with Answerbit over outbound HTTPS/SSE, and executes " +
			"dispatched tasks locally without exposing local credentials or files.",
	}
	cmd.AddCommand(
		newRunnerJoinCommand(f),
		newRunnerProbeCommand(f),
		newRunnerStartCommand(f),
		newRunnerStatusCommand(f),
		newRunnerInstallCommand(f),
		newRunnerUninstallCommand(f),
	)
	return cmd
}

func newRunnerJoinCommand(f *Factory) *cobra.Command {
	var (
		pairingCode string
		deviceName  string
	)
	cmd := &cobra.Command{
		Use:   "join",
		Short: "Pair this machine using a one-time pairing code from Answerbit Web",
		Example: "  answerbit runner join --token artp_...\n" +
			"  answerbit runner join --token artp_... --name \"Frank MacBook\"",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			code := strings.TrimSpace(pairingCode)
			if code == "" {
				return exitcode.New(exitcode.Usage, "--token is required (paste the one-time artp_... pairing code)")
			}
			resolved, err := f.ResolveConfig(config.Overrides{})
			if err != nil {
				return err
			}
			anonClient, err := f.NewAnonymousRunnerClient(resolved)
			if err != nil {
				return err
			}
			host, _ := os.Hostname()
			name := strings.TrimSpace(deviceName)
			if name == "" {
				name = host
			}
			machineKey, err := agentrunner.LoadOrCreateMachineKey(f.ConfigStore().Dir())
			if err != nil {
				return exitcode.Wrap(exitcode.General, "resolve machine key", err)
			}
			res, err := anonClient.ExchangeRunnerPairingCode(cmd.Context(), client.ExchangePairingCodeRequest{
				PairingCode: code,
				DeviceName:  name,
				MachineKey:  machineKey,
			})
			if err != nil {
				return err
			}
			cfg, err := f.ConfigStore().Load()
			if err != nil {
				return exitcode.Wrap(exitcode.General, "load config", err)
			}
			if cfg.Profiles == nil {
				cfg.Profiles = map[string]*config.Profile{}
			}
			prof := cfg.Profiles[resolved.Profile]
			if prof == nil {
				prof = &config.Profile{}
				cfg.Profiles[resolved.Profile] = prof
			}
			prof.RunnerToken = res.RunnerToken
			if strings.TrimSpace(f.Flags.BaseURL) != "" {
				prof.BaseURL = resolved.BaseURL
			}
			if cfg.CurrentProfile == "" {
				cfg.CurrentProfile = resolved.Profile
			}
			if err := f.ConfigStore().Save(cfg); err != nil {
				return exitcode.Wrap(exitcode.General, "save runner device token", err)
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, map[string]any{
					"token_id":     res.TokenID,
					"token_prefix": res.TokenPrefix,
					"device_name":  res.DeviceName,
					"profile":      resolved.Profile,
				})
			}
			_, _ = fmt.Fprintf(
				f.IO.Out,
				"Paired device %q (token %s) into profile %q. Run `answerbit runner start` to connect.\n",
				res.DeviceName,
				res.TokenPrefix,
				resolved.Profile,
			)
			return nil
		},
	}
	cmd.Flags().StringVar(&pairingCode, "token", "", "One-time pairing code (artp_...) generated in Answerbit Web")
	cmd.Flags().StringVar(&deviceName, "name", "", "Display name for this device (defaults to hostname)")
	return cmd
}

func newRunnerProbeCommand(f *Factory) *cobra.Command {
	var providers string
	cmd := &cobra.Command{
		Use:   "probe",
		Short: "Discover installed local agent CLIs on this machine",
		Example: "  answerbit runner probe\n" +
			"  answerbit runner probe --json",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list := localagent.Probe(cmd.Context(), splitCSV(providers))
			if f.Flags.JSON {
				if list == nil {
					list = []localagent.ProbedCLI{}
				}
				return output.WriteJSON(f.IO.Out, list)
			}
			if len(list) == 0 {
				_, _ = fmt.Fprintln(
					f.IO.Out,
					"No supported agent CLIs found (claude, codebuddy, codex, cursor, antigravity).",
				)
				return nil
			}
			rows := make([][]string, 0, len(list))
			for _, item := range list {
				rows = append(rows, []string{item.Provider, item.Version, item.Executable})
			}
			return output.RenderTable(f.IO, []string{"PROVIDER", "VERSION", "EXECUTABLE"}, rows)
		},
	}
	cmd.Flags().StringVar(
		&providers,
		"providers",
		"",
		"Comma-separated provider allowlist (claude,codebuddy,codex,cursor,antigravity)",
	)
	return cmd
}

func newRunnerStartCommand(f *Factory) *cobra.Command {
	var (
		machineName    string
		workdir        string
		workspaces     []string
		providers      string
		maxConcurrency int
		injectMCP      bool
	)
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start the self-hosted Agent Runner in the foreground",
		Example: "  answerbit runner start\n" +
			"  answerbit runner start --providers claude,codex --max-concurrency 2",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resolved, err := f.ResolveConfig(config.Overrides{})
			if err != nil {
				return err
			}
			apiClient, err := f.NewRunnerClient(resolved)
			if err != nil {
				return err
			}
			var wsList []string
			for _, item := range workspaces {
				wsList = append(wsList, splitCSV(item)...)
			}
			mcpToken := ""
			if resolved.OAuth != nil {
				mcpToken = strings.TrimSpace(resolved.OAuth.AccessToken)
			}
			svc, err := agentrunner.New(agentrunner.Options{
				Client:         apiClient,
				ConfigDir:      f.ConfigStore().Dir(),
				MachineName:    strings.TrimSpace(machineName),
				Workdir:        strings.TrimSpace(workdir),
				Workspaces:     wsList,
				Providers:      splitCSV(providers),
				MaxConcurrency: maxConcurrency,
				InjectMCP:      injectMCP,
				MCPToken:       mcpToken,
				LogOut:         f.IO.ErrOut,
			})
			if err != nil {
				return exitcode.Wrap(exitcode.General, "initialize agent runner", err)
			}
			return svc.Run(cmd.Context())
		},
	}
	cmd.Flags().StringVar(&machineName, "name", "", "Display name for this machine (defaults to hostname)")
	cmd.Flags().StringVar(&workdir, "workdir", "", "Default working directory for agent CLI runs")
	cmd.Flags().StringArrayVar(
		&workspaces,
		"workspaces",
		nil,
		"Optional allowed root directories exposed to cloud selection (defaults to $HOME)",
	)
	cmd.Flags().StringVar(
		&providers,
		"providers",
		"",
		"Comma-separated provider allowlist (claude,codebuddy,codex,cursor,antigravity)",
	)
	cmd.Flags().IntVar(&maxConcurrency, "max-concurrency", 2, "Maximum concurrent local CLI tasks")
	cmd.Flags().BoolVar(
		&injectMCP,
		"inject-mcp",
		true,
		"Non-destructively inject Answerbit MCP into supported local CLIs per task",
	)
	return cmd
}

func newRunnerInstallCommand(f *Factory) *cobra.Command {
	var (
		machineName    string
		workspaces     []string
		providers      string
		maxConcurrency int
		injectMCP      bool
	)
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install and start Answerbit Agent Runner as a background OS service",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			exe, err := os.Executable()
			if err != nil {
				return exitcode.Wrap(exitcode.General, "locate answerbit binary", err)
			}
			exe, _ = filepath.Abs(exe)
			args := []string{"runner", "start"}
			if f.Flags.Profile != "" {
				args = append(args, "--profile", f.Flags.Profile)
			}
			if f.Flags.BaseURL != "" {
				args = append(args, "--base-url", f.Flags.BaseURL)
			}
			if strings.TrimSpace(machineName) != "" {
				args = append(args, "--name", strings.TrimSpace(machineName))
			}
			if strings.TrimSpace(providers) != "" {
				args = append(args, "--providers", strings.TrimSpace(providers))
			}
			if maxConcurrency > 0 {
				args = append(args, "--max-concurrency", strconv.Itoa(maxConcurrency))
			}
			if !injectMCP {
				args = append(args, "--inject-mcp=false")
			}
			for _, ws := range workspaces {
				if trimmed := strings.TrimSpace(ws); trimmed != "" {
					args = append(args, "--workspaces", trimmed)
				}
			}
			target, err := agentrunner.InstallBackgroundService(agentrunner.ServiceInstallOptions{
				BinaryPath: exe,
				Args:       args,
				LogDir:     filepath.Join(f.ConfigStore().Dir(), "logs"),
			})
			if err != nil {
				return exitcode.Wrap(exitcode.General, "install background runner service", err)
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, map[string]any{
					"installed": true,
					"service":   target,
				})
			}
			_, _ = fmt.Fprintf(f.IO.Out, "Installed and started background runner service: %s\n", target)
			return nil
		},
	}
	cmd.Flags().StringVar(&machineName, "name", "", "Display name for this machine")
	cmd.Flags().StringArrayVar(&workspaces, "workspaces", nil, "Optional allowed root directories")
	cmd.Flags().StringVar(&providers, "providers", "", "Comma-separated provider allowlist")
	cmd.Flags().IntVar(&maxConcurrency, "max-concurrency", 2, "Maximum concurrent local CLI tasks")
	cmd.Flags().BoolVar(
		&injectMCP,
		"inject-mcp",
		true,
		"Non-destructively inject Answerbit MCP into supported local CLIs per task",
	)
	return cmd
}

func newRunnerUninstallCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Stop and remove the Answerbit Agent Runner background OS service",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			target, err := agentrunner.UninstallBackgroundService()
			if err != nil {
				return exitcode.Wrap(exitcode.General, "uninstall background runner service", err)
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, map[string]any{
					"uninstalled": true,
					"service":     target,
				})
			}
			_, _ = fmt.Fprintf(f.IO.Out, "Removed background runner service: %s\n", target)
			return nil
		},
	}
}

func newRunnerStatusCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "List Agent Runners registered under your Answerbit account",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resolved, err := f.ResolveConfig(config.Overrides{})
			if err != nil {
				return err
			}
			apiClient, err := f.NewRunnerClient(resolved)
			if err != nil {
				return err
			}
			runners, err := apiClient.ListRunners(cmd.Context())
			if err != nil {
				return err
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, runners)
			}
			if len(runners) == 0 {
				_, _ = fmt.Fprintln(f.IO.Out, "No Agent Runners registered yet. Run `answerbit runner start`.")
				return nil
			}
			rows := make([][]string, 0, len(runners))
			for _, rt := range runners {
				rows = append(rows, []string{
					rt.RunnerID, rt.MachineName, rt.Provider, rt.Status, rt.CLIVersion,
				})
			}
			return output.RenderTable(f.IO, []string{"RUNNER ID", "MACHINE", "PROVIDER", "STATUS", "CLI VERSION"}, rows)
		},
	}
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
