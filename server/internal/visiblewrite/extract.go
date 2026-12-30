package visiblewrite

import (
	"bytes"
	"encoding/json"
	"strings"
)

const (
	maxExtractPathDepth = 16
	maxExtractedValues  = 256
	maxLeafArrayDepth   = 4
)

type extractedField struct {
	path  string
	value string
}

type pathStep struct {
	key     string
	isArray bool
}

// ExtractFieldValues extracts non-blank string leaves from argsJSON matching any of fieldPaths.
// Supports top-level ("text", "subject", "body", "html"), dot-nested ("payload.body", "content.text"),
// array wildcard traversal ("operations[].text", "questions[].body", "changes[].value",
// "comments[].body", "values[]"), and bounded recursive expansion of nested string arrays at leaves
// (for example 2D spreadsheet rows under "values"). Bounded in depth and output count; skips blank
// strings and non-string leaves cleanly and never panics on invalid, truncated, or non-object JSON.
func ExtractFieldValues(argsJSON []byte, fieldPaths []string) []string {
	values, _ := ExtractFieldValuesWithCompleteness(argsJSON, fieldPaths)
	return values
}

// ExtractFieldValuesWithCompleteness returns the same bounded values as ExtractFieldValues and reports
// whether the traversal saw every matching value. Complete is false when more than maxExtractedValues
// non-blank leaves exist or a leaf array goes deeper than maxLeafArrayDepth.
func ExtractFieldValuesWithCompleteness(argsJSON []byte, fieldPaths []string) ([]string, bool) {
	entries := extractFieldEntries(argsJSON, fieldPaths)
	if len(entries.entries) == 0 {
		return nil, entries.complete
	}
	out := make([]string, 0, len(entries.entries))
	for _, e := range entries.entries {
		out = append(out, e.value)
	}
	return out, entries.complete
}

type extractedFieldSet struct {
	entries  []extractedField
	complete bool
	stopped  bool
}

func extractFieldEntries(argsJSON []byte, fieldPaths []string) extractedFieldSet {
	trimmed := bytes.TrimSpace(argsJSON)
	if len(trimmed) == 0 || len(fieldPaths) == 0 || trimmed[0] != '{' {
		return extractedFieldSet{complete: true}
	}
	var root any
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return extractedFieldSet{complete: true}
	}
	obj, ok := root.(map[string]any)
	if !ok || len(obj) == 0 {
		return extractedFieldSet{complete: true}
	}
	set := extractedFieldSet{complete: true}
	for _, rawPath := range fieldPaths {
		if set.stopped {
			break
		}
		steps, ok := parseFieldPath(rawPath)
		if !ok {
			continue
		}
		walkFieldPath(obj, steps, rawPath, &set)
	}
	return set
}

func structuralFieldMismatch(value any) bool {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v) != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return true
	default:
		return false
	}
}

func parseFieldPath(raw string) ([]pathStep, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) > maxExtractPathDepth {
		return nil, false
	}
	steps := make([]pathStep, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			return nil, false
		}
		isArray := strings.HasSuffix(part, "[]")
		key := strings.TrimSuffix(part, "[]")
		if key == "" || strings.ContainsAny(key, "[] \t\r\n") {
			return nil, false
		}
		steps = append(steps, pathStep{key: key, isArray: isArray})
	}
	return steps, true
}

func walkFieldPath(node any, steps []pathStep, fullPath string, set *extractedFieldSet) {
	if set.stopped {
		return
	}
	if len(steps) == 0 {
		collectStringLeaves(node, fullPath, 0, set)
		return
	}
	obj, ok := node.(map[string]any)
	if !ok {
		if structuralFieldMismatch(node) {
			set.complete = false
		}
		return
	}
	step := steps[0]
	next, exists := obj[step.key]
	if !exists || next == nil {
		return
	}
	rest := steps[1:]
	if step.isArray {
		arr, ok := next.([]any)
		if !ok {
			if structuralFieldMismatch(next) {
				set.complete = false
			}
			return
		}
		for _, elem := range arr {
			walkFieldPath(elem, rest, fullPath, set)
			if set.stopped {
				return
			}
		}
		return
	}
	walkFieldPath(next, rest, fullPath, set)
}

func collectStringLeaves(node any, fullPath string, depth int, set *extractedFieldSet) {
	if set.stopped || node == nil {
		return
	}
	switch v := node.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return
		}
		if len(set.entries) >= maxExtractedValues {
			set.complete = false
			set.stopped = true
			return
		}
		set.entries = append(set.entries, extractedField{path: fullPath, value: v})
	case []any:
		if depth >= maxLeafArrayDepth {
			set.complete = false
			return
		}
		for _, elem := range v {
			collectStringLeaves(elem, fullPath, depth+1, set)
			if set.stopped {
				return
			}
		}
	case map[string]any:
		set.complete = false
	}
}

func fieldLeafName(fieldPath string) string {
	trimmed := strings.TrimSpace(fieldPath)
	if idx := strings.LastIndexByte(trimmed, '.'); idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	return strings.ToLower(strings.TrimSuffix(trimmed, "[]"))
}
