package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRestoreSavedAsideParent(t *testing.T) {
	for _, tc := range []struct {
		name, origin, ref, existing, want string
		assistant                         bool
	}{
		{"saved side", OriginAside, "parent", "", "parent", true},
		{"promoted side", OriginUser, "", "", "", true},
		{"ordinary conversation", OriginUser, "parent", "", "", true},
		{"self link", OriginAside, "side", "", "", true},
		{"existing parent", OriginAside, "parent", "known", "known", true},
		{"agent", OriginAside, "parent", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := proto.Session{SessionID: "side", Assistant: tc.assistant, Origin: tc.origin, OriginRef: tc.ref}
			row.SetParentAgentID(tc.existing)
			restoreAsideParent(&row)
			if got := row.ParentAgentID(); got != tc.want {
				t.Fatalf("parent=%q, want %q", got, tc.want)
			}
		})
	}
}
