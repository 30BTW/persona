package assistant

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// takeLocked removes p from the conversation and provisional-key indexes and retires its runner. The caller holds the
// Node mutex (the table's lock); a re-verification caller additionally holds p.mu, and c.mu while p.cx is used. It must
// not call a Process method that takes p.mu again: use p.id and the *Locked checks instead.
func (t *Table) takeLocked(p *Process) {
	if p == nil {
		return
	}
	p.RetireRunner()
	var key string
	if p.cx != nil {
		key = p.cx.key
	}
	t.Forget(p.id, key, p)
}

// Take removes a process the table owner already resolved without re-verifying it. The caller holds Node.mu.
func (t *Table) Take(p *Process) { t.takeLocked(p) }

// TakeWarmOverflowHeal re-verifies the overflow-heal claim and removes p in the same p.mu critical section. The caller
// holds Node.mu. It returns false with p left registered when the table no longer names p, the process exited, or it
// gained work during the scan.
func (t *Table) TakeWarmOverflowHeal(id string, p *Process) bool {
	if p == nil || t.Session(id) != p {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.Alive() || p.workingLocked() {
		return false
	}
	t.takeLocked(p)
	return true
}

// DetachForRestart re-verifies the restart conditions and removes p while p.mu (and c.mu for a Codex connection) is
// held, so a reader cannot mark p busy between the check and the removal. The caller holds Node.mu.
func (t *Table) DetachForRestart(p *Process, tasksRevision *uint64, recovering bool) bool {
	if t.Session(p.id) != p {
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
	t.takeLocked(p)
	return true
}

// EndQuietCodexTurn ends p's quiet turn and, for recycle, removes it from the table inside the idle-commit callback,
// while p.mu, c.mu and the input commit lock are held. The caller holds Node.mu. The recycle=false branch does not
// remove the process, matching the quiet-turn reconciliation path.
func (t *Table) EndQuietCodexTurn(p *Process, owned bool, input *sessionexec.Input, turn agentexec.QuietTurn,
	timing StaleTurnTiming, recycle bool) bool {
	if t.Session(p.id) != p {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cx.mu.Lock()
	defer p.cx.mu.Unlock()
	return p.canReconcileCodexTurnLocked(owned) && p.cx.turnID == string(turn.ID) && p.lastOut.Load() == turn.Out &&
		p.Quiet() >= timing.quiet && input.CommitIdle(p.id, func() bool {
		if recycle && (p.Quiet() < timing.codexTimeout || !p.tasksEmptyLocked()) {
			return false
		}
		p.finishQuietCodexTurnLocked()
		if recycle {
			p.invalidateUpdateTasksLocked()
			t.takeLocked(p)
		}
		return true
	})
}

// LetGoAndTake performs the settle look and removes p in the same p.mu critical section when it may go. It reports the
// look and whether the table still named p. The caller holds Node.mu.
func (t *Table) LetGoAndTake(p *Process, held bool, settle time.Duration) (agentexec.Settling, bool) {
	current := t.Session(p.id) == p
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
		t.takeLocked(p)
	}
	return s, current
}
