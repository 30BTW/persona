package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type countingHub struct {
	calls atomic.Int32
	sig   chan struct{}
}

func (h *countingHub) Invalidate(string) error {
	h.calls.Add(1)
	select {
	case h.sig <- struct{}{}:
	default:
	}
	return nil
}

// TestDoActionNotifiesAfterBackgroundWriteAndNotOnReplay ensures the sync
// timestamp and UI invalidation are bound to the actual first write, so they
// happen even when the leader stopped waiting due to cancellation, and that a
// done replay does not invalidate again.
func TestDoActionNotifiesAfterBackgroundWriteAndNotOnReplay(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/v1/entries" {
			close(entered)
			<-release
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	hub := &countingHub{sig: make(chan struct{}, 4)}
	a := &app{
		client:   newClient(srv.URL, testToken),
		receipts: newWriteStore(""),
		hub:      hub,
	}
	args := json.RawMessage(`{"entry_id":42}`)

	ctx, cancel := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := a.doAction(ctx, "bg-1", "miniflux_mark_read", args)
		leaderErr <- err
	}()
	<-entered
	cancel()
	select {
	case err := <-leaderErr:
		if err == nil {
			t.Fatal("canceled leader should return an error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return after cancellation")
	}

	// Let the detached write finish; notification is bound to that success.
	close(release)
	select {
	case <-hub.sig:
	case <-time.After(2 * time.Second):
		t.Fatal("UI invalidation was not called after the background write succeeded")
	}
	if _, ok := a.status()["last_sync"]; !ok {
		t.Fatal("last_sync was not updated after the background write")
	}
	if n := hub.calls.Load(); n != 1 {
		t.Fatalf("invalidate calls = %d, want exactly 1", n)
	}

	// Replay the same request id: cached result, no remote write, no repeat notify.
	if _, err := a.doAction(context.Background(), "bg-1", "miniflux_mark_read", args); err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	if n := hub.calls.Load(); n != 1 {
		t.Fatalf("replay triggered invalidate: calls = %d, want 1", n)
	}
}
