package codemode

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestMarshalBoundedPreservesFittingTrimmedErrorsAndResult(t *testing.T) {
	longErr := strings.Repeat("e", 400)
	errs := make([]callError, 12)
	for i := range errs {
		errs[i] = callError{Tool: "kb_search", Code: "tool_error", Error: longErr}
	}

	t.Run("nil result keeps trimmed errors when they fit", func(t *testing.T) {
		resp := execResponse{
			OK:     false,
			Error:  "script failed",
			Errors: errs,
			Stats:  execStats{Calls: 12, FailedCalls: 12, MaxCalls: 20},
		}
		raw, truncated, err := marshalBounded(resp, 4096)
		if err != nil {
			t.Fatalf("marshalBounded error: %v", err)
		}
		if !truncated {
			t.Fatalf("expected truncated=true")
		}
		if len(raw) > 4096 {
			t.Fatalf("len(raw)=%d > 4096", len(raw))
		}
		var got execResponse
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(got.Errors) != 8 {
			t.Fatalf("got %d errors, want 8 trimmed errors preserved: %s", len(got.Errors), raw)
		}
		if got.Stats.OutputBytes != len(raw) {
			t.Fatalf("output_bytes=%d, want %d", got.Stats.OutputBytes, len(raw))
		}
	})

	t.Run("short string result is not suffixed truncated when error trimming fits", func(t *testing.T) {
		resp := execResponse{
			OK:     true,
			Result: "done",
			Errors: errs,
			Stats:  execStats{Calls: 12, FailedCalls: 12, MaxCalls: 20},
		}
		raw, truncated, err := marshalBounded(resp, 4096)
		if err != nil {
			t.Fatalf("marshalBounded error: %v", err)
		}
		if !truncated {
			t.Fatalf("expected truncated=true")
		}
		var got execResponse
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.Result != "done" {
			t.Fatalf("result=%q, want exact %q (raw=%s)", got.Result, "done", raw)
		}
		if len(got.Errors) != 8 {
			t.Fatalf("got %d errors, want 8 trimmed errors", len(got.Errors))
		}
	})
}

func TestMarshalBoundedNeverCollapsesNonEmptyCollectionToEmpty(t *testing.T) {
	t.Run("non-empty array falls back to _truncated summary when zero elements fit", func(t *testing.T) {
		bigElem := make(map[string]any, 40)
		for i := range 40 {
			bigElem[fmt.Sprintf("field_%02d", i)] = "value"
		}
		resp := execResponse{
			OK:     true,
			Result: []any{bigElem},
			Stats:  execStats{Calls: 1, MaxCalls: 10},
		}
		raw, truncated, err := marshalBounded(resp, MinOutputBytes)
		if err != nil {
			t.Fatalf("marshalBounded error: %v", err)
		}
		if !truncated {
			t.Fatalf("expected truncated=true")
		}
		if len(raw) > MinOutputBytes {
			t.Fatalf("len(raw)=%d > %d", len(raw), MinOutputBytes)
		}
		var got struct {
			Result any       `json:"result"`
			Stats  execStats `json:"stats"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		m, ok := got.Result.(map[string]any)
		if !ok || m["_truncated"] != true {
			t.Fatalf("expected _truncated summary map instead of empty array, got %#v (raw=%s)", got.Result, raw)
		}
		if got.Stats.OutputBytes != len(raw) {
			t.Fatalf("output_bytes=%d, want %d", got.Stats.OutputBytes, len(raw))
		}
	})

	t.Run("non-empty object falls back to _truncated summary when zero keys fit", func(t *testing.T) {
		resp := execResponse{
			OK:     true,
			Result: map[string]any{strings.Repeat("k", 450): "v"},
			Stats:  execStats{Calls: 1, MaxCalls: 10},
		}
		raw, truncated, err := marshalBounded(resp, MinOutputBytes)
		if err != nil {
			t.Fatalf("marshalBounded error: %v", err)
		}
		if !truncated {
			t.Fatalf("expected truncated=true")
		}
		if len(raw) > MinOutputBytes {
			t.Fatalf("len(raw)=%d > %d", len(raw), MinOutputBytes)
		}
		var got struct {
			Result map[string]any `json:"result"`
			Stats  execStats      `json:"stats"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got.Result["_truncated"] != true {
			t.Fatalf("expected _truncated summary map instead of empty object, got %#v (raw=%s)", got.Result, raw)
		}
		if got.Stats.OutputBytes != len(raw) {
			t.Fatalf("output_bytes=%d, want %d", got.Stats.OutputBytes, len(raw))
		}
	})
}

func TestRapidMarshalBoundedInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		maxBytes := rapid.IntRange(MinOutputBytes, 2048).Draw(t, "maxBytes")
		kind := rapid.IntRange(0, 3).Draw(t, "kind")
		var result any
		var nonEmptyArray, nonEmptyObject bool
		switch kind {
		case 0:
			result = nil
		case 1:
			result = strings.Repeat("s", rapid.IntRange(1, 3000).Draw(t, "strLen"))
		case 2:
			n := rapid.IntRange(1, 5).Draw(t, "arrLen")
			arr := make([]any, n)
			fields := rapid.IntRange(1, 40).Draw(t, "fields")
			for i := range n {
				obj := make(map[string]any, fields)
				for j := range fields {
					obj[fmt.Sprintf("f%02d", j)] = strings.Repeat("x", rapid.IntRange(1, 20).Draw(t, "valLen"))
				}
				arr[i] = obj
			}
			result = arr
			nonEmptyArray = true
		case 3:
			n := rapid.IntRange(1, 4).Draw(t, "mapLen")
			keyLen := rapid.IntRange(1, 500).Draw(t, "keyLen")
			obj := make(map[string]any, n)
			for i := range n {
				obj[fmt.Sprintf("%s_%d", strings.Repeat("k", keyLen), i)] = strings.Repeat("v", 10)
			}
			result = obj
			nonEmptyObject = true
		}

		errCount := rapid.IntRange(0, 12).Draw(t, "errCount")
		errs := make([]callError, errCount)
		for i := range errCount {
			errs[i] = callError{Tool: "t", Error: strings.Repeat("e", rapid.IntRange(10, 300).Draw(t, "errLen"))}
		}

		resp := execResponse{
			OK:     result != nil,
			Result: result,
			Error:  "failed",
			Errors: errs,
			Stats:  execStats{Calls: max(1, errCount), FailedCalls: errCount, MaxCalls: 20},
		}
		if resp.OK {
			resp.Error = ""
		}

		raw, truncated, err := marshalBounded(resp, maxBytes)
		if err != nil {
			t.Fatalf("marshalBounded error: %v", err)
		}
		if len(raw) > maxBytes {
			t.Fatalf("len(raw)=%d exceeds maxBytes=%d", len(raw), maxBytes)
		}
		var got struct {
			OK     bool        `json:"ok"`
			Result any         `json:"result"`
			Errors []callError `json:"errors"`
			Stats  execStats   `json:"stats"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("invalid JSON: %v (%s)", err, raw)
		}
		if got.Stats.OutputBytes != len(raw) {
			t.Fatalf("output_bytes=%d != len(raw)=%d", got.Stats.OutputBytes, len(raw))
		}
		if got.Stats.Truncated != truncated {
			t.Fatalf("stats.truncated=%v != truncated=%v", got.Stats.Truncated, truncated)
		}
		if nonEmptyArray {
			if arr, ok := got.Result.([]any); ok && len(arr) == 0 {
				t.Fatalf("non-empty array collapsed to empty []: %s", raw)
			}
		}
		if nonEmptyObject {
			if m, ok := got.Result.(map[string]any); ok && len(m) == 0 {
				t.Fatalf("non-empty object collapsed to empty {}: %s", raw)
			}
		}
	})
}
