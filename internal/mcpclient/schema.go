package mcpclient

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// SchemaField represents a flattened leaf or container parameter extracted from a tool's JSON Schema.
type SchemaField struct {
	Path        string
	Type        string
	Required    bool
	Default     string
	Description string
}

// FlattenInputSchema recursively expands nested object properties and $defs/$ref references
// into dot-delimited parameter paths matching `answerbit call --arg key.sub=val`.
func FlattenInputSchema(raw json.RawMessage) []SchemaField {
	if len(raw) == 0 {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil
	}
	defs := extractSchemaDefs(root)
	var fields []SchemaField
	walkSchemaObject(root, defs, "", 0, &fields)
	return fields
}

func extractSchemaDefs(root map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any)
	for _, key := range []string{"$defs", "definitions"} {
		if section, ok := root[key].(map[string]any); ok {
			for name, rawDef := range section {
				if m, ok := rawDef.(map[string]any); ok {
					out[name] = m
				}
			}
		}
	}
	return out
}

func walkSchemaObject(
	node map[string]any,
	defs map[string]map[string]any,
	prefix string,
	depth int,
	out *[]SchemaField,
) {
	if node == nil || depth > 5 {
		return
	}
	node = resolveSchemaRef(node, defs)
	props, _ := node["properties"].(map[string]any)
	if len(props) == 0 {
		return
	}

	reqSet := make(map[string]bool)
	if reqList, ok := node["required"].([]any); ok {
		for _, item := range reqList {
			if name, ok := item.(string); ok {
				reqSet[name] = true
			}
		}
	}

	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if reqSet[keys[i]] != reqSet[keys[j]] {
			return reqSet[keys[i]]
		}
		return keys[i] < keys[j]
	})

	for _, k := range keys {
		rawProp, _ := props[k].(map[string]any)
		prop := resolveSchemaRef(rawProp, defs)
		fullPath := k
		if prefix != "" {
			fullPath = prefix + "." + k
		}
		desc, _ := rawProp["description"].(string)
		if desc == "" {
			desc, _ = prop["description"].(string)
		}

		childProps, _ := prop["properties"].(map[string]any)
		if len(childProps) > 0 && depth < 4 {
			// Include the parent container only when it carries its own description, then expand children.
			if strings.TrimSpace(desc) != "" {
				*out = append(*out, SchemaField{
					Path:        fullPath,
					Type:        "object",
					Required:    reqSet[k],
					Description: strings.TrimSpace(desc),
				})
			}
			walkSchemaObject(prop, defs, fullPath, depth+1, out)
			continue
		}

		*out = append(*out, SchemaField{
			Path:        fullPath,
			Type:        formatSchemaType(prop, defs),
			Required:    reqSet[k],
			Default:     formatSchemaDefault(prop["default"]),
			Description: strings.TrimSpace(desc),
		})
	}
}

func resolveSchemaRef(node map[string]any, defs map[string]map[string]any) map[string]any {
	if node == nil {
		return nil
	}
	ref, _ := node["$ref"].(string)
	if ref == "" {
		return node
	}
	for _, pfx := range []string{"#/$defs/", "#/definitions/"} {
		if strings.HasPrefix(ref, pfx) {
			name := strings.TrimPrefix(ref, pfx)
			if target, ok := defs[name]; ok {
				return target
			}
		}
	}
	return node
}

func formatSchemaType(prop map[string]any, defs map[string]map[string]any) string {
	if prop == nil {
		return "any"
	}
	prop = resolveSchemaRef(prop, defs)
	if enumVals, ok := prop["enum"].([]any); ok && len(enumVals) > 0 {
		parts := make([]string, 0, len(enumVals))
		for _, v := range enumVals {
			parts = append(parts, fmt.Sprintf("%v", v))
		}
		return strings.Join(parts, "|")
	}
	switch t := prop["type"].(type) {
	case string:
		if t == "array" {
			if items, ok := prop["items"].(map[string]any); ok {
				return "[]" + formatSchemaType(items, defs)
			}
		}
		return t
	case []any:
		parts := make([]string, 0, len(t))
		for _, v := range t {
			parts = append(parts, fmt.Sprintf("%v", v))
		}
		return strings.Join(parts, "|")
	default:
		return "any"
	}
}

func formatSchemaDefault(v any) string {
	if v == nil {
		return ""
	}
	switch d := v.(type) {
	case string:
		if d == "" {
			return ""
		}
		return d
	case bool:
		if d {
			return "true"
		}
		return "false"
	case float64:
		if d == float64(int64(d)) {
			return fmt.Sprintf("%d", int64(d))
		}
		return fmt.Sprintf("%g", d)
	default:
		raw, err := json.Marshal(d)
		if err != nil {
			return ""
		}
		return string(raw)
	}
}
