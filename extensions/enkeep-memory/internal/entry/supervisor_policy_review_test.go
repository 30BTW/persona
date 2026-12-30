package entry

import "testing"

func TestSupervisorCountsAsSharedConfirmationAndPrivacyOwnership(t *testing.T) {
	const origin = "extracted"
	if !HasConfirmedBy(ConfirmedBySupervisor) {
		t.Fatal("supervisor missing from confirmed_by predicate")
	}
	if !HasNormalizedSovereignConfirmation(origin, ConfirmedBySupervisor) {
		t.Fatal("supervisor missing from normalized confirmation predicate")
	}
	if !HasPrivacyOwnership(origin, ConfirmedBySupervisor) {
		t.Fatal("supervisor missing from privacy ownership predicate")
	}
	if !HasExplicitConfirmation(origin, ConfirmedBySupervisor, "") {
		t.Fatal("supervisor missing from explicit confirmation predicate")
	}
}
