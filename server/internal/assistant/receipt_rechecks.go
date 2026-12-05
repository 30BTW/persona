package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
)

// receiptRecheck binds a delayed look to the exact task-agent association that needed it. A session later linked to
// another task, or the same task reopened for another stretch, must not inherit the old look.
type receiptRecheck struct {
	MachineID  string     `json:"machine_id"`
	SessionID  string     `json:"session_id"`
	TodoID     string     `json:"todo_id"`
	LinkedAt   time.Time  `json:"linked_at"`
	ReopenedAt *time.Time `json:"reopened_at,omitempty"`
}

func (s *Service) newReceiptRecheck(ctx context.Context, machine, sid string, at time.Time) delayedWait {
	r := &receiptRecheck{MachineID: machine, SessionID: sid}
	if t, ok := s.taskOf(ctx, machine, sid); ok {
		for _, a := range t.Agents {
			if a.MachineID == machine && a.SessionID == sid && a.ReleasedAt == nil && a.DismissedAt == nil {
				r.TodoID, r.LinkedAt = t.ID, a.LinkedAt
				if t.ReopenedAt != nil {
					reopened := *t.ReopenedAt
					r.ReopenedAt = &reopened
				}
				break
			}
		}
	}
	return delayedWait{ID: scheduledrun.ReceiptWaitID(machine, sid, at), Kind: delayedReceiptRecheck, At: at, Receipt: r}
}

// armReceiptRecheck retains the existing earliest-deadline map semantics. Superseded persisted timers lose their
// claim, so replacing the map value cannot make a later look run ahead of the earliest one.
func (s *Service) armReceiptRecheck(w delayedWait, persisted bool) {
	if w.Receipt == nil {
		return
	}
	ref := SessionRef{MachineID: w.Receipt.MachineID, SessionID: w.Receipt.SessionID}
	s.tasks.mu.Lock()
	if s.tasks.limitLooks == nil {
		s.tasks.limitLooks = map[SessionRef]time.Time{}
	}
	if pending, ok := s.tasks.limitLooks[ref]; ok && !pending.After(w.At) && !w.replace {
		s.tasks.mu.Unlock()
		return
	}
	s.tasks.limitLooks[ref] = w.At
	s.tasks.mu.Unlock()
	s.afterReceiptRecheck(time.Until(w.At), func(ctx context.Context) {
		s.tasks.mu.Lock()
		if s.tasks.limitLooks[ref].Equal(w.At) {
			delete(s.tasks.limitLooks, ref)
		}
		s.tasks.mu.Unlock()
		s.runReceiptRecheck(ctx, w, persisted)
	})
}

func (s *Service) afterReceiptRecheck(d time.Duration, fn func(context.Context)) {
	s.tasks.mu.Lock()
	if s.tasks.recheckStopped {
		s.tasks.mu.Unlock()
		return
	}
	if s.tasks.recheckTimers == nil {
		s.tasks.recheckTimers = map[*time.Timer]struct{}{}
	}
	if s.tasks.recheckCtx == nil {
		s.tasks.recheckCtx, s.tasks.recheckCancel = context.WithCancel(context.Background())
	}
	recheckCtx := s.tasks.recheckCtx
	s.tasks.recheckWG.Add(1)
	var tm *time.Timer
	tm = time.AfterFunc(max(d, 0), func() {
		defer s.tasks.recheckWG.Done()
		s.tasks.mu.Lock()
		delete(s.tasks.recheckTimers, tm)
		stopped := s.tasks.recheckStopped
		s.tasks.mu.Unlock()
		if stopped {
			return
		}
		ctx, cancel := context.WithCancel(s.runCtx())
		defer cancel()
		stop := context.AfterFunc(recheckCtx, cancel)
		defer stop()
		fn(ctx)
	})
	s.tasks.recheckTimers[tm] = struct{}{}
	s.tasks.mu.Unlock()
}

func (s *Service) stopReceiptRechecks() {
	s.tasks.mu.Lock()
	s.tasks.recheckStopped = true
	cancel := s.tasks.recheckCancel
	for tm := range s.tasks.recheckTimers {
		if tm.Stop() {
			delete(s.tasks.recheckTimers, tm)
			s.tasks.recheckWG.Done()
		}
	}
	s.tasks.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.tasks.recheckWG.Wait()
	s.stopTaskSettleTimers()
}

func (s *Service) runReceiptRecheck(ctx context.Context, w delayedWait, persisted bool) {
	if ctx.Err() != nil || w.Receipt == nil {
		return
	}
	if !persisted {
		s.taskTurnEnded(ctx, w.Receipt.MachineID, w.Receipt.SessionID)
		return
	}
	token := randomHex(16)
	claimed, ok, err := s.claimDelayedWait(ctx, w.ID, token, time.Now())
	if err != nil {
		s.rearmReceiptRecheckAfterClaimError(ctx, w, err)
		return
	}
	if !ok {
		return
	}
	current, err := s.receiptRecheckCurrent(ctx, claimed.Receipt)
	if err != nil {
		s.retryClaimedReceiptRecheck(ctx, claimed, token)
		return
	}
	if !current {
		s.completeReceiptRecheck(claimed, token)
		return
	}
	outcome, unreachable := s.taskTurnEndedOutcome(ctx, claimed.Receipt.MachineID, claimed.Receipt.SessionID)
	if ctx.Err() != nil {
		return
	}
	if outcome == settleLater && unreachable {
		s.retryClaimedReceiptRecheck(ctx, claimed, token)
		return
	}
	s.completeReceiptRecheck(claimed, token)
}

func (s *Service) receiptRecheckCurrent(ctx context.Context, r *receiptRecheck) (bool, error) {
	if r == nil || r.TodoID == "" {
		return true, nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	t, ok := s.taskOf(ctx, r.MachineID, r.SessionID)
	if !ok || t.ID != r.TodoID || !sameOptionalTime(t.ReopenedAt, r.ReopenedAt) {
		return false, nil
	}
	for _, a := range t.Agents {
		if a.MachineID == r.MachineID && a.SessionID == r.SessionID && a.ReleasedAt == nil && a.DismissedAt == nil {
			return a.LinkedAt.Equal(r.LinkedAt), nil
		}
	}
	return false, nil
}

func sameOptionalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func (s *Service) rearmReceiptRecheckAfterClaimError(ctx context.Context, w delayedWait, why error) {
	if ctx.Err() != nil {
		return
	}
	s.logf("claim receipt recheck %s: %v", w.ID, why)
	nextAt := delayedWaitRetryAt()
	rescheduled, err := s.rescheduleDelayedWait(ctx, w, nextAt, false)
	if err != nil {
		s.logf("rearm receipt recheck %s: %v", w.ID, err)
		s.afterReceiptRecheck(delayedWaitRecoveryDelay, func(ctx context.Context) { s.rearmReceiptRecheckAfterClaimError(ctx, w, why) })
		return
	}
	if rescheduled {
		// The failed callback may already have removed or replaced its map entry. Persist first, then force the new
		// timer past any older entry so this recheck cannot disappear until the next manager restart.
		w.At, w.replace = nextAt, true
		s.armReceiptRecheck(w, true)
	}
}

func (s *Service) retryClaimedReceiptRecheck(ctx context.Context, w delayedWait, token string) {
	if ctx.Err() != nil {
		return
	}
	nextAt := time.Now().Add(receiptRetryAfter)
	released, err := s.releaseReceiptRecheck(ctx, w, token, nextAt)
	if err != nil {
		s.logf("retain receipt recheck %s: %v", w.ID, err)
		// This manager still owns the claim. Retry the release instead of arming a second local callback or
		// leaving the claimed row stranded until an unrelated restart.
		s.afterReceiptRecheck(delayedWaitRecoveryDelay, func(ctx context.Context) { s.retryClaimedReceiptRecheck(ctx, w, token) })
		return
	}
	if released {
		w.Claim, w.At = "", nextAt
		s.armReceiptRecheck(w, true)
	}
}

func (s *Service) completeReceiptRecheck(w delayedWait, token string) {
	if err := s.completeDelayedWait(context.Background(), w.ID, token); err != nil {
		s.logf("finish receipt recheck %s: %v", w.ID, err)
	}
}
