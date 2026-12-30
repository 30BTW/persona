package ledger

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestComputeRulePrivacyTierUsesSupervisorDecisionOwnership(t *testing.T) {
	r := dispLedgerRule("rule-privacy", StatusActive)
	r.SupervisorDecidedAt = "2026-12-30T00:00:00Z"
	r.EvidenceIDs = []string{"missing-evidence"}
	lookup := func(string) (entry.PrivacyTier, entry.SourceKind) {
		return entry.PrivacyWorkOrGeneral, entry.SourceNormal
	}
	tier, reason := ComputeRulePrivacyTier(r, lookup, 1, nil)
	if tier != entry.PrivacyWorkOrGeneral || reason == "backing:unknown" {
		t.Fatalf("supervisor decision did not use user-owned privacy mode: tier=%v reason=%q", tier, reason)
	}
}

func TestUserActionsClearSupervisorDecision(t *testing.T) {
	for _, action := range []string{"confirm", "promote", "edit", "demote", "step-down", "restore"} {
		t.Run(action, func(t *testing.T) {
			r := dispLedgerRule("rule-user", StatusActive)
			r.SupervisorDecidedAt = "2026-12-30T00:00:00Z"
			s := dispLedgerState(r)
			var ok bool
			switch action {
			case "confirm":
				ok = s.ConfirmRule(r.ID, "user", "2026-12-30", false)
			case "promote":
				ok = s.PromoteHard(r.ID, HardUserConfirmed, "2026-12-30")
			case "edit":
				ok = s.EditRuleText(r.ID, "Synthetic user edit", "2026-12-30")
			case "demote":
				ok = s.DemoteRule(r.ID, "2026-12-30")
			case "step-down":
				r.Status = StatusHard
				ok = s.StepDownHard(r.ID, "2026-12-30")
			case "restore":
				r.Status = StatusRetired
				_, ok = s.RestoreRetiredRule(r.ID, StatusActive, "user", "2026-12-30")
			}
			if !ok || r.SupervisorDecidedAt != "" {
				t.Fatalf("user action %s ok=%v decided_at=%q", action, ok, r.SupervisorDecidedAt)
			}
		})
	}
}

func TestEvaluateCountersOnlyProposesForSupervisorDecision(t *testing.T) {
	r := dispLedgerRule("rule-counter", StatusActive)
	r.SupervisorDecidedAt = "2026-12-30T00:00:00Z"
	r.CounterCount = 3
	r.CounterDays = []string{"2026-12-29"}
	for i := 0; i < 3; i++ {
		r.CounterEvents = append(r.CounterEvents, SightingEvent{ID: "counter-" + string(rune('a'+i)), Day: "2026-12-29"})
	}
	demoted, proposal := EvaluateCounters(r, []string{"2026-12-29"}, "2026-12-30")
	if demoted || r.Status != StatusActive || proposal == nil || proposal.Kind != PropRuleReconcile {
		t.Fatalf("supervisor counters demoted rule: demoted=%v status=%s proposal=%+v", demoted, r.Status, proposal)
	}
}
