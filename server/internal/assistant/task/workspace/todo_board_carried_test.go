package workspace

import "testing"

func TestViewCarriedByParent(t *testing.T) {
	cases := []struct {
		name            string
		partOf, id      string
		parentUnclosed  bool
		parentCanonical bool
		childNeedsYou   bool
		outsideDecision bool
		want            bool
	}{
		{name: "open parent carries a step", partOf: "p", id: "c", parentUnclosed: true, want: true},
		{name: "closed parent does not carry", partOf: "p", id: "c", parentUnclosed: false, want: false},
		{name: "step without parent is not carried", partOf: "", id: "c", parentUnclosed: true, want: false},
		{name: "self parent is not carried", partOf: "c", id: "c", parentUnclosed: true, want: false},
		{name: "outside decision keeps its count", partOf: "p", id: "c", parentUnclosed: true, outsideDecision: true, want: false},
		{name: "canonical parent leaves its Needs-you child on its row", partOf: "p", id: "c", parentUnclosed: true, parentCanonical: true, childNeedsYou: true, want: false},
		{name: "canonical parent still carries a non-Needs-you child", partOf: "p", id: "c", parentUnclosed: true, parentCanonical: true, want: true},
		{name: "legacy parent carries its Needs-you child", partOf: "p", id: "c", parentUnclosed: true, parentCanonical: false, childNeedsYou: true, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ViewCarriedByParent(tc.partOf, tc.id, tc.parentUnclosed, tc.parentCanonical, tc.childNeedsYou, tc.outsideDecision)
			if got != tc.want {
				t.Errorf("ViewCarriedByParent(%q, %q, %v, %v, %v, %v) = %v, want %v",
					tc.partOf, tc.id, tc.parentUnclosed, tc.parentCanonical, tc.childNeedsYou, tc.outsideDecision, got, tc.want)
			}
		})
	}
}
