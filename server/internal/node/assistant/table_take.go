package assistant

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// takeLocked removes p from the conversation and provisional-key indexes and retires its runner. The caller holds the
// owner mutex and the Node mutex; a re-verification caller additionally holds p.mu, and c.mu while p.cx is used. It must
// not call a Process method that takes p.mu again: use p.id and the *Locked checks instead.
func (o *Owner) takeLocked(p *Process) {
	if p == nil {
		return
	}
	p.RetireRunner()
	var key string
	if p.cx != nil {
		key = p.cx.key
	}
	o.forgetLocked(p.id, key, p)
}

func (o *Owner) forgetLocked(id, key string, p *Process) {
	if key != "" && o.byKey[key] == p {
		delete(o.byKey, key)
	}
	o.leaveLocked(id, p)
}

// TakeWarmOverflowHeal re-verifies the overflow-heal claim and removes p in the same owner and p.mu critical section.
// The caller holds Node.mu. It returns false with p left registered when the table no longer names p, the process
// exited, or it gained work during the scan.
func (o *Owner) TakeWarmOverflowHeal(id string, p *Process) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.bySession[id] != p {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.Alive() || p.workingLocked() {
		return false
	}
	o.takeLocked(p)
	return true
}

// TakeUnlessTurning removes conversation id's process and returns it, nil for none. busy: a turn runs, so it stays. The
// caller holds Node.mu.
func (o *Owner) TakeUnlessTurning(id string) (p *Process, busy bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if p = o.bySession[id]; p == nil {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Alive() && p.busy {
		return nil, true
	}
	o.takeLocked(p)
	return p, false
}

// DetachForRestart re-verifies the restart conditions and removes p while p.mu (and c.mu for a Codex connection) is
// held, so a reader cannot mark p busy between the check and the removal. The caller holds Node.mu.
func (o *Owner) DetachForRestart(p *Process, tasksRevision *uint64, recovering bool) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.bySession[p.id] != p {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.compacting || p.manual || p.releaseCompaction || slices.ContainsFunc(p.written, p.holdsLocked) ||
		tasksRevision != nil && (p.tasksRevision != *tasksRevision || !p.tasksEmptyLocked()) {
		return false
	}
	c := p.cx
	if c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.asks) > 0 || p.reading.Load() > 0 || !recovering && (c.turnID != "" || p.busy) {
			return false
		}
		c.refuseAsks = true
	}
	p.invalidateUpdateTasksLocked()
	o.takeLocked(p)
	return true
}

// EndQuietCodexTurn ends p's quiet turn and, for recycle, removes it from the table inside the idle-commit callback,
// while p.mu, c.mu and the input commit lock are held. The caller holds Node.mu. The recycle=false branch does not
// remove the process, matching the quiet-turn reconciliation path.
func (o *Owner) EndQuietCodexTurn(p *Process, owned bool, input *sessionexec.Input, turn agentexec.QuietTurn,
	timing StaleTurnTiming, recycle bool) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.bySession[p.id] != p {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.cx
	if c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
	}
	return p.canReconcileCodexTurnLocked(owned) && p.cx.turnID == string(turn.ID) && p.lastOut.Load() == turn.Out &&
		p.Quiet() >= timing.quiet && input.CommitIdle(p.id, func() bool {
		if recycle && (p.Quiet() < timing.codexTimeout || !p.tasksEmptyLocked()) {
			return false
		}
		p.finishQuietCodexTurnLocked()
		if recycle {
			p.invalidateUpdateTasksLocked()
			o.takeLocked(p)
		}
		return true
	})
}

// LetGoAndTake performs the settle look and removes p in the same owner and p.mu critical section when it may go. It
// reports the look and whether the table still named p. The caller holds Node.mu.
func (o *Owner) LetGoAndTake(p *Process, held bool, settle time.Duration) (agentexec.Settling, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	current := o.bySession[p.id] == p
	p.mu.Lock()
	defer p.mu.Unlock()
	s := agentexec.Settling{
		Alive:   p.Alive(),
		Working: p.Alive() && (p.workingLocked() || held || len(p.controls) > 0),
		Wait:    settle - p.Quiet(),
	}
	s.Stop = !s.Alive || current && !s.Working && s.Wait <= 0
	if s.Stop && current && p.cx != nil {
		p.invalidateUpdateTasksLocked()
	}
	if s.Stop && current {
		o.takeLocked(p)
	}
	return s, current
}
