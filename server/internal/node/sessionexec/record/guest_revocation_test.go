package record

import (
	"testing"
	"time"
)

func TestGuestRevocationKindPrecedence(t *testing.T) {
	if got := GuestRevocationKind(true, "meeting", "other", "revoked"); got != "meeting" {
		t.Fatalf("explicit kind = %q, want meeting", got)
	}
	if got := GuestRevocationKind(false, "", "other", "meeting"); got != "other" {
		t.Fatalf("ordinary kind = %q, want other", got)
	}
	if got := GuestRevocationKind(false, "", "", "meeting"); got != "meeting" {
		t.Fatalf("previous kind = %q, want meeting", got)
	}
	if got := GuestRevocationKind(true, "", "", "revoked"); got != "" {
		t.Fatalf("generic-only kind = %q, want empty", got)
	}
}

func TestGuestRevocationCwdPrecedence(t *testing.T) {
	if got := GuestRevocationCwd(true, " /new ", "/old", "/prev"); got != "/new" {
		t.Fatalf("explicit cwd = %q", got)
	}
	if got := GuestRevocationCwd(true, "", "/old", "/prev"); got != "/old" {
		t.Fatalf("row cwd = %q", got)
	}
	if got := GuestRevocationCwd(false, "", "/old", "/prev"); got != "/old" {
		t.Fatalf("ordinary row cwd = %q", got)
	}
	if got := GuestRevocationCwd(false, "", "", "/prev"); got != "/prev" {
		t.Fatalf("previous cwd = %q", got)
	}
}

func TestGuestRevocationRoomKind(t *testing.T) {
	if got := GuestRevocationRoomKind("meeting", "other"); got != "meeting" {
		t.Fatalf("previous room kind = %q", got)
	}
	if got := GuestRevocationRoomKind("revoked", "other"); got != "other" {
		t.Fatalf("current kind = %q", got)
	}
	if got := GuestRevocationRoomKind("", ""); got != "meeting" {
		t.Fatalf("fallback = %q, want meeting", got)
	}
}

// Only an explicit revocation gives a tombstone a start time it lacks.
func TestRevocationStampsAMissingStart(t *testing.T) {
	started := time.Unix(9, 0).UTC()
	for _, tc := range []struct {
		name    string
		row     wireRow
		remove  func(s *Store)
		stamped bool
	}{
		{"explicit, missing start", wireRow{GuestKind: "g"}, func(s *Store) { s.RevokeGuest("s", "", "") }, true},
		{"ordinary deletion", wireRow{GuestKind: "g"}, func(s *Store) { s.AbandonStart("s") }, false},
		{"explicit, existing start", wireRow{GuestKind: "g", StartedAt: started}, func(s *Store) { s.RevokeGuest("s", "", "") }, false},
	} {
		s, sent := testStore(map[string]wireRow{"s": tc.row}), wireRow{}
		s.Connect(func(_ string, v Saved) { sent = encodeRow(v.saved) }, nil)
		tc.remove(s)
		if got := !sent.StartedAt.Equal(tc.row.StartedAt); got != tc.stamped || sent.Guest == nil {
			t.Errorf("%s: stamped %v, sent %+v", tc.name, got, sent)
		}
	}
}
