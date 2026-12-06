package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// scheduledRunDispatch is the durable dispatch/watch identity for an initial scheduled run or an automatic retry.
// Initial runs write it to assistant.delayed_waits before runDue persists assistant.tasks, preserving at-most-once
// semantics across restarts:
//   - unclaimed (Claim == ""): definitely not dispatched yet; recovery either dispatches it or records a visible skip.
//   - claimed without RunID (Claim != "", RunID == ""): delivery is uncertain unless assistant.runs already holds the
//     occurrence; otherwise recovery marks the run failed with delivery_unknown and never sends again.
//   - watching (RunID != ""): already delivered and recorded; recovery rebuilds watchScheduledRun for the remaining
//     watch budget without resending.
//
// A delayed retry keeps scheduledLimitRetry as its pre-dispatch authority and attaches this record under its claim
// immediately before runTask; RunID then has the same watching meaning as it does for an initial run.
type scheduledRunDispatch struct {
	TaskID    string    `json:"task_id"`
	Kind      string    `json:"kind"`
	Repeat    string    `json:"repeat"`
	Title     string    `json:"title,omitempty"`
	Due       time.Time `json:"due"`
	StartedAt time.Time `json:"started_at"`
	MachineID string    `json:"machine_id,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	Space     string    `json:"space,omitempty"`
	Facts     bool      `json:"facts,omitempty"`
	Report    bool      `json:"report,omitempty"`
	PageID    string    `json:"page_id,omitempty"`

	RunID           string    `json:"run_id,omitempty"`
	RunAt           time.Time `json:"run_at,omitzero"`
	RunOf           time.Time `json:"run_of,omitzero"`
	RunMachineID    string    `json:"run_machine_id,omitempty"`
	RunMachineName  string    `json:"run_machine_name,omitempty"`
	RunSessionID    string    `json:"run_session_id,omitempty"`
	RunConversation string    `json:"run_conversation,omitempty"`
	PromptRunID     string    `json:"prompt_run_id,omitempty"`
	QuietOK         bool      `json:"quiet_ok,omitempty"`
	StateRunKey     string    `json:"state_run_key,omitempty"`
	StateRevision   uint64    `json:"state_revision,omitempty"`
}

func (d *scheduledRunDispatch) setWatching(run ScheduleRun, machineName, promptRunID string, quietOK bool, stateRunKey string, stateRevision uint64) {
	d.RunID = run.ID
	d.RunAt = run.At.UTC()
	d.RunOf = run.of.UTC()
	d.RunMachineID = run.MachineID
	d.RunMachineName = machineName
	d.RunSessionID = run.SessionID
	d.RunConversation = run.Conversation
	d.PromptRunID = promptRunID
	d.QuietOK = quietOK
	d.StateRunKey = stateRunKey
	d.StateRevision = stateRevision
}

// scheduledRunWatch carries in-memory tracking options for an active or rebuilt watchScheduledRun goroutine.
type scheduledRunWatch struct {
	waitID   string
	token    string
	rebuilt  bool
	timeout  time.Duration
	baseline scheduledrun.Baseline
}

// scheduledDispatchTracker links an in-flight runTaskTracked call to its claimed delayed_waits entry.
type scheduledDispatchTracker struct {
	waitID   string
	token    string
	watching bool
	baseline scheduledrun.Baseline
}

// scheduledDispatchPlan is the outcome of validating an unclaimed pending dispatch against live schedule state.
// Zero value drops the wait without dispatching or recording a skip.
type scheduledDispatchPlan struct {
	run        bool
	skip       bool
	skipReason string
	skipEnded  bool
	task       Task
}

func newScheduledDispatchWait(t Task, due, startedAt, readyAt time.Time) delayedWait {
	return delayedWait{
		ID:   scheduledrun.DispatchWaitID(t.ID, due, startedAt),
		Kind: delayedScheduledDispatch,
		At:   readyAt.UTC(),
		Dispatch: &scheduledRunDispatch{
			TaskID:    t.ID,
			Kind:      t.kind(),
			Repeat:    t.Repeat,
			Title:     t.label(),
			Due:       due.UTC(),
			StartedAt: startedAt.UTC(),
			MachineID: t.MachineID,
			SessionID: t.SessionID,
			Space:     t.Space,
			Facts:     t.Facts,
			Report:    t.Report,
			PageID:    t.PageID,
		},
	}
}

func (s *Service) scheduleNow() time.Time {
	if s.sched.now != nil {
		return s.sched.now()
	}
	return time.Now()
}

func findScheduledOccurrenceRun(runs []ScheduleRun, d *scheduledRunDispatch) (ScheduleRun, bool) {
	if d == nil {
		return ScheduleRun{}, false
	}
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if scheduledrun.InitialRunMatches(d.TaskID, d.Due, d.StartedAt, r.RefID, r.Due, r.At, r.Manual, r.Retried) {
			return r, true
		}
	}
	return ScheduleRun{}, false
}

// scheduledDispatchDecision determines whether an unclaimed pending dispatch should run, record a visible skip, or be
// dropped. Uncommitted entries (where assistant.tasks never saved StartedAt) are always dropped so runDue handles them.
func (s *Service) scheduledDispatchDecision(ctx context.Context, w delayedWait, now time.Time) (scheduledDispatchPlan, error) {
	d := w.Dispatch
	if d == nil {
		return scheduledDispatchPlan{}, nil
	}
	loc := s.location(ctx)
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return scheduledDispatchPlan{}, err
	}
	var cur Task
	i := sc.indexLocked(d.TaskID)
	found := i >= 0
	if found {
		cur = sc.tasks[i]
	}
	_, recorded := findScheduledOccurrenceRun(sc.runs, d)
	sc.mu.Unlock()

	if !found || recorded {
		return scheduledDispatchPlan{}, nil
	}
	if !cur.LastRun.Equal(d.StartedAt) {
		// Before StartedAt: crash happened before assistant.tasks persisted started(now), so runDue still owns it.
		// After StartedAt: a newer run already started since this occurrence.
		return scheduledDispatchPlan{}, nil
	}
	if cur.Repeat == repeatOnce {
		if cur.Enabled {
			// Every re-armed one-off belongs to runDue, including one already due during recovery.
			return scheduledDispatchPlan{}, nil
		}
		return scheduledDispatchPlan{run: true, task: cur}, nil
	}
	if !cur.Enabled {
		return scheduledDispatchPlan{}, nil
	}
	if !cur.Until.IsZero() && !now.Before(cur.Until) {
		return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.until"), skipEnded: true, task: cur}, nil
	}
	switch cur.Repeat {
	case repeatDaily, repeatCron:
		if now.Sub(d.Due) >= dailyCatchUp {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
		if next := cur.next(d.StartedAt, loc); !next.IsZero() && !next.After(now) {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
	case repeatInterval:
		if !cur.At.IsZero() && !cur.At.After(now) {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
	}
	return scheduledDispatchPlan{run: true, task: cur}, nil
}

// restoreUnclaimedScheduledDispatch handles an unclaimed pending dispatch during startup recovery before scheduleLoop
// runs runDue. Drops and skips settle synchronously so scheduleLoop sees the final state immediately; dispatches run
// asynchronously because assistant.tasks already holds StartedAt and will not double-fire them.
func (s *Service) restoreUnclaimedScheduledDispatch(ctx context.Context, w delayedWait) bool {
	if w.Dispatch == nil {
		return true
	}
	now := s.scheduleNow()
	if w.At.After(now) {
		go s.runScheduledDispatch(ctx, w, Task{}, true)
		return true
	}
	plan, err := s.scheduledDispatchDecision(ctx, w, now)
	if err != nil {
		s.logf("restore pending scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if plan.run {
		s.sched.startInflight()
		go func() {
			defer s.sched.endInflight()
			s.runScheduledDispatch(ctx, w, plan.task, true)
		}()
		return true
	}
	token := randomHex(16)
	claimed, ok, err := s.claimDelayedWait(ctx, w.ID, token, now)
	if err != nil {
		s.logf("claim pending scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if !ok {
		return true
	}
	plan, err = s.scheduledDispatchDecision(ctx, claimed, s.scheduleNow())
	if err != nil {
		_, _ = s.releaseDelayedWait(context.Background(), claimed.ID, token, delayedWaitRetryAt())
		s.logf("revalidate pending scheduled dispatch %s: %v", claimed.ID, err)
		return false
	}
	switch {
	case plan.run:
		s.sched.startInflight()
		go func() {
			defer s.sched.endInflight()
			s.dispatchClaimedScheduledRun(plan.task, claimed, token, true)
		}()
		return true
	case plan.skip:
		if err := s.recordScheduledDispatchSkip(ctx, plan.task, claimed, plan.skipReason, plan.skipEnded); err != nil {
			_, _ = s.releaseDelayedWait(context.Background(), claimed.ID, token, delayedWaitRetryAt())
			s.logf("record skipped scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		if err := s.completeDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("finish skipped scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		return true
	default:
		if err := s.completeDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("drop pending scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		return true
	}
}

// runScheduledDispatch claims and dispatches one pending scheduled run, preserving at-most-once semantics.
func (s *Service) runScheduledDispatch(ctx context.Context, w delayedWait, taskHint Task, restored bool) {
	if w.Dispatch == nil {
		return
	}
	if restored && !scheduledrun.WaitForDeadline(ctx, w.At) {
		return
	}
	if ctx.Err() != nil || s.stopping.Load() {
		return
	}
	if !restored {
		token := randomHex(16)
		claimNow := s.scheduleNow().UTC()
		if w.At.After(claimNow) {
			claimNow = w.At
		}
		claimed, ok, err := s.claimDelayedWait(ctx, w.ID, token, claimNow)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.rearmScheduledDispatch(ctx, w, err)
			return
		}
		if !ok {
			return
		}
		s.dispatchClaimedScheduledRun(taskHint, claimed, token, false)
		return
	}

	if _, err := s.scheduledDispatchDecision(ctx, w, s.scheduleNow()); err != nil {
		s.rearmScheduledDispatch(ctx, w, err)
		return
	}
	token := randomHex(16)
	claimed, ok, err := s.claimDelayedWait(ctx, w.ID, token, s.scheduleNow())
	if err != nil {
		s.rearmScheduledDispatch(ctx, w, err)
		return
	}
	if !ok {
		return
	}
	plan, err := s.scheduledDispatchDecision(ctx, claimed, s.scheduleNow())
	if err != nil {
		s.releaseScheduledDispatch(ctx, claimed, token)
		return
	}
	switch {
	case plan.run:
		s.dispatchClaimedScheduledRun(plan.task, claimed, token, true)
	case plan.skip:
		if err := s.recordScheduledDispatchSkip(ctx, plan.task, claimed, plan.skipReason, plan.skipEnded); err != nil {
			s.releaseScheduledDispatch(ctx, claimed, token)
			return
		}
		if err := s.completeDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("finish skipped scheduled dispatch %s: %v", claimed.ID, err)
		}
	default:
		if err := s.completeDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("drop scheduled dispatch %s: %v", claimed.ID, err)
		}
	}
}

func (s *Service) dispatchClaimedScheduledRun(cur Task, w delayedWait, token string, restored bool) {
	d := w.Dispatch
	runNow := d.StartedAt
	if restored {
		if now := s.scheduleNow().UTC(); now.After(runNow) {
			runNow = now
		}
	}
	tracker := &scheduledDispatchTracker{waitID: w.ID, token: token}
	_, _ = s.runTaskTracked(cur, d.Due, runNow, false, false, tracker)
	if !tracker.watching {
		if err := s.completeDelayedWait(context.Background(), w.ID, token); err != nil {
			s.logf("finish scheduled dispatch %s: %v", w.ID, err)
		}
	}
}

func (s *Service) releaseScheduledDispatch(ctx context.Context, w delayedWait, token string) {
	if ctx.Err() != nil {
		return
	}
	nextAt := delayedWaitRetryAt()
	released, err := s.releaseDelayedWait(ctx, w.ID, token, nextAt)
	if err != nil {
		s.logf("retain scheduled dispatch %s: %v", w.ID, err)
		time.AfterFunc(delayedWaitRecoveryDelay, func() { s.releaseScheduledDispatch(db.Background(s.runCtx()), w, token) })
		return
	}
	if released {
		w.Claim, w.At = "", nextAt
		go s.runScheduledDispatch(ctx, w, Task{}, true)
	}
}

func (s *Service) rearmScheduledDispatch(ctx context.Context, w delayedWait, why error) {
	if ctx.Err() != nil {
		return
	}
	s.logf("scheduled dispatch %s: %v", w.ID, why)
	nextAt := delayedWaitRetryAt()
	rescheduled, err := s.rescheduleDelayedWait(ctx, w, nextAt, false)
	if err != nil {
		s.logf("rearm scheduled dispatch %s: %v", w.ID, err)
		time.AfterFunc(delayedWaitRecoveryDelay, func() { s.rearmScheduledDispatch(db.Background(s.runCtx()), w, why) })
		return
	}
	if !rescheduled {
		return
	}
	w.At = nextAt
	go s.runScheduledDispatch(ctx, w, Task{}, true)
}

func (s *Service) recordScheduledDispatchSkip(ctx context.Context, cur Task, w delayedWait, reason string, ended bool) error {
	d := w.Dispatch
	at := s.scheduleNow().UTC()
	if at.Before(d.StartedAt) {
		at = d.StartedAt
	}
	due := d.Due
	if ended && !cur.Until.IsZero() {
		due = cur.Until.UTC()
	}
	run := ScheduleRun{
		ID:     "run_" + w.ID,
		Kind:   cur.kind(),
		RefID:  cur.ID,
		Title:  cur.label(),
		Due:    due,
		At:     at,
		Status: runSkipped,
		Error:  reason,
		Ended:  ended,
		of:     d.StartedAt,
	}
	_, err := s.recordRecoveredDispatchRun(ctx, run, ended)
	return err
}

// recordRecoveredDispatchRun persists a recovered skip or delivery_unknown outcome idempotently by run.ID, returning
// an error if either assistant.tasks or assistant.runs could not be persisted so recovery retries cleanly.
func (s *Service) recordRecoveredDispatchRun(ctx context.Context, r ScheduleRun, disableTask bool) (bool, error) {
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(sc.runs, func(x ScheduleRun) bool { return x.ID == r.ID })
	wasOK := false
	if i < 0 {
		sc.runs = append(sc.runs, r)
		sc.runs = trimRuns(sc.runs, sc.tasks)
		i = len(sc.runs) - 1
	} else {
		wasOK = sc.runs[i].Status == runOK
		sc.runs[i].Status, sc.runs[i].Error = r.Status, r.Error
		if r.DeliveryUnknown {
			sc.runs[i].DeliveryUnknown = true
		}
		if r.Ended {
			sc.runs[i].Ended = true
		}
	}
	if j := sc.indexLocked(r.RefID); j >= 0 && (r.of.IsZero() || !sc.tasks[j].LastRun.After(r.of)) {
		if disableTask {
			sc.tasks[j].Enabled = false
			sc.tasks[j].DisabledAt = r.At.UTC()
		}
		sc.tasks[j].ended(r.Status, r.Error, r.of)
	}
	streakTask, streakN, streak := streakToldLocked(sc, i, wasOK)
	streakRun := sc.runs[i]
	saveErr := s.saveLocked(sc, sc.tasks)
	if s.store() != nil {
		pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := s.saveRunsLocked(pctx, sc); err != nil {
			s.logf("save schedule runs: %v", err)
			if saveErr == nil {
				saveErr = err
			}
		}
		cancel()
	}
	sc.mu.Unlock()
	s.snapshotOld()
	s.broadcastSchedule()
	if saveErr != nil {
		return false, saveErr
	}
	return streak && s.pushStreak(streakTask, streakN, streakRun), nil
}

// recoverClaimedScheduledDispatch handles a dispatch that was claimed by an earlier manager before a restart. If
// assistant.runs already holds the occurrence, it either rebuilds the watcher (active ok run) or clears the wait
// (already terminal). Otherwise delivery is uncertain: it fences the claim, records delivery_unknown, notifies, and
// never sends again.
func (s *Service) recoverClaimedScheduledDispatch(ctx context.Context, w delayedWait) bool {
	d := w.Dispatch
	if d == nil {
		return true
	}
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		s.logf("recover claimed scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	existing, foundRun := findScheduledOccurrenceRun(sc.runs, d)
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
				s.logf("upgrade scheduled dispatch %s to watching: %v", w.ID, err)
				return false
			}
			if !upgraded {
				return true
			}
			return s.recoverScheduledDispatchWatch(ctx, updated)
		}
		if err := s.completeDelayedWait(context.Background(), w.ID, w.Claim); err != nil {
			s.logf("clear already-recorded scheduled dispatch %s: %v", w.ID, err)
			return false
		}
		return true
	}

	found, err := s.markScheduledDispatchUnknown(ctx, w.ID, w.Claim)
	if err != nil {
		s.logf("fence unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if !found {
		return true
	}
	return s.recoverUnknownScheduledDispatch(ctx, w)
}

func (s *Service) recoverUnknownScheduledDispatch(ctx context.Context, w delayedWait) bool {
	d := w.Dispatch
	if d == nil {
		return true
	}
	task := Task{
		ID:        d.TaskID,
		Title:     d.Title,
		Repeat:    d.Repeat,
		MachineID: d.MachineID,
		SessionID: d.SessionID,
		Space:     d.Space,
		Facts:     d.Facts,
		Report:    d.Report,
		PageID:    d.PageID,
	}
	if sc, err := s.lockedSchedule(ctx); err == nil {
		if i := sc.indexLocked(d.TaskID); i >= 0 {
			task = sc.tasks[i]
		}
		sc.mu.Unlock()
	}
	body := i18n.T(s.lang(ctx), "assistant-schedule.dispatch_unknown")
	at := s.scheduleNow().UTC()
	if at.Before(d.StartedAt) {
		at = d.StartedAt
	}
	run := ScheduleRun{
		ID:              "run_" + w.ID,
		Kind:            d.Kind,
		RefID:           d.TaskID,
		Title:           task.label(),
		Due:             d.Due,
		At:              at,
		Status:          runFailed,
		Error:           body,
		DeliveryUnknown: true,
		of:              d.StartedAt,
	}
	streak, err := s.recordRecoveredDispatchRun(ctx, run, false)
	if err != nil {
		s.logf("record unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if task.PageID != "" {
		s.viewsComp().PageChanged(task.PageID, views.PageStatus)
	} else if !streak {
		s.notifyScheduleFailed(ctx, task, run, nil, body)
	}
	if err := s.finishUnknownScheduledDispatch(context.Background(), w.ID, w.Claim); err != nil {
		s.logf("finish unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	return true
}

// recoverScheduledDispatchWatch rebuilds watchScheduledRun for a delivered scheduled run whose watcher was interrupted
// by a manager restart, or cleans up the watch record if the run already finished or expired.
func (s *Service) recoverScheduledDispatchWatch(ctx context.Context, w delayedWait) bool {
	d := w.Dispatch
	if d == nil || d.RunID == "" {
		return true
	}
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		s.logf("recover scheduled watcher %s: %v", w.ID, err)
		return false
	}
	var run ScheduleRun
	runFound := false
	if idx := slices.IndexFunc(sc.runs, func(r ScheduleRun) bool { return r.ID == d.RunID }); idx >= 0 {
		run = sc.runs[idx]
		runFound = true
	}
	task := Task{
		ID:        d.TaskID,
		Title:     d.Title,
		Repeat:    d.Repeat,
		MachineID: d.MachineID,
		SessionID: d.SessionID,
		Space:     d.Space,
		Facts:     d.Facts,
		Report:    d.Report,
		PageID:    d.PageID,
	}
	if idx := sc.indexLocked(d.TaskID); idx >= 0 {
		task = sc.tasks[idx]
	}
	sc.mu.Unlock()

	if runFound && run.Status != runOK {
		if err := s.completeScheduledDispatchWatch(context.Background(), w.ID, w.Claim, d.RunID); err != nil {
			s.logf("clear completed scheduled watcher %s: %v", w.ID, err)
			return false
		}
		return true
	}
	if !runFound {
		run = ScheduleRun{
			ID:           d.RunID,
			Kind:         d.Kind,
			RefID:        d.TaskID,
			Title:        task.label(),
			Due:          d.Due,
			At:           d.RunAt,
			Status:       runOK,
			MachineID:    d.RunMachineID,
			SessionID:    d.RunSessionID,
			Conversation: d.RunConversation,
			of:           d.RunOf,
		}
	} else {
		run.of = d.RunOf
	}
	if w.Kind == delayedScheduledRetry {
		run.Retried = true
	}
	run.noticeOrigin = failureNoticeOrigin{MachineID: d.MachineID, SessionID: d.SessionID}
	run.noticeOriginSet = true
	task.promptRunID = d.PromptRunID
	task.quietOK = d.QuietOK

	dev := Device{ID: run.MachineID, Name: d.RunMachineName}
	if m, ok := s.device(ctx, run.MachineID); ok {
		dev = m
	}
	remaining := runWatchTimeout
	if !run.At.IsZero() {
		remaining = runWatchTimeout - s.scheduleNow().Sub(run.At)
	}
	if remaining <= 0 || run.MachineID == "" || run.SessionID == "" {
		if err := s.recordScheduledWatchUnknown(ctx, task, run, &dev); err != nil {
			s.logf("record expired scheduled watcher %s: %v", w.ID, err)
			return false
		}
		if err := s.completeScheduledDispatchWatch(context.Background(), w.ID, w.Claim, run.ID); err != nil {
			s.logf("clear expired scheduled watcher %s: %v", w.ID, err)
			return false
		}
		return true
	}
	if d.StateRunKey != "" && task.Repeat != repeatOnce && task.StateNote.revision() == d.StateRevision {
		openedAt := run.At
		if openedAt.IsZero() {
			openedAt = s.scheduleNow()
		}
		s.restoreTaskStateDraft(d.StateRunKey, openedAt)
		task.stateRunKey = d.StateRunKey
	}
	go s.watchScheduledRun(run, task, dev, scheduledRunWatch{
		waitID:  w.ID,
		token:   w.Claim,
		rebuilt: true,
		timeout: remaining,
	})
	return true
}
