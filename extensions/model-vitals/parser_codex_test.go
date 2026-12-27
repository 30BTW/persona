package main

import (
	"encoding/json"
	"strings"
	"testing"
)

type emittedRow struct {
	At       int64
	Model    string
	Effort   string
	Counters Counters
}

type upsertSink struct {
	rows map[string]emittedRow
	keys []string
}

func newUpsertSink() *upsertSink {
	return &upsertSink{rows: map[string]emittedRow{}}
}

func (s *upsertSink) emit(key string, at int64, model, effort string, c Counters) {
	s.keys = append(s.keys, key)
	s.rows[key] = emittedRow{At: at, Model: model, Effort: effort, Counters: c}
}

func (s *upsertSink) orderedRows() []emittedRow {
	seen := map[string]bool{}
	out := make([]emittedRow, 0, len(s.rows))
	for _, k := range s.keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s.rows[k])
	}
	return out
}

func codexRec(recordType string, payload map[string]any, tsVal string) map[string]any {
	if tsVal == "" {
		tsVal = "2026-12-27T00:00:00.000Z"
	}
	return map[string]any{
		"type":      recordType,
		"timestamp": tsVal,
		"ordinal":   1,
		"payload":   payload,
	}
}

func codexSessionMeta(sessionID string) map[string]any {
	if sessionID == "" {
		sessionID = "sess-1"
	}
	return codexRec("session_meta", map[string]any{"id": sessionID, "session_id": sessionID}, "")
}

func codexTurnContext(turnID, model, effort string) map[string]any {
	if turnID == "" {
		turnID = "turn-1"
	}
	if model == "" {
		model = "gpt-test"
	}
	if effort == "" {
		effort = "high"
	}
	return codexRec("turn_context", map[string]any{"turn_id": turnID, "model": model, "effort": effort}, "")
}

func codexTaskStarted(turnID, tsVal string) map[string]any {
	if turnID == "" {
		turnID = "turn-1"
	}
	return codexRec("event_msg", map[string]any{"type": "task_started", "turn_id": turnID}, tsVal)
}

func codexToolDone(toolType, itemID string, startMs, endMs int64, turnID string) map[string]any {
	if turnID == "" {
		turnID = "turn-1"
	}
	return codexRec("event_msg", map[string]any{
		"type":            "item_completed",
		"turn_id":         turnID,
		"started_at_ms":   startMs,
		"completed_at_ms": endMs,
		"item":            map[string]any{"type": toolType, "id": itemID},
	}, "")
}

func codexTokenCount(output, reasoning, cumOut, cumReason, cumIn int64) map[string]any {
	return codexRec("event_msg", map[string]any{
		"type": "token_count",
		"info": map[string]any{
			"last_token_usage": map[string]any{
				"input_tokens":            cumIn,
				"output_tokens":           output,
				"reasoning_output_tokens": reasoning,
				"total_tokens":            cumIn + output,
			},
			"total_token_usage": map[string]any{
				"input_tokens":            cumIn,
				"output_tokens":           cumOut,
				"reasoning_output_tokens": cumReason,
				"total_tokens":            cumIn + cumOut,
			},
		},
	}, "")
}

func codexTaskComplete(turnID string, ttft any) map[string]any {
	if turnID == "" {
		turnID = "turn-1"
	}
	return codexRec("event_msg", map[string]any{
		"type":                   "task_complete",
		"turn_id":                turnID,
		"time_to_first_token_ms": ttft,
		"completed_at":           int64(1798301064),
	}, "")
}

func runCodex(records []map[string]any, state map[string]any) (map[string]any, *upsertSink) {
	if state == nil {
		state = map[string]any{"file": "file-hash-1"}
	}
	sink := newUpsertSink()
	for _, r := range records {
		ParseCodex(r, state, sink.emit)
	}
	return state, sink
}

func TestCodexDedupByCumulative(t *testing.T) {
	_, sink := runCodex([]map[string]any{
		codexSessionMeta("sess-1"),
		codexTurnContext("turn-1", "gpt-test", "high"),
		codexTokenCount(10, 2, 100, 20, 1000),
		codexTokenCount(10, 2, 100, 20, 1000), // identical refresh
		codexTokenCount(5, 0, 105, 20, 1000),
	}, nil)

	rows := sink.orderedRows()
	if len(rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(rows))
	}
	first, second := rows[0].Counters, rows[1].Counters
	if first.Steps != 1 || first.OutN != 1 || first.Out != 10 || first.Reason != 2 || first.Active != 1 || first.Long4 != 0 || first.Long8 != 0 {
		t.Fatalf("unexpected first step counters: %+v", first)
	}
	if second.Reason != 0 || second.Active != 0 || second.ReasonN != 1 {
		t.Fatalf("unexpected second step counters: %+v", second)
	}
}

func TestCodexSplitHandoffReplaySameLogicalKey(t *testing.T) {
	records := []map[string]any{
		codexSessionMeta("sess-1"),
		codexTurnContext("turn-1", "gpt-test", "high"),
		codexTokenCount(10, 2, 100, 20, 1000),
	}
	_, sinkA := runCodex(records, map[string]any{"file": "old-file"})
	_, sinkB := runCodex(records, map[string]any{"file": "new-file"})
	if len(sinkA.keys) != 1 || len(sinkB.keys) != 1 {
		t.Fatalf("expected 1 key each, got %d and %d", len(sinkA.keys), len(sinkB.keys))
	}
	if sinkA.keys[0] != sinkB.keys[0] {
		t.Fatalf("expected identical logical keys across handoff files: %q vs %q", sinkA.keys[0], sinkB.keys[0])
	}
	if strings.Contains(sinkA.keys[0], "old-file") {
		t.Fatalf("logical key should not contain file ref: %q", sinkA.keys[0])
	}
}

func TestCodexOuterResponseItemsNotCountedAsTools(t *testing.T) {
	_, sink := runCodex([]map[string]any{
		codexSessionMeta("sess-1"),
		codexTurnContext("turn-1", "gpt-test", "high"),
		codexRec("response_item", map[string]any{"type": "custom_tool_call", "id": "call-1", "name": "shell"}, ""),
		codexRec("response_item", map[string]any{"type": "function_call", "id": "call-2", "name": "shell"}, ""),
		codexToolDone("CommandExecution", "exec-1", 1000, 1100, "turn-1"),
		codexTokenCount(10, 2, 100, 20, 1000),
	}, nil)

	c := sink.orderedRows()[0].Counters
	if c.Tools != 1 || c.ToolSteps != 1 {
		t.Fatalf("expected 1 tool / 1 tool step, got %+v", c)
	}
}

func TestCodexDuplicatedItemCompletedCountsOnce(t *testing.T) {
	_, sink := runCodex([]map[string]any{
		codexSessionMeta("sess-1"),
		codexTurnContext("turn-1", "gpt-test", "high"),
		codexToolDone("McpToolCall", "mcp-1", 1000, 1100, "turn-1"),
		codexToolDone("McpToolCall", "mcp-1", 1000, 1100, "turn-1"),
		codexTokenCount(10, 2, 100, 20, 1000),
	}, nil)

	if got := sink.orderedRows()[0].Counters.Tools; got != 1 {
		t.Fatalf("expected 1 tool, got %d", got)
	}
}

func TestCodexToolIntervals(t *testing.T) {
	t.Run("real overlap", func(t *testing.T) {
		_, sink := runCodex([]map[string]any{
			codexSessionMeta("sess-1"),
			codexTurnContext("turn-1", "gpt-test", "high"),
			codexToolDone("CommandExecution", "a", 1000, 2000, "turn-1"),
			codexToolDone("McpToolCall", "b", 1500, 2500, "turn-1"),
			codexTokenCount(10, 2, 100, 20, 1000),
		}, nil)
		c := sink.orderedRows()[0].Counters
		if c.Tools != 2 || c.Multi != 1 || c.Peak != 2 || c.TimedMulti != 1 || c.Overlap != 1 || c.EstimateMs != 0 {
			t.Fatalf("unexpected overlap counters: %+v", c)
		}
	})

	t.Run("touching endpoints no overlap", func(t *testing.T) {
		_, sink := runCodex([]map[string]any{
			codexSessionMeta("sess-1"),
			codexTurnContext("turn-1", "gpt-test", "high"),
			codexToolDone("CommandExecution", "a", 1000, 2000, "turn-1"),
			codexToolDone("McpToolCall", "b", 2000, 3000, "turn-1"),
			codexTokenCount(10, 2, 100, 20, 1000),
		}, nil)
		c := sink.orderedRows()[0].Counters
		if c.TimedMulti != 1 || c.Overlap != 0 {
			t.Fatalf("expected timed_multi=1 overlap=0, got %+v", c)
		}
	})

	t.Run("untrusted intervals omit timing", func(t *testing.T) {
		_, sink := runCodex([]map[string]any{
			codexSessionMeta("sess-1"),
			codexTurnContext("turn-1", "gpt-test", "high"),
			codexToolDone("ImageView", "a", 1000, 1100, "turn-1"),
			codexRec("event_msg", map[string]any{
				"type":            "item_completed",
				"turn_id":         "turn-1",
				"started_at_ms":   0,
				"completed_at_ms": 0,
				"item":            map[string]any{"type": "CommandExecution", "id": "b"},
			}, ""),
			codexTokenCount(10, 2, 100, 20, 1000),
		}, nil)
		c := sink.orderedRows()[0].Counters
		if c.Tools != 2 || c.Multi != 1 || c.TimedMulti != 0 || c.Overlap != 0 {
			t.Fatalf("expected untrusted timing omitted, got %+v", c)
		}
	})

	t.Run("all four tool types", func(t *testing.T) {
		recs := []map[string]any{codexSessionMeta("sess-1"), codexTurnContext("turn-1", "gpt-test", "high")}
		for i, tt := range []string{"CommandExecution", "McpToolCall", "FileChange", "ImageView"} {
			recs = append(recs, codexToolDone(tt, "id-"+intToStr(int64(i)), int64(1000+i), int64(1100+i), "turn-1"))
		}
		recs = append(recs, codexTokenCount(10, 2, 100, 20, 1000))
		_, sink := runCodex(recs, nil)
		c := sink.orderedRows()[0].Counters
		if c.Tools != 4 || c.Peak != 4 || c.TimedMulti != 1 {
			t.Fatalf("unexpected 4-tool counters: %+v", c)
		}
	})
}

func TestCodexEffortTTFTAndConfigUpdates(t *testing.T) {
	st, sink := runCodex([]map[string]any{
		codexSessionMeta("sess-1"),
		codexTurnContext("turn-1", "gpt-test", "high"),
		codexTokenCount(10, 2, 100, 20, 1000),
		codexTaskComplete("turn-1", int64(38114)),
	}, nil)
	if len(sink.rows) != 2 {
		t.Fatalf("expected 2 rows (step + ttft), got %d", len(sink.rows))
	}
	ttftKey := UID("codex-ttft", st["sid"], st["turn"])
	ttftRow, ok := sink.rows[ttftKey]
	if !ok {
		t.Fatalf("missing ttft row for key %s", ttftKey)
	}
	if ttftRow.Counters.TTFTN != 1 || ttftRow.Counters.TTFTMs != 38114 || ttftRow.Model != "gpt-test" || ttftRow.Effort != "high" {
		t.Fatalf("unexpected ttft row: %+v", ttftRow)
	}

	// configuration_update updates effort
	_, sink2 := runCodex([]map[string]any{
		codexSessionMeta("sess-1"),
		codexTurnContext("turn-1", "gpt-test", "low"),
		codexRec("response_item", map[string]any{"type": "configuration_update", "reasoning": map[string]any{"effort": "max"}}, ""),
		codexTokenCount(10, 2, 100, 20, 1000),
	}, nil)
	if got := sink2.orderedRows()[0].Effort; got != "max" {
		t.Fatalf("expected updated effort max, got %q", got)
	}

	// Missing or zero TTFT emits nothing
	_, sink3 := runCodex([]map[string]any{
		codexSessionMeta("sess-1"),
		codexTurnContext("turn-1", "gpt-test", "high"),
		codexTaskComplete("turn-1", nil),
		codexTaskComplete("turn-1", int64(0)),
	}, nil)
	if len(sink3.rows) != 0 {
		t.Fatalf("expected 0 rows for missing/zero ttft, got %d", len(sink3.rows))
	}
}

func TestCodexStateJSONRoundtripAndProxyAndToolStop(t *testing.T) {
	// JSON state roundtrip preserves cumulative dedup
	st, sink := runCodex([]map[string]any{
		codexSessionMeta("sess-1"),
		codexTurnContext("turn-1", "gpt-test", "high"),
		codexTokenCount(10, 2, 100, 20, 1000),
	}, nil)
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	var reloaded map[string]any
	if err := decodeJSONNumberMap(raw, &reloaded); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	sink2 := newUpsertSink()
	ParseCodex(codexTokenCount(10, 2, 100, 20, 1000), reloaded, sink2.emit)
	if len(sink2.rows) != 0 {
		t.Fatalf("expected duplicate suppressed after JSON roundtrip, got %d", len(sink2.rows))
	}
	ParseCodex(codexTokenCount(5, 1, 105, 21, 1000), reloaded, sink2.emit)
	if len(sink2.rows) != 1 || sink2.keys[0] == sink.keys[0] {
		t.Fatalf("expected new distinct step after roundtrip")
	}

	// Visible thinking proxy when reasoning_output_tokens absent & estimate stops before tool call
	start := codexTaskStarted("turn-1", "2026-01-01T00:00:01.000Z")
	last := codexRec("event_msg", map[string]any{
		"type": "token_count",
		"info": map[string]any{
			"last_token_usage":  map[string]any{"output_tokens": 10},
			"total_token_usage": map[string]any{"output_tokens": 10},
		},
	}, "2026-01-01T00:00:48.000Z")
	_, sink3 := runCodex([]map[string]any{
		codexSessionMeta("sess-1"),
		codexTurnContext("turn-1", "gpt-test", "high"),
		start,
		codexRec("event_msg", map[string]any{
			"type": "item_completed",
			"item": map[string]any{"type": "Reasoning", "summary_text": []any{"thinking..."}},
		}, "2026-01-01T00:00:02.000Z"),
		codexRec("response_item", map[string]any{"type": "custom_tool_call"}, "2026-01-01T00:00:03.000Z"),
		last,
	}, nil)
	c := sink3.orderedRows()[0].Counters
	if c.ReasonN != 0 || c.VisibleN != 1 || c.Visible != 1 || c.EstimateMs != 2000 {
		t.Fatalf("expected visible proxy + 2000ms estimate before tool call, got %+v", c)
	}

	// Raw IDs never leak into serialized state
	stRaw, _ := runCodex([]map[string]any{
		codexSessionMeta("raw-session-id"),
		codexTurnContext("raw-turn-id", "m", "high"),
		codexToolDone("CommandExecution", "raw-item-id", 1, 2, "raw-turn-id"),
		codexTokenCount(10, 2, 100, 20, 1000),
		codexTaskComplete("raw-turn-id", int64(10)),
	}, nil)
	blob, _ := json.Marshal(stRaw)
	for _, needle := range []string{"raw-session-id", "raw-turn-id", "raw-item-id"} {
		if strings.Contains(string(blob), needle) {
			t.Fatalf("raw identifier %q leaked into state: %s", needle, string(blob))
		}
	}
}
