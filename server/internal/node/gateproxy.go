package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// gateHost is this connection as the gate proxy asks it (larkgate.Endpoint).
type gateHost struct{ n *Node }

var _ larkgate.Endpoint = gateHost{}

func (h gateHost) Policy() *execpolicy.PolicyStore   { return &h.n.policy }
func (h gateHost) ObserveTransport()                 { h.n.observeAssistantLarkTransport() }
func (h gateHost) RemoteSession(session string) bool { return h.n.isRemoteRuntimeSession(session) }
func (h gateHost) TaintConfirms(session string) bool { return h.n.taintEnforcesSession(session) }
func (h gateHost) Peer() *rpc.Peer                   { return h.n.peer }
func (h gateHost) Logf(format string, args ...any)   { h.n.logf(format, args...) }
func (h gateHost) SpendBatch(ctx context.Context, generation uint64, session string, g proto.CommandGate, c larkgate.LarkCall) (proto.LarkLetThrough, bool) {
	return h.n.matchBatch(ctx, generation, session, g, c, true)
}

// GatePolicy is assistantLark for a request at a gate's address: when the config has no such gate, or its
// address is not in its environment yet (a gate added or re-configured on the hub after the process started), the hub is
// asked again at most every larkgate.GateRefreshInterval instead of waiting out assistantLark's minute (#13540).
func (h gateHost) GatePolicy(ctx context.Context, command string) execpolicy.Snapshot {
	n := h.n
	snapshot := n.policySnapshot(ctx)
	if !larkgate.GateAddressMissing(snapshot.Config().Gates, command) || n.peer == nil {
		return snapshot
	}
	// Both the last success and the last attempt throttle it, so an outage does not call the hub on every gate request.
	if !n.policy.BeginRefresh(time.Now(), larkgate.GateRefreshInterval) {
		return snapshot
	}
	return n.pullPolicy(ctx)
}

// gateOwner has the gate proxy. A resident node has one for the process (assistantKeeper): the conversations it keeps
// from one connection to the next keep their addresses, and a call the next connection's Node lets through is the one
// they send. Otherwise it is the Node's.
func (n *Node) gateOwner() *larkgate.Gates {
	if k := n.keeper(); k != nil {
		return &k.gateProxies
	}
	return &n.gateProxies
}

// gates is the gate proxy, made at its first use. A question about a conversation goes to gateOwner().Existing().
func (n *Node) gates() *larkgate.Proxy {
	p := n.gateOwner().Use()
	// Direct callers without Serve have no logical connection to bind the proxy.
	if h := (gateHost{n}); n.logical == nil && p.Serving() != h {
		p.Serve(h)
	}
	return p
}

// runnerGateSocket serves the gate proxy over the runner's private local socket. The path goes through noderunner's
// AF_UNIX length resolution, so an over-long data directory maps to the same deterministic short root the runner and
// cleanup use.
func (n *Node) runnerGateSocket(id string) (string, func(), error) {
	socket, err := noderunner.GatePath(n.dir, id)
	if err != nil {
		return "", nil, err
	}
	closeGate, err := n.gates().ListenUnix(socket)
	if err != nil {
		return "", nil, err
	}
	return socket, closeGate, nil
}
