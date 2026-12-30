package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type r4ListItem struct {
	CorrectionID     string         `json:"correction_id"`
	RuleID           string         `json:"rule_id"`
	Revision         uint64         `json:"revision"`
	Suggestion       map[string]any `json:"suggestion"`
	SuggestionReason string         `json:"suggestion_reason"`
}

func r4List(t *testing.T, a *app) map[string]r4ListItem {
	t.Helper()
	raw, _ := json.Marshal(correctionListArgs{State: "pending", Limit: 100})
	text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Items []r4ListItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	byID := map[string]r4ListItem{}
	for _, item := range out.Items {
		byID[item.CorrectionID] = item
	}
	return byID
}

func TestMergeSuggestionMatchesDispositionWriteForSixRuleStates(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     ledger.RuleStatus
		userEdited bool
		wantMerge  bool
		reason     string
	}{
		{"proposed", ledger.StatusProposed, false, false, "must be active or hard before merge"},
		{"active", ledger.StatusActive, false, true, ""},
		{"hard", ledger.StatusHard, false, true, ""},
		{"routed-demoted", ledger.StatusDemoted, false, false, "must be active or hard before merge"},
		{"retired", ledger.StatusRetired, false, false, "not processed"},
		{"user-edited", ledger.StatusProposed, true, false, "personally edited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := dispRule("rule-"+tc.name, tc.status)
			rule.UserEdited = tc.userEdited
			e := dispEntry("entry-"+tc.name, "2026-12-29")
			e.LedgerRef = rule.ID
			a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, rule)
			item := r4List(t, a)[e.ID]
			if !tc.wantMerge {
				if item.Suggestion != nil || !strings.Contains(item.SuggestionReason, tc.reason) {
					t.Fatalf("suggestion=%#v reason=%q, want nil and reason containing %q", item.Suggestion, item.SuggestionReason, tc.reason)
				}
				return
			}
			sug := item.Suggestion
			if sug["action"] != "merge" || sug["rule_id"] != rule.ID {
				t.Fatalf("suggestion=%#v, want merge into %s", sug, rule.ID)
			}
			_, err := callDecide(a, dispositionDecision{
				Action: "merge", KeepID: sug["rule_id"].(string), CorrectionIDs: []string{e.ID},
				ExpectedRevisions: map[string]uint64{rule.ID: item.Revision},
			})
			if err != nil {
				t.Fatalf("list suggestion was rejected by decide: %v", err)
			}
		})
	}

	for _, action := range []string{"harden", "catalog"} {
		t.Run("unlinked-new-"+action, func(t *testing.T) {
			e := dispEntry("entry-unlinked-new-"+action, "2026-12-29")
			e.MapSuggestion = &entry.LedgerMapSuggestion{Action: "new", Day: "2026-12-29"}
			a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
			item := r4List(t, a)[e.ID]
			if item.Suggestion == nil || item.Suggestion["action"] != "new" || item.Suggestion["rule_id"] != nil {
				t.Fatalf("suggestion=%#v, want new without rule_id", item.Suggestion)
			}
			if _, err := callDecide(a, dispositionDecision{
				Action: action, CorrectionIDs: []string{e.ID}, Text: "Synthetic new requirement",
			}); err != nil {
				t.Fatalf("unlinked new suggestion rejected by %s: %v", action, err)
			}
		})
	}
}

func TestFreshNewSuggestionForRetiredLinkedRuleIsNotExecutable(t *testing.T) {
	rule := dispRule("rule-retired-new", ledger.StatusRetired)
	e := dispEntry("entry-retired-new", "2026-12-29")
	e.LedgerRef = rule.ID
	e.MapSuggestion = &entry.LedgerMapSuggestion{Action: "new", Day: "2026-12-29"}
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, rule)
	item := r4List(t, a)[e.ID]
	if item.Suggestion != nil || !strings.Contains(item.SuggestionReason, "already belongs to rule") {
		t.Fatalf("suggestion=%#v reason=%q, want no suggestion with linked-rule reason", item.Suggestion, item.SuggestionReason)
	}
}

func TestUndoRejectsNonDispositionRetirementOperation(t *testing.T) {
	rule := dispRule("rule-page-retire", ledger.StatusActive)
	a, _ := newDispositionApp(t, nil, rule)
	h := a.ledgerHolder()
	var opID string
	if err := h.Update(func(ls *ledger.State) (bool, error) {
		op, ok := ls.RetireRuleOperation(rule.ID, "ledger_retire", "2026-12-29", "synthetic page retirement")
		if !ok {
			return false, nil
		}
		opID = op.ID
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if opID == "" {
		t.Fatal("missing retirement operation id")
	}
	before := h.Snapshot().Clone()
	if err := callUndo(a, opID); err == nil || !strings.Contains(err.Error(), "disposition operation not found") {
		t.Fatalf("undo non-disposition op error=%v, want not found", err)
	}
	after := h.Snapshot()
	if len(after.RetirementOps) != len(before.RetirementOps) || after.Rules[rule.ID].Status != ledger.StatusRetired {
		t.Fatal("rejected undo changed the ledger")
	}
}

func TestPriorDiscardOrRouteSuppressesOldRuleUntilFreshMapResult(t *testing.T) {
	for _, action := range []string{"discard", "route"} {
		for _, fresh := range []bool{false, true} {
			name := action + "-old"
			if fresh {
				name = action + "-fresh-map"
			}
			t.Run(name, func(t *testing.T) {
				rule := dispRule("rule-"+name, ledger.StatusActive)
				if fresh {
					rule.Status = ledger.StatusProposed
				}
				e := dispEntry("entry-"+name, "2026-12-29")
				e.LedgerRef = rule.ID
				e.Verdicts = []entry.Verdict{{Disposition: &entry.DispositionRecord{
					Action: action, PendingDay: "2026-12-28", At: "2026-12-28T10:00:00Z",
				}}}
				if fresh {
					e.MapSuggestion = &entry.LedgerMapSuggestion{Action: "new", Day: "2026-12-29"}
				}
				a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, rule)
				item := r4List(t, a)[e.ID]
				if fresh {
					if item.Suggestion == nil || item.Suggestion["action"] != "new" || item.Suggestion["rule_id"] != rule.ID {
						t.Fatalf("fresh new candidate suggestion=%#v reason=%q", item.Suggestion, item.SuggestionReason)
					}
					return
				}
				if item.Suggestion != nil || !strings.Contains(item.SuggestionReason, action) || !strings.Contains(item.SuggestionReason, "mentioned again later") {
					t.Fatalf("old %s suggestion=%#v reason=%q", action, item.Suggestion, item.SuggestionReason)
				}
			})
		}
	}
}

func TestRuleForCorrectionResolvesAliasesAndLowestStableID(t *testing.T) {
	t.Run("merged-alias-to-current-rule", func(t *testing.T) {
		drop := dispRule("rule-a-drop", ledger.StatusRetired)
		drop.MergedInto = "rule-z-keep"
		keep := dispRule("rule-z-keep", ledger.StatusActive)
		e := dispEntry("entry-alias", "2026-12-29")
		drop.EvidenceIDs = []string{e.ID}
		keep.EvidenceIDs = []string{e.ID}
		a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, drop, keep)
		for i := 0; i < 10; i++ {
			item := r4List(t, a)[e.ID]
			if item.RuleID != keep.ID || item.Suggestion["rule_id"] != keep.ID {
				t.Fatalf("iteration %d: rule=%q suggestion=%#v, want %s", i, item.RuleID, item.Suggestion, keep.ID)
			}
		}
	})
	for _, tc := range []struct {
		name, linked, want string
	}{
		{"explicit-ledger-ref-wins", "rule-b-second", "rule-b-second"},
		{"lowest-without-ledger-ref", "", "rule-a-first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := dispRule("rule-a-first", ledger.StatusActive)
			second := dispRule("rule-b-second", ledger.StatusActive)
			e := dispEntry("entry-lowest", "2026-12-29")
			e.LedgerRef = tc.linked
			first.EvidenceIDs = []string{e.ID}
			second.EvidenceIDs = []string{e.ID}
			a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, second, first)
			item := r4List(t, a)[e.ID]
			if item.RuleID != tc.want || item.Suggestion["rule_id"] != tc.want {
				t.Fatalf("rule=%q suggestion=%#v, want %s", item.RuleID, item.Suggestion, tc.want)
			}
		})
	}
}

func newPersistedR4App(t *testing.T, rules ...*ledger.LedgerRule) (*app, *store.Store, *entry.Entry) {
	t.Helper()
	day := "2026-12-28"
	e := dispEntry("entry-persisted", day)
	e.Grain = entry.Action
	e.ID = curate.EntryID(e.Facet, e.Grain, e.Text, e.Person)
	if len(rules) > 0 {
		e.LedgerRef = rules[0].ID
	}
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, rules...)
	return a, st, e
}

func appendR4FastEvent(t *testing.T, st *store.Store, e *entry.Entry, day string) {
	t.Helper()
	if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind: store.LiveDeltaFastObserve, At: day + "T12:00:00Z", Day: day,
		RunID: "r4-reoccurrence", Entry: e.Clone(), FastHot: true,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPersistedEntryWithUndrainedReoccurrenceWaitsThenUsesNewDay(t *testing.T) {
	a, st, e := newPersistedR4App(t)
	appendR4FastEvent(t, st, e, "2026-12-29")
	if _, err := callDecide(a, dispositionDecision{
		Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "synthetic retry",
	}); err == nil || !strings.Contains(err.Error(), "not persisted yet") {
		t.Fatalf("decide before drain error=%v, want retry-later", err)
	}
	drained, err := a.c.TryDrainLiveDelta()
	if err != nil || !drained {
		t.Fatalf("drain=%t err=%v", drained, err)
	}
	if got := entry.FastHotDay(st.S.Entries[e.ID]); got != "2026-12-29" {
		t.Fatalf("after drain fast_hot=%q", got)
	}
	if _, err := callDecide(a, dispositionDecision{
		Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "synthetic after drain",
	}); err != nil {
		t.Fatalf("decide after drain: %v", err)
	}
	got := st.S.Entries[e.ID]
	if d := got.LatestDisposition(); d == nil || d.PendingDay != "2026-12-29" {
		t.Fatalf("disposition=%+v, want pending day 2026-12-29", d)
	}
	if hot := entry.FastHotDay(got); hot != "" {
		t.Fatalf("decision left fast_hot=%q", hot)
	}
}

func TestUndrainedMarkWrongOrRestoreBlocksDecision(t *testing.T) {
	for _, kind := range []store.LiveDeltaKind{store.LiveDeltaMarkWrong, store.LiveDeltaRestore} {
		t.Run(string(kind), func(t *testing.T) {
			a, st, e := newPersistedR4App(t)
			if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
				Kind: kind, At: "2026-12-29T12:00:00Z", TargetIDs: []string{e.ID},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := callDecide(a, dispositionDecision{
				Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "synthetic conflict",
			}); err == nil || !strings.Contains(err.Error(), "not persisted yet") {
				t.Fatalf("decide error=%v, want retry-later", err)
			}
		})
	}
}

func TestUnrelatedLiveDeltaDoesNotBlockOrReplaceReadCache(t *testing.T) {
	rule := dispRule("rule-cache", ledger.StatusActive)
	a, st, e := newPersistedR4App(t, rule)
	if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind: store.LiveDeltaMarkWrong, At: "2026-12-29T12:00:00Z", TargetIDs: []string{"i-unrelated"},
	}); err != nil {
		t.Fatal(err)
	}
	base := a.c.Live.Snapshot().State
	cached, _, _ := a.c.EffectiveState(base)
	rev := uint64(999)
	if _, err := callDecide(a, dispositionDecision{
		Action: "harden", RuleID: rule.ID, CorrectionIDs: []string{e.ID}, ExpectedRevision: &rev,
	}); err == nil || !strings.Contains(err.Error(), "revision") {
		t.Fatalf("stale revision error=%v", err)
	}
	again, _, _ := a.c.EffectiveState(base)
	if again != cached {
		t.Fatal("write-time event check replaced the read-side overlay cache")
	}
	if _, err := callDecide(a, dispositionDecision{
		Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "unrelated event must not block",
	}); err != nil {
		t.Fatalf("unrelated pending event blocked decide: %v", err)
	}
}

func TestAppliedLiveDeltaEventDoesNotBlockDecision(t *testing.T) {
	a, st, e := newPersistedR4App(t)
	appendR4FastEvent(t, st, e, "2026-12-29")
	snap := st.LiveDelta().Snapshot()
	if snap == nil || len(snap.Events) == 0 {
		t.Fatal("missing appended event")
	}
	st.Lock()
	if st.S.AppliedLiveDelta == nil {
		st.S.AppliedLiveDelta = map[string]string{}
	}
	for _, ev := range snap.Events {
		st.S.AppliedLiveDelta[ev.EventID] = ev.At
	}
	st.Unlock()
	if _, err := callDecide(a, dispositionDecision{
		Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "already applied event",
	}); err != nil {
		t.Fatalf("applied event blocked decide: %v", err)
	}
}

func TestUndoDispositionBlockedByUndrainedEventForSameCorrection(t *testing.T) {
	a, st, e := newPersistedR4App(t)
	out, err := callDecide(a, dispositionDecision{
		Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "synthetic undo target",
	})
	if err != nil {
		t.Fatal(err)
	}
	appendR4FastEvent(t, st, e, "2026-12-29")
	if err := callUndo(a, out["op_id"].(string)); err == nil || !strings.Contains(err.Error(), "not persisted yet") {
		t.Fatalf("undo error=%v, want retry-later", err)
	}
}
