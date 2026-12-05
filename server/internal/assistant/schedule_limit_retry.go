package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// scheduledLimitRetry is everything watchScheduledRun's post-limit tail needs. RunOf is the unexported ScheduleRun.of
// field, kept separately so JSON recovery does not turn it into a different zero value.
type scheduledLimitRetry struct {
	Run         ScheduleRun `json:"run"`
	RunOf       time.Time   `json:"run_of"`
	MachineName string      `json:"machine_name"`
	LimitTurn   time.Time   `json:"limit_turn"`
}

// runScheduledLimitRetry waits at the persisted absolute deadline, validates the live schedule, then claims once.
// A crash after the claim never sends again: recovery rebuilds a recorded run's watcher or records an unknown outcome.
func (s *Service) runScheduledLimitRetry(ctx context.Context, w delayedWait, persisted bool) {
	if w.Retry == nil || !scheduledrun.WaitForDeadline(ctx, w.At) {
		return
	}
	durable := persisted || s.store() != nil
	if durable && !persisted {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.persistScheduledRetry(pctx, w)
		cancel()
		if err != nil {
			s.rearmScheduledLimitRetry(ctx, w, false, err)
			return
		}
		persisted = true
	}
	cur, due, err := s.scheduledLimitRetryDue(ctx, w)
	if err != nil {
		s.rearmScheduledLimitRetry(ctx, w, persisted, err)
		return
	}
	if !durable {
		if !due {
			return
		}
		s.dispatchScheduledLimitRetry(ctx, cur, w)
		return
	}
	if ctx.Err() != nil || s.stopping.Load() {
		return
	}
	// A durable cancellation takes the same claim as a dispatch and revalidates under it. An unclaimed waiter must
	// never delete a wait another manager is about to claim.
	token := randomHex(16)
	claimed, ok, err := s.claimDelayedWait(ctx, w.ID, token, time.Now())
	if err != nil {
		s.rearmScheduledLimitRetry(ctx, w, true, err)
		return
	}
	if !ok {
		return
	}
	// Claiming can retry CAS while the owner edits the task or the conversation advances. Validate again after the
	// claim so the earlier due answer cannot authorize a stale dispatch.
	cur, due, err = s.scheduledLimitRetryDue(ctx, claimed)
	if err != nil {
		s.releaseScheduledLimitRetry(ctx, claimed, token)
		return
	}
	if !due {
		if err := s.completeDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("cancel scheduled retry %s: %v", claimed.ID, err)
		}
		return
	}
	s.dispatchScheduledLimitRetry(ctx, cur, claimed)
}

func (s *Service) scheduledLimitRetryDue(ctx context.Context, w delayedWait) (Task, bool, error) {
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	retry := w.Retry
	failed := retry.Run
	cur, ok, err := s.retryStillDueChecked(rctx, failed.RefID, failed)
	if err != nil || !ok {
		return Task{}, false, err
	}
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.call(rctx, failed.MachineID, DeviceSessionGet, map[string]any{"session_id": failed.SessionID}, &res); err != nil {
		return Task{}, false, err
	}
	// The conversation may have gone on during the long wait. Replaying the task then could repeat work it already did.
	if res.OK && (res.Session.Status == proto.StatusWorking || !sameTurn(res.Session, retry.LimitTurn)) {
		s.logf("task %s run %s: its conversation went on before retry: not retried", failed.RefID, failed.ID)
		return Task{}, false, nil
	}
	// An overdue wait can be restored before the first work tick has loaded the conversation's pending wake.
	if !s.loadWork(rctx) {
		return Task{}, false, errors.New("session work unavailable")
	}
	if s.hasPendingTransientWake(failed.MachineID, failed.SessionID) {
		s.logf("task %s run %s: transient recovery is pending on its conversation: not retried", failed.RefID, failed.ID)
		return Task{}, false, nil
	}
	return cur, true, nil
}

func (s *Service) dispatchScheduledLimitRetry(ctx context.Context, cur Task, w delayedWait) {
	releaseForStop := func() {
		if w.Claim == "" {
			return
		}
		if _, err := s.releaseDelayedWait(context.Background(), w.ID, w.Claim, w.At); err != nil {
			s.logf("retain stopped scheduled retry %s for conservative recovery: %v", w.ID, err)
		}
	}
	if ctx.Err() != nil || s.stopping.Load() {
		releaseForStop()
		return
	}
	s.sched.startInflight()
	defer s.sched.endInflight()
	failed := w.Retry.Run
	startedAt := time.Now()
	due := startedAt
	if (cur.Facts || cur.Report) && !failed.Due.IsZero() {
		due = failed.Due // one scheduled occurrence keeps its identity across the automatic retry
	}
	tracker := &scheduledDispatchTracker{}
	if w.Claim != "" {
		d := &scheduledRunDispatch{
			TaskID: cur.ID, Kind: cur.kind(), Repeat: cur.Repeat, Title: cur.label(), Due: due.UTC(), StartedAt: startedAt.UTC(),
			MachineID: cur.MachineID, SessionID: cur.SessionID, Space: cur.Space, Facts: cur.Facts, Report: cur.Report, PageID: cur.PageID,
		}
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		marked, err := s.markScheduledRetryDispatching(pctx, w.ID, w.Claim, d)
		cancel()
		if err != nil {
			s.logf("persist scheduled retry dispatch %s: %v", w.ID, err)
			s.releaseScheduledLimitRetry(ctx, w, w.Claim)
			return
		}
		if !marked {
			return
		}
		tracker.waitID, tracker.token = w.ID, w.Claim
	}
	if ctx.Err() != nil || s.stopping.Load() {
		releaseForStop()
		return
	}
	if _, err := s.runTaskTracked(cur, due, startedAt, false, true, tracker); err != nil {
		s.logf("task %s retry: %v", failed.RefID, err)
	}
	// A delivered retry owns this wait until watchScheduledRun settles it. Only a run that returned without a watcher
	// (a confirmed pre-delivery failure or an already-recorded unknown send) completes it here.
	if tracker.waitID != "" && !tracker.watching {
		if err := s.completeDelayedWait(context.Background(), w.ID, w.Claim); err != nil {
			s.logf("finish scheduled retry %s: %v", w.ID, err)
		}
	}
}

func (s *Service) releaseScheduledLimitRetry(ctx context.Context, w delayedWait, token string) {
	if ctx.Err() != nil {
		return
	}
	nextAt := delayedWaitRetryAt()
	released, err := s.releaseDelayedWait(ctx, w.ID, token, nextAt)
	if err != nil {
		s.logf("retain scheduled retry %s: %v", w.ID, err)
		time.AfterFunc(delayedWaitRecoveryDelay, func() { s.releaseScheduledLimitRetry(s.runCtx(), w, token) })
		return
	}
	if released {
		w.Claim, w.At = "", nextAt
		go s.runScheduledLimitRetry(ctx, w, true)
	}
}

func (s *Service) rearmScheduledLimitRetry(ctx context.Context, w delayedWait, persisted bool, why error) {
	if ctx.Err() != nil {
		return
	}
	s.logf("scheduled retry %s: %v", w.ID, why)
	nextAt := delayedWaitRetryAt()
	if persisted || s.store() != nil {
		rescheduled, err := s.rescheduleDelayedWait(ctx, w, nextAt, !persisted)
		if err != nil {
			s.logf("rearm scheduled retry %s: %v", w.ID, err)
			time.AfterFunc(delayedWaitRecoveryDelay, func() { s.rearmScheduledLimitRetry(s.runCtx(), w, persisted, why) })
			return
		}
		if !rescheduled {
			return
		}
		persisted = true
	}
	w.At = nextAt
	go s.runScheduledLimitRetry(ctx, w, persisted)
}

func findScheduledRetryRun(runs []ScheduleRun, d *scheduledRunDispatch) (ScheduleRun, bool) {
	if d == nil {
		return ScheduleRun{}, false
	}
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if scheduledrun.RetryRunMatches(d.TaskID, d.Due, d.StartedAt, r.RefID, r.Due, r.At, r.Retried, r.Manual) {
			return r, true
		}
	}
	return ScheduleRun{}, false
}

// recoverClaimedScheduledRetry upgrades a retry whose run was recorded before a crash to a durable watch. If no retry
// run exists, delivery remains unknown and the original conservative recovery applies; neither path sends again.
func (s *Service) recoverClaimedScheduledRetry(ctx context.Context, w delayedWait) bool {
	if d := w.Dispatch; d != nil {
		sc, err := s.lockedSchedule(ctx)
		if err != nil {
			s.logf("recover claimed scheduled retry %s: %v", w.ID, err)
			return false
		}
		existing, foundRun := findScheduledRetryRun(sc.runs, d)
		sc.mu.Unlock()
		if foundRun {
			if existing.Status == runOK && existing.MachineID != "" && existing.SessionID != "" {
				existing.of = d.StartedAt
				machineName := ""
				if m, ok := s.device(ctx, existing.MachineID); ok {
					machineName = m.Name
				}
				updated, upgraded, err := s.upgradeClaimedScheduledDispatchToWatching(ctx, w.ID, w.Claim, existing, machineName)
				if err != nil {
					s.logf("upgrade scheduled retry %s to watching: %v", w.ID, err)
					return false
				}
				if !upgraded {
					return true
				}
				return s.recoverScheduledDispatchWatch(ctx, updated)
			}
			if err := s.completeDelayedWait(context.Background(), w.ID, w.Claim); err != nil {
				s.logf("clear already-recorded scheduled retry %s: %v", w.ID, err)
				return false
			}
			return true
		}
	}
	found, err := s.markScheduledRetryUnknown(ctx, w.ID, w.Claim)
	if err != nil {
		s.logf("recover scheduled retry %s: %v", w.ID, err)
		return false
	}
	if found && !s.recoverScheduledLimitRetry(ctx, w) {
		return false
	}
	return true
}

// recoverScheduledLimitRetry records the conservative outcome before using the ordinary failure-notification path.
// The original failed run may have been retried or not; without a receiver idempotency contract, sending again is not safe.
func (s *Service) recoverScheduledLimitRetry(ctx context.Context, w delayedWait) bool {
	retry := w.Retry
	if retry == nil {
		return true
	}
	run := retry.Run
	run.of = retry.RunOf
	body := i18n.T(s.lang(ctx), "assistant-schedule.retry_unknown")
	streak, err := s.updateRunResultMissing(run, runFailed, body, true)
	if err != nil {
		s.logf("record recovered scheduled retry %s: %v", w.ID, err)
		return false
	}
	name := run.RefID
	space, text := "", "" // a task gone is named by its id, which says nothing
	spaceKnown := false   // and is of no space we know
	if sc, err := s.lockedSchedule(ctx); err == nil {
		if i := sc.indexLocked(run.RefID); i >= 0 {
			t := sc.tasks[i]
			name = t.labelIn(s.lang(ctx))
			space, text, spaceKnown = t.Space, name, true
		}
		sc.mu.Unlock()
	}
	if !streak {
		// the lock screen does not name a task whose name says something sensitive (usage.go, scene 4)
		if s.exitPolicy(ctx, text, run.SessionID, space).Redact {
			name, _ = s.redactedNotice(ctx, s.lang(ctx), space)
		}
		retryTitle := i18n.T(s.lang(ctx), "assistant-schedule.run_failed", i18n.Args{"name": name})
		notifID := "ntf_" + randomHex(8)
		res, err := s.pushResult(withCard(ctx, cardScheduleLimitRetry), Notification{ID: notifID, Subtitle: retry.MachineName, DeviceID: run.MachineID, SessionID: run.SessionID,
			Title: retryTitle, Body: body})
		if err == nil {
			s.recordNotification(ctx, notificationEntry{
				id:         notifID,
				kind:       assistantwire.NotificationKindRoutinePush,
				source:     cardScheduleLimitRetry,
				title:      retryTitle,
				body:       body,
				machineID:  run.MachineID,
				sessionID:  run.SessionID,
				taskID:     run.RefID,
				taskTitle:  name,
				runID:      run.ID,
				runStatus:  assistantwire.NotificationRunStatusFailed,
				space:      space,
				spaceKnown: spaceKnown,
				held:       res.Held,
				heldReason: res.Reason,
			})
		}
	}
	if err := s.finishUnknownScheduledRetry(context.Background(), w.ID, w.Claim); err != nil {
		s.logf("finish recovered scheduled retry %s: %v", w.ID, err)
		return false
	}
	return true
}
