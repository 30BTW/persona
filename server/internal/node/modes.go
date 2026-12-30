package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/inputbox"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const effortAuto = modelpool.EffortAuto

var processArgv = updateProcessArgv

func claudeCanBypass(pid int) bool { return modelpool.ProcessCanBypass(pid, processArgv) }

type sessionModes struct {
	Mode, Effort     string
	ModeAt, EffortAt time.Time
	agyEffortModel   string
	ack              runtimeModeAck
	AutoDegraded     bool
	AutoDegradedSet  bool
	Codex            *codexPending
	App              *codexAppPick
	Model            *pendingModel
	Awaited          *awaitedModel
	Ultracode        *ultracodeState // independent, session-only workflow switch (ultracode.go)
}

func validModes(mode, effort string) error {
	if err := modelpool.ValidateModeEffort(mode, effort); err != nil {
		return refusal("bad_request", err.Error(), map[string]any{"delivered": "none"})
	}
	return nil
}
func validModesFor(launcher, mode, effort string) error {
	return modelpool.ValidateModesForAgent(launcherAgentType(launcher), mode, effort)
}
func (n *Node) validAssistantModes(ctx context.Context, launcher, mode, effort string) error {
	return modelpool.ValidateAssistantModes(ctx, launcher, mode, effort, assistantValidationPort{n})
}
func (n *Node) validAssistantSessionModes(ctx context.Context, id, mode, effort string) error {
	return modelpool.ValidateAssistantSessionModes(ctx, id, mode, effort, assistantValidationPort{n})
}

type assistantValidationPort struct{ n *Node }

func (p assistantValidationPort) ValidModes(mode, effort string) error {
	return validModes(mode, effort)
}
func (p assistantValidationPort) AssistantAgent(ctx context.Context, launcher string) (string, error) {
	return p.n.assistantAgent(ctx, launcher)
}
func (p assistantValidationPort) LauncherAgentType(name string) string {
	return launcherAgentType(name)
}
func (p assistantValidationPort) SessionProc(id string) (string, bool, bool) {
	status := p.n.Assistants().Status(id)
	return status.Agent, status.Alive, status.Registered
}
func (p assistantValidationPort) StateLauncher(id string) string {
	if p.n.state == nil {
		return ""
	}
	if st, ok := p.n.state.get(id); ok {
		return st.Launcher
	}
	return ""
}
func (p assistantValidationPort) ConversationAgent(id string) string {
	return p.n.conversationAgent(id)
}
func (n *Node) claudeGatewayDefaultMode(ctx context.Context, launcher, cwd, configDir string, managed proto.ManagedLauncher, managedHere bool) string {
	return modelpool.ClaudeGatewayDefaultMode(ctx, launcher, cwd, configDir, managed, managedHere, gatewayPort{n})
}

type gatewayPort struct{ n *Node }

func (g gatewayPort) Home() string { return g.n.home }
func (g gatewayPort) StartDirRaw() string {
	if dir := g.n.claudeStartDir.Load(); dir != nil {
		return *dir
	}
	return ""
}
func (g gatewayPort) KeptProbe(ctx context.Context, launcher string) (any, []string, string, bool) {
	p, err := g.n.keptProbe(ctx, launcher)
	if err != nil {
		return nil, nil, "", false
	}
	return p, p.Args, p.Env["CLAUDE_CONFIG_DIR"], true
}
func (g gatewayPort) ManagedBaseURL(managed proto.ManagedLauncher) string {
	return managedBaseURL(managed)
}
func (g gatewayPort) AnthropicEndpoint(endpoint string) bool { return anthropicEndpoint(endpoint) }
func (g gatewayPort) SettingsArg(args []string) string       { return settingsArg(args) }
func (g gatewayPort) ManagedConfigDir(managed proto.ManagedLauncher) string {
	return managedSettingsEnv(managed)["CLAUDE_CONFIG_DIR"]
}
func (g gatewayPort) LauncherEnvVars(raw string) [][2]string { return launcherEnvVars(raw) }
func (g gatewayPort) EffectiveEnv(probe any, ownSettings, configDir, cwd, home, key string) string {
	p, _ := probe.(mprobe.Probe)
	return claudeEffectiveEnv(p, ownSettings, configDir, cwd, home, key)
}
func (g gatewayPort) Endpoint(probe any, ownSettings, configDir, cwd, home string) string {
	p, _ := probe.(mprobe.Probe)
	endpoint, _ := claudeEndpoint(p, ownSettings, configDir, cwd, home)
	return endpoint
}
func (g gatewayPort) SettingsDefaultMode(args []string, cwd, configDir, home string) string {
	return claude.SettingsDefaultMode(
		claudeManagedSettingsFiles(),
		[][]string{claudeManagedSettingsDirs, claudeLinuxManagedSettingsDirs},
		args, cwd, configDir, home,
	)
}
func (g gatewayPort) AgentType(launcher string) string { return launcherAgentType(launcher) }
func (g gatewayPort) Getenv(key string) string         { return os.Getenv(key) }
func (n *Node) setAutoDegraded(id string, degraded bool) {
	if id == "" {
		return
	}
	n.mu.Lock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	m.AutoDegraded, m.AutoDegradedSet = degraded, true
	n.modes[id] = m
	n.mu.Unlock()
	if n.state != nil {
		n.state.setAutoDegraded(id, degraded)
	}
}
func (n *Node) autoDegradedOf(id string) bool {
	if id == "" {
		return false
	}
	n.mu.Lock()
	m, ok := n.modes[id]
	n.mu.Unlock()
	if ok && m.AutoDegradedSet {
		return m.AutoDegraded
	}
	if n.state != nil {
		if st, found := n.state.get(id); found {
			return st.AutoDegraded
		}
	}
	return false
}

type runtimeModeAck struct {
	mode string
	host *runtimeConn
}

func (n *Node) setRuntimeModeAck(id string, h *runtimeConn, mode string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	m.ack = runtimeModeAck{}
	if mode != "" && h != nil {
		m.ack = runtimeModeAck{mode: mode, host: h}
	}
	n.modes[id] = m
}
func (n *Node) runtimeModeAckOf(id string) runtimeModeAck {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.modes[id].ack
}

// clearModesOnReadonlyBind drops stale mode ack/cache after a bind so a delayed event cannot resurrect bypass.
func (n *Node) clearModesOnReadonlyBind(id string, h *runtimeConn) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	m.ack = runtimeModeAck{}
	m.Mode = runtimeextras.ClearWritableMode(m.Mode)
	n.modes[id] = m
}
func (n *Node) noteModes(id, mode, effort string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.noteModesLocked(id, mode, effort)
}
func (n *Node) noteModesLocked(id, mode, effort string) {
	now := time.Now()
	if n.modes == nil {
		n.modes = map[string]sessionModes{}
	}
	m := n.modes[id]
	if mode != "" {
		m.Mode, m.ModeAt = mode, now
	}
	if effort != "" {
		m.Effort, m.EffortAt = effort, now
	}
	n.modes[id] = m
}
func (n *Node) writeModes(id, cwd, mode, effort string, explicit, modelEffort bool) {
	if n.state == nil || id == "" || (mode == "" && effort == "") {
		return
	}
	var prevMode string
	if mode == proto.ModePlan {
		prevMode, _ = n.modesOf(id)
	}
	if cwd == "" {
		if _, ok := n.state.get(id); !ok {
			cwd = n.sessionCwd(id)
		}
	}
	n.state.saveModes(id, cwd, mode, effort, prevMode, explicit, modelEffort)
}
func claudeResumeRecord(st sessionState) bool {
	return modelpool.IsClaudeResumeRecord(st.AppModeExplicit, st.Pane, st.Launcher, launcherAgentType(st.Launcher), st.ExternalResume)
}
func (n *Node) currentModes(id string, m quickMeta) (mode, effort string) {
	return n.currentModesWithEffort(id, m, "", time.Time{})
}
func (n *Node) currentModesWithEffort(id string, m quickMeta, confirmed string, observedAt time.Time) (mode, effort string) {
	appMode, appEffort := "", ""
	resumeRecord, appModeAfterTranscript := false, false
	if n.state != nil {
		if st, ok := n.state.get(id); ok {
			appMode, appEffort = st.AppMode, st.AppEffort
			resumeRecord = claudeResumeRecord(st)
			appModeAfterTranscript = st.AppModeAt > 0 && time.Unix(0, st.AppModeAt).After(m.modeAt)
		}
	}
	var memoryMode, memoryEffort string
	var memoryModeAt, memoryEffortAt time.Time
	n.mu.Lock()
	if set, ok := n.modes[id]; ok {
		memoryMode, memoryEffort = set.Mode, set.Effort
		memoryModeAt, memoryEffortAt = set.ModeAt, set.EffortAt
	}
	n.mu.Unlock()
	return modelpool.MergeModes(modelpool.NewModeMerge(
		m.mode, m.effort, m.sandbox, m.modeAt, m.effortAt, n.isAssistantSession(id),
		appMode, appEffort, resumeRecord, appModeAfterTranscript,
		memoryMode, memoryEffort, memoryModeAt, memoryEffortAt,
		confirmed, observedAt, n.isDispatchReadonly(id),
	))
}
func (n *Node) modesOf(id string) (mode, effort string) {
	var m quickMeta
	if p := n.transcriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			m = n.meta(p, st)
		}
	}
	a := n.panes.View().Agent(id)
	if a.Agent == "claude" && a.PaneID != "" {
		confirmed, at := n.switches().EffortSnapshot(id, a.PaneID)
		if !at.IsZero() {
			return n.currentModesWithEffort(id, m, confirmed, at)
		}
		return n.currentModes(id, m)
	}
	if observed, pid := n.ccPlugins.observedEffort(id); pid != 0 {
		if c, ok := n.outsideClaude(id); ok && c.pid == pid && n.outsideSource(c) == proto.SourceClaudeDesktop {
			return n.currentModesWithEffort(id, m, observed.Level, time.UnixMilli(observed.AtMS))
		}
	}
	return n.currentModes(id, m)
}
func (n *Node) setModes(ctx context.Context, id, mode, effort string) error {
	return n.updateModes(ctx, id, mode, effort, nil, nil, nil)
}
func (n *Node) updateModes(ctx context.Context, id, mode, effort string, pending, changed *bool, appliedKind *string) error {
	return n.updateModesWithInput(ctx, id, mode, effort, pending, changed, appliedKind, nil)
}
func (n *Node) updateModesWithInput(ctx context.Context, id, mode, effort string, pending, changed *bool, appliedKind *string, queued *recordwire.QueuedModel) error {
	var q any
	if queued != nil {
		q = queued
	}
	return modelpool.UpdateModes(ctx, id, mode, effort, pending, changed, appliedKind, q, updateDeps{n: n, planHistory: n.state}, n.state)
}

type planHistory interface {
	PreservePlanThen(id, prevMode, newMode string)
}

type updateDeps struct {
	n *Node
	planHistory
}

func (d updateDeps) EditAgent(ctx context.Context, id string) string {
	st, _ := d.n.state.get(id)
	return d.n.assistantConversationAgent(ctx, id, st)
}

func (d updateDeps) ReportModeRestart(id, mode, outcome, reason string) {
	d.n.reportModeRestart(id, mode, outcome, reason)
}

func (d updateDeps) EditConversationModes(ctx context.Context, id, mode, effort string) (string, error) {
	return d.n.assistantExec().EditConversationModes(ctx, d, id, mode, effort)
}

func (n *Node) flushConversationEdit(ctx context.Context, id string) error {
	return n.assistantExec().FlushConversationEdit(ctx, updateDeps{n: n, planHistory: n.state}, id)
}

func (n *Node) settleConversationEdit(p *nodeassistant.Process) {
	if err := n.assistantExec().SettleConversationEdit(updateDeps{n: n, planHistory: n.state}, p.ID(), func() { n.settleSoon(p) }); err != nil {
		n.logf("assistant %s: deferred settings refused: %v", short(p.ID()), err)
	}
}

func (n *Node) conversationEditBlocked(id string, p *nodeassistant.Process) bool {
	if n.segmentHasInteraction(id) {
		return true
	}
	n.mu.Lock()
	blocked := n.hookFlights.active(id) || n.recoveries().Of(id) != nil
	n.mu.Unlock()
	if blocked || p == nil {
		return blocked
	}
	blocked = p.EditBlocked()
	return blocked || p.StartedWith().Agent == "claude" && n.hasRunningSubagent(id)
}

// Called with Writes held. Never put a future mode into AppMode: approval,
// source authority and write-boundary checks read it during the current turn.
func (d updateDeps) ApplyConversationEdit(ctx context.Context, id, mode, effort string) (string, error) {
	n := d.n
	st, _ := n.state.get(id)
	if st.SegmentRetired || st.IsSubagent || st.Guest != nil || st.GuestKind != "" || st.RuntimeAssistant || st.Origin == originInbox || st.DispatchReadonly && mode != "" || n.assistantOrigin(id) == originInbox {
		return "", refusal(proto.CodeModesUnsupported, i18n.T(i18n.From(ctx), "rpc-errors.session_modes_unavailable"), map[string]any{"delivered": "none"})
	}
	if err := n.validAssistantSessionModes(ctx, id, mode, effort); err != nil {
		return "", err
	}
	p := n.localSessionProc(id)
	edit := nodeassistant.NewSettingsEdit(id, p, mode, effort, n.conversationAgent(id))
	return edit.AtBoundary(ctx, d, n.assistantExec().Life(), conversationRuntime{d, p, mode, st})
}

// conversationRuntime pins the process selected under the settings lock.
// A replacement cannot inherit a control request sent to the previous process.
type conversationRuntime struct {
	updateDeps
	proc *nodeassistant.Process
	mode string // the permission mode the edit asks for, "" for none
	st   sessionState
}

func (r conversationRuntime) BarsCodexMode(ctx context.Context, execution modelswitch.Execution) bool {
	return r.mode == proto.ModeBypass && codexModeIsReadOnly(r.st.AppMode) || r.n.codexMainBarred(ctx, execution, r.st, r.proc)
}

// EditBlocked does not count Codex's background terminals as work, unless the mode needs a new process: that one
// would kill them, and until then every send would be refused (nodeassistant.ErrOriginBusy).
func (r conversationRuntime) EditBlocked(id string) bool {
	p := r.proc
	r.n.mu.Lock()
	same := p == r.n.processes.Session(id)
	r.n.mu.Unlock()
	if !same {
		return true
	}
	if p != nil && p.OnlyTerminalsHold(r.mode) {
		p = nil // only what the conversation itself waits for is left to ask
	}
	return r.n.conversationEditBlocked(id, p)
}

func (r conversationRuntime) RetryEdit() {
	if r.proc != nil && r.proc.Alive() {
		r.n.settleSoon(r.proc)
	}
}

// EditAssistant is the edit of a caller that has the conversation to itself, such as a launcher switch.
func (d updateDeps) EditAssistant(ctx context.Context, id, mode, effort string, isGuest bool) (handled bool, err error) {
	n, p, agent := d.n, d.n.localSessionProc(id), ""
	if !p.TakesSettings() && (n.runtimeAssistant(id) || isGuest && (runtimeSessionID(id) || n.runtimes.ownerOf(id) != nil)) {
		return false, nil
	}
	if !isGuest {
		agent = n.conversationAgent(id)
	}
	return true, nodeassistant.NewSettingsEdit(id, p, mode, effort, agent).AtOnce(ctx, d)
}

func (d updateDeps) WantedModes(id string, p *nodeassistant.Process) (mode, effort string) {
	n := d.n
	if p != nil {
		n = ownerOf(p, n)
	}
	mode, effort = n.modesOf(id)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.modes[id].Effort == effortAuto {
		effort = effortAuto // the level in the transcript is what auto came to, not a new choice
	}
	return mode, effort
}

func (d updateDeps) CheckGuest(p *nodeassistant.Process, mode string) (bool, error) {
	guest, _, _, _, _ := ownerOf(p, d.n).guestSessionInfo(p.ID(), p.StartedWith().Cwd)
	if guest && mode != "" && mode != proto.ModeDefault {
		return true, errGuestAgent
	}
	return guest, nil
}

func (d updateDeps) KeepConfirmed(p *nodeassistant.Process, mode, effort string, explicit bool) bool {
	n, id := ownerOf(p, d.n), p.ID()
	n.mu.Lock()
	if now := n.processes.Session(id); now != nil && now != p {
		n.mu.Unlock()
		return false
	}
	n.noteModesLocked(id, mode, effort)
	n.mu.Unlock()
	n.writeModes(id, p.StartedWith().Cwd, mode, effort, explicit, true)
	return true
}

func (d updateDeps) KeepModes(id, mode, effort string, explicit bool) {
	d.n.noteModes(id, mode, effort)
	d.n.writeModes(id, "", mode, effort, explicit, true)
}

func (d updateDeps) ApplyCodexPick(ctx context.Context, id, mode, effort string) error {
	return d.n.checkCodexAssistantPick(ctx, id, mode, effort)
}

func (d updateDeps) StopIdle(id string, p *nodeassistant.Process, inLife bool) (stopped, replaced bool) {
	if !inLife {
		unlock, ok := d.n.assistantExec().Life().TryTake(id)
		if !ok {
			return false, d.n.localSessionProc(id) != p
		}
		defer unlock()
	}
	if d.n.stopIdleAssistant(id, p) {
		d.n.forgetCacheWarm(id)
		return true, false
	}
	return false, d.n.localSessionProc(id) != p
}

func (d updateDeps) EffortFingerprint(p *nodeassistant.Process, launcher string, model modelswitch.Execution) string {
	return ownerOf(p, d.n).executionFingerprint(launcher, executionOf(p, model))
}

func (d updateDeps) NotifySettings(p *nodeassistant.Process) {
	if p == nil {
		d.n.notifySessions()
		return
	}
	ownerOf(p, d.n).notifySessions()
}

func (d updateDeps) AwaitStateLoaded(ctx context.Context) error { return d.n.awaitStateLoaded(ctx) }
func (d updateDeps) GuestInfo(id string) modelpool.GuestInfo {
	g, room, kind, tools, cwd := d.n.guestSessionInfo(id, "")
	return modelpool.NewGuestInfo(g, room, kind, tools, cwd)
}
func (d updateDeps) IsSubagentID(id string) bool { return strings.Contains(id, subagentSep) }
func (d updateDeps) GuestToolsRefusal(kind string, tools []string, isRoom bool) error {
	if sessionassistant.CheckGuestToolsForKind(kind, tools) == nil {
		return nil
	}
	if isRoom {
		return errRoomRecord
	}
	return errGuestAgent
}
func (d updateDeps) IsAssistantSession(id string) bool { return d.n.isAssistantSession(id) }
func (d updateDeps) SwitchingRefusal(id string) error  { return d.n.switchingRefusal(id) }
func (d updateDeps) TryCodexEffort(ctx context.Context, id, mode, effort string) (bool, bool, error) {
	c, t, ok := d.n.codexEffortThreadCtx(ctx, id)
	if !ok {
		return false, false, nil
	}
	wait, err := d.n.setCodexSettings(ctx, id, c, t, "", mode, effort)
	return true, err == nil && !wait, err
}
func (d updateDeps) ValidAssistantSessionModes(ctx context.Context, id, mode, effort string) error {
	return d.n.validAssistantSessionModes(ctx, id, mode, effort)
}
func (d updateDeps) AssistantOrigin(id string) string   { return d.n.assistantOrigin(id) }
func (d updateDeps) ConversationAgent(id string) string { return d.n.conversationAgent(id) }
func (d updateDeps) RuntimeAssistant(id string) bool    { return d.n.runtimeAssistant(id) }
func (d updateDeps) IsDispatchReadonly(id string) bool {
	return d.n.isReadonlyProtected(nil, id)
}
func (d updateDeps) ValidModes(mode, effort string) error { return validModes(mode, effort) }
func (d updateDeps) HasCodexPath(id string) bool          { return d.n.codexPath(id) != "" }
func (d updateDeps) HasTraexPath(id string) bool          { return d.n.traexPath(id) != "" }
func (d updateDeps) Refuse(code, message string, data json.RawMessage) error {
	return refusal(code, message, rawMap(data))
}
func (d updateDeps) RefuseI18n(ctx context.Context, code, key string, data json.RawMessage) error {
	return refusal(code, i18n.T(i18n.From(ctx), key), rawMap(data))
}
func (d updateDeps) PartialErr(err error) error               { return partialModesErr(err) }
func (d updateDeps) NoPaneForModes(id string) error           { return d.n.noPaneForModes(id) }
func (d updateDeps) DialogMessage() string                    { return dialogMessage }
func (d updateDeps) GuestAgentError() error                   { return errGuestAgent }
func (d updateDeps) NoteModes(id, mode, effort string)        { d.n.noteModes(id, mode, effort) }
func (d updateDeps) NotifySessions()                          { d.n.notifySessions() }
func (d updateDeps) SetAutoDegraded(id string, degraded bool) { d.n.setAutoDegraded(id, degraded) }
func (d updateDeps) SetRuntimeModeAck(id string, h any, mode string) {
	d.n.setRuntimeModeAck(id, h.(*runtimeConn), mode)
}
func (d updateDeps) CcPluginSetSettings(ctx context.Context, id, model, effort string) (bool, error) {
	return d.n.ccPluginSetSettings(ctx, id, model, effort)
}
func (d updateDeps) CanBypassKnown(ctx context.Context, id string) (bool, bool) {
	return d.n.canBypassKnownIn(ctx, id, nil)
}
func (d updateDeps) Restartable(ctx context.Context, id string) error {
	return d.n.restartable(ctx, id)
}
func (d updateDeps) QueueModeRestart(ctx context.Context, id, mode string) error {
	return d.n.queueModeRestart(ctx, id, mode)
}
func (d updateDeps) IsRestartProcessUnknown(err error) bool {
	return errors.Is(err, errRestartProcessUnknown)
}
func (d updateDeps) PaneFor(ctx context.Context, id string) (string, error) {
	return d.n.paneFor(ctx, id)
}
func (d updateDeps) PaneProcessStopped(ctx context.Context, id, pane string) bool {
	return d.n.paneProcessStopped(ctx, id, pane)
}
func (d updateDeps) SaveStopped(ctx context.Context, id, model, mode, effort string) (bool, bool, error) {
	return d.n.saveStoppedClaudeSettings(ctx, id, model, mode, effort)
}
func (d updateDeps) DropModeRestart(id, mode string) bool { return d.n.dropModeRestart(id, mode) }
func (d updateDeps) InputTurn(ctx context.Context, id string) (func(), error) {
	return d.n.inputTurn(ctx, id)
}
func (d updateDeps) TakeModesInput(id string) func() { return d.n.switches().modesInput.Take(id) }
func (d updateDeps) DriveModes(id string) func()     { return d.n.driveModes(id) }
func (d updateDeps) TuiSetMode(ctx context.Context, id, pane, mode string) (bool, error) {
	return d.n.drivePermission(ctx, id, pane, mode)
}
func (d updateDeps) ModesOf(id string) (string, string) { return d.n.modesOf(id) }
func (d updateDeps) FollowResumeMode(id, mode string)   { d.n.followClaudeResumeMode(id, mode, true) }
func (d updateDeps) QueuedModelInputReady(ctx context.Context, id, pane string, queued any) error {
	_, err := d.n.terminalEdits().InputReady(ctx, id, pane, queued.(*recordwire.QueuedModel))
	return err
}
func (d updateDeps) OutsideStatus(id string) (string, bool) {
	c, ok := d.n.outsideClaude(id)
	return c.Status, ok
}
func (d updateDeps) SetTerminalEffort(ctx context.Context, id, pane, effort string, pending *bool, queued bool) error {
	return d.n.terminalEdits().SetTerminalEffort(ctx, id, pane, effort, pending, queued)
}
func (d updateDeps) Belongs(id string) (any, string) {
	h, label, _ := d.n.runtimes.belongs(id)
	if h == nil {
		return nil, label
	}
	return h, label
}
func (d updateDeps) RuntimeSessionFields(id string) modelpool.RuntimeSession {
	var st sessionState
	if d.n.state != nil {
		st, _ = d.n.state.get(id)
	}
	return modelpool.NewRuntimeSession(st.Launcher, st.GuestRoomID)
}
func (d updateDeps) RuntimeSupportsGuest(h any) bool {
	return d.n.runtimeSupportsGuest(h.(*runtimeConn))
}
func (d updateDeps) RuntimeSupportsInbox(h any) bool {
	return d.n.runtimeSupportsInbox(h.(*runtimeConn))
}
func (d updateDeps) ValidateGuestRuntimePolicy(isRoom bool, kind string, tools []string, cwd string) error {
	return d.n.validateGuestRuntimePolicy(isRoom, kind, tools, cwd)
}
func (d updateDeps) GuestRuntimeKind(kind string) string {
	return sessionassistant.GuestRuntimeKind(kind)
}
func (d updateDeps) RuntimeAssistantCwd(id string) string {
	var st sessionState
	if d.n.state != nil {
		st, _ = d.n.state.get(id)
	}
	return d.n.runtimeAssistantCwd(id, "", st)
}
func (d updateDeps) GuestEnv(h any) any {
	env := d.n.guestEnvForRuntime(h.(*runtimeConn))
	if env == nil {
		return nil
	}
	return env
}
func (d updateDeps) AssistantEnv(h any, cwd, id string) any {
	env := d.n.assistantEnvForRuntime(h.(*runtimeConn), cwd, id)
	if env == nil {
		return nil
	}
	return env
}
func (d updateDeps) RuntimeAgent(h any) string { return h.(*runtimeConn).agent() }
func (d updateDeps) ApplyAgySessionParams(ctx context.Context, h any, id, launcher string, params json.RawMessage) (json.RawMessage, error) {
	data := rawMap(params)
	rc := h.(*runtimeConn)
	sendMode, _ := data["permission_mode"].(string)
	_, enforceRO, _, gateErr := d.n.readonlyCallGate(ctx, rc, id, sessionState{}, rc.currentProfileGen(), rc.currentCapGen(), false, sendMode, false, true)
	if gateErr != nil {
		return nil, gateErr
	}
	if err := d.n.limitTurnParams(ctx, rc, id, launcher, data, enforceRO, true); err != nil {
		return nil, err
	}
	b, err := json.Marshal(data)
	return b, err
}
func (d updateDeps) BeginOrigin(h any, token, origin, launcher, cwd, id string) any {
	return d.n.runtimes.beginOriginStart(h.(*runtimeConn), token, origin, launcher, cwd, id)
}
func (d updateDeps) AbortOrigin(rec any) {
	d.n.runtimes.abortOriginStart(rec.(*runtimereg.PendingToken[*runtimeConn]))
}
func (d updateDeps) BeginGuest(h any, token, kind string, tools []string, launcher, cwd, roomID, id string) any {
	return d.n.runtimes.beginGuestStart(h.(*runtimeConn), token, kind, tools, launcher, cwd, roomID, id)
}
func (d updateDeps) AbortGuest(rec any) {
	d.n.runtimes.abortGuestStart(rec.(*runtimereg.PendingToken[*runtimeConn]))
}
func (d updateDeps) AbortGuestIfUnattested(rec any) (string, bool) {
	return d.n.runtimes.abortGuestStartIfUnattested(rec.(*runtimereg.PendingToken[*runtimeConn]))
}
func (d updateDeps) CloseUnattested(ctx context.Context, h any, id string) {
	d.n.closeUnattestedRuntimeSession(ctx, h.(*runtimeConn), id)
}
func (d updateDeps) CallSessionModes(ctx context.Context, h any, params json.RawMessage) (string, string, error) {
	rc := h.(*runtimeConn)
	data := rawMap(params)
	sid, _ := data["session_id"].(string)
	mode, _ := data["permission_mode"].(string)
	prevEnforce, _ := data["enforce_readonly"].(bool)
	if sb, ok := data["readonly_sandbox"].([]any); ok && len(sb) > 0 {
		prevEnforce = true
	}
	_, enforce, st, err := d.n.readonlyCallGate(ctx, rc, sid, sessionState{}, 0, 0, prevEnforce, mode, true, true)
	if err != nil {
		return "", "", err
	}
	if enforce && d.n.runtimes != nil && d.n.runtimes.ownerOf(sid) != nil && d.n.runtimes.ownerOf(sid) != rc {
		return "", "", readonlyStartUnsupported()
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeSendCallTimeout(rc))
	defer cancel()
	var res struct {
		PermissionMode string `json:"permission_mode"`
	}
	enforcedMode := rc.enforcedReadonlyMode(st.Launcher)
	err = rc.peer.Call(cctx, "session.modes", params, &res)
	return res.PermissionMode, enforcedMode, err
}
func (d updateDeps) IsAgyAutoUnavailable(err error) bool {
	return runtimeextras.IsAgyAutoModeUnavailableErr(err)
}
func (d updateDeps) ClearPendingPlan(h any, id string) { h.(*runtimeConn).clearPendingPlanMode(id) }
func (d updateDeps) InboxRuntimePolicy(cwd string) any { return d.n.inboxRuntimePolicy(cwd) }
func (d updateDeps) GuestPolicy(kind string, tools []string, cwd string) any {
	return guestRuntimePolicy{
		Kind:              kind,
		Tools:             tools,
		Cwd:               cwd,
		StripBuiltinTools: true,
		IsolateOwnerSetup: true,
	}
}
func (d updateDeps) RandHex(n int) string { return randHex(n) }
func (d updateDeps) RuntimeAwayError(ctx context.Context, label string) error {
	return d.n.runtimeAway(ctx, label)
}
func (n *Node) stoppedClaudeLauncherOK(launcher string) bool {
	if launcher == "" {
		return true
	}
	if isDesktopLauncher(launcher) {
		return false
	}
	if h, _ := n.startRuntime(launcher); h != nil {
		return false
	}
	if l, ok := n.managed.Launcher(launcher); ok {
		a := l.AgentType()
		return a == "" || a == "claude"
	}
	return launcherAgentType(launcher) == "claude"
}
func (n *Node) saveStoppedClaudeSettings(ctx context.Context, id, model, mode, effort string) (saved, changed bool, err error) {
	return modelpool.SaveStoppedSettings(ctx, stoppedSettingsPort{n}, n.state, id, model, mode, effort)
}

type stoppedSettingsPort struct{ n *Node }

func (p stoppedSettingsPort) ValidID(id string) bool            { return validID(id) }
func (p stoppedSettingsPort) IsAssistantSession(id string) bool { return p.n.isAssistantSession(id) }
func (p stoppedSettingsPort) IsRuntimeAssistant(id string) bool { return p.n.runtimeAssistant(id) }
func (p stoppedSettingsPort) IsGuest(id string) bool {
	g, _, _, _, _ := p.n.guestSessionInfo(id, "")
	return g
}
func (p stoppedSettingsPort) OutsideClaude(id string) bool {
	_, outside := p.n.outsideClaude(id)
	return outside
}
func (p stoppedSettingsPort) ExternalCodex(id string) bool { return p.n.externalCodex(id) }
func (p stoppedSettingsPort) HasCodexPath(id string) bool  { return p.n.codexPath(id) != "" }
func (p stoppedSettingsPort) HasTraexPath(id string) bool  { return p.n.traexPath(id) != "" }
func (p stoppedSettingsPort) RuntimeBelongsOrKnown(id string) bool {
	h, _, known := p.n.runtimes.belongs(id)
	return h != nil || known
}
func (p stoppedSettingsPort) SwitchingRefusal(id string) error { return p.n.switchingRefusal(id) }
func (p stoppedSettingsPort) StateAvailable() bool             { return p.n.state != nil }
func (p stoppedSettingsPort) AwaitStateLoaded(ctx context.Context) error {
	return p.n.awaitStateLoaded(ctx)
}
func (p stoppedSettingsPort) StateGet(id string) (modelpool.StoppedState, bool) {
	st, ok := p.n.state.get(id)
	return modelpool.NewStoppedState(st.Launcher, st.Model), ok
}
func (p stoppedSettingsPort) StoppedLauncherOK(launcher string) bool {
	return p.n.stoppedClaudeLauncherOK(launcher)
}
func (p stoppedSettingsPort) TranscriptPath(id string) string { return p.n.transcriptPath(id) }
func (p stoppedSettingsPort) TranscriptCwd(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return p.n.meta(path, fi).cwd
}
func (p stoppedSettingsPort) SessionCwd(id string) string { return p.n.sessionCwd(id) }
func (p stoppedSettingsPort) ValidateModes(mode, effort string) error {
	return validModes(mode, effort)
}
func (p stoppedSettingsPort) ModelCommand(model string) error {
	_, err := modelswitch.ModelCommand(model)
	return err
}
func (p stoppedSettingsPort) IsDefaultAlias(model string) bool { return isDefaultAlias(model) }
func (p stoppedSettingsPort) ResolveModel(ctx context.Context, launcher, model string) (string, error) {
	return p.n.resolveClaudeModelArg(ctx, launcher, model)
}
func (p stoppedSettingsPort) ModesOf(id string) (string, string) { return p.n.modesOf(id) }
func (p stoppedSettingsPort) PickedModel(id string) string       { return p.n.pickedModel(id) }
func (p stoppedSettingsPort) NowNano() int64                     { return time.Now().UnixNano() }
func (p stoppedSettingsPort) SetRestartCleared(id string) {
	p.n.switches().setRestart(id, "", time.Time{}, 0, "")
}
func (p stoppedSettingsPort) NoteModes(id, mode, effort string) { p.n.noteModes(id, mode, effort) }
func (p stoppedSettingsPort) ClearMemoryModel(id string) {
	p.n.mu.Lock()
	if m, ok := p.n.modes[id]; ok {
		m.Model, m.Awaited = nil, nil
		p.n.modes[id] = m
	}
	p.n.mu.Unlock()
}
func (p stoppedSettingsPort) NoteModel(id, model string) {
	p.n.noteModel(id, model, p.n.transcriptModel(id))
}
func (p stoppedSettingsPort) FollowResumeMode(id, mode string) {
	p.n.followClaudeResumeMode(id, mode, true)
}
func (p stoppedSettingsPort) ForgetOfflineScan()              { forgetOfflineScan() }
func (p stoppedSettingsPort) NotifySessions()                 { p.n.notifySessions() }
func (p stoppedSettingsPort) Logf(format string, args ...any) { p.n.logf(format, args...) }
func partialModesErr(err error) error {
	return modelpool.PartialModesErr(err, deliveredUnknown, notDelivered)
}
func (n *Node) noPaneForModes(id string) error {
	if _, outside := n.outsideClaude(id); outside {
		return refusal(proto.CodeModesOnComputer, i18n.T(i18n.Default, "rpc-errors.modes_on_computer"), nil)
	}
	return refusal(proto.CodeModesNotRunning, i18n.T(i18n.Default, "rpc-errors.modes_not_running"), nil)
}
func tuiMode(screen string) string { return modelpool.TuiMode(screen) }

type boxState struct {
	text           string // the box's text as shown ("" for none)
	draft          bool   // nothing may be typed into the box: its text is typed, or may be
	seen           bool   // the box was found on a read with colors (nothing hides it)
	plain, unclear bool
}

func (n *Node) claudeBox(ctx context.Context, pane string, probe bool) (boxState, error) {
	if !n.plainScreen(pane) {
		if s, err := n.readPaneANSI(ctx, pane, "visible", 60); err == nil {
			if in := screen.ClaudeInput(s); in.Box {
				return boxState{text: in.Text, draft: in.Draft, seen: true}, nil
			}
		}
	}
	plain, err := n.readPane(ctx, pane, "visible", 60)
	if err != nil {
		return boxState{}, err
	}
	text, shown := inputbox.Text(plain)
	if shown && inputbox.Empty(text) {
		return boxState{text: text}, nil
	}
	if !probe || !n.plainScreen(pane) { // a herdr box is probed for a message only (checkPaneReady)
		return boxState{text: text, draft: true, plain: true}, nil
	}
	b, _ := n.probedBox(ctx, pane, text)
	return b, nil
}
func (n *Node) probedBox(ctx context.Context, pane, text string) (boxState, error) {
	switch v, probed, err := n.probeClaudeBox(ctx, pane, text); {
	case !probed:
		return boxState{text: text, draft: true, plain: true}, nil
	case err != nil:
		return boxState{text: text, draft: true, unclear: true}, err
	case v == inputbox.Suggestion():
		return boxState{text: text}, nil
	case v == inputbox.Draft():
		return boxState{text: text, draft: true}, nil
	}
	return boxState{text: text, draft: true, unclear: true}, nil
}
func (b boxState) box() modelpool.Box {
	return modelpool.NewBox(b.text, b.draft, b.seen, b.plain, b.unclear)
}

func (n *Node) terminalAwaitingInput(id string) bool {
	return n.waitsForInput(id) || n.hasPendingInteraction(id)
}

func (d updateDeps) DeferTerminalMode(ctx context.Context, id, pane, mode string, cancelled bool) (string, error) {
	return d.n.terminalEdits().DeferTerminalMode(ctx, id, pane, mode, cancelled)
}
