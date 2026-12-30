package assistant

import (
	"cmp"
	"context"
	"errors"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/keyqueue"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SettingsHost answers for what a change of settings needs beyond the process: the records of its conversation, the
// table of processes and the session list. A method that takes the process answers for the connection it is on.
type SettingsHost interface {
	// WantedModes is the mode and effort recorded for the conversation, the effort auto when that was picked. With a
	// nil p it is what the connection the edit came in on has.
	WantedModes(id string, p *Process) (mode, effort string)
	// CheckGuest says whether a guest talks to p, and refuses one any mode but the default.
	CheckGuest(p *Process, mode string) (guest bool, err error)
	// KeepConfirmed records what p confirmed. It records nothing and answers false once another process has the
	// conversation.
	KeepConfirmed(p *Process, mode, effort string, explicit bool) bool
	// KeepModes records a choice for the next process of the conversation.
	KeepModes(id, mode, effort string, explicit bool)
	PreservePlanThen(id, before, mode string)
	SetAutoDegraded(id string, degraded bool)
	// ApplyCodexPick checks a choice against the conversation's record and has its Codex process take it.
	ApplyCodexPick(ctx context.Context, id, mode, effort string) error
	// StopIdle ends p if it is idle and still has the conversation. replaced: it has it no more. inLife: the caller
	// holds the conversation's life; else a life someone holds leaves p running.
	StopIdle(id string, p *Process, inLife bool) (stopped, replaced bool)
	EffortFingerprint(p *Process, launcher string, model modelswitch.Execution) string
	// NotifySettings tells the session list of p's connection, for a nil p of the one the edit came in on.
	NotifySettings(p *Process)
}

// EditGate is what else than its process has a say in when a conversation's settings change.
type EditGate interface {
	// BarsCodexMode: the conversation's record or its write boundary keeps the mode asked for from it.
	BarsCodexMode(ctx context.Context, execution modelswitch.Execution) bool
	// EditBlocked: the conversation works, waits for a person, or has another process by now.
	EditBlocked(id string) bool
	// RetryEdit looks at the edit again once the conversation settles.
	RetryEdit()
}

// controlUnconfirmedError keeps a request that may or may not have been taken apart from Claude's refusal, with the
// coded error for the caller. A failed first launch can still use its start retries.
type controlUnconfirmedError struct {
	error
	cause error
}

func (e *controlUnconfirmedError) Unwrap() []error { return []error{e.error, e.cause} }

// ControlUnconfirmed: err is of a setting its process did not answer for, not of one it refused.
func ControlUnconfirmed(err error) bool {
	var unconfirmed *controlUnconfirmedError
	return errors.As(err, &unconfirmed)
}

// SyncSettings has a new or resumed process take its conversation's settings before its next message. An app-server
// gets them with each turn instead (codexPolicy).
func (p *Process) SyncSettings(ctx context.Context, h SettingsHost) error {
	if p.cx != nil {
		return nil
	}
	defer p.HoldSettings()()
	mode, effort := h.WantedModes(p.id, p)
	guest, err := h.CheckGuest(p, "")
	if err != nil {
		return err
	}
	if guest {
		mode = ""
		if now, _ := p.Acknowledged(); now != "" && now != proto.ModeDefault {
			mode = proto.ModeDefault
		}
	}
	return p.changeSettings(ctx, h, mode, p.effortToAsk(effort), false)
}

// effortToAsk is the effort p's turns name if they name one, else the recorded one.
func (p *Process) effortToAsk(recorded string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.model.UseEffort {
		return recorded
	}
	if p.model.Effort == "" && p.effort != "" && p.effort != modelpool.EffortAuto && (p.model.Exec == nil || p.model.Exec.Spec.Effort == "") {
		// A running Claude keeps the effortLevel it was given until that is cleared (null). A model whose name carries
		// the effort (Exec.Spec.Effort) needs no such request.
		return modelpool.EffortAuto
	}
	return p.model.Effort
}

// changeSettings has p take the mode, then the effort, and records each only once p confirmed it. A field only a new
// process can take is left out. The settings lock is held.
func (p *Process) changeSettings(ctx context.Context, h SettingsHost, mode, effort string, explicit bool) error {
	if mode != "" {
		if _, err := h.CheckGuest(p, mode); err != nil {
			return err
		}
	}
	if before, restart := p.modeFor(mode); mode != "" && !restart {
		var err error
		if mode != before {
			err = p.Control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": mode})
		}
		if err != nil {
			// The start may have recorded both already: the effort that was never asked for goes back too.
			p.modeConfirmed(h, before, false)
			if effort != "" {
				_, had := p.Acknowledged()
				p.effortConfirmed(h, had)
			}
			return p.settingFailed("mode", err)
		}
		if !p.modeConfirmed(h, mode, explicit) {
			return p.settingFailed("mode", io.EOF)
		}
	}
	if before, restart := p.effortFor(effort); effort != "" && !restart {
		var err error
		if effort != before {
			var level any = effort
			if effort == modelpool.EffortAuto {
				level = nil
			}
			err = p.Control(ctx, map[string]any{"subtype": "apply_flag_settings", "settings": map[string]any{"effortLevel": level}})
		}
		if err != nil {
			p.effortConfirmed(h, before)
			return p.settingFailed("effort", err)
		}
		if !p.effortConfirmed(h, effort) {
			return p.settingFailed("effort", io.EOF)
		}
	}
	return nil
}

// modeFor is the confirmed mode, and whether only a new process can take want instead.
func (p *Process) modeFor(want string) (have string, restart bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mode, p.needsRestartForLocked(want)
}

func (p *Process) effortFor(want string) (have string, restart bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.effort, p.effortNeedsRestartLocked(want)
}

// modeConfirmed notes the mode p runs with. false: p's conversation went to another process, whose settings stand.
func (p *Process) modeConfirmed(h SettingsHost, mode string, explicit bool) bool {
	mode = cmp.Or(mode, proto.ModeDefault)
	p.mu.Lock()
	p.mode = mode
	p.mu.Unlock()
	return h.KeepConfirmed(p, mode, "", explicit)
}

func (p *Process) effortConfirmed(h SettingsHost, effort string) bool {
	effort = cmp.Or(effort, modelpool.EffortAuto)
	p.asksEffort(h, effort, true)
	return h.KeepConfirmed(p, "", effort, false)
}

// asksEffort notes effort as what p's turns run on, and with acknowledged as what the agent confirmed.
func (p *Process) asksEffort(h SettingsHost, effort string, acknowledged bool) {
	p.mu.Lock()
	if acknowledged {
		p.effort = effort
	}
	next := p.model
	next.Effort = effort
	if modelswitch.SameTurn(p.model, next) {
		p.mu.Unlock()
		return
	}
	p.model.Effort = effort
	stale := p.fingerprint != "" && p.start.Launcher != ""
	p.mu.Unlock()
	if !stale {
		return
	}
	fingerprint := h.EffortFingerprint(p, p.start.Launcher, next)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.model.Effort == effort { // unless it changed again
		p.fingerprint = fingerprint
	}
}

// settingFailed is the answer for a setting p did not take. A refusal goes to the caller as it is. A request without
// an answer might still apply later: p is ended, so that no late answer leaves the conversation running with a
// setting the caller was told had failed.
func (p *Process) settingFailed(field string, err error) error {
	var refused *rpc.Error
	if errors.As(err, &refused) {
		return err
	}
	var timeout *ControlTimeoutError
	if errors.As(err, &timeout) {
		stage, wait := timeout.Waited()
		p.log("assistant %s: control_timeout stage=%s wait_ms=%d", shortID(p.id), stage, wait.Milliseconds())
	}
	p.StoppedBecause(err.Error())
	p.log("assistant %s: control request %s failed after startup elapsed_ms=%d: %v; stopping process from node", shortID(p.id), field, time.Since(p.start.Born).Milliseconds(), err)
	p.Stop()
	message := i18n.T(i18n.Default, "node-assistant-start.stopped_by_node", i18n.Args{"reason": err.Error()})
	return &controlUnconfirmedError{error: Refusal("assistant_control_failed", message, ""), cause: err}
}

// admitsCodexEdit is the part of a Codex edit's checks that changes nothing, so it can run while the turn or a
// question is still open. PickCodex may write the live thread's settings and comes after them.
func (p *Process) admitsCodexEdit(ctx context.Context, gate EditGate, mode, effort string) error {
	execution := p.Runs()
	if err := p.cx.CheckModelEffort(execution.Model, effort); err != nil {
		return err
	}
	if mode != "" && (p.start.Guest || p.from == modelswitch.OriginInbox || gate.BarsCodexMode(ctx, execution)) {
		return CodexPermissionUnavailable(ctx)
	}
	return nil
}

// PickCodex has the live Codex process take a mode and effort, checked against the model it runs on. barred: the
// conversation may not have the mode.
func (p *Process) PickCodex(ctx context.Context, mode, effort string, barred func(modelswitch.Execution) bool) error {
	execution := p.Runs()
	if mode != "" && (p.start.Guest || p.start.Visitor || p.from == modelswitch.OriginInbox || execution.IsRouter() || barred(execution)) {
		return CodexPermissionUnavailable(ctx)
	}
	if err := p.cx.CheckModelEffort(execution.Model, effort); err != nil {
		return err
	}
	if mode == proto.ModeBypass || mode == proto.ModeDefault || mode == "" && effort != "" {
		return p.cx.SetAssistantPermission(ctx, mode, effort, execution.Model)
	}
	return nil
}

// SettingsEdit is a change of one conversation's mode or effort, on the process that had it when the change came.
// Another process that takes the conversation meanwhile gets nothing of it.
type SettingsEdit struct {
	id, mode, effort string
	p                *Process // nil: the conversation has none
	codex            bool     // Codex answers in the conversation
}

// NewSettingsEdit is the edit of conversation id, which agent answers and whose process is p, nil for none. An empty
// mode or effort stays.
func NewSettingsEdit(id string, p *Process, mode, effort, agent string) SettingsEdit {
	return SettingsEdit{id: id, mode: mode, effort: effort, p: p, codex: agent == "codex"}
}

// TakesSettings: p runs and takes a mode or effort by request, not only with its next turn. A nil p does not.
func (p *Process) TakesSettings() bool {
	return p != nil && p.start.Agent == "claude" && p.Alive()
}

// AtOnce makes the change for a caller that does not wait for the turn: a live Claude takes what it can, and what
// needs a new process is recorded for the next idle message.
func (e SettingsEdit) AtOnce(ctx context.Context, h SettingsHost) error {
	if e.codex {
		if e.p != nil && e.p.start.Agent == "codex" {
			defer e.p.HoldSettings()()
		}
		if err := h.ApplyCodexPick(ctx, e.id, e.mode, e.effort); err != nil {
			return err
		}
	}
	before := ""
	if !e.p.TakesSettings() {
		if e.mode == proto.ModePlan {
			before, _ = h.WantedModes(e.id, nil)
		}
		e.keep(h, before)
		h.NotifySettings(nil)
		return nil
	}
	defer e.p.HoldSettings()()
	if e.mode == proto.ModePlan {
		before, _ = h.WantedModes(e.id, nil)
	}
	mode := e.mode
	if e.p.NeedsRestartFor(mode) {
		// Recorded under the settings lock, as a confirmed change is: an older answer cannot overwrite it.
		h.PreservePlanThen(e.id, before, mode)
		h.KeepModes(e.id, mode, "", true)
		interactive := e.p.Interactive()
		if stopped, replaced := h.StopIdle(e.id, e.p, false); stopped || replaced || interactive {
			h.KeepModes(e.id, "", e.effort, false)
			h.NotifySettings(nil)
			return nil
		}
		mode = "" // the active turn keeps its mode; the next idle message starts a process in the new one
	} else if e.p.EffortNeedsRestart(e.effort) {
		h.PreservePlanThen(e.id, before, mode)
		h.KeepModes(e.id, mode, e.effort, true)
		h.StopIdle(e.id, e.p, false) // an active one restarts at the next idle message
		h.NotifySettings(nil)
		return nil
	}
	h.PreservePlanThen(e.id, before, mode)
	defer h.NotifySettings(e.p)
	return e.p.changeSettings(ctx, h, mode, e.effort, true)
}

// AtBoundary makes the change between turns, and answers when it applies: now, resume (with the next process) or
// queued, with nothing changed, while a start, a recovery or anything gate knows of has the conversation. A mode that
// cannot take effect yet must not be recorded: a pending approval reads the record.
func (e SettingsEdit) AtBoundary(ctx context.Context, h SettingsHost, life *keyqueue.Queue, gate EditGate) (kind string, err error) {
	if e.p != nil {
		if err := CheckFixedAssistantEffort(e.p.start.FixedEffort, e.effort); err != nil {
			return "", err
		}
		defer e.p.HoldSettings()()
		if e.codex && e.p.cx != nil {
			if err := e.p.admitsCodexEdit(ctx, gate, e.mode, e.effort); err != nil {
				return "", err
			}
		}
	}
	unlock, ok := life.TryTake(e.id)
	if ok {
		defer unlock()
	}
	if !ok || gate.EditBlocked(e.id) {
		gate.RetryEdit()
		return "queued", nil
	}
	if e.codex {
		if err := h.ApplyCodexPick(ctx, e.id, e.mode, e.effort); err != nil {
			return "", err
		}
	}
	before, _ := h.WantedModes(e.id, nil)
	if e.p.TakesSettings() {
		if !e.p.EditNeedsRestart(e.mode, e.effort) {
			h.PreservePlanThen(e.id, before, e.mode)
			return "now", e.p.changeSettings(ctx, h, e.mode, e.effort, true)
		}
		if stopped, _ := h.StopIdle(e.id, e.p, true); !stopped {
			gate.RetryEdit()
			return "queued", nil
		}
	}
	e.keep(h, before)
	return "resume", nil
}

// keep records the choice where no request to the process carries it: Codex takes it with its next turn, and a
// conversation without a process with its next one.
func (e SettingsEdit) keep(h SettingsHost, before string) {
	h.PreservePlanThen(e.id, before, e.mode)
	h.KeepModes(e.id, e.mode, e.effort, true)
	if e.mode != "" {
		h.SetAutoDegraded(e.id, false)
	}
	if e.effort != "" && e.p != nil && e.p.start.Agent != "claude" && e.p.Alive() {
		e.p.asksEffort(h, e.effort, false)
	}
}
