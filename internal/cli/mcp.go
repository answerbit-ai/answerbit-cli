package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/mcpclient"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

const maxToolInputBytes = 4 << 20

func newToolsCommand(f *Factory) *cobra.Command {
	var (
		query     string
		readOnly  bool
		writeOnly bool
		wide      bool
	)
	cmd := &cobra.Command{
		Use:     "tools",
		GroupID: groupMCP,
		Short:   "Dynamically list Answerbit MCP tools exposed by /mcp",
		Long: "Connect to Answerbit /mcp via OAuth 2.1 and list all tools dynamically exposed " +
			"by the server without relying on any hardcoded local tool catalog.",
		Example: "  answerbit tools\n" +
			"  answerbit tools --query visibility\n" +
			"  answerbit tools --write-only\n" +
			"  answerbit tools --wide\n" +
			"  answerbit tools --json",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if readOnly && writeOnly {
				return exitcode.New(exitcode.Usage, "--read-only and --write-only cannot be used together")
			}
			return runToolsList(cmd.Context(), f, strings.TrimSpace(query), readOnly, writeOnly, wide)
		},
	}
	cmd.Flags().StringVar(&query, "query", "", "Filter tools by case-insensitive name or description substring")
	cmd.Flags().BoolVar(&readOnly, "read-only", false, "Show only read-only MCP tools")
	cmd.Flags().BoolVar(&writeOnly, "write-only", false, "Show only write-capable MCP tools")
	cmd.Flags().BoolVar(&wide, "wide", false, "Show full multi-line tool descriptions without single-line truncation")
	return cmd
}

func runToolsList(ctx context.Context, f *Factory, query string, readOnly, writeOnly, wide bool) error {
	resolved, err := f.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}
	mc, err := f.NewMCPClient(resolved)
	if err != nil {
		return err
	}
	tools, err := mc.ListTools(ctx)
	if err != nil {
		return err
	}

	filtered := filterMCPTools(tools, query, readOnly, writeOnly)
	if f.Flags.JSON {
		if filtered == nil {
			filtered = []mcpclient.Tool{}
		}
		return output.WriteJSON(f.IO.Out, filtered)
	}
	if len(filtered) == 0 {
		_, _ = fmt.Fprintln(f.IO.Out, "No matching MCP tools found.")
		return nil
	}

	readCount, writeCount := 0, 0
	maxNameLen := len("TOOL")
	for _, t := range filtered {
		if t.IsWrite() {
			writeCount++
		} else {
			readCount++
		}
		if len(t.Name) > maxNameLen {
			maxNameLen = len(t.Name)
		}
	}

	summary := fmt.Sprintf("%d tools (%d read, %d write)", len(filtered), readCount, writeCount)
	output.RenderHeader(f.IO, "Answerbit MCP Tools", summary, resolved.BaseURL+"/mcp")
	_, _ = fmt.Fprintln(f.IO.Out)

	// Fit description cleanly on a single line based on active terminal width unless --wide is set.
	descBudget := max(min(f.IO.OutWidth, 132)-maxNameLen-12, 28)
	if !f.IO.IsOutTTY {
		descBudget = 96
	}

	rows := make([][]string, 0, len(filtered))
	for _, t := range filtered {
		mode := "read"
		if t.IsWrite() {
			mode = "write"
		}
		desc := firstLineClean(t.Description)
		if !wide {
			desc = output.TruncateWords(desc, descBudget)
		}
		rows = append(rows, []string{t.Name, mode, desc})
	}
	return output.RenderTable(f.IO, []string{"TOOL", "MODE", "DESCRIPTION"}, rows)
}

func newSchemaCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:     "schema <tool_name>",
		GroupID: groupMCP,
		Short:   "Inspect the live JSON input schema of an Answerbit MCP tool",
		Example: "  answerbit schema list_workspaces\n" +
			"  answerbit schema get_brand_visibility\n" +
			"  answerbit schema get_brand_visibility --json",
		ValidArgsFunction: completeMCPToolNames(f),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
				return exitcode.New(exitcode.Usage, "exactly one <tool_name> argument is required")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return runToolSchema(cmd.Context(), f, strings.TrimSpace(args[0]))
		},
	}
}

func runToolSchema(ctx context.Context, f *Factory, toolName string) error {
	resolved, err := f.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}
	mc, err := f.NewMCPClient(resolved)
	if err != nil {
		return err
	}
	tool, err := mc.GetTool(ctx, toolName)
	if err != nil {
		return err
	}

	if f.Flags.JSON {
		return output.WriteJSON(f.IO.Out, tool)
	}

	mode := "read"
	if tool.IsWrite() {
		mode = "write (prepare → commit)"
	}
	output.RenderHeader(f.IO, tool.Name, mode)
	if desc := strings.TrimSpace(tool.Description); desc != "" {
		_, _ = fmt.Fprintf(f.IO.Out, "\n%s\n", desc)
	}

	fields := mcpclient.FlattenInputSchema(tool.InputSchema)
	if len(fields) == 0 {
		_, _ = fmt.Fprintln(f.IO.Out, "\nNo input parameters.")
		return nil
	}

	rows := make([][]string, 0, len(fields))
	for _, field := range fields {
		req := ""
		if field.Required {
			req = "yes"
		}
		desc := output.TruncateWords(firstLineClean(field.Description), 64)
		rows = append(rows, []string{field.Path, field.Type, req, field.Default, desc})
	}
	_, _ = fmt.Fprintln(f.IO.Out)
	if err := output.RenderTable(f.IO, []string{"PARAMETER", "TYPE", "REQ", "DEFAULT", "DESCRIPTION"}, rows); err != nil {
		return err
	}

	// Render a ready-to-copy invocation hint populated with required parameter placeholders.
	theme := output.NewTheme(output.ColorEnabled(f.IO.IsOutTTY))
	_, _ = fmt.Fprintf(f.IO.Out, "\n%s %s\n",
		theme.Subtle("Example:"),
		theme.Bold(buildToolCallExample(tool, fields)),
	)
	return nil
}

func buildToolCallExample(tool *mcpclient.Tool, fields []mcpclient.SchemaField) string {
	var b strings.Builder
	b.WriteString("answerbit call ")
	b.WriteString(tool.Name)
	added := 0
	for _, f := range fields {
		if !f.Required || f.Type == "object" {
			continue
		}
		placeholder := "<value>"
		switch {
		case f.Path == "action" && tool.IsWrite():
			placeholder = "prepare"
		case strings.Contains(f.Type, "|"):
			placeholder = strings.Split(f.Type, "|")[0]
		case f.Type == "boolean":
			placeholder = "true"
		case f.Type == "integer" || f.Type == "number":
			placeholder = "10"
		case strings.HasPrefix(f.Type, "[]"):
			placeholder = `["..."]`
		default:
			placeholder = fmt.Sprintf("<%s>", strings.ReplaceAll(f.Path, ".", "_"))
		}
		fmt.Fprintf(&b, " --arg %s=%s", f.Path, placeholder)
		added++
		if added >= 4 {
			break
		}
	}
	return b.String()
}

type callOptions struct {
	factory   *Factory
	args      []string
	inputJSON string
	inputFile string
}

func newCallCommand(f *Factory) *cobra.Command {
	opts := &callOptions{factory: f}
	cmd := &cobra.Command{
		Use:     "call <tool_name>",
		GroupID: groupMCP,
		Short:   "Invoke any Answerbit MCP tool dynamically via /mcp",
		Long: "Call an Answerbit MCP tool over Streamable HTTP with OAuth 2.1 authentication. " +
			"Write tools preserve the server-enforced two-step prepare → commit confirmation flow.",
		Example: "  answerbit call list_workspaces\n" +
			"  answerbit call get_brand_visibility --arg brand=\"My Brand\" --arg scope.date_range.preset=last_7d\n" +
			"  answerbit call create_prompts --input '{\"action\":\"prepare\",\"brand\":\"My Brand\",\"prompts\":[\"...\"]}'\n" +
			"  answerbit call list_brands --input-file params.json --json",
		ValidArgsFunction: completeMCPToolNames(f),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
				return exitcode.New(exitcode.Usage, "exactly one <tool_name> argument is required")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return opts.run(cmd.Context(), strings.TrimSpace(args[0]))
		},
	}
	cmd.Flags().StringArrayVar(&opts.args, "arg", nil,
		"Tool argument as key=value (repeatable; supports dot paths like scope.date_range.preset=last_7d)")
	cmd.Flags().StringVar(&opts.inputJSON, "input", "", "Raw JSON object of tool arguments")
	cmd.Flags().StringVar(&opts.inputFile, "input-file", "", "Read JSON arguments object from a file (or '-' for stdin)")
	return cmd
}

func (o *callOptions) run(ctx context.Context, toolName string) error {
	arguments, err := buildToolArguments(o.factory.IO.In, o.inputFile, o.inputJSON, o.args)
	if err != nil {
		return exitcode.Wrap(exitcode.Usage, err.Error(), err)
	}

	resolved, err := o.factory.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}
	mc, err := o.factory.NewMCPClient(resolved)
	if err != nil {
		return err
	}

	res, err := mc.CallTool(ctx, toolName, arguments)
	if err != nil {
		return err
	}

	if o.factory.Flags.JSON {
		if len(res.StructuredContent) > 0 && !res.IsError {
			var decoded any
			if json.Unmarshal(res.StructuredContent, &decoded) == nil {
				return output.WriteJSON(o.factory.IO.Out, decoded)
			}
		}
		if err := output.WriteJSON(o.factory.IO.Out, res); err != nil {
			return err
		}
		if res.IsError {
			return exitcode.New(exitcode.General, firstNonEmpty(res.FirstText(), "MCP tool returned an error"))
		}
		return nil
	}

	if res.IsError {
		msg := firstNonEmpty(res.FirstText(), string(res.StructuredContent), "MCP tool returned an error")
		return exitcode.New(exitcode.General, msg)
	}

	var confirmToken string
	if len(res.StructuredContent) > 0 {
		var decoded any
		if json.Unmarshal(res.StructuredContent, &decoded) == nil {
			confirmToken = findConfirmationToken(decoded)
			if err := output.WritePrettyJSON(o.factory.IO, decoded, false); err != nil {
				return err
			}
		} else {
			_, _ = fmt.Fprintln(o.factory.IO.Out, string(res.StructuredContent))
		}
	} else if txt := strings.TrimSpace(res.FirstText()); txt != "" {
		var decoded any
		if json.Unmarshal([]byte(txt), &decoded) == nil {
			confirmToken = findConfirmationToken(decoded)
			if err := output.WritePrettyJSON(o.factory.IO, decoded, false); err != nil {
				return err
			}
		} else {
			_, _ = fmt.Fprintln(o.factory.IO.Out, txt)
		}
	}

	if confirmToken != "" && !o.factory.Flags.Quiet {
		theme := output.NewTheme(output.ColorEnabled(o.factory.IO.IsErrTTY))
		_, _ = fmt.Fprintf(o.factory.IO.ErrOut,
			"\n%s %s\n  %s\n",
			theme.Accent(output.IconAgent),
			theme.Subtle("Write action prepared. Review the preview above, then commit with:"),
			theme.Bold(fmt.Sprintf("answerbit call %s --arg action=commit --arg confirmation_token=%s",
				toolName, confirmToken)),
		)
	}
	return nil
}

func filterMCPTools(tools []mcpclient.Tool, query string, readOnly, writeOnly bool) []mcpclient.Tool {
	needle := strings.ToLower(strings.TrimSpace(query))
	out := make([]mcpclient.Tool, 0, len(tools))
	for _, t := range tools {
		isWrite := t.IsWrite()
		if readOnly && isWrite {
			continue
		}
		if writeOnly && !isWrite {
			continue
		}
		if needle != "" &&
			!strings.Contains(strings.ToLower(t.Name), needle) &&
			!strings.Contains(strings.ToLower(t.Description), needle) {
			continue
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

func firstLineClean(desc string) string {
	clean := strings.TrimSpace(desc)
	if idx := strings.IndexByte(clean, '\n'); idx >= 0 {
		clean = clean[:idx]
	}
	return strings.Join(strings.Fields(clean), " ")
}

func buildToolArguments(
	stdin io.Reader,
	inputFile string,
	inputJSON string,
	argPairs []string,
) (map[string]any, error) {
	args := make(map[string]any)

	if path := strings.TrimSpace(inputFile); path != "" {
		var raw []byte
		var err error
		if path == "-" {
			if stdin == nil {
				return nil, fmt.Errorf("stdin is unavailable for --input-file -")
			}
			raw, err = io.ReadAll(io.LimitReader(stdin, maxToolInputBytes+1))
		} else {
			raw, err = os.ReadFile(path)
		}
		if err != nil {
			return nil, fmt.Errorf("read --input-file %s: %w", path, err)
		}
		if len(raw) > maxToolInputBytes {
			return nil, fmt.Errorf("--input-file exceeds maximum size of %d bytes", maxToolInputBytes)
		}
		if err := mergeJSONObject(args, raw); err != nil {
			return nil, fmt.Errorf("parse --input-file %s: %w", path, err)
		}
	}

	if raw := strings.TrimSpace(inputJSON); raw != "" {
		if err := mergeJSONObject(args, []byte(raw)); err != nil {
			return nil, fmt.Errorf("parse --input JSON: %w", err)
		}
	}

	for _, pair := range argPairs {
		k, v, ok := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid --arg %q: expected key=value", pair)
		}
		setNestedArg(args, strings.Split(k, "."), parseArgValue(v))
	}
	return args, nil
}

func mergeJSONObject(dst map[string]any, raw []byte) error {
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	if parsed == nil {
		return fmt.Errorf("expected a JSON object")
	}
	for k, v := range parsed {
		dst[k] = v
	}
	return nil
}

func parseArgValue(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if trimmed == "true" || trimmed == "false" || trimmed == "null" ||
		strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") ||
		(strings.HasPrefix(trimmed, "\"") && strings.HasSuffix(trimmed, "\"")) {
		var v any
		if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
			return v
		}
	}
	if isNumericLiteral(trimmed) {
		var v any
		if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
			return v
		}
	}
	return raw
}

func isNumericLiteral(s string) bool {
	if s == "" {
		return false
	}
	body := s
	if body[0] == '-' {
		body = body[1:]
	}
	if len(body) == 0 {
		return false
	}
	if len(body) > 1 && body[0] == '0' && body[1] != '.' {
		return false
	}
	// Long digit strings (>=16 digits, e.g. snowflake IDs) stay strings to prevent float64 precision loss.
	if len(body) >= 16 && !strings.Contains(body, ".") {
		return false
	}
	hasDot := false
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == '.' {
			if hasDot {
				return false
			}
			hasDot = true
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func setNestedArg(dst map[string]any, path []string, value any) {
	curr := dst
	for i := 0; i < len(path)-1; i++ {
		key := strings.TrimSpace(path[i])
		if key == "" {
			continue
		}
		next, ok := curr[key].(map[string]any)
		if !ok {
			next = make(map[string]any)
			curr[key] = next
		}
		curr = next
	}
	last := strings.TrimSpace(path[len(path)-1])
	if last != "" {
		curr[last] = value
	}
}

func findConfirmationToken(v any) string {
	switch m := v.(type) {
	case map[string]any:
		if tok, ok := m["confirmation_token"].(string); ok && strings.TrimSpace(tok) != "" {
			return strings.TrimSpace(tok)
		}
		for _, child := range m {
			if tok := findConfirmationToken(child); tok != "" {
				return tok
			}
		}
	}
	return ""
}
