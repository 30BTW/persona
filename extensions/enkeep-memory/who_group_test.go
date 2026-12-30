package main

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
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

func dispLedgerStateForToolTest(rules ...*ledger.LedgerRule) *ledger.State {
	s := ledger.NewState()
	for _, r := range rules {
		s.Rules[r.ID] = r
	}
	return s
}
