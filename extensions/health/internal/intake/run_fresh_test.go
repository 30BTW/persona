package intake

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type runCountingStore struct {
	*fakeStore
	reminderLoads atomic.Int32
}

func (s *runCountingStore) LoadReminder(ctx context.Context) (ReminderState, error) {
	s.reminderLoads.Add(1)
	return s.fakeStore.LoadReminder(ctx)
}

func waitReminderLoad(t *testing.T, store *runCountingStore, after int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for store.reminderLoads.Load() <= after {
		if time.Now().After(deadline) {
			t.Fatal("Run did not read reminder state")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRunOnceAndFreshInstanceAfterGenerationStop(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	env := newTestEnv(t, now, time.UTC)
	store := &runCountingStore{fakeStore: env.store}
	env.intake.store = store

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		env.intake.RunUntil(ctx, stop)
		close(done)
	}()
	waitReminderLoad(t, store, 0)
	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("first Run did not observe stop")
	}

	before := store.reminderLoads.Load()
	again := make(chan struct{})
	go func() {
		env.intake.RunUntil(ctx, make(chan struct{}))
		close(again)
	}()
	select {
	case <-again:
	case <-time.After(5 * time.Second):
		t.Fatal("exhausted one-shot Run did not return")
	}
	if got := store.reminderLoads.Load(); got != before {
		t.Fatalf("reused Run performed work: loads %d -> %d", before, got)
	}

	fresh := env.intake.FreshRunInstance()
	if fresh == nil || fresh == env.intake {
		t.Fatalf("FreshRunInstance = %p, want a new instance", fresh)
	}
	freshStop := make(chan struct{})
	freshDone := make(chan struct{})
	go func() {
		fresh.RunUntil(ctx, freshStop)
		close(freshDone)
	}()
	waitReminderLoad(t, store, before)
	close(freshStop)
	select {
	case <-freshDone:
	case <-time.After(5 * time.Second):
		t.Fatal("fresh Run did not observe stop")
	}
}
