package record

import "testing"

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

func TestShouldStampStartedAt(t *testing.T) {
	if !ShouldStampStartedAt(true, true) {
		t.Fatal("explicit missing start must be stamped")
	}
	if ShouldStampStartedAt(false, true) {
		t.Fatal("ordinary deletion must not stamp")
	}
	if ShouldStampStartedAt(true, false) {
		t.Fatal("existing start must be kept")
	}
}
