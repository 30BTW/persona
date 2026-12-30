package assistant

import (
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

// execution is what p runs on now, the keys it was started and fingerprinted with, and whether it works.
// runs is what p runs on now.
func (p *Process) Runs() modelswitch.Execution {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.model
}

func (p *Process) Execution() (model modelswitch.Execution, procKey, fingerprint string, working bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.model, p.start.ProcKey, p.fingerprint, p.workingLocked()
}

// SwitchedTo takes the model, effort and turn settings p was switched to live, and returns what it runs now.
func (p *Process) SwitchedTo(execution modelswitch.Execution) modelswitch.Execution {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.model.Model, p.model.ExplicitModel, p.model.ModelAliases = execution.Model, execution.ExplicitModel, execution.ModelAliases
	p.model.Effort, p.model.UseEffort = execution.Effort, execution.UseEffort
	p.model.Exec, p.model.Supervision = execution.Exec, execution.Supervision
	p.model.FollowsSetting, p.model.Source = execution.FollowsSetting, execution.Source
	p.model.Fingerprint, p.model.ProcFingerprint = execution.Fingerprint, execution.ProcFingerprint // the hub's includes the model
	return p.model
}

func (p *Process) Fingerprinted(fingerprint string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fingerprint = fingerprint
}

// CurrentCategories is what commands p starts now get. It moves only for a process that reads them live.
func (p *Process) CurrentCategories() agentexec.CategoriesState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.categories
}

func (p *Process) ReadsCategoriesLive() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.categoriesLive = true
}

// GiveCategories writes want where p's commands read it; p has it only once that worked.
func (p *Process) GiveCategories(want agentexec.CategoriesState) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.categoriesLive || want != p.categories && WriteCategoriesFile(p.start.CategoriesFile, want.Value, want.Known) != nil {
		return false
	}
	p.categories = want
	return true
}

// EffortChanged notes effort as what p's turns run on, and with acknowledged as what the agent confirmed. stale: the
// fingerprint p has is of another effort.
func (p *Process) EffortChanged(effort string, acknowledged bool) (launcher string, model modelswitch.Execution, stale bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if acknowledged {
		p.effort = effort
	}
	next := p.model
	next.Effort = effort
	if modelswitch.SameTurn(p.model, next) {
		return "", modelswitch.Execution{}, false
	}
	p.model.Effort = effort
	return p.start.Launcher, p.model, p.fingerprint != "" && p.start.Launcher != ""
}

// EffortFingerprinted sets the fingerprint of p's execution with effort, unless the effort changed again.
func (p *Process) EffortFingerprinted(effort, fingerprint string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.model.Effort == effort {
		p.fingerprint = fingerprint
	}
}

// Acknowledged is the permission mode and effort the agent confirmed.
func (p *Process) Acknowledged() (mode, effort string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mode, p.effort
}

// Setting is p's confirmed effort or mode, and whether only a new process can take want instead.
func (p *Process) Setting(field, want string) (have string, restart bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if field == "effort" {
		return p.effort, p.effortNeedsRestartLocked(want)
	}
	return p.mode, p.needsRestartForLocked(want)
}

// EffortResolution is the effort p's turns ask for, the one the agent confirmed, and the one its exec turn names.
func (p *Process) EffortResolution() (use bool, asked, confirmed, exec string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.model.Exec != nil {
		exec = p.model.Exec.Spec.Effort
	}
	return p.model.UseEffort, p.model.Effort, p.effort, exec
}

func (p *Process) EditBlocked() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.workingLocked() || p.releaseCompaction || len(p.controls) > 0
}

func (p *Process) EditNeedsRestart(mode, effort string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.needsRestartForLocked(mode) || p.effortNeedsRestartLocked(effort)
}

// OnlyTerminalsHold: background terminals alone keep an edit to mode from p, and p can take it live.
func (p *Process) OnlyTerminalsHold(mode string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.onlyTerminalsLocked() && !p.releaseCompaction && len(p.controls) == 0 && !p.needsRestartForLocked(mode)
}

// ModeAcknowledged notes the permission mode the agent confirmed.
func (p *Process) ModeAcknowledged(mode string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode = mode
}

// StoppedBecause notes why the node stops p, for its exit error.
func (p *Process) StoppedBecause(reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopReason = reason
}
