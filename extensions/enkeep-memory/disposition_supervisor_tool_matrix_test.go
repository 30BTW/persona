package main

import (
	"context"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func toolProtectedRuleFields(r *ledger.LedgerRule) map[string]any {
	return map[string]any{
		"text": r.Text, "compact": r.CompactText, "status": r.Status,
		"confirmed_by": r.ConfirmedBy, "hard_reason": r.HardReason, "scope": r.Scope,
		"merged_into": r.MergedInto, "user_edited": r.UserEdited,
		"decided_at": r.SupervisorDecidedAt, "executors": r.Executors,
	}
}

func addToolCounterEvidence(r *ledger.LedgerRule, day string) {
	r.CounterCount = 3
	r.CounterIDs = []string{"synthetic-counter-a", "synthetic-counter-b", "synthetic-counter-c"}
	r.CounterDays = []string{day}
	r.CounterEvents = nil
	for _, id := range r.CounterIDs {
		r.CounterEvents = append(r.CounterEvents, ledger.SightingEvent{ID: id, Day: day})
	}
	r.DistinctDays = []string{day}
}

func TestSupervisorDecisionToolMatrixSurvivesDailyAndMap(t *testing.T) {
	const day = "2026-12-30"
	statuses := []ledger.RuleStatus{ledger.StatusActive, ledger.StatusHard, ledger.StatusDemoted}
	confirmers := []struct{ by, reason string }{
		{"user", ledger.HardUserConfirmed}, {"seed", ledger.HardSeedHard},
		{"evidence_auto", ""}, {"", ""},
	}
	actions := []string{"harden", "catalog", "rewrite", "route", "merge", "who"}
	for _, status := range statuses {
		for _, conf := range confirmers {
			for _, action := range actions {
				name := string(status) + "/" + conf.by + "/" + action
				if conf.by == "" {
					name = string(status) + "/empty/" + action
				}
				t.Run(name, func(t *testing.T) {
					r := dispRule("rule-matrix", status)
					r.ConfirmedBy, r.HardReason = conf.by, conf.reason
					r.CompactText = "" // exercise daily fill-if-empty and deterministic Map compaction
					addToolCounterEvidence(r, day)
					beforeFields := toolProtectedRuleFields(r)
					control := dispRule("rule-map-control", ledger.StatusActive)
					control.Text = "Synthetic unrelated control wording"
					control.CompactText = ""
					drop := dispRule("rule-merge-drop", ledger.StatusActive)
					e := dispEntry("entry-a", day)
					e.Origin = entry.SelfReport
					e.LedgerRef = r.ID
					e.Evidence = []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: "chats/synthetic-matrix", Day: day,
						Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
						Authority: entry.AuthDirectSelfCorrection, Quote: "Synthetic matrix evidence.",
					}}
					// The daily pass rescans an existing backing sighting rather than
					// introducing evidence that undo would have to replay.
					r.EvidenceIDs = []string{ledger.CanonicalSightingID(e.ID, day, "chats/synthetic-matrix")}
					r.EvidenceCount = 1
					a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r, control, drop)
					d := dispositionDecision{Action: action, RuleID: r.ID, ExpectedRevision: dispRev(0)}
					switch action {
					case "catalog":
						d.Text = r.Text
					case "rewrite":
						d.Text = r.Text + " reviewed"
					case "route":
						d.Destination, d.Target, d.Landed = "project", "synthetic", "synthetic page written"
					case "who":
						d.Executors = []string{"main", "leader"}
					case "merge":
						d = dispositionDecision{
							Action: "merge", KeepID: r.ID, DropIDs: []string{drop.ID},
							Text:              r.Text + " merged",
							ExpectedRevisions: map[string]uint64{r.ID: r.Revision, drop.ID: drop.Revision},
						}
					}
					rejected := status == ledger.StatusDemoted && (action == "rewrite" || action == "merge" || action == "who")
					out, err := callDecide(a, d)
					if rejected {
						if err == nil {
							t.Fatalf("%s on demoted rule was accepted", action)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					decided := a.ledgerSnapshot().Rules[r.ID]
					if got := decided.SupervisorDecidedAt; got == "" {
						t.Fatal("real tool did not write supervisor_decided_at")
					}
					a.c.St.Lock()
					st.S.ActiveDays = []string{day}
					a.c.St.Unlock()
					want := toolProtectedRuleFields(a.ledgerSnapshot().Rules[r.ID])
					if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
						ledger.AccountEntryToRuleWithPolicy(ls, st.S, e, "reinforce", day, ledger.DefaultPolicy(), r.ID)
						return true, nil
					}); err != nil {
						t.Fatal(err)
					}
					if got := toolProtectedRuleFields(a.ledgerSnapshot().Rules[r.ID]); !reflect.DeepEqual(got, want) {
						t.Fatalf("daily changed protected fields: got=%v want=%v", got, want)
					}
					res, err := a.runLedgerMap(context.Background(), day, true, true)
					if err != nil {
						t.Fatal(err)
					}
					if got := toolProtectedRuleFields(a.ledgerSnapshot().Rules[r.ID]); !reflect.DeepEqual(got, want) {
						t.Fatalf("map changed protected fields: got=%v want=%v", got, want)
					}
					if got := a.ledgerSnapshot().Rules[control.ID].CompactText; got == "" {
						t.Fatal("Map did not reach the ordinary control rule")
					}
					if decided.Status != ledger.StatusDemoted {
						reconcile := false
						for _, p := range res.Proposals {
							if p.Kind == ledger.PropRuleReconcile && p.RuleID == r.ID {
								reconcile = true
							}
						}
						if !reconcile {
							t.Fatalf("counter examples did not reach EvaluateCounters through Map: %+v", res.Proposals)
						}
					}
					if err := callUndo(a, out["op_id"].(string)); err != nil {
						t.Fatalf("undo after daily and map: %v", err)
					}
					if got := toolProtectedRuleFields(a.ledgerSnapshot().Rules[r.ID]); !reflect.DeepEqual(got, beforeFields) {
						t.Fatalf("undo did not restore decision fields: got=%v want=%v", got, beforeFields)
					}
				})
			}
		}
	}
}

func TestUserConfirmationRestoresAutomaticCounterDemotion(t *testing.T) {
	const day = "2026-12-30"
	r := dispRule("rule-user-recovery", ledger.StatusActive)
	r.ConfirmedBy = "user"
	a, st := newDispositionApp(t, nil, r)
	if _, err := callDecide(a, dispositionDecision{
		Action: "catalog", RuleID: r.ID, Text: r.Text, ExpectedRevision: dispRev(0),
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
		addToolCounterEvidence(ls.Resolve(r.ID), day)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	a.c.St.Lock()
	st.S.ActiveDays = []string{day}
	a.c.St.Unlock()
	if _, err := a.runLedgerMap(context.Background(), day, true, true); err != nil {
		t.Fatal(err)
	}
	if got := a.ledgerSnapshot().Rules[r.ID]; got.Status != ledger.StatusActive || got.SupervisorDecidedAt == "" {
		t.Fatalf("supervisor-owned counters were not protected: %+v", got)
	}
	if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
		if !ls.ConfirmRule(r.ID, "user", day, false) {
			t.Fatal("user confirmation failed")
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := a.ledgerSnapshot().Rules[r.ID]; got.SupervisorDecidedAt != "" {
		t.Fatalf("user confirmation left decision timestamp %q", got.SupervisorDecidedAt)
	}
	if _, err := a.runLedgerMap(context.Background(), day, true, true); err != nil {
		t.Fatal(err)
	}
	if got := a.ledgerSnapshot().Rules[r.ID]; got.Status != ledger.StatusDemoted {
		t.Fatalf("automatic counter demotion did not resume: status=%s", got.Status)
	}
}

func TestSeedReimportPreservesRealToolDecisionAndAllowsUndo(t *testing.T) {
	r := dispRule("rule-seed-owned", ledger.StatusActive)
	r.ConfirmedBy = "user"
	r.HardReason = ledger.HardUserConfirmed
	beforeFields := toolProtectedRuleFields(r)
	e := dispEntry("entry-seed-backed", "2026-12-30")
	e.Origin = entry.Seed
	e.LedgerRef = r.ID
	e.Seed = &entry.SeedInfo{Source: "synthetic", ID: "seed-1", Kind: "rule", Text: r.Text}
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	out, err := callDecide(a, dispositionDecision{
		Action: "catalog", RuleID: r.ID, Text: r.Text, ExpectedRevision: dispRev(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	decidedFields := toolProtectedRuleFields(a.ledgerSnapshot().Rules[r.ID])
	if decidedFields["decided_at"] == "" {
		t.Fatal("real catalog decision was not stamped")
	}
	a.c.Model = v5SeedStubModel{}
	report, err := a.c.ImportSeeds(context.Background(), curate.SeedFormat{
		Source: "synthetic",
		Items: []curate.SeedItem{{
			ID: "seed-1", Kind: "rule", Text: "Changed synthetic seed wording",
			Hard: true, Confirmed: "2026-12-30",
		}},
	}, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if report.Updated != 1 {
		t.Fatalf("seed update report: %+v", report)
	}
	if got := toolProtectedRuleFields(a.ledgerSnapshot().Rules[r.ID]); !reflect.DeepEqual(got, decidedFields) {
		t.Fatalf("seed reimport changed supervisor decision: got=%v want=%v", got, decidedFields)
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatalf("undo after seed reimport: %v", err)
	}
	if got := toolProtectedRuleFields(a.ledgerSnapshot().Rules[r.ID]); !reflect.DeepEqual(got, beforeFields) {
		t.Fatalf("undo after seed reimport: got=%v want=%v", got, beforeFields)
	}
}
