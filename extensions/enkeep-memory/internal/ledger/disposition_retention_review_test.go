package ledger

import (
	"fmt"
	"testing"
)

func TestDispositionOpsSurviveOrdinaryRetentionAndStayOutOfRecentUndo(t *testing.T) {
	for _, tc := range []struct {
		name          string
		undoneAt      string
		allowFallback bool
	}{
		{"undone-priority", "done", false},
		{"active-fallback", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewState()
			for i := 0; i <= MaxRetirementOps; i++ {
				s.RetirementOps = append(s.RetirementOps, RetirementOperation{
					ID: fmt.Sprintf("disp-%d", i), Kind: DispositionKind, UndoneAt: tc.undoneAt,
					Disposition: &DispositionState{CorrectionIDs: []string{"i-synthetic"}},
				})
			}
			s.pruneRetirementOpsExcept("", tc.allowFallback)
			if len(s.RetirementOps) != MaxRetirementOps+1 {
				t.Fatalf("disposition-only history was pruned: %d", len(s.RetirementOps))
			}
			if _, ok := s.DispositionOperation("disp-0"); !ok {
				t.Fatal("oldest disposition was removed by ordinary retention")
			}
			for i := range s.RetirementOps {
				s.RetirementOps[i].UndoneAt = ""
			}
			for _, op := range s.RecentUndoableRetirementOps(MaxRetirementOps) {
				if op.Kind == DispositionKind {
					t.Fatal("disposition appeared in ordinary recent-undo list")
				}
			}
		})
	}
}
