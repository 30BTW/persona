package ledger

import "testing"

func TestAutomaticMergeSkipsSupervisorKeptRule(t *testing.T) {
	keep := dispLedgerRule("rule-keep", StatusActive)
	keep.ConfirmedBy = ConfirmedBySupervisor
	keep.SupervisorDecidedAt = "2026-12-29T00:00:00Z"
	drop := dispLedgerRule("rule-drop", StatusActive)
	s := dispLedgerState(keep, drop)
	if err := s.MergeRules(keep.ID, []string{drop.ID}, "Automatic wording", "", "", nil, "2026-12-29"); err != nil {
		t.Fatal(err)
	}
	if drop.Status != StatusActive || drop.MergedInto != "" {
		t.Fatalf("automatic merge consumed supervisor-kept rule: %+v", drop)
	}
	if keep.Text != "Synthetic rule rule-keep" {
		t.Fatalf("automatic merge changed supervisor wording: %q", keep.Text)
	}
}
