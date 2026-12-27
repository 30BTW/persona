package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestCommitCtxUnrelatedIDsRunConcurrently proves the external write no
// longer holds the global lock: a slow request id does not block a different
// id. Coordination is channel-based; the timer is only a failure deadline.
func TestCommitCtxUnrelatedIDsRunConcurrently(t *testing.T) {
	store := newWriteStore("")
	slowEntered := make(chan struct{})
	releaseSlow := make(chan struct{})
	go func() {
		_, _ = store.commitCtx(context.Background(), "slow", "k", func() (string, error) {
			close(slowEntered)
			<-releaseSlow
			return "slow", nil
		})
	}()
	<-slowEntered

	fastEntered := make(chan struct{})
	fastDone := make(chan string, 1)
	go func() {
		txt, err := store.commitCtx(context.Background(), "fast", "k", func() (string, error) {
			close(fastEntered)
			return "fast", nil
		})
		if err != nil {
			fastDone <- "ERR:" + err.Error()
			return
		}
		fastDone <- txt
	}()

	select {
	case <-fastEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("unrelated request id blocked behind the slow in-flight write")
	}
	select {
	case got := <-fastDone:
		if got != "fast" {
			t.Fatalf("fast result = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fast write did not finish")
	}
	close(releaseSlow)
}

// TestCommitCtxSameIDCoalescesCancelAndConflicts covers shared singleflight
// result, waiter cancellation, in-flight key conflict, and at-most-once execution.
func TestCommitCtxSameIDCoalescesCancelAndConflicts(t *testing.T) {
	store := newWriteStore("")
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	fn := func() (string, error) {
		calls.Add(1)
		close(entered)
		<-release
		return "once", nil
	}

	leaderText := make(chan string, 1)
	leaderErr := make(chan error, 1)
	go func() {
		txt, err := store.commitCtx(context.Background(), "c1", "k1", fn)
		leaderText <- txt
		leaderErr <- err
	}()
	<-entered

	// Waiter 1 joins then cancels; it must unblock without touching the leader.
	joined1 := make(chan struct{})
	store.onWait = func() { close(joined1) }
	wctx, cancel := context.WithCancel(context.Background())
	w1Text := make(chan string, 1)
	w1Err := make(chan error, 1)
	go func() {
		txt, err := store.commitCtx(wctx, "c1", "k1", fn)
		w1Text <- txt
		w1Err <- err
	}()
	<-joined1
	cancel()
	select {
	case err := <-w1Err:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter cancellation did not unblock")
	}

	// A different key while the same id is in flight fails immediately.
	if _, err := store.commitCtx(context.Background(), "c1", "k2", fn); !errors.Is(err, errReceiptMismatch) {
		t.Fatalf("in-flight key conflict err = %v, want errReceiptMismatch", err)
	}

	// Waiter 2 joins and receives the shared result when the leader finishes.
	joined2 := make(chan struct{})
	store.onWait = func() { close(joined2) }
	w2Text := make(chan string, 1)
	w2Err := make(chan error, 1)
	go func() {
		txt, err := store.commitCtx(context.Background(), "c1", "k1", fn)
		w2Text <- txt
		w2Err <- err
	}()
	<-joined2

	close(release)
	if err := <-leaderErr; err != nil {
		t.Fatalf("leader err = %v", err)
	}
	if got := <-leaderText; got != "once" {
		t.Fatalf("leader text = %q", got)
	}
	if err := <-w2Err; err != nil {
		t.Fatalf("coalesced waiter err = %v", err)
	}
	if got := <-w2Text; got != "once" {
		t.Fatalf("waiter text = %q", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("fn executed %d times, want 1", calls.Load())
	}

	// Once done, a replay returns the cached text without executing.
	if _, err := store.commitCtx(context.Background(), "c1", "k1", fn); err != nil {
		t.Fatalf("replay err = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("replay executed fn again: %d calls", calls.Load())
	}
}

// TestCommitCtxLeaderPanicWakesWaiters ensures a panicked leader is contained,
// the inflight record is removed, the pending receipt is retained and waiters
// are woken with the unknown-outcome error; the lock is not leaked.
func TestCommitCtxLeaderPanicWakesWaiters(t *testing.T) {
	store := newWriteStore("")
	entered := make(chan struct{})
	release := make(chan struct{})
	joined := make(chan struct{})
	store.onWait = func() { close(joined) }

	leaderErr := make(chan error, 1)
	go func() {
		_, err := store.commitCtx(context.Background(), "p1", "k1", func() (string, error) {
			close(entered)
			<-release
			panic("seeded panic")
		})
		leaderErr <- err
	}()
	<-entered

	waiterErr := make(chan error, 1)
	go func() {
		_, err := store.commitCtx(context.Background(), "p1", "k1", func() (string, error) { return "x", nil })
		waiterErr <- err
	}()
	<-joined
	close(release)

	select {
	case err := <-leaderErr:
		if err == nil {
			t.Fatal("leader did not report the panic")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader panic was not contained")
	}
	select {
	case err := <-waiterErr:
		if err == nil {
			t.Fatal("waiter was not woken after leader panic")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter hung after leader panic")
	}

	store.mu.Lock()
	inflight := len(store.inflight)
	status := store.entries["p1"].Status
	store.mu.Unlock()
	if inflight != 0 {
		t.Fatalf("inflight leaked: %d", inflight)
	}
	if status != "pending" {
		t.Fatalf("status after panic = %q, want pending", status)
	}

	// The lock is usable again for an unrelated write.
	if _, err := store.commitCtx(context.Background(), "p2", "k", func() (string, error) { return "ok", nil }); err != nil {
		t.Fatalf("store unusable after panic: %v", err)
	}
}

// TestCommitCtxWaiterCancelDoesNotAbortLeader checks a canceled waiter leaves
// the leader running and the eventual result is still shared.
func TestCommitCtxWaiterCancelDoesNotAbortLeader(t *testing.T) {
	store := newWriteStore("")
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	fn := func() (string, error) {
		calls.Add(1)
		close(entered)
		<-release
		return "done", nil
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = store.commitCtx(context.Background(), "x1", "k", fn)
	}()
	<-entered

	joined := make(chan struct{})
	store.onWait = func() { close(joined) }
	ctx, cancel := context.WithCancel(context.Background())
	waiterErr := make(chan error, 1)
	go func() { _, err := store.commitCtx(ctx, "x1", "k", fn); waiterErr <- err }()
	<-joined
	cancel()
	select {
	case err := <-waiterErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled waiter did not return")
	}

	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("fn calls = %d, want 1", calls.Load())
	}
}
