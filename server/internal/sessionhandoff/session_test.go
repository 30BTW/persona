package sessionhandoff_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhandoff"
)

func TestSessionHandoffLegacyTarget(t *testing.T) {
	agent := proto.Session{Cwd: "/project", Launcher: "custom", Agent: "claude", SpaceKind: "herdr"}
	side := proto.Session{Assistant: true, Space: "research"}
	for _, before := range []proto.Session{agent, side} {
		after := before
		after.Title = "renamed"
		if !sessionhandoff.SameTarget(&before, &after) {
			t.Fatal("a title update invalidated the source")
		}
		if before.Assistant {
			after.Space = "other"
		} else {
			after.Launcher = "other"
		}
		if sessionhandoff.SameTarget(&before, &after) {
			t.Fatal("accepted a changed launch target")
		}
	}
	if sessionhandoff.SameTarget(&agent, &side) || sessionhandoff.SameTarget(&side, &agent) {
		t.Fatal("accepted a change of conversation kind")
	}
}
