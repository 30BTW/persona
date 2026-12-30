package store

import "testing"

func TestFastSeenKeyRetainedKeepsAdjacentDays(t *testing.T) {
	const day = "2026-11-10"
	for _, tc := range []struct {
		key  string
		want bool
	}{
		{"chats/persona-a@2026-11-09", true},
		{"chats/persona-a@2026-11-10", true},
		{"chats/persona-a@2026-11-11", true},
		{"@reads@2026-11-09", true},
		{"chats/persona-a@2026-11-08", false},
		{"chats/persona-a@2026-11-12", false},
		{"@control", true},
	} {
		if got := FastSeenKeyRetained(tc.key, day); got != tc.want {
			t.Errorf("FastSeenKeyRetained(%q, %q) = %t, want %t", tc.key, day, got, tc.want)
		}
	}
}
