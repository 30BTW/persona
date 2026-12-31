package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Guest conversations (the hub's assistant/guest.go, docs/assistant/assistant.md ("Guest conversations")): an assistant conversation that
// answers someone else for the user. It runs on Claude Code (no other agent or runtime), never in the warm spare, and its
// process has no built-in tools (--tools "") and none of the owner's Claude Code setup (assistant.GuestSettingArgs,
// guestSettingsFile: no user settings, CLAUDE.md or AGENTS.md files, rules or auto memory). It loads only Persona's MCP
// server (strict MCP config, no user's or extensions' servers), and only its own tools. The hub lists and runs only those
// for it and gives it no live snapshot; the tools it has are kept in its record.View.Guest.
// Guest tool bounds and admission rules live in the node-free
// sessionexec/assistant core (W9-D5).
// meetingGuestDefaultBuiltinTools is the default read-only web search built-in exposed to Claude Code meeting
// rooms; WebFetch is added only when the hub explicitly grants guest.web_read=true.
// Local filesystem, shell, edit, agent, and skill tools remain stripped.
const (
	meetingGuestDefaultBuiltinTools = assistant.MeetingGuestDefaultBuiltinTools
	meetingGuestWebReadBuiltinTools = assistant.MeetingGuestWebReadBuiltinTools
)

// guestParams is assistant.send's guest: the tools of Persona's it may use, its kind ("" an extension's,
// guestMeeting a meeting's room), and for meeting rooms whether read-only web built-ins are enabled.
type guestParams struct {
	Tools   []string `json:"tools"`
	Kind    string   `json:"kind,omitempty"`
	WebRead *bool    `json:"web_read,omitempty"`
}

// guestRuntimePolicy is the engine-agnostic isolation contract forwarded to an attested runtime advertising
// caps.guest_isolation on session.start and session.send (#20011).
type guestRuntimePolicy = agentexec.GuestPolicy

// guestMeeting is the kind of a meeting's room conversation (docs/assistant/meeting-minutes.md "The room
// conversation"): its own directory below the guest-meeting state directory, and, as every guest, nothing of the
// owner's Claude Code setup in any of its processes (assistant.GuestSettingArgs).
const guestMeeting = assistant.GuestMeeting

// guestVisitor is the runtime guest_policy.kind used to isolate a visitor session on a caps.guest_isolation runtime.
const guestVisitor = assistant.GuestVisitor

// guestVisitorAgentRoom marks beginGuestStart tokens issued for a visitor-spawned Agent (session.start) so
// attestSessionGuest persists Visitor=true without setting RuntimeAssistant=true.
const guestVisitorAgentRoom = "visitor_agent"

// knowsConversation: the node has conversation id already (a process, or its transcript): a start under it is that
// conversation, not a second one. A state alone is not: a guest's is written before its first process starts, and
// one that failed to start left nothing to resume; its start asked again starts it.
func (n *Node) knowsConversation(id string) bool {
	return n.localSessionProc(id) != nil || n.transcriptPath(id) != ""
}
func (n *Node) localSessionProc(id string) *nodeassistant.Process {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.processes.Session(id)
}

// errGuestAgent refuses a guest conversation anything but Claude Code on the CLI.
var errGuestAgent = errors.New("a guest conversation runs on Claude Code only (its built-in tools can be taken away there)")

// assistantGuestPrepare makes a guest conversation's directory and writes only its instructions there. A meeting's
// room (kind meeting) gets a directory of its own below the guest-meeting state directory; the answer then says the
// node starts rooms ("kind", "start_ids": a start under a given session id), which a hub needs before it opens one:
// an older node answers neither.
func (n *Node) assistantGuestPrepare(params json.RawMessage) (any, error) {
	reply, err := nodeassistant.W122GuestPrepare(w122GuestDeps{n: n}, params)
	if err != nil {
		return nil, err
	}
	if reply.Meeting() {
		return map[string]any{
			"cwd": reply.Cwd(), "kind": reply.Kind(), "start_ids": reply.StartIDs(),
			"max_tools": reply.MaxTools(), "web_read": reply.WebRead(),
		}, nil
	}
	return map[string]any{"cwd": reply.Cwd()}, nil
}

var uuidRe = assistant.UUIDPattern

// assistantGuestDelete removes a meeting's room (assistant.guest_delete {dir, session_id}, at its transcript's cut or
// with its recording): its process, its transcript and every file saved for it in its directory. Only a room's: the
// session must be a meeting guest of this node, or (its state gone) have its transcript under the room's directory's
// project; anything else is refused. Removing what is gone already is not an error.
func (n *Node) assistantGuestDelete(params json.RawMessage) (any, error) {
	return n.assistantGuestDeleteCtx(context.Background(), params)
}
func (n *Node) assistantGuestDeleteCtx(ctx context.Context, params json.RawMessage) (any, error) {
	if err := nodeassistant.W122GuestDeleteRoom(w122GuestDeps{n: n}, n.state, n.state.RevokedGuestInfo, ctx, params); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": true}, nil
}

func (n *Node) guestKindOf(id string) string {
	return nodeassistant.W122GuestKindOf(w122GuestDeps{n: n}, id)
}

// roomFor reports whether a row of the given guest kind under cwd is a meeting room. A nil pass resolves the directory
// afresh, like the runtime attestation paths do.
func (n *Node) roomFor(kind, cwd string, pass *listRound) bool {
	return kind == guestMeeting ||
		(kind == "" || kind == "revoked") && pass.guestDirs().room(n, cwd)
}
func (n *Node) guestSessionInfo(id, fallbackCwd string) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	return n.guestSessionInfoLookup(id, fallbackCwd, true, nil)
}
func (n *Node) guestSessionInfoFast(id, fallbackCwd string) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	return n.guestSessionInfoLookup(id, fallbackCwd, false, nil)
}

// awaitStateLoaded waits for initial hub state loading to finish before evaluating guest/assistant identity
// on mutating or tool-serving RPCs. If the initial hub state load failed and reloadState is retrying, it fails
// closed until stateReady closes rather than proceeding with empty session state.
func (n *Node) awaitStateLoaded(ctx context.Context) error {
	if n == nil || n.state == nil {
		return nil
	}
	if n.state.IsLoading() {
		if err := n.state.Loaded(ctx); err != nil {
			return err
		}
	}
	return nodekit.AwaitStateChannels(ctx, n.stateReady, n.stateMissed)
}
func (n *Node) checkAgentVisitor(ctx context.Context, resume, given, cwd string, marked bool) (bool, error) {
	return nodeassistant.W122GuestCheckAgentVisitor(w122GuestDeps{n: n}, ctx, resume, given, cwd, marked, errGuestAgent, errRoomRecord)
}

// guestDirMemo keeps guest-directory answers by working directory and root spellings by kind for one list pass.
// A nil memo uses current filesystem results.
type guestDirMemo struct {
	pass *listRound
	seen map[guestDirKey]bool
	memo assistant.GuestDirMemo
}
type guestDirKey struct{ name, cwd string }

func (m *guestDirMemo) room(n *Node, cwd string) bool {
	return m.of(n, "guest-meeting", cwd, meetingRoomCwdIn)
}
func (m *guestDirMemo) ext(n *Node, cwd string) bool { return m.of(n, "guest", cwd, extensionGuestDir) }

// of runs the full check only when cwd could be under a guest root, with links resolved on either side.
func (m *guestDirMemo) of(n *Node, name, cwd string, check func(string, []string, *listFS) bool) bool {
	cwd = proto.ExpandHome(strings.TrimSpace(cwd), n.home)
	if cwd == "" {
		return false
	}
	var pass *listRound
	var inner *assistant.GuestDirMemo
	if m != nil {
		if v, ok := m.seen[guestDirKey{name, cwd}]; ok {
			return v
		}
		pass, inner = m.pass, &m.memo
	}
	v := inner.Match(name, cwd, pass.ownPersona(n).dirs, guestPathResolver(pass.files()), identity.NodePath, func(c string, bases []string) bool { return check(c, bases, pass.files()) })
	if m != nil {
		m.seen[guestDirKey{name, cwd}] = v
	}
	return v
}
func (n *Node) guestSessionInfoLookup(id, fallbackCwd string, lookDisk bool, pass *listRound) (isGuest, isRoom bool, kind string, tools []string, cwd string) {
	return nodeassistant.W122GuestResolveSession(w122GuestDeps{n: n, pass: pass, lookDisk: lookDisk}, subagentSep, id, fallbackCwd)
}
func (n *Node) validateGuestRuntimePolicy(isRoom bool, kind string, tools []string, cwd string) error {
	return nodeassistant.W122GuestValidateRuntimePolicy(w122GuestDeps{n: n}, isRoom, kind, tools, cwd, errRoomRecord, errGuestAgent)
}
func guestPathResolver(pass *listFS) assistant.PathResolver {
	if pass == nil {
		return nodeassistant.W122GuestDefaultPathResolver()
	}
	return nodeassistant.W122GuestPathResolver(func(path string) string { return workspaceDiskCaseIn(path, pass) }, pass.realPath)
}
func (n *Node) isOwnerAssistantOrSpacePath(cwd string) bool {
	return nodeassistant.W122GuestOwnerAssistantOrSpacePath(cwd, n.ownPersonaOf().dirs, realPath, guestPathResolver(nil))
}

// guestExtensionCwd reports whether cwd is (or is nested inside) this node's extension guest directory (.persona/guest
// in any state root spelling), matching lexical, symlink-resolved, and case-folded paths on macOS/Windows.
func (n *Node) guestExtensionCwd(cwd string) bool {
	return (*guestDirMemo)(nil).ext(n, cwd)
}
func extensionGuestDir(cwd string, bases []string, pass *listFS) bool {
	return nodeassistant.W122GuestExtensionGuestDir(cwd, bases, guestPathResolver(pass))
}
func (n *Node) checkGuestCwd(isRoom bool, cwd string) error {
	return nodeassistant.W122GuestCheckCwd(w122GuestDeps{n: n}, isRoom, cwd, errRoomRecord, errGuestAgent)
}

// guestCaller reports whether the socket peer runs inside a guest process tree.
func (n *Node) guestCaller(c net.Conn) bool {
	if id, ok := n.assistantCaller(c); ok && id != "" {
		if guest, _, _, _, _ := n.guestSessionInfo(id, ""); guest {
			return true
		}
	}
	if c == nil || n.runtimes == nil {
		return false
	}
	pid, err := peerPID(c)
	if err != nil {
		return false
	}
	id, _, ok := n.runtimeWorkerSessionInLine(lineage(pid, parentPID), nil, parentPID)
	if !ok || id == "" {
		return false
	}
	guest, _, _, _, _ := n.guestSessionInfo(id, "")
	return guest
}

// sessionPeer reports whether the peer descends from an assistant process, an assistant-capable runtime host or a tracked
// runtime worker.
func (n *Node) sessionPeer(c net.Conn) bool {
	if c == nil {
		return false
	}
	pid, err := peerPID(c)
	if err != nil {
		return false
	}
	line := lineage(pid, parentPID)
	if _, ok := assistantIn(line, n.localAssistantRoots()); ok || slices.ContainsFunc(line[1:], func(pid int) bool {
		_, ok := n.liveClaudeForPID(pid)
		return ok || len(n.panesForKnownPID(pid)) > 0
	}) {
		return true
	}
	if n.runtimes == nil || n.runtimes.assistantIn(line) != nil {
		return n.runtimes != nil
	}
	_, _, worker := n.runtimeWorkerSessionInLine(line, nil, parentPID)
	return worker
}

// guestOrUnloadedAssistantSockCaller guards sensitive endpoints against guest and visitor workers while hub state is still
// loading.
func (n *Node) guestOrUnloadedAssistantSockCaller(ctx context.Context, c net.Conn) bool {
	kept := func() bool { return n.guestCaller(c) || n.closedRuntimeWorkerCaller(c) || n.visitorCommand(c) }
	if kept() {
		return true
	}
	if n.state == nil || n.recordsLoaded() || !n.sessionPeer(c) {
		return false
	}
	return n.awaitStateLoaded(ctx) != nil || kept()
}

// visitorCommand reports whether the peer is a command in a visitor session.
func (n *Node) visitorCommand(c net.Conn) bool {
	id, unsure := n.requestOf(c, 1)
	if len(unsure) > 0 || id == "" {
		return len(unsure) > 0
	}
	p := n.localSessionProc(id)
	return p == nil || p.HasStarted()
}

// localGuestLauncherBootstrap decides whether c is the initial managed-launcher bootstrap of a local guest and returns its
// process.
func (n *Node) localGuestLauncherBootstrap(ctx context.Context, c net.Conn, launcherName string) (*nodeassistant.Process, bool) {
	if c == nil || strings.TrimSpace(launcherName) == "" || n.awaitStateLoaded(ctx) != nil || n.closedRuntimeWorkerCaller(c) {
		return nil, false
	}
	pid, err := peerPID(c)
	if err != nil {
		return nil, false
	}
	id, local, ok := n.assistantOriginInLine(lineage(pid, parentPID), parentPID)
	if !ok || !local || id == "" {
		return nil, false
	}
	p := n.localSessionProc(id)
	launcher, awaits := p.AwaitsGuestLauncher()
	if !awaits {
		return nil, false
	}
	if isGuest, _, kind, tools, _ := n.guestSessionInfo(id, p.StartedWith().Cwd); !isGuest || assistant.CheckGuestToolsForKind(kind, tools) != nil {
		return nil, false
	}
	if _, managed := n.managed.Launcher(launcher); managed && launcherName != launcher {
		return nil, false
	}
	return p, true
}
func (n *Node) isMeetingRoomTranscriptPathIn(src string, pass *listRound) bool {
	_, meeting := n.guestTranscriptPathIn(src, pass)
	return meeting
}
func (n *Node) isGuestTranscriptPathIn(src string, pass *listRound) bool {
	guest, _ := n.guestTranscriptPathIn(src, pass)
	return guest
}
func (n *Node) guestTranscriptPathIn(src string, pass *listRound) (guest, meeting bool) {
	return guestTranscriptPath(src, nodeassistant.W122GuestPathFold(), func() ownPersona { return pass.ownPersona(n) })
}
func guestTranscriptPath(src string, fold bool, own func() ownPersona) (guest, meeting bool) {
	return nodeassistant.W122GuestTranscriptPath(src, fold, func() nodeassistant.W122GuestProjectMarkers {
		persona := own()
		return nodeassistant.NewW122GuestProjectMarkers(persona.meetingProjects, persona.guestProjects)
	})
}
func (n *Node) roomCwd(cwd string) bool { return (*guestDirMemo)(nil).room(n, cwd) }
func meetingRoomCwdIn(cwd string, bases []string, pass *listFS) bool {
	return nodeassistant.W122GuestMeetingRoomCwdIn(cwd, bases, guestPathResolver(pass))
}

// errRoomRecord refuses to run a meeting's room whose record lost its tools: without them its process would get the
// assistant's.
var errRoomRecord = errors.New("this meeting's room lost its record on this computer: it does not run without it")

// guestIsolation adds to a guest's settings s what keeps the owner's instructions out: the CLAUDE.md and AGENTS.md
// files and rules of every directory above cwd and of its profile (configDir, "" for none) excluded, no auto-memory.
// --setting-sources project still reads a directory above cwd as a project's: below the home that is
// ~/.claude/CLAUDE.md and every ~/.claude/rules file (#5786), which claudeMdExcludes takes as paths or globs. AGENTS.md
// is read in place of CLAUDE.md where the guest's directory has none of its own.
func guestIsolation(s map[string]any, cwd, home, configDir string) {
	nodekit.ApplyGuestIsolation(s, assistant.ClaudeMdExcludeFiles(cwd, home, configDir, realPath, os.Getenv("CLAUDE_CONFIG_DIR")))
}

func (n *Node) startProfile(asked, guestKind string, resume bool) string {
	return nodeassistant.W122GuestStartProfile(asked, guestKind, resume, n.sessionScope != nil)
}

// guestSettingsFile writes guest id's settings: assistant.GuestSettingsKeys of its profile's settings.json (configDir's, "" for
// none), which --setting-sources project leaves out (a gateway and its token in its env, an apiKeyHelper), with those
// of settings (a file or JSON, "" for none) over them as Claude Code ranks them (env merged by name), Persona's own
// hooks when they go in --settings (personaHooks: no plugin carries them) and guestIsolation. A room's file is named
// for the room, another guest's for the guest.
func (n *Node) guestSettingsFile(id, cwd, configDir, settings string, personaHooks bool) (string, error) {
	return n.isolatedSettingsFile(id, cwd, configDir, settings, personaHooks, false)
}
func (n *Node) visitorSettingsFile(id, cwd, configDir, settings string, personaHooks bool) (string, error) {
	return n.isolatedSettingsFile(id, cwd, configDir, settings, personaHooks, true)
}
func (n *Node) isolatedSettingsFile(id, cwd, configDir, settings string, personaHooks, visitor bool) (string, error) {
	hookPath := ""
	if personaHooks {
		hookPath = filepath.Join(n.dir, map[bool]string{true: "claude-settings.json", false: "assistant-settings.json"}[visitor && !n.isAssistantSession(id)])
	}
	excludeFn := assistant.ClaudeMdExcludeFiles
	if visitor {
		excludeFn = assistant.VisitorClaudeMdExcludeFiles
	}
	b, err := nodekit.BuildIsolatedSettings(configDir, settings, hookPath, cwd, n.home, assistant.GuestSettingsKeys, excludeFn(cwd, n.home, configDir, realPath, os.Getenv("CLAUDE_CONFIG_DIR")), visitor, readLauncherSettings)
	if err != nil {
		return "", err
	}
	return writeSettings(cmp.Or(n.dir, filepath.Join(n.home, ".persona")), nodekit.IsolatedSettingsName(id, visitor, n.guestKindOf(id) == guestMeeting), b)
}
func (n *Node) isVisitorSession(id string) bool {
	if n == nil || id == "" {
		return false
	}
	return nodeassistant.W122GuestSessionFlag(w122GuestDeps{n: n}, subagentSep, id, true)
}

// visitorRun answers a runtime what goes in front of the program of a session's own process (nodekit.VisitorRun).
func (n *Node) visitorRun(ctx context.Context, params json.RawMessage) (any, error) {
	return nodekit.VisitorRun(params, n.bin, n.awaitStateLoaded(ctx), n.isVisitorSession)
}

// requestOf is visitorIn for the peer process or its parents alone.
func (n *Node) requestOf(c net.Conn, from int) (session string, unsure []string) {
	if pid, err := peerPID(c); err == nil {
		return n.visitorIn(lineage(pid, parentPID), from, 0)
	}
	return "", nil
}

// visitorIn attributes a process lineage to a visitor session, or reports the sessions it may belong to. from is where in
// line a session may run; below a visitor's program the attribution is the visitor's or unsure, never the owner's.
func (n *Node) visitorIn(line []int, from, self int) (session string, unsure []string) {
	session, unsure = n.visitorAbove(line[min(from, len(line)):], self)
	left, may := nodekit.VisitorLeft(line, n.isVisitorSession, func(pid int) bool { return len(n.panesForKnownPID(pid)) > 0 })
	if left != "" || session == "" && len(unsure) == 0 {
		return left, may
	}
	return session, unsure
}

// visitorAbove is visitorIn by the sessions known to run in line.
func (n *Node) visitorAbove(line []int, self int) (session string, unsure []string) {
	at, live := nodeassistant.W122GuestVisitorsNow(w122GuestDeps{n: n})
	if !live && !slices.ContainsFunc(line, func(pid int) bool {
		id, _ := n.sessionOfProcess(pid)
		return n.isVisitorSession(id)
	}) {
		return "", nil
	}
	if !n.panes.View().LastPanesKnown() {
		_ = n.refreshHosts(context.Background())
	}
	delete(at, self)
	line, roots := nodekit.Below(line, nodeLineage()), n.localAssistantRoots()
	for _, pid := range line {
		ids := []string{roots[pid]}
		if c, ok := n.liveClaudeForPID(pid); ok {
			ids = append(ids, c.SessionID)
		}
		for _, pane := range n.panesForKnownPID(pid) {
			ids = append(ids, n.paneCaller(pane))
		}
		if i := slices.IndexFunc(ids, n.isVisitorSession); i >= 0 {
			return ids[i], nil
		}
	}
	if id, _, ok := n.runtimeWorkerSessionInLine(line, nil, parentPID); ok && n.isVisitorSession(id) {
		return id, nil
	}
	if n.state != nil {
		for id := range n.state.Visitors() {
			if a, runs := n.agent(id); runs && n.paneMatchesHostProcesses(context.Background(), a.PaneID, line) {
				return id, nil
			}
		}
	}
	for i := len(line) - 1; i >= 0; i-- { // from the outside: a runtime inside a visitor's session does not say whose a process is
		id, runtime := n.sessionOfProcess(line[i])
		if in, unsure := at.Of(line[slices.Index(line, runtime)+1:]); id == "" || in != "" || len(unsure) > 0 {
			continue
		} else if n.isVisitorSession(id) {
			return id, nil
		}
		delete(at, runtime) // the owner's: what else that runtime runs is not asking
	}
	return at.Of(line)
}

// claimVisitor makes id a visitor's session, unless it was there before the start (before; nil when that is not known)
// or is no id a runtime may give.
func (n *Node) claimVisitor(id string, before map[string]bool, start recordwire.VisitorStart) error {
	if before == nil || before[id] || !runtimeIDRe.MatchString(id) || !n.state.ReserveVisitor(id, start) {
		return nodekit.ErrVisitorMismatch
	}
	return nil
}

// startVisitorAs readies a visitor's start on h under id, which the hub gives and h is to answer with (VisitorRuntime; no
// other start is held to it): it is kept as the visitor's, with the process it will run in, before h is asked. The func
// takes h's answer: one that names another session is refused (visitorAstray).
func (n *Node) startVisitorAs(ctx context.Context, h *runtimeConn, before map[string]bool, id, cwd, launcher string) (func(answer string, err error) error, error) {
	if nodekit.VisitorRuntime(ctx) == "" {
		return func(_ string, err error) error { return err }, nil
	}
	known := n.isVisitorSession(id) // the same start asked again
	if nodekit.VisitorElsewhere(ctx, h.id()) || !known && before[id] {
		return nil, nodekit.ErrVisitorMismatch
	} else if !n.runtimes.startsVisitor(h, id) {
		return nil, nodekit.ErrVisitorSystem
	}
	start := recordwire.VisitorStart{Launcher: launcher, Cwd: cwd, Engine: engineRuntimes[h.id()], Process: n.runtimes.runsIn(id, ""), Began: time.Now().UTC()}
	if !known {
		if err := n.claimVisitor(id, before, start); err != nil {
			n.runtimes.visitorsStart((*nodekit.SessionProcesses).NotStarted, id)
			return nil, err
		}
	}
	n.state.NoteVisitorProcesses(n.runtimes.runsIn)
	return func(answer string, err error) error {
		if err == nil && answer != id {
			n.visitorAstray(ctx, h, before, id, answer, start)
			err = nodekit.ErrVisitorMismatch
		} else if runtimeextras.StartRefused(err) {
			n.runtimes.visitorsStart((*nodekit.SessionProcesses).NotStarted, id) // the id stays the visitor's
		}
		n.state.NoteVisitorProcesses(n.runtimes.runsIn)
		return err
	}, nil
}

// visitorAstray takes the answer of h to visitor's start id when it names another session. What h started stays the
// visitor's (SessionProcesses.Astray). A session nothing was known of is noted as the visitor's and stopped; one that was
// there, or that another start may have made meanwhile, is left as it is.
func (n *Node) visitorAstray(ctx context.Context, h *runtimeConn, before map[string]bool, id, answer string, start recordwire.VisitorStart) {
	theirs := answer != "" && !before[answer] && !n.runtimes.underWay.MayBe(h.id(), answer) &&
		n.claimVisitor(answer, n.sessionsBefore(true), start) == nil
	n.runtimes.visitorsStart(func(s *nodekit.SessionProcesses, id string) {
		s.Astray(id, map[bool]string{false: answer}[before[answer]], theirs)
	}, id)
	if !theirs {
		return
	}
	n.logVisitorWithoutIsolation(answer, h.id())
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = h.peer.Call(stop, "session.interrupt", nodekit.InterruptParams(answer, false, "visitor_astray", "unmatched_visitor_session"), nil) // for a runtime that closes none
	if n.closeUnattestedRuntimeSession(ctx, h, answer) == nil && h.closes() {
		n.runtimes.visitorsStart((*nodekit.SessionProcesses).Stopped, id)
	}
}

// sessionOfProcess is runtimeRegistry.ownerOfProcess; a session that only a visitor's start was answered with, and that no
// record tells of, stands for the visitor's (visitorAstray).
func (n *Node) sessionOfProcess(pid int) (session string, runtime int) {
	session, runtime = n.runtimes.ownerOfProcess(pid)
	if asked := n.runtimes.strayOf(session); asked != "" {
		if _, recorded := n.state.Get(session); !recorded {
			return asked, runtime
		}
	}
	return session, runtime
}

// bindRequest binds a socket tool request to the visitor session its peer process belongs to, rewriting the request in
// place. It reports false when the request may still be of an unidentified visitor.
func (n *Node) bindRequest(ctx context.Context, c net.Conn, req *sockRequest) bool {
	if req.Kind != "mcp.tools" && req.Kind != "mcp.call" && req.Kind != "cli.call" {
		return true
	} else if n.awaitStateLoaded(ctx) != nil {
		return req.Kind == "mcp.tools" // which says itself that the records are not there
	}
	id, unsure := n.requestOf(c, 0)
	if len(unsure) == 1 && req.SessionID == unsure[0] {
		id, unsure = unsure[0], nil
	}
	if id != "" {
		req.SessionID = id
		if n.paneCaller(req.Pane) != id {
			req.Pane = ""
		}
		if n.taskCodexCaller(req.CodexThreadID) != id {
			req.CodexThreadID = ""
		}
	}
	return len(unsure) == 0
}

// runtimeMayAsk reports whether runtime h may ask for tools as session: inside a visitor session, only as that one; and
// not for a session it does not run, or none, while it runs a visitor's (unnamed: that is asked too).
func (n *Node) runtimeMayAsk(ctx context.Context, h *runtimeConn, session string, unnamed bool) bool {
	if n.awaitStateLoaded(ctx) != nil {
		return false
	}
	pid := runtimeConnPID(h)
	if id, unsure := n.visitorIn(lineage(pid, parentPID), 0, pid); len(unsure) > 0 || id != "" && !(session == id && n.runtimes.owns(h, id)) {
		return false
	}
	at, _ := nodeassistant.W122GuestVisitorsNow(w122GuestDeps{n: n})
	return !unnamed || at[pid] == nil || n.runtimes.owns(h, session)
}
func (n *Node) isRouterSession(id string) bool {
	if n == nil || id == "" {
		return false
	}
	return nodeassistant.W122GuestSessionFlag(w122GuestDeps{n: n}, subagentSep, id, false)
}
func (n *Node) routerMCPAttestation(id string) nodekit.RouterMCPAttestation {
	return nodeassistant.W122GuestRouterMCPAttestation(w122GuestDeps{n: n}, subagentSep, id)
}
func (n *Node) guestOf(id string) []string {
	return nodeassistant.W122GuestTools(w122GuestDeps{n: n}, subagentSep, id)
}
func (n *Node) guestMCPSessionID(id string) string {
	return nodeassistant.W122GuestMCPSessionID(w122GuestDeps{n: n}, subagentSep, id)
}
func (n *Node) logVisitorWithoutIsolation(id, runtime string) {
	n.logf("%s", nodekit.VisitorUnisolatedLog(id, runtime))
}
func (n *Node) visitorRuntimeTools(ctx context.Context, id string) []string {
	return n.visitorRuntimeToolsFor(ctx, id, true)
}
func (n *Node) visitorRuntimeToolsFor(ctx context.Context, id string, asAssistant bool) []string {
	return nodeassistant.W122GuestVisitorRuntimeTools(w122GuestDeps{n: n}, ctx, id, asAssistant)
}
func (n *Node) sessionsBefore(capture bool) map[string]bool {
	return nodeassistant.W122GuestSessionsBefore(w122GuestDeps{n: n}, n.state.SessionIDs, capture)
}
func (n *Node) noteUnisolatedVisitorStart(before map[string]bool, visitor bool, s *proto.Session, err error, runtime string) error {
	if !visitor || err != nil || s == nil || s.SessionID == "" {
		return err
	}
	if n.state != nil {
		if before[s.SessionID] && !n.isVisitorSession(s.SessionID) {
			return nodekit.ErrVisitorMismatch
		}
		if n.state.NoteVisitorStart(s.SessionID, s.Cwd, s.Launcher, before, n.resolveAlias) {
			return nodekit.ErrVisitorMismatch
		}
	}
	n.logVisitorWithoutIsolation(s.SessionID, cmp.Or(runtime, s.Agent, s.Launcher, "unknown"))
	return nil
}
func (n *Node) beginRuntimeGuestPolicy(h *runtimeConn, params map[string]any, kind string, tools []string, launcher, cwd, roomID, expectedID string, forceDefaultMode bool) *runtimereg.PendingToken[*runtimeConn] {
	pending, guest := n.beginGuestIsolation(h, kind, tools, launcher, cwd, roomID, expectedID)
	var env map[string]string
	if forceDefaultMode {
		env = n.guestEnvForRuntime(h)
	}
	nodekit.ApplyGuestPolicyParams(params, guest.Token, guest.Policy, env, forceDefaultMode)
	return pending
}

// beginGuestIsolation waits for h to prove, with the token it is given, that it keeps the session apart by the policy.
func (n *Node) beginGuestIsolation(h *runtimeConn, kind string, tools []string, launcher, cwd, roomID, expectedID string) (*runtimereg.PendingToken[*runtimeConn], *agentexec.GuestIsolation) {
	token := randHex(16)
	pending := n.runtimes.beginGuestStart(h, token, kind, tools, launcher, cwd, roomID, expectedID)
	if expectedID == "" {
		pending.SetKnownBefore(n.sessionsBefore(true))
	}
	return pending, &agentexec.GuestIsolation{Token: token, Policy: guestRuntimePolicy{Kind: kind, Tools: slices.Clone(tools), Cwd: cwd, StripBuiltinTools: true, IsolateOwnerSetup: true}}
}
func (n *Node) assistantDirOf(rel string) string {
	return nodeassistant.W122GuestAssistantDirOf(n.dir, n.home, rel)
}
func (n *Node) stateRoot() string { return nodeassistant.W122GuestStateRoot(n.dir, n.home) }
func (n *Node) preparedDir(rel string) (string, error) {
	return nodeassistant.W122GuestPreparedDir(n.dir, n.home, rel)
}
func workspaceDiskCaseIn(path string, pass *listFS) string {
	if pass == nil {
		return nodeassistant.W122GuestWorkspaceDiskCase(path, nil)
	}
	return nodeassistant.W122GuestWorkspaceDiskCase(path, &pass.diskNames)
}

// w122GuestDeps adapts Node state, registries and root-only types to the guest
// cores in node/assistant. The zero pass/lookDisk values serve the non-list
// call paths.
type w122GuestDeps struct {
	n        *Node
	pass     *listRound
	lookDisk bool
}

func (d w122GuestDeps) PreparedDir(rel string) (string, error) { return d.n.preparedDir(rel) }
func (d w122GuestDeps) OwnerPath(cwd string) bool              { return d.n.isOwnerAssistantOrSpacePath(cwd) }
func (d w122GuestDeps) AwaitStateLoaded(ctx context.Context) error {
	return d.n.awaitStateLoaded(ctx)
}
func (d w122GuestDeps) ValidID(id string) bool           { return validID(id) }
func (d w122GuestDeps) RuntimeSessionID(id string) bool  { return runtimeSessionID(id) }
func (d w122GuestDeps) AssistantDirOf(rel string) string { return d.n.assistantDirOf(rel) }
func (d w122GuestDeps) TranscriptPath(id string) string  { return d.n.transcriptPath(id) }
func (d w122GuestDeps) GuestDeleteState(id string) (cwd string, room, known bool) {
	if d.n.state == nil {
		return "", false, false
	}
	st, ok := d.n.state.Get(id)
	return st.Cwd(), d.n.roomFor(st.GuestKind(), st.Cwd(), nil), ok
}
func (d w122GuestDeps) RuntimeListedInfo(id string) (cwd string, hasRow, hasBelongs bool) {
	if d.n.runtimes == nil {
		return "", false, false
	}
	if row, _, ok := d.n.runtimes.rowOf(id); ok {
		return row.Cwd, true, true
	}
	h, _, _ := d.n.runtimes.belongs(id)
	return "", false, h != nil
}
func (d w122GuestDeps) CancelAssistantRecovery(id string) { d.n.cancelAssistantRecovery(id) }
func (d w122GuestDeps) RevokeRuntimeGuestStart(ctx context.Context, id string) {
	if d.n.runtimes == nil {
		return
	}
	d.n.runtimes.revokeGuestStartsForSession(nil, id)
	h, _, _ := d.n.runtimes.belongs(id)
	d.n.closeUnattestedRuntimeSession(ctx, h, id)
}
func (d w122GuestDeps) StopRoomProcess(id string) bool {
	if p := d.n.takeAssistant(id); p != nil && stopAndWait([]*nodeassistant.Process{p}) > 0 {
		return true
	}
	return false
}
func (d w122GuestDeps) RevokedGuestKind(id string) (string, bool) {
	if d.n.state == nil {
		return "", false
	}
	return d.n.state.RevokedGuestKind(id)
}
func (d w122GuestDeps) GuestStateRow(id string) (cwd, kind string, tools []string, room, ok bool) {
	if d.n.state == nil {
		return "", "", nil, false, false
	}
	st, found := d.n.state.Get(id)
	return st.Cwd(), st.GuestKind(), st.Guest(), d.n.roomFor(st.GuestKind(), st.Cwd(), d.pass), found
}
func (d w122GuestDeps) GuestRoomID(id string) (kind, cwd string, ok bool) {
	if d.n.state == nil {
		return "", "", false
	}
	rv, found := d.n.state.HasGuestRoomID(id)
	return rv.GuestKind(), rv.Cwd(), found
}
func (d w122GuestDeps) RuntimeCwd(id string) string {
	if d.n.runtimes == nil {
		return ""
	}
	if row, _, ok := d.n.runtimes.rowOf(id); ok {
		return row.Cwd
	}
	return ""
}
func (d w122GuestDeps) RuntimeTranscript(id string) string {
	if d.n.runtimes == nil {
		return ""
	}
	return d.n.runtimes.transcriptOf(id)
}
func (d w122GuestDeps) GuestDirRoom(cwd string) bool { return d.pass.guestDirs().room(d.n, cwd) }
func (d w122GuestDeps) GuestDirExt(cwd string) bool  { return d.pass.guestDirs().ext(d.n, cwd) }
func (d w122GuestDeps) GuestTranscript(tid string) (guest, room bool) {
	if !validID(tid) {
		return false, false
	}
	return d.n.guestTranscriptPathIn(d.n.claudeTranscript(tid, d.lookDisk), d.pass)
}
func (d w122GuestDeps) StatePresent() bool              { return d.n.state != nil }
func (d w122GuestDeps) IsVisitorSession(id string) bool { return d.n.isVisitorSession(id) }
func (d w122GuestDeps) GuestVisitor(id string) (visitor, ok bool) {
	if d.n.state == nil {
		return false, false
	}
	st, found := d.n.state.Get(id)
	return st.Visitor(), found
}
func (d w122GuestDeps) GuestSessionInfo(id, cwd string) (isGuest, isRoom bool, kind string, tools []string, outCwd string) {
	return d.n.guestSessionInfo(id, cwd)
}
func (d w122GuestDeps) W122GuestTools(id string) []string {
	if d.n.state == nil {
		return nil
	}
	st, _ := d.n.state.Get(id)
	return st.Guest()
}
func (d w122GuestDeps) GuestRoomClaim(id string) (storedRoomID, provisionalRoomID string, hasGuestTools bool) {
	if d.n.state == nil {
		return "", "", false
	}
	st, ok := d.n.state.Get(id)
	if !ok || len(st.Guest()) == 0 {
		return "", "", false
	}
	return st.GuestRoomID(), d.n.state.ProvisionalGuestRoom(id), true
}
func (d w122GuestDeps) IsRouterSession(id string) bool { return d.n.isRouterSession(id) }
func (d w122GuestDeps) RouterState(id string) (profile, startOpID, routerPreassignedID string, ok bool) {
	if d.n.state == nil {
		return "", "", "", false
	}
	st, found := d.n.state.Get(id)
	return st.SessionProfile(), st.StartOpID(), st.RouterPreassignedID(), found
}
func (d w122GuestDeps) RuntimeRunsAlone(id string) (alone bool) {
	d.n.runtimes.visitorsStart(func(s *nodekit.SessionProcesses, id string) { alone = s.Alone(id) }, id)
	return alone
}
func (d w122GuestDeps) StateFlagView(id string) (nodeassistant.W122GuestFlagView, bool) {
	if d.n.state == nil {
		return nodeassistant.W122GuestFlagView{}, false
	}
	st, ok := d.n.state.Get(id)
	return nodeassistant.NewW122GuestFlagView(st.Visitor(), st.SessionProfile() != ""), ok
}
func (d w122GuestDeps) ProcFlagView(id string) (direct, provisional nodeassistant.W122GuestFlagView, directOK, provisionalOK, visitorListed bool) {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	view := func(p *nodeassistant.Process) nodeassistant.W122GuestFlagView {
		return nodeassistant.NewW122GuestFlagView(p.StartedWith().Visitor, p.Profile() != assistantwire.SessionProfileDefault)
	}
	if p := d.n.processes.Session(id); p != nil {
		direct, directOK = view(p), true
	}
	for _, p := range d.n.processes.Keys() {
		if p.Codex() != nil && string(p.Codex().StartedWith().VisitorID) == id {
			visitorListed = true
		}
	}
	if p := d.n.processes.Provisional(id); p != nil {
		provisional, provisionalOK = view(p), true
	}
	return direct, provisional, directOK, provisionalOK, visitorListed
}
func (d w122GuestDeps) VisitorRecords() []nodeassistant.W122GuestVisitorRecord {
	if d.n.state == nil {
		return nil
	}
	var records []nodeassistant.W122GuestVisitorRecord
	for id, st := range d.n.state.Visitors() {
		records = append(records, nodeassistant.NewW122GuestVisitorRecord(id, st.VisitorProcess(), nodekit.Ended(st.StopCause())))
	}
	return records
}
func (d w122GuestDeps) RuntimeVisitorRow(id string) (h any, listed bool) {
	if d.n.runtimes == nil {
		return nil, false
	}
	row, hh, ok := d.n.runtimes.rowOf(id)
	return hh, ok && row.Status != proto.StatusOffline
}
func (d w122GuestDeps) RuntimeSupportsGuest(h any) bool {
	return d.n.runtimeSupportsGuest(h.(*runtimeConn))
}
func (d w122GuestDeps) RuntimeRunsIn(id, kept string) string { return d.n.runtimes.runsIn(id, kept) }
func (d w122GuestDeps) RuntimeConnPID(h any) int             { return runtimeConnPID(h.(*runtimeConn)) }
func (d w122GuestDeps) RuntimeConnID(h any) string           { return h.(*runtimeConn).id() }
func (d w122GuestDeps) RuntimePIDOf(runtime string) int      { return d.n.runtimes.pidOf(runtime) }
func (d w122GuestDeps) AgentRunning(id string) bool          { _, runs := d.n.agent(id); return runs }
func (d w122GuestDeps) SessionProcExists(id string) bool     { return d.n.localSessionProc(id) != nil }
func (d w122GuestDeps) IsAssistantSession(id string) bool    { return d.n.isAssistantSession(id) }
func (d w122GuestDeps) NodeSessionIDs() (agents, codexWaiting []string) {
	v := d.n.panes.View()
	for id := range v.Agents() {
		agents = append(agents, id)
	}
	for _, w := range v.Waits() {
		codexWaiting = append(codexWaiting, w.ID())
	}
	return agents, codexWaiting
}
func (d w122GuestDeps) RuntimeSessionIDs() []string {
	if d.n.runtimes == nil {
		return nil
	}
	var ids []string
	d.n.runtimes.mu.Lock()
	defer d.n.runtimes.mu.Unlock()
	for _, h := range d.n.runtimes.conns {
		h.mu.Lock()
		for _, s := range h.sessions {
			ids = append(ids, s.SessionID)
		}
		h.mu.Unlock()
	}
	return ids
}
func (d w122GuestDeps) PendingKnownBefore(pending any, sid string) bool {
	return pending.(*runtimereg.PendingToken[*runtimeConn]).KnownBefore(sid)
}
func (d w122GuestDeps) DiscoverMCP(ctx context.Context, query assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
	return d.n.discoverMCP(ctx, query)
}
func (d w122GuestDeps) AbortGuestStartIfUnattested(pending any) (string, bool) {
	return d.n.runtimes.abortGuestStartIfUnattested(pending.(*runtimereg.PendingToken[*runtimeConn]))
}
func (d w122GuestDeps) AttestedGuestSessionOf(pending any) (string, bool) {
	return d.n.runtimes.attestedGuestSessionOf(pending.(*runtimereg.PendingToken[*runtimeConn]))
}
func (d w122GuestDeps) CloseRuntimeSession(ctx context.Context, h any, id string) {
	d.n.closeUnattestedRuntimeSession(ctx, h.(*runtimeConn), id)
}
