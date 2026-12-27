package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func isoSec(sec, ms int) string {
	return fmt.Sprintf("2026-01-01T00:00:%02d.%03dZ", sec, ms)
}

func claudeRequest(reqID string, atSec int) map[string]any {
	return map[string]any{
		"type":      "api-request",
		"sessionId": "session-raw",
		"id":        reqID,
		"timestamp": isoSec(atSec, 0),
		"params": map[string]any{
			"model":         "request-model",
			"output_config": map[string]any{"effort": "high"},
		},
	}
}

func claudeAssistant(blockIdx int, content []any, atSec int, reqID, msgID, stopReason, model, effort string, thinkTok, outTok any) map[string]any {
	usage := map[string]any{}
	if outTok != nil {
		usage["output_tokens"] = outTok
	}
	if thinkTok != nil {
		usage["output_tokens_details"] = map[string]any{"thinking_tokens": thinkTok}
	}
	rec := map[string]any{
		"type":          "assistant",
		"sessionId":     "session-raw",
		"apiBlockIndex": blockIdx,
		"timestamp":     isoSec(atSec, 0),
		"effort":        effort,
		"message": map[string]any{
			"id":          msgID,
			"model":       model,
			"stop_reason": stopReason,
			"content":     content,
			"usage":       usage,
		},
	}
	if reqID != "" {
		rec["requestRef"] = reqID
	}
	return rec
}

func TestClaudeFragmentsMergeAndHashedState(t *testing.T) {
	st := map[string]any{"file": "file-hash"}
	sink := newUpsertSink()

	ParseClaude(claudeRequest("req-1", 0), st, sink.emit)
	ParseClaude(claudeAssistant(0, []any{map[string]any{"type": "thinking", "thinking": "plan"}}, 1, "req-1", "msg-1", "tool_use", "message-model", "medium", 1234, 100), st, sink.emit)
	ParseClaude(claudeAssistant(1, []any{map[string]any{"type": "tool_use", "id": "tool-1", "name": "Bash"}}, 2, "req-1", "msg-1", "tool_use", "message-model", "medium", 1234, 100), st, sink.emit)
	// Repeated block snapshot must not double-count tool-1
	ParseClaude(claudeAssistant(1, []any{map[string]any{"type": "tool_use", "id": "tool-1", "name": "Bash"}}, 2, "req-1", "msg-1", "tool_use", "message-model", "medium", 1234, 100), st, sink.emit)
	ParseClaude(map[string]any{"type": "call-started", "sessionId": "session-raw", "toolUseId": "tool-1", "timestamp": isoSec(1, 500)}, st, sink.emit)
	ParseClaude(map[string]any{
		"type":      "user",
		"sessionId": "session-raw",
		"timestamp": isoSec(3, 0),
		"message": map[string]any{
			"role":    "user",
			"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tool-1"}},
		},
	}, st, sink.emit)

	if len(sink.rows) != 1 {
		t.Fatalf("expected 1 merged row, got %d", len(sink.rows))
	}
	row := sink.orderedRows()[0]
	if row.Model != "request-model" || row.Effort != "high" {
		t.Fatalf("expected request model/effort precedence, got %s/%s", row.Model, row.Effort)
	}
	c := row.Counters
	if c.Steps != 1 || c.OutN != 1 || c.Out != 100 || c.ReasonN != 1 || c.Reason != 1234 || c.Active != 1 ||
		c.VisibleN != 1 || c.Visible != 1 || c.ToolN != 1 || c.Tools != 1 || c.ToolSteps != 1 || c.Multi != 0 ||
		c.Peak != 1 || c.TTFTN != 0 || c.EstimateN != 1 || c.EstimateTokens != 100 || c.EstimateMs != 2000 ||
		c.TimedMulti != 0 || c.TPSN != 0 {
		t.Fatalf("unexpected merged counters: %+v", c)
	}

	blob, _ := json.Marshal(st)
	for _, raw := range []string{"session-raw", "req-1", "msg-1", "tool-1"} {
		if strings.Contains(string(blob), raw) {
			t.Fatalf("raw identifier %q leaked into claude state", raw)
		}
	}
}

func TestClaudeBatchedAndInterleavedOverlap(t *testing.T) {
	t.Run("batched results cannot prove overlap", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		ParseClaude(claudeRequest("req-m", 0), st, sink.emit)
		ParseClaude(claudeAssistant(0, []any{
			map[string]any{"type": "tool_use", "id": "tool-a"},
			map[string]any{"type": "tool_use", "id": "tool-b"},
		}, 1, "req-m", "msg-m", "tool_use", "m", "high", 10, 20), st, sink.emit)
		ParseClaude(map[string]any{"type": "call-started", "sessionId": "session-raw", "toolUseId": "tool-a", "timestamp": isoSec(1, 100)}, st, sink.emit)
		ParseClaude(map[string]any{"type": "call-started", "sessionId": "session-raw", "toolUseId": "tool-b", "timestamp": isoSec(1, 200)}, st, sink.emit)
		ParseClaude(map[string]any{
			"type":      "user",
			"sessionId": "session-raw",
			"timestamp": isoSec(5, 0),
			"message": map[string]any{
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "tool-a"},
					map[string]any{"type": "tool_result", "tool_use_id": "tool-b"},
				},
			},
		}, st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.Tools != 2 || c.Multi != 1 || c.TimedMulti != 0 || c.Overlap != 0 {
			t.Fatalf("batched tool_results must not produce overlap: %+v", c)
		}
	})

	t.Run("interleaved independent replies prove overlap", func(t *testing.T) {
		st := map[string]any{"file": "a"}
		sink := newUpsertSink()
		send := func(at int, extra map[string]any) {
			extra["sessionId"] = "s"
			extra["timestamp"] = isoSec(at, 0)
			ParseClaude(extra, st, sink.emit)
		}
		send(0, map[string]any{"type": "api-request", "id": "r"})
		send(1, map[string]any{"type": "assistant", "requestId": "r", "message": map[string]any{
			"model": "test",
			"content": []any{
				map[string]any{"type": "tool_use", "id": "a"},
				map[string]any{"type": "tool_use", "id": "b"},
			},
		}})
		send(2, map[string]any{"type": "call-started", "toolUseId": "a"})
		send(3, map[string]any{"type": "api-request", "id": "side"})
		send(4, map[string]any{"type": "call-started", "toolUseId": "b"})
		send(5, map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a"}}}})
		send(6, map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "b"}}}})
		c := sink.orderedRows()[0].Counters
		if c.TimedMulti != 1 || c.Overlap != 1 {
			t.Fatalf("expected timed_multi=1 overlap=1, got %+v", c)
		}
	})

	t.Run("sequential tools have timed_multi=1 overlap=0", func(t *testing.T) {
		st := map[string]any{"file": "file-hash"}
		sink := newUpsertSink()
		ParseClaude(claudeRequest("req-s", 0), st, sink.emit)
		ParseClaude(claudeAssistant(0, []any{
			map[string]any{"type": "tool_use", "id": "a"},
			map[string]any{"type": "tool_use", "id": "b"},
		}, 1, "req-s", "msg-s", "tool_use", "m", "high", 10, 20), st, sink.emit)
		ParseClaude(map[string]any{"type": "call-started", "sessionId": "session-raw", "toolUseId": "a", "timestamp": isoSec(1, 100)}, st, sink.emit)
		ParseClaude(map[string]any{"type": "user", "sessionId": "session-raw", "timestamp": isoSec(2, 0), "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a"}}}}, st, sink.emit)
		if sink.orderedRows()[0].Counters.TimedMulti != 0 {
			t.Fatalf("partial tool intervals should not set timed_multi")
		}
		ParseClaude(map[string]any{"type": "call-started", "sessionId": "session-raw", "toolUseId": "b", "timestamp": isoSec(3, 100)}, st, sink.emit)
		ParseClaude(map[string]any{"type": "user", "sessionId": "session-raw", "timestamp": isoSec(4, 0), "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "b"}}}}, st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.TimedMulti != 1 || c.Overlap != 0 {
			t.Fatalf("expected timed_multi=1 overlap=0, got %+v", c)
		}
	})
}

func TestClaudeContradictoryZeroAndSyntheticAndTTFT(t *testing.T) {
	t.Run("contradictory zero thinking tokens suppressed to proxy only", func(t *testing.T) {
		st := map[string]any{"file": "f"}
		sink := newUpsertSink()
		ParseClaude(claudeAssistant(0, []any{map[string]any{"type": "thinking", "thinking": "x"}}, 1, "req-c", "msg-c", "end_turn", "m", "high", 0, 0), st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.ReasonN != 0 || c.VisibleN != 1 || c.Visible != 1 {
			t.Fatalf("expected proxy-only when thinking block contradicts 0 thinking_tokens: %+v", c)
		}
	})

	t.Run("explicit zero without thinking block is measured", func(t *testing.T) {
		st := map[string]any{"file": "f"}
		sink := newUpsertSink()
		ParseClaude(claudeAssistant(0, []any{map[string]any{"type": "text", "text": "done"}}, 1, "req-z", "msg-z", "end_turn", "m", "high", 0, 0), st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.ReasonN != 1 || c.Reason != 0 || c.Active != 0 || c.VisibleN != 1 || c.Visible != 0 || c.Tools != 0 {
			t.Fatalf("expected explicit measured zero reasoning: %+v", c)
		}
	})

	t.Run("synthetic ignored", func(t *testing.T) {
		st := map[string]any{"file": "f"}
		sink := newUpsertSink()
		ParseClaude(claudeAssistant(0, []any{map[string]any{"type": "text", "text": "done"}}, 1, "req-synth", "msg-synth", "end_turn", "<synthetic>", "high", 0, 10), st, sink.emit)
		if len(sink.rows) != 0 {
			t.Fatalf("expected synthetic record ignored")
		}
		if _, exists := st["claude_events"]; exists {
			t.Fatalf("expected state untouched for synthetic record")
		}
	})

	t.Run("explicit firstTokenMs measured", func(t *testing.T) {
		st := map[string]any{"file": "f"}
		sink := newUpsertSink()
		rec := claudeAssistant(0, []any{map[string]any{"type": "text", "text": "done"}}, 1, "req-ttft", "msg-ttft", "end_turn", "m", "high", nil, 10)
		rec["firstTokenMs"] = 820
		ParseClaude(claudeRequest("req-ttft", 0), st, sink.emit)
		ParseClaude(rec, st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.TTFTN != 1 || c.TTFTMs != 820 {
			t.Fatalf("expected measured ttft 820ms, got %+v", c)
		}
	})

	t.Run("copied files share logical keys", func(t *testing.T) {
		stA, stB := map[string]any{"file": "copy-a"}, map[string]any{"file": "copy-b"}
		sinkA, sinkB := newUpsertSink(), newUpsertSink()
		rec := claudeAssistant(0, []any{map[string]any{"type": "text", "text": "done"}}, 1, "req-copy", "msg-copy", "end_turn", "m", "high", nil, 10)
		ParseClaude(claudeRequest("req-copy", 0), stA, sinkA.emit)
		ParseClaude(rec, stA, sinkA.emit)
		ParseClaude(claudeRequest("req-copy", 0), stB, sinkB.emit)
		ParseClaude(rec, stB, sinkB.emit)
		if sinkA.keys[len(sinkA.keys)-1] != sinkB.keys[len(sinkB.keys)-1] {
			t.Fatalf("copied files must produce identical keys")
		}
	})

	t.Run("implausible request interval produces no fake timing", func(t *testing.T) {
		st := map[string]any{"file": "f"}
		sink := newUpsertSink()
		ParseClaude(claudeRequest("req-bad", 5), st, sink.emit)
		ParseClaude(claudeAssistant(0, []any{map[string]any{"type": "text", "text": "done"}}, 1, "req-bad", "msg-bad", "end_turn", "m", "high", nil, 10), st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.TTFTMs != 0 || c.EstimateMs != 0 {
			t.Fatalf("negative interval must not emit timing: %+v", c)
		}
	})
}
