package schedule

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ScheduledRunDispatch is the durable dispatch/watch identity for an initial scheduled run or an automatic retry.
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
type ScheduledRunDispatch struct {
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

	// BusySince is when the current busy-defer window started (the first confirmed busy refusal of this occurrence);
	// BusyAttempts counts the busy re-probes. Both are additive optional JSON fields: older managers ignore them and
	// there is no DB migration (the dispatch document lives in the settings CAS store).
	BusySince    time.Time `json:"busy_since,omitzero"`
	BusyAttempts int       `json:"busy_attempts,omitempty"`
}

func (d *ScheduledRunDispatch) SetWatching(run ScheduleRun, machineName, promptRunID string, quietOK bool, stateRunKey string, stateRevision uint64) {
	d.RunID = run.ID
	d.RunAt = run.At.UTC()
	d.RunOf = run.Of.UTC()
	d.RunMachineID = run.MachineID
	d.RunMachineName = machineName
	d.RunSessionID = run.SessionID
	d.RunConversation = run.Conversation
	d.PromptRunID = promptRunID
	d.QuietOK = quietOK
	d.StateRunKey = stateRunKey
	d.StateRevision = stateRevision
}

// ScheduledRunWatch carries in-memory tracking options for an active or rebuilt watchScheduledRun goroutine.
type ScheduledRunWatch struct {
	waitID   string
	token    string
	rebuilt  bool
	Timeout  time.Duration `json:"-"`
	baseline scheduledrun.Baseline
}

// scheduledDispatchTracker links an in-flight runTaskTracked call to its claimed delayed_waits entry.
type scheduledDispatchTracker struct {
	waitID   string
	token    string
	watching bool
	baseline scheduledrun.Baseline
	// onceID is the deterministic node idempotency key for this occurrence, derived from the persisted dispatch's
	// due/startedAt so busy retries and a manager restart redeliver under the same key. Empty for direct RunTask
	// calls, which derive the key from their due/now arguments.
	onceID string
	// busyDeferrable marks the DelayedScheduledDispatch path (dispatchClaimedScheduledRun); the usage-limit retry
	// tracker has its own recovery and must not take the busy-defer branch.
	busyDeferrable bool
	// busyDeferred is set when the send ended in a confirmed-undelivered busy refusal; the remaining fields carry
	// the refusal and its target for the durable release/re-arm.
	busyDeferred bool
	busyErr      error
	busyMachine  string
	busySession  string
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

func NewScheduledDispatchWait(t Task, due, startedAt, readyAt time.Time) DelayedWait {
	return DelayedWait{
		ID:   scheduledrun.DispatchWaitID(t.ID, due, startedAt),
		Kind: DelayedScheduledDispatch,
		At:   readyAt.UTC(),
		Dispatch: &ScheduledRunDispatch{
			TaskID:    t.ID,
			Kind:      t.Kind(),
			Repeat:    t.Repeat,
			Title:     t.Label(),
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

func (s *Component) scheduleNow() time.Time {
	if s.sched.now != nil {
		return s.sched.now()
	}
	return time.Now()
}

func findScheduledOccurrenceRun(runs []ScheduleRun, d *ScheduledRunDispatch) (ScheduleRun, bool) {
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
func (s *Component) scheduledDispatchDecision(ctx context.Context, w DelayedWait, now time.Time) (scheduledDispatchPlan, error) {
	d := w.Dispatch
	if d == nil {
		return scheduledDispatchPlan{}, nil
	}
	loc := s.location(ctx)
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		return scheduledDispatchPlan{}, err
	}
	var cur Task
	i := sc.IndexLocked(d.TaskID)
	found := i >= 0
	if found {
		cur = sc.Tasks[i]
	}
	_, recorded := findScheduledOccurrenceRun(sc.Runs, d)
	sc.Mu.Unlock()

	if !found || recorded {
		return scheduledDispatchPlan{}, nil
	}
	if !cur.LastRun.Equal(d.StartedAt) {
		// Before StartedAt: crash happened before assistant.tasks persisted started(now), so runDue still owns it.
		// After StartedAt: a newer run already started since this occurrence.
		return scheduledDispatchPlan{}, nil
	}
	if cur.Repeat == RepeatOnce {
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
	case RepeatDaily, RepeatCron:
		if now.Sub(d.Due) >= dailyCatchUp {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
		if next := cur.Next(d.StartedAt, loc); !next.IsZero() && !next.After(now) {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
	case RepeatInterval:
		if !cur.At.IsZero() && !cur.At.After(now) {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
	}
	return scheduledDispatchPlan{run: true, task: cur}, nil
}

// restoreUnclaimedScheduledDispatch handles an unclaimed pending dispatch during startup recovery before scheduleLoop
// runs runDue. Drops and skips settle synchronously so scheduleLoop sees the final state immediately; dispatches run
// asynchronously because assistant.tasks already holds StartedAt and will not double-fire them.
func (s *Component) restoreUnclaimedScheduledDispatch(ctx context.Context, w DelayedWait) bool {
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
	claimed, ok, err := s.ClaimDelayedWait(ctx, w.ID, token, now)
	if err != nil {
		s.logf("claim pending scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if !ok {
		return true
	}
	plan, err = s.scheduledDispatchDecision(ctx, claimed, s.scheduleNow())
	if err != nil {
		_, _ = s.releaseDelayedWait(context.Background(), claimed.ID, token, DelayedWaitRetryAt())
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
			_, _ = s.releaseDelayedWait(context.Background(), claimed.ID, token, DelayedWaitRetryAt())
			s.logf("record skipped scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		if err := s.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("finish skipped scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		return true
	default:
		if err := s.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("drop pending scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		return true
	}
}

// runScheduledDispatch claims and dispatches one pending scheduled run, preserving at-most-once semantics.
func (s *Component) runScheduledDispatch(ctx context.Context, w DelayedWait, taskHint Task, restored bool) {
	if w.Dispatch == nil {
		return
	}
	if restored && !scheduledrun.WaitForDeadline(ctx, w.At) {
		return
	}
	if ctx.Err() != nil || s.host.IsStopping() {
		return
	}
	if !restored {
		token := randomHex(16)
		claimNow := s.scheduleNow().UTC()
		if w.At.After(claimNow) {
			claimNow = w.At
		}
		claimed, ok, err := s.ClaimDelayedWait(ctx, w.ID, token, claimNow)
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
	claimed, ok, err := s.ClaimDelayedWait(ctx, w.ID, token, s.scheduleNow())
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
		if err := s.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("finish skipped scheduled dispatch %s: %v", claimed.ID, err)
		}
	default:
		if err := s.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("drop scheduled dispatch %s: %v", claimed.ID, err)
		}
	}
}

func (s *Component) dispatchClaimedScheduledRun(cur Task, w DelayedWait, token string, restored bool) {
	d := w.Dispatch
	runNow := d.StartedAt
	if restored {
		if now := s.scheduleNow().UTC(); now.After(runNow) {
			runNow = now
		}
	}
	tracker := &scheduledDispatchTracker{
		waitID:         w.ID,
		token:          token,
		busyDeferrable: true,
		onceID:         scheduledrun.DispatchOnceID(d.TaskID, d.Due, d.StartedAt),
	}
	_, _ = s.runTaskTracked(cur, d.Due, runNow, false, false, tracker)
	if tracker.busyDeferred {
		// The claim is released back to pending with busy backoff (or the occurrence is settled at budget); the
		// wait must NOT be completed here.
		s.deferBusyScheduledDispatch(context.Background(), cur, w, token, tracker.busyErr, tracker.busyMachine, tracker.busySession)
		return
	}
	if !tracker.watching {
		if err := s.CompleteDelayedWait(context.Background(), w.ID, token); err != nil {
			s.logf("finish scheduled dispatch %s: %v", w.ID, err)
		}
	}
}

func (s *Component) releaseScheduledDispatch(ctx context.Context, w DelayedWait, token string) {
	if ctx.Err() != nil || s.host.IsStopping() {
		return
	}
	nextAt := s.delayedWaitRetryAt()
	released, err := s.releaseDelayedWait(ctx, w.ID, token, nextAt)
	if err != nil {
		s.logf("retain scheduled dispatch %s: %v", w.ID, err)
		time.AfterFunc(s.RecoveryDelay(), func() { s.releaseScheduledDispatch(db.Background(s.host.RunCtx()), w, token) })
		return
	}
	if released {
		w.Claim, w.At = "", nextAt
		go s.runScheduledDispatch(ctx, w, Task{}, true)
	}
}

func (s *Component) rearmScheduledDispatch(ctx context.Context, w DelayedWait, why error) {
	if ctx.Err() != nil || s.host.IsStopping() {
		return
	}
	s.logf("scheduled dispatch %s: %v", w.ID, why)
	nextAt := s.delayedWaitRetryAt()
	rescheduled, err := s.RescheduleDelayedWait(ctx, w, nextAt, false)
	if err != nil {
		s.logf("rearm scheduled dispatch %s: %v", w.ID, err)
		time.AfterFunc(s.RecoveryDelay(), func() { s.rearmScheduledDispatch(db.Background(s.host.RunCtx()), w, why) })
		return
	}
	if !rescheduled {
		return
	}
	w.At = nextAt
	go s.runScheduledDispatch(ctx, w, Task{}, true)
}

func (s *Component) recordScheduledDispatchSkip(ctx context.Context, cur Task, w DelayedWait, reason string, ended bool) error {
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
		Kind:   cur.Kind(),
		RefID:  cur.ID,
		Title:  cur.Label(),
		Due:    due,
		At:     at,
		Status: RunSkipped,
		Error:  reason,
		Ended:  ended,
		Of:     d.StartedAt,
	}
	_, err := s.recordRecoveredDispatchRun(ctx, run, ended)
	return err
}

// recordRecoveredDispatchRun persists a recovered skip or delivery_unknown outcome idempotently by run.ID, returning
// an error if either assistant.tasks or assistant.runs could not be persisted so recovery retries cleanly.
func (s *Component) recordRecoveredDispatchRun(ctx context.Context, r ScheduleRun, disableTask bool) (bool, error) {
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(sc.Runs, func(x ScheduleRun) bool { return x.ID == r.ID })
	wasOK := false
	if i < 0 {
		sc.Runs = append(sc.Runs, r)
		sc.Runs = trimRuns(sc.Runs, sc.Tasks)
		i = len(sc.Runs) - 1
	} else {
		wasOK = sc.Runs[i].Status == RunOK
		sc.Runs[i].Status, sc.Runs[i].Error = r.Status, r.Error
		if r.DeliveryUnknown {
			sc.Runs[i].DeliveryUnknown = true
		}
		if r.Ended {
			sc.Runs[i].Ended = true
		}
	}
	if j := sc.IndexLocked(r.RefID); j >= 0 && (r.Of.IsZero() || !sc.Tasks[j].LastRun.After(r.Of)) {
		if disableTask {
			sc.Tasks[j].Enabled = false
			sc.Tasks[j].DisabledAt = r.At.UTC()
		}
		sc.Tasks[j].ended(r.Status, r.Error, r.Of)
	}
	streakTask, streakN, streak := StreakToldLocked(sc, i, wasOK)
	streakRun := sc.Runs[i]
	saveErr := s.SaveLocked(sc, sc.Tasks)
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
	sc.Mu.Unlock()
	s.host.SnapshotOld()
	s.BroadcastSchedule()
	if saveErr != nil {
		return false, saveErr
	}
	return streak && s.PushStreak(streakTask, streakN, streakRun), nil
}

// recoverClaimedScheduledDispatch handles a dispatch that was claimed by an earlier manager before a restart. If
// assistant.runs already holds the occurrence, it either rebuilds the watcher (active ok run) or clears the wait
// (already terminal). Otherwise delivery is uncertain: it fences the claim, records delivery_unknown, notifies, and
// never sends again.
func (s *Component) recoverClaimedScheduledDispatch(ctx context.Context, w DelayedWait) bool {
	d := w.Dispatch
	if d == nil {
		return true
	}
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		s.logf("recover claimed scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	existing, foundRun := findScheduledOccurrenceRun(sc.Runs, d)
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
				s.logf("upgrade scheduled dispatch %s to watching: %v", w.ID, err)
				return false
			}
			if !upgraded {
				return true
			}
			return s.recoverScheduledDispatchWatch(ctx, updated)
		}
		if err := s.CompleteDelayedWait(context.Background(), w.ID, w.Claim); err != nil {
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

func (s *Component) recoverUnknownScheduledDispatch(ctx context.Context, w DelayedWait) bool {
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
	if sc, err := s.LockedSchedule(ctx); err == nil {
		if i := sc.IndexLocked(d.TaskID); i >= 0 {
			task = sc.Tasks[i]
		}
		sc.Mu.Unlock()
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
		Title:           task.Label(),
		Due:             d.Due,
		At:              at,
		Status:          RunFailed,
		Error:           body,
		DeliveryUnknown: true,
		Of:              d.StartedAt,
	}
	streak, err := s.recordRecoveredDispatchRun(ctx, run, false)
	if err != nil {
		s.logf("record unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if task.PageID != "" {
		s.host.PageStatusChanged(task.PageID)
	} else if !streak {
		s.NotifyScheduleFailed(ctx, task, run, nil, body)
	}
	if err := s.finishUnknownScheduledDispatch(context.Background(), w.ID, w.Claim); err != nil {
		s.logf("finish unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	return true
}

// recoverScheduledDispatchWatch rebuilds watchScheduledRun for a delivered scheduled run whose watcher was interrupted
// by a manager restart, or cleans up the watch record if the run already finished or expired.
func (s *Component) recoverScheduledDispatchWatch(ctx context.Context, w DelayedWait) bool {
	d := w.Dispatch
	if d == nil || d.RunID == "" {
		return true
	}
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		s.logf("recover scheduled watcher %s: %v", w.ID, err)
		return false
	}
	var run ScheduleRun
	runFound := false
	if idx := slices.IndexFunc(sc.Runs, func(r ScheduleRun) bool { return r.ID == d.RunID }); idx >= 0 {
		run = sc.Runs[idx]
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
	if idx := sc.IndexLocked(d.TaskID); idx >= 0 {
		task = sc.Tasks[idx]
	}
	sc.Mu.Unlock()

	if runFound && run.Status != RunOK {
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
			Title:        task.Label(),
			Due:          d.Due,
			At:           d.RunAt,
			Status:       RunOK,
			MachineID:    d.RunMachineID,
			SessionID:    d.RunSessionID,
			Conversation: d.RunConversation,
			Of:           d.RunOf,
		}
	} else {
		run.Of = d.RunOf
	}
	if w.Kind == DelayedScheduledRetry {
		run.Retried = true
	}
	run.NoticeOrigin = failureNoticeOrigin{MachineID: d.MachineID, SessionID: d.SessionID}
	run.NoticeOriginSet = true
	task.promptRunID = d.PromptRunID
	task.QuietOK = d.QuietOK

	dev := assistantwire.Device{ID: run.MachineID, Name: d.RunMachineName}
	if m, ok := s.host.Device(ctx, run.MachineID); ok {
		dev = m
	}
	remaining := RunWatchTimeout
	if !run.At.IsZero() {
		remaining = RunWatchTimeout - s.scheduleNow().Sub(run.At)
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
	openedAt := run.At
	if openedAt.IsZero() {
		openedAt = s.scheduleNow()
	}
	// Restore the in-memory live round with an empty grant basis so schedule_run_quiet and owner-subscribed
	// notify_user recognize the surviving turn across a restart while task_plan still asks for approval.
	s.NoteRound(run.MachineID, run.SessionID, task.ID, "", openedAt)
	if d.StateRunKey != "" && task.Repeat != RepeatOnce && task.StateNote.Rev() == d.StateRevision {
		s.restoreTaskStateDraft(d.StateRunKey, openedAt)
		task.StateRunKey = d.StateRunKey
	}
	go s.WatchScheduledRun(run, task, dev, ScheduledRunWatch{
		waitID:  w.ID,
		token:   w.Claim,
		rebuilt: true,
		Timeout: remaining,
	})
	return true
}
