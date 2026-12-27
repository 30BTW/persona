package reader

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestNamesCoalescesConcurrentLoads: concurrent callers share one subprocess load, a canceled peer leaves
// the load running for the others, and the result is cached.
func TestNamesCoalescesConcurrentLoads(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var calls atomic.Int32

	r := New(t.TempDir(), "/usr/bin/sqlite3", "test", "")
	r.loadContactsHook = func(ctx context.Context, _, _ string) (*contacts, error) {
		calls.Add(1)
		once.Do(func() { close(entered) })
		select {
		case <-release:
			return &contacts{byNumber: map[string]string{}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	ctxA, cancelA := context.WithCancel(context.Background())
	doneA := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	var (
		errA error
		resB *contacts
		errB error
	)
	go func() { defer wg.Done(); defer close(doneA); _, errA = r.names(ctxA) }()
	go func() { defer wg.Done(); resB, errB = r.names(context.Background()) }()

	<-entered
	cancelA()
	select {
	case <-doneA:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled peer was not unblocked")
	}
	if !errors.Is(errA, context.Canceled) {
		t.Fatalf("canceled peer err = %v, want context.Canceled", errA)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("load calls = %d, want 1 (cancel must not restart it)", got)
	}

	close(release)
	wg.Wait()
	if errB != nil || resB == nil {
		t.Fatalf("remaining peer: res=%v err=%v", resB, errB)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("load calls = %d, want 1", got)
	}

	// The successful result is cached; a later call starts no new load.
	if cached, err := r.names(context.Background()); err != nil || cached != resB {
		t.Fatalf("cached names mismatch: %v %v", cached, err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("load calls after cache = %d, want 1", got)
	}
}

// TestNamesLastWaiterCancellationAbortsLoad: with one waiter, canceling aborts the load context and clears it.
func TestNamesLastWaiterCancellationAbortsLoad(t *testing.T) {
	entered := make(chan struct{})
	aborted := make(chan struct{})
	var once sync.Once
	r := New(t.TempDir(), "/usr/bin/sqlite3", "test", "")
	r.loadContactsHook = func(ctx context.Context, _, _ string) (*contacts, error) {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		close(aborted)
		return nil, ctx.Err()
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := r.names(ctx)
		done <- err
	}()
	<-entered
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("names did not return after cancellation")
	}
	select {
	case <-aborted:
	case <-time.After(2 * time.Second):
		t.Fatal("load context was not aborted when last waiter left")
	}
	r.mu.Lock()
	loading := r.loading
	r.mu.Unlock()
	if loading != nil {
		t.Fatal("loading slot not cleared after aborted load")
	}
}
