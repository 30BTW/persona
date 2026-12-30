package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
)

func codexChecklistTurn(turn, active, ended string) bool {
	return codexdaemon.ChecklistTurn(turn, active, ended)
}

func (n *Node) notifyCodex() {
	if n.codices == nil {
		return
	}
	select {
	case n.codices.kick <- struct{}{}:
	default:
	}
}

func (n *Node) publishCodex(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.codices.kick:
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		for len(n.codices.kick) > 0 {
			<-n.codices.kick
		}
		n.notifySessions()
	}
}

// remoteEventItem keeps the node call-site name; the typed item and its
// envelope UnmarshalJSON live in codexdaemon.
type remoteEventItem = codexdaemon.RemoteEventItem
