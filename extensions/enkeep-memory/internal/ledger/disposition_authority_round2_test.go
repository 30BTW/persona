package ledger

import "testing"

func TestSupervisorRepeatDecisionDoesNotRestoreUserReason(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusHard)
	r.Origin = OriginUserAuthored
	r.ConfirmedBy = ConfirmedBySupervisor
	s := dispLedgerState(r)
	if !s.ConfirmSupervisorRule(r.ID, true, "2026-12-29") {
		t.Fatal("repeat harden failed")
	}
	if r.ConfirmedBy != ConfirmedBySupervisor || r.HardReason != HardSupervisorConfirmed {
		t.Fatalf("repeat decision restored user attribution: %+v", r)
	}
}

func TestSupervisorRewriteThenHardenDoesNotRestoreUser(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusActive)
	r.ConfirmedBy, r.HardReason = "user", HardUserConfirmed
	original := r.Text
	s := dispLedgerState(r)
	if !s.EditRuleText(r.ID, "Reviewed wording", "2026-12-29", ConfirmedBySupervisor) {
		t.Fatal("rewrite failed")
	}
	if !s.ConfirmSupervisorRule(r.ID, true, "2026-12-29") {
		t.Fatal("harden failed")
	}
	if r.ConfirmedBy != ConfirmedBySupervisor || r.HardReason != HardSupervisorConfirmed {
		t.Fatalf("later harden restored user authority: %+v", r)
	}
	if r.UserConfirmedText != original {
		t.Fatalf("original user text %q, want %q", r.UserConfirmedText, original)
	}
}
