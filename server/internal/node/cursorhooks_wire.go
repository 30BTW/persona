package node

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
)

func (n *Node) cursorHooksFile() string {
	return cursor.HooksFile(n.home)
}

func (n *Node) cursorInstalled() bool {
	return cursor.Installed(n.home)
}

func (n *Node) cursorHooksOptedOut() bool {
	return cursor.HooksOptedOut(n.dir)
}

func (n *Node) hasCursorLauncher() bool {
	for _, l := range n.managed.CatalogEntries() {
		if l.AgentType() == cursorAgent {
			return true
		}
	}
	return false
}

func (n *Node) cursorEnabled() bool {
	return n.cursor.on.Load() || n.hasCursorLauncher()
}

func (n *Node) ensureCursorHooks() {
	if !n.cursorEnabled() || !n.cursorInstalled() {
		return
	}
	n.ensureCursorHooksForLaunch()
}

func (n *Node) ensureCursorHooksAsync() {
	if n.sessionScope != nil || n.dir == "" || n.bin == "" || !n.cursorEnabled() || !n.cursorInstalled() || n.cursorHooksOptedOut() {
		return
	}
	n.cursor.hooksWait.Add(1)
	go func() {
		defer n.cursor.hooksWait.Done()
		n.ensureCursorHooks()
	}()
}

func (n *Node) ensureCursorHooksForLaunch() {
	if n.sessionScope != nil || n.dir == "" || n.bin == "" || n.cursorHooksOptedOut() {
		return
	}
	n.cursor.hooksMu.Lock()
	defer n.cursor.hooksMu.Unlock()
	if n.cursorHooksOptedOut() {
		return
	}
	path := n.cursorHooksFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	switch changed, err := cursor.EditHooks(path, cursor.HooksWanted(n.bin, n.dir, n.home)); {
	case err != nil:
		n.logf("cursor hooks (%s): %v", path, err)
	case changed:
		n.logf("cursor hooks installed in %s", path)
	}
}
