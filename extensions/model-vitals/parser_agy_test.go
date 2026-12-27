package main

import (
	"testing"
)

func TestAntigravityCompletedStepProxyToolsAndEstimate(t *testing.T) {
	st := map[string]any{"file": "file-hash"}
	sink := newUpsertSink()

	ParseAntigravity(map[string]any{
		"type":          "PLANNER_RESPONSE",
		"status":        "DONE",
		"step_index":    7,
		"created_at":    isoSec(0, 0),
		"model":         "sample-model-high",
		"output_tokens": 123,
		"thinking":      "visible plan",
		"tool_calls":    []any{map[string]any{"name": "One"}, map[string]any{"name": "Two"}},
	}, st, sink.emit)

	ParseAntigravity(map[string]any{
		"type":       "GENERIC",
		"status":     "DONE",
		"created_at": isoSec(5, 0),
	}, st, sink.emit)

	if len(sink.rows) != 1 {
		t.Fatalf("expected 1 upserted row, got %d", len(sink.rows))
	}
	row := sink.orderedRows()[0]
	if row.Model != "sample-model" || row.Effort != "high" || row.At != 1767225600000 {
		t.Fatalf("unexpected row metadata: %+v", row)
	}
	c := row.Counters
	if c.Steps != 1 || c.OutN != 1 || c.Out != 123 || c.VisibleN != 1 || c.Visible != 1 ||
		c.ToolN != 1 || c.Tools != 2 || c.ToolSteps != 1 || c.Multi != 1 || c.Peak != 2 ||
		c.EstimateN != 1 || c.EstimateTokens != 123 || c.EstimateMs != 5000 ||
		c.ReasonN != 0 {
		t.Fatalf("unexpected antigravity counters: %+v", c)
	}
}

func TestAntigravityOmittedThinkingCanceledUserIdleAndTerminalNoIdle(t *testing.T) {
	t.Run("omitted thinking and tools stay in denominator", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    1,
			"created_at":    isoSec(0, 0),
			"model":         "sample-model-xhigh",
			"output_tokens": 0,
		}, st, sink.emit)
		row := sink.orderedRows()[0]
		if row.Model != "sample-model" || row.Effort != "xhigh" {
			t.Fatalf("unexpected effort split: %s / %s", row.Model, row.Effort)
		}
		c := row.Counters
		if c.VisibleN != 1 || c.Visible != 0 || c.ToolN != 1 || c.Tools != 0 || c.ToolSteps != 0 || c.Multi != 0 || c.Peak != 0 || c.Out != 0 {
			t.Fatalf("unexpected counters: %+v", c)
		}
	})

	t.Run("canceled excluded and user idle not estimated", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "CANCELED",
			"step_index":    2,
			"created_at":    isoSec(0, 0),
			"model":         "sample-model-high",
			"output_tokens": 9,
			"tool_calls":    []any{},
		}, st, sink.emit)
		if len(sink.rows) != 0 {
			t.Fatalf("canceled record must be excluded")
		}

		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    3,
			"created_at":    isoSec(10, 0),
			"model":         "sample-model-high",
			"output_tokens": 10,
			"tool_calls":    []any{map[string]any{"name": "Tool"}},
		}, st, sink.emit)
		ParseAntigravity(map[string]any{
			"type":       "USER_INPUT",
			"source":     "USER_EXPLICIT",
			"status":     "DONE",
			"created_at": isoSec(40, 0),
		}, st, sink.emit)
		if sink.orderedRows()[0].Counters.EstimateN != 0 {
			t.Fatalf("user idle gap must not be counted as estimate")
		}
	})

	t.Run("terminal response without tool_calls does not absorb idle time", func(t *testing.T) {
		st := map[string]any{"file": "a"}
		sink := newUpsertSink()
		ParseAntigravity(map[string]any{
			"type":       "PLANNER_RESPONSE",
			"model":      "model-high",
			"step_index": 3,
			"status":     "completed",
			"created_at": isoSec(1, 0),
			"usage":      map[string]any{"output_tokens": 400},
		}, st, sink.emit)
		ParseAntigravity(map[string]any{
			"type":       "GENERIC",
			"created_at": isoSec(55, 0),
		}, st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.Out != 400 || c.EstimateMs != 0 {
			t.Fatalf("expected out=400 without estimate_ms, got %+v", c)
		}
	})

	t.Run("same step dedupes key", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		rec := map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    4,
			"created_at":    isoSec(0, 0),
			"model":         "sample-model-low",
			"output_tokens": 1,
		}
		ParseAntigravity(rec, st, sink.emit)
		ParseAntigravity(rec, st, sink.emit)
		if len(sink.keys) != 2 || len(sink.rows) != 1 {
			t.Fatalf("expected 2 emits collapsing into 1 key, got %d keys / %d rows", len(sink.keys), len(sink.rows))
		}
	})
}

func TestAntigravityCortexEnumPrefixesAndFinishedStatus(t *testing.T) {
	cases := []struct {
		name   string
		typ    any
		status any
		want   int
	}{
		{"prefixed type and done", "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "CORTEX_STEP_STATUS_DONE", 1},
		{"prefixed type and finished", "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "CORTEX_STEP_STATUS_FINISHED", 1},
		{"bare finished", "PLANNER_RESPONSE", "FINISHED", 1},
		{"bare completed", "PLANNER_RESPONSE", "completed", 1},
		{"empty status", "PLANNER_RESPONSE", "", 1},
		{"missing status", "PLANNER_RESPONSE", nil, 1},
		{"prefixed running excluded", "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "CORTEX_STEP_STATUS_RUNNING", 0},
		{"bare running excluded", "PLANNER_RESPONSE", "RUNNING", 0},
		{"prefixed error excluded", "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "CORTEX_STEP_STATUS_ERROR", 0},
		{"unrelated prefixed type excluded", "CORTEX_STEP_TYPE_CHECKPOINT", "CORTEX_STEP_STATUS_DONE", 0},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := map[string]any{"file": "file-hash"}
			sink := newUpsertSink()
			ParseAntigravity(map[string]any{
				"type":          tc.typ,
				"status":        tc.status,
				"step_index":    i,
				"created_at":    isoSec(0, 0),
				"model":         "sample-model-high",
				"output_tokens": 12,
			}, st, sink.emit)
			if len(sink.rows) != tc.want {
				t.Fatalf("expected %d rows, got %d", tc.want, len(sink.rows))
			}
		})
	}
}
