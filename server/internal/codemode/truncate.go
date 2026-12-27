package codemode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"unicode/utf8"
)

// Unexported JSON envelope types keep the library layer free of exported-field records.
type callError struct {
	Tool  string `json:"tool"`
	Code  string `json:"code,omitempty"`
	Error string `json:"error"`
}

type execStats struct {
	Calls               int            `json:"calls"`
	FailedCalls         int            `json:"failed_calls"`
	WriteCalls          int            `json:"write_calls,omitempty"`
	DurationMS          int64          `json:"duration_ms"`
	MaxCalls            int            `json:"max_calls"`
	OutputBytes         int            `json:"output_bytes"`
	MaxOutputBytes      int            `json:"max_output_bytes"`
	Truncated           bool           `json:"truncated"`
	OriginalOutputBytes int            `json:"original_output_bytes,omitempty"`
	OriginalKeyCount    int            `json:"original_key_count,omitempty"`
	OriginalCounts      map[string]int `json:"original_counts,omitempty"`
}

type execResponse struct {
	OK     bool        `json:"ok"`
	Result any         `json:"result,omitempty"`
	Error  string      `json:"error,omitempty"`
	Stats  execStats   `json:"stats"`
	Errors []callError `json:"errors,omitempty"`
}

// marshalJSONCompact encodes v as compact JSON without HTML escaping so
// characters like '<', '>', '&' are not inflated 6x into \u003c sequences.
func marshalJSONCompact(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// marshalBounded serializes resp into valid JSON strictly within maxBytes.
// When the full JSON exceeds maxBytes, it structurally trims result (and errors
// if needed), marks stats.truncated=true, and preserves original byte/item counts.
func marshalBounded(resp execResponse, maxBytes int) ([]byte, bool, error) {
	if maxBytes < MinOutputBytes {
		maxBytes = MinOutputBytes
	}
	if maxBytes > MaxOutputBytesCap {
		maxBytes = MaxOutputBytesCap
	}
	resp.Stats.MaxOutputBytes = maxBytes

	full, err := marshalWithSize(resp)
	if err != nil {
		return nil, false, err
	}
	if len(full) <= maxBytes {
		return full, false, nil
	}

	origBytes := len(full)
	keyCount, counts := collectOriginalCounts(resp.Result)
	resp.Stats.Truncated = true
	resp.Stats.OriginalOutputBytes = origBytes
	if keyCount > 0 {
		resp.Stats.OriginalKeyCount = keyCount
	}
	if len(counts) > 0 {
		resp.Stats.OriginalCounts = counts
	}

	// Trim errors list if it alone is huge (copy before mutating caller's slice).
	if len(resp.Errors) > 0 {
		trimmed := make([]callError, min(len(resp.Errors), 8))
		copy(trimmed, resp.Errors)
		for i := range trimmed {
			trimmed[i].Error = truncateUTF8(trimmed[i].Error, 160)
		}
		resp.Errors = trimmed
		if b, err := marshalWithSize(resp); err == nil && len(b) <= maxBytes {
			return b, true, nil
		}
	}

	// Try structural trimming of resp.Result when present.
	if resp.Result != nil {
		if trimmed, ok := shrinkResultToFit(resp, maxBytes); ok {
			return trimmed, true, nil
		}

		// Fallback: replace result with a compact summary guaranteed to fit.
		summary := map[string]any{
			"_truncated":     true,
			"original_type":  valueKind(resp.Result),
			"original_bytes": origBytes,
		}
		if keyCount > 0 {
			summary["original_key_count"] = keyCount
		}
		if len(counts) > 0 {
			summary["original_counts"] = counts
		}
		resp.Result = summary
		if b, err := marshalWithSize(resp); err == nil && len(b) <= maxBytes {
			return b, true, nil
		}
	}

	// Final fallback: drop optional fields and binary-search resp.Error by actual
	// JSON-encoded byte length so even heavily escaped characters never exceed maxBytes.
	if resp.Result != nil {
		resp.Result = map[string]any{"_truncated": true}
	}
	resp.Errors = nil
	resp.Stats.OriginalCounts = nil
	resp.Stats.OriginalKeyCount = 0

	if b, err := marshalWithSize(resp); err == nil && len(b) <= maxBytes {
		return b, true, nil
	}

	if resp.Error != "" {
		if b, ok := fitErrorByEncodedBytes(resp, maxBytes); ok {
			return b, true, nil
		}
	}

	// Absolute minimal valid JSON envelope guaranteed <= MinOutputBytes (512).
	minimal := execResponse{
		OK:    resp.OK,
		Error: "output truncated to fit budget",
		Stats: execStats{
			Calls:               resp.Stats.Calls,
			FailedCalls:         resp.Stats.FailedCalls,
			WriteCalls:          resp.Stats.WriteCalls,
			DurationMS:          resp.Stats.DurationMS,
			MaxCalls:            resp.Stats.MaxCalls,
			MaxOutputBytes:      maxBytes,
			Truncated:           true,
			OriginalOutputBytes: origBytes,
		},
	}
	if resp.OK {
		minimal.Error = ""
		minimal.Result = map[string]any{"_truncated": true}
	}
	b, err := marshalWithSize(minimal)
	return b, true, err
}

func fitErrorByEncodedBytes(resp execResponse, maxBytes int) ([]byte, bool) {
	runes := []rune(resp.Error)
	lo, hi := 0, len(runes)
	var best []byte
	for lo <= hi {
		mid := (lo + hi) / 2
		candidate := resp
		if mid < len(runes) {
			candidate.Error = string(runes[:mid]) + "..."
		} else {
			candidate.Error = string(runes[:mid])
		}
		b, err := marshalWithSize(candidate)
		if err == nil && len(b) <= maxBytes {
			best = b
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if len(best) > 0 && len(best) <= maxBytes {
		return best, true
	}
	return nil, false
}

// marshalWithSize marshals resp and settles stats.output_bytes to the exact
// final UTF-8 byte length (fixed-point in <= 4 iterations).
func marshalWithSize(resp execResponse) ([]byte, error) {
	var b []byte
	var err error
	for range 4 {
		b, err = marshalJSONCompact(resp)
		if err != nil {
			return nil, err
		}
		if resp.Stats.OutputBytes == len(b) {
			return b, nil
		}
		resp.Stats.OutputBytes = len(b)
	}
	return b, nil
}

func shrinkResultToFit(resp execResponse, maxBytes int) ([]byte, bool) {
	raw, err := marshalJSONCompact(resp.Result)
	if err != nil {
		return nil, false
	}
	var norm any
	if err := json.Unmarshal(raw, &norm); err != nil {
		return nil, false
	}

	switch v := norm.(type) {
	case string:
		runes := []rune(v)
		lo, hi := 0, len(runes)
		var best []byte
		for lo <= hi {
			mid := (lo + hi) / 2
			candidate := resp
			if mid < len(runes) {
				candidate.Result = string(runes[:mid]) + "...(truncated)"
			} else {
				candidate.Result = string(runes[:mid])
			}
			b, err := marshalWithSize(candidate)
			if err == nil && len(b) <= maxBytes {
				best = b
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if len(best) > 0 {
			return best, true
		}
		return nil, false

	case []any:
		if len(v) == 0 {
			return nil, false
		}
		capped := make([]any, len(v))
		for i, elem := range v {
			capped[i] = capStrings(elem, 240)
		}
		lo, hi := 1, len(capped)
		var best []byte
		for lo <= hi {
			mid := (lo + hi) / 2
			candidate := resp
			candidate.Result = capped[:mid]
			b, err := marshalWithSize(candidate)
			if err == nil && len(b) <= maxBytes {
				best = b
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if len(best) > 0 {
			return best, true
		}
		return nil, false

	case map[string]any:
		type budgetStep struct {
			maxStr   int
			maxSlice int
		}
		steps := []budgetStep{
			{maxStr: 512, maxSlice: 50},
			{maxStr: 256, maxSlice: 25},
			{maxStr: 160, maxSlice: 12},
			{maxStr: 100, maxSlice: 6},
			{maxStr: 64, maxSlice: 3},
			{maxStr: 40, maxSlice: 1},
			{maxStr: 24, maxSlice: 0},
		}
		for _, step := range steps {
			trimmed, ok := trimValue(v, step.maxStr, step.maxSlice, 0).(map[string]any)
			if !ok {
				continue
			}
			candidate := resp
			candidate.Result = trimmed
			b, err := marshalWithSize(candidate)
			if err == nil && len(b) <= maxBytes {
				return b, true
			}
		}
		// Dropping keys from an envelope would separate its counts from its content.
		if key, _ := truncatedPayload(v); key != "" {
			return nil, false
		}
		if len(v) == 0 {
			return nil, false
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		lo, hi := 1, len(keys)
		var best []byte
		for lo <= hi {
			mid := (lo + hi) / 2
			sub := make(map[string]any, mid)
			for _, k := range keys[:mid] {
				sub[k] = trimValue(v[k], 64, 3, 1)
			}
			candidate := resp
			candidate.Result = sub
			b, err := marshalWithSize(candidate)
			if err == nil && len(b) <= maxBytes {
				best = b
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		if len(best) > 0 {
			return best, true
		}
		return nil, false
	default:
		return nil, false
	}
}

// truncatedPayload returns the key and value of the collection inside a recovery
// envelope made by exportBounded, or "" when v is ordinary data. It asks for the
// whole shape so a tool's own "_truncated" field is left alone.
func truncatedPayload(v map[string]any) (string, any) {
	if v["_truncated"] != true || len(v) != 4 {
		return "", nil
	}
	_, hasTotal := v["total"].(float64)
	_, hasReturned := v["returned"].(float64)
	if !hasTotal || !hasReturned {
		return "", nil
	}
	if items, ok := v["items"].([]any); ok {
		return "items", items
	}
	if object, ok := v["object"].(map[string]any); ok {
		return "object", object
	}
	return "", nil
}

// trimEnvelope shortens the collection inside a recovery envelope and recounts
// it, so total and returned stay true at every depth.
func trimEnvelope(v map[string]any, key string, payload any, maxStr, maxSlice, depth int) map[string]any {
	out := map[string]any{"_truncated": true, "total": v["total"], "returned": 0}
	if object, ok := payload.(map[string]any); ok && len(object) > maxSlice {
		kept := make(map[string]any, maxSlice)
		for _, k := range slices.Sorted(maps.Keys(object))[:maxSlice] {
			kept[k] = object[k]
		}
		payload = kept
	}
	trimmed := trimValue(payload, maxStr, maxSlice, depth+1)
	switch x := trimmed.(type) {
	case []any:
		out["returned"] = len(x)
	case map[string]any:
		out["returned"] = len(x)
	}
	out[key] = trimmed
	return out
}

func trimValue(v any, maxStr, maxSlice, depth int) any {
	switch x := v.(type) {
	case string:
		if depth > maxTrimDepth {
			return "...(truncated)"
		}
		return truncateUTF8(x, maxStr)
	case []any:
		if depth > maxTrimDepth {
			return "...(truncated)"
		}
		limit := min(len(x), maxSlice)
		out := make([]any, limit)
		for i := range limit {
			out[i] = trimValue(x[i], maxStr, maxSlice, depth+1)
		}
		return out
	case map[string]any:
		if key, payload := truncatedPayload(x); key != "" {
			return trimEnvelope(x, key, payload, maxStr, maxSlice, depth)
		}
		if depth > maxTrimDepth {
			return "...(truncated)"
		}
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = trimValue(val, maxStr, maxSlice, depth+1)
		}
		return out
	default:
		return v
	}
}

// maxTrimDepth is the deepest level whose content survives trimming. A recovery
// envelope one level below it keeps its counts and drops its content.
const maxTrimDepth = 4

func capStrings(v any, maxStr int) any {
	switch x := v.(type) {
	case string:
		return truncateUTF8(x, maxStr)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = capStrings(elem, maxStr)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = capStrings(val, maxStr)
		}
		return out
	default:
		return v
	}
}

// collectOriginalCounts separates the top-level object key count from any
// field-level array lengths so a user field named "keys" never collides with
// the object key count.
func collectOriginalCounts(v any) (keyCount int, counts map[string]int) {
	raw, err := marshalJSONCompact(v)
	if err != nil {
		return 0, nil
	}
	var norm any
	if err := json.Unmarshal(raw, &norm); err != nil {
		return 0, nil
	}
	counts = map[string]int{}
	switch x := norm.(type) {
	case []any:
		counts["items"] = len(x)
	case string:
		counts["chars"] = utf8.RuneCountInString(x)
	case map[string]any:
		keyCount = len(x)
		for k, val := range x {
			if s, ok := val.([]any); ok {
				counts[k] = len(s)
			}
		}
	}
	return keyCount, counts
}

func valueKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", v)
	}
}

func truncateUTF8(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
