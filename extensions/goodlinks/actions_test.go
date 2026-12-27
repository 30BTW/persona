package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type invalidateHub struct {
	mu sync.Mutex
	n  int
	ch chan struct{}
}

func newInvalidateHub() *invalidateHub {
	return &invalidateHub{ch: make(chan struct{}, 8)}
}

func (h *invalidateHub) Invalidate(string) error {
	h.mu.Lock()
	h.n++
	h.mu.Unlock()
	select {
	case h.ch <- struct{}{}:
	default:
	}
	return nil
}

func (h *invalidateHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

// Cancelling the leader's wait must not drop the post-write record and page
// invalidation: those run inside the single remote write, and a later replay
// must not repeat them.
func TestCanceledLeaderStillRecordsAndInvalidatesOnce(t *testing.T) {
	b := newBlockingWrites(t)
	defer b.releaseOnce()
	a := b.app()
	hub := newInvalidateHub()
	a.hub = hub

	leaderCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leaderDone := make(chan error, 1)
	go func() {
		_, err := a.doAction(leaderCtx, "cancel-1", "goodlinks_mark_read",
			[]byte(`{"link_id":"link-1"}`))
		leaderDone <- err
	}()
	select {
	case <-b.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("write never reached the server")
	}

	// Grab the in-flight call so the test can wait for the detached write.
	a.receipts.mu.Lock()
	flight := a.receipts.inflight["cancel-1"]
	a.receipts.mu.Unlock()
	if flight == nil {
		t.Fatal("missing in-flight write")
	}

	cancel()
	select {
	case err := <-leaderDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err=%v want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return after cancellation")
	}

	b.releaseOnce()
	select {
	case <-flight.done:
	case <-time.After(5 * time.Second):
		t.Fatal("detached write did not finish")
	}
	select {
	case <-hub.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("successful background write did not invalidate the page")
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("invalidations=%d want exactly 1", got)
	}
	if _, ok := a.status()["last_sync"]; !ok {
		t.Fatal("successful background write did not record last_sync")
	}
	firstSync := a.status()["last_sync"]

	// A same-id replay uses the done receipt and performs no remote write or
	// invalidation.
	if _, err := a.doAction(context.Background(), "cancel-1", "goodlinks_mark_read",
		[]byte(`{"link_id":"link-1"}`)); err != nil {
		t.Fatal(err)
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("replay invalidated %d times, want 1", got)
	}
	if got := a.status()["last_sync"]; got != firstSync {
		t.Fatalf("replay changed last_sync: %v -> %v", firstSync, got)
	}
	if b.updates.Load() != 1 {
		t.Fatalf("remote writes=%d want 1", b.updates.Load())
	}
}
