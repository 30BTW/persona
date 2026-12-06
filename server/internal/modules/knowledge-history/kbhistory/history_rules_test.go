package kbhistory

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

// historyMessages builds a complete, valid history-only MessageRules document from the defaults: dm stays on, the
// group kind rule is set by groupOn, and the personal contexts are explicit.
func historyMessages(t *testing.T, mineCtx, mentionCtx *int, groupOn bool) *kb.MessageRules {
	t.Helper()
	mr := kb.Defaults().Messages
	mr.Rules[kb.RuleMine] = kb.MessageRule{On: true, Context: mineCtx}
	mr.Rules[kb.RuleMentions] = kb.MessageRule{On: true, IncludeAll: boolPtr(true), Context: mentionCtx}
	mr.Rules[kb.RuleDM] = kb.MessageRule{On: true}
	mr.Rules[kb.RuleGroup] = kb.MessageRule{On: groupOn}
	s := kb.Defaults()
	s.Messages = mr
	if err := s.Validate(); err != nil {
		t.Fatalf("history message fixture invalid: %v", err)
	}
	return &mr
}

func boolPtr(b bool) *bool { return &b }

func intPtr(n int) *int { return &n }

func groupChat(id string) []connectorwire.HistoryChat {
	return []connectorwire.HistoryChat{{ID: id, Name: "Group " + id, Kind: "group", Estimate: 200}}
}

// ledgerRules reads the chat's retention ledger and returns every deciding rule name recorded for its lines.
func ledgerRules(t *testing.T, ht *historyTest, chat string) map[string]bool {
	t.Helper()
	path := ht.e.Store.Path(kb.KindChat, kb.ChatID(testSource, chat), "retention.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read retention ledger: %v", err)
	}
	var led struct {
		Rule  string                       `json:"rule"`
		Lines map[string]map[string]string `json:"lines"`
	}
	if err := json.Unmarshal(raw, &led); err != nil {
		t.Fatalf("parse retention ledger: %v", err)
	}
	out := map[string]bool{led.Rule: true}
	for _, day := range led.Lines {
		for _, rule := range day {
			for _, name := range strings.Split(rule, "+") {
				out[name] = true
			}
		}
	}
	return out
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
		convs: map[string][]kb.SourceMessage{"g": msgs},
	}
	ht := newHistoryTest(t, src)
	ht.selection(func(s *kb.Selection) {
		// Daily rules: every active group is archived whole (the production shape the user wants to keep).
		r := s.Messages.Rules[kb.RuleGroup]
		r.On = true
		s.Messages.Rules[kb.RuleGroup] = r
		// History-only rules: groups personal, small explicit windows.
		s.History[testSource] = kb.HistorySelection{Messages: historyMessages(t, intPtr(3), intPtr(4), false)}
	})
	ht.plan(true, nil)
	ht.run()

	want := append(span(47, 53), span(146, 154)...) // mine ±3 around 50; mention ±4 around 150
	if got := ht.kept("g"); !slices.Equal(got, want) {
		t.Fatalf("archived positions %v, want exactly %v", got, want)
	}
	rules := ledgerRules(t, ht, "g")
	if !rules[kb.RuleMine] || !rules[kb.RuleMentions] {
		t.Fatalf("window lines must be ledgered under mine/mentions rules, got %v", rules)
	}
	// The stored daily document is untouched: its group rule stays on.
	if got := ht.sel.Load().Messages.Rules[kb.RuleGroup].On; !got {
		t.Fatal("the daily group rule was mutated by the history configuration")
	}
	if ht.state("g").Mode != kb.HistoryAnchor {
		t.Fatalf("personal history chat mode = %q, want anchor", ht.state("g").Mode)
	}
}

// The positional (search-anchors) path applies the mentions rule's own context span to mention-only anchors: a
// mention at 200 with ±8 keeps [192,208], alongside the owner window [550,650] around the owner at 600 (±50).
func TestHistoryIndependentRulesPositionalMentionWindow(t *testing.T) {
	const n = 700
	step := 10 * time.Minute
	start := recentStart(n, step)
	msgs := historyConv("g", n, start, step, 600)
	src := positionalSource("g", msgs, 600)
	m := msgs[200]
	src.anchors[m.At.Year()] = append(src.anchors[m.At.Year()], connectorwire.HistoryAnchor{
		Chat: "g", Position: m.Position, At: m.At, Mention: true,
	})
	ht := newHistoryTest(t, src)
	ht.selection(func(s *kb.Selection) {
		s.History[testSource] = kb.HistorySelection{Messages: historyMessages(t, intPtr(50), intPtr(8), false)}
	})
	ht.plan(true, nil)
	ht.run()

	want := append(span(192, 208), span(550, 650)...)
	if got := ht.kept("g"); !slices.Equal(got, want) {
		t.Fatalf("positional archived positions %v, want %v", got, want)
	}
	rules := ledgerRules(t, ht, "g")
	if !rules[kb.RuleMentions] {
		t.Fatalf("mention window must be ledgered under the mentions rule, got %v", rules)
	}
	if st := ht.state("g"); st.State != kb.HistoryDone {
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
		convs: map[string][]kb.SourceMessage{"g": msgs},
	}
	ht := newHistoryTest(t, src)
	ht.selection(func(s *kb.Selection) {
		s.History[testSource] = kb.HistorySelection{Messages: historyMessages(t, intPtr(50), intPtr(0), false)}
	})
	ht.plan(true, nil)

	// The owner widens the mention context to ±5 while the plan stays approved.
	ht.selection(func(s *kb.Selection) {
		s.History[testSource] = kb.HistorySelection{Messages: historyMessages(t, intPtr(50), intPtr(5), false)}
	})
	ht.run()
	p, _, _ := LoadPlan(ht.data, testSource)
	if p == nil || p.ApprovedAt != nil {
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
func TestHistoryPlanBackDaysPreservesMessages(t *testing.T) {
	src := &fakeHistory{
		chats: groupChat("g"),
		convs: map[string][]kb.SourceMessage{"g": historyConv("g", 40, recentStart(40, time.Hour), time.Hour, 10)},
	}
	ht := newHistoryTest(t, src)
	ht.selection(func(s *kb.Selection) {
		s.History[testSource] = kb.HistorySelection{Messages: historyMessages(t, intPtr(11), intPtr(7), false)}
	})
	ht.plan(true, nil)

	tools := NewTools(Host{
		Lang:   func(context.Context) i18n.Lang { return i18n.Lang("en") },
		Engine: func(context.Context) (*kb.Engine, error) { return ht.e, nil },
		Settings: func(context.Context) *assistantwire.KBSettings {
			return &assistantwire.KBSettings{History: ht.cfg}
		},
		UpdateSelection: func(_ context.Context, f func(*kb.Selection) (bool, error)) (*kb.Selection, error) {
			next := ht.sel.Load().Clone()
			ok, err := f(&next)
			if err != nil {
				return nil, err
			}
			if ok {
				if err := next.Validate(); err != nil {
					return nil, err
				}
				ht.sel.Store(&next)
			}
			return &next, nil
		},
		Logf: func(string, ...any) {},
	})

	out, err := tools.Call(context.Background(), "kb_history_plan", []byte(`{"source":"chat","back_days":7}`))
	if err != nil {
		t.Fatalf("kb_history_plan back_days call: %v", err)
	}
	if strings.TrimSpace(out) == "" {
		t.Fatal("empty tool output")
	}
	h := ht.sel.Load().History[testSource]
	if h.Messages == nil {
		t.Fatal("the history Messages rules were wiped by the back_days update")
	}
	if got := h.Messages.Rules[kb.RuleMentions].Context; got == nil || *got != 7 {
		t.Fatalf("mention context not preserved: %+v", h.Messages.Rules[kb.RuleMentions])
	}
	if got := h.Messages.Rules[kb.RuleMine].Context; got == nil || *got != 11 {
		t.Fatalf("mine context not preserved: %+v", h.Messages.Rules[kb.RuleMine])
	}
	if h.BackDays == nil || *h.BackDays != 7 {
		t.Fatalf("back_days = %+v, want 7", h.BackDays)
	}

	// A null back_days clears the horizon but still keeps the Messages.
	if _, err := tools.Call(context.Background(), "kb_history_plan", []byte(`{"source":"chat","back_days":null}`)); err != nil {
		t.Fatalf("kb_history_plan back_days null call: %v", err)
	}
	h = ht.sel.Load().History[testSource]
	if h.Messages == nil || h.Messages.Rules[kb.RuleMentions].Context == nil || *h.Messages.Rules[kb.RuleMentions].Context != 7 {
		t.Fatalf("Messages lost after clearing back_days: %+v", h.Messages)
	}
	if h.BackDays != nil {
		t.Fatalf("back_days should be nil after null, got %d", *h.BackDays)
	}
}
