package rollout

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/internal/jsonline"
	"pgregory.net/rapid"
)

const sampleRollout = `{"timestamp":"2026-01-01T00:00:00.725Z","ordinal":0,"type":"session_meta","payload":{"id":"11111111-1111-4111-8111-111111111111","cwd":"/work/demo","cli_version":"0.163.0","originator":"codex"}}
{"timestamp":"2026-01-01T00:00:01Z","type":"turn_context","payload":{"model":"gpt-5-codex","approval_policy":"on-request","effort":"high","sandbox_policy":{"type":"workspace-write"}}}
{"timestamp":"2026-01-01T00:00:02Z","type":"response_item","payload":{"type":"message","id":"msg_user","role":"user","content":[{"type":"input_text","text":"run the tests"}]}}
{"timestamp":"2026-01-01T00:00:03Z","type":"response_item","payload":{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"I will run them"}]}}
{"timestamp":"2026-01-01T00:00:04Z","type":"response_item","payload":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"shell","arguments":"{\"command\":\"go test ./...\"}"}}
{"timestamp":"2026-01-01T00:00:05Z","type":"response_item","payload":{"type":"function_call_output","id":"fco_1","call_id":"call_1","output":[{"type":"input_text","text":"ok"}]}}
{"timestamp":"2026-01-01T00:00:06Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":20,"cache_write_input_tokens":0,"output_tokens":10,"reasoning_output_tokens":4,"total_tokens":110},"last_token_usage":{"input_tokens":100,"cached_input_tokens":20,"output_tokens":10,"reasoning_output_tokens":4,"total_tokens":110},"model_context_window":200000}}}
{"timestamp":"2026-01-01T00:00:07Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1","last_agent_message":"All green"}}
`

func writeRollout(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rollout-test.jsonl")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadAllDecodesTypedEvents(t *testing.T) {
	path := writeRollout(t, sampleRollout)
	events, err := ReadAll(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 8 {
		t.Fatalf("events = %d, want 8", len(events))
	}

	meta := events[0]
	if meta.Type != TypeSessionMeta || meta.Session == nil {
		t.Fatalf("meta not decoded: %+v", meta)
	}
	if meta.Session.ID != "11111111-1111-4111-8111-111111111111" || meta.Session.Cwd != "/work/demo" {
		t.Fatalf("session = %+v", meta.Session)
	}
	if meta.Session.CLIVersion != "0.163.0" {
		t.Fatalf("cli version = %q", meta.Session.CLIVersion)
	}
	if !meta.Timestamp.Equal(meta.Session.Timestamp) && meta.Timestamp.IsZero() {
		t.Fatal("envelope timestamp missing")
	}

	ctx := events[1]
	if ctx.Context == nil || ctx.Context.Model != "gpt-5-codex" || ctx.Context.Effort != "high" {
		t.Fatalf("context = %+v", ctx.Context)
	}
	if ctx.Context.SandboxPolicy == nil || ctx.Context.SandboxPolicy.Type != "workspace-write" {
		t.Fatalf("sandbox = %+v", ctx.Context.SandboxPolicy)
	}

	user := events[2]
	if user.Item == nil || user.Item.Role != "user" || user.Item.TextContent() != "run the tests" {
		t.Fatalf("user item = %+v", user.Item)
	}
	reasoning := events[3]
	if reasoning.Item == nil || len(reasoning.Item.SummaryText) != 1 || reasoning.Item.SummaryText[0] != "I will run them" {
		t.Fatalf("reasoning = %+v", reasoning.Item)
	}
	call := events[4]
	if call.Item.Name != "shell" || call.Item.CallID != "call_1" || string(call.Item.Arguments) == "" {
		t.Fatalf("call = %+v", call.Item)
	}
	out := events[5]
	if out.Item.CallID != "call_1" {
		t.Fatalf("output call id = %q", out.Item.CallID)
	}

	tc := events[6]
	if tc.Message == nil || tc.Message.Info == nil {
		t.Fatalf("token count = %+v", tc.Message)
	}
	if tc.Message.Info.Total.Total != 110 || tc.Message.Info.Total.Fresh() != 80 {
		t.Fatalf("counts = %+v fresh=%d", tc.Message.Info.Total, tc.Message.Info.Total.Fresh())
	}

	done := events[7]
	if done.Message == nil || done.Message.LastAgentMessage != "All green" || done.Message.Type != PayloadTaskComplete {
		t.Fatalf("task complete = %+v", done.Message)
	}
}

func TestOffsetsAreLineStartsAndResumable(t *testing.T) {
	path := writeRollout(t, sampleRollout)
	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	var offsets []int64
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		offsets = append(offsets, ev.Offset)
	}
	if len(offsets) != 8 {
		t.Fatalf("got %d events", len(offsets))
	}

	// Resume from the offset of event 3 and read the rest.
	r2, err := NewReaderAt(path, offsets[3])
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	ev, err := r2.Next()
	if err != nil {
		t.Fatal(err)
	}
	if ev.Offset != offsets[3] || ev.Item == nil || ev.Item.Type != PayloadReasoning {
		t.Fatalf("resume event offset=%d type=%q", ev.Offset, ev.PayloadType)
	}
}

func TestIncrementalTailHandlesHalfLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	if _, err := f.WriteString(`{"type":"session_meta","payload":{"id":"a"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	ev, err := r.Next()
	if err != nil || ev.PayloadType != "" && ev.Type != TypeSessionMeta {
		t.Fatalf("first ev=%+v err=%v", ev, err)
	}

	// Partial second line.
	if _, err := f.WriteString(`{"type":"event_msg","payload":{"type":"agent_message","message":"hel`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Next(); !errors.Is(err, jsonline.ErrPartialLine) {
		t.Fatalf("want partial error, got %v", err)
	}
	if r.PartialLine() == nil {
		t.Fatal("expected buffered partial line")
	}
	cursor := r.Cursor()
	if cursor.Offset != int64(len(`{"type":"session_meta","payload":{"id":"a"}}`)+1) {
		t.Fatalf("cursor = %d", cursor.Offset)
	}

	// Complete the line.
	if _, err := f.WriteString(`lo"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	ev, err = r.Next()
	if err != nil {
		t.Fatalf("after flush: %v", err)
	}
	if ev.Message == nil || ev.Message.Message != "hello" {
		t.Fatalf("completed event = %+v", ev.Message)
	}
}

func TestMalformedLineReportedButScanContinues(t *testing.T) {
	content := "not json\n" + sampleRollout
	path := writeRollout(t, content)
	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Next(); !errors.Is(err, ErrMalformedLine) {
		t.Fatalf("malformed err = %v", err)
	}
	ev, err := r.Next()
	if err != nil {
		t.Fatalf("line after malformed: %v", err)
	}
	if ev.Type != TypeSessionMeta {
		t.Fatalf("next type = %q", ev.Type)
	}
}

func TestDecodeUnknownPayloadKeepsRaw(t *testing.T) {
	line := []byte(`{"timestamp":"2026-01-01T00:00:00Z","type":"future_type","payload":{"newThing":[1,2,3]}}`)
	ev, err := Decode(line, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Type != "future_type" || string(ev.Payload) == "" {
		t.Fatalf("event = %+v", ev)
	}
	var raw map[string]any
	if err := json.Unmarshal(ev.Payload, &raw); err != nil || raw["newThing"] == nil {
		t.Fatalf("raw payload not retained: %v %v", raw, err)
	}
}

func TestSessionIDAcrossShapes(t *testing.T) {
	ev, err := Decode([]byte(`{"type":"token_usage_record","payload":{"thread_id":"t1","session_id":"s1"}}`), 0)
	if err != nil {
		t.Fatal(err)
	}
	if ev.SessionID() != "t1" {
		t.Fatalf("SessionID = %q", ev.SessionID())
	}
}

func TestIncrementalTailResumesAfterCleanEOF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live-eof.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	firstLine := `{"type":"session_meta","payload":{"id":"a"}}` + "\n"
	if _, err := f.WriteString(firstLine); err != nil {
		t.Fatal(err)
	}
	ev, err := r.Next()
	if err != nil || ev.Type != TypeSessionMeta {
		t.Fatalf("first ev=%+v err=%v", ev, err)
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("caught-up Next err = %v, want io.EOF", err)
	}

	secondLine := `{"type":"event_msg","payload":{"type":"agent_message","message":"after eof"}}` + "\n"
	if _, err := f.WriteString(secondLine); err != nil {
		t.Fatal(err)
	}
	ev, err = r.Next()
	if err != nil {
		t.Fatalf("Next after append past clean EOF: %v", err)
	}
	if ev.Message == nil || ev.Message.Message != "after eof" {
		t.Fatalf("second ev = %+v", ev)
	}
	if ev.Offset != int64(len(firstLine)) {
		t.Fatalf("second ev offset = %d, want %d", ev.Offset, len(firstLine))
	}
}

func TestDecodeRejectsNonObjectJSONLines(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{name: "null", line: "null"},
		{name: "padded_null", line: "  null \t "},
		{name: "array", line: "[1,2,3]"},
		{name: "string", line: `"hello"`},
		{name: "number", line: "42"},
		{name: "bool", line: "true"},
		{name: "empty", line: ""},
		{name: "whitespace", line: "   \t  "},
		{name: "vertical_tab_before_object", line: "\v{\"type\":\"event_msg\"}"},
		{name: "form_feed_before_object", line: "\f{\"type\":\"event_msg\"}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := Decode([]byte(tc.line), 10)
			if err == nil {
				t.Fatalf("Decode(%q) = %+v, want error", tc.line, ev)
			}
		})
	}

	// Reader.Next and ReadAll must surface ErrMalformedLine on a null line
	// and preserve underlying JSON syntax/type errors via %w.
	path := writeRollout(t, "null\n"+`{"type":"session_meta","payload":{"id":"ok"}}`+"\nnot json\n[1,2]\n")
	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	if _, err := r.Next(); !errors.Is(err, ErrMalformedLine) {
		t.Fatalf("Next on null line err = %v, want ErrMalformedLine", err)
	}
	ev, err := r.Next()
	if err != nil || ev.SessionID() != "ok" {
		t.Fatalf("Next after null line = (%+v, %v), want session ok", ev, err)
	}
	_, err = r.Next()
	if !errors.Is(err, ErrMalformedLine) {
		t.Fatalf("Next on syntax error err = %v, want ErrMalformedLine", err)
	}
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) {
		t.Fatalf("Next malformed err = %v, want wrapped *json.SyntaxError", err)
	}
	_, err = r.Next()
	if !errors.Is(err, ErrMalformedLine) {
		t.Fatalf("Next on array line err = %v, want ErrMalformedLine", err)
	}
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) {
		t.Fatalf("Next array err = %v, want wrapped *json.UnmarshalTypeError", err)
	}

	if _, err := ReadAll(writeRollout(t, "null\n")); !errors.Is(err, ErrMalformedLine) {
		t.Fatalf("ReadAll on null line err = %v, want ErrMalformedLine", err)
	}
	if _, err := ReadAll(writeRollout(t, "not json\n")); !errors.Is(err, ErrMalformedLine) || !errors.As(err, &syntaxErr) {
		t.Fatalf("ReadAll on syntax error err = %v, want ErrMalformedLine wrapping *json.SyntaxError", err)
	}
}

func TestDecodeToleratesAbsentAndUnparseableTimestamps(t *testing.T) {
	t.Run("envelope_unparseable_timestamps_zero_without_dropping_event", func(t *testing.T) {
		for _, ts := range []string{`""`, `"not-a-timestamp"`, `1700000000`, `null`, `{}`} {
			line := fmt.Sprintf(`{"timestamp":%s,"type":"event_msg","payload":{"type":"agent_message","message":"kept"}}`, ts)
			ev, err := Decode([]byte(line), 7)
			if err != nil {
				t.Fatalf("Decode with timestamp=%s failed: %v", ts, err)
			}
			if !ev.Timestamp.IsZero() {
				t.Fatalf("timestamp=%s produced non-zero Timestamp=%v", ts, ev.Timestamp)
			}
			if ev.Message == nil || ev.Message.Message != "kept" {
				t.Fatalf("timestamp=%s dropped message: %+v", ts, ev)
			}
		}
	})

	t.Run("envelope_valid_rfc3339_preserved", func(t *testing.T) {
		line := `{"timestamp":"2026-01-01T00:00:00.725Z","type":"event_msg","payload":{"type":"agent_message","message":"ok"}}`
		ev, err := Decode([]byte(line), 0)
		if err != nil {
			t.Fatalf("Decode valid timestamp: %v", err)
		}
		want := time.Date(2026, 1, 1, 0, 0, 0, 725_000_000, time.UTC)
		if !ev.Timestamp.Equal(want) {
			t.Fatalf("Timestamp = %v, want %v", ev.Timestamp, want)
		}
	})

	t.Run("session_meta_unparseable_timestamp_and_non_string_payload_type", func(t *testing.T) {
		line := `{"timestamp":"bad","type":"session_meta","payload":{"id":"sess-1","cwd":"/repo","timestamp":"","type":123}}`
		ev, err := Decode([]byte(line), 0)
		if err != nil {
			t.Fatalf("Decode session_meta: %v", err)
		}
		if ev.Session == nil || ev.Session.ID != "sess-1" || ev.Session.Cwd != "/repo" {
			t.Fatalf("ev.Session = %+v, want id=sess-1 cwd=/repo", ev.Session)
		}
		if !ev.Session.Timestamp.IsZero() || !ev.Timestamp.IsZero() {
			t.Fatalf("expected zero timestamps, got env=%v session=%v", ev.Timestamp, ev.Session.Timestamp)
		}
		if ev.PayloadType != "" {
			t.Fatalf("non-string payload type should leave PayloadType empty, got %q", ev.PayloadType)
		}
	})

	t.Run("non_string_payload_type_preserves_event_msg_and_response_item", func(t *testing.T) {
		msgLine := `{"type":"event_msg","payload":{"type":123,"message":"kept","turn_id":"t-1"}}`
		ev, err := Decode([]byte(msgLine), 0)
		if err != nil {
			t.Fatalf("Decode event_msg: %v", err)
		}
		if ev.PayloadType != "" {
			t.Fatalf("event_msg PayloadType = %q, want empty", ev.PayloadType)
		}
		if ev.Message == nil || ev.Message.Message != "kept" || ev.Message.TurnID != "t-1" {
			t.Fatalf("event_msg dropped Message on non-string type: %+v", ev)
		}

		itemLine := `{"type":"response_item","payload":{"type":123,"role":"assistant","content":[{"type":"text","text":"kept item"}]}}`
		ev, err = Decode([]byte(itemLine), 0)
		if err != nil {
			t.Fatalf("Decode response_item: %v", err)
		}
		if ev.PayloadType != "" {
			t.Fatalf("response_item PayloadType = %q, want empty", ev.PayloadType)
		}
		if ev.Item == nil || ev.Item.Role != "assistant" || ev.Item.TextContent() != "kept item" {
			t.Fatalf("response_item dropped Item on non-string type: %+v", ev)
		}

		nestedLine := `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":123,"role":"assistant","content":[{"type":"text","text":"nested kept"}]}}}`
		ev, err = Decode([]byte(nestedLine), 0)
		if err != nil {
			t.Fatalf("Decode nested item_completed: %v", err)
		}
		if ev.PayloadType != PayloadItemCompleted || ev.Message == nil || ev.Item == nil || ev.Item.TextContent() != "nested kept" {
			t.Fatalf("nested item_completed dropped Item on non-string item.type: %+v", ev)
		}

		badNestedLine := `{"type":"event_msg","payload":{"type":"item_completed","item":"not-an-object"}}`
		ev, err = Decode([]byte(badNestedLine), 0)
		if err != nil {
			t.Fatalf("Decode bad nested item_completed: %v", err)
		}
		if ev.Message != nil || ev.Item != nil || len(ev.Payload) == 0 {
			t.Fatalf("bad nested item_completed should fail closed on typed fields and retain raw payload: %+v", ev)
		}
	})

	t.Run("non_object_payload_retains_raw_without_panicking", func(t *testing.T) {
		for _, payload := range []string{`null`, `  null  `, `[1,2]`, `"raw"`, `42`} {
			line := fmt.Sprintf(`{"type":"response_item","payload":%s}`, payload)
			ev, err := Decode([]byte(line), 0)
			if err != nil {
				t.Fatalf("Decode payload=%s failed: %v", payload, err)
			}
			if ev.Item != nil {
				t.Fatalf("payload=%s unexpectedly populated ev.Item: %+v", payload, ev.Item)
			}
			if len(ev.Payload) == 0 {
				t.Fatalf("payload=%s lost raw payload", payload)
			}
		}
	})
}

func TestReaderClonesRawAndPartialSlicesAcrossCompaction(t *testing.T) {
	// Build >128 KiB of lines so jsonline.Reader fills and compacts its 64 KiB buffer multiple times.
	var buf bytes.Buffer
	const numLines = 400
	want := make([]string, numLines)
	for i := range numLines {
		line := fmt.Sprintf(`{"type":"event_msg","ordinal":%d,"payload":{"type":"agent_message","message":"%04d-%s"}}`,
			i, i, strings.Repeat("x", 320))
		want[i] = line
		buf.WriteString(line)
		buf.WriteByte('\n')
	}

	path := writeRollout(t, buf.String())
	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	// Retain returned ReadRaw slices without copying in caller.
	got := make([][]byte, 0, numLines)
	for {
		line, _, err := r.ReadRaw()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("ReadRaw: %v", err)
		}
		got = append(got, line)
	}
	if len(got) != numLines {
		t.Fatalf("ReadRaw count = %d, want %d", len(got), numLines)
	}
	for i := range numLines {
		if string(got[i]) != want[i] {
			t.Fatalf("line %d corrupted after subsequent reads: got prefix %q, want prefix %q",
				i, string(got[i][:min(64, len(got[i]))]), want[i][:min(64, len(want[i]))])
		}
	}

	// Verify PartialLine snapshot stays immutable after subsequent appends compact the buffer.
	livePath := filepath.Join(t.TempDir(), "partial-clone.jsonl")
	f, err := os.Create(livePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Repeat("a", 1024) + "\npartial-prefix"); err != nil {
		t.Fatal(err)
	}
	lr, err := NewReader(livePath)
	if err != nil {
		t.Fatal(err)
	}
	defer lr.Close()
	if _, _, err := lr.ReadRaw(); err != nil {
		t.Fatalf("first ReadRaw: %v", err)
	}
	if _, _, err := lr.ReadRaw(); !errors.Is(err, ErrPartialLine) || !errors.Is(err, jsonline.ErrPartialLine) {
		t.Fatalf("partial ReadRaw err = %v, want ErrPartialLine", err)
	}
	if _, err := lr.Next(); !errors.Is(err, ErrPartialLine) {
		t.Fatalf("partial Next err = %v, want rollout.ErrPartialLine", err)
	}
	partialSnap := lr.PartialLine()
	if string(partialSnap) != "partial-prefix" {
		t.Fatalf("PartialLine = %q, want partial-prefix", string(partialSnap))
	}
	if _, err := f.WriteString("-done\n" + strings.Repeat("Z", 70*1024) + "\n"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, _, err := lr.ReadRaw(); err != nil {
			t.Fatalf("drain ReadRaw: %v", err)
		}
	}
	if string(partialSnap) != "partial-prefix" {
		t.Fatalf("retained PartialLine slice mutated to %q", string(partialSnap))
	}
}

func TestDecodeAndReadRaw_Rapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nonObj := rapid.SampledFrom([]string{
			"null", "  null  ", "[]", "[1]", `"text"`, "0", "-42", "true", "false", "", "   ",
		}).Draw(rt, "non_object")
		if ev, err := Decode([]byte(nonObj), 0); err == nil {
			rt.Fatalf("Decode(%q) unexpectedly succeeded: %+v", nonObj, ev)
		}

		badTS := rapid.SampledFrom([]string{`""`, `"bad"`, `12345`, `null`, `true`, `[]`}).Draw(rt, "bad_ts")
		msg := rapid.StringMatching(`[a-zA-Z0-9 _-]{0,32}`).Draw(rt, "msg")
		line, err := json.Marshal(map[string]any{
			"timestamp": json.RawMessage(badTS),
			"type":      TypeEventMsg,
			"payload": map[string]any{
				"type":    PayloadAgentMessage,
				"message": msg,
			},
		})
		if err != nil {
			rt.Fatal(err)
		}
		ev, err := Decode(line, 123)
		if err != nil {
			rt.Fatalf("Decode valid object with ts=%s failed: %v", badTS, err)
		}
		if ev.Offset != 123 || !ev.Timestamp.IsZero() || ev.Message == nil || ev.Message.Message != msg {
			rt.Fatalf("unexpected decoded event: %+v", ev)
		}
	})
}
