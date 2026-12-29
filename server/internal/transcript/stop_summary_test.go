package transcript

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

const (
	testSDKPrompt = `{"type":"user","uuid":"prompt","sessionId":"chat-background","entrypoint":"sdk-cli","timestamp":"2026-10-28T08:42:59Z","message":{"role":"user","content":"Check updates."}}`
	testSDKAnswer = `{"type":"assistant","uuid":"answer","sessionId":"chat-background","entrypoint":"sdk-cli","timestamp":"2026-10-28T08:43:00Z","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Ready."}]}}`
)

func testStopSummary(fields string) string {
	return `{"type":"system","subtype":"stop_hook_summary","uuid":"stop","parentUuid":"answer","sessionId":"chat-background","entrypoint":"sdk-cli","timestamp":"2026-10-28T08:43:01Z"` + fields + `}`
}

func parseStopSummaryLines(lines ...string) ([]proto.Item, *Meta) {
	meta := &Meta{}
	var items []proto.Item
	for i, line := range lines {
		items = append(items, ParseLine(i+1, []byte(line), meta)...)
	}
	return items, meta
}

func claudeDoneRow() proto.Session {
	return proto.Session{MachineID: "mac", SessionID: "chat-background", Assistant: true, Agent: "claude", Status: proto.StatusDone, State: proto.StateIdle}
}

func countTurnDuration(items []proto.Item) int {
	n := 0
	for _, it := range items {
		if it.Kind == "turn_duration" {
			n++
		}
	}
	return n
}

func TestCleanStopSummaryRequiresExplicitAllowedContinuation(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want bool
	}{
		{"clean hook", testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"failedHookErrorIndexes":[],"preventedContinuation":false`), true},
		{"hook error allowed", testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":["failed"],"failedHookErrorIndexes":[0],"preventedContinuation":false`), true},
		{"failed index only allowed", testStopSummary(`,"failedHookErrorIndexes":[2],"preventedContinuation":false`), true},
		{"no hook commands allowed", testStopSummary(`,"hookInfos":[],"hookErrors":[],"preventedContinuation":false`), true},
		{"blank hook command allowed", testStopSummary(`,"hookInfos":[{"command":"   "}],"hookErrors":[],"preventedContinuation":false`), true},
		{"missing hook lists allowed", testStopSummary(`,"preventedContinuation":false`), true},
		{"continuation prevented", testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":true`), false},
		{"prevented flag missing", testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[]`), false},
		{"prevented flag null", testStopSummary(`,"preventedContinuation":null`), false},
		{"prevented flag wrong type", testStopSummary(`,"preventedContinuation":"false"`), false},
		{"malformed line", `{"preventedContinuation":false`, false},
	} {
		if got := cleanStopSummary([]byte(tc.line)); got != tc.want {
			t.Errorf("%s: cleanStopSummary = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestStopHookSummaryClosesHeadlessClaudeTurn(t *testing.T) {
	row := claudeDoneRow()
	for _, tc := range []struct {
		name  string
		lines []string
		want  string
	}{
		{
			name: "clean hook",
			lines: []string{testSDKPrompt, testSDKAnswer,
				testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"failedHookErrorIndexes":[],"preventedContinuation":false`)},
			want: "stop#0",
		},
		{
			name: "hook error but continuation allowed",
			lines: []string{testSDKPrompt, testSDKAnswer,
				testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":["failed"],"failedHookErrorIndexes":[0],"preventedContinuation":false`)},
			want: "stop#0",
		},
		{
			name: "no hook command but continuation allowed",
			lines: []string{testSDKPrompt, testSDKAnswer,
				testStopSummary(`,"hookInfos":[],"hookErrors":[],"preventedContinuation":false`)},
			want: "stop#0",
		},
		{
			name: "blank hook command but continuation allowed",
			lines: []string{testSDKPrompt, testSDKAnswer,
				testStopSummary(`,"hookInfos":[{"command":" "}],"hookErrors":[],"preventedContinuation":false`)},
			want: "stop#0",
		},
		{
			name: "metadata lines between reply and summary",
			lines: []string{testSDKPrompt, testSDKAnswer,
				`{"type":"api-request-route","sessionId":"chat-background","timestamp":"2026-10-28T08:43:00Z"}`,
				`{"type":"atis-latch","sessionId":"chat-background"}`,
				`{"type":"last-prompt","sessionId":"chat-background","lastPrompt":"Check updates."}`,
				`{"type":"mode","sessionId":"chat-background","mode":"default"}`,
				`{"type":"permission-mode","sessionId":"chat-background","permissionMode":"default"}`,
				testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":false`)},
			want: "stop#0",
		},
		{
			name: "continuation prevented stays open",
			lines: []string{testSDKPrompt, testSDKAnswer,
				testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":true`)},
			want: "",
		},
		{
			name: "missing continuation flag stays open",
			lines: []string{testSDKPrompt, testSDKAnswer,
				testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[]`)},
			want: "",
		},
		{
			name: "unknown system line clears the waiting reply",
			lines: []string{testSDKPrompt, testSDKAnswer,
				`{"type":"system","subtype":"other","uuid":"other","sessionId":"chat-background","entrypoint":"sdk-cli"}`,
				testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":false`)},
			want: "",
		},
		{
			name: "user line clears the waiting reply",
			lines: []string{testSDKPrompt, testSDKAnswer,
				`{"type":"user","uuid":"more","sessionId":"chat-background","entrypoint":"sdk-cli","message":{"role":"user","content":"More."}}`,
				testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":false`)},
			want: "",
		},
		{
			name: "another reply replaces the waiting reply",
			lines: []string{testSDKPrompt, testSDKAnswer,
				`{"type":"assistant","uuid":"answer2","sessionId":"chat-background","entrypoint":"sdk-cli","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Again."}]}}`,
				testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":false`)},
			want: "",
		},
		{
			name: "queued input clears the waiting reply",
			lines: []string{testSDKPrompt, testSDKAnswer,
				`{"type":"attachment","uuid":"queued","sessionId":"chat-background","entrypoint":"sdk-cli","attachment":{"type":"queued_command","prompt":"More.","commandMode":"prompt","origin":{"kind":"human"}}}`,
				testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":false`)},
			want: "",
		},
		{
			name: "pending tool call blocks the summary",
			lines: []string{testSDKPrompt,
				`{"type":"assistant","uuid":"call","sessionId":"chat-background","entrypoint":"sdk-cli","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"pending","name":"Read","input":{}}]}}`,
				testSDKAnswer,
				testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":false`)},
			want: "",
		},
	} {
		items, _ := parseStopSummaryLines(tc.lines...)
		key, _ := LastTurnEndForSession(row, items)
		if key != tc.want {
			t.Errorf("%s: LastTurnEndForSession key = %q, want %q", tc.name, key, tc.want)
		}
		wantEnds := 0
		if tc.want != "" {
			wantEnds = 1
		}
		if got := countTurnDuration(items); got != wantEnds {
			t.Errorf("%s: turn_duration items = %d, want %d", tc.name, got, wantEnds)
		}
	}
}

func TestStopHookSummaryAcceptsEveryMetadataLine(t *testing.T) {
	row := claudeDoneRow()
	for _, typ := range []string{
		"ai-title", "api-request", "api-request-blob", "api-request-route", "api-request-shape", "atis-latch",
		"cost-state", "custom-title", "file-history-snapshot", "last-prompt", "mode", "permission-mode", "pr-link", "tools-used",
	} {
		items, _ := parseStopSummaryLines(testSDKPrompt, testSDKAnswer,
			fmt.Sprintf(`{"type":%q,"sessionId":"chat-background"}`, typ),
			testStopSummary(`,"hookInfos":[{"command":"personad hook"}],"hookErrors":[],"preventedContinuation":false`))
		if key, _ := LastTurnEndForSession(row, items); key != "stop#0" {
			t.Errorf("metadata line %q: key = %q, want stop#0", typ, key)
		}
	}
}

func TestStopHookSummaryMetadataDoesNotCloseTurnWithoutSummary(t *testing.T) {
	row := claudeDoneRow()
	items, meta := parseStopSummaryLines(testSDKPrompt, testSDKAnswer,
		`{"type":"api-request-route","sessionId":"chat-background"}`,
		`{"type":"last-prompt","sessionId":"chat-background","lastPrompt":"Check updates."}`)
	if key, _ := LastTurnEndForSession(row, items); key != "" {
		t.Fatalf("metadata after reply closed the turn: %q", key)
	}
	if meta.sdkReply != "answer" || meta.sdkSession != "chat-background" {
		t.Fatalf("waiting reply = %q/%q, want answer/chat-background", meta.sdkReply, meta.sdkSession)
	}
}

var rapidStopMetaTypes = []string{
	"ai-title", "api-request", "api-request-blob", "api-request-route", "api-request-shape", "atis-latch",
	"cost-state", "custom-title", "file-history-snapshot", "last-prompt", "mode", "permission-mode", "pr-link", "tools-used",
}

func rapidStopIntervening(rt *rapid.T, kind string, session string) string {
	switch kind {
	case "api-request-route":
		return `{"type":"api-request-route","sessionId":"` + session + `"}`
	case "atis-latch":
		return `{"type":"atis-latch","sessionId":"` + session + `"}`
	case "last-prompt":
		return `{"type":"last-prompt","sessionId":"` + session + `","lastPrompt":"Check updates."}`
	case "mode":
		return `{"type":"mode","sessionId":"` + session + `","mode":"default"}`
	case "unknown":
		return `{"type":"progress","uuid":"progress","sessionId":"` + session + `","entrypoint":"sdk-cli","timestamp":"2026-10-28T08:43:00Z"}`
	case "user":
		return `{"type":"user","uuid":"more","sessionId":"` + session + `","entrypoint":"sdk-cli","message":{"role":"user","content":"More."}}`
	case "assistant":
		return `{"type":"assistant","uuid":"answer2","sessionId":"` + session + `","entrypoint":"sdk-cli","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Again."}]}}`
	case "queued":
		return `{"type":"attachment","uuid":"queued","sessionId":"` + session + `","entrypoint":"sdk-cli","attachment":{"type":"queued_command","prompt":"More.","commandMode":"prompt","origin":{"kind":"human"}}}`
	case "queue-operation":
		return `{"type":"queue-operation","operation":"enqueue","sessionId":"` + session + `","content":"More."}`
	case "informational":
		return `{"type":"system","subtype":"informational","uuid":"info","sessionId":"` + session + `","entrypoint":"sdk-cli","content":"notice"}`
	case "call-started":
		return `{"type":"call-started","sessionId":"` + session + `","toolUseId":"t1","name":"Bash"}`
	case "file-history-delta":
		return `{"type":"file-history-delta","sessionId":"` + session + `","messageId":"m1"}`
	}
	return ""
}

// TestRapidTranscriptHeadlessStopSummaryTurnEnd checks that an explicit continuation-allowed stop summary closes a
// headless Claude reply, including across metadata lines and failed or absent hooks, while every conservative case
// (continuation prevented, missing flag, pending tool, another conversation record) keeps the turn open.
func TestRapidTranscriptHeadlessStopSummaryTurnEnd(t *testing.T) {
	row := claudeDoneRow()
	rapid.Check(t, func(rt *rapid.T) {
		session := "chat-background"
		if rapid.IntRange(0, 7).Draw(rt, "badSession") == 0 {
			session = ""
		}
		replyUUID := "answer"
		if rapid.IntRange(0, 7).Draw(rt, "badReplyUUID") == 0 {
			replyUUID = ""
		}
		replyEntrypoint := "sdk-cli"
		if rapid.IntRange(0, 7).Draw(rt, "badReplyEntrypoint") == 0 {
			replyEntrypoint = "cli"
		}
		stopReason := "end_turn"
		if rapid.IntRange(0, 7).Draw(rt, "badStopReason") == 0 {
			stopReason = rapid.SampledFrom([]string{"tool_use", "refusal"}).Draw(rt, "stopReasonBad")
		}
		replyText := "Ready."
		if rapid.IntRange(0, 7).Draw(rt, "badReplyText") == 0 {
			replyText = rapid.SampledFrom([]string{"No response requested.", "", "   "}).Draw(rt, "replyTextBad")
		}
		pendingTool := rapid.IntRange(0, 9).Draw(rt, "pendingTool") == 0
		metaCount := rapid.IntRange(0, 4).Draw(rt, "metaCount")
		interveningKind := "none"
		if rapid.IntRange(0, 9).Draw(rt, "interveningDraw") >= 7 {
			interveningKind = rapid.SampledFrom([]string{"unknown", "user", "assistant", "queued", "queue-operation", "informational", "call-started", "file-history-delta"}).Draw(rt, "interveningKind")
		}

		prevented := "false"
		if rapid.IntRange(0, 3).Draw(rt, "badPrevented") == 0 {
			prevented = rapid.SampledFrom([]string{"true", "absent", "null"}).Draw(rt, "preventedBad")
		}
		hookErrors := rapid.SampledFrom([]string{"absent", "empty", "failed"}).Draw(rt, "hookErrors")
		failedIndexes := rapid.SampledFrom([]string{"absent", "empty", "failed"}).Draw(rt, "failedIndexes")
		hookInfos := rapid.SampledFrom([]string{"absent", "empty", "blank", "command"}).Draw(rt, "hookInfos")
		summaryParent := "answer"
		if rapid.IntRange(0, 7).Draw(rt, "badSummaryParent") == 0 {
			summaryParent = "other"
		}
		summarySession := "same"
		if rapid.IntRange(0, 7).Draw(rt, "badSummarySession") == 0 {
			summarySession = "other"
		}
		summaryUUID := "stop"
		if rapid.IntRange(0, 7).Draw(rt, "badSummaryUUID") == 0 {
			summaryUUID = ""
		}
		summaryEntrypoint := "sdk-cli"
		if rapid.IntRange(0, 7).Draw(rt, "badSummaryEntrypoint") == 0 {
			summaryEntrypoint = "cli"
		}

		lines := []string{`{"type":"user","uuid":"prompt","sessionId":"chat-background","entrypoint":"sdk-cli","timestamp":"2026-10-28T08:42:59Z","message":{"role":"user","content":"Check updates."}}`}
		if pendingTool {
			lines = append(lines, `{"type":"assistant","uuid":"call","sessionId":"chat-background","entrypoint":"sdk-cli","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"pending","name":"Read","input":{}}]}}`)
		}
		answer := fmt.Sprintf(`{"type":"assistant","uuid":%q,"sessionId":%q,"entrypoint":%q,"timestamp":"2026-10-28T08:43:00Z","message":{"role":"assistant","stop_reason":%q,"content":[{"type":"text","text":%q}]}}`,
			replyUUID, session, replyEntrypoint, stopReason, replyText)
		lines = append(lines, answer)
		for i := range metaCount {
			typ := rapidStopMetaTypes[rapid.IntRange(0, len(rapidStopMetaTypes)-1).Draw(rt, fmt.Sprintf("metaType%d", i))]
			lines = append(lines, fmt.Sprintf(`{"type":%q,"sessionId":%q}`, typ, session))
		}
		nonMetaIntervening := false
		if interveningKind != "none" {
			nonMetaIntervening = true
			lines = append(lines, rapidStopIntervening(rt, interveningKind, session))
		}
		var fields strings.Builder
		if hookErrors == "empty" {
			fields.WriteString(`,"hookErrors":[]`)
		} else if hookErrors == "failed" {
			fields.WriteString(`,"hookErrors":["failed"]`)
		}
		if failedIndexes == "empty" {
			fields.WriteString(`,"failedHookErrorIndexes":[]`)
		} else if failedIndexes == "failed" {
			fields.WriteString(`,"failedHookErrorIndexes":[0]`)
		}
		switch hookInfos {
		case "empty":
			fields.WriteString(`,"hookInfos":[]`)
		case "blank":
			fields.WriteString(`,"hookInfos":[{"command":"   "}]`)
		case "command":
			fields.WriteString(`,"hookInfos":[{"command":"personad hook"}]`)
		}
		switch prevented {
		case "false":
			fields.WriteString(`,"preventedContinuation":false`)
		case "true":
			fields.WriteString(`,"preventedContinuation":true`)
		case "null":
			fields.WriteString(`,"preventedContinuation":null`)
		}
		parent := summaryParent
		if parent == "answer" {
			parent = replyUUID
		}
		stopSession := session
		if summarySession == "other" {
			stopSession = "other-session"
		}
		summary := fmt.Sprintf(`{"type":"system","subtype":"stop_hook_summary","uuid":%q,"parentUuid":%q,"sessionId":%q,"entrypoint":%q,"timestamp":"2026-10-28T08:43:01Z"%s}`,
			summaryUUID, parent, stopSession, summaryEntrypoint, fields.String())
		lines = append(lines, summary)

		items, _ := parseStopSummaryLines(lines...)
		key, _ := LastTurnEndForSession(row, items)
		replyValid := session != "" && replyUUID != "" && replyEntrypoint == "sdk-cli" && stopReason == "end_turn" &&
			strings.TrimSpace(replyText) != "" && !ReplyPlaceholder(replyText)
		summaryValid := prevented == "false" && summaryUUID != "" && summaryParent == "answer" &&
			summarySession == "same" && summaryEntrypoint == "sdk-cli"
		wantAccepted := replyValid && summaryValid && !pendingTool && !nonMetaIntervening
		if wantAccepted {
			if key != "stop#0" {
				rt.Fatalf("accepted case key = %q, want stop#0 (lines=%v)", key, lines)
			}
			if countTurnDuration(items) != 1 {
				rt.Fatalf("accepted case turn_duration items = %d, want 1", countTurnDuration(items))
			}
		} else {
			if key != "" {
				rt.Fatalf("rejected case key = %q, want empty (lines=%v)", key, lines)
			}
			if countTurnDuration(items) != 0 {
				rt.Fatalf("rejected case turn_duration items = %d, want 0", countTurnDuration(items))
			}
		}
	})
}

func TestStopHookSummaryTimestampDoesNotCreateZeroDuration(t *testing.T) {
	items, _ := parseStopSummaryLines(testSDKPrompt, testSDKAnswer,
		testStopSummary(`,"hookInfos":[],"hookErrors":[],"preventedContinuation":false`))
	var end *proto.Item
	for i := range items {
		if items[i].Kind == "turn_duration" {
			end = &items[i]
		}
	}
	if end == nil {
		t.Fatal("stop summary did not emit a turn end")
	}
	if end.TurnDuration != nil {
		t.Fatalf("stop summary turn end carries duration %+v, want none", end.TurnDuration)
	}
	if end.TS.IsZero() {
		t.Fatal("stop summary turn end has no timestamp")
	}
	if !end.TS.Equal(time.Date(2026, 10, 28, 8, 43, 1, 0, time.UTC)) {
		t.Fatalf("turn end timestamp = %v", end.TS)
	}
}
