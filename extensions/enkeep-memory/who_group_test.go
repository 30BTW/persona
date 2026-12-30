package main

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func TestWhoFieldFollowsRuleIDNotWording(t *testing.T) {
	r1 := dispRule("rule-who-a", ledger.StatusHard)
	r2 := dispRule("rule-who-b", ledger.StatusHard)
	r2.Text, r2.CompactText = r1.Text, r1.CompactText
	r1.Executors = []string{"main", "leader"}
	s := dispLedgerStateForToolTest(r1, r2)
	if !s.EditRuleText(r1.ID, "Completely revised synthetic wording", "2026-12-29", ledger.ConfirmedBySupervisor) {
		t.Fatal("rewrite failed")
	}
	if !reflect.DeepEqual(r1.Executors, []string{"main", "leader"}) {
		t.Fatalf("who scope lost after rewrite: %v", r1.Executors)
	}
	if len(r2.Executors) != 0 {
		t.Fatalf("same-text sibling inherited who: %v", r2.Executors)
	}
}

func TestWhoCorrectionGroupFollowsRuleIDNotWording(t *testing.T) {
	r1 := dispRule("rule-who-event-a", ledger.StatusHard)
	r2 := dispRule("rule-who-event-b", ledger.StatusHard)
	r2.Text, r2.CompactText = r1.Text, r1.CompactText
	s := dispLedgerStateForToolTest(r1, r2)
	events := []settle.ApplicabilityLogEvent{{
		Group: r1.ID, By: settle.ApplicabilityByReading, Type: settle.ApplicabilityNotHere,
		Dimension: settle.CorrectionDimensionActor, Actor: settle.ActorWorker,
	}}
	before, _ := settle.SelectClaimsCorrections(events, r1.ID, settle.DefaultCorrectionGroupID)
	if len(before) != 1 {
		t.Fatalf("before rewrite corrections=%d", len(before))
	}
	if !s.EditRuleText(r1.ID, "Completely revised synthetic event wording", "2026-12-29", ledger.ConfirmedBySupervisor) {
		t.Fatal("rewrite failed")
	}
	if r1.ID != "rule-who-event-a" {
		t.Fatal("rule ID changed")
	}
	after, _ := settle.SelectClaimsCorrections(events, r1.ID, settle.DefaultCorrectionGroupID)
	if len(after) != 1 || after[0].Event.Actor != settle.ActorWorker {
		t.Fatalf("who correction scope lost after rewrite: %+v", after)
	}
	if other, _ := settle.SelectClaimsCorrections(events, r2.ID, settle.DefaultCorrectionGroupID); len(other) != 0 {
		t.Fatalf("same-text sibling inherited %d corrections", len(other))
	}
}

func dispLedgerStateForToolTest(rules ...*ledger.LedgerRule) *ledger.State {
	s := ledger.NewState()
	for _, r := range rules {
		s.Rules[r.ID] = r
	}
	return s
}
