package node

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/proto"
)

type agyRuntimeSnapshot struct {
	host *runtimeConn
	row  proto.Session
}

func runtimeConnClosed(h *runtimeConn) bool {
	if h == nil || h.peer == nil {
		return false
	}
	select {
	case <-h.peer.Done():
		return true
	default:
		return false
	}
}

func (b *runtimeRegistry) hasUnlistedAgyRuntime(rt string) bool {
	if b == nil || rt == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if runtimeConnClosed(h) {
			continue
		}
		h.mu.Lock()
		agent := h.hello.Agent
		if agent == "" {
			agent = h.hello.Runtime
		}
		pending := h.ready && agent == agyAgent && h.hello.Runtime == rt && !h.sessionsListed
		h.mu.Unlock()
		if pending {
			return true
		}
	}
	return false
}

// idleCompactHost adapts the root's concrete runtime connection to agy.IdleHost.
type idleCompactHost struct {
	h *runtimeConn
}

func idleCompactHostOf(h *runtimeConn) agy.IdleHost {
	if h == nil {
		return nil
	}
	return idleCompactHost{h: h}
}

func idleCompactConn(h agy.IdleHost) *runtimeConn {
	if a, ok := h.(idleCompactHost); ok {
		return a.h
	}
	return nil
}

func (x idleCompactHost) Agent() string                       { return x.h.agent() }
func (x idleCompactHost) ID() string                          { return x.h.id() }
func (x idleCompactHost) Row(id string) (proto.Session, bool) { return x.h.row(id) }
func (x idleCompactHost) HelloLauncher() string               { return x.h.helloLauncher() }
func (x idleCompactHost) CloseGenOf(id string) uint64         { return x.h.closeGenOf(id) }
func (x idleCompactHost) Closed() bool                        { return runtimeConnClosed(x.h) }
func (x idleCompactHost) Ready() bool                         { return x.h != nil && x.h.peer != nil }
func (x idleCompactHost) LocalCompaction() bool               { return localAgyCompactionRuntime(x.h) }

type idleCompactCompaction struct {
	c *runtimeCompaction
}

func (x idleCompactCompaction) Silent() bool                { return x.c.silent }
func (x idleCompactCompaction) Done() <-chan struct{}       { return x.c.done }
func (x idleCompactCompaction) Checkpoint() <-chan struct{} { return x.c.checkpoint }
func (x idleCompactCompaction) Result() error               { return x.c.result() }
func (x idleCompactCompaction) Generation() string          { return x.c.generation }

type agyQuotaAdapter struct {
	g *compactbeforeinput.AgyQuotaGate
}

func (a agyQuotaAdapter) Flush() { a.g.Flush() }

func (a agyQuotaAdapter) Ready(scope string, row proto.Session, now time.Time) (bool, bool) {
	return a.g.Ready(scope, row, now)
}

func (a agyQuotaAdapter) Reserve(scope string, now time.Time) (agy.IdleQuotaPermit, bool) {
	return a.g.Reserve(scope, now)
}

func (a agyQuotaAdapter) Finish(permit agy.IdleQuotaPermit, id string, now time.Time, success, quota bool) {
	var p compactbeforeinput.AgyQuotaPermit
	if v, ok := permit.(compactbeforeinput.AgyQuotaPermit); ok {
		p = v
	}
	a.g.Finish(p, id, now, success, quota)
}

// agyIdleHost adapts *Node to agy.IdleCompactHost with zero closure allocations.
type agyIdleHost struct {
	n *Node
	agy.IdleRecords
}

func (h agyIdleHost) Policy() assistantwire.AgyIdleCompaction { return h.n.agyIdleCompactionPolicy() }

func (h agyIdleHost) HardLimit(row proto.Session) int {
	return h.n.agyContextWindowFor(&row, row.Model, int(row.ContextWindow), int(row.ContextTokens))
}

func (h agyIdleHost) QuotaScope(rt agy.IdleHost, row proto.Session) string {
	return agyIdleQuotaScope(idleCompactConn(rt), row)
}

func (h agyIdleHost) Quota() agy.IdleQuotaGate { return agyQuotaAdapter{g: &h.n.agyQuota} }

func (h agyIdleHost) IsAssistant(id string) bool {
	if h.n.state != nil {
		if st, ok := h.n.state.Get(id); ok && (st.RuntimeAssistant() || st.TaskExecution() || st.IsMain()) {
			return true
		}
	}
	return h.n.isAssistantSession(id)
}

func (h agyIdleHost) IsManaged(id string) bool {
	if id == "" {
		return false
	}
	if h.n.isAssistantSession(id) {
		return true
	}
	if h.n.state != nil {
		if _, ok := h.n.state.Get(id); ok {
			return true
		}
	}
	if h.n.runtimes != nil && h.n.runtimes.wasStarted(id) {
		return true
	}
	h.n.mu.Lock()
	kept := h.n.listPolicy.KeepHas(id)
	h.n.mu.Unlock()
	return kept
}

func (h agyIdleHost) ReloadPreparing() bool { return h.n.reload.Preparing() }

func (h agyIdleHost) HasActiveInteraction(id string) bool {
	return h.n.activeAskTable().Active(id) || h.n.hasPendingInteraction(id)
}

func (h agyIdleHost) SessionGuarded(id, cwd string, checkGuestCwd bool) bool {
	if h.n.state != nil {
		if !h.n.recordsLoaded() {
			return true
		}
		if _, revoked := h.n.state.RevokedGuestKind(id); revoked {
			return true
		}
		if _, ok := h.n.state.HasGuestRoomID(id); ok {
			return true
		}
		if st, ok := h.n.state.Get(id); ok && (st.SegmentRetired() || len(st.Tasks()) > 0 || st.IsSubagent() ||
			st.Guest() != nil || strings.TrimSpace(st.GuestKind()) != "" || st.GuestRoomID() != "" || st.RevokedGuestRoomID() != "") {
			return true
		}
	}
	if checkGuestCwd && h.IsGuestSession(id, cwd) {
		return true
	}
	if _, _, held := h.n.agyOpenIn(id); held {
		return true
	}
	return h.n.agySwarmWorks(id)
}

func (h agyIdleHost) RevokedGuestError(id string) error {
	if h.n.state == nil {
		return nil
	}
	kind, revoked := h.n.state.RevokedGuestKind(id)
	if !revoked {
		return nil
	}
	if kind == guestMeeting {
		return errRoomRecord
	}
	return errGuestAgent
}

func (h agyIdleHost) IsGuestSession(id, cwd string) bool {
	isGuest, _, _, _, _ := h.n.guestSessionInfoFast(id, cwd)
	return isGuest
}

func (h agyIdleHost) PersistedMarkers(id string) agy.IdlePersistedMarkers {
	if h.n.state == nil || id == "" {
		return agy.IdlePersistedMarkers{}
	}
	saved, ok := h.n.state.Get(id)
	if !ok {
		return agy.IdlePersistedMarkers{}
	}
	var out agy.IdlePersistedMarkers
	if saved.AgyIdleUncompactable() != nil {
		out = out.WithUncompactable(saved.AgyIdleUncompactable().RowUpdatedAt)
	}
	if saved.AgyIdleCompacted() != nil {
		out = out.WithCompacted(saved.AgyIdleCompacted().RowUpdatedAt)
	}
	return out
}

func (h agyIdleHost) OwnerOf(id string) (agy.IdleHost, bool) {
	if h.n.runtimes == nil {
		return nil, false
	}
	return idleCompactHostOf(h.n.runtimes.ownerOf(id)), true
}

func (h agyIdleHost) HasUnlistedRuntime(rt agy.IdleHost) bool {
	rh := idleCompactConn(rt)
	return rh != nil && h.n.runtimes != nil && h.n.runtimes.hasUnlistedAgyRuntime(rh.id())
}

func (h agyIdleHost) RuntimeSnapshots() ([]agy.IdleRuntimeSnapshot, bool) {
	if h.n.runtimes == nil {
		return nil, false
	}
	snaps := h.n.runtimes.rowsOfAgent(agyAgent)
	out := make([]agy.IdleRuntimeSnapshot, len(snaps))
	for i, snap := range snaps {
		out[i] = agy.NewIdleRuntimeSnapshot(idleCompactHostOf(snap.host), snap.row)
	}
	return out, true
}

func (h agyIdleHost) ActiveCompaction(id string) agy.IdleCompaction {
	if h.n.runtimes == nil {
		return nil
	}
	c := h.n.runtimes.activeCompaction(id)
	if c == nil {
		return nil
	}
	return idleCompactCompaction{c: c}
}

func (h agyIdleHost) OwnsLiveAtGen(rt agy.IdleHost, id string, gen uint64) bool {
	return h.n.runtimes != nil && h.n.runtimes.ownsLiveAtGen(idleCompactConn(rt), id, gen)
}

func (h agyIdleHost) StartCompaction(ctx context.Context, rt agy.IdleHost, id string, assistant, silent, onlyRunning bool) (agy.IdleCompaction, error) {
	c, err := h.n.startRuntimeCompactionLocked(ctx, idleCompactConn(rt), id, assistant, silent, onlyRunning)
	if err != nil {
		return nil, err
	}
	return idleCompactCompaction{c: c}, nil
}

func (h agyIdleHost) TakeWrite(id string) func() { return h.n.execution().Writes().Take(id) }
func (h agyIdleHost) TryTakeWrite(id string) (func(), bool) {
	return h.n.execution().Writes().TryTake(id)
}
func (h agyIdleHost) TakeIdleWrite(id string) (func(), bool) { return h.n.execution().TakeIdle(id) }
func (h agyIdleHost) CompactFailed(ctx context.Context, detail string) error {
	return agyCompactFailed(ctx, detail)
}
func (h agyIdleHost) Logf(format string, args ...any) { h.n.logger.Printf(format, args...) }

func (n *Node) agyNow() time.Time { return n.agyIdle.Now() }

func (n *Node) setAgyIdleCompaction(p assistantwire.AgyIdleCompaction) {
	n.agyIdlePolicy.Set(n.dir, p)
}

func (n *Node) agyIdleCompactionPolicy() assistantwire.AgyIdleCompaction {
	return n.agyIdlePolicy.Current(n.dir)
}

func (n *Node) setPendingInteractionSessions(ids []string) {
	if len(ids) == 0 {
		n.pendingIxSessions.Store(nil)
		return
	}
	next := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			next[id] = true
		}
	}
	if len(next) == 0 {
		n.pendingIxSessions.Store(nil)
		return
	}
	n.pendingIxSessions.Store(&next)
}

func (n *Node) hasPendingInteraction(id string) bool {
	if id == "" {
		return false
	}
	m := n.pendingIxSessions.Load()
	return m != nil && (*m)[id]
}

func agyIdleQuotaScope(h *runtimeConn, row proto.Session) string {
	return agy.IdleQuotaScope(row.Launcher, h.helloLauncher(), h.id(), agyAgent, runtimeQuotaScope)
}

func agyCompactFailed(ctx context.Context, detail string) error {
	return refusal(proto.CodeCompactFailed, i18n.T(i18n.From(ctx), "assistant-start.compact_if_full_failed", i18n.Args{"detail": detail}), nil)
}

func (n *Node) agySessionSafeIdle(h *runtimeConn, row proto.Session) bool {
	return n.agyIdle.SessionSafe(agyIdleHost{n: n, IdleRecords: n.state}, idleCompactHostOf(h), row, true)
}

func (n *Node) agySessionSafeIdleCheck(h *runtimeConn, row proto.Session, checkGuestCwd bool) bool {
	return n.agyIdle.SessionSafe(agyIdleHost{n: n, IdleRecords: n.state}, idleCompactHostOf(h), row, checkGuestCwd)
}

func (n *Node) observeAgySessions(h *runtimeConn, list []proto.Session) {
	n.agyIdle.ObserveSessions(agyIdleHost{n: n, IdleRecords: n.state}, idleCompactHostOf(h), list)
}

func (n *Node) sweepAgyIdleCompactions(ctx context.Context, now time.Time) {
	n.agyIdle.Sweep(ctx, agyIdleHost{n: n, IdleRecords: n.state}, now)
}

func (n *Node) agyIdleCompactBeforeInput(ctx context.Context, h *runtimeConn, id, text string, images []proto.Image, isAssistant, lockHeld bool) error {
	return n.agyIdle.CompactBeforeInput(ctx, agyIdleHost{n: n, IdleRecords: n.state}, idleCompactHostOf(h), id, text, images, isAssistant, lockHeld)
}

func (n *Node) eligibleAgyCompact(h *runtimeConn, row proto.Session) bool {
	return n.agyIdle.EligibleExplicitCompact(agyIdleHost{n: n, IdleRecords: n.state}, idleCompactHostOf(h), row)
}

func (n *Node) compactIdleAgyTask(ctx context.Context, h *runtimeConn, id string, gen, closeGen uint64) (string, error) {
	return n.agyIdle.CompactIdleTask(ctx, agyIdleHost{n: n, IdleRecords: n.state}, idleCompactHostOf(h), id, gen, closeGen)
}
