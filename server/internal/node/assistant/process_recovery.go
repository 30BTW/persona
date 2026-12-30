package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

// TurnAsked is that turn, the execution it runs on and the chain it belongs to (nil: none), at one moment.
func (p *Process) TurnAsked() (asked agentexec.AskedTurn, execution modelswitch.Execution, chain TurnChain) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return agentexec.AskedTurn{ReplyModel: p.replyModel, RepliedAt: p.repliedAt, Busy: p.busy, Compacts: p.manual || p.compacting}, p.model, p.turnRecovery
}

// HoldTurn keeps p working after its result: a recovery goes on with the turn.
func (p *Process) HoldTurn() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.busy = true
}

// ReleaseTurn lets go of a turn a recovery held (holdTurn).
func (p *Process) ReleaseTurn() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finishTurnLocked()
}

// AnswerFor makes r the chain of the turn p runs.
func (p *Process) AnswerFor(r TurnChain) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.turnRecovery = r
}

// LeaveRecovery ends p's part in chain r (nil: none), unless p answers for another one by now.
func (p *Process) LeaveRecovery(r TurnChain) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r != nil && p.turnRecovery == r {
		p.turnRecovery = nil
	}
}

// EndRecovery ends the turn chain r held, and p's part in r.
func (p *Process) EndRecovery(r TurnChain) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.finishTurnLocked()
	p.lastActive = time.Now()
	if p.turnRecovery == r {
		p.turnRecovery = nil
	}
}
