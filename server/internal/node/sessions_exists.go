package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

const sessionProbeInventoryMaxAge = sessionexec.SessionProbeInventoryMaxAge

func init() {
	nodeRPC(devicewire.MethodSessionsExists, (*Node).sessionsExists)
}

// probeList is the list last published and when; neither is written once kept.
func (n *Node) probeList() ([]proto.Session, time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.sessionProbeList, n.sessionProbeAt
}

func (n *Node) sessionsExists(ctx context.Context, p devicewire.SessionsExistsParams) (devicewire.SessionsExistsReply, error) {
	var none devicewire.SessionsExistsReply
	if p.SessionID == "" {
		return none, errors.New("sessions.exists: session_id is required")
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	list, at := n.probeList()
	if !sessionexec.FreshProbeInventory(at, time.Now()) {
		return none, errors.New("sessions.exists: fresh session inventory unavailable")
	}
	if sessionexec.InventoryContains(list, string(p.SessionID)) {
		return devicewire.SessionsExistsReply{Exists: true}, nil
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	return devicewire.SessionsExistsReply{Exists: false}, nil
}
