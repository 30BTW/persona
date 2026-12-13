package node

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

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
	switch name {
	case "agent_send", "a2a_send", "report_to_supervisor", "task_review", "task_plan", "task_retry", "conversation_send":
	default:
		return proto.SourcePermission{}
	}
	if session == "" {
		return proto.SourcePermission{}
	}
	live := n.liveClaudes()
	liveByPID := make(map[int]claudeProc, len(live))
	for _, c := range live {
		if c.Spare || c.SessionID == "" {
			continue
		}
		liveByPID[c.pid] = c
	}
	for _, pid := range pids {
		if c, ok := n.liveClaudeForPID(pid); ok {
			// Direct lookup checks pid's own CLAUDE_CONFIG_DIR first, so prefer it over
			// a global scan entry if the scan missed a custom profile or wrapper binary.
			liveByPID[pid] = c
		}
	}
	// The nearest known Agent owns the socket's words. A nested Agent must not
	// name its more privileged parent and inherit that parent's class.
	roots := n.localAssistantRoots()
	ambiguous := map[int]bool{}
	for pid, c := range liveByPID {
		if id, ok := roots[pid]; ok && id != c.SessionID {
			ambiguous[pid] = true
			continue
		}
		roots[pid] = c.SessionID
	}
	nearest, nearestPID := "", 0
	for _, pid := range pids {
		if ambiguous[pid] {
			return proto.SourcePermission{}
		}
		if id, ok := roots[pid]; ok {
			nearest, nearestPID = id, pid
			break
		}
	}
	evidence := proto.SourcePermission{At: time.Now().UTC(), Session: session, Digest: proto.SourceCallDigest(name, args)}
	if nearest == "" {
		// No Claude and no assistant process of this node's in the line: an Antigravity assistant conversation's
		// runtime worker may be (#25843).
		if found, ok := n.runtimeAssistantEvidence(pids, parent, evidence); ok {
			return found
		}
	}
	// The Claude session the words are in, whose mode is read: the call's own, or its T3 Code thread's (t3codeThreadOf).
	claude := session
	if c, ok := liveByPID[nearestPID]; ok && nearest != session && n.t3codeThreadOf(c, parent) == session {
		claude = nearest
	}
	if nearest != claude {
		return proto.SourcePermission{}
	}
	n.mu.Lock()
	p := n.procs[session]
	managed := p != nil && p.agent == "claude" && p.cmd != nil && p.cmd.Process != nil && slices.Contains(pids, p.cmd.Process.Pid) && !p.born.IsZero()
	n.mu.Unlock()
	if managed && p.settingsMu.TryLock() {
		select {
		case <-p.exited:
		default:
			p.mu.Lock()
			evidence.Class = permissionClass(p.mode)
			p.mu.Unlock()
			evidence.Generation = fmt.Sprintf("%d/%d", p.cmd.Process.Pid, p.born.UnixNano())
		}
		p.settingsMu.Unlock()
	}
	if managed {
		if evidence.Valid() {
			return evidence
		}
		return proto.SourcePermission{}
	}
	for _, pid := range pids {
		c, ok := liveByPID[pid]
		if !ok || c.SessionID != claude {
			continue
		}
		mark := sourceGeneration(c.pid)
		if !sourceRegistryMatches(c, mark) {
			continue
		}
		evidence.Class = permissionClass(peerSessionModeAt(context.Background(), n, c, claude))
		evidence.Generation = fmt.Sprintf("%d/%s", c.pid, mark)
		// Recheck after reading the transcript: never attest a reused process id.
		if evidence.Valid() && sourceGeneration(c.pid) == mark {
			return evidence
		}
	}
	return proto.SourcePermission{}
}

// runtimeAssistantEvidence is the source permission of a call made under an Antigravity runtime's assistant worker
// (#25843). The nearest runtime worker in pids must be one the runtime attested (pid and process identity) and that
// is bound to evidence's session, and the runtime connection it runs on must have confirmed the conversation's mode
// (runtimeModeAck): what the node asked for (noteModes) is not enough, since a switch can fail. A session row that now
// reports another class, a Guest conversation, an Inbox one in bypass, plan and any unknown mode give none. ok is
// false only when pids holds no runtime worker at all; a worker that is there but does not qualify gives no evidence,
// never one read further up the line.
func (n *Node) runtimeAssistantEvidence(pids []int, parent func(int) (int, error), evidence proto.SourcePermission) (proto.SourcePermission, bool) {
	if n.runtimes == nil {
		return proto.SourcePermission{}, false
	}
	workers := map[int]runtimeAssistantWorker{}
	for _, w := range n.runtimes.allAssistantWorkersWithParent(parent) {
		workers[w.pid] = w
	}
	session := evidence.Session
	for _, pid := range pids {
		w, ok := workers[pid]
		if !ok {
			continue
		}
		if w.closed || w.revoked || w.host == nil || w.session != session || w.host.agent() != agyAgent ||
			!runtimeWorkerLineageValid(w, parent) || !n.runtimeWorkerBoundToSession(w.host, session) {
			return proto.SourcePermission{}, true
		}
		if isGuest, _, _, _, _ := n.guestSessionInfo(session, ""); isGuest {
			return proto.SourcePermission{}, true
		}
		ack := n.runtimeModeAckOf(session)
		class := permissionClass(ack.mode)
		if ack.host != w.host || class == "" || class == peerModeBypass && n.assistantOrigin(session) == originInbox {
			return proto.SourcePermission{}, true
		}
		if row := n.runtimePermissionMode(w.host, session); row != "" && permissionClass(row) != class {
			return proto.SourcePermission{}, true
		}
		evidence.Class = class
		evidence.Generation = fmt.Sprintf("%d/%s", w.pid, cmp.Or(w.procID.Start, "runtime-"+strconv.Itoa(w.runtimePID)))
		if !evidence.Valid() {
			return proto.SourcePermission{}, true
		}
		return evidence, true
	}
	return proto.SourcePermission{}, false
}

// runtimeSettledMode is the permission mode a runtime's session.send answer says the turn runs in, else sent.
func runtimeSettledMode(said json.RawMessage, sent string) string {
	var r struct {
		PermissionMode string `json:"permission_mode"`
	}
	if len(said) > 0 && json.Unmarshal(said, &r) == nil && r.PermissionMode != "" {
		return r.PermissionMode
	}
	return sent
}

func permissionClass(mode string) string {
	switch mode {
	case "bypassPermissions":
		return peerModeBypass
	case "default", "acceptEdits", "auto", "dontAsk":
		return peerModePrompting
	}
	return ""
}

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

// Registry data must describe this process generation, not a file left by a
// previous holder of the PID. macOS Claude registries do not expose a comparable
// procStart, so require a file written after the kernel creation timestamp.
func sourceRegistryMatches(c claudeProc, mark string) bool {
	if mark == "" {
		return false
	}
	if strings.HasPrefix(mark, "darwin:") {
		var sec, usec int64
		if _, err := fmt.Sscanf(mark, "darwin:%d:%d", &sec, &usec); err != nil {
			return false
		}
		st, err := os.Stat(filepath.Join(c.dir, strconv.Itoa(c.pid)+".json"))
		return err == nil && !st.ModTime().Before(time.Unix(sec, usec*1000))
	}
	return c.ProcStart != "" && claudeFileStart(c.ProcStart) == mark
}
