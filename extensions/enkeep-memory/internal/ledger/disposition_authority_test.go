package ledger

import "testing"

func TestSupervisorPreservesUserConfirmationWhenWordingUnchanged(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusActive)
	r.ConfirmedBy = "user"
	r.HardReason = HardUserConfirmed
	s := dispLedgerState(r)
	if !s.ConfirmSupervisorRule(r.ID, true, "2026-12-29") {
		t.Fatal("harden failed")
	}
	if r.ConfirmedBy != ConfirmedBySupervisor || r.HardReason != HardSupervisorConfirmed || r.UserConfirmedText != r.Text {
		t.Fatalf("hard-level change must be supervisor-attributed: %+v", r)
	}

	catalog := dispLedgerRule("rule-b", StatusHard)
	catalog.ConfirmedBy = "user"
	catalog.HardReason = HardUserConfirmed
	s = dispLedgerState(catalog)
	if !s.ConfirmSupervisorRule(catalog.ID, false, "2026-12-29") {
		t.Fatal("catalog failed")
	}
	if catalog.ConfirmedBy != ConfirmedBySupervisor || catalog.Status != StatusActive ||
		catalog.UserConfirmedText != catalog.Text || catalog.HardReason != "" {
		t.Fatalf("catalog level change attribution: %+v", catalog)
	}
}

func TestSupervisorMergeWithoutNewTextPreservesUserConfirmation(t *testing.T) {
	keep := dispLedgerRule("rule-keep", StatusHard)
	drop := dispLedgerRule("rule-drop", StatusHard)
	for _, r := range []*LedgerRule{keep, drop} {
		r.ConfirmedBy = "user"
		r.HardReason = HardUserConfirmed
	}
	s := dispLedgerState(keep, drop)
	if err := s.MergeRules(keep.ID, []string{drop.ID}, "", "", "", nil, "2026-12-29",
		MergeOptions{Actor: ConfirmedBySupervisor, NamedHard: true}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []*LedgerRule{keep, drop} {
		if r.ConfirmedBy != "user" || r.HardReason != HardUserConfirmed {
			t.Fatalf("merge erased user confirmation on %s: %+v", r.ID, r)
		}
	}
}
