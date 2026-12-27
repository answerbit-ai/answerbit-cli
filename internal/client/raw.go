package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
)

const maxRawResponseBytes = 16 << 20

// RawRequest describes an arbitrary OpenAPI v1 REST request sent through the escape hatch.
type RawRequest struct {
	Method  string
	Path    string
	Query   url.Values
	Headers map[string]string
	Body    []byte
}

// RawResponse holds the raw HTTP response returned by an OpenAPI v1 endpoint.
type RawResponse struct {
	StatusCode int
	Status     string
	Headers    http.Header
	Body       []byte
}

// NormalizeOpenAPIPath validates and normalizes a path to strictly stay under /api/v1/*.
// It refuses cross-surface paths such as /mcp or /geo/* to uphold credential isolation.
func NormalizeOpenAPIPath(raw string) (string, url.Values, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil, exitcode.New(exitcode.Usage, "API path is required")
	}
	if strings.Contains(trimmed, "://") {
		return "", nil, exitcode.New(exitcode.Usage, "pass a relative /api/v1/... path, not a full URL")
	}
	if strings.Contains(trimmed, "#") {
		return "", nil, exitcode.New(exitcode.Usage, "API path must not contain a URL fragment")
	}

	pathPart, rawQuery, _ := strings.Cut(trimmed, "?")
	for _, seg := range strings.Split(pathPart, "/") {
		if seg == ".." {
			return "", nil, exitcode.New(exitcode.Usage, "API path must not contain parent directory traversal")
		}
	}

	if !strings.HasPrefix(pathPart, "/") {
		pathPart = "/" + pathPart
	}
	cleaned := path.Clean(pathPart)
	if cleaned == "/mcp" || strings.HasPrefix(cleaned, "/mcp/") {
		return "", nil, exitcode.WithHint(
			exitcode.Usage,
			"OpenAPI key requests cannot target /mcp",
			"use `answerbit tools` or `answerbit call <tool>` with OAuth 2.1 for /mcp",
		)
	}
	if cleaned == "/geo" || strings.HasPrefix(cleaned, "/geo/") || strings.HasPrefix(cleaned, "/.well-known/") {
		return "", nil, exitcode.New(exitcode.Usage, fmt.Sprintf("path %q is outside /api/v1/*", cleaned))
	}

	if !strings.HasPrefix(cleaned, "/api/v1/") {
		if cleaned == "/api/v1" || cleaned == "/" {
			return "", nil, exitcode.New(exitcode.Usage, "API path must specify an endpoint under /api/v1/")
		}
		if strings.HasPrefix(cleaned, "/api/") {
			return "", nil, exitcode.New(exitcode.Usage, fmt.Sprintf("only /api/v1/* endpoints are supported (got %q)", cleaned))
		}
		cleaned = "/api/v1" + cleaned
	}

	var parsedQuery url.Values
	if rawQuery != "" {
		var err error
		parsedQuery, err = url.ParseQuery(rawQuery)
		if err != nil {
			return "", nil, exitcode.Wrap(exitcode.Usage, fmt.Sprintf("invalid query string %q", rawQuery), err)
		}
	}
	return cleaned, parsedQuery, nil
}

// DoRaw sends a validated HTTP request strictly under /api/v1/* using the configured OpenAPI key.
func (c *Client) DoRaw(ctx context.Context, reqSpec RawRequest) (*RawResponse, error) {
	method := strings.ToUpper(strings.TrimSpace(reqSpec.Method))
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return nil, exitcode.New(exitcode.Usage,
			fmt.Sprintf("unsupported HTTP method %q (use GET, POST, PUT, PATCH, or DELETE)", reqSpec.Method))
	}

	cleanPath, inlineQuery, err := NormalizeOpenAPIPath(reqSpec.Path)
	if err != nil {
		return nil, err
	}

	mergedQuery := url.Values{}
	for k, vals := range inlineQuery {
		for _, v := range vals {
			mergedQuery.Add(k, v)
		}
	}
	for k, vals := range reqSpec.Query {
		for _, v := range vals {
			mergedQuery.Add(k, v)
		}
	}

	fullPath := cleanPath
	if encoded := mergedQuery.Encode(); encoded != "" {
		fullPath += "?" + encoded
	}

	safeHeaders := make(map[string]string, len(reqSpec.Headers))
	for k, v := range reqSpec.Headers {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "authorization" || lower == "x-api-key" {
			return nil, exitcode.New(exitcode.Usage,
				"do not pass Authorization or X-API-Key via -H; credentials are managed by `answerbit auth`")
		}
		safeHeaders[k] = v
	}

	resp, err := c.doHTTPWithRetry(ctx, method, fullPath, reqSpec.Body, "application/json", safeHeaders)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRawResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read response body from %s %s: %w", method, cleanPath, err)
	}
	return &RawResponse{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Headers:    resp.Header.Clone(),
		Body:       body,
	}, nil
}
