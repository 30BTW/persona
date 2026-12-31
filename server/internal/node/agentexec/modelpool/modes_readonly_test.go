package modelpool

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReadonlyModeEchoRequiresRecognizedLock(t *testing.T) {
	for _, mode := range []string{proto.ModeBypass, "auto", "acceptEdits", "unknown"} {
		if ReadonlyModeAllowed(mode, mode, false) || ReadonlyModesReplyAllowed("", mode, mode) {
			t.Errorf("matching %q values cannot establish a read-only mode", mode)
		}
	}
}

// An update of the effort alone may come back with no mode or with the one the session is locked in, and nothing else.
func TestReadonlyModesReplyMatchesLauncher(t *testing.T) {
	for _, locked := range []string{proto.ModePlan, proto.ModeDefault} {
		for _, reply := range []string{"", proto.ModePlan, proto.ModeDefault, proto.ModeBypass, "unknown"} {
			if got, want := ReadonlyModesReplyAllowed("", reply, locked), reply == "" || reply == locked; got != want {
				t.Errorf("locked=%q reply=%q allowed=%t, want %t", locked, reply, got, want)
			}
			if ReadonlyModesReplyAllowed(proto.ModeDefault, reply, locked) {
				t.Errorf("locked=%q reply=%q: a request that names a mode was allowed", locked, reply)
			}
		}
	}
}
