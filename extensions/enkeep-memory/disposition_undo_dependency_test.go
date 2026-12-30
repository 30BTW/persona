package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func depHarden(t *testing.T, a *app, r *ledger.LedgerRule, correctionID string, drops ...string) string {
	t.Helper()
	d := dispositionDecision{Action: "harden", RuleID: r.ID,
		ExpectedRevision: dispRev(a.ledgerSnapshot().Rules[r.ID].Revision)}
	if correctionID != "" {
		d.CorrectionIDs = []string{correctionID}
	}
	if len(drops) > 0 {
		d.Action = "merge"
		d.KeepID = r.ID
		d.RuleID = ""
		d.DropIDs = drops
		d.ExpectedRevision = nil
		d.ExpectedRevisions = map[string]uint64{}
		for _, id := range append([]string{r.ID}, drops...) {
			d.ExpectedRevisions[id] = a.ledgerSnapshot().Rules[id].Revision
		}
	}
	out, err := callDecide(a, d)
	if err != nil {
		t.Fatal(err)
	}
	return out["op_id"].(string)
}

func depBlocked(t *testing.T, a *app, older string, newer ...string) {
	t.Helper()
	err := callUndo(a, older)
	if err == nil {
		t.Fatalf("undo %s succeeded, want blockers %v", older, newer)
	}
	last := -1
	for _, id := range newer {
		pos := strings.Index(err.Error(), id)
		if pos < 0 {
			t.Fatalf("undo error %q does not name %s", err, id)
		}
		if pos < last {
			t.Fatalf("blockers are not newest first: %q", err)
		}
		last = pos
	}
}

func depRulesEqual(t *testing.T, a *app, before map[string]*ledger.LedgerRule, ids ...string) {
	t.Helper()
	after := a.ledgerSnapshot().Rules
	for _, id := range ids {
		want, got := *before[id], *after[id]
		if got.Revision <= want.Revision {
			t.Fatalf("rule %s revision did not advance across undo: before=%d after=%d", id, want.Revision, got.Revision)
		}
		want.Revision, got.Revision = 0, 0
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("rule %s did not restore except revision", id)
		}
	}
}

func TestUndoDependencySameCorrectionTwoRules(t *testing.T) {
	r1, r2 := dispRule("rule-r1", ledger.StatusActive), dispRule("rule-r2", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r1, r2)
	before := a.ledgerSnapshot().Clone().Rules
	opA := depHarden(t, a, r1, e.ID)
	opB := depHarden(t, a, r2, e.ID, r1.ID)
	depBlocked(t, a, opA, opB)
	if got := st.S.Entries[e.ID].LedgerRef; got != r2.ID {
		t.Fatalf("blocked undo changed ref to %q", got)
	}
	if err := callUndo(a, opB); err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, opA); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != "" {
		t.Fatalf("final ref=%q, want empty", got)
	}
	depRulesEqual(t, a, before, r1.ID, r2.ID)
	if _, err := callDecide(a, dispositionDecision{Action: "harden", CorrectionIDs: []string{e.ID},
		Text: "Synthetic replacement wording"}); err != nil {
		t.Fatalf("correction cannot be hardened again: %v", err)
	}
}

func TestUndoDependencySameRuleWithoutCorrections(t *testing.T) {
	r := dispRule("rule-r1", ledger.StatusActive)
	a, _ := newDispositionApp(t, nil, r)
	before := a.ledgerSnapshot().Clone().Rules
	opA := depHarden(t, a, r, "")
	opB := depHarden(t, a, r, "")
	depBlocked(t, a, opA, opB)
	if err := callUndo(a, opB); err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, opA); err != nil {
		t.Fatal(err)
	}
	depRulesEqual(t, a, before, r.ID)
}

func TestUndoDependencyThreeBatchesNewestFirst(t *testing.T) {
	r1, r2 := dispRule("rule-r1", ledger.StatusActive), dispRule("rule-r2", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r1, r2)
	before := a.ledgerSnapshot().Clone().Rules
	opA := depHarden(t, a, r1, e.ID)
	opB := depHarden(t, a, r2, e.ID, r1.ID)
	opC := depHarden(t, a, r2, e.ID)
	depBlocked(t, a, opA, opC, opB)
	if err := callUndo(a, opC); err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, opB); err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, opA); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != "" {
		t.Fatalf("final ref=%q, want empty", got)
	}
	depRulesEqual(t, a, before, r1.ID, r2.ID)
}

func TestUndoDependencyCreatedRuleAndOtherCorrection(t *testing.T) {
	var r1 *ledger.LedgerRule
	e1, e2 := dispEntry("entry-a", "2026-12-28"), dispEntry("entry-b", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e1.ID: e1, e2.ID: e2})
	opAOut, err := callDecide(a, dispositionDecision{Action: "harden", CorrectionIDs: []string{e1.ID},
		Text: "Synthetic first rule wording"})
	if err != nil {
		t.Fatal(err)
	}
	opA := opAOut["op_id"].(string)
	createdID := opAOut["results"].([]any)[0].(map[string]any)["rule_id"].(string)
	r1 = a.ledgerSnapshot().Rules[createdID]
	opB := depHarden(t, a, r1, e2.ID)
	depBlocked(t, a, opA, opB)
	if err := callUndo(a, opB); err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, opA); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e1.ID].LedgerRef; got != "" {
		t.Fatalf("first correction ref=%q, want empty", got)
	}
	if got := st.S.Entries[e2.ID].LedgerRef; got != "" {
		t.Fatalf("second correction ref=%q, want empty", got)
	}
	if got := a.ledgerSnapshot().Rules[createdID]; got != nil {
		t.Fatal("created rule remains after both undos")
	}
}

func TestUndoDependencyDisjointBatchesAnyOrder(t *testing.T) {
	for _, order := range [][]int{{0, 1}, {1, 0}} {
		t.Run(strings.Join([]string{string(rune('a' + order[0])), string(rune('a' + order[1]))}, "-first"), func(t *testing.T) {
			r1, r2 := dispRule("rule-r1", ledger.StatusActive), dispRule("rule-r2", ledger.StatusActive)
			e1, e2 := dispEntry("entry-a", "2026-12-28"), dispEntry("entry-b", "2026-12-28")
			a, st := newDispositionApp(t, map[string]*entry.Entry{e1.ID: e1, e2.ID: e2}, r1, r2)
			ops := []string{depHarden(t, a, r1, e1.ID), depHarden(t, a, r2, e2.ID)}
			for _, idx := range order {
				if err := callUndo(a, ops[idx]); err != nil {
					t.Fatalf("disjoint undo %d: %v", idx, err)
				}
			}
			for _, e := range []*entry.Entry{e1, e2} {
				if got := st.S.Entries[e.ID].LedgerRef; got != "" {
					t.Fatalf("final ref for %s=%q", e.ID, got)
				}
			}
		})
	}
}

func TestUndoCommittedLedgerPhaseRestoresRefOnRetry(t *testing.T) {
	r := dispRule("rule-r1", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	opID := depHarden(t, a, r, e.ID)
	h := a.ledgerHolder()
	if err := h.Update(func(ls *ledger.State) (bool, error) {
		_, err := ls.UndoDisposition(opID, "2026-12-29T12:00:00Z", st.S)
		return err == nil, err
	}); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != r.ID {
		t.Fatalf("ledger phase unexpectedly changed entry ref to %q", got)
	}
	if err := callUndo(a, opID); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != "" {
		t.Fatalf("retry did not restore ref: %q", got)
	}
}

func TestUndoDoesNotOverwriteExternalRefChange(t *testing.T) {
	r := dispRule("rule-r1", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	opID := depHarden(t, a, r, e.ID)
	st.MutateEntry(e.ID).LedgerRef = "rule-external"
	if err := callUndo(a, opID); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != "rule-external" {
		t.Fatalf("undo overwrote external ref change: %q", got)
	}
}
