package collab

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// The owner's own time is not the Agents' time (#18605, decision 2): while a turn waits for the owner to approve its
// send, neither the run's wall clock nor the turn's expiry runs down. The same holds between rounds, while a roundtable
// waits for the owner to choose what comes next.

// ownerApprovalWait is how long one turn may wait for the owner's approval, as other approval cards do. It bounds how
// long an unanswered card can hold a group.
const ownerApprovalWait = 15 * time.Minute

// afterOwnerWait is run with the time a roundtable has waited for its owner added to its deadline: what a deadline check
// reads, and what is saved with the change that ends the wait. The wait began with the run's last change, which is kept
// with it, so a restart does not lose count. Any other run is returned as it is.
func afterOwnerWait(run collabwire.GroupRun, now time.Time) collabwire.GroupRun {
	if awaitsOwner(run) && !run.DeadlineAt.IsZero() {
		run.DeadlineAt = run.DeadlineAt.Add(max(0, now.Round(0).Sub(run.UpdatedAt.Round(0))))
	}
	return run
}

// TurnApprover is a transport that needs the owner's approval before a turn may leave. It returns once the owner
// answered; send hands over exactly the approved request.
type TurnApprover interface {
	ApproveTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (send func(context.Context) (collabwire.TurnDispatchOutput, error), err error)
}

// beginOwnerWait gives permit's turn and its run the whole wait on top of the time they have left, so every deadline
// check stays right while the owner decides. endOwnerWait takes back what the owner did not use.
func (e *Engine) beginOwnerWait(ctx context.Context, permit collabwire.TurnPermit) (time.Time, error) {
	defer e.lock()()
	now := e.now()
	_, err := e.moveTurnDeadlineLocked(ctx, permit, ownerApprovalWait, now)
	return now, err
}

// endOwnerWait leaves the run and its turn with the time they had when the wait that began at since started, and
// returns the turn's permit with its new expiry.
func (e *Engine) endOwnerWait(ctx context.Context, permit collabwire.TurnPermit, since time.Time) (collabwire.TurnPermit, error) {
	defer e.lock()()
	now := e.now()
	// Deadlines are saved as wall time, so the wait is measured in it too: Go's monotonic clock stops while the
	// computer sleeps.
	unused := ownerApprovalWait - min(ownerApprovalWait, max(0, now.Round(0).Sub(since.Round(0))))
	return e.moveTurnDeadlineLocked(ctx, permit, -unused, now)
}

func (e *Engine) moveTurnDeadlineLocked(ctx context.Context, permit collabwire.TurnPermit, by time.Duration, now time.Time) (collabwire.TurnPermit, error) {
	run, ok, err := e.store.GetRun(ctx, permit.RunID)
	if err != nil {
		return collabwire.TurnPermit{}, err
	}
	if !ok || run.GroupID != permit.GroupID || run.Status != collabwire.GroupRunStatusRunning || run.ActiveTurn == nil ||
		!collabwire.PermitMatches(*run.ActiveTurn, permit) {
		return collabwire.TurnPermit{}, ErrStaleTurnPermit
	}
	turn := *run.ActiveTurn
	if !turn.ExpiresAt.IsZero() {
		if !now.Before(turn.ExpiresAt) {
			return collabwire.TurnPermit{}, context.DeadlineExceeded
		}
		turn.ExpiresAt = turn.ExpiresAt.Add(by)
	}
	if !run.DeadlineAt.IsZero() {
		run.DeadlineAt = run.DeadlineAt.Add(by)
	}
	run.ActiveTurn, run.UpdatedAt = &turn, now
	return turn, e.store.PutRun(ctx, run)
}

// send hands req to its member and waits for the answer, within the turn's time limit. A transport that asks the
// owner first does so before that limit starts.
func (x *Executor) send(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	var none collabwire.TurnDispatchOutput
	permit := req.Permit
	dispatch := func(ctx context.Context) (collabwire.TurnDispatchOutput, error) {
		return x.transport.DispatchTurn(ctx, req)
	}
	if approver, ok := x.transport.(TurnApprover); ok {
		since, err := x.engine.beginOwnerWait(ctx, permit)
		if err != nil {
			return none, err
		}
		waitCtx, stop := context.WithTimeout(ctx, ownerApprovalWait)
		dispatch, err = approver.ApproveTurn(waitCtx, req)
		expired := ctx.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded)
		stop()
		// However the wait ended: a chair whose suggestion was declined leaves the run going.
		// Detach cancellation with a bounded timeout so a canceled turn context (shutdown, takeover,
		// or caller abort) still reclaims the unused approval window from a context-honoring store.
		endCtx, endCancel := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
		approved, ended := x.engine.endOwnerWait(endCtx, permit, since)
		endCancel()
		if expired {
			return none, context.DeadlineExceeded
		}
		if err != nil {
			return none, err
		}
		if ended != nil {
			return none, ended
		}
		permit = approved
	}
	budget, err := x.engine.TurnBudgetFor(ctx, permit)
	if err != nil {
		return none, err
	}
	if !budget.Allowed {
		return none, ErrGuardrailTripped
	}
	turnCtx, stop := context.WithDeadline(ctx, budget.Deadline)
	defer stop()
	out, err := dispatch(turnCtx)
	if ctx.Err() == nil && errors.Is(turnCtx.Err(), context.DeadlineExceeded) {
		return none, context.DeadlineExceeded
	}
	return out, err
}
