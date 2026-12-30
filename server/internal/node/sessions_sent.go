package node

import (
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// onSessionsResync takes the manager's sessions.resync: a patch did not apply to its copy, so the whole list goes
// now.
func (n *Node) onSessionsResync(event string) bool {
	if event != nodeproto.EventSessionsResync {
		return false
	}
	n.sent.Reset()
	n.notifySessionsSoon()
	return true
}
