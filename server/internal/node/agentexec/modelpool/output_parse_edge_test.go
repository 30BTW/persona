package modelpool

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestParseClaudeResultRejectsNonResultEvents(t *testing.T) {
	// Standalone non-result events carrying a subtype must never be parsed as a failed ClaudeResult.
	for _, line := range []string{
		`{"type":"system","subtype":"init","session_id":"s-1","model":"claude-sonnet-4-5"}`,
		`{"type":"system","subtype":"hook_response","hook_name":"post-tool"}`,
		`{"type":"system","subtype":"compact_boundary"}`,
		`{"type":"assistant","subtype":"partial","message":{"role":"assistant"}}`,
	} {
		if r, ok := ParseClaudeResult(line); ok {
			t.Errorf("ParseClaudeResult(%s) = (%+v, true), want false", line, r)
		}
	}

	// A trailing system event after a real result must not shadow the result as an error.
	out := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s-1"}`,
		`{"type":"result","subtype":"success","is_error":false,"duration_ms":420,"result":"done","modelUsage":{"claude-sonnet-4-5":{"inputTokens":10}}}`,
		`{"type":"system","subtype":"hook_response","hook_name":"stop"}`,
	}, "\n")
	r, ok := ParseClaudeResult(out)
	if !ok || r.IsError() || r.Result() != "done" || r.Millis() != 420 || r.Model() != "claude-sonnet-4-5" {
		t.Fatalf("ParseClaudeResult(trailing system event) = (%+v, %v), want ok result=\"done\"", r, ok)
	}
}

func TestClaudeResultAnsweredNilMatch(t *testing.T) {
	r, ok := ParseClaudeResult(`{"type":"result","subtype":"success","is_error":false,"result":"ok","modelUsage":{"claude-sonnet-4-5":{"inputTokens":5}}}`)
	if !ok {
		t.Fatal("expected parsed result")
	}
	if got := r.Answered("sonnet", nil); got != "claude-sonnet-4-5" {
		t.Fatalf("Answered(sonnet, nil) = %q, want claude-sonnet-4-5", got)
	}
}

func TestParseAgyStreamOutputWithBracedPrefixes(t *testing.T) {
	out := strings.Join([]string{
		`shell {env=prod} {"event":"init","init":{"model":"gemini-4-neon-high"}}`,
		`warn {retry=1} {bad {"event":"result","result":{"status":"ok","stop_reason":"end_turn","response":"hello world","usage":{"input_tokens":12,"output_tokens":5,"cache_read_tokens":3}}}`,
	}, "\n")
	res := ParseAgyStreamOutput(out)
	if !res.HasResult() || res.Model() != "gemini-4-neon-high" || res.Status() != "ok" || res.StopReason() != "end_turn" || res.Response() != "hello world" {
		t.Fatalf("ParseAgyStreamOutput(braced) = %+v", res)
	}
	if res.Usage().InputTokens != 12 || res.Usage().OutputTokens != 5 || res.Usage().CacheReadInputTokens != 3 {
		t.Fatalf("Usage = %+v", res.Usage())
	}

	// Flat error envelope behind a braced prefix must also decode.
	flat := ParseAgyStreamOutput(`note {ctx} {"status":"error","error":"upstream timeout"}`)
	if !flat.HasResult() || flat.Status() != "error" || flat.ErrMsg() != "upstream timeout" {
		t.Fatalf("ParseAgyStreamOutput(flat braced) = %+v", flat)
	}
}

func TestUTF8BOMStructuredOutputAndCodexStderr(t *testing.T) {
	bomJSON := "\ufeff{\"event\":\"result\",\"result\":{\"status\":\"ok\",\"response\":\"authentication required\"}}"
	if !IsAgyStructuredOutputLine(bomJSON) {
		t.Fatalf("IsAgyStructuredOutputLine(BOM) = false, want true")
	}
	if IsAgyInteractiveAuthPrompt(bomJSON) {
		t.Fatalf("IsAgyInteractiveAuthPrompt(BOM structured JSON) = true, want false")
	}

	stderr := "\ufeff{\"type\":\"turn.started\"}\nreal error message\n"
	if got := CodexStderrText(stderr); got != "real error message" {
		t.Fatalf("CodexStderrText(BOM JSON) = %q, want %q", got, "real error message")
	}
}

func TestModelpoolOutputEdgeProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom([]string{
			"",
			"banner ",
			"warn {retry=1} ",
			"{a} {bad ",
			"\x1b]1337;Note={x}\x07",
		}).Draw(rt, "prefix")
		msg := rapid.StringMatching(`[a-zA-Z0-9 _-]{1,20}`).Draw(rt, "msg")
		model := rapid.StringMatching(`gemini-[a-z0-9-]{1,12}`).Draw(rt, "model")

		initBytes, _ := json.Marshal(map[string]any{
			"event": "init",
			"init":  map[string]any{"model": model},
		})
		resBytes, _ := json.Marshal(map[string]any{
			"event": "result",
			"result": map[string]any{
				"status":   "ok",
				"response": msg,
			},
		})
		got := ParseAgyStreamOutput(prefix + string(initBytes) + "\n" + prefix + string(resBytes))
		if !got.HasResult() || got.Model() != model || got.Response() != msg {
			rt.Fatalf("ParseAgyStreamOutput got %+v, want model=%q response=%q", got, model, msg)
		}

		// Non-result Claude events with arbitrary subtypes must never be parsed as a ClaudeResult.
		evType := rapid.SampledFrom([]string{"system", "assistant", "user", "rate_limit_event", "stream_event"}).Draw(rt, "evType")
		subtype := rapid.StringMatching(`[a-z_]{1,12}`).Draw(rt, "subtype")
		nonRes, _ := json.Marshal(map[string]any{"type": evType, "subtype": subtype})
		if cr, ok := ParseClaudeResult(prefix + string(nonRes)); ok {
			rt.Fatalf("ParseClaudeResult accepted non-result event %s as %+v", nonRes, cr)
		}
	})
}
