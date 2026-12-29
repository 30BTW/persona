package schedule

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const (
	admissionTimeout      = 5 * time.Second
	dispatchSweepInterval = 30 * time.Second
	dispatchGrace         = time.Minute
	dispatchSweepLimit    = 16
)

// Only the batch write can lose its commit acknowledgement. A failed read,
// rejected revision or known rollback leaves the next tick in charge.
type uncertainAdmission struct {
	cause  error
	before map[string]int64
	epoch  int64
}

func (e *uncertainAdmission) Error() string { return e.cause.Error() }
func (e *uncertainAdmission) Unwrap() error { return e.cause }

func (w DelayedWait) samePendingDispatch(other DelayedWait) bool {
	a, b := w.Dispatch, other.Dispatch
	return other.Kind == DelayedScheduledDispatch && w.ID == other.ID && a != nil && b != nil &&
		b.RunID == "" && a.TaskID == b.TaskID && a.RunManual == b.RunManual &&
		a.Due.Equal(b.Due) && a.StartedAt.Equal(b.StartedAt)
}

func (c *Component) reconcileAdmission(ctx context.Context, attempt *uncertainAdmission, pending []DelayedWait, skipped []ScheduleRun) {
	wanted := make(map[string]DelayedWait, len(pending))
	for _, w := range pending {
		wanted[w.ID] = w
	}
	ready, err := c.readPendingDispatches(ctx, attempt, wanted)
	if err != nil {
		c.logf("schedule_admission outcome=unverified tasks_rev=%d waits_rev=%d pending=%d write_error=%v read_error=%v",
			attempt.before[TasksKey], attempt.before[DelayedWaitsKey], len(pending), attempt.cause, err)
		return
	}
	c.logf("schedule_admission outcome=confirmed pending=%d ready=%d write_error=%v", len(pending), len(ready), attempt.cause)
	for _, r := range skipped {
		c.RecordRun(r)
	}
	c.host.SnapshotOld()
	c.BroadcastSchedule()
	c.resumePendingDispatches(ctx, ready)
}

// Startup owns watch and claim recovery. During normal operation even a very
// old claim may still be active, so only consider overdue unclaimed work.
func (c *Component) sweepPendingDispatches(ctx context.Context) {
	if !c.delayedRestoredDone.Load() || ctx.Err() != nil || c.host.IsStopping() ||
		schedulesPaused(ctx, c.host) || c.host.Hello(ctx).Assistant.Standby {
		return
	}
	ready, err := c.readPendingDispatches(ctx, nil, nil)
	if err != nil {
		c.logf("schedule_dispatch_sweep outcome=unverified error=%v", err)
		return
	}
	c.resumePendingDispatches(ctx, ready)
}

func (c *Component) resumePendingDispatches(ctx context.Context, ready []DelayedWait) {
	if len(ready) == 0 || ctx.Err() != nil || c.host.IsStopping() || schedulesPaused(ctx, c.host) || c.host.Hello(ctx).Assistant.Standby {
		return
	}
	for _, w := range ready {
		c.sched.startInflight()
		go func() {
			defer c.sched.endInflight()
			// Already due. The claim rechecks identity and readiness, then the
			// restored path evaluates the window at the current clock.
			_, _ = c.claimScheduledDispatch(ctx, w, true, false)
		}()
	}
}

// Read outside both scheduler locks. An expected-only comparison checks the
// writer lease and fences a torn snapshot without updating any settings.
func (c *Component) readPendingDispatches(parent context.Context, attempt *uncertainAdmission, wanted map[string]DelayedWait) ([]DelayedWait, error) {
	ctx, cancel := context.WithTimeout(parent, admissionTimeout)
	defer cancel()
	store := c.store()
	cas, ok := store.(admissionStore)
	if !ok {
		if attempt != nil {
			return nil, ErrScheduleUnavailable
		}
		return nil, nil
	}
	epoch := writerEpoch(store)
	if attempt != nil && attempt.epoch != epoch || !c.currentWriter() {
		return nil, db.ErrWriterLeaseLost
	}
	var doc DelayedWaitDoc
	waitsRev, _, err := cas.SettingWithRevision(ctx, DelayedWaitsKey, &doc)
	if err != nil {
		return nil, err
	}
	ready := doc.pendingDispatches(c.scheduleNow(), wanted)
	if attempt == nil {
		if len(ready) == 0 {
			return nil, nil
		}
		if err := c.ScheduleReadable(ctx); err != nil {
			return nil, err
		}
	}
	var tasks []Task
	tasksRev, found, err := cas.SettingWithRevision(ctx, TasksKey, &tasks)
	if err != nil {
		return nil, err
	}
	if !found || tasks == nil {
		return nil, ErrScheduleUnavailable
	}
	var runs []ScheduleRun
	runsRev, _, err := cas.SettingWithRevision(ctx, RunsKey, &runs)
	if err != nil {
		return nil, err
	}
	revs := map[string]int64{TasksKey: tasksRev, DelayedWaitsKey: waitsRev, RunsKey: runsRev}
	_, valid, err := cas.CompareSettingsRevisions(ctx, revs, nil)
	if err != nil {
		return nil, err
	}
	if !valid {
		return nil, ErrScheduleCASConflict
	}
	if attempt != nil {
		for key, before := range attempt.before {
			if revs[key] <= before {
				return nil, errors.New("admission revision did not advance")
			}
		}
		// Only the cursor and wait together prove admission. The regular
		// post-claim decision repeats these checks against live state.
		matched := ready[:0]
		for _, w := range ready {
			d := w.Dispatch
			if _, recorded := findScheduledOccurrenceRun(runs, d); recorded {
				continue
			}
			for _, task := range tasks {
				if task.ID == d.TaskID && task.LastRun.Equal(d.StartedAt) {
					matched = append(matched, w)
					break
				}
			}
		}
		ready = matched
		if len(ready) == 0 {
			return nil, errors.New("no matching pending occurrence")
		}
	}
	sc := &c.sched
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if epoch != sc.writerEpoch || epoch != writerEpoch(c.store()) {
		return nil, db.ErrWriterLeaseLost
	}
	if sc.tasksRev > tasksRev || sc.runsRev > runsRev {
		return nil, ErrScheduleCASConflict
	}
	sc.Loaded = true
	if tasksRev > sc.tasksRev {
		sc.tasksRev = tasksRev
		sc.acceptTasks(tasks)
	}
	if runsRev > sc.runsRev {
		live := mergeRunsDelta(sc.persistedRuns, sc.Runs, runs, sc.Tasks)
		preserveTransientRunFields(live, sc.Runs)
		sc.Runs, sc.persistedRuns, sc.persistedRunsLoaded, sc.runsRev = live, runs, true, runsRev
	}
	return ready, nil
}

func (doc DelayedWaitDoc) pendingDispatches(now time.Time, wanted map[string]DelayedWait) []DelayedWait {
	var ready []DelayedWait
	for _, w := range doc.Waits {
		d := w.Dispatch
		if w.Kind != DelayedScheduledDispatch || w.ID == "" || w.Unknown || w.Claim != "" ||
			d == nil || d.RunID != "" || d.StartedAt.IsZero() || d.StartedAt.After(now) || d.Due.After(now) || w.At.After(now) {
			continue
		}
		if wanted != nil {
			if !wanted[w.ID].samePendingDispatch(w) {
				continue
			}
		} else if w.At.After(now.Add(-dispatchGrace)) || d.StartedAt.After(now.Add(-dispatchGrace)) {
			continue
		}
		ready = append(ready, w)
		if wanted == nil && len(ready) == dispatchSweepLimit {
			break
		}
	}
	return ready
}
