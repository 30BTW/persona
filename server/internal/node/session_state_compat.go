package node

import (
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// Unmigrated installations need this until the supported restore window excludes pre-Postgres session files. A failed
// write leaves the source intact.
func (n *Node) importLegacyState() {
	legacyPath := filepath.Join(n.dir, "sessions.json")
	var send func(id string, v record.Saved) error
	if n.peer != nil {
		send = func(id string, v record.Saved) error { return n.notifyStateVer(id, v, 0, 0) }
	}
	n.state.ImportLegacy(legacyPath, send, n.logf)
}
