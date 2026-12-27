package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// TestRedactAuthConcurrentWithLoginInvalidate reproduces the data race between
// redact() reading c.auth without c.mu and login/invalidateAuth writing it.
// It must pass under -race.
func TestRedactAuthConcurrentWithLoginInvalidate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/accounts/ClientLogin" {
			_, _ = w.Write([]byte("Auth=" + testAuth + "\n"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	c := newClient(srv.URL, testUsername, testPassword)
	a := &app{client: c, receipts: newWriteStore("")}
	ctx := context.Background()

	const writers = 2
	var wg sync.WaitGroup
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 300 {
				auth, _, err := c.login(ctx)
				if err == nil && auth != "" {
					c.invalidateAuth(auth)
				}
			}
		}()
	}
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20000 {
				_ = c.redact("https://alice:secret@proxy.example:8080/reader")
				_ = a.status()
			}
		}()
	}
	wg.Wait()
}

// TestLeaderCancelDoesNotKillSharedWrite verifies a cancelled leader request
// context does not cancel the detached write shared with a waiting caller, and
// the remote mark-read executes exactly once.
type actionResult struct {
	out map[string]any
	err error
}

func TestLeaderCancelDoesNotKillSharedWrite(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/accounts/ClientLogin":
			_, _ = w.Write([]byte("Auth=" + testAuth + "\n"))
		case "/reader/api/0/token":
			_, _ = w.Write([]byte("synthetic-action-token-value\n"))
		case "/reader/api/0/edit-tag":
			reads.Add(1)
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			_, _ = w.Write([]byte("OK"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(srv.URL, testUsername, testPassword), receipts: store}
	args := []byte(`{"item_id":"` + itemID + `"}`)

	leaderCtx, cancel := context.WithCancel(context.Background())
	leader := make(chan actionResult, 1)
	go func() {
		txt, err := a.doAction(leaderCtx, "cancel-leader-1", "freshrss_mark_read", args)
		leader <- actionResult{txt, err}
	}()
	<-entered

	waiterReady := make(chan struct{}, 1)
	store.onWait = func(string) { waiterReady <- struct{}{} }
	waiter := make(chan actionResult, 1)
	go func() {
		txt, err := a.doAction(context.Background(), "cancel-leader-1", "freshrss_mark_read", args)
		waiter <- actionResult{txt, err}
	}()
	<-waiterReady

	cancel()
	close(release)

	res := <-waiter
	if res.err != nil {
		t.Fatalf("waiter did not receive the shared success after leader cancel: %v", res.err)
	}
	if reads.Load() != 1 {
		t.Fatalf("remote mark-read calls=%d, want 1", reads.Load())
	}
	// The leader returns a cancellation outcome; drain it without asserting text.
	<-leader
}
