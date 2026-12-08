package reviewgate

import "testing"

func TestCanCloseSpaceConsumedReadonly(t *testing.T) {
	cases := []struct {
		name                                string
		origin, inSpace, readonly, evidence bool
		want                                bool
	}{
		{"space dispatcher consumed readonly with evidence", true, true, true, true, true},
		{"main conversation keeps the owner result gate", true, false, true, true, false},
		{"ordinary conversation keeps the owner result gate", true, false, true, true, false},
		{"reviewer is not the dispatching origin", false, true, true, true, false},
		{"writable task is not on this path", true, true, false, true, false},
		{"no review evidence recorded", true, true, true, false, false},
		{"zero facts refuse", false, false, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanCloseSpaceConsumedReadonly(tc.origin, tc.inSpace, tc.readonly, tc.evidence); got != tc.want {
				t.Fatalf("CanCloseSpaceConsumedReadonly(%v,%v,%v,%v) = %v, want %v",
					tc.origin, tc.inSpace, tc.readonly, tc.evidence, got, tc.want)
			}
		})
	}
}

func TestCanCloseSpaceReadonlyResult(t *testing.T) {
	cases := []struct {
		name                      string
		space                     string
		inSpace, origin, readonly bool
		reason, note              string
		want                      bool
	}{
		{"space origin readonly with reason", "trip", true, true, true, "verified", "", true},
		{"evidence in note", "trip", true, true, true, "", "checked", true},
		{"blank space refuses", "   ", true, true, true, "ok", "", false},
		{"not a space track", "trip", false, true, true, "ok", "", false},
		{"reviewer not origin", "trip", true, false, true, "ok", "", false},
		{"writable task", "trip", true, true, false, "ok", "", false},
		{"no evidence", "trip", true, true, true, "  ", "", false},
		{"empty everything", "", false, false, false, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanCloseSpaceReadonlyResult(tc.space, tc.inSpace, tc.origin, tc.readonly, tc.reason, tc.note); got != tc.want {
				t.Fatalf("CanCloseSpaceReadonlyResult = %v, want %v", got, tc.want)
			}
		})
	}
}
