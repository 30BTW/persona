package supervisepure

import "testing"

func TestRepeatedIncompleteStopBoundedThreshold(t *testing.T) {
	for _, tc := range []struct {
		round int
		want  bool
	}{
		{0, false},
		{1, false},
		{2, true},
		{3, true},
	} {
		if got := RepeatedIncompleteStop(tc.round); got != tc.want {
			t.Fatalf("RepeatedIncompleteStop(%d) = %v, want %v", tc.round, got, tc.want)
		}
	}
}
