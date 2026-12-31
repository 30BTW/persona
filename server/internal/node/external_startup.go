package node

import (
	"context"
	"sync"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// externalStarts holds only pending sends. Stop cancels the current generation before waiting for the typing lock;
// sends registered afterwards are a new user operation and are not canceled by an older Stop or deferred cleanup.
type externalStarts struct {
	mu      sync.Mutex
	pending map[string]map[*externalStartup]struct{}
}

type externalStartup struct {
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	// kill ends the adapter this startup launched while it has not detached yet (nil: none launched): the hosted
	// adapter's child through its runner, or a directly started one's process group.
	kill func()
	// detached is the atomic handoff from initialization to a live conversation. Cancellation after that handoff must
	// not kill a process simply because the RPC that started it ended.
	detached bool
}

type externalStartupKey struct{}

func (n *Node) beginExternalStartup(ctx context.Context, id string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	s := &externalStartup{ctx: ctx, cancel: cancel}
	n.externalStarts.mu.Lock()
	if n.externalStarts.pending == nil {
		n.externalStarts.pending = map[string]map[*externalStartup]struct{}{}
	}
	if n.externalStarts.pending[id] == nil {
		n.externalStarts.pending[id] = map[*externalStartup]struct{}{}
	}
	n.externalStarts.pending[id][s] = struct{}{}
	n.externalStarts.mu.Unlock()
	watch := context.AfterFunc(ctx, s.killPending)
	return context.WithValue(ctx, externalStartupKey{}, s), func() {
		n.externalStarts.mu.Lock()
		delete(n.externalStarts.pending[id], s)
		if len(n.externalStarts.pending[id]) == 0 {
			delete(n.externalStarts.pending, id)
		}
		n.externalStarts.mu.Unlock()
		cancel()
		s.killPending()
		watch()
	}
}

func (r *externalStarts) has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pending[id]) > 0
}

func (n *Node) cancelExternalStartups(id string) {
	n.externalStarts.mu.Lock()
	pending := make([]*externalStartup, 0, len(n.externalStarts.pending[id]))
	for s := range n.externalStarts.pending[id] {
		pending = append(pending, s)
	}
	n.externalStarts.mu.Unlock()
	for _, s := range pending {
		s.cancel()
	}
}

func externalStartupOf(ctx context.Context) *externalStartup {
	s, _ := ctx.Value(externalStartupKey{}).(*externalStartup)
	return s
}

// externalHosting is a start of an external adapter in the stdio session host: the runner the caller prepared, as for
// every runner-hosted conversation, runs it, so the adapter outlives this node process and a hot exit hands it over like
// any runner (runtime external:<adapter id>, adapter state externalAdapterState). Until the conversation is live
// (finishExternalStartup), a cancelled startup kills it.
type externalHosting struct {
	target  externalAdapterTarget
	startup *externalStartup // nil: nobody can cancel it
}

func (n *Node) hostExternal(ctx context.Context, runner *nodeassistant.Runner, id, launcher string) (*externalHosting, error) {
	target, ok := n.external.Lookup(launcher)
	if !ok {
		return nil, nodeassistant.ExternalRefusal(ctx, "adapter_unavailable")
	}
	runner.Hosts(externalRuntime(target.AdapterID))
	runner.OnCleanup(func() { externalTargets.Delete(id) })
	return &externalHosting{externalAdapterTarget{protocol: proto.ExternalAdapterProtocol, adapter: target.AdapterID,
		target: target.ID, revision: target.Revision}, externalStartupOf(ctx)}, ctx.Err()
}

func (h *externalHosting) launched(id string, r *nodeassistant.Runner) {
	externalTargets.Store(id, h.target)
	if h.startup != nil {
		h.startup.launched(func() { _ = r.Signal(true) })
	}
}

// launched has a cancellation kill what was started: a later one, or one that came while it started.
func (s *externalStartup) launched(kill func()) {
	s.mu.Lock()
	s.kill = kill
	s.mu.Unlock()
	if s.ctx.Err() != nil {
		s.killPending()
	}
}

func (s *externalStartup) killPending() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.detached || s.kill == nil {
		return
	}
	s.kill()
	s.kill = nil
}

func (s *externalStartup) detach() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.detached, s.kill = true, nil
	return nil
}

func finishExternalStartup(ctx context.Context) error {
	if s := externalStartupOf(ctx); s != nil {
		if err := s.detach(); err != nil {
			return externalAdapterError(ctx, err)
		}
	}
	return nil
}
