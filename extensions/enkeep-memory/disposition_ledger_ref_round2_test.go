package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func TestRouteUsesLedgerAttachmentAndDiscardRejectsRule(t *testing.T) {
	r := dispRule("rule-keep", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	if _, err := callDecide(a, dispositionDecision{Action: "discard", RuleID: r.ID, CorrectionIDs: []string{e.ID}, Reason: "covered"}); err == nil {
		t.Fatal("discard with rule_id was accepted")
	}
	rev := a.ledgerSnapshot().Rules[r.ID].Revision
	if _, err := callDecide(a, dispositionDecision{Action: "route", RuleID: r.ID, CorrectionIDs: []string{e.ID},
		Destination: "project", Target: "synth", Landed: "synthetic project page written", ExpectedRevision: dispRev(rev)}); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != r.ID {
		t.Fatalf("route LedgerRef=%q want %q", got, r.ID)
	}
}

func TestUndoOlderBatchBlockedByNewerCorrection(t *testing.T) {
	r := dispRule("rule-a", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	route, err := callDecide(a, dispositionDecision{Action: "route", CorrectionIDs: []string{e.ID},
		Destination: "project", Target: "synth", Landed: "synthetic project page written"})
	if err != nil {
		t.Fatal(err)
	}
	hard, err := callDecide(a, dispositionDecision{Action: "harden", RuleID: r.ID, CorrectionIDs: []string{e.ID}, ExpectedRevision: dispRev(r.Revision)})
	if err != nil {
		t.Fatal(err)
	}
	err = callUndo(a, route["op_id"].(string))
	if err == nil || !strings.Contains(err.Error(), hard["op_id"].(string)) {
		t.Fatalf("older undo error=%v, want later op %s", err, hard["op_id"])
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != r.ID {
		t.Fatalf("blocked undo changed link to %q", got)
	}
	if err := callUndo(a, hard["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, route["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != "" {
		t.Fatalf("final LedgerRef=%q, want empty", got)
	}
}

func TestUndoCreatedRuleAllowsHardenAgain(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-28")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	first, err := callDecide(a, dispositionDecision{Action: "harden", CorrectionIDs: []string{e.ID}, Text: "Reviewed synthetic wording"})
	if err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, first["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if _, err := callDecide(a, dispositionDecision{Action: "harden", CorrectionIDs: []string{e.ID}, Text: "Reviewed synthetic wording"}); err != nil {
		t.Fatalf("re-harden after undo: %v", err)
	}
	if got := len(a.ledgerSnapshot().Rules); got != 1 {
		t.Fatalf("rules after re-harden=%d", got)
	}
}
