package agui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

var preferredArgKeys = []string{
	"brand", "brand_id", "action", "breakdown", "query",
	"domain", "url", "title", "preset", "limit",
}

// SummarizeToolArgs extracts a compact, human-readable summary of key parameters from a JSON
// tool argument payload (e.g. "brand=Acme · breakdown=platform") for CLI and TUI progress views.
func SummarizeToolArgs(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || len(obj) == 0 {
		return ""
	}

	flat := make(map[string]string, len(obj))
	flattenPreviewArgs("", obj, 0, flat)
	if len(flat) == 0 {
		return ""
	}

	parts := make([]string, 0, 2)
	used := make(map[string]bool, 2)
	for _, k := range preferredArgKeys {
		if v, ok := flat[k]; ok {
			parts = append(parts, k+"="+v)
			used[k] = true
			if len(parts) == 2 {
				break
			}
		}
	}
	if len(parts) < 2 {
		keys := make([]string, 0, len(flat))
		for k := range flat {
			if !used[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			parts = append(parts, k+"="+flat[k])
			if len(parts) == 2 {
				break
			}
		}
	}
	return strings.Join(parts, " · ")
}

func flattenPreviewArgs(prefix string, obj map[string]any, depth int, out map[string]string) {
	if depth > 2 {
		return
	}
	for k, v := range obj {
		if strings.Contains(k, "token") || strings.Contains(k, "secret") || strings.Contains(k, "key") {
			continue
		}
		switch val := v.(type) {
		case string:
			s := strings.TrimSpace(val)
			if s == "" || strings.HasPrefix(s, "mcpv1_") {
				continue
			}
			runes := []rune(s)
			if len(runes) > 22 {
				s = string(runes[:21]) + "…"
			}
			key := k
			if prefix != "" && key != "preset" {
				key = prefix + "." + k
			}
			out[key] = s
		case float64:
			if val == float64(int64(val)) {
				out[k] = fmt.Sprintf("%d", int64(val))
			} else {
				out[k] = fmt.Sprintf("%g", val)
			}
		case bool:
			if val {
				out[k] = "true"
			}
		case map[string]any:
			flattenPreviewArgs(k, val, depth+1, out)
		}
	}
}
