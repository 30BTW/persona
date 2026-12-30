package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestWhoToolStoresFieldAndUndoRestoresIt(t *testing.T) {
	r := dispRule("rule-who", ledger.StatusHard)
	r.ConfirmedBy, r.HardReason = "user", ledger.HardUserConfirmed
	a, _ := newDispositionApp(t, nil, r)
	before := *r
	out, err := callDecide(a, dispositionDecision{Action: "who", RuleID: r.ID,
		Executors: []string{"main", "leader"}, ExpectedRevision: dispRev(0)})
	if err != nil {
		t.Fatal(err)
	}
	got := a.ledgerSnapshot().Rules[r.ID]
	if !reflect.DeepEqual(got.Executors, []string{"leader", "main"}) {
		t.Fatalf("executors=%v", got.Executors)
	}
	if got.ConfirmedBy != before.ConfirmedBy || got.HardReason != before.HardReason ||
		got.ConfirmedAt != before.ConfirmedAt || got.Text != before.Text || got.Status != before.Status ||
		got.UserConfirmedText != before.UserConfirmedText {
		t.Fatalf("who changed authority or wording: %+v", got)
	}
	raw, _ := json.Marshal(correctionListArgs{RuleIDs: []string{r.ID}})
	text, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Rules []map[string]any `json:"rules"`
	}
	if err := json.Unmarshal([]byte(text), &response); err != nil {
		t.Fatal(err)
	}
	who, _ := response.Rules[0]["who"].(map[string]any)
	if who["mode"] != "limited" || !reflect.DeepEqual(who["executors"], []any{"leader", "main"}) {
		t.Fatalf("list who=%+v", response.Rules[0]["who"])
	}
	events, _, err := store.LoadApplicabilityCorrections(a.c.St.Dir)
	if err != nil || len(events) != 0 {
		t.Fatalf("who wrote applicability events: %d err=%v", len(events), err)
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	got = a.ledgerSnapshot().Rules[r.ID]
	if len(got.Executors) != 0 || got.ConfirmedBy != before.ConfirmedBy || got.HardReason != before.HardReason {
		t.Fatalf("after undo executors=%v confirmed=%q reason=%q", got.Executors, got.ConfirmedBy, got.HardReason)
	}
}

func TestWhoRejectsInvalidTargetsAndArguments(t *testing.T) {
	r := dispRule("rule-who", ledger.StatusActive)
	retired := dispRule("rule-retired", ledger.StatusRetired)
	e := dispEntry("entry-a", "2026-12-28")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r, retired)
	_, err := callDecide(a, dispositionDecision{Action: "who", RuleID: r.ID, CorrectionIDs: []string{"entry-a"},
		Executors: []string{"main"}, ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "correction_ids") {
		t.Fatalf("correction_ids error=%v", err)
	}
	_, err = callDecide(a, dispositionDecision{Action: "who", RuleID: retired.ID,
		Executors: []string{"main"}, ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("retired error=%v", err)
	}
	_, err = callDecide(a, dispositionDecision{Action: "who", RuleID: r.ID,
		Executors: []string{"root"}, ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "unknown executor") {
		t.Fatalf("executor error=%v", err)
	}
	_, err = callDecide(a, dispositionDecision{Action: "who", RuleID: r.ID,
		Executors: []string{"main", "main"}, ExpectedRevision: dispRev(0)})
	if err == nil || !strings.Contains(err.Error(), "duplicate executor") {
		t.Fatalf("duplicate executor error=%v", err)
	}
}

func TestMergeRequiresMatchingWhoLimits(t *testing.T) {
	keep := dispRule("rule-keep", ledger.StatusActive)
	drop := dispRule("rule-drop", ledger.StatusActive)
	drop.Executors = []string{"main"}
	a, _ := newDispositionApp(t, nil, keep, drop)
	_, err := callDecide(a, dispositionDecision{Action: "merge", KeepID: keep.ID, DropIDs: []string{drop.ID},
		ExpectedRevisions: map[string]uint64{keep.ID: 0, drop.ID: 0}})
	if err == nil || !strings.Contains(err.Error(), "different who limits") {
		t.Fatalf("merge with mismatched who error=%v", err)
	}
	if a.ledgerSnapshot().Rules[drop.ID].Status == ledger.StatusRetired {
		t.Fatal("rejected merge retired the drop")
	}
}

func TestMergeResolvesAliasesForWhoComparisonAndDedup(t *testing.T) {
	keep, middle, external := dispRule("rule-keep", ledger.StatusActive), dispRule("rule-middle", ledger.StatusActive), dispRule("rule-external", ledger.StatusActive)
	a, _ := newDispositionApp(t, nil, keep, middle, external)
	h := a.ledgerHolder()
	if err := h.Update(func(ls *ledger.State) (bool, error) {
		if err := ls.MergeRules(middle.ID, []string{keep.ID}, "", "", "", nil, "2026-12-30"); err != nil {
			return false, err
		}
		ls.Rules[middle.ID].Executors = []string{"main"}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	err := h.Update(func(ls *ledger.State) (bool, error) {
		err := ls.MergeRules(external.ID, []string{keep.ID, keep.ID}, "", "", "", nil, "2026-12-30")
		return err == nil, err
	})
	if err == nil || !strings.Contains(err.Error(), "different who limits") {
		t.Fatalf("alias merge who error=%v", err)
	}
}

func TestWhoRejectsEmptyAndOversizedListsAndUndoConflict(t *testing.T) {
	r := dispRule("rule-who", ledger.StatusActive)
	a, _ := newDispositionApp(t, nil, r)
	for _, executors := range [][]string{{}, {"main", "leader", "worker", "background", "main"}} {
		_, err := callDecide(a, dispositionDecision{Action: "who", RuleID: r.ID, Executors: executors, ExpectedRevision: dispRev(0)})
		if err == nil {
			t.Fatalf("executors=%v accepted", executors)
		}
	}
	out, err := callDecide(a, dispositionDecision{Action: "who", RuleID: r.ID, Executors: []string{"main"}, ExpectedRevision: dispRev(0)})
	if err != nil {
		t.Fatal(err)
	}
	a.ledgerSnapshot().Rules[r.ID].Executors = []string{"worker"}
	if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
		ls.Rules[r.ID].Executors = []string{"worker"}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, out["op_id"].(string)); err == nil || !strings.Contains(err.Error(), "executors") {
		t.Fatalf("out-of-band who edit undo error=%v", err)
	}
}

func TestWhoRefusesUserEditedRule(t *testing.T) {
	r := dispRule("rule-who", ledger.StatusActive)
	r.UserEdited = true
	a, _ := newDispositionApp(t, nil, r)
	_, err := callDecide(a, dispositionDecision{Action: "who", RuleID: r.ID,
		Executors: []string{"main"}, ExpectedRevision: dispRev(1)})
	if err == nil || !strings.Contains(err.Error(), "personally edited") {
		t.Fatalf("user-edited who error = %v", err)
	}
}
