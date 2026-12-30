package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

func recallRuleText(t *testing.T, a *app, ruleID string) string {
	t.Helper()
	for _, src := range recallSourcesFromLedger(a.ledgerSnapshot(), nil) {
		if src.LineageKey == ruleID {
			return src.Text
		}
	}
	t.Fatalf("recall source for %s is missing", ruleID)
	return ""
}

func servedPageJSON(t *testing.T, a *app) string {
	t.Helper()
	a.warmMemoryPoolForSnapshot(a.c.St.S)
	res := readServedPage(t, a, memsrc.Params{Limit: 100})
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSupervisorMergeWordingRebuildsRecallAndServedThenUndoRestores(t *testing.T) {
	const (
		day      = "2026-12-30"
		oldShort = "Old synthetic merge short wording"
		newText  = "Merged synthetic replacement wording for inventory labels"
	)
	keep := dispRule("rule-merge-wording", ledger.StatusActive)
	keep.Text = "Old synthetic merge rule wording"
	keep.CompactText = oldShort
	drop := dispRule("rule-merge-wording-drop", ledger.StatusActive)
	drop.Text = "Synthetic duplicate merge rule wording"
	e := dispEntry("entry-merge-wording", day)
	e.LedgerRef = keep.ID
	e.Evidence = []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/synthetic-merge-wording", Day: day,
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
		Authority: entry.AuthDirectSelfCorrection, Quote: "Synthetic merge wording evidence.",
	}}
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, keep, drop)
	out, err := callDecide(a, dispositionDecision{
		Action: "merge", KeepID: keep.ID, DropIDs: []string{drop.ID}, Text: newText,
		ExpectedRevisions: map[string]uint64{keep.ID: keep.Revision, drop.ID: drop.Revision},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.ledgerSnapshot().Rules[keep.ID]; got.Text != newText || got.CompactText != newText {
		t.Fatalf("merge wording text=%q compact=%q", got.Text, got.CompactText)
	}
	if got := recallRuleText(t, a, keep.ID); got != newText {
		t.Fatalf("recall still sends %q after merge", got)
	}
	if page := servedPageJSON(t, a); !strings.Contains(page, newText) {
		t.Fatalf("served page did not rebuild with merged wording: %s", page)
	}
	if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
		ledger.AccountEntryToRuleWithPolicy(ls, st.S, e, "reinforce", day, ledger.DefaultPolicy(), keep.ID)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.runLedgerMap(context.Background(), day, true, true); err != nil {
		t.Fatal(err)
	}
	if got := a.ledgerSnapshot().Rules[keep.ID]; got.Text != newText || got.CompactText != newText {
		t.Fatalf("daily/Map restored old wording: text=%q compact=%q", got.Text, got.CompactText)
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if got := a.ledgerSnapshot().Rules[keep.ID]; got.Text != keep.Text || got.CompactText != oldShort {
		t.Fatalf("undo text=%q compact=%q, want original %q/%q", got.Text, got.CompactText, keep.Text, oldShort)
	}
	if got := recallRuleText(t, a, keep.ID); got != oldShort {
		t.Fatalf("recall did not restore old short wording: %q", got)
	}
	if page := servedPageJSON(t, a); !strings.Contains(page, oldShort) || strings.Contains(page, newText) {
		t.Fatalf("served page did not rebuild after undo: %s", page)
	}
}

func TestMergeWithoutNewWordingKeepsOldCompactText(t *testing.T) {
	keep := dispRule("rule-merge-no-wording", ledger.StatusActive)
	keep.CompactText = "Preserved synthetic compact wording"
	drop := dispRule("rule-merge-no-wording-drop", ledger.StatusActive)
	a, _ := newDispositionApp(t, nil, keep, drop)
	_, err := callDecide(a, dispositionDecision{
		Action: "merge", KeepID: keep.ID, DropIDs: []string{drop.ID},
		ExpectedRevisions: map[string]uint64{keep.ID: keep.Revision, drop.ID: drop.Revision},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.ledgerSnapshot().Rules[keep.ID]; got.CompactText != keep.CompactText || got.Text != keep.Text {
		t.Fatalf("no-wording merge changed text=%q compact=%q", got.Text, got.CompactText)
	}
}
