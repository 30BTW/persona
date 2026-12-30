package curate

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func mergeApprovalRule(id string) *ledger.LedgerRule {
	return &ledger.LedgerRule{
		ID: id, Kind: ledger.KindRule, Status: ledger.StatusActive, Scope: "global",
		Text: "Synthetic proposal merge wording for " + id,
	}
}

func newMergeApprovalCurator(t *testing.T, keep, drop *ledger.LedgerRule) *Curator {
	t.Helper()
	c, _ := newCurator(t, nil, "active")
	s := ledger.NewState()
	s.Rules[keep.ID] = keep
	s.Rules[drop.ID] = drop
	if err := ledger.SaveState(c.St.Dir, s); err != nil {
		t.Fatal(err)
	}
	return c
}

func approvedMergeProposal(t *testing.T, keepID, dropID string) *store.Proposal {
	t.Helper()
	raw, err := json.Marshal(Change{
		RuleID: keepID, Action: "merge", MergeRules: []string{dropID},
		TargetText: "Synthetic user-approved merged wording",
	})
	if err != nil {
		t.Fatal(err)
	}
	return &store.Proposal{ID: "proposal-merge-synthetic", Kind: "rule_reconcile", Change: raw}
}

func TestUserApprovedMergeProposalMovesSupervisorDecidedRules(t *testing.T) {
	for _, tc := range []struct {
		name      string
		keepOwned bool
		dropOwned bool
	}{
		{name: "keep-owned", keepOwned: true},
		{name: "drop-owned", dropOwned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keep := mergeApprovalRule("lr-approval-keep")
			drop := mergeApprovalRule("lr-approval-drop")
			if tc.keepOwned {
				keep.SupervisorDecidedAt = "2026-12-30T00:00:00Z"
			}
			if tc.dropOwned {
				drop.SupervisorDecidedAt = "2026-12-30T00:00:00Z"
			}
			c := newMergeApprovalCurator(t, keep, drop)
			p := approvedMergeProposal(t, keep.ID, drop.ID)
			if _, err := c.apply(context.Background(), p, "accept", false, "synthetic-run", true); err != nil {
				t.Fatal(err)
			}
			if p.Status != "accepted" {
				t.Fatalf("proposal status=%q", p.Status)
			}
			got := c.loadLedger()
			if got.Rules[drop.ID].Status != ledger.StatusRetired || got.Rules[drop.ID].MergedInto != keep.ID {
				t.Fatalf("owned drop was not merged: %+v", got.Rules[drop.ID])
			}
			if got.Rules[keep.ID].SupervisorDecidedAt != "" {
				t.Fatalf("user-approved merge left keep decided_at=%q", got.Rules[keep.ID].SupervisorDecidedAt)
			}
		})
	}
}

func TestAutomaticMergeStillSkipsSupervisorDecidedRules(t *testing.T) {
	for _, tc := range []struct {
		name      string
		keepOwned bool
		dropOwned bool
	}{
		{name: "keep-owned", keepOwned: true},
		{name: "drop-owned", dropOwned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keep := mergeApprovalRule("lr-automatic-keep")
			drop := mergeApprovalRule("lr-automatic-drop")
			if tc.keepOwned {
				keep.SupervisorDecidedAt = "2026-12-30T00:00:00Z"
			}
			if tc.dropOwned {
				drop.SupervisorDecidedAt = "2026-12-30T00:00:00Z"
			}
			s := ledger.NewState()
			s.Rules[keep.ID] = keep
			s.Rules[drop.ID] = drop
			if err := s.MergeRules(keep.ID, []string{drop.ID}, "Automatic merged wording", "", "", nil, "2026-12-30"); err != nil {
				t.Fatal(err)
			}
			if keep.Status != ledger.StatusActive || keep.MergedInto != "" ||
				drop.Status != ledger.StatusActive || drop.MergedInto != "" {
				t.Fatalf("automatic merge moved owned rules: keep=%+v drop=%+v", keep, drop)
			}
		})
	}
}
