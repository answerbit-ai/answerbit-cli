package mcpclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
)

func TestMCPClientListCallAutoRefreshAndKeyGuard(t *testing.T) {
	var (
		listCalls    atomic.Int32
		refreshCount atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("X-API-Key") != "" {
			t.Errorf("MCP client must never send X-API-Key header")
		}
		auth := r.Header.Get("Authorization")
		if auth == "Bearer expired-token" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32000,"message":"expired","data":{"code":"AUTH_REQUIRED","message":"expired"}}}`))
			return
		}
		if auth != "Bearer fresh-oauth-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		var req struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": ProtocolVersion,
					"serverInfo":      map[string]any{"name": "answerbit-geomcp", "version": "1.0.0"},
				},
			})
		case "tools/list":
			call := listCalls.Add(1)
			readOnly := true
			writeFalse := false
			if call == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"tools": []Tool{
							{
								Name:        "list_workspaces",
								Description: "List accessible workspaces",
								Annotations: &ToolAnnotations{ReadOnlyHint: &readOnly},
							},
						},
						"nextCursor": "page2",
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []Tool{
						{
							Name:        "manage_prompt",
							Description: "Prepare or commit prompt changes",
							Annotations: &ToolAnnotations{ReadOnlyHint: &writeFalse},
						},
					},
				},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"structuredContent": map[string]any{"ok": true, "workspaces": []string{"ws_1"}},
					"content":           []map[string]any{{"type": "text", "text": `{"ok":true}`}},
				},
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	// 1. Guardrail blocks OpenAPI keys (sk-...) from being sent to /mcp.
	badClient, err := New(Options{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
		TokenProvider: func(context.Context, bool) (string, error) {
			return "sk-openapi-key-never-for-mcp", nil
		},
	})
	if err != nil {
		t.Fatalf("New badClient: %v", err)
	}
	if _, err := badClient.Initialize(context.Background()); exitcode.FromError(err) != exitcode.Auth {
		t.Fatalf("expected exitcode.Auth when passing sk- key to /mcp, got %v", err)
	}

	// 2. Expired token triggers automatic forced refresh and retries cleanly.
	token := "expired-token"
	c, err := New(Options{
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
		TokenProvider: func(_ context.Context, forceRefresh bool) (string, error) {
			if forceRefresh {
				refreshCount.Add(1)
				token = "fresh-oauth-token"
			}
			return token, nil
		},
	})
	if err != nil {
		t.Fatalf("New client: %v", err)
	}

	info, err := c.Initialize(context.Background())
	if err != nil {
		t.Fatalf("Initialize failed after refresh: %v", err)
	}
	if info.ServerName != "answerbit-geomcp" || refreshCount.Load() != 1 {
		t.Fatalf("unexpected initialize info=%+v refreshCount=%d", info, refreshCount.Load())
	}

	// 3. ListTools follows nextCursor pagination and detects write annotations.
	tools, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	if len(tools) != 2 || tools[0].IsWrite() || !tools[1].IsWrite() {
		t.Fatalf("unexpected tools list: %+v", tools)
	}

	// 4. CallTool decodes structuredContent cleanly.
	res, err := c.CallTool(context.Background(), "list_workspaces", map[string]any{})
	if err != nil || res.IsError || !strings.Contains(string(res.StructuredContent), "ws_1") {
		t.Fatalf("unexpected CallTool result: res=%+v err=%v", res, err)
	}
}

func TestFlattenInputSchemaExpandsNestedObjectsAndDefs(t *testing.T) {
	raw := json.RawMessage(`{
		"type": "object",
		"required": ["brand"],
		"$defs": {
			"DateRange": {
				"type": "object",
				"properties": {
					"preset": {"type": "string", "enum": ["last_7d", "last_30d"], "default": "last_7d"}
				}
			}
		},
		"properties": {
			"brand": {"type": "string", "description": "Brand selector"},
			"scope": {
				"type": "object",
				"properties": {
					"date_range": {"$ref": "#/$defs/DateRange"},
					"compare_previous": {"type": "boolean", "default": false}
				}
			}
		}
	}`)
	fields := FlattenInputSchema(raw)
	got := make(map[string]SchemaField, len(fields))
	for _, f := range fields {
		got[f.Path] = f
	}
	if !got["brand"].Required || got["brand"].Type != "string" {
		t.Fatalf("unexpected brand field: %+v", got["brand"])
	}
	if got["scope.date_range.preset"].Type != "last_7d|last_30d" || got["scope.date_range.preset"].Default != "last_7d" {
		t.Fatalf("expected expanded $ref field scope.date_range.preset, got %+v", got["scope.date_range.preset"])
	}
	if got["scope.compare_previous"].Default != "false" {
		t.Fatalf("expected boolean default false, got %+v", got["scope.compare_previous"])
	}
}
