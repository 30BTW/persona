package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// Switching a running terminal Agent between Claude Code and Codex (#5054, docs/integrations/claude-integration.md
// "Switching a running Agent to another engine", docs/protocol/protocol.md "Switching a running Agent to another
// engine"). It is the launcher switch of launcher_switch.go (#5035) with a launcher of the other engine: picked, it is
// kept as the session's pending switch, now naming the engine it moves to (pending_switch.agent); the user's next
// message from the chat carries it out inside its turn. The agent is quit in its terminal and the other engine started
// in the same shell, with the message behind a handoff of the conversation so far (engine_handoff.go). When the
// conversation ran on that engine before, the session it ran in then (the parked one) is resumed instead, with only
// what happened meanwhile in front of the message; one that cannot be resumed (another profile holds it, something has
// it open, its files are gone) gives way to a fresh session with the whole handoff.
//
// One conversation, one row: the session running it now carries its earlier stretches (Session.engine_history, kept
// in its state record), and the session list leaves out every session named there. They stay on disk, readable and
// resumable, and a switch back resumes the most recent one of that engine.
//
// What fails is rolled back as #5035 does: a parked session that does not come up gives way to a fresh one once; a
// start of the other engine that does not come up has its pane cleared, the agent resumed on its own launcher in the
// same shell (switch_failed), or stopped when even that does not come up (switch_failed_stopped). A failed switch is
// dropped, and its message refused with nothing typed and its words kept by the client. Only a start that certainly
// never got the message falls back so: one that may have it (codex-start read it, a claude was typed it) ends the
// switch where it is, the message answered as not known to have gone, so it never runs twice (unconfirmedSwitch). The
// parked session is held as switching while the switch resumes it (resumeParked): no second writer of it starts.
//
// Only text goes over: a message with photos is refused (switch_unsupported) and the switch waits, rather than the
// photos being lost on the way. Effort is the one picked only (the engines' levels differ); the permission mode goes
// where the other engine has it (plan, and bypassPermissions between Claude Code and Codex).

// engineSwitchBudget bounds a switch to the other engine from the first Ctrl+C on: up to three starts where the
// launcher switch has two (the parked session, a fresh one, the agent back on its own launcher), each within
// switchStartWait, with the quit and the panes cleared between them. With the checks before the quit
// (switchProbeWait) and the handoff it builds before the quit, it stays under the hub's wait for a message with
// apply_switch (switchSendWait, 8 minutes).
const engineSwitchBudget = switchBudget + 30*time.Second

// enginePlan is what carrying out a switch to the other engine needs, all of it worked out before the agent is quit.
type enginePlan struct {
	a   host.Agent
	h   host.Host
	ref host.PaneRef
	// from and to are the engines ("claude", "codex"); own is the launcher the session runs on, the one a rollback
	// resumes it on.
	from, to, own string
	launcher      string
	// cwd is the conversation's directory: where a fresh session of the other engine starts.
	cwd string
	// legs are the conversation's earlier stretches, as the session's record has them.
	legs []proto.EngineLeg
	// parked is the earlier session of the other engine that a switch back resumes ("" for a fresh one), its stretch's
	// index in legs and its own directory.
	parked    string
	parkedLeg int
	parkedCwd string
	// model is the model the handoff names: the one picked, else the one the launcher names for itself ("" when
	// neither says). fresh and resume are what the starts run with.
	model         string
	fresh, resume modelExecution
	source        switchOrigin
	target        switchTarget
}

// switchOrigin is the CLI a session leaves: what it answers about leaving its terminal and coming back. Claude Code,
// Codex and Antigravity are ones; every other agent is refused at admission. plainCLI has the answers two of them share.
type switchOrigin interface {
	// original is the launcher session id runs on, and whether that is known; verifyOwn says why own cannot bring it back.
	original(id string) (string, bool)
	verifyOwn(ctx context.Context, own string) error
	// busy says why a switch waits for a later message, stillOpen why the conversation is still open after the quit.
	busy(ctx context.Context, id string) string
	stillOpen(id string) error
	cwd(id string, a host.Agent) string
	// checkBack and ranWith are what coming back takes: whether its launcher still can, and the mode, effort and model.
	checkBack(ctx context.Context, id, own string) error
	ranWith(id string, prev record.View) (modeNow, backMode, backEffort string, back modelExecution)
	// departure is the id of the stretch the session leaves in the conversation's history.
	departure(c *engineCarry) string
	comeBack(ctx context.Context, c *engineCarry) error
	left(c *engineCarry)
}

// switchTarget is the CLI a switch moves to: its launcher, its model, the earlier session it can resume and the start.
type switchTarget interface {
	checkEffort(effort string) error
	checkLauncher(ctx context.Context, launcher, model string) error
	fresh(ctx context.Context, ps proto.PendingSwitch) (modelswitch.Execution, error)
	// parked says whether earlier session id can be resumed: its directory, its model, and why not ("" when it can).
	parked(ctx context.Context, p *enginePlan, id string) (cwd, model, why string)
	// startLeg starts the new session in the switch's pane (ctx) and returns its id.
	startLeg(ctx context.Context, c *engineCarry, h *recordwire.Handoff, cwd, prompt string) (string, error)
	// unseen follows a start that may have prompt but named no session.
	unseen(c *engineCarry, prompt string)
	// recordedAs is what the record of a session Persona had none of says it started with.
	recordedAs(c *engineCarry) (model, effort, mode string)
	acceptedModel(c *engineCarry, newID string)
}

func (plainCLI) verifyOwn(context.Context, string) error         { return nil }
func (plainCLI) checkBack(context.Context, string, string) error { return nil }
func (plainCLI) ranWith(_ string, prev record.View) (modeNow, _, _ string, _ modelExecution) {
	return prev.AppMode(), "", "", modelExecution{}
}
func (plainCLI) departure(c *engineCarry) string                      { return c.id }
func (plainCLI) left(*engineCarry)                                    {}
func (plainCLI) unseen(*engineCarry, string)                          {}
func (plainCLI) recordedAs(*engineCarry) (model, effort, mode string) { return "", "", "" }
func (plainCLI) acceptedModel(*engineCarry, string)                   {}

// engineOf is the switch engine a live agent runs ("claude", "codex", "agy"), "" for an agent no switch owner answers
// for; an empty agent field is Claude Code, as the apps take it.
func (n *Node) engineOf(a host.Agent) string {
	if _, ok := n.cli(a.Agent).(switchOrigin); ok {
		return firstNonEmpty(a.Agent, "claude")
	}
	return ""
}

// engineOwnLauncher is the launcher session id runs on with engine, as the engine says it (original); one no switch
// owner answers for has its record's.
func (n *Node) engineOwnLauncher(id, engine string) (string, bool) {
	if o, ok := n.cli(engine).(switchOrigin); ok && engine != "" {
		return o.original(id)
	}
	return n.recordedLauncher(id, "codex")
}

// recordedLauncher is the launcher session id's record names (Persona started or resumed it), else engine, not known.
func (n *Node) recordedLauncher(id, engine string) (string, bool) {
	if st, ok := n.state.Get(id); ok && st.Launcher() != "" {
		return st.Launcher(), true
	}
	return engine, false
}

// runtimeTerminal is a CLI whose launchers may start it in a terminal pane although a runtime has them too.
type runtimeTerminal interface {
	runsInTerminal(ctx context.Context, launcher string) bool
}

// launcherEngine is the agent launcher runs, for a pick (launcherModes): one this computer has, not a runtime's
// (except the Antigravity CLI, which runs in a terminal pane when discovered alongside its companion).
func (n *Node) launcherEngine(ctx context.Context, launcher string) (string, error) {
	rid, err := n.launcherRuntime(ctx, launcher)
	if err != nil {
		return "", err
	}
	if t, ok := n.cli(rid).(runtimeTerminal); rid != "" && (!ok || !t.runsInTerminal(ctx, launcher)) {
		return "", refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s belongs to a runtime", launcher), nil)
	}
	return n.launcherModelsAgent(ctx, launcher, ""), nil
}

// launcherRuns refuses launcher when it cannot start engine to on this computer.
func (n *Node) launcherRuns(ctx context.Context, launcher, to string) error {
	agent, err := n.launcherEngine(ctx, launcher)
	if err == nil && agent != to {
		err = refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s runs %s, not %s", launcher, agent, modelswitch.EngineName(to)), nil)
	}
	return err
}

// launcherDefaultModel is the model launcher names for itself, as its list says ("" when it names none).
func (n *Node) launcherDefaultModel(launcher string) string {
	l, ok := n.managed.Launcher(launcher)
	model := l.Model
	if !ok {
		model = mprobe.DefaultDiscovery.ModelOf(launcher)
	}
	if !proto.ValidModelID(model) {
		return ""
	}
	return model
}

// codexCwd is the directory Codex session id runs in: its record's, else the one its rollout's session_meta names.
func (n *Node) codexCwd(id string) string {
	if st, ok := n.state.Get(id); ok && st.Cwd() != "" {
		return st.Cwd()
	}
	if src, ok := n.codexSource(id); ok && src.path != "" {
		return metaOf(src.home, src.path).cwd
	}
	if p := n.codexPath(id); p != "" {
		return metaOf(n.codexHome(), p).cwd
	}
	return ""
}

// planEngineSwitch checks the switch ps of session id to the engine ps.Agent and works out how to carry it out: the
// common ordering only; the source owner answers leaving and coming back, the target owner answering its launcher,
// model and parked session.
func (n *Node) planEngineSwitch(ctx context.Context, id string, ps proto.PendingSwitch) (*enginePlan, error) {
	to := ps.Agent
	target, ok := n.cli(to).(switchTarget)
	if !ok || to == "" {
		return nil, fmt.Errorf("unknown engine %q", to)
	}
	if ps.Model != "" && !proto.ValidModelID(ps.Model) {
		return nil, fmt.Errorf("invalid model %q", ps.Model)
	}
	if err := target.checkEffort(ps.Effort); err != nil {
		return nil, err
	}
	a, hh, ref, err := n.switchSession(ctx, id, true)
	if err != nil {
		return nil, err
	}
	source, from := n.cli(a.Agent).(switchOrigin), n.engineOf(a) // one: switchSession let it through
	p := &enginePlan{a: a, h: hh, ref: ref, from: from, to: to, launcher: ps.Launcher, parkedLeg: -1, source: source, target: target}
	if from == to {
		return nil, modelswitch.EngineUnsupported("it runs " + modelswitch.EngineName(to) + " already")
	}
	own, known := source.original(id)
	if !known {
		return nil, modelswitch.EngineUnsupported("Persona cannot tell which launcher it runs on (it did not start it), so it could not bring it back on it")
	}
	if err := source.verifyOwn(ctx, own); err != nil {
		return nil, modelswitch.EngineUnsupported(err.Error())
	}
	p.own = own
	p.cwd = source.cwd(id, a)
	if !dirExists(p.cwd) {
		return nil, modelswitch.EngineUnsupported("Persona cannot tell which folder its conversation belongs to")
	}
	if err := target.checkLauncher(ctx, ps.Launcher, ps.Model); err != nil {
		return nil, err
	}
	if st, ok := n.state.Get(id); ok {
		p.legs = slices.Clone(st.EngineHistory())
	}
	fresh, err := target.fresh(ctx, ps)
	if err != nil {
		return nil, err
	}
	p.fresh = modelExecution{Execution: fresh}
	p.resume = p.fresh
	for k := len(p.legs) - 1; k >= 0; k-- {
		if p.legs[k].Agent != to {
			continue
		}
		parked, why := p.legs[k].SessionID, ""
		if p.parkedCwd, p.resume.Model, why = target.parked(ctx, p, parked); why != "" {
			n.logf("session %s: its earlier %s session %s is not resumed (%s): a fresh one takes the conversation", id, modelswitch.EngineName(to), parked, why)
		} else {
			p.parked, p.parkedLeg = parked, k
		}
		break
	}
	p.model = firstNonEmpty(p.fresh.Model, ps.Model, n.launcherDefaultModel(ps.Launcher))
	return p, nil
}

// engineBusy says why a switch of session id (on engine from) waits for a later message, "" when it can go now.
func (n *Node) engineBusy(ctx context.Context, id, from string) string {
	if o, ok := n.cli(from).(switchOrigin); ok {
		return o.busy(ctx, id)
	}
	return ""
}

// terminalNow is session id's agent as its host shows it now, and whether it is being started, by itself or a switch.
func (n *Node) terminalNow(ctx context.Context, id string) (a host.Agent, live, starting bool) {
	_ = n.refreshHosts(ctx)
	a, live = n.agent(id)
	return a, live, n.startingNow(id)
}

// applyEngineSwitch carries out session id's pending switch ps to the other engine before the user's message is typed,
// inside send's turn (pane: the agent's; from: the engine it runs). handled false leaves the message to go as always:
// a switch that no longer applies (too old, on that engine already) is dropped, one of a busy agent waits. handled
// true: the switch was carried out and the message went in with it (nil), or the message is refused with nothing
// typed (a draft, photos, a failed switch, which is dropped).
func (n *Node) applyEngineSwitch(ctx context.Context, id, pane, from string, ps proto.PendingSwitch, text string, images []proto.Image,
	opts sendOpts) (bool, error) {
	if ps.Agent == from || time.Since(ps.At) > switchMaxAge {
		n.logf("session %s: switch to %s (launcher %s) picked %s dropped: on it already, or picked too long ago", id, modelswitch.EngineName(ps.Agent),
			ps.Launcher, ps.At.Format(time.RFC3339))
		n.putPendingSwitch(id, nil)
		return false, nil
	}
	if why := n.engineBusy(ctx, id, from); why != "" {
		n.logf("session %s: switch to %s waits (%s); the message goes to %s", id, modelswitch.EngineName(ps.Agent), why, modelswitch.EngineName(from))
		return false, nil
	}
	if len(images) > 0 {
		return true, refusal(proto.CodeSwitchUnsupported, "a switch to the other engine takes the message's text only: send the words first and the photos after "+
			"the switch, or pick the current engine again to send them now", nil)
	}
	if err := n.checkPaneFor(ctx, pane, from, opts); err != nil { // as for any message: nothing done, the switch waits
		return true, err
	}
	defer n.markSwitching(id)()
	pctx, cancel := context.WithTimeout(ctx, switchProbeWait)
	plan, err := n.planEngineSwitch(pctx, id, ps)
	var backErr error // why the agent could not be brought back on its own launcher
	if err == nil {
		backErr = plan.source.checkBack(pctx, id, plan.own)
	}
	cancel()
	var full, delta string
	if err == nil {
		full, err = n.engineHandoff(modelswitch.HandoffSpans(plan.legs, -1, id, from), from, ps.Agent, false)
	}
	if err == nil && plan.parked != "" {
		delta, err = n.engineHandoff(modelswitch.HandoffSpans(plan.legs, plan.parkedLeg, id, from), from, ps.Agent, true)
	}
	if err != nil {
		n.logf("session %s: switch to %s (launcher %s) dropped: %v", id, modelswitch.EngineName(ps.Agent), ps.Launcher, err)
		n.putPendingSwitch(id, nil)
		return true, modelswitch.AsSwitchError(err, modelswitch.EngineUnsupported)
	}
	prev, had := n.state.Get(id)
	modeNow, backMode, backEffort, back := plan.source.ranWith(id, prev)
	mode := secgate.EngineSwitchMode(ps.Agent, modeNow, prev.DispatchReadonly())
	// The last look before the first Ctrl+C: the checks took a while, and a turn may have started, a dialog come up or
	// someone typed at the computer meanwhile.
	if why := n.engineBusy(ctx, id, from); why != "" {
		n.logf("session %s: switch to %s waits (%s); the message goes to %s", id, modelswitch.EngineName(ps.Agent), why, modelswitch.EngineName(from))
		return false, nil
	}
	if err := n.checkPaneFor(ctx, pane, from, sendOpts{}); err != nil {
		return true, err
	}
	row := proto.Session{SessionID: id, Cwd: plan.cwd, Launcher: ps.Launcher, Agent: ps.Agent, Status: proto.StatusIdle, Starting: true,
		StartedByPersona: had, UpdatedAt: time.Now().UTC(), WorkspaceID: plan.a.WorkspaceID, SessionPending: &proto.SessionPending{PendingSwitch: &ps}}
	row.SetEngineHistory(plan.legs)
	if !n.switches().begin(id, row) {
		n.logf("session %s: switch to %s refused: another one is under way", id, modelswitch.EngineName(ps.Agent))
		return true, modelswitch.SwitchUnderWay()
	}
	defer func() {
		if serving := n.switches().end(id); serving != nil && serving != n {
			serving.notifySessions()
		}
		n.notifySessions()
	}()
	// The earlier session the switch resumes is held from before the first Ctrl+C until the switch ends: a message to
	// it and the user's Resume of it wait, so no second writer of its conversation starts (resumeParked). One the user's
	// Resume is starting right now is not resumed here: a fresh session takes the conversation.
	if plan.parked != "" {
		why := "it is being started right now"
		if n.switches().hold(plan.parked) {
			// Looked at again once held: one resumed elsewhere since the plan goes to a fresh session at once.
			if why = n.parkedNow(ctx, plan); why == "" {
				defer n.switches().end(plan.parked)
			} else {
				n.switches().end(plan.parked)
			}
		}
		if why != "" {
			n.logf("session %s: its earlier %s session %s is not resumed (%s): a fresh one takes the conversation", id,
				modelswitch.EngineName(ps.Agent), plan.parked, why)
			plan.parked = ""
		}
	}
	// From the first Ctrl+C on, on its own clock (launcher_switch.go).
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), engineSwitchBudget)
	defer cancel()
	c := &engineCarry{id: id, ps: ps, plan: plan, text: text, full: full, delta: delta, mode: mode, backMode: backMode, backEffort: backEffort,
		back: back, backErr: backErr, prev: prev, had: had}
	newID, err := n.carryOutEngine(wctx, c)
	if err != nil {
		n.putPendingSwitch(id, nil) // dropped: nothing tries it again by itself
		return true, err
	}
	n.engineSwitched(wctx, c, newID)
	n.logf("session %s: the conversation now runs in %s session %s (launcher %s)", id, modelswitch.EngineName(ps.Agent), newID, ps.Launcher)
	return true, nil
}

// engineCarry is one switch to the other engine being carried out: the session and its switch, the plan, the user's
// message and the two handoffs (full: the whole conversation; delta: what the parked session has not seen), the modes
// to start with and to come back with, and the record as it was.
type engineCarry struct {
	id                         string
	ps                         proto.PendingSwitch
	plan                       *enginePlan
	text, full, delta          string
	mode, backMode, backEffort string
	back                       modelExecution
	backErr                    error
	prev                       record.View
	had                        bool
	// legs are the history the new session carries: the plan's, then this session's stretch until the switch began.
	legs []proto.EngineLeg
	// agyConv is the native Antigravity conversation UUID of the outgoing Antigravity pane, captured before quitting
	// so EngineHistory names the durable agy-<uuid> transcript and comeBack can resume it.
	agyConv string
}

// freshStart is what a fresh session of the other engine runs with: the plan's, under the task's own bounds.
func (c *engineCarry) freshStart() modelExecution {
	e := c.plan.fresh
	e.TaskInstructions, e.EnforceReadonly = c.prev.TaskInstructions(), c.prev.DispatchReadonly()
	return e
}

// carryOutEngine quits session id's agent and starts the other engine in the same shell, as c says: the parked
// session resumed when there is one, else (or when that does not come up) a fresh session; after a start that did not
// come up it clears the pane and resumes the agent on its own launcher (not when backErr says it cannot be). It
// returns the session running the conversation now, or the refusal that says how it ended. Only a start that certainly
// never got the message falls back: one that may have it (modelswitch.UnconfirmedStart) ends the switch where it is
// (unconfirmedSwitch), so the message never runs twice.
func (n *Node) carryOutEngine(ctx context.Context, c *engineCarry) (string, error) {
	p := c.plan
	a, h, ref := p.a, p.h, p.ref
	legID := p.source.departure(c)
	c.legs = append(slices.Clone(p.legs), proto.EngineLeg{SessionID: legID, Agent: p.from, Until: time.Now().UTC()})
	n.switches().carrying(c.id, legID)
	n.logf("session %s: switching from %s (launcher %s) to %s (launcher %s, model %q) in %s", c.id, modelswitch.EngineName(p.from), p.own,
		modelswitch.EngineName(p.to), c.ps.Launcher, p.model, a.PaneID)
	if quit, err := n.quitAgent(ctx, c.id, a.PaneID); err != nil || !quit {
		return "", refusal(proto.CodeSwitchNotStopped, fmt.Sprintf("the agent did not quit (%v); it runs on %s as before", err, p.own), nil)
	}
	shells, dir, err := n.shellAfterQuit(ctx, c.id, p.source.stillOpen, a, h, ref)
	if err != nil {
		n.logf("session %s: switch: %v", c.id, err)
		return "", refusal(proto.CodeSwitchFailedStopped, fmt.Sprintf("the agent quit, but its terminal did not come back to a shell prompt: %v", err), nil)
	}
	n.carryTodo(ctx, h, ref, a)
	if p.parked != "" {
		id, err := n.startEngine(ctx, c, &recordwire.Handoff{Text: c.delta, From: p.from, To: p.to, Model: p.model, Resumed: true}, shells, dir)
		if err == nil {
			return id, nil
		}
		if maybeDelivered(err) {
			return n.unconfirmedSwitch(ctx, c, id, "", err)
		}
		n.logf("session %s: its earlier %s session %s did not come up (%v): a fresh one takes the conversation", c.id, modelswitch.EngineName(p.to), p.parked, err)
		if shells, dir, err = n.clearPane(ctx, c.id, n.stillOpen("claude"), a, h, ref); err != nil {
			n.logf("session %s: could not clear the terminal: %v", c.id, err)
			return "", refusal(proto.CodeSwitchFailedStopped, fmt.Sprintf("the earlier %s session did not come up, and the terminal did not come back to a shell prompt: %v",
				modelswitch.EngineName(p.to), err), nil)
		}
	}
	fresh := &recordwire.Handoff{Text: c.full, From: p.from, To: p.to, Model: p.model}
	id, startErr := n.startEngine(ctx, c, fresh, shells, dir)
	if startErr == nil {
		return id, nil
	}
	if maybeDelivered(startErr) {
		return n.unconfirmedSwitch(ctx, c, id, modelswitch.HandoffMessage(fresh.Text, fresh.From, fresh.To, fresh.Model, fresh.Resumed, c.text), startErr)
	}
	n.logf("session %s: %s did not come up on launcher %s: %v", c.id, modelswitch.EngineName(p.to), c.ps.Launcher, startErr)
	err = c.backErr
	if err == nil {
		if shells, dir, err = n.clearPane(ctx, c.id, n.stillOpen("claude"), a, h, ref); err == nil {
			sctx, cancel := switchStartCtx(ctx, a, h, ref, shells, dir, p.cwd)
			err = p.source.comeBack(sctx, c)
			cancel()
		}
	}
	if err != nil {
		n.logf("session %s: could not bring the agent back on launcher %s: %v", c.id, p.own, err)
		return "", refusal(proto.CodeSwitchFailedStopped, fmt.Sprintf("%s did not come up on launcher %s (%v), nor the agent again on %s (%v); it has stopped",
			modelswitch.EngineName(p.to), c.ps.Launcher, startErr, p.own, err), nil)
	}
	n.logf("session %s: back on launcher %s", c.id, p.own)
	return "", refusal(proto.CodeSwitchFailed, fmt.Sprintf("%s did not come up on launcher %s (%v); the agent is back on %s", modelswitch.EngineName(p.to),
		c.ps.Launcher, startErr, p.own), nil)
}

// startEngine starts the other engine in the switch's pane with handoff h and the user's words as its first message:
// the parked session resumed (h.Resumed), else a fresh one. It returns the new session's id ("" for a fresh Codex
// thread that did not show). What it wrote of a session that certainly did not get the message is put back (the parked
// session's record) or loses the history it was given (a fresh one's), so the list does not leave the session the
// switch comes back to out; one that may have it (modelswitch.UnconfirmedStart) keeps what the start wrote. A claude that came up
// behind a dialog of its own has its first message held back (firstPrompt): the handoff waits on its record for the
// next message sent to it (PendingHandoff, send.go), so the words the user sends again do not go without it.
func (n *Node) startEngine(ctx context.Context, c *engineCarry, h *recordwire.Handoff, shells []string, dir string) (string, error) {
	p := c.plan
	prompt := modelswitch.HandoffMessage(h.Text, h.From, h.To, h.Model, h.Resumed, c.text)
	cwd := p.cwd
	if h.Resumed {
		cwd = p.parkedCwd
	}
	// The conversation's history goes on the new record (control.go, codex_start.go).
	sctx, cancel := switchStartCtx(modelswitch.WithEngineHistory(ctx, c.legs), p.a, p.h, p.ref, shells, dir, cwd)
	defer cancel()
	return p.target.startLeg(sctx, c, h, cwd, prompt)
}

// firstPromptHeldBack: session id's start, from began on, did not type its first message (a dialog of claude's own
// had the keyboard, held for it or not, the ultracode command may sit in the box: firstPrompt, start).
func (n *Node) firstPromptHeldBack(id string, began time.Time) bool {
	lost, ok := n.lostFirst.get(id)
	return ok && !lost.at.Before(began) && (lost.why == lostDialog || lost.why == lostDialogHeld || lost.why == lostUltracode)
}

// resumeParked resumes the parked session in the switch's pane (ctx: startEngine's) with resume, its CLI's own. The
// switch holds it meanwhile (applyEngineSwitch, switchShare.hold): messages to it and the user's Resume wait. It is
// looked at again first: a resume of it already under way when the hold began (a message resuming a Codex holds its
// typing lock, resumeCodexSession) is waited out, and one that runs again by now, is open in another claude or is no
// Codex thread to resume any more is not resumed here.
func (n *Node) resumeParked(ctx context.Context, c *engineCarry, resume func() error) error {
	p := c.plan
	// The start's own first prompt takes it again: only waited out here, within the start's time.
	if err := n.waitTyping(ctx, p.parked); err != nil {
		return fmt.Errorf("a message to session %s is still going in: %w", p.parked, err)
	}
	_ = n.refreshHosts(ctx)
	if a, live := n.agent(p.parked); live {
		return fmt.Errorf("session %s runs again (in %s)", p.parked, a.PaneID)
	}
	before, had := n.state.Snapshot(p.parked)
	err := resume()
	if err != nil && !maybeDelivered(err) {
		n.state.UndoEngineSwitch(before, had, nil)
	}
	return err
}

// waitTyping waits, within ctx, for whatever holds session id's typing lock (a message going in, a resume of it) to
// let go of it, and lets go of it at once.
func (n *Node) waitTyping(ctx context.Context, id string) error {
	got := make(chan func(), 1)
	go func() { got <- n.execution().Writes().Take(id) }()
	select {
	case unlock := <-got:
		unlock()
		return nil
	case <-ctx.Done():
		go func() { (<-got)() }() // taken later: let go then
		return ctx.Err()
	}
}

// parkedNow says why the parked session of plan is no longer to be resumed by the switch ("" when it is): it
// runs again, or its target owner's checks no longer pass.
func (n *Node) parkedNow(ctx context.Context, plan *enginePlan) string {
	_ = n.refreshHosts(ctx)
	if _, live := n.agent(plan.parked); live {
		return "it runs again"
	}
	_, _, why := plan.target.parked(ctx, plan, plan.parked)
	return why
}

// unconfirmedSwitch ends a switch whose start in the pane may have the user's message (err, delivered "unknown"):
// nothing more is pressed or typed there (another start would run the message twice, a rollback would leave the
// client offering the words again), and the message is answered as not known to have gone. When the session that
// start was for is known (id), the records say the conversation went on in it, as after a switch carried out: it
// carries the history and is the conversation's row. A fresh Codex thread that did not show (prompt: the message it
// was started with) is looked for a while longer (watchLateCodex): the pane no longer stands for the session switched
// away from, and the thread, once it shows, takes the conversation. The pending switch is dropped by the caller.
func (n *Node) unconfirmedSwitch(ctx context.Context, c *engineCarry, id, prompt string, err error) (string, error) {
	p := c.plan
	n.logf("session %s: %s may have the message but did not show it in time (%v): the switch stops here", c.id, modelswitch.EngineName(p.to), err)
	if id != "" {
		n.engineSwitched(ctx, c, id)
	} else {
		p.target.unseen(c, prompt)
	}
	return "", uncertain(fmt.Errorf("%s started in the terminal with the message, but did not show in time that it took it: look at the terminal "+
		"before sending the message again (%v)", modelswitch.EngineName(p.to), err))
}

// tookUpAgain: session id, which a switch left at left, runs again or has a switch picked for it since: the user took
// it up, and what a late end of that switch writes leaves it as it is.
func (n *Node) tookUpAgain(id string, left time.Time) bool {
	_, live := n.agent(id)
	var picked time.Time
	ps := n.pendingSwitch(id)
	if ps != nil {
		picked = ps.At
	}
	return modelswitch.TookUpAgain(live, picked, ps != nil, left)
}

// lateCodexWait is how long the node keeps looking for the thread of a fresh Codex a switch did not see come up.
var lateCodexWait = 5 * time.Minute

// watchLateCodex keeps looking, in the background for lateCodexWait at most, for the thread of the fresh Codex a switch
// started with prompt in its pane but did not see come up. Meanwhile the pane is no longer bound to the session
// switched away from (its row would show the Codex, and a message to it be typed into it) and no other thread is
// guessed for it (ReleaseForStart). The thread, once it shows, is bound to the pane and takes the conversation
// (engineSwitched); a pane back at its shell (the Codex exited) ends the look.
func (n *Node) watchLateCodex(c *engineCarry, prompt string) {
	p := c.plan
	pane := p.a.PaneID
	began := c.legs[len(c.legs)-1].Until // before the start: its thread began after it
	opening := n.panes.ReleaseForStart(n.paneGrants(), pane, c.id)
	// The switch is dropped (applyEngineSwitch), yet a thread may still come: listed as waiting, a row of its own if need be.
	looked := n.switches().looking(proto.Session{SessionID: c.id, Cwd: p.cwd, Launcher: p.own, Agent: p.from, Status: proto.StatusOffline,
		StartedByPersona: c.had, UpdatedAt: time.Now().UTC(), WorkspaceID: p.a.WorkspaceID, SessionPending: &proto.SessionPending{PendingSwitch: new(c.ps)}}, c.legs[len(c.legs)-1].SessionID)
	n.state.LeaveSwitchPane(c.id, pane)
	n.firstWait.Add(1)
	go func() {
		defer n.firstWait.Done()
		defer func() { n.panes.EndStarting(opening); looked(); n.notifySessions() }()
		ctx, cancel := context.WithTimeout(context.Background(), lateCodexWait)
		defer cancel()
		for ctx.Err() == nil && !n.paneAtShell(ctx, pane) {
			id, err := n.waitCodexThread(ctx, pane, p.cwd, prompt, began)
			if err == nil {
				n.bindPaneSeen(pane, id, time.Now)
				n.logf("session %s: Codex thread %s came up late in %s: it takes the conversation", c.id, id, pane)
				n.engineSwitchedTo(ctx, c, id, !n.tookUpAgain(c.id, began))
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
}

// codexResumeArgv is the host a resume of a Codex thread starts on (ctx's) and the words it runs through launcher
// (resumeCodex adds `resume <id>`): in permission mode mode (plan read-only, bypassPermissions without approvals or
// sandbox) with model execution e, less an effort Codex's config already runs in cwd (codexOwnEffort).
func (n *Node) codexResumeArgv(ctx context.Context, launcher, mode, cwd string, e modelExecution) (host.Launcher, []string, error) {
	launch, err := n.launcherFor(n.startKind(ctx))
	if err != nil {
		return nil, nil, err
	}
	argv, ok := n.codexLauncher(ctx, launcher)
	if !ok {
		return nil, nil, fmt.Errorf("launcher %s does not run Codex", launcher)
	}
	if argv, err = n.codexReadonlyArgs(launcher, argv, mode); err != nil {
		return nil, nil, err
	}
	e = n.codexOwnEffort(ctx, argv, codexPaneEnv(launch), cwd, e)
	if mode == proto.ModeBypass {
		argv = n.codexBypassArgv(launcher, argv)
	}
	return launch, codexExecutionArgs(argv, e), nil
}

// forgetCodexJoin: Persona no longer joins Codex thread id again when its app-server comes back (config.Joined), once
// the conversation has moved on from it to Claude Code (engine_switch.go). The join of the running connection stays
// until that connection ends: the list leaves the thread out meanwhile (parkedRow).
func (n *Node) forgetCodexJoin(id string) {
	r := n.codices
	if r == nil {
		return
	}
	r.mu.Lock()
	_, joined := r.config.Joined[id]
	delete(r.config.Joined, id)
	r.mu.Unlock()
	if joined {
		n.rememberCodex()
	}
}

// engineSwitched writes what a switch carried out leaves: the new session newID carries the conversation's history and
// no switch (a record made for it when it has none), the model picked shown until a reply names one; session id, now
// an earlier stretch of it, has neither history nor switch nor pane, and a Codex one is not joined again on its
// app-server; the pane, when Persona opened it for id, is marked as the new session's terminal.
func (n *Node) engineSwitched(ctx context.Context, c *engineCarry, newID string) {
	n.engineSwitchedTo(ctx, c, newID, true)
}

// engineSwitchedTo is engineSwitched; old false leaves the session switched away from as it is (a late Codex thread
// found after the user took that session up again, watchLateCodex).
func (n *Node) engineSwitchedTo(ctx context.Context, c *engineCarry, newID string, old bool) {
	p := c.plan
	carriedModel, carriedEffort := modelswitch.SwitchTargetModel(p.to, c.ps.Model, p.fresh.Effort)
	recorded := n.state.SettleEngineSwitchTarget(newID, recordwire.SwitchTarget{Legs: c.legs, DispatchReadonly: c.prev.DispatchReadonly(),
		Boundary: c.prev.BoundaryConstraints(), Model: carriedModel, Effort: carriedEffort})
	if !recorded {
		// A session Persona has no record of (a parked Codex thread started elsewhere, a late thread): one now, or the
		// conversation's chain would end at the session switched away from and both be rows.
		cwd := p.cwd
		if newID == p.parked {
			cwd = p.parkedCwd
		}
		model, effort, mode := p.target.recordedAs(c)
		n.state.RecordSwitchStart(newID, recordwire.SwitchStart{Pane: p.a.PaneID, Launcher: c.ps.Launcher, Cwd: cwd, Model: model, Effort: effort, Mode: mode,
			Legs: c.legs, Readonly: c.prev.DispatchReadonly(), Boundary: proto.MergeBoundaryConstraints(n.sessionBoundaryConstraints(newID), c.prev.BoundaryConstraints())})
	}
	if newID != c.id && old {
		n.state.ReleaseEngineSession(c.id, p.a.PaneID)
	}
	if old {
		n.switches().setPending(c.id, nil)
		p.source.left(c)
	}
	p.target.acceptedModel(c, newID)
	n.mu.Lock()
	mark := n.personaTabLocked(n.panes.View(), p.a)
	n.mu.Unlock()
	if mark == c.id {
		if launch, ok := p.h.(host.Launcher); ok {
			n.markPersonaTab(ctx, launch, p.ref, newID)
		}
	}
	n.notifySessions()
}

// codexMessageMayHaveGone says, after a Codex start or resume in a switch's pane did not answer with its thread,
// whether the message may be in that Codex all the same. Not when codex-start never claimed its file, which is
// withdrawn here (renamed away first: codex-start claims it by a rename too, so exactly one of them has it, and a
// shell that runs the typed line later finds nothing), nor when the pane shows only its shell again (codex-start
// failed, or the Codex exited, and no thread of it began with the message). Otherwise (a Codex runs in the pane, or
// what runs there cannot be told) it may: what codex-start printed is not read, since a note of it is followed by the
// Codex with the message.
func (n *Node) codexMessageMayHaveGone(ctx context.Context, pane, file string) bool {
	if os.Rename(file, file+".withdrawn") == nil {
		_ = os.Remove(file + ".withdrawn")
		return false
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if n.paneAtShell(cctx, pane) {
		return false
	}
	// A line saying codex-start could not run the launcher: the shell it fails back to may not be in front yet.
	if sc, err := n.readPane(cctx, pane, "visible", 30); err == nil && strings.Contains(sc, codexStartError) {
		for deadline := time.Now().Add(codexFailWait); time.Now().Before(deadline); {
			time.Sleep(200 * time.Millisecond)
			if n.paneAtShell(cctx, pane) {
				return false
			}
		}
	}
	return true
}

// codexFailWait is how long a pane showing codex-start's failure has for its shell to come back in front.
const codexFailWait = 3 * time.Second

// paneAtShell: only shells run in front of pane, as its host says (false when it cannot say).
func (n *Node) paneAtShell(ctx context.Context, pane string) bool {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return false
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return false
	}
	return onlyShells(ctx, f, ref)
}

// onlyShells: only shells run in front of ref, as its host f says (false when it cannot say).
func onlyShells(ctx context.Context, f host.ForegroundNamer, ref host.PaneRef) bool {
	names, err := f.PaneForeground(ctx, ref)
	return err == nil && len(names) > 0 && allShells(names)
}

// carryTodo hands the to-do the agent in pane ref works on to whatever starts there next, best effort: the pane's
// persona_todo_ref written as its persona_from, as a dispatcher marks a child Agent (docs/assistant/todos.md
// "Following spawned Agents"), so the new session joins the same to-do.
func (n *Node) carryTodo(ctx context.Context, h host.Host, ref host.PaneRef, a host.Agent) {
	todo := a.Tokens["persona_todo_ref"]
	if todo == "" {
		return
	}
	if r, ok := h.(host.MetadataReporter); ok {
		if err := r.ReportMetadata(ctx, ref, "persona", map[string]*string{"persona_from": &todo}); err != nil {
			n.logf("pane %s: could not hand its to-do on: %v", a.PaneID, err)
		}
	}
}

// codexHolds: a Codex CLI process (not an app-server, which keeps a thread it has loaded) has the rollout at path
// open. Processes that cannot be read count as not holding it: the agent has left its pane, and nothing of the other
// engine writes the rollout.
func (n *Node) codexHolds(path string) bool {
	if path == "" || n.codices == nil {
		return false
	}
	open, _ := n.codexOpenNow(path, true)
	return open
}

// cdThen keeps the root-owned PowerShell/OS shell quoting.
func cdThen(dir, cmd string, shells ...string) string {
	if powerShellPane(shells...) {
		return "Set-Location -LiteralPath " + powerShellQuote(dir) + "; " + cmd
	}
	sep := " && "
	for _, sh := range shells {
		switch strings.TrimPrefix(filepath.Base(sh), "-") {
		case "nu", "elvish":
			sep = "; "
		}
	}
	return "cd " + shellQuote(dir) + sep + cmd
}

// stillOpen is engine's own answer to what keeps a conversation open once its agent quit.
func (n *Node) stillOpen(engine string) func(id string) error {
	if o, ok := n.cli(engine).(switchOrigin); ok {
		return o.stillOpen
	}
	return n.stillOpen("claude")
}

// Claude Code as the origin and the target of a switch.

func (c claudeCLI) original(id string) (string, bool)          { return c.n.ownLauncher(id) }
func (c claudeCLI) busy(ctx context.Context, id string) string { return c.n.switchBusy(ctx, id) }
func (c claudeCLI) cwd(id string, a host.Agent) string         { return c.n.switchCwd(id, a) }

func (c claudeCLI) stillOpen(id string) error {
	if c.n.openElsewhereRefusal(id) != nil {
		return errors.New("a claude still has the conversation open")
	}
	return nil
}

func (c claudeCLI) checkBack(ctx context.Context, id, own string) error {
	_, _, err := c.n.checkSwitchLauncher(ctx, id, own, "")
	return err
}

func (c claudeCLI) ranWith(id string, prev record.View) (modeNow, backMode, backEffort string, back modelExecution) {
	r := c.n.resumeWith(id, sendOpts{})
	return r.mode, r.mode, r.effort, c.n.ranExecution(id, prev.LaunchRestore())
}

// comeBack brings the agent back as a launcher switch does (#5035): the model it last switched to, its modes, and the
// record put back as it was.
func (c claudeCLI) comeBack(ctx context.Context, cc *engineCarry) error {
	p, restore := cc.plan, cc.prev.LaunchRestore()
	c.n.state.UndoLaunchSwitch(cc.id, restore, cc.had, p.own)
	_, err := c.n.start(ctx, p.cwd, p.own, "", cc.id, p.a.WorkspaceID, cc.backMode, cc.backEffort, "", "", "claude", cc.back)
	c.n.state.UndoLaunchSwitch(cc.id, restore, cc.had, p.own) // the start wrote a new record, whether it came up or not
	return err
}

func (claudeCLI) checkEffort(effort string) error {
	return modelswitch.ValidEngineEffort("claude", effort)
}

func (c claudeCLI) checkLauncher(ctx context.Context, launcher, model string) error {
	if err := c.n.launcherRuns(ctx, launcher, "claude"); err != nil {
		return err
	}
	if err := c.n.codexFunctionLauncher(ctx, launcher, true); err != nil {
		return refusal(proto.CodeSwitchOtherAgent, err.Error(), nil)
	}
	return c.n.launcherTakes(ctx, launcher, model)
}

func (claudeCLI) fresh(_ context.Context, ps proto.PendingSwitch) (modelswitch.Execution, error) {
	return modelswitch.Execution{Model: ps.Model}, nil
}

// parked: a Claude Code session needs its transcript, its project's folder, nothing having it open, and a launcher
// whose config directory holds its newest copy (checkSwitchConfigDir); without a model picked, one the launcher runs by
// default that can be seen, unless the session ran on that launcher (--resume brings back the model it ran last, #2487).
func (c claudeCLI) parked(ctx context.Context, p *enginePlan, id string) (cwd, model, why string) {
	n := c.n
	if !nodeclient.ValidSessionID(id) {
		return "", "", "not a Claude Code session"
	}
	if n.transcriptPath(id) == "" {
		return "", "", "its transcript is gone"
	}
	if _, live := n.agent(id); live {
		return "", "", "it runs"
	}
	if r := n.openElsewhereRefusal(id); r != nil {
		return "", "", r.Error()
	}
	if cwd, why = modelswitch.ParkedFolder(n.switchCwd(id, host.Agent{})); why != "" {
		return "", "", why
	}
	dir, known := n.launcherClaudeDir(ctx, p.launcher)
	if err := n.checkSwitchConfigDir(id, p.launcher, dir, known); err != nil {
		return "", "", err.Error()
	}
	if p.fresh.Model != "" {
		return cwd, p.fresh.Model, ""
	}
	model, ok := n.switchModel(p.launcher, cwd, dir, known)
	if st, _ := n.state.Get(id); !ok && st.Launcher() != p.launcher {
		return "", "", "the model launcher " + p.launcher + " runs by default cannot be seen"
	}
	return cwd, model, ""
}

func (c claudeCLI) startLeg(ctx context.Context, cc *engineCarry, h *recordwire.Handoff, cwd, prompt string) (string, error) {
	n, p, began, id := c.n, cc.plan, time.Now(), cc.plan.parked
	if h.Resumed {
		if err := n.resumeParked(ctx, cc, func() error { return c.resumeLeg(ctx, cc, cwd, prompt) }); err != nil {
			return id, err
		}
	} else {
		id = newUUID()
		_, err := n.start(ctx, cwd, cc.ps.Launcher, prompt, "", p.a.WorkspaceID, cc.mode, cc.ps.Effort, "", id, "claude", cc.freshStart())
		if err != nil && !maybeDelivered(err) {
			n.state.TransferEngineHistory(id, nil)
		}
		if err != nil {
			return id, err
		}
	}
	if n.firstPromptHeldBack(id, began) {
		n.logf("session %s: its first message was held back by a dialog: the handoff waits for the next message", id)
		held := *h
		held.At = began.UTC()
		n.state.HoldHandoff(id, held)
	}
	return id, nil
}

// resumeLeg resumes the parked session, unless another claude has it open by now.
func (c claudeCLI) resumeLeg(ctx context.Context, cc *engineCarry, cwd, prompt string) error {
	p, resume := cc.plan, cc.plan.resume
	if err := c.n.openElsewhereRefusal(p.parked); err != nil {
		return err
	}
	resume.EnforceReadonly = cc.prev.DispatchReadonly()
	s, err := c.n.start(ctx, cwd, cc.ps.Launcher, prompt, p.parked, p.a.WorkspaceID, cc.mode, cc.ps.Effort, "", "", "claude", resume)
	if err == nil && s.PaneID != p.a.PaneID {
		// it came up somewhere else meanwhile: start found it running and typed nothing
		return fmt.Errorf("session %s runs in %s", p.parked, s.PaneID)
	}
	return err
}

func (c claudeCLI) acceptedModel(cc *engineCarry, newID string) { c.n.noteSwitchedModel(newID, cc.ps) }

// Codex as the origin and the target of a switch.

func (c codexCLI) original(id string) (string, bool)  { return c.n.recordedLauncher(id, "codex") }
func (c codexCLI) cwd(id string, _ host.Agent) string { return c.n.codexCwd(id) }
func (c codexCLI) left(cc *engineCarry)               { c.n.forgetCodexJoin(cc.id) }

func (c codexCLI) verifyOwn(ctx context.Context, own string) error {
	if _, ok := c.n.codexLauncher(ctx, own); !ok {
		return fmt.Errorf("its launcher %s no longer runs Codex, so it could not be brought back on it", own)
	}
	return nil
}

func (c codexCLI) busy(ctx context.Context, id string) string {
	a, live, starting := c.n.terminalNow(ctx, id)
	if !live {
		return ""
	}
	_, t, err := c.n.codexOwner(id)
	return modelswitch.CodexBusy(a.AgentStatus, c.n.codexTurnOverIn(id, time.Now(), nil), err == nil && t.turn != "", starting)
}

func (c codexCLI) stillOpen(id string) error {
	if c.n.codexHolds(c.n.codexPath(id)) {
		return errors.New("a Codex still has the thread open")
	}
	return nil
}

// comeBack resumes the thread through its own launcher with its record's model, effort and mode.
func (c codexCLI) comeBack(ctx context.Context, cc *engineCarry) error {
	p, prev := cc.plan, cc.prev
	launch, argv, err := c.n.codexResumeArgv(ctx, p.own, prev.AppMode(), p.cwd, modelExecution{Model: prev.Model(), Effort: prev.ModelEffort()})
	if err != nil {
		return err
	}
	return c.n.resumeCodex(ctx, launch, cc.id, codexResume{cwd: p.cwd, launcher: p.own, mode: prev.AppMode()},
		codexTaskArgs(argv, codexKeptTaskInstructions(prev)), "", p.a.WorkspaceID, "")
}

func (codexCLI) checkEffort(effort string) error {
	return modelswitch.ValidEngineEffort("codex", effort)
}

func (c codexCLI) checkLauncher(ctx context.Context, launcher, model string) error {
	if err := c.n.launcherRuns(ctx, launcher, "codex"); err != nil {
		return err
	}
	if _, ok := c.n.codexLauncher(ctx, launcher); !ok {
		if err := c.n.codexFunctionLauncher(ctx, launcher, true); err != nil {
			return modelswitch.EngineUnsupported(err.Error())
		}
		return refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s does not run Codex", launcher), nil)
	}
	return c.n.launcherTakes(ctx, launcher, model)
}

func (codexCLI) fresh(_ context.Context, ps proto.PendingSwitch) (modelswitch.Execution, error) {
	return modelswitch.Execution{Model: ps.Model, Effort: modelswitch.PickedEffort(ps.Effort)}, nil
}

// parked: nothing may have a Codex thread open (codexResumableIn), and the launcher must run Codex in the home the
// thread is in (codexResumeLauncher).
func (c codexCLI) parked(ctx context.Context, p *enginePlan, id string) (cwd, model, why string) {
	at, resumed := codexResumes.Load(id)
	switch {
	case !c.n.codexResumableIn(ctx, id, nil):
		why = "something has it open, or it is not a terminal Codex thread"
	case c.n.codexResumeLauncher(ctx, p.launcher) != p.launcher:
		why = "launcher " + p.launcher + " runs Codex in another home"
	case resumed && time.Since(at.(time.Time)) < codexResumeHold:
		why = "a resume of it may still be coming up"
	default:
		cwd, why = modelswitch.ParkedFolder(c.n.codexCwd(id))
	}
	return cwd, p.fresh.Model, why
}

func (c codexCLI) startLeg(ctx context.Context, cc *engineCarry, h *recordwire.Handoff, cwd, prompt string) (string, error) {
	if h.Resumed {
		return cc.plan.parked, c.n.resumeParked(ctx, cc, func() error { return c.resumeLeg(ctx, cc, prompt) })
	}
	s, err := c.n.start(ctx, cwd, cc.ps.Launcher, prompt, "", cc.plan.a.WorkspaceID, cc.mode, "", "", "", "codex", cc.freshStart())
	if err != nil {
		return "", err
	}
	return s.SessionID, nil
}

// resumeLeg resumes the parked Codex thread through the launcher picked, looked at again first, with prompt as its
// message: `<launcher words> resume <id> -- <prompt>` through codex-start, in the thread's directory, with the mode,
// model and effort of the switch. Its record then names that launcher and the history.
func (c codexCLI) resumeLeg(ctx context.Context, cc *engineCarry, prompt string) error {
	n, p, ps, id := c.n, cc.plan, cc.ps, cc.plan.parked
	if _, _, why := c.parked(ctx, p, id); why != "" {
		return fmt.Errorf("Codex thread %s is not resumed: %s", id, why)
	}
	if path := n.codexPath(id); path != "" && n.codices != nil && n.codexHeldNow(path) {
		return errors.New("a Codex has the thread open")
	}
	launch, argv, err := n.codexResumeArgv(ctx, ps.Launcher, cc.mode, p.parkedCwd, p.resume)
	if err != nil {
		return err
	}
	prev, had := n.state.Get(id)
	argv = codexTaskArgs(argv, codexKeptTaskInstructions(prev))
	if had {
		n.state.TransferEngineHistory(id, cc.legs) // before it shows in the pane: one row for the conversation from then on
	}
	err = n.resumeCodex(ctx, launch, id, codexResume{cwd: p.parkedCwd, launcher: ps.Launcher, mode: cc.mode}, argv, prompt, p.a.WorkspaceID, "")
	if err != nil {
		if maybeDelivered(err) {
			codexResumes.Store(id, time.Now()) // it may still come up in the pane: no second writer of the thread
		}
		return err
	}
	codexResumes.Delete(id)
	n.state.RecordSwitchStart(id, recordwire.SwitchStart{Pane: p.a.PaneID, Launcher: ps.Launcher, Cwd: p.parkedCwd, Model: p.resume.Model, Effort: p.resume.Effort,
		Mode: cc.mode, Legs: cc.legs, Readonly: cc.prev.DispatchReadonly() || prev.DispatchReadonly(), StartedAt: prev.StartedAt(),
		Instructions: prev.TaskInstructions(), InstructionChannel: prev.TaskInstructionChannel()})
	return nil
}

func (c codexCLI) unseen(cc *engineCarry, prompt string) { c.n.watchLateCodex(cc, prompt) }

func (codexCLI) recordedAs(cc *engineCarry) (model, effort, mode string) {
	return cc.ps.Model, cc.plan.fresh.Effort, cc.mode
}

// Antigravity as the origin and the target of a switch.

func (agyCLI) rowsNamedByPane() {}

func (c agyCLI) original(id string) (string, bool) { return c.n.recordedLauncher(id, agyAgent) }

func (c agyCLI) cwd(id string, a host.Agent) string {
	st, _ := c.n.state.Get(id)
	return firstNonEmpty(st.Cwd(), a.Cwd)
}

func (c agyCLI) runsInTerminal(ctx context.Context, launcher string) bool {
	return agy.TerminalLauncher(c.n.agentKindOf(launcher, ""), launcher, func() ([]proto.Launcher, error) { return c.n.launchers(ctx) })
}

func (c agyCLI) verifyOwn(ctx context.Context, own string) error {
	if !c.runsInTerminal(ctx, own) {
		return fmt.Errorf("its launcher %s no longer runs Antigravity in a terminal, so it could not be brought back on it", own)
	}
	return nil
}

func (c agyCLI) busy(ctx context.Context, id string) string {
	a, live, starting := c.n.terminalNow(ctx, id)
	if !live {
		return ""
	}
	return modelswitch.AgyBusy(a.AgentStatus, c.n.workSent.recent(a.PaneID, time.Now()), starting)
}

func (c agyCLI) stillOpen(id string) error {
	if conv := c.n.agyHandoffConversation(id); conv != "" && agyPresenceHeld(c.n.agyRootFor(conv), conv) {
		return errors.New("an Antigravity process still has the conversation open")
	}
	return nil
}

func (c agyCLI) departure(cc *engineCarry) string {
	if cc.agyConv = c.n.agyConversation(cc.id, cc.plan.a.PaneID); cc.agyConv == "" {
		return cc.id
	}
	return agyAgent + "-" + cc.agyConv
}

func (c agyCLI) comeBack(ctx context.Context, cc *engineCarry) error {
	p, prev := cc.plan, cc.prev
	launch, err := c.n.launcherFor(c.n.startKind(ctx))
	if err != nil {
		return err
	}
	_, err = c.n.startWorkAgentWithResume(ctx, launch, p.cwd, p.own, agyAgent, prev.Model(), prev.ModelEffort(), prev.AppMode(), "", p.a.WorkspaceID, "", cc.agyConv)
	c.n.state.UndoLaunchSwitch(cc.id, prev.LaunchRestore(), cc.had, p.own)
	return err
}

func (c agyCLI) left(cc *engineCarry) {
	legID := agyAgent + "-" + cc.agyConv
	if _, exists := c.n.state.Get(legID); cc.agyConv != "" && !exists {
		p, prev := cc.plan, cc.prev
		c.n.state.RememberAgySwitchLeg(legID, recordwire.SwitchLeg{Launcher: p.own, Cwd: p.cwd, Model: prev.Model(), Effort: prev.ModelEffort(), Mode: prev.AppMode(),
			Readonly: prev.DispatchReadonly(), Boundary: prev.BoundaryConstraints(), StartedAt: prev.StartedAt()})
	}
}

func (agyCLI) checkEffort(effort string) error {
	return modelswitch.ValidEngineEffort(agyAgent, effort)
}

func (c agyCLI) checkLauncher(ctx context.Context, launcher, _ string) error {
	if err := c.n.launcherRuns(ctx, launcher, agyAgent); err != nil {
		return err
	}
	if isDesktopLauncher(launcher) {
		return refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s does not run Antigravity in a terminal", launcher), nil)
	}
	return nil // fresh checks the model
}

func (c agyCLI) fresh(ctx context.Context, ps proto.PendingSwitch) (modelswitch.Execution, error) {
	effort := modelswitch.PickedEffort(ps.Effort)
	model, err := c.n.agyPaneStartModel(ctx, ps.Launcher, ps.Model, effort)
	if err != nil {
		return modelswitch.Execution{}, refusal(proto.CodeSwitchModelLocked, fmt.Sprintf("launcher %s would not run model %s: %v", ps.Launcher, ps.Model, err), nil)
	}
	return modelswitch.Execution{Model: model, Effort: effort}, nil
}

// parked: an Antigravity conversation (agy-<uuid>) needs its files, and no process or other pane having it open.
func (c agyCLI) parked(_ context.Context, p *enginePlan, id string) (cwd, model, why string) {
	conv, ok := modelswitch.AgySessionConversation(id)
	if c.n.launcherRemoteAgent(p.launcher) {
		return "", p.fresh.Model, "the launcher runs Antigravity on remote agents"
	} else if !ok {
		return "", p.fresh.Model, "not an Antigravity conversation"
	}
	dir := c.n.agyRootFor(conv)
	root, err := agyBrain(dir, conv)
	if err != nil {
		return "", p.fresh.Model, "its Antigravity conversation is gone"
	}
	root.Close()
	if c.n.panes.View().AgyClaimedElsewhere("", conv) || agyPresenceHeld(dir, conv) {
		return "", p.fresh.Model, "an Antigravity process has it open"
	}
	st, _ := c.n.state.Get(id)
	cwd, why = modelswitch.ParkedFolder(st.Cwd(), p.cwd)
	return cwd, p.fresh.Model, why
}

func (c agyCLI) startLeg(ctx context.Context, cc *engineCarry, h *recordwire.Handoff, cwd, prompt string) (string, error) {
	launch, err := c.n.launcherFor(c.n.startKind(ctx))
	if err != nil {
		return "", err
	}
	conv, exec := "", cc.plan.fresh
	if h.Resumed {
		conv, exec = modelswitch.AgyResumeConversation(cc.plan.parked), cc.plan.resume
	}
	s, err := c.n.startWorkAgentWithResume(ctx, launch, cwd, cc.ps.Launcher, agyAgent, exec.Model, exec.Effort, cc.mode, prompt, cc.plan.a.WorkspaceID, "", conv)
	if err != nil {
		return "", err
	}
	return s.SessionID, nil
}
