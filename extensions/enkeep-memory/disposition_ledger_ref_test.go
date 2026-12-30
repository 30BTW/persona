package main

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func TestDispositionLedgerRefPreventsDuplicateOnDailyAccounting(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	if _, err := callDecide(a, dispositionDecision{Action: "harden", CorrectionIDs: []string{e.ID},
		Text: "Use the reviewed synthetic wording"}); err != nil {
		t.Fatal(err)
	}
	ls := a.ledgerSnapshot().Clone()
	if len(ls.Rules) != 1 {
		t.Fatalf("created rules=%d", len(ls.Rules))
	}
	var ruleID string
	for id := range ls.Rules {
		ruleID = id
	}
	e = st.S.Entries[e.ID]
	if e.LedgerRef != ruleID {
		t.Errorf("LedgerRef=%q, want %q", e.LedgerRef, ruleID)
	}
	ledger.AccountFromEntryWithPolicy(ls, st.S, e, ledger.RelReinforce, "2026-12-29", ledger.DefaultPolicy())
	if len(ls.Rules) != 1 {
		t.Fatalf("daily accounting created another rule: %d rules", len(ls.Rules))
	}
	if st.S.Entries[e.ID].LedgerRef != ruleID {
		t.Fatalf("daily replay moved LedgerRef to %q", st.S.Entries[e.ID].LedgerRef)
	}
}

func TestDispositionMergeSetsLedgerRefAndUndoRestoresIt(t *testing.T) {
	keep := dispRule("rule-keep", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	e.LedgerRef = "rule-original"
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, keep)
	out, err := callDecide(a, dispositionDecision{Action: "merge", KeepID: keep.ID, CorrectionIDs: []string{e.ID},
		ExpectedRevisions: map[string]uint64{keep.ID: keep.Revision}})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != keep.ID {
		t.Fatalf("merged correction LedgerRef=%q, want %q", got, keep.ID)
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != "rule-original" {
		t.Fatalf("undo LedgerRef=%q, want original", got)
	}
}
