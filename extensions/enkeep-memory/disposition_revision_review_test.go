package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func TestDispositionUndoPreservesRevisionMonotonicity(t *testing.T) {
	r := dispRule("rule-undo-revision", ledger.StatusActive)
	a, _ := newDispositionApp(t, nil, r)
	out, err := callDecide(a, dispositionDecision{
		Action: "catalog", RuleID: r.ID, Text: r.Text, ExpectedRevision: dispRev(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	decided := a.ledgerSnapshot().Rules[r.ID].Revision
	if decided <= 0 {
		t.Fatalf("decision revision=%d", decided)
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	undone := a.ledgerSnapshot().Rules[r.ID].Revision
	if undone <= decided {
		t.Fatalf("undo revision did not advance: decided=%d undone=%d", decided, undone)
	}
	_, err = callDecide(a, dispositionDecision{
		Action: "rewrite", RuleID: r.ID, Text: "Synthetic stale wording", ExpectedRevision: dispRev(0),
	})
	if err == nil || !strings.Contains(err.Error(), "revision") {
		t.Fatalf("pre-decision revision passed after undo: %v", err)
	}
}

func TestDispositionSequentialUndoRestoresContentAndAdvancesRevision(t *testing.T) {
	r := dispRule("rule-two-undo", ledger.StatusActive)
	before := toolProtectedRuleFields(r)
	a, _ := newDispositionApp(t, nil, r)
	first, err := callDecide(a, dispositionDecision{
		Action: "catalog", RuleID: r.ID, Text: r.Text, ExpectedRevision: dispRev(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	firstRevision := a.ledgerSnapshot().Rules[r.ID].Revision
	second, err := callDecide(a, dispositionDecision{
		Action: "rewrite", RuleID: r.ID, Text: "Synthetic second reviewed wording",
		ExpectedRevision: dispRev(firstRevision),
	})
	if err != nil {
		t.Fatal(err)
	}
	secondRevision := a.ledgerSnapshot().Rules[r.ID].Revision
	if err := callUndo(a, second["op_id"].(string)); err != nil {
		t.Fatalf("undo newest batch: %v", err)
	}
	afterSecondUndo := a.ledgerSnapshot().Rules[r.ID].Revision
	if afterSecondUndo <= secondRevision {
		t.Fatalf("first undo revision=%d after=%d", afterSecondUndo, secondRevision)
	}
	if err := callUndo(a, first["op_id"].(string)); err != nil {
		t.Fatalf("undo older batch after revision advanced: %v", err)
	}
	got := a.ledgerSnapshot().Rules[r.ID]
	if after := got.Revision; after <= afterSecondUndo {
		t.Fatalf("second undo revision=%d after=%d", after, afterSecondUndo)
	}
	if fields := toolProtectedRuleFields(got); !reflect.DeepEqual(fields, before) {
		t.Fatalf("content after sequential undo=%v want %v (revision excluded)", fields, before)
	}
}

func TestCorrectionOnlyMergeAdvancesRevision(t *testing.T) {
	r := dispRule("rule-correction-only-merge", ledger.StatusActive)
	e := dispEntry("entry-merge-only", "2026-12-30")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	if _, err := callDecide(a, dispositionDecision{
		Action: "merge", KeepID: r.ID, CorrectionIDs: []string{e.ID},
		ExpectedRevisions: map[string]uint64{r.ID: 0},
	}); err != nil {
		t.Fatal(err)
	}
	if got := a.ledgerSnapshot().Rules[r.ID].Revision; got == 0 {
		t.Fatal("correction-only merge left revision unchanged")
	}
	_, err := callDecide(a, dispositionDecision{
		Action: "rewrite", RuleID: r.ID, Text: "Synthetic stale merge wording", ExpectedRevision: dispRev(0),
	})
	if err == nil || !strings.Contains(err.Error(), "revision") {
		t.Fatalf("old revision passed correction-only merge: %v", err)
	}
}

func TestRuleLookupWithoutLedgerReturnsErrorInsteadOfPanic(t *testing.T) {
	a, _ := newDispositionApp(t, nil)
	a.ledMu.Lock()
	a.led = nil
	a.ledMu.Unlock()
	raw, _ := json.Marshal(correctionListArgs{RuleIDs: []string{"rule-unavailable"}})
	_, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err == nil || !strings.Contains(err.Error(), "ledger unavailable") {
		t.Fatalf("rule lookup without ledger error=%v", err)
	}
}
