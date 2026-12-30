package sessioncache

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestIsMeetingRoomCwdLegacy(t *testing.T) {
	for _, tc := range []struct {
		cwd  string
		want bool
	}{
		{"/home/u/.persona/guest-meeting/550e8400-e29b-41d4-a716-446655440000", true},
		{"/home/u/.persona/guest-meeting/", false},
		{"/home/u/.persona/guest/room", false},
		{"/home/u/.persona/assistant", false},
		{"", false},
	} {
		if got := IsMeetingRoomCwd(tc.cwd); got != tc.want {
			t.Errorf("IsMeetingRoomCwd(%q) = %v, want %v", tc.cwd, got, tc.want)
		}
	}
}

func TestNormalizeLegacyOrigin(t *testing.T) {
	room := NormalizeLegacyOrigin(proto.Session{SessionID: "r", Cwd: "/state/guest-meeting/id"})
	if room.Origin != MeetingOrigin {
		t.Fatalf("origin = %q, want %q", room.Origin, MeetingOrigin)
	}
	explicit := NormalizeLegacyOrigin(proto.Session{SessionID: "r", Cwd: "/state/guest-meeting/id", Origin: "user"})
	if explicit.Origin != "user" {
		t.Fatalf("explicit origin must win, got %q", explicit.Origin)
	}
	plain := NormalizeLegacyOrigin(proto.Session{SessionID: "a", Cwd: "/assistant"})
	if plain.Origin != "" {
		t.Fatalf("ordinary session changed: %q", plain.Origin)
	}
	list := NormalizeLegacyOrigins([]proto.Session{{Cwd: "/state/guest-meeting/x"}, {Cwd: "/assistant"}})
	if list[0].Origin != MeetingOrigin || list[1].Origin != "" {
		t.Fatalf("batch normalization wrong: %+v", list)
	}
}
