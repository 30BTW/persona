package node

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Allow All for a running Claude Code Agent that cannot reach it with shift+tab (#6476).
//
// Claude Code puts bypassPermissions in its shift+tab cycle only when it was started with a bypass flag (argsCanBypass,
// #1379): for any other process no key reaches it. Picking Allow All for such an agent (session.modes with
// permission_mode bypassPermissions while bypass_available is false) is not refused any more. The node queues a
// restart instead: once the agent's turn is over (it neither works nor waits for the user, nothing runs in the
// background a quit would end: switchBusy, the launcher switch's rule) the agent is quit with Ctrl+C and the same
// conversation resumed in the same terminal, on the launcher and model it runs on, with
// `--resume <id> --permission-mode bypassPermissions`, as a launcher switch restarts it (launcher_switch.go). Nothing
// running is interrupted: a busy agent keeps its turn, and the restart waits.
//
//   - The row says it waits (Session.bypass_pending) and keeps the mode it still runs in; the apps say the session will
//     restart to apply it.
//   - The session list starts it once the row is idle (modeRestartRow), as it runs a queued ultracode switch: it takes
//     its turn at the input as a message does (inputTurn), so a message sent meanwhile goes to the restarted agent, and
//     while it restarts the row is listed as starting (switchShare.begin): messages and the user's Resume wait for it.
//   - A draft in the box or a dialog in front puts it off (retried after claude.RestartRetry, doubling); nothing is typed
//     over what someone types at the computer.
//   - Picking any other mode before it ran drops it (picking the mode it still runs in calls it off: cancelled, not
//     replaced, #11089); so does a restart that failed (the agent is resumed in the mode it had when the new start did
//     not come up), and a pick older than claude.ModeRestartMaxAge.
//   - It belongs to the claude process it was picked for (#10296): the pick keeps that process' pid and start (the
//     hooks', else its sessions/<pid>.json), and goes once that process has exited or the session runs in another one.
//     A claude that resumes the conversation later, at the computer or by Persona's Resume, was never chosen for Allow
//     All and is never restarted into it by an old pick. Where Persona cannot tell the process, the pick is refused.
//   - It lives in the node's memory, shared by a resident node's Nodes (switch_share.go): a node restart forgets it, and
//     nothing restarts the agent behind the user's back after that.
//   - What became of it (done, failed, dropped and why) goes to the manager as a session.mode_restart event, kept
//     with the session's mode changes (#10297, devices/mode_changes.go); session.modes answers applied "restart"
//     when a pick waits for one, "now" when it took effect at once.

// errRestartProcessUnknown: Allow All by a restart is refused where Persona cannot tell which claude process the pick
// is for, so it could not tell when that process is gone (#10296). Coded so the hub returns 409 instead of 502.
var errRestartProcessUnknown = refusal(
	proto.CodeModesProcessUnknown,
	"Persona cannot tell which Claude Code process runs this session, so it cannot restart it in Full access; check the terminal or stop and resume the session, then try again",
	map[string]any{"delivered": "none", "retryable": true},
)

// listUserProcessArgv is the machine-wide process argv scan used when locating an unmapped live Claude process;
// tests override it to avoid scanning the host's live process table.
var listUserProcessArgv = userProcessArgv

// paneForegroundProcesser is an optional host capability (herdr) that returns raw foreground process entries
// including full argv and how the host's Linux PID namespace relates to this node's.
type paneForegroundProcesser interface {
	PaneForegroundProcesses(ctx context.Context, pane host.PaneRef) ([]herdr.Process, classic.PIDNSState, string, error)
}

// liveClaudeCanBypass says that the claude process p was started with a bypass flag.
func liveClaudeCanBypass(p claude.LiveProc) bool {
	return p.PID() > 0 && claudeCanBypass(p.PID()) || modelpool.ArgsCanBypass(p.Argv())
}

// setRestart queues a restart of session id in mode for the live claude process proc.
func (s *switchShare) setRestart(id, mode string, now time.Time, proc claude.LiveProc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restarts.Set(id, mode, now, proc)
}
func (s *switchShare) dropRestart(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restarts.Drop(id)
}

// restartTicket is session id's waiting restart and the process it was picked for, zero when none waits.
func (s *switchShare) restartTicket(id string) claude.RestartTicket {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restarts.Ticket(id)
}
func (s *switchShare) restartMode(id string) string { return s.restartTicket(id).Mode() }

// needsModeRestart: mode can reach session id's running agent only by starting it again (Allow All for a claude whose
// process has no bypass flag).
func (n *Node) needsModeRestart(id, mode string) bool {
	if mode != proto.ModeBypass {
		return false
	}
	canBypass, _ := n.canBypassKnownIn(nil, id, nil)
	return !canBypass
}

func (n *Node) canBypassKnownIn(ctx context.Context, id string, pass *claudeRound) (canBypass, known bool) {
	if n.hooks.CanBypass(id) {
		return true, true
	}
	if hp, hs := n.hooks.Process(id); hp > 0 && processAlive(hp, hs) {
		return false, true
	}
	var proc claude.LiveProc
	if ctx != nil {
		proc = n.liveClaudeProcessInfo(ctx, id)
	} else {
		pid, start := n.agentProcessIn(id, pass)
		proc = claude.NewLiveProc(pid, start, "", 0, nil)
	}
	if proc.PID() > 0 && n.hooks != nil {
		n.hooks.Agent(id, proc.PID(), proc.Start(), time.Now())
		if n.hooks.CanBypass(id) {
			return true, true
		}
	}
	return proc.Known() && liveClaudeCanBypass(proc), proc.Known()
}

// restartable says why session id cannot be restarted in its terminal by the node, nil when it can: a Claude Code
// Agent in a pane of a terminal host that can start one there, on a launcher Persona can tell, in a folder Persona can
// tell (what a launcher switch needs to come back).
func (n *Node) restartable(ctx context.Context, id string) error {
	a, _, _, err := n.switchSession(ctx, id, false)
	if err != nil {
		return err
	}
	if _, known := n.ownLauncher(id); !known {
		return fmt.Errorf("Persona cannot tell which launcher session %s runs on, so it could not resume it", id)
	}
	if n.switchCwd(id, a) == "" {
		return fmt.Errorf("Persona cannot tell which folder session %s's conversation belongs to", id)
	}
	return nil
}

// dropModeRestart drops a restart session id waits for, as a pick of another mode, picked, does, and reports whether
// a waiting restart was dropped. A pick of the mode the session runs in now calls it off and changes nothing else
// (cancelled, #11089); any other replaces it.
func (n *Node) dropModeRestart(id, picked string) bool {
	mode := n.switches().restartMode(id)
	if mode == "" {
		return false
	}
	reason := proto.ModeRestartReasonReplaced
	if now, _ := n.modesOf(id); now == picked {
		reason = proto.ModeRestartReasonCancelled
	}
	n.switches().dropRestart(id)
	n.logf("session %s: waiting restart in permission mode %s dropped: %s picked (%s)", id, mode, picked, reason)
	n.reportModeRestart(id, mode, proto.ModeRestartDropped, reason)
	n.notifySessions()
	return true
}

// reportModeRestart tells the manager what became of session id's restart in mode and why (a ModeRestartReason… code,
// #10297): kept with the session's mode changes.
func (n *Node) reportModeRestart(id, mode, outcome, reason string) {
	if n.peer == nil {
		return
	}
	_ = n.peer.Notify(proto.EventModeRestart, proto.ModeRestartEvent{SessionID: id, Mode: mode, Outcome: outcome, Reason: reason})
}

func (n *Node) agentProcessIn(id string, pass *claudeRound) (pid int, start string) {
	if pid, start := n.hooks.Process(id); pid > 0 && processAlive(pid, start) {
		return pid, start
	}
	if c, ok := n.liveClaudeByIDIn(id, pass); ok {
		return c.pid, claudeFileStart(c.ProcStart)
	}
	if r, ok := n.claudeDirsOwner().SessionRun(id); ok && r.RunPID() > 0 && processAlive(r.RunPID(), r.RunStart()) {
		return r.RunPID(), r.RunStart()
	}
	n.mu.Lock()
	a, ok := n.panes.View().AgentOK(id)
	var cached int
	if ok && a.PaneID != "" {
		cached = n.panePIDs[a.PaneID].pid
	}
	n.mu.Unlock()
	if cached > 0 && n.claudePIDMatchesSession(cached, id) {
		return cached, procStartMark(cached)
	}
	return 0, ""
}

var listProcessTable = listProcs

func (n *Node) paneForegroundProcesses(ctx context.Context, pane string) ([]herdr.Process, classic.PIDNSState, string, error) {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return nil, classic.PIDNSUnknown, "", err
	}
	fp, ok := h.(paneForegroundProcesser)
	if !ok {
		return nil, classic.PIDNSUnknown, "", host.ErrUnsupported
	}
	return fp.PaneForegroundProcesses(ctx, ref)
}

// paneFromMetadata looks up a pane belonging to session id across cached terminal layouts, pane bindings,
// and persisted state when the live rows has not mapped it yet.
func (n *Node) paneFromMetadata(id string) string {
	if !validID(id) {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	for _, layout := range v.Layouts() {
		for p := range layout.Panes() {
			if p.PaneID != "" && (p.SessionID() == id || p.Tokens[personaTabToken] == id || v.Session(p.PaneID) == id) {
				return p.PaneID
			}
		}
	}
	for pane, sid := range v.All() {
		if sid == id && pane != "" {
			return pane
		}
	}
	if n.state != nil {
		if st, ok := n.state.Get(id); ok && st.Pane() != "" {
			for _, layout := range v.Layouts() {
				for p := range layout.Panes() {
					if p.PaneID == st.Pane() {
						return st.Pane()
					}
				}
			}
		}
	}
	return ""
}

// liveClaudeProcessInfo is agentProcessIn, falling back to the terminal host's live foreground processes,
// Linux PID-namespace translation (NSpid), pane metadata/descendants, and machine-wide session-ID scan
// (--session-id / --resume / open transcript fd) when hooks and session files do not identify the running
// claude process yet.
func (n *Node) liveClaudeProcessInfo(ctx context.Context, id string) claude.LiveProc {
	if pid, start := n.agentProcessIn(id, nil); pid > 0 {
		return claude.NewLiveProc(pid, start, "", 0, nil)
	}
	if ctx == nil {
		return claude.LiveProc{}
	}
	pane, paneLive := "", false
	if a, ok := n.agent(id); ok && a.PaneID != "" {
		pane, paneLive = a.PaneID, true
	} else if pane = n.paneFromMetadata(id); pane == "" {
		if p, err := n.paneFor(ctx, id); err == nil {
			pane = p
		}
	}
	if pane == "" {
		return n.findLiveClaudeBySessionID(id, "", "")
	}
	transcriptPath := n.transcriptPath(id)
	var hostPIDs []int
	rawByHost := map[int]herdr.Process{}
	var raw herdr.Process // the pane's claude as the terminal host names it, exact when its own argv names id
	var exact bool
	raws, state, ns, err := n.paneForegroundProcesses(ctx, pane)
	if err != nil {
		state, ns = classic.PIDNSUnknown, ""
		hostPIDs, _ = n.paneProcesses(ctx, pane)
	}
	for _, rp := range raws {
		if rp.PID <= 0 || err != nil {
			continue
		}
		if argID, ok := claude.RawSession(rp, validID); ok && (argID == "" || argID == id) {
			// Only inspect host sessions/<pid>.json when herdr is confirmed in this node's PID namespace.
			var c claudeProc
			verified := false
			if state == classic.PIDNSSame {
				c, verified = n.liveClaudeForPID(rp.PID)
			}
			if named := argID == id && !exact; (!verified || c.SessionID == id) && (named || raw.PID == 0) {
				raw, exact = rp, exact || named
			}
		}
		// In an unknown PID namespace (for example a sibling container) herdr's PID is never looked up in this
		// machine's process table as if it were a host PID.
		pid := 0
		if state == classic.PIDNSForeign {
			pid = translateNSPID(rp.PID, ns)
		} else if state == classic.PIDNSSame && processAlive(rp.PID, "") {
			pid = rp.PID
		}
		if pid > 0 {
			hostPIDs = append(hostPIDs, pid)
			rawByHost[pid] = rp
		}
	}
	if len(hostPIDs) > 0 {
		if table, err := listProcessTable(ctx); err == nil {
			parents := make(map[int]int, len(table))
			for pid, p := range table {
				parents[pid] = p.ppid
			}
			hostPIDs = append(hostPIDs, claude.Descendants(parents, hostPIDs)...)
		}
	}
	found := func(pid int, argv []string) claude.LiveProc {
		return claude.NewLiveProc(pid, procStartMark(pid), pane, rawByHost[pid].PID, argv)
	}
	// Pass 1: exact session match (verified sessions/<pid>.json, --session-id/--resume argv, or open transcript fd).
	for _, pid := range hostPIDs {
		if pid <= 0 || !processAlive(pid, "") {
			continue
		}
		if c, ok := n.liveClaudeForPID(pid); ok {
			if c.SessionID == id {
				return found(pid, rawByHost[pid].Argv)
			}
			continue
		}
		argv, err := processArgv(pid)
		if err != nil {
			continue
		}
		if argID, ok := claude.ArgvSession(argv, validID); ok && (argID == id || argID == "" && transcriptPath != "" && hostproc.HasOpenFile(pid, transcriptPath)) {
			return found(pid, argv)
		}
	}
	// Pass 2: live Claude running in this session's pane without contradicting session id.
	for _, pid := range hostPIDs {
		if n.claudePIDMatchesSession(pid, id) {
			return found(pid, rawByHost[pid].Argv)
		}
	}
	// Pass 3: machine-wide live Claude scan matching session id by verified sessions/<pid>.json, --session-id/--resume, or open transcript fd.
	if p := n.findLiveClaudeBySessionID(id, pane, ns); p.Known() {
		return p
	}
	// Pass 4: host-invisible foreign PID namespace fallback when herdr itself confirmed a live Claude process in the pane.
	// When the PID namespace is unknown, require herdr's own argv to name id so an unverified process is never adopted.
	if raw.PID > 0 && state != classic.PIDNSSame && (exact || paneLive && state == classic.PIDNSForeign) {
		return claude.NewLiveProc(0, "", pane, raw.PID, raw.Argv)
	}
	return claude.LiveProc{}
}

// findLiveClaudeBySessionID scans this user's live processes for a Claude Code process matching session id
// via start-time-verified sessions/<pid>.json (including container inner NSpid via liveClaudeForPID),
// --session-id / --resume argv, or an open transcript fd.
func (n *Node) findLiveClaudeBySessionID(id, wantPane, wantNS string) claude.LiveProc {
	if !validID(id) {
		return claude.LiveProc{}
	}
	procs, _, ok := listUserProcessArgv(true)
	if !ok {
		return claude.LiveProc{}
	}
	transcriptPath := n.transcriptPath(id)
	var matches []claude.LiveCandidate
	for pid, argv := range procs {
		argID, ok := claude.ArgvSession(argv, validID)
		if pid <= 0 || !ok || !processAlive(pid, "") {
			continue
		}
		if c, verified := n.liveClaudeForPID(pid); verified {
			if c.SessionID == id && c.Kind != "bg" {
				matches = append(matches, claude.NewLiveCandidate(pid, argv, 0))
			}
			continue // start-time-verified sessions/<pid>.json is authoritative (e.g. after /clear)
		}
		if argID == id {
			matches = append(matches, claude.NewLiveCandidate(pid, argv, 1))
		} else if argID == "" && transcriptPath != "" && hostproc.HasOpenFile(pid, transcriptPath) {
			matches = append(matches, claude.NewLiveCandidate(pid, argv, 2))
		}
	}
	best, ok := claude.PickLiveCandidate(matches, wantPane, wantNS, n.panesOfPID, hostproc.ProcPIDNSOf)
	if !ok {
		return claude.LiveProc{}
	}
	return best.Proc(procStartMark(best.PID()), claude.NamedPane(n.panesOfPID(best.PID()), wantPane))
}

// claudePIDMatchesSession reports whether pid is a live Claude Code process that does not belong to another session.
func (n *Node) claudePIDMatchesSession(pid int, id string) bool {
	if pid <= 0 || !processAlive(pid, "") {
		return false
	}
	if c, verified := n.liveClaudeForPID(pid); verified {
		return c.SessionID == id
	}
	argv, err := processArgv(pid)
	argID, ok := claude.ArgvSession(argv, validID)
	return err == nil && ok && (argID == "" || argID == id)
}

// paneProcessStopped reports whether session id's recorded terminal pane no longer hosts a live Claude Code
// process (for example a stale herdr pane left in status "unknown" after Claude exited back to its shell,
// or a pane the host reports gone/finished). Live panes in idle/working/blocked/done states return false so
// modes_process_unknown and modes_no_composer still apply to unmapped live processes.
func (n *Node) paneProcessStopped(ctx context.Context, id, pane string) bool {
	if pane == "" {
		return true
	}
	a, live := n.agent(id)
	if live && !slices.Contains([]string{proto.StatusUnknown, proto.StatusOffline, proto.StatusInterrupted}, a.AgentStatus) {
		return false
	}
	if n.liveClaudeProcessInfo(ctx, id).Known() {
		return false
	}
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return true
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return false
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil {
		return paneGone(err)
	}
	if len(names) == 0 || !allShells(names) {
		return false
	}
	if !live {
		return true
	}
	text, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil {
		return paneGone(err)
	}
	return !modelpool.TuiComposerVisible(text) && screen.ParseDialog(text) == nil && !screen.Choosing(text)
}

// restartGone says why session id's waiting restart t no longer belongs to a running agent, "" while it does. code is
// the same as a ModeRestartReason….
func (n *Node) restartGone(id string, t claude.RestartTicket) (why, code string) {
	hp, hs := n.hooks.Process(id)
	a, _ := n.agent(id)
	return t.Gone(processAlive(t.Proc().PID(), t.Proc().Start()), a.PaneID, hp, hs, hp > 0 && processAlive(hp, hs))
}

// restartGoneCtx checks restartGone and, for a host-invisible foreign-namespace process tracked by pane+panePID,
// confirms through the terminal host that panePID is still running in pane.
func (n *Node) restartGoneCtx(ctx context.Context, id string) error {
	t := n.switches().restartTicket(id)
	why, code := n.restartGone(id, t)
	if why == "" && t.Proc().PID() <= 0 {
		procs, _, _, err := n.paneForegroundProcesses(ctx, t.Proc().Pane())
		if err != nil && !paneGone(err) || slices.ContainsFunc(procs, func(p herdr.Process) bool {
			return p.PID == t.Proc().PanePID() && claude.RawHerdrProcessIsClaude(p, claude.IsClaudeCmd)
		}) {
			return nil
		}
		why, code = t.Exited()
	}
	if why == "" {
		return nil
	}
	return claude.NewRestartGoneError(why, code)
}

// dropGoneRestart drops session id's waiting restart when its process is gone (restartGone), and says whether it did.
// One being carried out is left alone: quitting that process is the restart's own first step (runModeRestart checks
// before it).
func (n *Node) dropGoneRestart(id string) bool {
	t := n.switches().restartTicket(id)
	if t.Applying() {
		return false
	}
	why, code := n.restartGone(id, t)
	if why == "" {
		return false
	}
	n.switches().dropRestart(id)
	n.reportModeRestart(id, t.Mode(), proto.ModeRestartDropped, code)
	n.logf("session %s: waiting restart in another permission mode dropped: %s", id, why)
	return true
}

// modeRestartRow marks a row whose agent waits for a restart in Allow All, and starts it once the row is idle.
func (n *Node) modeRestartRow(s *proto.Session) {
	n.terminalEdits().ProjectPermission(s)
	t := n.switches().restartTicket(s.SessionID)
	mode := t.Mode()
	if mode == "" {
		return
	}
	if s.PermissionMode == mode && s.BypassAvailable && !t.Applying() {
		n.switches().dropRestart(s.SessionID) // in it already (set at the computer)
		n.reportModeRestart(s.SessionID, mode, proto.ModeRestartDone, proto.ModeRestartReasonAlreadyIn)
		return
	}
	if n.dropGoneRestart(s.SessionID) { // the claude it was picked for is gone (#10296)
		go n.notifySessions()
		return
	}
	s.BypassPending = mode == proto.ModeBypass
	if s.PaneID != "" && !s.Starting && (s.Status == proto.StatusIdle || s.Status == proto.StatusDone) {
		go n.tryModeRestart(s.SessionID)
	}
}

// tryModeRestart tries session id's queued restart, when one is due, and settles it.
func (n *Node) tryModeRestart(id string) {
	s := n.switches()
	s.mu.Lock()
	expired := s.restarts.Expire(id, time.Now(), claude.ModeRestartMaxAge)
	mode := s.restarts.Take(id, time.Now(), claude.ModeRestartMaxAge)
	s.mu.Unlock()
	if expired != "" {
		n.logf("session %s: restart in permission mode %s dropped: picked over %v ago", id, expired, claude.ModeRestartMaxAge)
		n.reportModeRestart(id, expired, proto.ModeRestartDropped, proto.ModeRestartReasonExpired)
		n.notifySessions()
		return
	}
	if mode == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), switchProbeWait)
	defer cancel()
	err := n.runModeRestart(ctx, id, mode)
	s.mu.Lock()
	settled := s.restarts.Settle(id, mode, err, time.Now())
	s.mu.Unlock()
	if !settled {
		return
	}
	if outcome, reason := claude.RestartOutcome(err); outcome != "" {
		if err == nil {
			n.logf("session %s: restarted in permission mode %s", id, mode)
		} else {
			n.logf("session %s: restart in permission mode %s dropped: %v", id, mode, err)
		}
		n.reportModeRestart(id, mode, outcome, reason)
	}
	n.notifySessions()
}

// runModeRestart restarts session id in mode when its turn is over, holding the input as a message does.
func (n *Node) runModeRestart(ctx context.Context, id, mode string) error {
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return claude.ErrRestartLater
	}
	defer unlock()
	if n.switches().restartMode(id) != mode {
		return nil // dropped while it waited for the input
	}
	if err := n.restartGoneCtx(ctx, id); err != nil {
		return err // the claude it was picked for is gone: a later one is never restarted by it (#10296)
	}
	if guest, _, _, _, _ := n.guestSessionInfo(id, ""); guest || n.isDispatchReadonly(id) {
		return modelpool.RestartRefusal(guest, errGuestAgent)
	}
	if why := n.switchBusy(ctx, id); why != "" || n.terminalAwaitingInput(id) {
		return claude.ErrRestartLater
	}
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		return err
	}
	// Drain picks against the original, verified process. Resuming consumes
	// the confirmed settings; never retarget a stale pick to a different PID.
	if q := n.queuedModelOf(id); q != nil && q.Error == "" {
		n.terminalEdits().ApplyQueuedModelLocked(ctx, id)
		if q := n.queuedModelOf(id); q != nil && q.Error == "" {
			return claude.ErrRestartLater
		}
	}
	defer n.switches().modesInput.Take(id)()
	n.terminalEdits().ApplyTerminalEffort(ctx, id)
	if c := n.switches().EffortChange(id); c.Target() != "" && !c.Failed() {
		return claude.ErrRestartLater
	}
	if err := n.restartInputReady(ctx, id, pane); err != nil {
		return err
	}
	return n.restartInMode(ctx, id, mode)
}

func (n *Node) restartInputReady(ctx context.Context, id, pane string) error {
	if n.terminalAwaitingInput(id) || n.agentsListRefusal(id) != nil || n.isDriving(id) {
		return claude.ErrRestartLater
	}
	a, err := n.terminalEdits().RefreshAgent(ctx, id, pane)
	if err != nil || !modelpool.ModelAtRest(a.AgentStatus) {
		return claude.ErrRestartLater
	}
	if err := n.restartGoneCtx(ctx, id); err != nil {
		return err
	}
	if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: true}); err != nil {
		return claude.ErrRestartLater
	}
	text, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil || terminalInputHeld(text) || n.terminalAwaitingInput(id) {
		return claude.ErrRestartLater
	}
	return nil
}

// queueModeRestart queues session id's restart in mode for the claude process it runs in now, and has it tried at once
// (it waits when the agent is busy). Where that process cannot be told, nothing is queued (errRestartProcessUnknown).
func (n *Node) queueModeRestart(ctx context.Context, id, mode string) error {
	proc := n.liveClaudeProcessInfo(ctx, id)
	if !proc.Known() {
		n.logf("session %s: restart in permission mode %s refused: its claude process is not known", id, mode)
		return errRestartProcessUnknown
	}
	// The Allow All pick queues a restart that later quits this process and resumes the same launcher/profile.
	// Run the same pre-start sign-in gate synchronously here, before the restart is queued and before anything
	// is quit, so an authoritative signed-out profile answers session.modes with the structured 409 and its
	// sign-in guidance instead of queueing a restart whose asynchronous failure would carry an empty reason.
	own, known := n.ownLauncher(id)
	if !known {
		n.logf("session %s: restart in permission mode %s refused: its launcher is not known", id, mode)
		return errRestartProcessUnknown
	}
	prev, _ := n.state.Get(id)
	if err := n.claudeStartSignInRefusal(ctx, own, modelExecution{Execution: n.ranExecution(id, prev.LaunchRestore()).Execution}); err != nil {
		return err
	}
	n.terminalEdits().DropPermission(id, mode)
	n.switches().setRestart(id, mode, time.Now(), proc)
	if proc.PID() > 0 {
		n.logf("session %s: restart in permission mode %s waits for the agent's turn to end (claude %d)", id, mode, proc.PID())
	} else {
		n.logf("session %s: restart in permission mode %s waits for the agent's turn to end (pane %s pid %d)", id, mode, proc.Pane(), proc.PanePID())
	}
	n.notifySessions()
	go n.tryModeRestart(id)
	return nil
}

// restartInMode quits session id's agent and resumes it in the same terminal, on its own launcher and model, in mode.
// A start that does not come up is followed by one in the mode it had, as a failed launcher switch comes back.
func (n *Node) restartInMode(ctx context.Context, id, mode string) error {
	defer n.markSwitching(id)()
	a, h, ref, err := n.switchSession(ctx, id, false)
	if err != nil {
		return err
	}
	own, known := n.ownLauncher(id)
	cwd := n.switchCwd(id, a)
	if !known || cwd == "" {
		return modelswitch.SwitchUnsupported("Persona cannot tell the launcher or the folder to resume it with")
	}
	st, had := n.state.Get(id)
	prev, resume := st.LaunchRestore(), n.resumeWith(id, sendOpts{})
	execution := n.ranExecution(id, prev).Execution
	// The last look before the first Ctrl+C.
	if why := n.switchBusy(ctx, id); why != "" {
		return claude.ErrRestartLater
	}
	// The Allow All restart resumes the same profile after quitting this process. Run the same
	// pre-start sign-in gate here, before the quit, so an authoritative signed-out profile leaves
	// the running session untouched instead of destroying it and then refusing the resume.
	if err := n.claudeStartSignInRefusal(ctx, own, modelExecution{Execution: execution}); err != nil {
		return err
	}
	row := proto.Session{SessionID: id, Cwd: cwd, Launcher: own, Agent: "claude", Status: proto.StatusIdle, Starting: true,
		StartedByPersona: had, UpdatedAt: time.Now().UTC(), WorkspaceID: a.WorkspaceID, PermissionMode: resume.mode, BypassPending: true}
	if !n.switches().begin(id, row) {
		return modelswitch.SwitchUnderWay()
	}
	defer func() {
		if serving := n.switches().end(id); serving != nil && serving != n {
			serving.notifySessions()
		}
		n.notifySessions()
	}()
	// From the first Ctrl+C on, on its own clock: the agent is never left half restarted.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), switchBudget)
	defer cancel()
	n.logf("session %s: restarting in %s on launcher %s in %s", id, mode, own, a.PaneID)
	quit, err := n.quitAgentChecked(wctx, id, a.PaneID, func() error {
		text, err := n.readPane(wctx, a.PaneID, "visible", 60)
		if err != nil || terminalInputHeld(text) || n.terminalAwaitingInput(id) {
			return claude.ErrRestartLater
		}
		return nil
	})
	if err != nil || !quit {
		if errors.Is(err, claude.ErrRestartLater) {
			return err
		}
		return refusal(proto.CodeSwitchNotStopped, fmt.Sprintf("the agent did not quit (%v); it runs on as before", err), nil)
	}
	shells, dir, err := n.shellAfterQuit(wctx, id, n.stillOpen("claude"), a, h, ref)
	if err != nil {
		return refusal(proto.CodeSwitchFailedStopped, fmt.Sprintf("the agent quit, but its terminal did not come back to a shell prompt: %v", err), nil)
	}
	start := func(mode string, shells []string, dir string) error {
		sctx, cancel := switchStartCtx(wctx, a, h, ref, shells, dir, cwd)
		defer cancel()
		_, err := n.start(sctx, cwd, own, "", id, a.WorkspaceID, mode, resume.effort, "", "", "claude", modelExecution{Execution: execution})
		return err
	}
	startErr := start(mode, shells, dir)
	if startErr == nil {
		n.noteModes(id, mode, "")
		return nil
	}
	n.logf("session %s: the agent did not come up in %s: %v", id, mode, startErr)
	n.state.UndoLaunchSwitch(id, prev, had, own)
	if shells, dir, err = n.clearPane(wctx, id, n.stillOpen("claude"), a, h, ref); err == nil {
		err = start(resume.mode, shells, dir)
		n.state.UndoLaunchSwitch(id, prev, had, own)
	}
	if err != nil {
		return refusal(proto.CodeSwitchFailedStopped, fmt.Sprintf("the agent did not come up in %s (%v), nor again as before (%v); it has stopped", mode, startErr, err), nil)
	}
	return refusal(proto.CodeSwitchFailed, fmt.Sprintf("the agent did not come up in %s (%v); it runs as before", mode, startErr), nil)
}

// modesAnswer is session.modes' answer once it took a pick (#10297): applied "restart" when a restart into it
// waits for the turn to end, "resume" when recorded on a stopped session for its next Resume, "now" otherwise.
func (n *Node) modesAnswer(id, mode, applied string) map[string]any {
	out := map[string]any{"ok": true}
	if applied != "" {
		out["applied"] = applied
		return out
	}
	if mode == "" {
		return out
	}
	out["applied"] = "now"
	if n.switches().restartMode(id) == mode {
		out["applied"] = "restart"
	}
	return out
}
