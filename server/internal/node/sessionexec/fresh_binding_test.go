package sessionexec

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestFreshBindingMayHaveDelivered(t *testing.T) {
	const (
		id     = "0d000000-0000-4000-8000-00000000000b"
		paneID = "w1:p1"
	)
	for _, tc := range []struct {
		name   string
		fresh  *proto.Session
		sameID bool
		want   bool
	}{
		{"same id expected", &proto.Session{SessionID: id, PaneID: paneID}, true, false},
		{"new id expected", &proto.Session{SessionID: "new-thread", PaneID: paneID}, false, false},
		{"nil session", nil, false, true},
		{"wrong pane", &proto.Session{SessionID: "new-thread", PaneID: "w1:p9"}, false, true},
		{"old id when a new id is expected", &proto.Session{SessionID: id, PaneID: paneID}, false, true},
		{"new id when the same id is expected", &proto.Session{SessionID: "new", PaneID: paneID}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := FreshBindingError(tc.fresh, paneID, id, tc.sameID)
			if got := MaybeDelivered(err); got != tc.want {
				t.Fatalf("MaybeDelivered(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}
