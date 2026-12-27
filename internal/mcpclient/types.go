// Package mcpclient implements a thin MCP Streamable HTTP client exclusively for Answerbit /mcp.
// It enforces strict OAuth Bearer authentication and never sends OpenAPI keys or X-API-Key headers.
package mcpclient

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// ProtocolVersion is the MCP Streamable HTTP protocol version negotiated with Answerbit.
	ProtocolVersion = "2025-06-18"
	mcpRoutePath    = "/mcp"
)

// ToolAnnotations carries optional MCP tool behavioral hints (e.g. read-only vs destructive).
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// Tool describes one dynamically projected MCP tool returned by tools/list.
type Tool struct {
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	InputSchema json.RawMessage  `json:"inputSchema,omitempty"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// IsWrite reports whether the tool is annotated as non-read-only or declares an action/commit write flow.
func (t Tool) IsWrite() bool {
	if t.Annotations != nil && t.Annotations.ReadOnlyHint != nil {
		return !*t.Annotations.ReadOnlyHint
	}
	if len(t.InputSchema) > 0 {
		if strings.Contains(string(t.InputSchema), `"confirmation_token"`) {
			return true
		}
	}
	return false
}

// ContentBlock represents a single item inside an MCP tool result's content array.
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// CallResult is the normalized result of an MCP tools/call invocation.
type CallResult struct {
	Content           []ContentBlock  `json:"content,omitempty"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// FirstText returns the concatenated text blocks from the tool result.
func (r CallResult) FirstText() string {
	parts := make([]string, 0, len(r.Content))
	for _, c := range r.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// ServerInfo describes the connected MCP server returned by initialize.
type ServerInfo struct {
	ProtocolVersion string `json:"protocolVersion,omitempty"`
	ServerName      string `json:"serverName,omitempty"`
	ServerVersion   string `json:"serverVersion,omitempty"`
	Instructions    string `json:"instructions,omitempty"`
}

// MCPError represents an HTTP or JSON-RPC error returned by /mcp.
type MCPError struct {
	StatusCode        int
	RPCErrorCode      int
	Code              string
	Message           string
	Retryable         bool
	RetryAfterSeconds int64
	RequestID         string
}

func (e *MCPError) Error() string {
	var b strings.Builder
	switch {
	case e.Code != "" && e.Message != "":
		fmt.Fprintf(&b, "%s: %s", e.Code, e.Message)
	case e.Message != "":
		b.WriteString(e.Message)
	case e.Code != "":
		b.WriteString(e.Code)
	default:
		fmt.Fprintf(&b, "MCP request failed with HTTP %d", e.StatusCode)
	}
	if e.RequestID != "" {
		fmt.Fprintf(&b, " (request_id=%s)", e.RequestID)
	}
	return b.String()
}
