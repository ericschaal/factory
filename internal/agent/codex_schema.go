package agent

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// schemaPath is where a run's strict result schema is written: next to its
// log.
func schemaPath(logPath string) string {
	return strings.TrimSuffix(logPath, filepath.Ext(logPath)) + ".schema.json"
}

// schemaFile writes the strict form of s's result schema to file and
// returns the file to pass, "" when s has none.
func schemaFile(s Spec, file string) (string, error) {
	if s.JSONSchema == "" {
		return "", nil
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	return file, writeStrict(file, s.JSONSchema)
}

// writeStrict writes the strict form of the result schema to file.
func writeStrict(file, schema string) error {
	strict, err := StrictSchema(schema)
	if err != nil {
		return err
	}
	return os.WriteFile(file, []byte(strict), 0o644)
}

// typedResult is a final message that is a JSON object, with its null
// fields dropped, or nil. A strict schema makes an optional field nullable,
// where the dispatcher's own schema leaves it out.
func typedResult(text string) []byte {
	// Reject duplicate fields before normalizing the object.
	var v map[string]any
	if jsonv2.Unmarshal([]byte(text), &v) != nil || v == nil {
		return nil
	}
	b, err := json.Marshal(dropNulls(v))
	if err != nil {
		return nil
	}
	return b
}

// dropNulls removes every object field whose value is null, at any depth.
func dropNulls(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, f := range x {
			if f == nil {
				delete(x, k)
			} else {
				x[k] = dropNulls(f)
			}
		}
	case []any:
		for i, f := range x {
			x[i] = dropNulls(f)
		}
	}
	return v
}

// StrictSchema rewrites a JSON Schema for OpenAI's strict structured
// output: every object lists all its properties in required, a property
// that was optional may be null instead, and no object takes other
// properties.
func StrictSchema(schema string) (string, error) {
	var v any
	if err := json.Unmarshal([]byte(schema), &v); err != nil {
		return "", fmt.Errorf("result schema: %w", err)
	}
	b, err := jsonv2.Marshal(strict(v), jsonv2.Deterministic(true))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// strict rewrites one schema node and the schemas under it.
func strict(v any) any {
	s, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for _, k := range []string{"items", "additionalItems", "not"} {
		if sub, ok := s[k]; ok {
			s[k] = strict(sub)
		}
	}
	for _, k := range []string{"anyOf", "oneOf", "allOf", "prefixItems"} {
		if subs, ok := s[k].([]any); ok {
			for i, sub := range subs {
				subs[i] = strict(sub)
			}
		}
	}
	for _, k := range []string{"$defs", "definitions"} {
		if defs, ok := s[k].(map[string]any); ok {
			for name, sub := range defs {
				defs[name] = strict(sub)
			}
		}
	}
	props, ok := s["properties"].(map[string]any)
	if !ok {
		return s
	}
	required := map[string]bool{}
	if req, ok := s["required"].([]any); ok {
		for _, k := range req {
			if name, ok := k.(string); ok {
				required[name] = true
			}
		}
	}
	for name, sub := range props {
		sub = strict(sub)
		if !required[name] {
			sub = nullable(sub)
		}
		props[name] = sub
	}
	// Strict output follows property order. If "base_fails" precedes
	// "kind", starting with {"kind":...} rules out a done result.
	var names []string
	kind, _ := props["kind"].(map[string]any)
	if enum, _ := kind["enum"].([]any); required["kind"] && len(enum) == 1 {
		delete(props, "kind")
		s["properties"] = struct {
			Kind   any            `json:"kind"`
			Fields map[string]any `json:",embed"`
		}{kind, props}
		names = append(names, "kind")
	}
	s["required"] = append(names, slices.Sorted(maps.Keys(props))...)
	s["additionalProperties"] = false
	return s
}

// nullable lets a schema node also be null.
func nullable(v any) any {
	s, ok := v.(map[string]any)
	if !ok {
		return v
	}
	switch t := s["type"].(type) {
	case string:
		if t != "null" {
			s["type"] = []any{t, "null"}
		}
	case []any:
		if !slices.Contains(t, any("null")) {
			s["type"] = append(t, "null")
		}
	default:
		return map[string]any{"anyOf": []any{s, map[string]any{"type": "null"}}}
	}
	if enum, ok := s["enum"].([]any); ok && !slices.Contains(enum, nil) {
		s["enum"] = append(enum, nil)
	}
	return s
}
