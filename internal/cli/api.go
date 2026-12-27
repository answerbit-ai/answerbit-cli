package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

const maxAPIRequestBodyBytes = 8 << 20

type apiOptions struct {
	factory        *Factory
	queries        []string
	headers        []string
	data           string
	inputFile      string
	idempotencyKey string
	include        bool
}

func newAPICommand(f *Factory) *cobra.Command {
	opts := &apiOptions{factory: f}
	cmd := &cobra.Command{
		Use:     "api <METHOD> <path>",
		GroupID: groupOpenAPI,
		Short:   "Send a raw authenticated request to any Answerbit OpenAPI v1 endpoint",
		Long: "Low-level escape hatch for Answerbit Data API endpoints under /api/v1/*. " +
			"Authenticates with the active OpenAPI key and refuses non-/api/v1 paths such as /mcp.",
		Example: "  answerbit api GET /api/v1/workspace\n" +
			"  answerbit api GET prompts --query brand_id=12345 --query page_size=20\n" +
			"  answerbit api POST /api/v1/reports/overview -d '{\"brand_id\":\"12345\"}'\n" +
			"  answerbit api POST /api/v1/prompts --input prompt.json --idempotency-key my-key-1",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 2 {
				return exitcode.New(exitcode.Usage, "expected <METHOD> <path> (e.g. `answerbit api GET /api/v1/workspace`)")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return opts.run(cmd.Context(), args[0], args[1])
		},
	}

	cmd.Flags().StringArrayVar(&opts.queries, "query", nil, "Query parameter as key=value (repeatable)")
	cmd.Flags().StringArrayVarP(&opts.headers, "header", "H", nil, "Extra HTTP header as \"Key: Value\" (repeatable)")
	cmd.Flags().StringVarP(&opts.data, "data", "d", "", "Raw JSON request body string")
	cmd.Flags().StringVar(&opts.inputFile, "input", "", "Read raw request body from file (or '-' for stdin)")
	cmd.Flags().StringVar(&opts.idempotencyKey, "idempotency-key", "", "Optional Idempotency-Key request header")
	cmd.Flags().BoolVarP(&opts.include, "include", "i", false, "Include HTTP status and response headers in output")
	return cmd
}

func (o *apiOptions) run(ctx context.Context, method, rawPath string) error {
	if strings.TrimSpace(o.data) != "" && strings.TrimSpace(o.inputFile) != "" {
		return exitcode.New(exitcode.Usage, "--data and --input cannot be used together")
	}

	query := url.Values{}
	for _, pair := range o.queries {
		k, v, ok := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return exitcode.New(exitcode.Usage, fmt.Sprintf("invalid --query %q: expected key=value", pair))
		}
		query.Add(k, v)
	}

	headers := make(map[string]string, len(o.headers)+1)
	for _, h := range o.headers {
		k, v, ok := strings.Cut(h, ":")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return exitcode.New(exitcode.Usage, fmt.Sprintf("invalid --header %q: expected \"Key: Value\"", h))
		}
		headers[k] = strings.TrimSpace(v)
	}
	if key := strings.TrimSpace(o.idempotencyKey); key != "" {
		headers["Idempotency-Key"] = key
	}

	var body []byte
	switch {
	case strings.TrimSpace(o.data) != "":
		body = []byte(o.data)
	case strings.TrimSpace(o.inputFile) != "":
		path := strings.TrimSpace(o.inputFile)
		var err error
		if path == "-" {
			if o.factory.IO.In == nil {
				return exitcode.New(exitcode.Usage, "stdin is unavailable for --input -")
			}
			body, err = io.ReadAll(io.LimitReader(o.factory.IO.In, maxAPIRequestBodyBytes+1))
		} else {
			body, err = os.ReadFile(path)
		}
		if err != nil {
			return exitcode.Wrap(exitcode.Usage, fmt.Sprintf("read --input %s", path), err)
		}
		if len(body) > maxAPIRequestBodyBytes {
			return exitcode.New(exitcode.Usage,
				fmt.Sprintf("request body exceeds maximum size of %d bytes", maxAPIRequestBodyBytes))
		}
	}

	resolved, err := o.factory.ResolveConfig(config.Overrides{})
	if err != nil {
		return err
	}
	apiClient, err := o.factory.NewClient(resolved)
	if err != nil {
		return err
	}

	resp, err := apiClient.DoRaw(ctx, client.RawRequest{
		Method:  method,
		Path:    rawPath,
		Query:   query,
		Headers: headers,
		Body:    body,
	})
	if err != nil {
		return err
	}

	if o.include && !o.factory.Flags.JSON {
		_, _ = fmt.Fprintf(o.factory.IO.Out, "HTTP %s\n", resp.Status)
		keys := make([]string, 0, len(resp.Headers))
		for k := range resp.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			for _, v := range resp.Headers[k] {
				_, _ = fmt.Fprintf(o.factory.IO.Out, "%s: %s\n", k, v)
			}
		}
		_, _ = fmt.Fprintln(o.factory.IO.Out)
	}

	if len(resp.Body) == 0 {
		return nil
	}
	var decoded any
	if json.Unmarshal(resp.Body, &decoded) == nil {
		return output.WritePrettyJSON(o.factory.IO, decoded, o.factory.Flags.JSON)
	}
	_, err = o.factory.IO.Out.Write(resp.Body)
	if err == nil && resp.Body[len(resp.Body)-1] != '\n' {
		_, err = fmt.Fprintln(o.factory.IO.Out)
	}
	return err
}
