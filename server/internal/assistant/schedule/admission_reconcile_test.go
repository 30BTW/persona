package schedule

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Intercept just the admission transaction. Claims and the final send fence
// still use the ordinary store, including document and row revisions.
type admissionFaultStore struct {
	*casTestStore
	beforeFence func()
	fault       func(context.Context, map[string]int64, map[string]any) error
	readback    func(context.Context) error
	epoch       int64
}

func (s *admissionFaultStore) WriterLease() *db.ManagerWriterLease {
	return &db.ManagerWriterLease{Epoch: s.epoch}
}

func (s *admissionFaultStore) CompareSetting(ctx context.Context, key string, rev int64, v any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, err := s.MemStore.CompareSetting(ctx, key, rev, v)
	if saved {
		s.bumpLocked(key)
	}
	return saved, err
}

func (s *admissionFaultStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	if fault := s.fault; values[TasksKey] != nil && values[DelayedWaitsKey] != nil && fault != nil {
		s.fault = nil
		return nil, false, fault(ctx, expected, values)
	}
	if s.beforeFence != nil && len(values) == 0 {
		s.beforeFence()
		s.beforeFence = nil
	}
	return s.casTestStore.CompareSettingsRevisions(ctx, expected, values)
}

func (s *admissionFaultStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	if hook := s.readback; hook != nil && key == DelayedWaitsKey {
		s.readback = nil
		if err := hook(ctx); err != nil {
			return 0, false, err
		}
	}
	return s.casTestStore.SettingWithRevision(ctx, key, out)
}

func admissionFixture(t *testing.T, count int) (*Component, *busyScheduleHost, *admissionFaultStore, time.Time) {
	t.Helper()
	due := time.Now().UTC().Truncate(time.Hour)
	sessions := []proto.Session{
		{MachineID: "mac", SessionID: "chat-a", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle},
		{MachineID: "mac", SessionID: "chat-b", Assistant: true, Status: proto.StatusDone, State: proto.StateIdle},
	}
	c, host, base := newBusyScheduleHarness(t, "daily", sessions...)
	base.SetLocation(time.UTC)
	store := &admissionFaultStore{casTestStore: newCASTestStore(), epoch: 1}
	host.store = store
	// Exercise the real send and finish synchronously without a remote watcher.
	host.sendFn = func(busyCallRecord) error { return errors.New("reply lost after delivery") }
	daily := Task{ID: "daily", Prompt: "Review", Repeat: RepeatDaily, Time: due.Format("15:04"),
		Enabled: true, ArmedAt: due.Add(-time.Hour), MachineID: "mac", SessionID: "chat-a", CreatedBy: "assistant"}
	cron := daily
	cron.ID, cron.Repeat, cron.Time, cron.Cron, cron.SessionID = "cron", RepeatCron, "", "0 * * * *", "chat-b"
	tasks := []Task{daily, cron}[:count]
	host.models = models.New(kernelTaskModels{&busyModelsHost{store: base.MemStore()}, tasks})
	if err := store.PutSetting(t.Context(), TasksKey, tasks); err != nil {
		t.Fatal(err)
	}
	c.sched.Loaded = false
	c.sched.now = func() time.Time { return due }
	c.delayedRestoredDone.Store(true)
	return c, host, store, due
}

func requireWaits(t *testing.T, c *Component, want int) []DelayedWait {
	t.Helper()
	c.sched.Inflight.Wait()
	doc, err := c.ReadDelayedWaits(t.Context())
	if err != nil || len(doc.Waits) != want {
		t.Fatalf("waits = %+v, error = %v, want %d", doc.Waits, err, want)
	}
	return doc.Waits
}

func TestAdmissionCommitDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, host, store, due := admissionFixture(t, 2)
		c.sched.now = time.Now
		checked := false
		store.fault = func(ctx context.Context, expected map[string]int64, values map[string]any) error {
			if _, ok, err := store.casTestStore.CompareSettingsRevisions(ctx, expected, values); !ok || err != nil {
				t.Fatalf("commit = %v, %v", ok, err)
			}
			start := time.Now()
			<-ctx.Done()
			if time.Since(start) != 5*time.Second || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Fatal("missing admission deadline")
			}
			store.readback = func(read context.Context) error {
				if !c.sched.Mu.TryLock() {
					t.Fatal("readback held the schedule lock")
				}
				c.sched.Mu.Unlock()
				if _, ok := read.Deadline(); !ok || read.Err() != nil || read == ctx {
					t.Fatal("readback needs a fresh bounded context")
				}
				checked = true
				return nil
			}
			return ctx.Err()
		}
		c.RunDue(t.Context(), due)
		requireWaits(t, c, 0)
		if !checked || !c.sched.Loaded || c.sched.tasksRev != store.revs[TasksKey] || c.sched.runsRev != store.revs[RunsKey] {
			t.Fatal("committed revisions were not reconciled")
		}
		c.RunDue(t.Context(), time.Now())
		c.sweepPendingDispatches(t.Context())
		requireWaits(t, c, 0)
		sent := map[any]int{}
		for _, call := range host.sendCalls() {
			sent[call.params["session_id"]]++
		}
		if sent["chat-a"] != 1 || sent["chat-b"] != 1 || host.sendCount() != 2 {
			t.Fatalf("sends = %v, runs = %+v", sent, c.sched.Runs)
		}
	})
}

func TestAdmissionRecompute(t *testing.T) {
	for _, outcome := range []string{"rollback", "unchanged", "conflict"} {
		t.Run(outcome, func(t *testing.T) {
			c, host, store, due := admissionFixture(t, 1)
			store.fault = func(context.Context, map[string]int64, map[string]any) error {
				switch outcome {
				case "rollback":
					return &db.SettingsRollbackError{Err: context.DeadlineExceeded}
				case "conflict":
					return nil // saved=false
				default:
					return context.DeadlineExceeded
				}
			}
			c.RunDue(t.Context(), due)
			requireWaits(t, c, 0)
			if host.sendCount() != 0 || c.sched.Loaded || !c.sched.Tasks[0].LastRun.IsZero() {
				t.Fatal("uncommitted occurrence advanced")
			}
			c.RunDue(t.Context(), due)
			requireWaits(t, c, 0)
			if host.sendCount() != 1 {
				t.Fatal("next tick did not recompute the occurrence")
			}
		})
	}
}

func TestAdmissionRecoveryWindow(t *testing.T) {
	for _, elapsed := range []time.Duration{dailyCatchUp - time.Nanosecond, dailyCatchUp, dailyCatchUp + time.Second} {
		t.Run(elapsed.String(), func(t *testing.T) {
			c, host, store, due := admissionFixture(t, 1)
			store.fault = func(ctx context.Context, _ map[string]int64, values map[string]any) error {
				if err := store.PutSettings(ctx, values); err != nil {
					t.Fatal(err)
				}
				c.sched.now = func() time.Time { return due.Add(elapsed) }
				return errors.New("commit acknowledgement lost")
			}
			c.RunDue(t.Context(), due)
			requireWaits(t, c, 0)
			if elapsed < dailyCatchUp {
				if host.sendCount() != 1 {
					t.Fatal("eligible occurrence was lost")
				}
			} else if host.sendCount() != 0 || len(c.sched.Runs) != 1 || c.sched.Runs[0].Status != RunSkipped {
				t.Fatal("expired occurrence did not produce a visible skip")
			}
		})
	}
}

func TestAdmissionSweepAfterReadFailure(t *testing.T) {
	c, host, store, due := admissionFixture(t, 1)
	store.fault = func(ctx context.Context, _ map[string]int64, values map[string]any) error {
		store.readback = func(context.Context) error { return context.DeadlineExceeded }
		if err := store.PutSettings(ctx, values); err != nil {
			t.Fatal(err)
		}
		return context.DeadlineExceeded
	}
	c.RunDue(t.Context(), due)
	wait := requireWaits(t, c, 1)[0]
	active, unknown, watching := wait, wait, wait
	active.ID, active.Claim = "active", "owner"
	unknown.ID, unknown.Unknown = "uncertain", true
	watch := *wait.Dispatch
	watch.RunID = "recorded"
	watching.ID, watching.Dispatch = "watching", &watch
	if err := store.PutSetting(t.Context(), DelayedWaitsKey, DelayedWaitDoc{Waits: []DelayedWait{active, unknown, watching, wait}}); err != nil {
		t.Fatal(err)
	}
	c.sched.now = func() time.Time { return due.Add(dispatchGrace - time.Nanosecond) }
	c.sweepPendingDispatches(t.Context())
	requireWaits(t, c, 4)
	c.sched.now = func() time.Time { return due.Add(dispatchGrace) }
	var workers sync.WaitGroup
	for range 2 {
		workers.Go(func() { c.sweepPendingDispatches(t.Context()) })
	}
	workers.Wait()
	left := requireWaits(t, c, 3)
	if host.sendCount() != 1 || left[0].Claim != active.Claim || left[0].Unknown || !left[1].Unknown || left[2].Dispatch.RunID != watch.RunID {
		t.Fatalf("sends=%d remaining=%+v", host.sendCount(), left)
	}
}

func TestAdmissionRequiresMatchingEvidence(t *testing.T) {
	for _, change := range []string{"cursor", "due", "started", "id", "claimed", "unknown", "recorded", "lease", "revision"} {
		t.Run(change, func(t *testing.T) {
			c, host, store, due := admissionFixture(t, 1)
			store.fault = func(ctx context.Context, _ map[string]int64, values map[string]any) error {
				doc := cloneViaJSON(values[DelayedWaitsKey].(DelayedWaitDoc))
				wait := &doc.Waits[0]
				switch change {
				case "cursor":
					values[TasksKey].([]Task)[0].LastRun = due.Add(time.Second)
				case "due":
					wait.Dispatch.Due = due.Add(-time.Minute)
				case "started":
					wait.Dispatch.StartedAt = due.Add(-time.Second)
				case "id":
					wait.ID = "replacement"
				case "claimed":
					wait.Claim = "worker"
				case "unknown":
					wait.Unknown = true
				case "recorded":
					values[RunsKey] = []ScheduleRun{{ID: "result", RefID: wait.Dispatch.TaskID, Due: due, At: due, Status: RunOK}}
				case "lease":
					store.epoch++
				case "revision":
					// Change the wait revision after readback, before validation.
					store.beforeFence = func() {
						if err := store.PutSetting(t.Context(), DelayedWaitsKey, doc); err != nil {
							t.Fatal(err)
						}
					}
				}
				values[DelayedWaitsKey] = doc
				if err := store.PutSettings(ctx, values); err != nil {
					t.Fatal(err)
				}
				return context.DeadlineExceeded
			}
			c.RunDue(t.Context(), due)
			remaining := requireWaits(t, c, 1)[0]
			if host.sendCount() != 0 || change == "claimed" && remaining.Claim != "worker" {
				t.Fatalf("mismatched admission was dispatched: %+v", remaining)
			}
		})
	}
}

func TestAdmissionSweepExpiredAndLimited(t *testing.T) {
	c, host, store, due := admissionFixture(t, 1)
	sc := c.LoadSchedule(t.Context())
	task := sc.Tasks[0]
	task.Started(due)
	wait := NewScheduledDispatchWait(task, due, due, due)
	if err := store.PutSettings(t.Context(), map[string]any{
		TasksKey: []Task{task}, DelayedWaitsKey: DelayedWaitDoc{Waits: []DelayedWait{wait}},
	}); err != nil {
		t.Fatal(err)
	}
	c.sched.now = func() time.Time { return due.Add(dailyCatchUp) }
	c.sweepPendingDispatches(t.Context())
	requireWaits(t, c, 0)
	if host.sendCount() != 0 || len(sc.Runs) != 1 || sc.Runs[0].Status != RunSkipped || !sc.Runs[0].Due.Equal(due) {
		t.Fatalf("expired wait was not settled: %+v", sc.Runs)
	}
	var doc DelayedWaitDoc
	for range dispatchSweepLimit + 1 {
		doc.Waits = append(doc.Waits, wait)
	}
	if n := len(doc.pendingDispatches(c.scheduleNow(), nil)); n != dispatchSweepLimit {
		t.Fatalf("selected %d waits", n)
	}
}

// Keep the real transaction, lease and row locks. Only withhold the successful
// acknowledgement until the caller's write deadline expires.
type lostAdmissionReply struct {
	*db.DB
	committed bool
}

func (s *lostAdmissionReply) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	revs, saved, err := s.DB.CompareSettingsRevisions(ctx, expected, values)
	if saved && err == nil && values[TasksKey] != nil && values[DelayedWaitsKey] != nil {
		s.committed = true
		<-ctx.Done()
		return nil, false, ctx.Err()
	}
	return revs, saved, err
}

func TestAdmissionPostgresLostReply(t *testing.T) {
	store := &lostAdmissionReply{DB: scheduleStore(t)}
	kernelWriter(t, store.DB)
	c, host, seed, due := admissionFixture(t, 2)
	var tasks []Task
	if ok, err := seed.Setting(t.Context(), TasksKey, &tasks); !ok || err != nil {
		t.Fatalf("fixture tasks: %v, %v", ok, err)
	}
	if err := store.PutSettings(t.Context(), map[string]any{TasksKey: tasks, DelayedWaitsKey: DelayedWaitDoc{}}); err != nil {
		t.Fatal(err)
	}
	host.store = store
	c.RunDue(t.Context(), due)
	requireWaits(t, c, 0)
	c.RunDue(t.Context(), due.Add(time.Second))
	requireWaits(t, c, 0)
	var runs []ScheduleRun
	if ok, err := store.Setting(t.Context(), RunsKey, &runs); err != nil || !ok {
		t.Fatalf("read committed history: %v, %v", ok, err)
	}
	if !store.committed || host.sendCount() != 2 || len(runs) != 2 || runs[0].RefID == runs[1].RefID ||
		!runs[0].Due.Equal(due) || !runs[1].Due.Equal(due) {
		t.Fatalf("committed=%t sends=%d runs=%+v", store.committed, host.sendCount(), runs)
	}
}

func TestAdmissionRetryWaitsForStoredDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := &Schedule{}
		start := time.Now()
		deadline := start.Add(time.Second)
		// The wall clock falls behind the timer while the first wait is armed.
		wall := func() time.Time {
			now := time.Now()
			if now.After(start) {
				return now.Add(-time.Millisecond)
			}
			return now
		}
		if err := sc.waitRetryUntil(t.Context(), "task", deadline, nil, wall); err != nil || !wall().Equal(deadline) {
			t.Fatalf("claim woke at %v, want %v, error=%v", wall(), deadline, err)
		}
		idle := make(chan struct{})
		close(idle)
		if err := sc.waitRetryUntil(t.Context(), "task", deadline.Add(time.Minute), idle, wall); err != nil || !wall().Equal(deadline) {
			t.Fatalf("explicit wake was delayed: %v", err)
		}
	})
}
