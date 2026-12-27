package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

const favoriteAction = "jellyfin_set_favorite"

func TestDoActionEntryChecksCanceledContext(t *testing.T) {
	f := newFakeJellyfin(t)
	a := f.app()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := a.doAction(ctx, "cancel-entry", favoriteAction, []byte(`{"item_id":"`+itemID+`","favorite":true}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled", err)
	}
	if len(f.favorites) != 0 {
		t.Fatal("canceled entry reached the server")
	}
}

func TestDoActionFailsClosedWithoutReceiptStore(t *testing.T) {
	f := newFakeJellyfin(t)
	a := &app{client: newClient(f.srv.URL, testToken), receipts: nil}
	_, err := a.doAction(context.Background(), "no-store", favoriteAction,
		[]byte(`{"item_id":"`+itemID+`","favorite":true}`))
	if !errors.Is(err, errStoreUnavailable) {
		t.Fatalf("err=%v, want errStoreUnavailable", err)
	}
	if len(f.favorites) != 0 {
		t.Fatal("missing receipt store still performed the write")
	}
}

// A failure of the read-only current-user GET before the favorite write means
// the write never happened, so the request id must not be locked as pending.
// A later retry runs once; a done replay adds no further /Users/Me call.
func TestPreWriteUserFailureDoesNotLockRequest(t *testing.T) {
	var meHealthy atomic.Bool
	var meCalls, favoriteCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/Users/Me":
			meCalls.Add(1)
			if !meHealthy.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(user{ID: userID})
		case "/UserFavoriteItems/" + itemID:
			favoriteCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(srv.URL, testToken), receipts: store}
	args := []byte(`{"item_id":"` + itemID + `","favorite":true}`)

	meHealthy.Store(false)
	if _, err := a.doAction(context.Background(), "prewrite-1", favoriteAction, args); err == nil {
		t.Fatal("expected the current-user failure to surface")
	}
	store.mu.Lock()
	_, pending := store.entries["prewrite-1"]
	store.mu.Unlock()
	if pending {
		t.Fatal("pre-write failure left a pending receipt that locks retries")
	}

	meHealthy.Store(true)
	out, err := a.doAction(context.Background(), "prewrite-1", favoriteAction, args)
	if err != nil {
		t.Fatalf("retry after pre-write failure: %v", err)
	}
	if out["text"] == nil {
		t.Fatal("retry returned no text")
	}
	if got := favoriteCalls.Load(); got != 1 {
		t.Fatalf("favorite calls=%d, want 1", got)
	}

	meBefore := meCalls.Load()
	if _, err := a.doAction(context.Background(), "prewrite-1", favoriteAction, args); err != nil {
		t.Fatalf("done replay: %v", err)
	}
	if got := meCalls.Load(); got != meBefore {
		t.Fatalf("done replay called /Users/Me again: %d -> %d", meBefore, got)
	}
	if got := favoriteCalls.Load(); got != 1 {
		t.Fatalf("replay repeated the write: %d", got)
	}

	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := reloaded.entries["prewrite-1"]; !ok || r.Status != "done" {
		t.Fatalf("persisted receipt=%+v, want done", r)
	}
}
