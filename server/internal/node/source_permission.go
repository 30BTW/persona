package node

import (
	"context"
	"encoding/json"
	"net"
	"strconv"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// sourcePermission captures mode while the node handles the originating call.
// A claimed session id alone is insufficient: the socket must descend from the
// live process that owns that session. Unsupported/ambiguous runtimes state none.
func (n *Node) sourcePermission(c net.Conn, session, name string, args json.RawMessage) proto.SourcePermission {
	pid, err := peerPID(c)
	if err != nil {
		return proto.SourcePermission{}
	}
	return n.sourcePermissionIn(lineage(pid, parentPID), session, name, args)
}

func (n *Node) sourcePermissionIn(pids []int, session, name string, args json.RawMessage) proto.SourcePermission {
	return n.sourcePermissionWith(pids, parentPID, session, name, args)
}

// sourcePermissionWith is sourcePermissionIn with the process tree read through parent (tests give a fake one).
func (n *Node) sourcePermissionWith(pids []int, parent func(int) (int, error), session, name string, args json.RawMessage) proto.SourcePermission {
	if session == "" || !nodekit.SourceTool(name) {
		return proto.SourcePermission{}
	}
	owners := nodekit.Owners{}
	live := map[int]claudeProc{}
	for _, c := range n.liveClaudes() {
		if !c.Spare && c.SessionID != "" {
			live[c.pid] = c
		}
	}
	roots := n.localAssistantRoots()
	for _, pid := range pids {
		// A direct lookup sees custom profiles that the global scan may miss.
		if c, ok := n.liveClaudeForPID(pid); ok {
			live[pid] = c
		}
		c, listed := live[pid]
		if id, managed := roots[pid]; managed {
			if listed && c.SessionID != id {
				owners.Bind(pid, nil)
				continue
			}
			owners.Bind(pid, n.processAttestor(pid, id))
		} else if listed {
			owners.Bind(pid, nodekit.Claude(c.SessionID, func() string { return n.t3codeThreadOf(c, parent) },
				func() string {
					return secgate.SourceClaudeMode(n.isDispatchReadonly(c.SessionID), func() string { return peerSessionModeAt(context.Background(), n, c, c.SessionID) })
				}, func() string { return sourceGeneration(pid) }, func(mark string) bool { return sourceRegistryMatches(c, mark) }))
		}
	}
	if n.runtimes != nil {
		for _, w := range n.runtimes.allAssistantWorkersWithParent(parent) {
			owners.Bind(w.pid, nodekit.Antigravity(w.session, w.procID.Start, w.runtimePID,
				func() (string, string, bool, bool) {
					if w.closed || w.revoked || w.host == nil || n.isReadonlyProtected(w.host, w.session) || w.host.agent() != agyAgent || !runtimeWorkerLineageValid(w, parent) || !n.runtimeWorkerBoundToSession(w.host, w.session) {
						return "", "", false, false
					}
					guest, _, _, _, _ := n.guestSessionInfo(w.session, "")
					ack := n.runtimeModeAckOf(w.session)
					return ack.Mode(), n.runtimePermissionMode(w.host, w.session), n.assistantOrigin(w.session) == originInbox, !guest && ack.By(w.host)
				}))
		}
	}
	return owners.Proof(pids, session, name, args)
}

func (n *Node) processAttestor(pid int, id string) nodekit.Attestor {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || p.PID() == 0 || p.PID() != pid || p.StartedWith().Born.IsZero() {
		return nil
	}
	current := func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.processes.Session(id) == p && p.Attributable() && !p.Stopped() && !p.StartedWith().Guest
	}
	switch p.StartedWith().Agent {
	case "claude":
		return nodekit.Claude(id, nil, func() string {
			return secgate.SourceClaudeMode(n.isDispatchReadonly(id), func() string {
				release, held := p.TryHoldSettings()
				if !held {
					return ""
				}
				defer release()
				mode, _ := p.Acknowledged()
				return mode
			})
		}, func() string {
			if !current() {
				return ""
			}
			return strconv.FormatInt(p.StartedWith().Born.UnixNano(), 10)
		}, nil)
	case "codex":
		return nodekit.Codex(p.StartedWith().PIDStart, procStartMarkOf, func() (nodekit.CodexPolicy, string, string, string, bool) {
			c := p.Codex()
			if c == nil || c.Process() != p || p.ID() != id || !current() {
				return nodekit.CodexPolicy{}, "", "", "", false
			}
			release, held := p.TryHoldSettings()
			if !held {
				return nodekit.CodexPolicy{}, "", "", "", false
			}
			defer release()
			mode := n.codexPermissionMode(id)
			if n.state != nil {
				if st, ok := n.state.Get(id); ok && (st.AppMode() != "" && mode != st.AppMode() || st.Guest() != nil || st.SegmentRetired() || st.Origin() == originInbox) {
					return nodekit.CodexPolicy{}, "", "", "", false
				}
			}
			policy, thread, turn, active := c.Proof()
			return policy, thread, turn, mode, active && p.Origin() != originInbox && current()
		})
	}
	return nil
}

func permissionClass(mode string) string { return nodekit.PermissionClass(mode) }

func (n *Node) putSourcePermission(c net.Conn, params map[string]any, session, name string, args json.RawMessage) {
	if p := n.sourcePermission(c, session, name, args); p.Valid() {
		params["source_permission"] = p
	}
}

type sourceDeliveryKey struct{}

// Only session.source_send sets this context; ordinary session.send ignores any
// claimed class, including through an older devices manager.
func withSourceDelivery(ctx context.Context, params json.RawMessage) context.Context {
	var p struct {
		Source proto.SourcePermission `json:"source_permission"`
	}
	if json.Unmarshal(params, &p) == nil && p.Source.Valid() {
		return context.WithValue(ctx, sourceDeliveryKey{}, p.Source.Class)
	}
	return ctx
}

func sourceRegistryMatches(c claudeProc, mark string) bool {
	return nodekit.RegistryMatches(c.pid, c.dir, claudeFileStart(c.ProcStart), mark)
}
