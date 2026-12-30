package ledger

import "testing"

func intersectionState(ruleIDs, correctionIDs []string, targets ...string) *DispositionState {
	d := &DispositionState{CorrectionIDs: correctionIDs, LedgerRefWrites: map[string]string{}}
	for _, id := range ruleIDs {
		d.Rules = append(d.Rules, DispositionRule{ID: id})
	}
	for i, target := range targets {
		d.LedgerRefWrites[string(rune('a'+i))] = target
	}
	return d
}

func TestDispositionsIntersectByRulesCorrectionsAndRefs(t *testing.T) {
	tests := []struct {
		name string
		a, b *DispositionState
	}{
		{"rules", intersectionState([]string{"rule-r1"}, nil), intersectionState([]string{"rule-r1"}, nil)},
		{"corrections", intersectionState(nil, []string{"entry-a"}), intersectionState(nil, []string{"entry-a"})},
		{"ref targets", intersectionState(nil, nil, "rule-r1"), intersectionState(nil, nil, "rule-r1")},
		{"a ref to b rule", intersectionState(nil, nil, "rule-r1"), intersectionState([]string{"rule-r1"}, nil)},
		{"b ref to a rule", intersectionState([]string{"rule-r1"}, nil), intersectionState(nil, nil, "rule-r1")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if !dispositionsIntersect(tc.a, tc.b) {
				t.Fatalf("expected intersection for %s", tc.name)
			}
		})
	}
	if dispositionsIntersect(intersectionState([]string{"rule-r1"}, []string{"entry-a"}, "rule-r1"),
		intersectionState([]string{"rule-r2"}, []string{"entry-b"}, "rule-r2")) {
		t.Fatal("disjoint batches reported an intersection")
	}
}
