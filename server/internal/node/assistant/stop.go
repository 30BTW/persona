package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// StopEffects is what stopping a conversation changes outside its process: its record, its input journal, its starts
// and recoveries, and who keeps it. Each method is one step and holds the locks it needs only while it runs.
type StopEffects interface {
	// StopAsked records the user stop clock, closes the input journal at the hub's input time, then cancels the
	// external starts and the recovery. A failure closing the journal returns before the last two steps.
	StopAsked(id string, hubAt time.Time) error
	// RecoveryCancelled cancels the recovery after the operation took the write lock, so a continuation waiting for the
	// lock cannot send once it gets in.
	RecoveryCancelled(id string)
	// InputsClosed stops interactive input, forgets the cache warm and cancels the recovery for a close. The first
	// failure returns before the other two steps.
	InputsClosed(id string) error
	// Stopping returns the conversation's current process under the Node's mutex and marks a Codex turn stopping; nil
	// when there is none.
	Stopping(id string) *Process
	// LetGo removes the current process from the tables, keeps its launch strategy and retires its authority under the
	// Node's mutex; nil when there was none.
	LetGo(id string) *Process
	// TurnStopped commits how a Codex interrupt ended; failed additionally retires the keeper's authority for p.
	TurnStopped(p *Process, failed bool)
	// TasksForgotten clears the conversation's remembered task list.
	TasksForgotten(id string)
}

// ErrStaleGeneration is returned to an internal sweep whose selected process was replaced by the time it acts. It
// never crosses the manager protocol: the sweep only uses a nil error to report an interrupted session.
var ErrStaleGeneration = errors.New("assistant process generation changed since the sweep selected it")

var (
	_ agentexec.Interrupter = Target{}
	_ agentexec.Closer      = Target{}
)

// Interrupt stops the current turn of the conversation this request names, in the order the node has always run it.
// It reads the process that has the conversation once it reaches the lock, not the one bound at request time.
func (t Target) Interrupt(ctx context.Context, b agentexec.Binding, req agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	id := string(b.SessionID)
	if err := t.in.effects.StopAsked(id, t.in.hubInputAt); err != nil {
		return 0, err
	}
	// A message waiting for the round holds the write lock: let it in now, before taking that lock.
	if p := t.owner.Session(id); p != nil && p.StopForAwaiter() {
		t.in.effects.TasksForgotten(id)
		return agentexec.InterruptRequested, nil
	}
	release := t.in.execution.Writes().Take(id)
	defer release()
	return t.interruptAfterWrites(ctx, b, req)
}

// InterruptPinned acts on the generation a stop-loss sweep selected. The write lock is taken before any side effect: a
// sweep sees a keyed process before it is published, and taking the lock waits for that publication to finish. If the
// conversation then has another generation, nothing is stopped and ErrStaleGeneration is returned.
func (t Target) InterruptPinned(ctx context.Context, b agentexec.Binding, req agentexec.InterruptRequest, pinned Ref) (agentexec.InterruptOutcome, error) {
	id := string(b.SessionID)
	release := t.in.execution.Writes().Take(id)
	defer release()
	// The keyed table holds Codex processes only (Claude registers with an empty key). A message waiting for a round
	// belongs to a Claude Code supervision round (assistant_round.go's tool-set rule), so no keyed process has an
	// awaiter and there is no StopForAwaiter step on this sweep path.
	current := t.owner.Session(id)
	if current == nil || current != pinned.p {
		return 0, ErrStaleGeneration
	}
	if err := t.in.effects.StopAsked(id, t.in.hubInputAt); err != nil {
		return 0, err
	}
	return t.interruptAfterWrites(ctx, b, req)
}

// interruptAfterWrites runs the steps that need the write lock held. Both interrupt paths call it once the lock is
// theirs, so the continuation cannot slip in between the second recovery cancel and the process lookup.
func (t Target) interruptAfterWrites(_ context.Context, b agentexec.Binding, req agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	id := string(b.SessionID)
	t.in.effects.RecoveryCancelled(id)
	if t.in.driver.Carries(id) {
		_, err := t.in.driver.Interrupt(context.Background(), t.Binding(), agentexec.InterruptRequest{
			Interactive: false, Source: "user_interrupt", Reason: "assistant_stop",
		})
		if err != nil {
			return 0, err
		}
		return agentexec.InterruptRequested, nil
	}
	if p := t.in.effects.Stopping(id); p != nil && p.Codex() != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := p.Codex().Interrupt(ctx)
		cancel()
		t.in.effects.TurnStopped(p, err != nil)
		if err != nil {
			p.Stop()
		}
		return agentexec.InterruptRequested, nil
	}
	if p := t.in.effects.LetGo(id); p != nil {
		p.ForgetTaskInventory()
		p.Stop()
	}
	t.in.effects.TasksForgotten(id)
	return agentexec.InterruptRequested, nil
}

// Close ends the conversation's process or stops its runtime turn, keeping the conversation's record. The runtime is
// asked before the write lock because that branch never took it; the local branch takes it and then lets the process go.
func (t Target) Close(ctx context.Context, b agentexec.Binding, _ agentexec.CloseRequest) (agentexec.CloseAnswer, error) {
	id := string(b.SessionID)
	if t.in.driver.Carries(id) {
		return t.in.driver.Close(ctx, t.Binding(), agentexec.CloseRequest{})
	}
	release := t.in.execution.Writes().Take(id)
	defer release()
	if err := t.in.effects.InputsClosed(id); err != nil {
		return agentexec.CloseAnswer{}, err
	}
	if p := t.in.effects.LetGo(id); p != nil {
		p.ForgetTaskInventory()
		p.Stop()
	}
	t.in.effects.TasksForgotten(id)
	return agentexec.CloseAnswer{}, nil
}
