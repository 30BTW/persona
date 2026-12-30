package ledger

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func dispLedgerRule(id string, status RuleStatus) *LedgerRule {
	return &LedgerRule{ID: id, Kind: KindRule, Scope: "global", Text: "Synthetic rule " + id,
		CompactText: "Synthetic rule " + id, Status: status, Origin: OriginExtracted, Revision: 1}
}

func dispLedgerState(rules ...*LedgerRule) *State {
	s := NewState()
	for _, r := range rules {
		s.Rules[r.ID] = r
	}
	return s
}

func TestDispositionRetentionDeletesOldestNotNewest(t *testing.T) {
	s := dispLedgerState(dispLedgerRule("rule-a", StatusActive))
	first := ""
	last := ""
	for i := 0; i < 31; i++ {
		before := s.Clone()
		r := s.Rules["rule-a"]
		r.Text = "Synthetic wording version " + string(rune('a'+i))
		r.Revision++
		op := RetirementOperation{At: "2026-12-29T00:00:00Z"}
		s.FinishDisposition(&op, before, nil)
		if i == 0 {
			first = op.ID
		}
		if i == 30 {
			last = op.ID
		}
	}
	if len(s.RetirementOps) != 30 {
		t.Fatalf("operations=%d, want 30", len(s.RetirementOps))
	}
	if _, ok := s.DispositionOperation(first); ok {
		t.Fatal("oldest batch was retained")
	}
	if _, ok := s.DispositionOperation(last); !ok {
		t.Fatal("newest batch was deleted")
	}
	if _, err := s.UndoDisposition(last, "2026-12-29T01:00:00Z", nil); err != nil {
		t.Fatalf("newest batch should undo: %v", err)
	}
}

func TestSupervisorRewriteKeepsOriginalUserText(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusHard)
	r.ConfirmedBy = "user"
	r.HardReason = HardUserConfirmed
	old := r.Text
	s := dispLedgerState(r)
	if !s.EditRuleText(r.ID, "Supervisor wording", "2026-12-29", ConfirmedBySupervisor) {
		t.Fatal("edit failed")
	}
	if r.UserConfirmedText != old {
		t.Fatalf("user original %q, want %q", r.UserConfirmedText, old)
	}
	if r.UserEdited || r.ConfirmedBy != ConfirmedBySupervisor || r.HardReason != HardSupervisorConfirmed {
		t.Fatalf("supervisor attribution wrong: %+v", r)
	}
}

func TestDispositionHardMergeRequiresNamedOption(t *testing.T) {
	keep := dispLedgerRule("rule-keep", StatusHard)
	drop := dispLedgerRule("rule-drop", StatusHard)
	s := dispLedgerState(keep, drop)
	if err := s.MergeRules(keep.ID, []string{drop.ID}, "merged", "", "", nil, "2026-12-29"); err != nil {
		t.Fatal(err)
	}
	if drop.Status != StatusHard || drop.MergedInto != "" {
		t.Fatal("automatic path merged a hard rule")
	}
	if err := s.MergeRules(keep.ID, []string{drop.ID}, "merged", "", "", nil, "2026-12-29", MergeOptions{Actor: ConfirmedBySupervisor, NamedHard: true}); err != nil {
		t.Fatal(err)
	}
	if drop.Status != StatusRetired || drop.MergedInto != keep.ID || drop.HardReason != "" {
		t.Fatalf("named hard merge result: %+v", drop)
	}
}

func TestRoutedDemotedRuleDoesNotReturnActiveOnDirectEvidence(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusDemoted)
	r.ConfirmedBy = ConfirmedBySupervisor
	r.SupervisorDecidedAt = "2026-12-29T00:00:00Z"
	r.Scope = "project:synth"
	e := &entry.Entry{ID: "entry-a", Facet: entry.Interaction, Type: "correction", Text: "Synthetic direct evidence",
		Origin: entry.SelfReport, LedgerRef: r.ID, Last: "2026-12-29"}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	s := dispLedgerState(r)
	AccountFromEntryWithPolicy(s, st, e, RelViolation, "2026-12-29", DefaultPolicy())
	if r.Status != StatusDemoted || r.ConfirmedBy != ConfirmedBySupervisor {
		t.Fatalf("routed rule came back: %+v", r)
	}
}

func TestUndoComparesOnlyDecidedContentAndBlocksChangedText(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusActive)
	s := dispLedgerState(r)
	before := s.Clone()
	r.Text = "Supervisor text"
	r.CompactText = "Supervisor text"
	op := RetirementOperation{}
	s.FinishDisposition(&op, before, nil)
	r.Exception = "later daily exception"
	r.Situation = "later occasion"
	r.ConfirmedAt = "2026-12-30"
	if _, err := s.UndoDisposition(op.ID, "2026-12-30", nil); err != nil {
		t.Fatalf("daily metadata should not block: %v", err)
	}
	if got := s.Rules[r.ID].Text; got != "Synthetic rule rule-a" {
		t.Fatalf("before text not restored: %q", got)
	}

	r2 := dispLedgerRule("rule-b", StatusActive)
	s2 := dispLedgerState(r2)
	before2 := s2.Clone()
	r2.Text = "Supervisor text"
	op2 := RetirementOperation{}
	s2.FinishDisposition(&op2, before2, nil)
	r2.Text = "Later user wording"
	if _, err := s2.UndoDisposition(op2.ID, "2026-12-30", nil); err == nil || !strings.Contains(err.Error(), "text") {
		t.Fatalf("changed-content undo error = %v", err)
	}
	if r2.Text != "Later user wording" || op2.UndoneAt != "" {
		t.Fatal("blocked undo changed state")
	}
}

func TestUndoNewRuleWithLaterEvidenceRefusesDeletion(t *testing.T) {
	s := dispLedgerState()
	created := dispLedgerRule("rule-new", StatusHard)
	created.EvidenceIDs = []string{"entry-first"}
	s.Rules[created.ID] = created
	op := RetirementOperation{}
	s.FinishDisposition(&op, NewState(), nil)
	created.EvidenceIDs = append(created.EvidenceIDs, "entry-later")
	_, err := s.UndoDisposition(op.ID, "2026-12-30", nil)
	if err == nil || !strings.Contains(err.Error(), "later evidence") {
		t.Fatalf("new-rule evidence undo error = %v", err)
	}
	if s.Rules[created.ID] == nil {
		t.Fatal("rule with later evidence was deleted")
	}
}

func TestSupervisorHardSurvivesRollbackAndCountsExplicit(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusHard)
	r.ConfirmedBy = ConfirmedBySupervisor
	r.SupervisorDecidedAt = "2026-12-29T00:00:00Z"
	r.HardReason = HardSupervisorConfirmed
	r.PromotionBasis = &PromotionBasis{Method: PromotionMethod2w2sRelaxed}
	s := dispLedgerState(r)
	if !IsUserOrSeedConfirmed(r) || !IsConfirmedHardRule(r) {
		t.Fatal("supervisor is not explicit confirmation")
	}
	s.RollbackV06()
	if r.Status != StatusHard || r.HardReason != HardSupervisorConfirmed {
		t.Fatalf("rollback changed supervisor hard rule: %+v", r)
	}
}

func TestUndoMergeReplaysDirectEvidenceWithProvenance(t *testing.T) {
	keep := dispLedgerRule("rule-keep", StatusActive)
	drop := dispLedgerRule("rule-drop", StatusActive)
	drop.EvidenceIDs = []string{"old-drop-evidence"}
	s := dispLedgerState(keep, drop)
	before := s.Clone()
	if err := s.MergeRules(keep.ID, []string{drop.ID}, "Merged synthetic wording", "", "", nil, "2026-12-29", MergeOptions{Actor: ConfirmedBySupervisor, NamedHard: true}); err != nil {
		t.Fatal(err)
	}
	op := RetirementOperation{}
	s.FinishDisposition(&op, before, nil)

	e := &entry.Entry{
		ID: "entry-direct", Facet: entry.Interaction, Type: "correction",
		Text: "Label the blue synthetic boxes before noon", Last: "2026-12-29", LedgerRef: keep.ID,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-direct", Day: "2026-12-29",
			Who: entry.WhoSelf, Role: "user", Speaker: "synthetic",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfCorrection,
			Quote: "Label the blue boxes before noon",
		}},
	}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	AccountFromEntryWithPolicy(s, st, e, RelViolation, "2026-12-29", DefaultPolicy())
	var after *DispositionRule
	for i := range op.Disposition.Rules {
		if op.Disposition.Rules[i].ID == keep.ID {
			after = &op.Disposition.Rules[i]
		}
	}
	if after == nil {
		t.Fatal("missing keep after-image")
	}
	newIDs := newSightingIDs(s.Rules[keep.ID].ViolationIDs, after.After.ViolationIDs)
	if len(newIDs) == 0 {
		t.Fatal("accounting did not add a violation")
	}

	want := dispLedgerState(cloneDispositionRule(before.Rules[keep.ID]))
	AccountFromEntryWithPolicy(want, st, e, RelViolation, "2026-12-29", DefaultPolicy())
	if _, err := s.UndoDisposition(op.ID, "2026-12-29T12:00:00Z", st); err != nil {
		t.Fatalf("undo replay: %v", err)
	}
	got, expected := s.Rules[keep.ID], want.Rules[keep.ID]
	for _, id := range newIDs {
		var gv, wv *SightingEvent
		for i := range got.ViolationEvents {
			if got.ViolationEvents[i].ID == id {
				gv = &got.ViolationEvents[i]
			}
		}
		for i := range expected.ViolationEvents {
			if expected.ViolationEvents[i].ID == id {
				wv = &expected.ViolationEvents[i]
			}
		}
		if gv == nil || wv == nil || gv.VerifiedDirect != wv.VerifiedDirect {
			t.Fatalf("event provenance got=%+v want=%+v", gv, wv)
		}
	}
	if !reflect.DeepEqual(got.HydratedDays, expected.HydratedDays) ||
		!reflect.DeepEqual(got.HydratedWeeks, expected.HydratedWeeks) ||
		!reflect.DeepEqual(got.HydratedSceneTypes, expected.HydratedSceneTypes) {
		t.Fatalf("hydration mismatch days=%v/%v weeks=%v/%v scenes=%v/%v",
			got.HydratedDays, expected.HydratedDays, got.HydratedWeeks, expected.HydratedWeeks,
			got.HydratedSceneTypes, expected.HydratedSceneTypes)
	}
	if !slices.Contains(got.DistinctScenes, "chats/synth-direct") {
		t.Fatalf("scene lost: %v", got.DistinctScenes)
	}
}
