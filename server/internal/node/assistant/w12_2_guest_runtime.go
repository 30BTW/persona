// Wave 12-2 guest visitor session core: session flag predicates, live visitor
// process accounting, socket request binding, runtime ask admission, the
// pre-start known-session snapshot and visitor tool discovery. Root state,
// process registries and locks stay behind the narrow dep interfaces.
package assistant

import (
	"context"
	"net"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// W122GuestFlagView is the portable visitor/router projection of a session
// state row or local process.
type W122GuestFlagView struct {
	visitor bool
	router  bool
}

// NewW122GuestFlagView builds a session flag projection.
func NewW122GuestFlagView(visitor, router bool) W122GuestFlagView {
	return W122GuestFlagView{visitor: visitor, router: router}
}

// Visitor reports the session is a visitor session.
func (v W122GuestFlagView) Visitor() bool { return v.visitor }

// Router reports the session carries a non-default router profile.
func (v W122GuestFlagView) Router() bool { return v.router }

// W122GuestFlagDeps is the state/process surface the session flag lookup uses.
type W122GuestFlagDeps interface {
	StateFlagView(id string) (W122GuestFlagView, bool)
	// ProcFlagView returns the direct session process flags, the provisional
	// key flags, whether each exists, and whether any codex process is bound
	// to the id through its visitor id. The root implementation holds n.mu
	// across the process lookups, matching the original locking.
	ProcFlagView(id string) (direct, provisional W122GuestFlagView, directOK, provisionalOK, visitorListed bool)
}

// W122GuestSessionFlag reports whether id (or its subagent) is a visitor or
// router session, matching either hub state or a local process.
func W122GuestSessionFlag(d W122GuestFlagDeps, subagentSep, id string, visitor bool) bool {
	id, _, _ = strings.Cut(id, subagentSep)
	match := func(v W122GuestFlagView) bool {
		if visitor {
			return v.Visitor()
		}
		return v.Router()
	}
	if v, ok := d.StateFlagView(id); ok && match(v) {
		return true
	}
	direct, provisional, directOK, provisionalOK, visitorListed := d.ProcFlagView(id)
	if directOK && match(direct) {
		return true
	}
	// The prebound Codex visitor ID identifies a visitor only. A router needs its own profile.
	if visitor && visitorListed {
		return true
	}
	return provisionalOK && match(provisional)
}

// W122GuestVisitorRecord is one visitor session's state the accounting reads.
type W122GuestVisitorRecord struct {
	id      string
	process string
	ended   bool
}

// NewW122GuestVisitorRecord builds a visitor record projection.
func NewW122GuestVisitorRecord(id, process string, ended bool) W122GuestVisitorRecord {
	return W122GuestVisitorRecord{id: id, process: process, ended: ended}
}

// ID returns the session id.
func (r W122GuestVisitorRecord) ID() string { return r.id }

// Process returns the recorded visitor process name.
func (r W122GuestVisitorRecord) Process() string { return r.process }

// Ended reports whether the session's stop cause is an ended one.
func (r W122GuestVisitorRecord) Ended() bool { return r.ended }

// W122GuestVisitorAccountDeps is the runtime/process surface visitor accounting uses.
type W122GuestVisitorAccountDeps interface {
	VisitorRecords() []W122GuestVisitorRecord
	RuntimeVisitorRow(id string) (h any, listed bool)
	RuntimeSupportsGuest(h any) bool
	RuntimeRunsIn(id, kept string) string
	RuntimeRunsAlone(id string) bool
	RuntimeConnPID(h any) int
	RuntimeConnID(h any) string
	RuntimePIDOf(runtime string) int
	AgentRunning(id string) bool
	SessionProcExists(id string) bool
	IsAssistantSession(id string) bool
}

// W122GuestVisitorsNow lists the processes running visitor sessions and whether
// any visitor session may still be running.
func W122GuestVisitorsNow(d W122GuestVisitorAccountDeps) (at nodekit.VisitorProcesses, live bool) {
	at = nodekit.VisitorProcesses{}
	for _, st := range d.VisitorRecords() {
		id := st.ID()
		h, listed := d.RuntimeVisitorRow(id)
		if live = live || listed; listed && (d.RuntimeSupportsGuest(h) || d.RuntimeConnID(h) == "opencode" && d.RuntimeRunsAlone(id)) {
			continue // its worker has a process of its own; what else is below OpenCode's companion is the owner's
		}
		if pid, alone := nodekit.VisitorProcessRunning(d.RuntimeRunsIn(id, st.Process())); pid > 0 {
			live = true
			at.Add(pid, id, alone)
		}
		if listed {
			at.Add(d.RuntimeConnPID(h), id, false)
			if d.RuntimeConnID(h) == "pi-files" { // sent to by the companion; pi-web has yet to say so
				at.Add(d.RuntimePIDOf("pi-web"), id, false)
			}
		} else if !live { // a conversation runs while the node has its process; an Agent until it is known to have ended
			live = d.AgentRunning(id)
			live = live || d.SessionProcExists(id) || !st.Ended() && !d.IsAssistantSession(id)
		}
	}
	return at, live
}

// W122GuestBindRequest binds a socket tool request to the visitor session its
// peer process belongs to, rewriting the request in place. It reports whether
// the request may still be of an unidentified visitor.
func W122GuestBindRequest(d W122GuestProcessDeps, ctx context.Context, c net.Conn, req *nodeclient.Request) bool {
	if req.Kind != "mcp.tools" && req.Kind != "mcp.call" && req.Kind != "cli.call" {
		return true
	} else if err := d.AwaitStateLoaded(ctx); err != nil {
		return req.Kind == "mcp.tools" // which says itself that the records are not there
	}
	id, unsure := W122GuestRequestOf(d, c, 0)
	if len(unsure) == 1 && req.SessionID == unsure[0] {
		id, unsure = unsure[0], nil
	}
	if id != "" {
		req.SessionID = id
		if d.PaneCaller(req.Pane) != id {
			req.Pane = ""
		}
		if d.TaskCodexCaller(req.CodexThreadID) != id {
			req.CodexThreadID = ""
		}
	}
	return len(unsure) == 0
}

// W122GuestRuntimeMayAsk reports whether runtime h may ask for tools as session:
// inside a visitor session, only as that one; and not for a session it does
// not run, or none, while it runs a visitor's (unnamed: that is asked too).
func W122GuestRuntimeMayAsk(d W122GuestProcessDeps, ctx context.Context, h any, session string, unnamed bool) bool {
	if err := d.AwaitStateLoaded(ctx); err != nil {
		return false
	}
	pid := d.RuntimeConnPID(h)
	if id, unsure := W122GuestVisitorIn(d, d.Lineage(pid), 0, pid); len(unsure) > 0 || id != "" && !(session == id && d.RuntimeOwns(h, id)) {
		return false
	}
	at, _ := d.VisitorsNow()
	return !unnamed || at[pid] == nil || d.RuntimeOwns(h, session)
}

// W122GuestKnownSessionsDeps supplies the session-id snapshots sessionsBefore merges.
type W122GuestKnownSessionsDeps interface {
	StateSessionIDs() []string
	NodeSessionIDs() (agents, codexWaiting []string)
	RuntimeSessionIDs() []string
}

// W122GuestSessionsBefore snapshots every session id the node knows before a
// runtime start, used to distinguish pre-existing owner sessions.
func W122GuestSessionsBefore(d W122GuestKnownSessionsDeps, capture bool) map[string]bool {
	if !capture {
		return nil
	}
	known := map[string]bool{}
	for _, id := range d.StateSessionIDs() {
		known[id] = true
	}
	agents, waiting := d.NodeSessionIDs()
	for _, id := range agents {
		known[id] = true
	}
	for _, id := range waiting {
		known[id] = true
	}
	for _, id := range d.RuntimeSessionIDs() {
		known[id] = true
	}
	return known
}

// W122GuestOwnerDeps adds the pending-start known-before lookup to the
// classification surface.
type W122GuestOwnerDeps interface {
	W122GuestSessionDeps
	PendingKnownBefore(pending any, sid string) bool
}

// W122GuestIsKnownOwnerSession reports whether sid is an existing owner
// (non-guest, non-visitor, non-room) session or was known before the start.
func W122GuestIsKnownOwnerSession(d W122GuestOwnerDeps, pending any, sid string) bool {
	if sid == "" {
		return false
	}
	if d.StatePresent() {
		visitor, _ := d.GuestVisitor(sid)
		_, kind, tools, room, ok := d.GuestStateRow(sid)
		if ok {
			return !visitor && tools == nil && strings.TrimSpace(kind) == "" && !room
		}
	}
	return d.PendingKnownBefore(pending, sid)
}

// W122GuestToolsDiscoveryDeps returns the MCP tool discovery reply for a session.
type W122GuestToolsDiscoveryDeps interface {
	W122GuestSessionDeps
	DiscoverMCP(ctx context.Context, query assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error)
}

// W122GuestVisitorRuntimeTools lists the runtime tool names a visitor session may
// use, filtered to Persona guest tool identifiers.
func W122GuestVisitorRuntimeTools(d W122GuestToolsDiscoveryDeps, ctx context.Context, id string, asAssistant bool) []string {
	var names []string
	if res, err := d.DiscoverMCP(ctx, assistantwire.MCPToolsQuery{SessionID: wireids.SessionID(id), Assistant: asAssistant, WithVisibility: true}); err == nil && res.Error == "" {
		for _, tool := range res.Tools {
			names = append(names, tool.Name)
		}
	}
	return nodekit.FilterVisitorRuntimeTools(names, execassistant.GuestToolNamePattern.MatchString)
}

// W122GuestStartDeps is the runtime start-token surface unattested-start checks use.
type W122GuestStartDeps interface {
	W122GuestOwnerDeps
	AbortGuestStartIfUnattested(pending any) (string, bool)
	AttestedGuestSessionOf(pending any) (string, bool)
	CloseRuntimeSession(ctx context.Context, h any, id string)
}

// W122GuestAbortUnattestedGuest aborts an unattested guest start and closes its
// runtime session when the session is not an existing owner session.
func W122GuestAbortUnattestedGuest(d W122GuestStartDeps, rows guestRevoker, ctx context.Context, h, pending any, revokeKind string) {
	if pending == nil {
		return
	}
	if sid, ok := d.AbortGuestStartIfUnattested(pending); ok && sid != "" && !W122GuestIsKnownOwnerSession(d, pending, sid) {
		if revokeKind != "" {
			rows.RevokeGuest(sid, revokeKind, "")
		}
		d.CloseRuntimeSession(ctx, h, sid)
	}
}

// W122GuestVerifyAttestedGuestStart validates the attested start against the
// advertised session and aborts/revokes/closes on mismatch.
func W122GuestVerifyAttestedGuestStart(d W122GuestStartDeps, rows guestRevoker, ctx context.Context, h, pending any, s proto.Session, revokeKind string) error {
	attestedID, attested := d.AttestedGuestSessionOf(pending)
	return nodekit.CheckAttestedGuestStart(attestedID, attested, s.SessionID, s.PermissionMode,
		func() (string, bool) { return d.AbortGuestStartIfUnattested(pending) },
		func(sid string) bool { return W122GuestIsKnownOwnerSession(d, pending, sid) },
		func(sid string) {
			if revokeKind != "" {
				rows.RevokeGuest(sid, revokeKind, "")
			}
		},
		func(sid string) { d.CloseRuntimeSession(ctx, h, sid) })
}

// W122GuestStartProfile chooses the profile a start asks assistantProfileSelection
// for: the asked one, or the legacy meeting-room profile for a new room start
// on a node without session scope. A private profile is a new config directory with no login in it (no credentials, no
// settings.json with a gateway's token), and the room answered every question "Not logged in".
func W122GuestStartProfile(asked, guestKind string, resume, hasSessionScope bool) string {
	if !resume && asked == "" && !hasSessionScope && guestKind == execassistant.GuestMeeting {
		return "legacy"
	}
	return asked
}
