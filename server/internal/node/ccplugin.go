package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	claudeowner "github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Persona's Claude Code plugin (integrations/claude-code-plugin; docs/integrations/claude-integration.md "Owner input
// through the Persona plugin"). A claude outside Persona's terminals — Claude's desktop app, a terminal no engine runs,
// a background session — has no pane to type into, and its peer inbox tells the model that what comes through it is
// another session's, never the person's approval. The plugin, loaded in such a claude, asks this node for messages,
// owner turn interrupts and session-scoped model / effort overrides over the node socket while the session lives:
// messages go in with $.prompt.submit({asUser: true}), interrupts abort the active main-loop turn, and model / effort
// overrides rewrite main-loop turn.step calls without touching global settings files.
//
// Only the owner's own messages go that way (session.send's owner_input, which the devices manager sets for a message
// typed in the owner's app, devices.go ownerInputParams). With the plugin's busy_input capability they go at rest and
// while a turn runs; an older plugin gets them only at rest. One waiting on a dialog gets the message through the inbox
// as before (it queues there, or answers its question), and so does everyone else's message. Owner-attested interrupts
// use the plugin's interrupt capability, with the inbox as fallback. When the plugin does not take a message in time or
// says it did not submit it, it goes through the inbox too, and session.send says which way it went (delivered_as,
// relay_reason).
//
// The wire is HTTP/1.1 on the node socket (serveCCPluginHTTP), since a plugin's only local transport is $.http.fetch over
// a Unix socket: POST /claude-plugin/v1/poll and /ack, JSON both ways (the plugin's README.md). The node answers only
// the claude process that has the session open: the socket's other end, as the system names it (ccPluginPeerPID), must
// be the pid of that session's sessions/<pid>.json. No other process of the user, and no other session, can take a
// session's messages; and nothing that comes in on the socket ever becomes a message, which only session.send makes.

// Shared plugin protocol constants referenced by sibling root files and tests;
// canonical values live in node/agentexec/claude/peer.
const (
	ccPluginStale            = peer.PluginStale
	ccPluginCompactionTTL    = peer.PluginCompactionTTL
	ccPluginCompactionEveryS = peer.PluginCompactionEveryS

	deliveredUserInput = peer.DeliveredUserInput
	deliveredRelayed   = peer.DeliveredRelayed
)

// Test-tunable waits mutated by shared testkit_shard_claude_test.go and model_switch_test.go.
var (
	ccPluginPickupWait  = peer.PluginPickupWait
	ccPluginSubmitWait  = peer.PluginSubmitWait
	ccPluginConfirmWait = peer.PluginConfirmWait
)

// ccPluginServes reports whether the node hands the owner's messages to outside claudes and manual claudes without
// Persona hooks. Tests may set n.ccPlugins.serveOverride to admit a stream-json claude.
func (n *Node) ccPluginServes(c claudeProc) bool {
	if n.ccPlugins.serveOverride != nil {
		return n.ccPlugins.serveOverride(c)
	}
	if c.Spare || c.ParkedJobID != "" || !validID(c.SessionID) ||
		(c.Kind != "" && c.Kind != "interactive" && c.Kind != "bg") {
		return false
	}
	if n.outsideSource(c) != "" {
		return true
	}
	return !n.hasPersonaHooks(c) && !n.isAssistantSession(c.SessionID)
}

// ccPluginInput: session id, open in claude pid, has the plugin (its session row's capabilities.plugin_input).
func (n *Node) ccPluginInput(id string, pid int) bool {
	return n.ccPlugins.Session(id, pid, time.Now()) != nil
}

// ccPluginSettingsCapable: session id, open in claude pid, has a polling plugin that supports session-scoped
// model / effort switching.
func (n *Node) ccPluginSettingsCapable(id string, pid int) bool {
	return n.ccPlugins.SettingsCapable(id, pid, time.Now())
}

// ccPluginPermissionsCapable: session id, open in claude pid, has a polling plugin authorized for permission bridging.
func (n *Node) ccPluginPermissionsCapable(id string, pid int) bool {
	return n.ccPlugins.PermissionsCapable(id, pid, time.Now())
}

// ccPluginClassicPassedOver: session id's plugin saw Claude Code pass classic hooks over it.
func (n *Node) ccPluginClassicPassedOver(id string, pid int) bool {
	return n.ccPlugins.ClassicPassedOver(id, pid, time.Now())
}

// queueCCPluginSettings queues session-scoped model / effort overrides for session id (e.g. a newly seeded or resting
// desktop session whose claude process has not polled yet).
func (n *Node) queueCCPluginSettings(id, model, effort string) {
	n.ccPlugins.QueueSettings(id, model, effort)
}

// ccPluginSetSettings sends a session-scoped model / effort switch to a live outside Claude session via Persona's
// plugin, or queues it for a resting Claude Desktop session that will open in the app on next send.
func (n *Node) ccPluginSetSettings(ctx context.Context, id, model, effort string) (handled bool, err error) {
	if c, ok := n.outsideClaude(id); ok && outsidePane(c) == "" {
		if !n.ccPlugins.SettingsCapable(id, c.pid, time.Now()) {
			return false, nil
		}
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		upd := peer.PluginSettings{
			ID:     strings.ReplaceAll(newUUID(), "-", ""),
			Model:  model,
			Effort: effort,
		}
		acks := n.ccPlugins.Expect(id, upd.ID)
		defer n.ccPlugins.Settle(id, upd.ID)
		if !n.ccPlugins.HandOver(ctx, id, c.pid, peer.PluginDelivery{Messages: []peer.PluginMessage{}, Settings: &upd}, ccPluginPickupWait) {
			if ctx.Err() != nil {
				return true, ctx.Err()
			}
			// Poll is momentarily reconnecting: queue it for the next poll rather than dropping the user's pick.
			n.ccPlugins.QueueSettings(id, model, effort)
			return true, nil
		}
		timer := time.NewTimer(ccPluginSubmitWait)
		defer timer.Stop()
		select {
		case a := <-acks:
			if !a.Submitted {
				return true, fmt.Errorf("claude plugin rejected settings (%s)", a.Reason)
			}
			return true, nil
		case <-timer.C:
			return true, nil
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
	if claudeDesktopOpens && readClaudeDesktopIndex(n.home).About[id].Local != "" && n.desktopPluginReady() {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		n.ccPlugins.QueueSettings(id, model, effort)
		return true, nil
	}
	return false, nil
}

// desktopPluginReady reports whether Persona's current Claude plugin is installed so a resting Claude Desktop session
// will receive queued settings once opened.
func (n *Node) desktopPluginReady() bool {
	st := n.claudePluginStatus()
	return st != nil && st.Version != "" && st.Version == st.Bundled
}

// ccPluginInstalledFor reports whether Persona's plugin is installed and on in Claude Code config directory dir, so a
// claude started there since has it loaded. Tests may set n.ccPlugins.installedFor to stand in for installer status.
func ccPluginInstalledFor(n *Node, dir string) bool {
	if n.ccPlugins.installedFor != nil {
		return n.ccPlugins.installedFor(dir)
	}
	st := n.claudePluginStatus()
	if st == nil {
		return false
	}
	for _, d := range st.ConfigDirs {
		if (d.State == proto.ClaudePluginInstalled || d.State == proto.ClaudePluginOutdated) && sameDir(d.Path, dir) {
			return true
		}
	}
	return false
}

// ccPluginRejoined: no plugin of session id's claude c has polled this node yet, the node started a moment ago, and c
// can have one (peer.PluginRejoinWindow); true once its first poll came within rejoinWait.
func (n *Node) ccPluginRejoined(ctx context.Context, c claudeProc, id string) bool {
	if time.Since(n.boot.node) > peer.PluginRejoinWindow || c.dir == "" || !ccPluginInstalledFor(n, filepath.Dir(c.dir)) {
		return false
	}
	wait := n.ccPlugins.rejoinWait
	if wait <= 0 {
		wait = peer.PluginRejoinWait
	}
	deadline := time.Now().Add(wait)
	for n.ccPlugins.Session(id, c.pid, time.Now()) == nil {
		if time.Now().After(deadline) {
			log.Printf("send %s: claude %d can have Persona's plugin and none polled within %s of this node starting", id, c.pid, wait)
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return true
}

// withOwnerRoute adds how the owner's message went (delivered_as, relay_reason) to a send's coded error, as a send that
// went says them in its answer: a message the inbox read and the session did not take still says why it went through
// the inbox (an outdated plugin, none), so the app can say what would have delivered it. Other errors are as they are.
func withOwnerRoute(err error, owner *ownerDelivery) error {
	var re *rpc.Error
	if owner == nil || owner.as == "" || !errors.As(err, &re) || re.Code == "" {
		return err
	}
	data := map[string]any{}
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &data) != nil {
		return err
	}
	data["delivered_as"] = owner.as
	if owner.reason != "" {
		data["relay_reason"] = owner.reason
	}
	b, merr := json.Marshal(data)
	if merr != nil {
		return err
	}
	out := *re
	out.Data = b
	return &out
}

// ccPluginStatusNow is claude-plugin.status's answer.
func (n *Node) ccPluginStatusNow() map[string]any {
	live := map[string]int{}
	for _, c := range n.liveClaudes() {
		live[c.SessionID] = c.pid
	}
	return map[string]any{"protocol": peer.PluginProtocol, "sessions": n.ccPlugins.Status(live)}
}

// isHTTPRequestLine delegates the HTTP-first-line predicate to peer.
func isHTTPRequestLine(line []byte) bool { return peer.IsHTTPRequestLine(line) }

// serveCCPluginHTTP answers one HTTP request on the node socket: the plugin's. first is the request's start, already
// read; rest the connection's reader after it.
func (n *Node) serveCCPluginHTTP(ctx context.Context, c net.Conn, first []byte, rest *bufio.Reader) {
	bodyLimit, reqLimit := peer.RequestLimits(first)
	br := peer.NewHTTPRequestReader(first, rest, reqLimit)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, bodyLimit+1))
	if err != nil || int64(len(body)) > bodyLimit {
		writeCCPluginHTTP(c, http.StatusRequestEntityTooLarge, map[string]any{"error": "too_large"})
		return
	}
	// The plugin going away (its session ended, a reload) ends a poll it left waiting.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_, _ = br.ReadByte()
		cancel()
	}()
	status, out := n.ccPluginRequest(ctx, c, req.Method, req.URL.Path, body)
	writeCCPluginHTTP(c, status, out)
}

// ccPluginRequest is one of the plugin's requests, answered with a status and a JSON body.
func (n *Node) ccPluginRequest(ctx context.Context, c net.Conn, method, path string, body []byte) (int, any) {
	what, ok := peer.PluginRoute(method, path)
	if !ok {
		return http.StatusNotFound, map[string]any{"error": "unknown"}
	}
	var in struct {
		SessionID         string            `json:"session_id"`
		PluginVersion     string            `json:"plugin_version"`
		EngineVersion     string            `json:"engine_version"`
		Capabilities      []string          `json:"capabilities"`
		ClassicPassedOver bool              `json:"classic_passed_over"`
		ObservedEffort    peer.PluginEffort `json:"observed_effort"`
		WaitMS            int64             `json:"wait_ms"`
		ID                string            `json:"id"`
		Submitted         bool              `json:"submitted"`
		Reason            string            `json:"reason"`
		Phase             string            `json:"phase"`
		Trigger           string            `json:"trigger"`
	}
	if json.Unmarshal(body, &in) != nil || !validID(in.SessionID) {
		return http.StatusBadRequest, map[string]any{"error": "invalid"}
	}
	pid, err := ccPluginPeerPID(c)
	if err != nil || pid <= 0 {
		// A system that does not say who is at the other end: nothing is handed to anyone.
		return http.StatusForbidden, map[string]any{"error": "peer_unknown", "retry_ms": peer.PluginOtherRetry.Milliseconds()}
	}
	claude, ok := n.liveClaudeOf(pid)
	if !ok || claude.SessionID != in.SessionID {
		now, last := time.Now().UnixNano(), n.ccPlugins.Refreshed.Load()
		if now-last >= int64(2*time.Second) && n.ccPlugins.Refreshed.CompareAndSwap(last, now) {
			// Bypass the ordinary 30-second discovery cache and shared process snapshot.
			n.claudeDirsOwner().RefreshForce()
			claude, ok = n.liveClaudeOf(pid)
		}
	}
	if !ok || claude.SessionID != in.SessionID {
		return http.StatusForbidden, map[string]any{"error": "not_this_session", "retry_ms": peer.PluginStrangerRetry.Milliseconds()}
	}
	switch what {
	case "ack":
		n.ccPlugins.Acked(in.SessionID, pid, in.ID, peer.PluginAck{Submitted: in.Submitted, Reason: peer.ClipReason(in.Reason)})
		return http.StatusOK, map[string]any{"ok": true}
	case "compact":
		return n.ccPluginReportCompaction(pid, claude, in.Phase, in.Trigger)
	case "permission":
		return n.ccPluginPermission(ctx, pid, claude, body, "PermissionRequest")
	case "elicitation":
		return n.ccPluginPermission(ctx, pid, claude, body, "Elicitation")
	case "permission-done":
		return n.ccPluginPermissionDone(pid, claude, body)
	}
	if !n.ccPluginServes(claude) {
		// A pane's claude takes typing, and the assistant's or an SDK's is driven by its own host: none of them gets
		// messages this way.
		return http.StatusOK, map[string]any{"messages": []peer.PluginMessage{}, "retry_ms": peer.PluginOtherRetry.Milliseconds()}
	}
	wait := peer.ClampPollWait(in.WaitMS)
	caps := peer.ParsePluginCaps(in.Capabilities)
	allowPerms := caps.Permissions && n.ccPluginServesPermissions(claude) && !in.ClassicPassedOver
	effort := peer.NormalizeObservedEffort(claudeowner.IsDesktopEntrypoint(claude.Entrypoint), in.ObservedEffort, effortAuto, proto.EffortLevels)
	poll, done, immediate, permAuthChanged, changed := n.ccPlugins.Polled(
		in.SessionID, pid, peer.ClipReason(in.PluginVersion), peer.ClipReason(in.EngineVersion),
		caps, allowPerms, in.ClassicPassedOver, effort, time.Now(),
	)
	if permAuthChanged && in.ClassicPassedOver {
		n.ccPlugins.cancelPermissions(in.SessionID, pid)
	}
	if changed {
		n.notifySessionsSoon()
	}
	if immediate != nil {
		return http.StatusOK, peer.PluginDelivery{Messages: []peer.PluginMessage{}, Settings: immediate, Permissions: allowPerms, Elicitation: allowPerms}
	}
	if permAuthChanged {
		return http.StatusOK, peer.PluginDelivery{Messages: []peer.PluginMessage{}, Permissions: allowPerms, Elicitation: allowPerms}
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case d := <-poll:
		d.Permissions = n.ccPlugins.PermissionsAuthorized(in.SessionID, pid)
		d.Elicitation = d.Permissions
		return http.StatusOK, d
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
	if !n.ccPlugins.PollEnded(in.SessionID, poll, time.Now()) {
		select {
		case d := <-poll: // handed over as the poll ended
			d.Permissions = n.ccPlugins.PermissionsAuthorized(in.SessionID, pid)
			d.Elicitation = d.Permissions
			return http.StatusOK, d
		default:
		}
	}
	authorized := n.ccPlugins.PermissionsAuthorized(in.SessionID, pid)
	return http.StatusOK, peer.PluginDelivery{Messages: []peer.PluginMessage{}, Permissions: authorized, Elicitation: authorized}
}

// ccPluginReportCompaction records a main-loop compaction for a pane-less claude outside Persona's terminals. The
// plugin's report only drives the live line when the session is watched: it changes nothing in the session or transcript.
func (n *Node) ccPluginReportCompaction(pid int, c claudeProc, phase, trigger string) (int, any) {
	if !peer.ValidCompactionReport(phase, trigger) {
		return http.StatusBadRequest, map[string]any{"error": "invalid"}
	}
	if !n.ccPluginServes(c) || outsidePane(c) != "" || n.livePane(c.SessionID) != "" {
		return http.StatusOK, map[string]any{"ok": false}
	}
	switch phase {
	case "start":
		now := time.Now()
		n.ccPlugins.BeginCompaction(c.SessionID, peer.PluginCompaction{
			Pid: pid, ProcStart: claudeFileStart(c.ProcStart), Trigger: trigger, Started: now,
		}, now)
	case "end":
		n.ccPlugins.EndCompaction(c.SessionID, pid)
	}
	n.wakeCompactionLive(c.SessionID)
	return http.StatusOK, map[string]any{"ok": true}
}

// writeCCPluginHTTP marshals and writes one plugin HTTP response.
func writeCCPluginHTTP(c net.Conn, status int, body any) {
	b, _ := json.Marshal(body)
	peer.WriteHTTP(c, status, b)
}

// liveClaudeOf is the running claude whose process is pid.
func (n *Node) liveClaudeOf(pid int) (claudeProc, bool) {
	for _, c := range n.liveClaudes() {
		if c.pid == pid {
			return c, true
		}
	}
	return claudeProc{}, false
}

// ownerInputExact delegates the strict owner-mark predicate to peer.
func ownerInputExact(params json.RawMessage) bool { return peer.OwnerInputExact(params) }

// ownerDelivery is where the send says how the owner's message went in (a tmux pane, the plugin or the inbox), for
// session.send's answer.
type ownerDelivery struct{ as, reason string }

type ownerDeliveryKey struct{}

// withOwnerDelivery marks a send as the owner's own message (owner_input): an outside Claude's tmux pane takes it as
// terminal input; without a pane, sendOutside may hand it to the plugin.
func withOwnerDelivery(ctx context.Context) (context.Context, *ownerDelivery) {
	d := new(ownerDelivery)
	return context.WithValue(ctx, ownerDeliveryKey{}, d), d
}

// ownerDeliveryOf is the send's ownerDelivery, nil for a message that is not the owner's own.
func ownerDeliveryOf(ctx context.Context) *ownerDelivery {
	d, _ := ctx.Value(ownerDeliveryKey{}).(*ownerDelivery)
	return d
}

// ccPluginSend hands text, the owner's own message, to the plugin in claude c, which has session id open. true when the
// session took it as the person's input: the transcript shows the prompt (or its queue entry), or the plugin said it
// submitted it. false with why it did not, nothing submitted (the caller sends it through the inbox).
//
// At rest the prompt starts a turn. While a turn runs, and while the session waits on a dialog (a permission prompt, a
// plan to approve: sendOutside sends the answer to a question at priority now, never here), Claude Code writes the
// prompt's queue entry at once and runs it as the person's words when the turn ends; a session in bypassPermissions
// mode does not hold it, as it can hold an inbox message (measured with Claude Code 2.1.329, 2026-11-22: docs/
// integrations/claude-integration.md "Owner input through the Persona plugin"). Only a plugin that says busy_input
// gets it then: an older one waits on its submit until that turn, polling nothing meanwhile.
func (n *Node) ccPluginSend(ctx context.Context, c claudeProc, id, text string) (bool, string) {
	if n.ccPlugins.Session(id, c.pid, time.Now()) == nil && !n.ccPluginRejoined(ctx, c, id) {
		return false, peer.RelayNoPlugin
	}
	idle := claudeowner.MapBgStatus(c.Status) == proto.StatusIdle
	working := c.Status == "busy" || c.Status == "waiting"
	switch {
	case idle:
	case working && n.ccPlugins.BusyInputCapable(id, c.pid, time.Now()):
	case working:
		return false, peer.RelayOutdated
	default:
		return false, peer.RelayBusy
	}
	anchor := peer.NewTranscriptAnchor(n.transcriptPath(id))
	m := peer.PluginMessage{ID: strings.ReplaceAll(newUUID(), "-", ""), Text: text, DeadlineMS: time.Now().Add(ccPluginSubmitWait).UnixMilli()}
	acks := n.ccPlugins.Expect(id, m.ID)
	defer n.ccPlugins.Settle(id, m.ID)
	if !n.ccPlugins.HandOver(ctx, id, c.pid, peer.PluginDelivery{Messages: []peer.PluginMessage{m}}, ccPluginPickupWait) {
		return false, peer.RelayUnavailable
	}
	deadline := time.Now().Add(ccPluginConfirmWait)
	submitted := false
	cursor := peer.NewPluginTranscriptCursor(text)
	for {
		anchor.Path = n.transcriptPath(id)
		obs := cursor.ObserveContext(ctx, anchor)
		if obs.Seen {
			if claudeowner.VerifyPluginEnqueueLive(obs) {
				markSendQueued(ctx)
			}
			return true, ""
		}
		if submitted && !idle {
			return true, "" // the ACK confirms submission, but not that the message is still queued
		}
		if time.Now().After(deadline) {
			if submitted {
				return true, "" // its turn started with it (the plugin's submit resolves then); the line is late
			}
			log.Printf("send %s: the plugin took it and nothing showed it went in within %s", id, ccPluginConfirmWait)
			return false, peer.RelayUnconfirmed
		}
		select {
		case a := <-acks:
			if !a.Submitted {
				log.Printf("send %s: the plugin did not submit it (%s)", id, a.Reason)
				return false, peer.RelayRefused
			}
			submitted = true
		case <-ctx.Done():
			return false, peer.RelayUnconfirmed
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// ccPluginInterrupt asks Persona's plugin in claude c to abort the running main-loop turn via $.turn.abort.
// Returns true when the plugin confirmed the abort (or the turn settled while the abort was in flight); false when no
// interrupt-capable plugin answered or it declined, leaving interruptOutside to fall back to the peer inbox.
func (n *Node) ccPluginInterrupt(ctx context.Context, c claudeProc, id string) bool {
	if c.Status != "busy" || !n.ccPlugins.InterruptCapable(id, c.pid, time.Now()) {
		return false
	}
	req := peer.PluginInterrupt{
		ID:         strings.ReplaceAll(newUUID(), "-", ""),
		DeadlineMS: time.Now().Add(ccPluginSubmitWait).UnixMilli(),
	}
	acks := n.ccPlugins.Expect(id, req.ID)
	defer n.ccPlugins.Settle(id, req.ID)
	if !n.ccPlugins.HandOver(ctx, id, c.pid, peer.PluginDelivery{Messages: []peer.PluginMessage{}, Interrupt: &req}, ccPluginPickupWait) {
		return false
	}
	deadline := time.Now().Add(ccPluginSubmitWait)
	for {
		if now, ok := n.outsideClaude(id); !ok || now.Status != "busy" {
			log.Printf("interrupt %s: claude %d settled after Persona's plugin took the stop", id, c.pid)
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case a := <-acks:
			if a.Submitted {
				log.Printf("interrupt %s: claude %d aborted its turn through Persona's plugin", id, c.pid)
				return true
			}
			log.Printf("interrupt %s: the plugin did not abort (%s); falling back to inbox", id, a.Reason)
			return false
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// ccPluginPermRequest is the /permission request body: the hook input plus the
// plugin's request id and wait bound.
type ccPluginPermRequest struct {
	hookInput
	ReqID  string `json:"req_id"`
	WaitMS int64  `json:"wait_ms"`
}

// ccPluginPermDoneRequest is the /permission-done request body.
type ccPluginPermDoneRequest struct {
	SessionID string          `json:"session_id"`
	ReqID     string          `json:"req_id"`
	ReqIDs    []string        `json:"req_ids"`
	ToolUseID string          `json:"tool_use_id"`
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
	TurnID    string          `json:"turn_id"`
	AgentID   string          `json:"agent_id"`
	Reason    string          `json:"reason"`
}

// Type aliases retained only for out-of-scope root test/consumer files
// (model_switch_test.go, claudedesktop_models_test.go, claudedesktop_new_test.go).
type (
	ccPluginSettings = peer.PluginSettings
	ccPluginDelivery = peer.PluginDelivery
	ccPluginAck      = peer.PluginAck
	ccPluginCaps     = peer.PluginCaps
	ccPluginEffort   = peer.PluginEffort
	ccPluginSession  = peer.PluginSession
)

// ccPluginRegistry wraps the peer state machine with the Node-generation-shared
// permission ledger and per-Node test seams (keeping node.go untouched).
type ccPluginRegistry struct {
	peer.PluginRegistry
	// ledger is the permission authority. nil until bound to the shared Resident
	// ledger or lazily created as this registry's private ledger.
	ledger *resident.PermLedger
	// Per-Node overrides replacing former mutable package globals.
	serveOverride func(claudeProc) bool
	installedFor  func(string) bool
	rejoinWait    time.Duration
}

// permLedger returns the permission ledger, creating a private one for a
// zero-value/standalone registry. Lock order: registry lock -> ledger lock.
func (r *ccPluginRegistry) permLedger() *resident.PermLedger {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if r.ledger == nil {
		r.ledger = resident.NewPermLedger()
	}
	return r.ledger
}

// bindPermLedger shares the process-long Resident ledger with every Node
// generation assembled in AttachWithTransport.
func (r *ccPluginRegistry) bindPermLedger(l *resident.PermLedger) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.ledger = l
}

// Minimal lowercase forwarders retained only for out-of-scope sibling callers
// (sessions.go, claudestatus.go, claudebg.go, modes.go, claudedesktop_open.go,
// claudedesktop_new_test.go).
func (r *ccPluginRegistry) endCompaction(id string, pid int) { r.EndCompaction(id, pid) }
func (r *ccPluginRegistry) compaction(id string) (peer.PluginCompaction, bool) {
	return r.Compaction(id)
}
func (r *ccPluginRegistry) polled(id string, pid int, version, engine string, caps peer.PluginCaps, allowPerms, classicPassedOver bool, effort peer.PluginEffort) (chan peer.PluginDelivery, chan struct{}, *peer.PluginSettings, bool, bool) {
	return r.Polled(id, pid, version, engine, caps, allowPerms, classicPassedOver, effort, time.Now())
}
func (r *ccPluginRegistry) observedEffort(id string) (peer.PluginEffort, int) {
	return r.ObservedEffort(id, time.Now())
}
func (r *ccPluginRegistry) interruptCapable(id string, pid int) bool {
	return r.InterruptCapable(id, pid, time.Now())
}
func (r *ccPluginRegistry) moveQueuedSettings(oldID, newID string) {
	r.MoveQueuedSettings(oldID, newID)
}

func (r *ccPluginRegistry) notePersonaHook(sessionID string, pid int) {
	r.NotePersonaHook(sessionID, pid, time.Now())
	r.cancelPermissions(sessionID, pid)
}

func (r *ccPluginRegistry) hasActivePermission(sessionID string) bool {
	return r.permLedger().HasActive(sessionID)
}

func (r *ccPluginRegistry) coversAsk(sessionID, toolUseID string) bool {
	return r.permLedger().CoversAsk(sessionID, toolUseID)
}

func (r *ccPluginRegistry) cancelPermissions(sessionID string, pid int) {
	for _, p := range r.permLedger().CancelSession(sessionID, pid) {
		p.CancelAsPassthrough()
	}
}

func (r *ccPluginRegistry) completePerm(req ccPluginPermDoneRequest, pid int) []*resident.Perm {
	key := ""
	if req.ToolName != "" && req.ReqID == "" && len(req.ReqIDs) == 0 {
		key = hooks.PermissionKey(hookInput{
			SessionID: wireids.SessionID(req.SessionID),
			AgentID:   hookwire.AgentID(req.AgentID),
			ToolName:  req.ToolName,
			ToolInput: hookwire.Payload(req.ToolInput),
		})
	}
	proj := resident.NewPermCompleteRequest(req.SessionID, pid, req.ReqID, req.ReqIDs,
		string(req.ToolUseID), req.AgentID, req.ToolName, key, req.Reason == "turn_complete")
	return r.permLedger().Complete(proj, time.Now())
}

// acquirePerm joins the process-long permission ledger.
func (r *ccPluginRegistry) acquirePerm(req ccPluginPermRequest, pid int, permKey string) (entry *resident.Perm, startAsk, alreadyDone bool) {
	proj := resident.NewPermRequest(string(req.SessionID), pid, req.ReqID, string(req.ToolUseID),
		req.ToolName, string(req.AgentID), permKey)
	return r.permLedger().Acquire(proj, time.Now())
}

// seedActivePermForTest installs one open permission entry (used by claudestatus_test.go).
func (r *ccPluginRegistry) seedActivePermForTest(sessionID string) {
	ledger := r.permLedger()
	entry := resident.NewPermForTest(resident.NewPermRequest(sessionID, 0, "seed", "", "Bash", "", ""), time.Now())
	ledger.SeedForTest(entry)
}
