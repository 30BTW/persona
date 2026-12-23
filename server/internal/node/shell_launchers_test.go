package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// shellLaunchers sets the login shell's launcher list the node has from a minute ago.
func shellLaunchers(t *testing.T, names ...string) {
	t.Helper()
	list := make([]proto.Launcher, 0, len(names))
	for _, name := range names {
		list = append(list, proto.Launcher{Name: name})
	}
	shellLaunchersOf(t, list...)
}

// ensureTestShellLaunchers prevents herdr/codex fixtures from scanning the host's login shell when unset.
func ensureTestShellLaunchers(t *testing.T) {
	t.Helper()
	launcherCache.Lock()
	loaded := !launcherCache.at.IsZero() && launcherCache.rc == ""
	launcherCache.Unlock()
	if !loaded {
		shellLaunchers(t)
	}
}
