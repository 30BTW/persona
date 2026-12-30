package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// historyMessages builds a complete, valid history-only MessageRules document from the defaults: dm stays on, the
// group kind rule is set by groupOn, and the personal contexts are explicit.
func historyMessages(t *testing.T, mineCtx, mentionCtx *int, groupOn bool) *testMessageRules {
	t.Helper()
	mr := testDefaults().Messages
	mr.Rules["mine"] = testMessageRule{On: true, Context: mineCtx}
	mr.Rules["mentions"] = testMessageRule{On: true, IncludeAll: boolPtr(true), Context: mentionCtx}
	mr.Rules["dm"] = testMessageRule{On: true}
	mr.Rules["group"] = testMessageRule{On: groupOn}
	return &mr
}

func boolPtr(b bool) *bool { return &b }

func intPtr(n int) *int { return &n }

func groupChat(id string) []history.HistoryChat {
	return []history.HistoryChat{{ID: id, Name: "Group " + id, Kind: "group", Estimate: 200}}
}

// windowRules reports the anchor classes the driver handed to the writer.
func windowRules(t *testing.T, ht *historyTest, chat string) map[string]bool {
	t.Helper()
	rules := map[string]bool{}
	for name := range windowCounts(t, ht, chat) {
		rules[name] = true
	}
	return rules
}

// The core scenario: daily collection keeps the whole group (the top-level group rule is on), but the source's
// independent history rules read the group only around the owner's messages (±3) and mention anchors (±4). The
// backward-scan path must fetch exactly those windows and WriteHistory must judge them with the history view, so
// plain group messages outside the windows are neither stored nor attributed to the daily group rule.
func TestHistoryIndependentRulesBackwardMentionWindows(t *testing.T) {
	const n = 200
	msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, 50)
	msgs[150].Mentioned = true
	src := &fakeHistory{
		chats: groupChat("g"),
		convs: map[string][]history.SourceMessage{"g": msgs},
	}
	ht := newHistoryTest(t, src)
	ht.selection(func(s *testSelection) {
		// Daily rules: every active group is archived whole (the usual archived shape).
		r := s.Messages.Rules["group"]
		r.On = true
		s.Messages.Rules["group"] = r
		// History-only rules: groups personal, small explicit windows.
		s.History[testSource] = testHistorySelection{Messages: historyMessages(t, intPtr(3), intPtr(4), false)}
	})
	ht.plan(true, nil)
	ht.run()

	want := append(span(47, 53), span(146, 154)...) // mine ±3 around 50; mention ±4 around 150
	if got := ht.kept("g"); !slices.Equal(got, want) {
		t.Fatalf("archived positions %v, want exactly %v", got, want)
	}
	rules := windowRules(t, ht, "g")
	if !rules["mine"] || !rules["mentions"] {
		t.Fatalf("window lines must be submitted under mine/mentions rules, got %v", rules)
	}
	// The stored daily document is untouched: its group rule stays on.
	if got := ht.sel.Load().Messages.Rules["group"].On; !got {
		t.Fatal("the daily group rule was mutated by the history configuration")
	}
	if ht.state("g").Mode != history.HistoryAnchorMode {
		t.Fatalf("personal history chat mode = %q, want anchor", ht.state("g").Mode)
	}
}

// The positional (search-anchors) path applies the mentions rule's own context span to mention-only anchors: a
// mention at 200 with ±8 keeps [192,208], alongside the owner window [550,650] around the owner at 600 (±50).
func TestHistoryIndependentRulesPositionalMentionWindow(t *testing.T) {
	t.Parallel()
	const n = 700
	step := 10 * time.Minute
	start := recentStart(n, step)
	msgs := historyConv("g", n, start, step, 600)
	src := positionalSource("g", msgs, 600)
	m := msgs[200]
	src.anchors[m.At.Year()] = append(src.anchors[m.At.Year()], history.HistoryAnchor{
		Chat: "g", Position: m.Position, At: m.At, Mention: true,
	})
	ht := newHistoryTest(t, src)
	ht.selection(func(s *testSelection) {
		s.History[testSource] = testHistorySelection{Messages: historyMessages(t, intPtr(50), intPtr(8), false)}
	})
	ht.plan(true, nil)
	ht.run()

	want := append(span(192, 208), span(550, 650)...)
	if got := ht.kept("g"); !slices.Equal(got, want) {
		t.Fatalf("positional archived positions %v, want %v", got, want)
	}
	rules := windowRules(t, ht, "g")
	if !rules["mentions"] {
		t.Fatalf("mention window must be submitted under the mentions rule, got %v", rules)
	}
	if st := ht.state("g"); st.State != history.HistoryDone {
		t.Fatalf("chat not done: %+v", st)
	}
}

// Growing the mention context under an approved plan widens the consent fingerprint: the driver revokes the approval
// before any further page call and notifies; re-approving imports the new ±5 mention window.
func TestHistoryMentionContextWideningRevokesAndReapproves(t *testing.T) {
	const n = 200
	msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour)
	msgs[100].Mentioned = true
	src := &fakeHistory{
		chats: groupChat("g"),
		convs: map[string][]history.SourceMessage{"g": msgs},
	}
	ht := newHistoryTest(t, src)
	ht.selection(func(s *testSelection) {
		s.History[testSource] = testHistorySelection{Messages: historyMessages(t, intPtr(50), intPtr(0), false)}
	})
	ht.plan(true, nil)

	// The owner widens the mention context to ±5 while the plan stays approved.
	ht.selection(func(s *testSelection) {
		s.History[testSource] = testHistorySelection{Messages: historyMessages(t, intPtr(50), intPtr(5), false)}
	})
	ht.run()
	p, _, _ := ht.e.LoadPlan(testSource)
	if p == nil || p.ApprovedAt() != nil {
		t.Fatalf("expected the approval revoked after mention-context widening: %+v", p)
	}
	if src.count("page") != 0 {
		t.Fatalf("a page was read after the selection widened: %d calls %v", src.count("page"), src.calls)
	}
	if len(ht.notices) != 1 || !strings.Contains(ht.notices[0], "plan_changed") {
		t.Fatalf("expected one plan_changed notice, got %v", ht.notices)
	}

	// Re-approve with the widened rules and run: only the ±5 mention window is archived.
	ht.plan(true, nil)
	ht.run()
	if got := ht.kept("g"); !slices.Equal(got, span(95, 105)) {
		t.Fatalf("after re-approval kept %v, want [95..105]", got)
	}
}

// Changing back_days through kb_history_plan must preserve the source's independent Messages rules instead of
// replacing the whole HistorySelection.
