package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// TestCommitCtxLeaderCancelKeepsWriteForWaiter proves the leader's context
// cancellation only stops that caller waiting: the detached external write runs
// to completion exactly once and a waiter that joins afterwards still receives
// the first write's result.
func TestCommitCtxLeaderCancelKeepsWriteForWaiter(t *testing.T) {
	store := newWriteStore("")
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	fn := func() (string, error) {
		calls.Add(1)
		close(entered)
		<-release
		return "shared", nil
	}

	leaderCtx, cancel := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := store.commitCtx(leaderCtx, "lc", "k", fn)
		leaderErr <- err
	}()
	<-entered

	cancel()
	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled leader err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return after cancellation")
	}

	// The in-flight write must still be registered and joinable after the leader
	// stopped waiting.
	joined := make(chan struct{})
	store.onWait = func() { close(joined) }
	wText := make(chan string, 1)
	wErr := make(chan error, 1)
	go func() {
		txt, err := store.commitCtx(context.Background(), "lc", "k", fn)
		wText <- txt
		wErr <- err
	}()
	select {
	case <-joined:
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not join the still-running write")
	}

	close(release)
	select {
	case err := <-wErr:
		if err != nil {
			t.Fatalf("waiter err = %v, want shared result", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not receive the completed write")
	}
	if got := <-wText; got != "shared" {
		t.Fatalf("waiter text = %q, want shared", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("remote write calls = %d, want 1", calls.Load())
	}

	// The completed receipt is replayable and did not leave a pending dirty row.
	if _, err := store.commitCtx(context.Background(), "lc", "k", fn); err != nil {
		t.Fatalf("done receipt replay failed: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("replay ran the write again: calls=%d", calls.Load())
	}
}

// TestCommitCtxCancelBeforePendingDoesNotPersist ensures a canceled caller
// never creates a pending receipt.
func TestCommitCtxCancelBeforePendingDoesNotPersist(t *testing.T) {
	store := newWriteStore("")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := atomic.Int32{}
	_, err := store.commitCtx(ctx, "precancel", "k", func() (string, error) {
		calls.Add(1)
		return "x", nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(store.entries) != 0 || calls.Load() != 0 {
		t.Fatalf("canceled pre-write mutated state: entries=%d calls=%d", len(store.entries), calls.Load())
	}
}
