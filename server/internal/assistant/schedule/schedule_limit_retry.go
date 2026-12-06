package schedule

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ScheduledLimitRetry is everything watchScheduledRun's post-limit tail needs. RunOf is the unexported ScheduleRun.of
// field, kept separately so JSON recovery does not turn it into a different zero value.
type ScheduledLimitRetry struct {
	Run         ScheduleRun `json:"run"`
	RunOf       time.Time   `json:"run_of"`
	MachineName string      `json:"machine_name"`
	LimitTurn   time.Time   `json:"limit_turn"`
}

// RunScheduledLimitRetry waits at the persisted absolute deadline, validates the live schedule, then claims once.
// A crash after the claim never sends again: recovery rebuilds a recorded run's watcher or records an unknown outcome.
func (s *Component) RunScheduledLimitRetry(ctx context.Context, w DelayedWait, persisted bool) {
	if w.Retry == nil || !scheduledrun.WaitForDeadline(ctx, w.At) {
		return
	}
	durable := persisted || s.host.Store() != nil
	if durable && !persisted {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := s.PersistScheduledRetry(pctx, w)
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
		s.DispatchScheduledLimitRetry(ctx, cur, w)
		return
	}
	if ctx.Err() != nil || s.host.IsStopping() {
		return
	}
	// A durable cancellation takes the same claim as a dispatch and revalidates under it. An unclaimed waiter must
	// never delete a wait another manager is about to claim.
	token := randomHex(16)
	claimed, ok, err := s.ClaimDelayedWait(ctx, w.ID, token, time.Now())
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
		if err := s.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.host.Logf("cancel scheduled retry %s: %v", claimed.ID, err)
		}
		return
	}
	s.DispatchScheduledLimitRetry(ctx, cur, claimed)
}

func (s *Component) scheduledLimitRetryDue(ctx context.Context, w DelayedWait) (Task, bool, error) {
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
	if err := s.host.Call(rctx, failed.MachineID, assistantwire.DeviceSessionGet, map[string]any{"session_id": failed.SessionID}, &res); err != nil {
		return Task{}, false, err
	}
	// The conversation may have gone on during the long wait. Replaying the task then could repeat work it already did.
	if res.OK && (res.Session.Status == proto.StatusWorking || !s.host.SameTurn(res.Session, retry.LimitTurn)) {
		s.host.Logf("task %s run %s: its conversation went on before retry: not retried", failed.RefID, failed.ID)
		return Task{}, false, nil
	}
	// An overdue wait can be restored before the first work tick has loaded the conversation's pending wake.
	if !s.host.LoadWork(rctx) {
		return Task{}, false, errors.New("session work unavailable")
	}
	if s.hasPendingTransientWake(failed.MachineID, failed.SessionID) {
		s.host.Logf("task %s run %s: transient recovery is pending on its conversation: not retried", failed.RefID, failed.ID)
		return Task{}, false, nil
	}
	return cur, true, nil
}

func (s *Component) DispatchScheduledLimitRetry(ctx context.Context, cur Task, w DelayedWait) {
	releaseForStop := func() {
		if w.Claim == "" {
			return
		}
		if _, err := s.releaseDelayedWait(context.Background(), w.ID, w.Claim, w.At); err != nil {
			s.host.Logf("retain stopped scheduled retry %s for conservative recovery: %v", w.ID, err)
		}
	}
	if ctx.Err() != nil || s.host.IsStopping() {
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
		d := &ScheduledRunDispatch{
			TaskID: cur.ID, Kind: cur.Kind(), Repeat: cur.Repeat, Title: cur.Label(), Due: due.UTC(), StartedAt: startedAt.UTC(),
			MachineID: cur.MachineID, SessionID: cur.SessionID, Space: cur.Space, Facts: cur.Facts, Report: cur.Report, PageID: cur.PageID,
		}
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		marked, err := s.MarkScheduledRetryDispatching(pctx, w.ID, w.Claim, d)
		cancel()
		if err != nil {
			s.host.Logf("persist scheduled retry dispatch %s: %v", w.ID, err)
			s.releaseScheduledLimitRetry(ctx, w, w.Claim)
			return
		}
		if !marked {
			return
		}
		tracker.waitID, tracker.token = w.ID, w.Claim
	}
	if ctx.Err() != nil || s.host.IsStopping() {
		releaseForStop()
		return
	}
	if _, err := s.runTaskTracked(cur, due, startedAt, false, true, tracker); err != nil {
		s.host.Logf("task %s retry: %v", failed.RefID, err)
	}
	// A delivered retry owns this wait until watchScheduledRun settles it. Only a run that returned without a watcher
	// (a confirmed pre-delivery failure or an already-recorded unknown send) completes it here.
	if tracker.waitID != "" && !tracker.watching {
		if err := s.CompleteDelayedWait(context.Background(), w.ID, w.Claim); err != nil {
			s.host.Logf("finish scheduled retry %s: %v", w.ID, err)
		}
	}
}

func (s *Component) releaseScheduledLimitRetry(ctx context.Context, w DelayedWait, token string) {
	if ctx.Err() != nil {
		return
	}
	nextAt := DelayedWaitRetryAt()
	released, err := s.releaseDelayedWait(ctx, w.ID, token, nextAt)
	if err != nil {
		s.host.Logf("retain scheduled retry %s: %v", w.ID, err)
		time.AfterFunc(DelayedWaitRecoveryDelay, func() { s.releaseScheduledLimitRetry(s.host.RunCtx(), w, token) })
		return
	}
	if released {
		w.Claim, w.At = "", nextAt
		go s.RunScheduledLimitRetry(ctx, w, true)
	}
}

func (s *Component) rearmScheduledLimitRetry(ctx context.Context, w DelayedWait, persisted bool, why error) {
	if ctx.Err() != nil {
		return
	}
	s.host.Logf("scheduled retry %s: %v", w.ID, why)
	nextAt := DelayedWaitRetryAt()
	if persisted || s.host.Store() != nil {
		rescheduled, err := s.RescheduleDelayedWait(ctx, w, nextAt, !persisted)
		if err != nil {
			s.host.Logf("rearm scheduled retry %s: %v", w.ID, err)
			time.AfterFunc(DelayedWaitRecoveryDelay, func() { s.rearmScheduledLimitRetry(s.host.RunCtx(), w, persisted, why) })
			return
		}
		if !rescheduled {
			return
		}
		persisted = true
	}
	w.At = nextAt
	go s.RunScheduledLimitRetry(ctx, w, persisted)
}

func findScheduledRetryRun(runs []ScheduleRun, d *ScheduledRunDispatch) (ScheduleRun, bool) {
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
func (s *Component) recoverClaimedScheduledRetry(ctx context.Context, w DelayedWait) bool {
	if d := w.Dispatch; d != nil {
		sc, err := s.LockedSchedule(ctx)
		if err != nil {
			s.host.Logf("recover claimed scheduled retry %s: %v", w.ID, err)
			return false
		}
		existing, foundRun := findScheduledRetryRun(sc.Runs, d)
		sc.Mu.Unlock()
		if foundRun {
			if existing.Status == RunOK && existing.MachineID != "" && existing.SessionID != "" {
				existing.Of = d.StartedAt
				machineName := ""
				if m, ok := s.host.Device(ctx, existing.MachineID); ok {
					machineName = m.Name
				}
				updated, upgraded, err := s.upgradeClaimedScheduledDispatchToWatching(ctx, w.ID, w.Claim, existing, machineName)
				if err != nil {
					s.host.Logf("upgrade scheduled retry %s to watching: %v", w.ID, err)
					return false
				}
				if !upgraded {
					return true
				}
				return s.recoverScheduledDispatchWatch(ctx, updated)
			}
			if err := s.CompleteDelayedWait(context.Background(), w.ID, w.Claim); err != nil {
				s.host.Logf("clear already-recorded scheduled retry %s: %v", w.ID, err)
				return false
			}
			return true
		}
	}
	found, err := s.markScheduledRetryUnknown(ctx, w.ID, w.Claim)
	if err != nil {
		s.host.Logf("recover scheduled retry %s: %v", w.ID, err)
		return false
	}
	if found && !s.recoverScheduledLimitRetry(ctx, w) {
		return false
	}
	return true
}

// recoverScheduledLimitRetry records the conservative outcome before using the ordinary failure-notification path.
// The original failed run may have been retried or not; without a receiver idempotency contract, sending again is not safe.
func (s *Component) recoverScheduledLimitRetry(ctx context.Context, w DelayedWait) bool {
	retry := w.Retry
	if retry == nil {
		return true
	}
	run := retry.Run
	run.Of = retry.RunOf
	body := i18n.T(s.host.Lang(ctx), "assistant-schedule.retry_unknown")
	streak, err := s.UpdateRunResultMissing(run, RunFailed, body, true)
	if err != nil {
		s.host.Logf("record recovered scheduled retry %s: %v", w.ID, err)
		return false
	}
	name := run.RefID
	space, text := "", "" // a task gone is named by its id, which says nothing
	spaceKnown := false   // and is of no space we know
	if sc, err := s.LockedSchedule(ctx); err == nil {
		if i := sc.IndexLocked(run.RefID); i >= 0 {
			t := sc.Tasks[i]
			name = t.LabelIn(s.host.Lang(ctx))
			space, text, spaceKnown = t.Space, name, true
		}
		sc.Mu.Unlock()
	}
	if !streak {
		// the lock screen does not name a task whose name says something sensitive (usage.go, scene 4)
		if s.host.ExitRedact(ctx, text, run.SessionID, space) {
			name, _ = s.host.RedactedNotice(ctx, s.host.Lang(ctx), space)
		}
		retryTitle := i18n.T(s.host.Lang(ctx), "assistant-schedule.run_failed", i18n.Args{"name": name})
		notifID := "ntf_" + randomHex(8)
		_ = s.host.PushRoutine(ctx, s.host.CardScheduleLimitRetry(), assistantwire.Notification{ID: notifID, Subtitle: retry.MachineName, DeviceID: run.MachineID, SessionID: run.SessionID,
			Title: retryTitle, Body: body}, run.RefID, name, run.ID, assistantwire.NotificationRunStatusFailed, space, spaceKnown)
	}
	if err := s.finishUnknownScheduledRetry(context.Background(), w.ID, w.Claim); err != nil {
		s.host.Logf("finish recovered scheduled retry %s: %v", w.ID, err)
		return false
	}
	return true
}
