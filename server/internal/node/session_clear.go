package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/wireids"
)

type sessionClearLaunch struct {
	id, launcher, engine, cwd, mode, effort, agyConversation string
	agyCleared                                               []string
	execution                                                modelExecution
	previous                                                 record.View
	title                                                    string
	// freshID is the id a Claude fresh start preallocates; "" for the other families and the restored starts.
	freshID string
	// sameID says the fresh start is expected to bind the session id (Antigravity reuses its id).
	sameID bool
	before *record.Snapshot // the record previous shows, for the start that takes its place and for putting it back
}

// terminalSite is the verified terminal a clear operation acts on.
type terminalSite struct {
	id  string
	key string
	a   host.Agent
	h   host.Host
	ref host.PaneRef
}

type sessionClearKey struct{}

// retryStartKey carries the credential of a same-id clear start and its rollback.
type retryStartKey struct{}

func retryStartFrom(ctx context.Context) *record.RetryStart {
	r, _ := ctx.Value(retryStartKey{}).(*record.RetryStart)
	return r
}

// clearedBy is what a start under ctx takes over from the conversation Clear Context replaces, nil for none.
func clearedBy(ctx context.Context) *record.Cleared {
	p := clearingSession(ctx)
	if p == nil {
		return nil
	}
	return p.before.Clear(p.title)
}

func clearingSession(ctx context.Context) *sessionClearLaunch {
	p, _ := ctx.Value(sessionClearKey{}).(*sessionClearLaunch)
	return p
}

func clearUnsupported(reason string) error {
	return refusal(proto.CodeClearUnsupported, reason, nil)
}

// clearOwner is what one terminal CLI answers for clearing its own conversation: whether it is busy, how its launch
// is planned and its composer checked, how its pane binding is released and its fresh or restored session started,
// and what its identity cleanup needs. The shared flow only orders these steps.
type clearOwner interface {
	stillOpen(id string) error
	clearBusy(id string, current host.Agent) bool
	prepareClear(ctx context.Context, site terminalSite, p *sessionClearLaunch) error
	checkComposer(ctx context.Context, site terminalSite, p *sessionClearLaunch) error
	releaseForClear(site terminalSite, p *sessionClearLaunch) string
	openEmpty(ctx context.Context, site terminalSite, p *sessionClearLaunch) (*proto.Session, error)
	restoreClear(ctx context.Context, site terminalSite, p *sessionClearLaunch, shells []string, dir string) error
	clearOldIdentity(site terminalSite, p *sessionClearLaunch, newID string)
	finishSameID(site terminalSite, p *sessionClearLaunch)
	withdrawExclusions(site terminalSite, p *sessionClearLaunch)
}

// clearSession replaces an idle terminal conversation in its own pane. The previous transcript stays available
// under its original identity. Once the quit starts, the restart and recovery have their own deadline.
func (n *Node) clearSession(ctx context.Context, id, title string) (devicewire.SessionClearResult, error) {
	result := devicewire.SessionClearResult{}
	if id == "" {
		return result, clearUnsupported("a terminal Agent session is required")
	}
	if route, ok := sessionRouteFrom(ctx); ok && route.Kind != proto.SessionRouteTerminal {
		return result, clearUnsupported("this session does not use a terminal that Persona can restart")
	}
	ctx, cancel := context.WithTimeout(ctx, switchProbeWait)
	defer cancel()
	if err := n.state.Loaded(ctx); err != nil {
		return result, err
	}
	if n.isVisitorSession(id) {
		return result, clearUnsupported("visitor sessions cannot be cleared")
	}
	if n.restarting(id) {
		return result, refusal(proto.CodeClearBusy, "the agent is starting again", nil)
	}
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return result, err
	}
	defer unlock()
	a, h, ref, err := n.switchTerminalSession(ctx, id, true, clearUnsupported)
	if err != nil {
		return result, err
	}
	site := terminalSite{id: id, key: a.PaneID, a: a, h: h, ref: ref}
	engine := n.engineOf(a)
	owner, ok := n.cli(engine).(clearOwner)
	if !ok {
		return result, clearUnsupported(engine + " sessions cannot be cleared")
	}
	if err := n.checkClearIdle(ctx, site, owner); err != nil {

		return result, err
	}
	p, err := n.planClear(ctx, site, owner, title)
	if err != nil {
		return result, err
	}
	if err := owner.checkComposer(ctx, site, p); err != nil {
		return result, err
	}
	if err := n.checkClearIdle(ctx, site, owner); err != nil {
		return result, err
	}
	row := proto.Session{SessionID: id, Agent: engine, Launcher: p.launcher, Cwd: p.cwd, PaneID: site.a.PaneID,
		TabID: site.a.TabID, WorkspaceID: site.a.WorkspaceID, Status: proto.StatusIdle, Starting: true, UpdatedAt: time.Now().UTC()}
	if !n.switches().begin(id, row) {
		return result, refusal(proto.CodeClearBusy, "the agent is starting again", nil)
	}
	defer func() {
		if serving := n.switches().end(id); serving != nil && serving != n {
			serving.notifySessionsSoon()
		}
		n.notifySessionsSoon()
	}()
	n.notifySessionsSoon()

	work, stop := context.WithTimeout(context.WithoutCancel(ctx), switchBudget)
	defer stop()
	newID, err := n.restartClearedSession(work, site, owner, p)
	if err != nil {
		return result, err
	}
	return devicewire.SessionClearResult{OK: true, SessionID: wireids.SessionID(newID), PreviousSessionID: wireids.SessionID(id)}, nil
}

func (n *Node) checkClearIdle(ctx context.Context, site terminalSite, owner clearOwner) error {
	if err := n.refreshHosts(ctx, site.h); err != nil {
		return clearUnsupported("could not verify the current terminal Agent")
	}

	current, live := n.agent(site.id)
	if !live || current.PaneID != site.a.PaneID || n.engineOf(current) != n.engineOf(site.a) || len(n.alsoOpenIn(site.id)) != 0 {

		return clearUnsupported("the Agent does not have a unique live terminal")
	}
	if n.restarting(site.id) || n.clearSessionBusy(site.id, current, owner) {
		return refusal(proto.CodeClearBusy, "the Agent must be idle before clearing its context", nil)
	}
	return nil
}

// clearSessionBusy holds the shared status/work-send conditions; the owner adds its own signs of a running turn.
func (n *Node) clearSessionBusy(id string, current host.Agent, owner clearOwner) bool {
	if current.AgentStatus != proto.StatusIdle && current.AgentStatus != proto.StatusDone ||
		n.workSent.recent(current.PaneID, time.Now()) {
		return true
	}

	return owner.clearBusy(id, current)

}

// planClear resolves the launcher and the launch record common to every family, then lets the owner work out its
// own cwd, mode, effort and conversation identity and validate the launcher.
func (n *Node) planClear(ctx context.Context, site terminalSite, owner clearOwner, title string) (*sessionClearLaunch, error) {
	id, engine := site.id, n.engineOf(site.a)
	launcher, known := n.engineOwnLauncher(id, engine)
	if !known || n.offLauncher(id) {
		return nil, refusal(proto.CodeSwitchLauncherMissing, "the Agent's current launcher could not be resolved", nil)
	}
	before, _ := n.state.Snapshot(id)
	prev := before.View()
	p := &sessionClearLaunch{id: id, launcher: launcher, engine: engine, previous: prev, before: before, title: cmp.Or(title, prev.InheritedTitle())}
	p.execution = n.ranExecution(id, prev.LaunchRestore())
	p.execution.TaskInstructions = prev.TaskInstructions()

	if err := owner.prepareClear(ctx, site, p); err != nil {
		return nil, err

	}
	if !filepath.IsAbs(p.cwd) || !dirExists(p.cwd) {
		return nil, clearUnsupported("the Agent's working directory could not be located")
	}
	return p, nil
}

func (n *Node) restartClearedSession(ctx context.Context, site terminalSite, owner clearOwner, p *sessionClearLaunch) (string, error) {
	stillIdle := func() error {
		if current, ok := n.agent(p.id); ok && current.PaneID == site.a.PaneID && n.clearSessionBusy(p.id, current, owner) {
			return refusal(proto.CodeClearBusy, "the Agent became busy before it could exit", nil)
		}
		return nil
	}
	if quit, err := n.quitAgentRounds(ctx, p.id, site.a.PaneID, site.h, stillIdle); err != nil || !quit {
		var coded *rpc.Error
		if errors.As(err, &coded) && coded.Code == proto.CodeClearBusy {
			return "", err
		}
		return "", refusal(proto.CodeClearNotStopped, fmt.Sprintf("the Agent did not quit: %v", err), nil)
	}

	shells, dir, err := n.shellAfterQuit(ctx, p.id, owner.stillOpen, site.a, site.h, site.ref)

	if err != nil {
		return "", refusal(proto.CodeClearFailedStopped, err.Error(), nil)
	}
	// A pane can outlive its process's cached identity. Drop the binding only after confirming that the shell is back.
	mark := owner.releaseForClear(site, p)
	// The cleared conversation restarts with a fresh session id; drop the old session's in-memory fold "Always"
	// grants with it (fold_grants.go).
	n.foldGrants.ClearSession(p.id)

	retryCtx := context.WithValue(ctx, retryStartKey{}, p.before.Retry())
	freshCtx := context.WithValue(retryCtx, sessionClearKey{}, p)
	start, cancel := switchStartCtx(freshCtx, site.a, site.h, site.ref, shells, dir, p.cwd)
	fresh, startErr := owner.openEmpty(start, site, p)
	cancel()
	if startErr == nil {
		startErr = sessionexec.FreshBindingError(fresh, site.a.PaneID, p.id, p.sameID)
	}
	if startErr != nil {
		if maybeDelivered(startErr) {
			// The command may have reached a CLI that is still starting: stop where it is, without a second start,
			// pane clear or rollback to the old conversation.
			return "", startErr
		}

		if p.freshID != "" {
			n.state.DetachPane(p.freshID)
		}
		shells, dir, err = n.clearPane(ctx, p.id, owner.stillOpen, site.a, site.h, site.ref)

		if err == nil {
			err = owner.restoreClear(retryCtx, site, p, shells, dir)
		}
		n.logf("session %s: clear start failed: %v; recovery: %v", p.id, startErr, err)
		if err != nil {
			owner.withdrawExclusions(site, p)
			return "", refusal(proto.CodeClearFailedStopped, fmt.Sprintf("the fresh start failed (%v), and the previous session could not resume (%v)", startErr, err), nil)
		}
		return "", refusal(proto.CodeClearFailed, "the fresh start failed and the previous session resumed in its terminal", nil)
	}
	if fresh.SessionID != p.id {
		n.state.DetachPane(p.id)
		owner.clearOldIdentity(site, p, fresh.SessionID)
		n.carryTodo(ctx, site.h, site.ref, site.a)
		if launch, ok := site.h.(host.Launcher); ok && mark == p.id {
			n.markPersonaTab(ctx, launch, site.ref, fresh.SessionID)
		}
	} else {
		n.state.ClearContext(p.before)
		n.mu.Lock()
		n.settings.Delete(p.id)
		delete(n.ultracodes, p.id)
		n.mu.Unlock()
		owner.finishSameID(site, p)
	}
	n.switches().setPending(p.id, nil)
	return fresh.SessionID, nil
}

// ---- Claude Code ----

func (c claudeCLI) clearBusy(id string, _ host.Agent) bool {
	n := c.n
	return n.backgroundWork(id) != "" || n.cx.hasOutsideAsk(id)
}

func (c claudeCLI) prepareClear(ctx context.Context, site terminalSite, p *sessionClearLaunch) error {
	n := c.n
	p.cwd = n.switchCwd(p.id, site.a)
	r := n.resumeWith(p.id, sendOpts{})
	p.mode, p.effort = r.mode, cmp.Or(r.effort, p.previous.ModelEffort())
	p.execution.ConfigDir = r.execution.ConfigDir
	_, _, err := n.checkSwitchLauncher(ctx, p.id, p.launcher, p.execution.Model)
	if p.execution.ConfigDir != "" {
		if pinErr := n.checkPinnedClaudeProfile(ctx, p.launcher, p.execution.ConfigDir); pinErr != nil {
			return refusal(proto.CodeSwitchConfigDir, pinErr.Error(), nil)
		}
		var coded *rpc.Error
		if errors.As(err, &coded) && coded.Code == proto.CodeSwitchConfigDir {
			err = n.checkSwitchConfigDir(p.id, p.launcher, p.execution.ConfigDir, true)
		}
	}
	if err != nil {
		return modelswitch.AsSwitchError(err, clearUnsupported)
	}
	if err := validModes(p.mode, p.effort); err != nil {
		return clearUnsupported(err.Error())
	}
	if m := n.metaOf(p.id); m.titleManual && p.title == "" {
		p.title = m.title
	}
	return nil
}

func (c claudeCLI) checkComposer(ctx context.Context, site terminalSite, _ *sessionClearLaunch) error {
	if err := c.n.checkPaneFor(ctx, site.a.PaneID, c.n.engineOf(site.a), sendOpts{readBox: true}); err != nil {
		return err
	}
	return nil
}

func (c claudeCLI) releaseForClear(site terminalSite, p *sessionClearLaunch) string {
	n := c.n
	n.mu.Lock()
	n.panes.ClearPane(n.paneGrants(), site.a.PaneID, p.id)
	mark := n.personaTabLocked(n.panes.View(), site.a)
	n.mu.Unlock()
	return mark
}

func (c claudeCLI) openEmpty(ctx context.Context, site terminalSite, p *sessionClearLaunch) (*proto.Session, error) {
	p.freshID = newUUID()
	return c.n.startOnce(ctx, p.cwd, p.launcher, "", "", site.a.WorkspaceID, p.mode, p.effort, "", p.freshID, p.engine, p.execution)
}

func (c claudeCLI) restoreClear(ctx context.Context, site terminalSite, p *sessionClearLaunch, shells []string, dir string) error {
	start, cancel := switchStartCtx(ctx, site.a, site.h, site.ref, shells, dir, p.cwd)
	defer cancel()
	_, err := c.n.startOnce(start, p.cwd, p.launcher, "", p.id, site.a.WorkspaceID, p.mode, p.effort, "", "", p.engine, p.execution)
	c.n.state.UndoEngineSwitch(p.before, p.previous.Launcher() != "", retryStartFrom(ctx))
	return err
}

func (c claudeCLI) clearOldIdentity(_ terminalSite, _ *sessionClearLaunch, _ string) {}

func (c claudeCLI) finishSameID(_ terminalSite, _ *sessionClearLaunch) {}

func (c claudeCLI) withdrawExclusions(_ terminalSite, _ *sessionClearLaunch) {}

// ---- Codex ----

func (c codexCLI) clearBusy(id string, current host.Agent) bool {
	n := c.n
	_, t, err := n.codexOwner(id)
	return err == nil && t.turn != "" || n.cx.hasApproval(id) || n.cx.hasBlockingAsk(id, n.codexPath(id))
}

func (c codexCLI) prepareClear(ctx context.Context, site terminalSite, p *sessionClearLaunch) error {
	n := c.n
	p.cwd = cmp.Or(p.previous.Cwd(), n.codexCwd(p.id), site.a.ForegroundCwd, site.a.Cwd)
	p.mode = n.codexPermissionMode(p.id)
	p.execution.Effort = p.previous.ModelEffort()
	if !isCodexWaitID(p.id) {
		codexPath := n.codexPath(p.id)
		if codexPath == "" {
			return clearUnsupported("the original Codex thread could not be located for recovery")
		}
		n.forgetMeta(codexPath)
		m := n.metaOf(p.id)
		rolloutModel := m.model
		if m.speed.Model != "" && !m.speed.At.Before(m.modelAt) {
			rolloutModel = m.speed.Model
		}
		if rolloutModel != "" {
			p.execution.Model = rolloutModel
		}
		if m.effort != "" {
			p.execution.Effort = m.effort
		}
		if p.mode == "" && m.mode == "never" && m.sandbox == "danger-full-access" {
			p.mode = proto.ModeBypass
		}
		var pendingModel, pendingEffort, threadModel, threadEffort string
		var levels []string
		haveLevels := false
		if co, t, err := n.codexOwner(p.id); err == nil {
			// Clearing starts a new thread, so carry forward the next turn's settings.
			pendingModel, pendingEffort = n.pendingCodexSettings(p.id, co, t, nil).Values()
			threadModel, threadEffort = t.model, t.effort
			levels = co.efforts(cmp.Or(pendingModel, t.model, p.execution.Model))
			haveLevels = true
		} else if p.execution.Model != "" {
			if entry, listed := codexModelEffortsIn(codexHomeOf(codexPath), p.execution.Model); listed {
				levels, haveLevels = entry.Levels, true
			}
		}
		newModel, newEffort, resetFingerprint := codex.ClearModelEffort(
			p.execution.Model, p.execution.Effort, pendingModel, pendingEffort,
			threadModel, threadEffort, p.previous.Model(), levels, haveLevels)
		p.execution.Model, p.execution.Effort = newModel, newEffort
		if resetFingerprint {
			p.execution.Fingerprint = ""
		}
		if p.title == "" && m.titleManual {
			p.title = m.title
		}
	}
	if err := n.cli(p.engine).(switchTarget).checkLauncher(ctx, p.launcher, p.execution.Model); err != nil {
		return modelswitch.AsSwitchError(err, clearUnsupported)
	}
	if argv, _ := n.codexLauncher(ctx, p.launcher); !isCodexWaitID(p.id) {
		if _, err := n.codexReadonlyArgs(p.launcher, argv, p.mode); err != nil {
			return clearUnsupported(err.Error())
		}
	}
	return nil
}

func (c codexCLI) checkComposer(ctx context.Context, site terminalSite, _ *sessionClearLaunch) error {
	// Reading the screen here does not dismiss a pager or a pending question.
	s, err := c.n.codexScreen(ctx, site.a.PaneID)
	if err != nil {
		return unreadBoxRefusal()
	}
	if s.View != screen.CodexComposer {
		return refusal(screen.DialogOpen, "the Codex composer is not available", nil)
	}
	if s.Draft != "" {
		return refusal(screen.InputDraft, codexask.DraftMessage(s.Draft), nil)
	}
	return nil
}

func (c codexCLI) releaseForClear(site terminalSite, p *sessionClearLaunch) string {
	n := c.n
	n.mu.Lock()
	n.panes.ClearPane(n.paneGrants(), site.a.PaneID, p.id)
	mark := n.personaTabLocked(n.panes.View(), site.a)
	n.mu.Unlock()
	return mark
}

func (c codexCLI) openEmpty(ctx context.Context, site terminalSite, p *sessionClearLaunch) (*proto.Session, error) {
	fresh, err := c.n.startOnce(ctx, p.cwd, p.launcher, "", "", site.a.WorkspaceID, p.mode, p.effort, "", "", p.engine, p.execution)
	return fresh, err
}

func (c codexCLI) restoreClear(ctx context.Context, site terminalSite, p *sessionClearLaunch, shells []string, dir string) error {
	n := c.n
	start, cancel := switchStartCtx(ctx, site.a, site.h, site.ref, shells, dir, p.cwd)
	defer cancel()
	if isCodexWaitID(p.id) {
		// An empty Codex without a native thread has nothing to resume. Recreate its empty waiting row.
		start = context.WithValue(start, clearRestoreWaitKey{}, p.id)
		_, err := n.startOnce(start, p.cwd, p.launcher, "", "", site.a.WorkspaceID, p.mode, "", "", "", p.engine, p.execution)
		return err
	}
	launch, argv, err := n.codexResumeArgv(start, p.launcher, p.mode, p.cwd, p.execution)
	if err != nil {
		return err
	}
	argv = codexTaskArgs(argv, codexKeptTaskInstructions(p.previous))
	st := codexResumeOf(p.previous)
	st.cwd = p.cwd
	return n.resumeCodex(start, launch, p.id, st, argv, "", site.a.WorkspaceID, "")
}

func (c codexCLI) clearOldIdentity(_ terminalSite, p *sessionClearLaunch, _ string) {
	c.n.forgetCodexJoin(p.id)
	c.n.setCodexPending(p.id, nil)
}

func (c codexCLI) finishSameID(_ terminalSite, _ *sessionClearLaunch) {}

func (c codexCLI) withdrawExclusions(_ terminalSite, _ *sessionClearLaunch) {}

// ---- Antigravity ----

func (c agyCLI) clearBusy(string, host.Agent) bool { return false }

func (c agyCLI) clearAgyEffort(launcher, model, prevEffort string, modes agy.SwitchOrchMode) string {
	found, efforts := false, []string(nil)
	if entry, ok := c.n.agyCatalogFor(launcher, model); ok {
		found, efforts = true, entry.efforts
	}
	return agy.ClearEffort(model, prevEffort, modes.Effort, modes.EffortModel, modes.Model != nil, found, efforts)
}

func (c agyCLI) prepareClear(ctx context.Context, site terminalSite, p *sessionClearLaunch) error {
	n := c.n
	p.cwd = c.cwd(p.id, site.a)
	n.mu.Lock()
	view, _ := n.settings.View(p.id)
	n.mu.Unlock()
	modes := view.Agy()
	p.mode = cmp.Or(modes.Mode, p.previous.AppMode(), proto.ModeDefault)
	if p.mode == "auto" && n.agyAutoModeUnavailable(p.launcher) {
		return clearUnsupported("the launcher cannot restart Antigravity in its current permission mode")
	}
	p.agyConversation = n.agyConversation(p.id, site.a.PaneID)
	if p.agyConversation == "" {
		return clearUnsupported("the original Antigravity conversation could not be identified for recovery")
	}
	p.sameID = true
	p.agyCleared = []string{p.agyConversation}
	if raw := panebind.ReportedConversation(site.a); raw != "" && raw != p.agyConversation {
		p.agyCleared = append(p.agyCleared, raw)
	}
	if p.execution.Model == "" {
		p.execution.Model = n.agyTranscriptModel(p.id, site.a.PaneID)
	}
	p.execution.Effort = c.clearAgyEffort(p.launcher, p.execution.Model, p.previous.ModelEffort(), modes)
	if err := n.cli(p.engine).(switchTarget).checkLauncher(ctx, p.launcher, ""); err != nil {
		return modelswitch.AsSwitchError(err, clearUnsupported)
	}
	if _, err := n.agyPaneStartModel(ctx, p.launcher, p.execution.Model, p.execution.Effort); err != nil {
		return clearUnsupported(err.Error())
	}
	return nil
}

func (c agyCLI) checkComposer(ctx context.Context, site terminalSite, p *sessionClearLaunch) error {
	n := c.n
	if err := n.checkPaneFor(ctx, site.a.PaneID, p.engine, sendOpts{readBox: true}); err != nil {
		return err
	}
	shown, err := n.readPane(ctx, site.a.PaneID, "visible", 60)
	if err != nil {
		return unreadBoxRefusal()
	}
	shownMode := agyPanePermissionMode(shown)
	if agyHasDraft(shown) && shownMode == "" {
		return refusal(screen.InputDraft, "the Antigravity composer has an unsent draft", nil)
	}
	if shownMode == proto.ModePlan {
		p.mode = shownMode
	}
	return nil
}

func (c agyCLI) releaseForClear(site terminalSite, p *sessionClearLaunch) string {
	n := c.n
	n.mu.Lock()
	known := append(slices.Clone(p.agyCleared), p.agyConversation, panebind.ReportedConversation(site.a))
	p.agyCleared = n.panes.ClearAgyPane(n.paneGrants(), site.a.PaneID, p.id, known...)
	delete(n.agyShown, p.id)
	mark := n.personaTabLocked(n.panes.View(), site.a)
	n.mu.Unlock()
	return mark
}

func (c agyCLI) openEmpty(ctx context.Context, site terminalSite, p *sessionClearLaunch) (*proto.Session, error) {
	launch, err := c.n.launcherFor(site.h.Kind())
	if err != nil {
		return nil, err
	}
	return c.n.startWorkAgent(ctx, launch, p.cwd, p.launcher, p.engine, p.execution.Model,
		p.execution.Effort, p.mode, "", site.a.WorkspaceID, "")
}

func (c agyCLI) restoreClear(ctx context.Context, site terminalSite, p *sessionClearLaunch, shells []string, dir string) error {
	n := c.n
	start, cancel := switchStartCtx(ctx, site.a, site.h, site.ref, shells, dir, p.cwd)
	defer cancel()
	n.panes.UnclearAgy(site.a.PaneID, p.agyCleared...) // rollback deliberately resumes the conversation that was excluded
	launch, err := n.launcherFor(site.h.Kind())
	if err != nil {
		return err
	}
	_, err = n.startWorkAgentWithResume(start, launch, p.cwd, p.launcher, agyAgent, p.execution.Model,
		p.execution.Effort, p.mode, "", site.a.WorkspaceID, "", p.agyConversation)
	n.state.UndoEngineSwitch(p.before, p.previous.Launcher() != "", retryStartFrom(ctx))
	return err
}

func (c agyCLI) clearOldIdentity(_ terminalSite, _ *sessionClearLaunch, _ string) {}

func (c agyCLI) finishSameID(site terminalSite, p *sessionClearLaunch) {
	if p.execution.Effort == "" {
		return
	}
	n := c.n
	st, _ := n.state.Get(p.id)
	n.noteAgySwitch(p.id, "", "", cmp.Or(st.Model(), p.execution.Model), p.execution.Effort, true)
}

func (c agyCLI) withdrawExclusions(site terminalSite, p *sessionClearLaunch) {
	if len(p.agyCleared) == 0 {
		return
	}
	c.n.panes.UnclearAgy(site.a.PaneID, p.agyCleared...)
}

type clearRestoreWaitKey struct{}
