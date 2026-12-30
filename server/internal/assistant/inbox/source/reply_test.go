package source_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
)

// SettledAtOrAfter compares decimal conversation positions numerically (unequal lengths included) and matches
// non-numeric positions (message/reaction IDs) only on exact equality.
func TestSettledAtOrAfterBoundaries(t *testing.T) {
	for _, tc := range []struct {
		settledOf, pos string
		want           bool
	}{
		{"10", "9", true},
		{"9", "10", false},
		{"100", "99", true},
		{"10", "10", true},
		{"om_abc", "om_abc", true},
		{"om_abc", "om_abd", false},
		{"reaction:m1:OK", "reaction:m1:OK", true},
		{"reaction:m1:OK", "reaction:m1:THUMBSUP", false},
		{"", "10", false},
		{"10", "", false},
	} {
		if got := source.SettledAtOrAfter(tc.settledOf, tc.pos); got != tc.want {
			t.Errorf("source.SettledAtOrAfter(%q, %q) = %v, want %v", tc.settledOf, tc.pos, got, tc.want)
		}
	}
}
