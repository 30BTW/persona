package node

import (
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/proto"
	"maps"
	"slices"
)

func (n *Node) switchSourcesQuiet() bool {
	if n.codices == nil || n.runtimes == nil || n.state == nil || n.state.isLoading() || n.sessionScope != nil ||
		n.listIncomplete.Load() || !n.canPublishSessionList() || AssistantsBusy() {
		return false
	}
	select {
	case <-n.stateReady:
	default:
		return false
	}
	n.starts.mu.Lock()
	for _, r := range n.starts.m {
		if r.ended.IsZero() {
			n.starts.mu.Unlock()
			return false
		}
	}
	n.starts.mu.Unlock()
	n.mu.Lock()
	quiet := len(n.codexStarting) == 0
	n.mu.Unlock()
	return quiet && n.runtimes.switchQuiet()
}

func (b *runtimeRegistry) switchQuiet() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, turn := range b.agyWork {
		if turn.inFlight != 0 || turn.active {
			return false
		}
	}
	for _, c := range b.conns {
		c.mu.Lock()
		peer := c.peer
		ok := c.ready && c.sessionsListed && !c.superseded && peer != nil && !slices.ContainsFunc(c.sessions, proto.BlocksPlannedSwitch)
		c.mu.Unlock()
		if !ok || c.quarantined() || peer.Pending() != 0 {
			return false
		}
		select {
		case <-peer.Done():
			return false
		default:
		}
	}
	return true
}

// verifySwitchIdle checks native sources separately from the visible list.
// Neither a filtered display nor a grace-period Codex snapshot can attest idle.
func (n *Node) verifySwitchIdle(ctx context.Context) bool {
	if !n.switchSourcesQuiet() {
		return false
	}
	gen := n.outsideListGen.Load()
	if err := n.refreshHostInventory(ctx, true); err != nil && !errors.Is(err, errNoHost) {
		return false
	}
	pass := newCodexListPass()
	rows := n.sessionListIn(ctx, false, pass)
	if ctx.Err() != nil || n.sessionListIncomplete(pass, false) || len(pass.refreshingHomes) > 0 || len(pass.unavailable) > 0 ||
		slices.ContainsFunc(rows, proto.BlocksPlannedSwitch) {
		return false
	}
	r := n.codices
	r.mu.Lock()
	servers := maps.Clone(r.remotes)
	cfg := cloneCodexConfig(r.config)
	r.mu.Unlock()
	if len(servers) != len(cfg.Servers) {
		return false
	}
	for _, spec := range cfg.Servers {
		c := servers[spec.ID]
		if c == nil || c.spec != spec || ctx.Err() != nil {
			return false
		}
		facts, err := c.observeUpdateThreads(ctx)
		if err != nil {
			return false
		}
		for _, t := range facts.Threads {
			if t.Status != proto.StatusIdle || t.PendingInteractions != 0 || t.BackgroundTerminals != 0 {
				return false
			}
		}
	}
	for _, home := range n.codexRolloutHomes("") {
		if ctx.Err() != nil || n.codexHomeStalled(home) {
			return false
		}
		if !n.codexHomeKnownAbsent(home) && n.codexHomeHasActiveTurn(home) {
			return false
		}
	}
	b := n.runtimes
	b.mu.Lock()
	conns := maps.Clone(b.conns)
	b.mu.Unlock()
	for _, c := range conns {
		var reply struct {
			Idle bool `json:"idle"`
		}
		c.mu.Lock()
		peer, ready := c.peer, c.ready && c.sessionsListed
		c.mu.Unlock()
		if !ready || peer == nil || ctx.Err() != nil || peer.Call(ctx, "runtime.check_idle", struct{}{}, &reply) != nil || !reply.Idle {
			return false
		}
		c.mu.Lock()
		unchanged := peer == c.peer
		c.mu.Unlock()
		if !unchanged {
			return false
		}
	}
	b.mu.Lock()
	same := maps.Equal(conns, b.conns)
	b.mu.Unlock()
	r.mu.Lock()
	same = same && maps.Equal(servers, r.remotes) && slices.Equal(cfg.Homes, r.config.Homes) && slices.Equal(cfg.Servers, r.config.Servers)
	r.mu.Unlock()
	return same && ctx.Err() == nil && n.outsideListGen.Load() == gen && !n.sessionListIncomplete(pass, false) && n.switchSourcesQuiet()
}
