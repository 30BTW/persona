package node

import (
	"cmp"
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/runtimebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) isDispatchReadonly(id string) bool {
	st, ok := n.state.Get(id)
	return ok && st.DispatchReadonly()
}

// isReadonlyProtected reports whether id (and its parent/fork id set) is bound to enforced read-only, dispatch
// read-only, a pending readonly start window, or a binding conflict, all read from one atomic registry snapshot.
func (n *Node) isReadonlyProtected(h *runtimeConn, id string) bool {
	if n == nil || id == "" {
		return false
	}
	if n.runtimes == nil {
		return n.isDispatchReadonly(id)
	}
	if h == nil {
		h, _, _ = n.runtimes.belongs(id)
	}
	ids := n.readonlySessionIDs(h, id)
	pending, rt, _, dispatch, _, conflict := n.runtimes.readonlySnapshot(ids, n.readonlyBindingForSessionIDs)
	return pending || dispatch || rt != "" || conflict
}
func (n *Node) enforcedReadonlyRuntimeOf(id string) string {
	st, _ := n.state.Get(id)
	return st.EnforceReadonlyRuntime()
}
func (n *Node) readonlyBindingForSessionIDs(ids ...string) (runtimeID string, persistedSandbox, dispatch bool, cwd string, conflict bool) {
	return runtimeextras.AggregateReadonlyBindings(ids, func(id string) (string, bool, bool, string, bool) {
		st, ok := n.state.Get(id)
		return st.EnforceReadonlyRuntime(), st.EnforceReadonlyOSSandbox(), st.DispatchReadonly(), st.Cwd(), ok
	})
}

// rowLookup returns nil for a nil host so callers skip runtime-row resolution exactly as before.
func (h *runtimeConn) rowLookup() func(string) (proto.Session, bool) {
	if h == nil {
		return nil
	}
	return h.row
}
func (n *Node) readonlySessionIDs(h *runtimeConn, id string) []string {
	row, hasRow := h.row(id)
	st, _ := n.state.Get(id)
	return runtimeextras.CollectReadonlySessionIDs(id, row, hasRow, n.state != nil, st.ParentSessionID(), h.rowLookup(), n.isAssistantSession, runtimeIDRe.MatchString)
}
func (n *Node) trustedSandboxSessionIDs(id string) []string {
	st, _ := n.state.Get(id)
	return runtimeextras.CollectTrustedSandboxSessionIDs(id, n.state != nil, st.ParentSessionID(), runtimeIDRe.MatchString)
}
func (n *Node) readonlyForkBlocked(h *runtimeConn, id string) bool {
	ids := n.readonlySessionIDs(h, id)
	_, _, _, _, conflict := n.readonlyBindingForSessionIDs(ids...)
	return n.runtimes.isPendingReadonly(ids...) || conflict
}
func (n *Node) readonlyCallBinding(h *runtimeConn, id string) (ids []string, runtimeID string, persistedSandbox, dispatch, conflict bool, launcher string) {
	ids = n.readonlySessionIDs(h, id)
	runtimeID, persistedSandbox, dispatch, _, conflict = n.readonlyBindingForSessionIDs(ids...)
	return ids, runtimeID, persistedSandbox, dispatch, conflict, n.readonlyLauncherForIDs(ids)
}
func (n *Node) readonlyLauncherForIDs(ids []string) string {
	return runtimeextras.FirstReadonlyLauncher(ids, func(id string) (string, bool) { st, ok := n.state.Get(id); return st.Launcher(), ok })
}

// readonlyExcludedID builds the start/fork exclusion predicate from the owner snapshot taken under the registry lock.
func (n *Node) readonlyExcludedID(h *runtimeConn, start runtimebind.Start) func(string) bool {
	return runtimeextras.ForkExcludedID(start.AlreadyOwned, func(id string) bool { owner := n.runtimes.ownerOf(id); return owner != nil && owner != h }, func(id string) bool { _, ok := n.state.Get(id); return ok })
}

// readonlyActionGate is the shared entry/late gate for compact, queue and rewind actions. It annotates params
// before the RPC and only re-validates on a late check; another connection owning the session is always refused.
func (n *Node) readonlyActionGate(ctx context.Context, h *runtimeConn, id string, expectGen, expectCapGen uint64, prevEnforce, late bool, params map[string]any, fallbackLauncher string, setChannel bool) (bool, error) {
	if params == nil {
		return n.readonlySendGate(ctx, h, id, expectGen, expectCapGen, prevEnforce, late, nil, fallbackLauncher, setChannel)
	}
	req := runtimeextras.TurnLimits(params)
	enforce, err := n.readonlySendGate(ctx, h, id, expectGen, expectCapGen, prevEnforce, late, &req, fallbackLauncher, setChannel)
	runtimeextras.PutTurnLimits(params, req)
	return enforce, err
}

// readonlySendGate is readonlyActionGate for a message: it adds to req what keeps the session from writing.
func (n *Node) readonlySendGate(ctx context.Context, h *runtimeConn, id string, expectGen, expectCapGen uint64, prevEnforce, late bool, req *agentexec.SendRequest, fallbackLauncher string, setChannel bool) (bool, error) {
	_, enforce, roState, err := n.readonlyCallGate(ctx, h, id, record.View{}, expectGen, expectCapGen, prevEnforce, "", late, false)
	if err != nil {
		return false, err
	}
	if enforce && n.runtimes != nil {
		if owner := n.runtimes.ownerOf(id); owner != nil && owner != h {
			return false, readonlyStartUnsupported()
		}
	}
	if !late && enforce && req != nil {
		if err = h.runs().limitTurn(ctx, n, h, id, cmp.Or(roState.Launcher(), fallbackLauncher), req, true, setChannel); err != nil {
			return false, err
		}
	}
	return enforce, nil
}
func (h *runtimeConn) agySandboxSentLocked() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.agySandboxSent
}
func (n *Node) planThen(id string) string {
	if st, ok := n.state.Get(id); ok {
		return st.PlanThen()
	}
	return ""
}
func (n *Node) exitPlanThen(id string) string {
	if st, ok := n.state.Get(id); ok {
		return secgate.ExitPlanThen(st.DispatchReadonly(), st.PlanThen(), st.AppMode())
	}
	return ""
}

func (n *Node) prepareExitPlan(id string, raw []byte, ix *proto.Interaction) {
	var self bool
	if n.state != nil {
		st, _ := n.state.Get(id)
		self = st.PlanSelfEntered()
	}
	secgate.PrepareExitPlan(raw, ix, n.exitPlanThen(id), self)
}
func (n *Node) resolvePlanApproval(id, from string, ix proto.Interaction, res proto.Resolution, desktop bool) string {
	n.state.ClearPlanSelfEntered(id)
	mode := secgate.ResolvedPlanAfterMode(ix.PlanThen, res.Mode, proto.ModeBypass, n.isDispatchReadonly(id))
	if desktop {
		mode = claudedesktop.StartMode(mode) // Desktop drops bypassPermissions, including a saved plan_then choice.
	}
	if n.peer != nil && res.ModeActor != nil {
		_ = n.peer.Notify(proto.EventModeSet, proto.ModeSetEvent{SessionID: id, From: from, To: mode, Actor: res.ModeActor})
	}
	return mode
}
