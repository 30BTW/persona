package toolbudget

import (
	"encoding/json"
	"testing"
)

// Each budget has its own default and range. A saved value out of range reads as the default, and a request with one is
// refused.
func TestBudgetDefaultsAndRanges(t *testing.T) {
	for _, tc := range []struct {
		name        string
		def, lo, hi int
	}{
		{StartupKey, 20_000, 1024, 128_000},
		{DiscoveryKey, 40_000, 1024, 128_000},
		{SkillSummaryKey, 8 << 10, 1024, 32 << 10},
		{SkillSummaryItemKey, 2 << 10, 256, 8 << 10},
	} {
		var unset Settings
		if unset.Bytes(tc.name) != tc.def || unset.Check() != nil || unset.Sent() || unset.Surface() != nil {
			t.Errorf("%s unset = %d, want %d and nothing sent", tc.name, unset.Bytes(tc.name), tc.def)
		}
		for n, want := range map[int]int{tc.lo: tc.lo, tc.hi: tc.hi, tc.lo - 1: tc.def, tc.hi + 1: tc.def, 0: tc.def, -1: tc.def} {
			var s Settings
			s.SetBytes(tc.name, n)
			if s.Bytes(tc.name) != want || (s.Check() == nil) != (n == want) || !s.Sent() {
				t.Errorf("%s saved as %d = %d, check %v; want %d", tc.name, n, s.Bytes(tc.name), s.Check(), want)
			}
		}
	}
}

// A request changes the budgets it carries and leaves the others.
func TestApplyKeepsUnsentBudgets(t *testing.T) {
	var s, patch Settings
	s.SetBytes(StartupKey, 12_000)
	if err := json.Unmarshal([]byte(`{"pinned_skill_summary_bytes":4096}`), &patch); err != nil {
		t.Fatal(err)
	}
	s.Apply(patch)
	raw, err := json.Marshal(s)
	if want := `{"tool_startup_budget_bytes":12000,"pinned_skill_summary_bytes":4096}`; err != nil || string(raw) != want {
		t.Fatalf("saved %s, %v; want %s", raw, err, want)
	}
}
