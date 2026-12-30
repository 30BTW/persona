package assistant

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// staleWorkingLocked: p says it works only for a turn or a held message, nothing that ends on its own line (p.mu held).
func (p *Process) staleWorkingLocked() bool {
	return StaleWorking(p.busy, slices.ContainsFunc(p.written, p.holdsLocked), p.compacting, p.manual, len(p.tasks))
}

// LookStale reserves a look at p's turn unless reason says it is not due, and returns how long p has been quiet and its
// last output, for endStaleTurn.
func (p *Process) LookStale(recovering bool, now time.Time, timing StaleTurnTiming) (reason uint8, quiet time.Duration, out int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	quiet = p.Quiet()
	reason = StaleProbeRejection(p.workingLocked(), p.staleWorkingLocked(), recovering, len(p.tasks), quiet, now, p.staleLooked, timing)
	if reason == StaleAllowed {
		p.staleLooked = now
	}
	return reason, quiet, p.lastOut.Load()
}

// EndStaleTurn ends the turn looked at when p had printed out; ok is false when p printed or began something since.
func (p *Process) EndStaleTurn(out int64) (busy bool, held int, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.Alive() || p.lastOut.Load() != out || p.reading.Load() > 0 || !p.staleWorkingLocked() {
		return false, 0, false
	}
	busy, held = p.busy, len(p.written)
	p.busy, p.written = false, nil
	return busy, held, true
}

// CodexTurnDue reserves a probe of p's quiet Codex turn. owned: codexTurnOwned, whose lock the caller holds.
func (p *Process) CodexTurnDue(owned bool, input *sessionexec.Input, timing StaleTurnTiming) (turn agentexec.QuietTurn, due bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cx.mu.Lock()
	defer p.cx.mu.Unlock()
	now := time.Now()
	due = StaleCheckDue(p.canReconcileCodexTurnLocked(owned) && !p.staleProbing && input.Idle(p.id, 0), p.Quiet(), now, p.staleLooked, timing)
	if due {
		p.staleLooked, p.staleProbing = now, true
	}
	return agentexec.QuietTurn{ID: agentexec.TurnID(p.cx.turnID), Out: p.lastOut.Load()}, due
}

func (p *Process) CodexTurnProbed() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.staleProbing = false
}

func (p *Process) canReconcileCodexTurnLocked(owned bool) bool {
	return CanReconcileCodexTurn(
		owned,
		false, // a recovery's turn is not owned
		p.Alive(),
		p.stopFlag.Load(),
		p.busy,
		p.compacting,
		p.manual,
		len(p.cx.asks),
		int(p.reading.Load()),
		slices.ContainsFunc(p.written, p.holdsLocked),
	)
}

func (p *Process) finishQuietCodexTurnLocked() {
	if p.cx.turnID != "" {
		p.cx.endedTurnID = p.cx.turnID
		p.cx.turnID = ""
	}
	p.busy, p.written = false, nil
	p.partial.Reset()
	p.lastActive = time.Now()
}
