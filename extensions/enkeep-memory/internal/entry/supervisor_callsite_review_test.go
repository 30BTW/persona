package entry

import "testing"

func TestSupervisorConfirmationSupersessionAndReopenCallsites(t *testing.T) {
	base := ResidentLedgerItem{
		ID: "lr-supervisor-supersession", Kind: LedgerKindRule, Scope: "global",
		Status: LedgerStatusActive, Origin: "extracted", ConfirmedBy: "supervisor",
		Text:               "Synthetic permission wording for the supervisor authority fixture",
		PermissionPolarity: PermissionGrantOrRelax,
	}
	if !ResidentLedgerItemCanExertSupersession(base) {
		t.Fatal("supervisor-confirmed resident rule cannot exert supersession")
	}
	if qualified, reason := CanReopenSupersededStanding(base); !qualified {
		t.Fatalf("supervisor-confirmed resident rule cannot reopen: %q", reason)
	}

	ordinary := base
	ordinary.ConfirmedBy = "evidence_auto"
	if ResidentLedgerItemCanExertSupersession(ordinary) {
		t.Fatal("unconfirmed grant-polarity rule can exert supersession")
	}
	if qualified, _ := CanReopenSupersededStanding(ordinary); qualified {
		t.Fatal("unconfirmed grant-polarity rule can reopen")
	}
}
