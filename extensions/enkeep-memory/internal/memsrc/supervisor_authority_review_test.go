package memsrc

import "testing"

func TestSupervisorConfirmationSovereignStandingAndShortFallback(t *testing.T) {
	confirmed := Candidate{
		ID: "lr-supervisor-sovereign", FromLedger: true,
		Origin: "extracted", ConfirmedBy: "supervisor",
		Text: "Use the synthetic reviewed wording when preparing the weekly garden inventory.",
	}
	if !isUserSovereignStanding(confirmed) {
		t.Fatal("supervisor-confirmed rule is not user-sovereign standing")
	}
	dst := Candidate{Text: "This is a much longer synthetic carrier text that can use a shorter confirmed fallback when the standing budget is tight."}
	sec := confirmed
	sec.Text = "Use reviewed wording."
	attachShortFallback(&dst, sec)
	if dst.FallbackShort == nil || dst.FallbackShort.Text != sec.Text {
		t.Fatalf("supervisor-confirmed short fallback was not attached: %+v", dst.FallbackShort)
	}

	ordinary := confirmed
	ordinary.ConfirmedBy = "evidence_auto"
	if isUserSovereignStanding(ordinary) {
		t.Fatal("evidence-auto rule unexpectedly became user-sovereign")
	}
	dst.FallbackShort = nil
	attachShortFallback(&dst, ordinary)
	if dst.FallbackShort != nil {
		t.Fatal("evidence-auto rule became a sovereign short fallback")
	}
}
