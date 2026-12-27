package agysubagent

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestExtractCortexStepTypePrefixNormalization(t *testing.T) {
	parent := "11111111-1111-4111-8111-111111111111"
	sub1 := "22222222-2222-4222-8222-222222222222"
	subStrayUser := "33333333-3333-4333-8333-333333333333"
	subStrayErr := "44444444-4444-4444-8444-444444444444"
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	idx := func(n int) *int { return &n }

	steps := []Step{
		{
			seq: 1, index: idx(0), typ: "CORTEX_STEP_TYPE_PLANNER_RESPONSE", createdAt: now.Add(-5 * time.Minute).Format(time.RFC3339), key: "1",
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Prefixed Researcher","TypeName":"research"}`))},
		},
		{
			seq: 2, index: idx(1), typ: "CORTEX_STEP_TYPE_GENERIC", status: "CORTEX_STEP_STATUS_DONE", createdAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
			content: `{"conversationId":"` + sub1 + `"}`,
		},
		// Unpaired invoke_subagent followed by CORTEX_STEP_TYPE_USER_INPUT must reset slots.
		{
			seq: 3, index: idx(2), typ: " cortex_step_type_planner_response ", createdAt: now.Add(-4 * time.Minute).Format(time.RFC3339), key: "3",
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Reset By User","TypeName":"self"}`))},
		},
		{
			seq: 4, index: idx(3), typ: "CORTEX_STEP_TYPE_USER_INPUT", createdAt: now.Add(-4 * time.Minute).Format(time.RFC3339),
		},
		{
			seq: 5, index: idx(4), typ: "CORTEX_STEP_TYPE_GENERIC", status: "CORTEX_STEP_STATUS_DONE", createdAt: now.Add(-4 * time.Minute).Format(time.RFC3339),
			content: `{"conversationId":"` + subStrayUser + `"}`,
		},
		// Unpaired invoke_subagent followed by CORTEX_STEP_TYPE_ERROR_MESSAGE must reset slots.
		{
			seq: 6, index: idx(5), typ: "CORTEX_STEP_TYPE_PLANNER_RESPONSE", createdAt: now.Add(-3 * time.Minute).Format(time.RFC3339), key: "6",
			toolCalls: []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Reset By Error","TypeName":"self"}`))},
		},
		{
			seq: 7, index: idx(6), typ: "CORTEX_STEP_TYPE_ERROR_MESSAGE", createdAt: now.Add(-3 * time.Minute).Format(time.RFC3339),
		},
		{
			seq: 8, index: idx(7), typ: "CORTEX_STEP_TYPE_GENERIC", status: "CORTEX_STEP_STATUS_DONE", createdAt: now.Add(-3 * time.Minute).Format(time.RFC3339),
			content: `{"conversationId":"` + subStrayErr + `"}`,
		},
		{
			seq: 9, index: idx(8), typ: "CORTEX_STEP_TYPE_SYSTEM_MESSAGE", createdAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
			content: "<SYSTEM_MESSAGE>\nSubagent " + sub1 + " has gone idle. This was the subagent's most recent response:\nCompleted prefixed trace.\n</SYSTEM_MESSAGE>",
		},
	}

	res := Extract(parent, steps, nil, now)
	if !res.HasInvoke() {
		t.Fatal("HasInvoke() = false, want true for CORTEX_STEP_TYPE_PLANNER_RESPONSE")
	}
	if !res.Children()[sub1] {
		t.Fatalf("missing child %s in %v", sub1, res.Children())
	}
	if res.Children()[subStrayUser] {
		t.Fatalf("CORTEX_STEP_TYPE_USER_INPUT failed to reset pending slots; unexpectedly paired %s", subStrayUser)
	}
	if res.Children()[subStrayErr] {
		t.Fatalf("CORTEX_STEP_TYPE_ERROR_MESSAGE failed to reset pending slots; unexpectedly paired %s", subStrayErr)
	}
	subs := res.Subagents()
	if len(subs) != 1 || subs[0].ID != sub1 {
		t.Fatalf("Subagents() = %+v, want single %s", subs, sub1)
	}
	if subs[0].Description != "Prefixed Researcher" || subs[0].Type != "research" || subs[0].ToolUseID != "call_1_0" {
		t.Fatalf("unexpected subagent metadata: %+v", subs[0])
	}
	if subs[0].Running || subs[0].LastText != "Completed prefixed trace." {
		t.Fatalf("unexpected idle transition: %+v", subs[0])
	}
}

func TestExtractIdlePreviewCaseFoldUTF8(t *testing.T) {
	cases := []struct {
		name string
		tail string
		want string
	}{
		{
			name: "expanding_latin_A_stroke_at_end_no_panic",
			tail: "Ⱥ Most recent response:",
			want: "",
		},
		{
			name: "expanding_latin_A_stroke_preserves_response",
			tail: "ȺȺ Most recent response:\nExpanded intact",
			want: "Expanded intact",
		},
		{
			name: "shrinking_dotted_I_at_end",
			tail: "İ Most recent response:",
			want: "",
		},
		{
			name: "shrinking_dotted_I_preserves_response",
			tail: "İİ Most recent response:\nFixed preview",
			want: "Fixed preview",
		},
		{
			name: "shrinking_kelvin_preserves_response",
			tail: "KK Most recent response:\nKelvin intact",
			want: "Kelvin intact",
		},
		{
			name: "mixed_case_marker_after_turkish_prefix",
			tail: "İstanbul status — MOST RECENT RESPONSE:\nAll green\n</SYSTEM_MESSAGE>",
			want: "All green",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractIdlePreview(tc.tail); got != tc.want {
				t.Fatalf("extractIdlePreview(%q) = %q, want %q", tc.tail, got, tc.want)
			}
		})
	}

	parent := "11111111-1111-4111-8111-111111111111"
	sub := "22222222-2222-4222-8222-222222222222"
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	steps := []Step{
		{
			seq: 1, typ: "SYSTEM_MESSAGE", createdAt: now.Add(-time.Minute).Format(time.RFC3339),
			content: "<SYSTEM_MESSAGE>\nSubagent " + sub + " has gone idle. Note İİ. This was the subagent's most recent response:\nFinished audit.\n</SYSTEM_MESSAGE>",
		},
	}
	res := Extract(parent, steps, nil, now)
	if len(res.Subagents()) != 1 || res.Subagents()[0].LastText != "Finished audit." {
		t.Fatalf("Subagents() = %+v, want LastText=%q", res.Subagents(), "Finished audit.")
	}
}

func TestExternalReaderRejectsNegativeIndexSymlinksAndOversizedFiles(t *testing.T) {
	dir := t.TempDir()
	stepsDir := filepath.Join(dir, ".system_generated", "steps")
	if err := os.MkdirAll(filepath.Join(stepsDir, "2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stepsDir, "3"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stepsDir, "4"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Canary file that negative stepIdx would read if itoa(-1) returned "".
	if err := os.WriteFile(filepath.Join(stepsDir, "output.txt"), []byte("NEGATIVE_CANARY"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stepsDir, "2", "output.txt"), []byte("ok-step-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("SYMLINK_SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkSupported := os.Symlink(filepath.Join("..", "..", "..", "secret.txt"), filepath.Join(stepsDir, "3", "output.txt")) == nil

	const maxExpected = 4 << 20
	oversized := bytes.Repeat([]byte("a"), maxExpected+4096)
	if err := os.WriteFile(filepath.Join(stepsDir, "4", "output.txt"), oversized, 0o600); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	reader := ExternalReader(root)
	if got := reader(-1); got != "" {
		t.Fatalf("ExternalReader(-1) = %q, want empty string", got)
	}
	if got := reader(-42); got != "" {
		t.Fatalf("ExternalReader(-42) = %q, want empty string", got)
	}
	if got := reader(2); got != "ok-step-2" {
		t.Fatalf("ExternalReader(2) = %q, want %q", got, "ok-step-2")
	}
	if symlinkSupported {
		if got := reader(3); got != "" {
			t.Fatalf("ExternalReader(3) followed symlink and returned %q, want empty string", got)
		}
	}
	if got := reader(4); len(got) > maxExpected {
		t.Fatalf("ExternalReader(4) read %d bytes, want <= %d", len(got), maxExpected)
	} else if len(got) != maxExpected {
		t.Fatalf("ExternalReader(4) read %d bytes, want bounded prefix %d", len(got), maxExpected)
	}
}

func TestRapidExtractIdlePreviewAndStepTypeParity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Property 1: extractIdlePreview handles arbitrary UTF-8 (including case-fold length changers) safely.
		alphabet := []string{"a", "Z", "Ⱥ", "Ⱦ", "İ", "K", "ß", "中", "🚀", " ", "\n", "Most", "most", "RECENT", "response:"}
		nParts := rapid.IntRange(0, 12).Draw(rt, "nParts")
		var b strings.Builder
		for range nParts {
			b.WriteString(rapid.SampledFrom(alphabet).Draw(rt, "tok"))
		}
		if rapid.Bool().Draw(rt, "withMarker") {
			markerVariants := []string{"most recent response:", "Most Recent Response:", "MOST RECENT RESPONSE:"}
			b.WriteString(rapid.SampledFrom(markerVariants).Draw(rt, "marker"))
			if rapid.Bool().Draw(rt, "withAfter") {
				b.WriteString("\n")
				b.WriteString(rapid.StringN(0, 200, -1).Draw(rt, "after"))
			}
		}
		got := extractIdlePreview(b.String())
		if !utf8.ValidString(got) {
			rt.Fatalf("extractIdlePreview returned invalid UTF-8: %q", got)
		}
		if utf8.RuneCountInString(got) > lastTextMaxRunes {
			rt.Fatalf("extractIdlePreview exceeded %d runes: %d", lastTextMaxRunes, utf8.RuneCountInString(got))
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		// Property 2: prefixing all step types with CORTEX_STEP_TYPE_ yields identical Extract() output.
		parent := "11111111-1111-4111-8111-111111111111"
		uuids := []string{
			"22222222-2222-4222-8222-222222222222",
			"33333333-3333-4333-8333-333333333333",
			"44444444-4444-4444-8444-444444444444",
		}
		now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
		nSteps := rapid.IntRange(1, 10).Draw(rt, "nSteps")
		bare := make([]Step, 0, nSteps)
		prefixed := make([]Step, 0, nSteps)
		types := []string{"PLANNER_RESPONSE", "GENERIC", "USER_INPUT", "ERROR_MESSAGE", "SYSTEM_MESSAGE"}

		for i := range nSteps {
			typ := rapid.SampledFrom(types).Draw(rt, "typ")
			stepIdx := i
			ts := now.Add(-time.Duration(nSteps-i) * time.Minute).Format(time.RFC3339)
			s := Step{seq: i + 1, index: &stepIdx, typ: typ, status: "DONE", createdAt: ts, key: "k"}
			sub := rapid.SampledFrom(uuids).Draw(rt, "sub")
			switch typ {
			case "PLANNER_RESPONSE":
				s.toolCalls = []*ToolCall{NewToolCall("invoke_subagent", json.RawMessage(`{"Role":"Worker","TypeName":"research"}`))}
			case "GENERIC":
				s.content = `{"conversationId":"` + sub + `"}`
			case "SYSTEM_MESSAGE":
				s.content = "<SYSTEM_MESSAGE>\nSubagent " + sub + " has gone idle. Most recent response:\nDone.\n</SYSTEM_MESSAGE>"
			}
			bare = append(bare, s)
			p := s
			p.typ = "CORTEX_STEP_TYPE_" + typ
			if rapid.Bool().Draw(rt, "lowerWrap") {
				p.typ = " " + strings.ToLower(p.typ) + " "
			}
			prefixed = append(prefixed, p)
		}

		want := Extract(parent, bare, nil, now)
		got := Extract(parent, prefixed, nil, now)
		if want.HasInvoke() != got.HasInvoke() || !reflect.DeepEqual(want.Children(), got.Children()) || !reflect.DeepEqual(want.Subagents(), got.Subagents()) {
			rt.Fatalf("prefixed Extract mismatch:\nbare=%+v\nprefixed=%+v", want, got)
		}
	})
}
