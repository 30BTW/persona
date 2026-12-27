package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestLeaderCancelDoesNotKillMergedWaiter verifies that cancelling the leader's
// context does not abort the detached write or fail waiters merged on the same
// request id; the remote write runs exactly once and the waiter receives it.
func TestLeaderCancelDoesNotKillMergedWaiter(t *testing.T) {
	var calls atomic.Int64
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/api/assets/"+assetID {
			calls.Add(1)
			entered <- struct{}{}
			<-release
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	raw := []byte(`{"asset_id":"` + assetID + `","favorite":true}`)

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leaderDone := make(chan error, 1)
	go func() {
		_, err := a.doAction(leaderCtx, "cancel-lead", "immich_set_favorite", raw)
		leaderDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("leader write never reached the server")
	}

	waiterAttached := make(chan struct{}, 1)
	a.receipts.onWait = func() { waiterAttached <- struct{}{} }
	waiterResult := make(chan map[string]any, 1)
	waiterErr := make(chan error, 1)
	go func() {
		out, err := a.doAction(context.Background(), "cancel-lead", "immich_set_favorite", raw)
		if err != nil {
			waiterErr <- err
			return
		}
		waiterResult <- out
	}()
	select {
	case <-waiterAttached:
	case <-time.After(5 * time.Second):
		t.Fatal("waiter never attached to the flight")
	}

	cancelLeader()
	select {
	case err := <-leaderDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled leader did not return")
	}

	close(release)
	select {
	case out := <-waiterResult:
		text, _ := out["text"].(string)
		if !strings.Contains(text, "Updated Immich asset") {
			t.Fatalf("waiter got %q", text)
		}
	case err := <-waiterErr:
		t.Fatalf("merged waiter was killed by leader cancellation: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not receive the completed write result")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("remote favorite calls = %d, want exactly 1", got)
	}
}

// TestDoActionFailsClosedWithoutReceiptStore ensures a missing receipt store is
// not replaced by a per-call in-memory store that would silently drop idempotency.
func TestDoActionFailsClosedWithoutReceiptStore(t *testing.T) {
	f := newFakeImmich(t)
	a := f.app()
	a.receipts = nil

	_, err := a.doAction(context.Background(), "no-store", "immich_set_favorite",
		[]byte(`{"asset_id":"`+assetID+`","favorite":true}`))
	if !errors.Is(err, errStoreUnavailable) {
		t.Fatalf("err = %v, want errStoreUnavailable", err)
	}
	if len(f.favorites) != 0 {
		t.Fatalf("remote write happened without a receipt store: %d calls", len(f.favorites))
	}
}
