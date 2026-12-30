package main

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func TestRecallSourcesUseSharedSupervisorConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		confirmedBy string
		want        bool
	}{
		{name: "supervisor", confirmedBy: "supervisor", want: true},
		{name: "evidence-auto", confirmedBy: "evidence_auto", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := dispRule("rule-recall-confirmation", ledger.StatusActive)
			r.Origin = ledger.OriginExtracted
			r.ConfirmedBy = tc.confirmedBy
			s := ledger.NewState()
			s.Rules[r.ID] = r
			sources := recallSourcesFromLedger(s, nil)
			if len(sources) != 1 || sources[0].Confirmed != tc.want {
				t.Fatalf("recall sources=%+v, want confirmed=%v", sources, tc.want)
			}
		})
	}
}
