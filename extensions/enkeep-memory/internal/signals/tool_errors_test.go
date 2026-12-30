package signals

import (
	"context"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestDiagnosticGroupingUsesToolAndTemplate(t *testing.T) {
	makeCalls := func(tool, diagnostic string, seq int) []call {
		return calls([]hubapi.Item{
			{Seq: seq, Kind: kToolUse, Tool: tool, Text: "{}"},
			{Seq: seq + 1, Kind: kToolResult, Err: true, Text: diagnostic},
		})
	}
	const a = "missing format at /tmp/example-a/file task_1234 session-5588 revision abcde12 line 18"
	const b = "missing format at /tmp/example-b/file task_5678 session-9911 revision 876abcd line 92"
	var cs []call
	cs = append(cs, makeCalls("reader", a, 1)...)
	cs = append(cs, makeCalls("reader", b, 3)...)
	cs = append(cs, makeCalls("writer", b, 5)...)
	cs = append(cs, makeCalls("reader", strings.ReplaceAll(b, "missing format", "unknown format"), 7)...)
	if toolErrorKey("reader", "response HTTP:403") == toolErrorKey("reader", "response HTTP:404") {
		t.Fatal("distinct response codes merged")
	}
	if toolErrorKey("reader", "at example.go:42:3 session_id=sample-blue") != toolErrorKey("reader", "at example.go:57:1 session_id=sample-red") {
		t.Fatal("source positions or session IDs split a diagnostic")
	}
	if toolErrorKey("reader", "at a.go:12") != toolErrorKey("reader", "at a.go:34:5") {
		t.Fatal("same file with different line numbers split a diagnostic")
	}
	if toolErrorKey("reader", "at a.go:12") == toolErrorKey("reader", "at b.go:34") {
		t.Fatal("distinct source files merged into the same toolErrorKey")
	}
	if got := normalizeToolErrorDiagnostic("at a.go:12"); got != "at a.go:<line>" {
		t.Fatalf("normalized file line = %q, want %q", got, "at a.go:<line>")
	}
	if got := normalizeToolErrorDiagnostic("session_id=sample-blue"); got != "session_id=<id>" {
		t.Fatalf("normalized session_id = %q, want %q", got, "session_id=<id>")
	}
	if toolErrorKey("reader", "session_id=sample-blue") == toolErrorKey("reader", "task_id=sample-blue") {
		t.Fatal("distinct identifier field names merged into the same toolErrorKey")
	}
	got := groupErrors(cs)
	if len(got) != 3 || got[0].Count != 2 || got[0].Seq != 1 || got[0].errorKey == "" || got[1].Count != 1 || got[2].Count != 1 {
		t.Fatalf("grouped diagnostics: %+v", got)
	}
}

func TestRetryAdviceRequiresTheCitedVisiblePair(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		cut                 bool
		want                bool
	}{
		{"complete", "{}", "{}", false, true},
		{"hub cut", "{}", "{}", true, false},
		{"client cut", strings.Repeat("a", 601), strings.Repeat("a", 601), false, false},
		{"different", "{}", "{ \"limit\": 2 }", false, false},
		{"folded", "[folded]", "[folded]", false, false},
		{"not shown", "", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs := calls([]hubapi.Item{
				{Seq: 1, Kind: kToolUse, Tool: "reader", Text: tc.before, Cut: tc.cut},
				{Seq: 2, Kind: kToolResult, Text: "request failed", Err: true},
				{Seq: 3, Kind: kToolUse, Tool: "reader", Text: tc.after},
				{Seq: 4, Kind: kToolResult, Text: "done"},
			})
			m := mined{Facet: "tools", Kind: "pitfall", Text: "Retry the same request unchanged.", Object: "reader", Fix: "Just retry.", Seq: 2, Quote: "request failed", unchangedRetry: shownCallEvidence(cs, groupErrors(cs))[2].verifiedRetry}
			e, _ := toEntry(&Options{Lang: "en"}, &store.State{}, &session{}, &entry.Dig{}, m, map[int]hubapi.Item{2: {Kind: kToolResult, Text: "request failed", Err: true}})
			if (e != nil) != tc.want {
				t.Fatalf("accepted = %v", e != nil)
			}
		})
	}
}

func TestMineValidatesRecoveryAgainstTheShownToolCalls(t *testing.T) {
	const reply = `{"entries":[{"facet":"tools","kind":"pitfall","object":"reader","text":"Use the previous request.","fix":"The next invocation succeeds as supplied.","seq":2,"quote":"missing format"}]}`
	h := &fakeHub{full: map[string][]hubapi.Item{"synthetic": {
		{Seq: 1, Kind: kToolUse, Tool: "reader", Text: "{}", Cut: true},
		{Seq: 2, Kind: kToolResult, Text: "missing format", Err: true},
		{Seq: 3, Kind: kToolUse, Tool: "reader", Text: "{}"},
		{Seq: 4, Kind: kToolResult, Text: "done"},
	}}}
	m := &mineModel{respond: func() (model.Response, error) { return model.Response{Text: reply}, nil }}
	o := &Options{Lang: "en", Hub: h, Model: m}
	sess := &session{Session: hubapi.Session{ID: "synthetic"}}
	run := func() minedAnswer {
		return ask(context.Background(), o, sess, hit{}, &entry.Dig{FromSeq: 1, ThruSeq: 4})
	}
	if got := run(); got.err != nil || len(got.entries) != 0 {
		t.Fatalf("unverifiable remedy: %+v", got)
	}
	h.full["synthetic"][0].Cut = false
	if got := run(); got.err != nil || len(got.entries) != 1 || !got.entries[0].unchangedRetry || got.entries[0].toolErrorKey == "" {
		t.Fatalf("complete retry pair lost: %+v", got)
	}
}

func TestGroupedErrorCannotProveHiddenRetryInput(t *testing.T) {
	all := []call{{Seq: 1, ResultSeq: 2, Tool: "reader", Input: "one", Error: true, errorKey: "a"},
		{Seq: 3, ResultSeq: 4, Tool: "reader", Input: "two", Error: true, errorKey: "a"},
		{Seq: 5, ResultSeq: 6, Tool: "reader", Input: "two"}}
	seen := shownCallEvidence(all, groupErrors(all))
	if seen[6].verifiedRetry || !seen[6].unknownRetryInputs {
		t.Fatal("omitted call proved retry")
	}
	if _, ok := seen[4]; ok {
		t.Fatal("omitted result available for citation")
	}
}
