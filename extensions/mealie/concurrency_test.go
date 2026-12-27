package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type commitResult struct {
	text string
	err  error
}

func waitCommitResult(t *testing.T, ch <-chan commitResult, what string) commitResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish while another request was blocked", what)
		return commitResult{}
	}
}

type countingHub struct {
	mu            sync.Mutex
	invalidations int
	invalidated   chan struct{}
}

func (h *countingHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.invalidations
}

func (h *countingHub) Invalidate(string) error {
	h.mu.Lock()
	h.invalidations++
	ch := h.invalidated
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return nil
}

func TestHardeningIndependentIDsRunConcurrently(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })

	leader := make(chan commitResult, 1)
	go func() {
		text, err := s.commit("leader-id", "leader-key", func() (string, error) {
			close(started)
			<-release
			return "leader", nil
		})
		leader <- commitResult{text, err}
	}()
	<-started

	other := make(chan commitResult, 1)
	go func() {
		text, err := s.commit("other-id", "other-key", func() (string, error) {
			return "other", nil
		})
		other <- commitResult{text, err}
	}()
	if r := waitCommitResult(t, other, "independent request"); r.err != nil || r.text != "other" {
		t.Fatalf("independent request = %+v", r)
	}
	once.Do(func() { close(release) })
	if r := <-leader; r.err != nil || r.text != "leader" {
		t.Fatalf("leader = %+v", r)
	}
}

func TestHardeningSameIDSameKeyRunsOnce(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })

	var calls int32
	leader := make(chan commitResult, 1)
	go func() {
		text, err := s.commit("same-id", "same-key", func() (string, error) {
			atomic.AddInt32(&calls, 1)
			close(started)
			<-release
			return "shared", nil
		})
		leader <- commitResult{text, err}
	}()
	<-started

	results := make(chan commitResult, 2)
	for range 2 {
		go func() {
			text, err := s.commit("same-id", "same-key", func() (string, error) {
				atomic.AddInt32(&calls, 1)
				return "should not run", nil
			})
			results <- commitResult{text, err}
		}()
	}
	once.Do(func() { close(release) })
	if r := <-leader; r.err != nil || r.text != "shared" {
		t.Fatalf("leader = %+v", r)
	}
	for range 2 {
		if r := <-results; r.err != nil || r.text != "shared" {
			t.Fatalf("waiter = %+v", r)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("write ran %d times, want 1", got)
	}
}

func TestHardeningDifferentKeyConflictsImmediately(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })

	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _ = s.commit("leader-id", "leader-key", func() (string, error) {
			close(started)
			<-release
			return "leader", nil
		})
	}()
	<-started

	conflict := make(chan commitResult, 1)
	go func() {
		text, err := s.commit("leader-id", "different-key", func() (string, error) {
			return "should not run", nil
		})
		conflict <- commitResult{text, err}
	}()
	r := waitCommitResult(t, conflict, "in-flight key conflict")
	if r.err == nil || !strings.Contains(r.err.Error(), "different") {
		t.Fatalf("in-flight conflict = %+v", r)
	}
	once.Do(func() { close(release) })
	select {
	case <-leaderDone:
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not finish")
	}
}

func TestHardeningTerminalWriteFailureRollsBackToPending(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.commit("rollback-id", "rollback-key", func() (string, error) {
		if err := os.Remove(s.path); err != nil {
			return "", err
		}
		if err := os.Mkdir(s.path, 0o700); err != nil {
			return "", err
		}
		return "done externally", nil
	})
	if err == nil {
		t.Fatal("terminal persistence failure was not reported")
	}
	s.mu.Lock()
	got := s.entries["rollback-id"]
	s.mu.Unlock()
	if got.Status != "pending" {
		t.Fatalf("memory status = %q, want pending after terminal write failure", got.Status)
	}
}

func TestHardeningLeaderCancellationStillNotifiesOnce(t *testing.T) {
	var once sync.Once
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/api/recipes/create/url" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		once.Do(func() { close(started) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`"weeknight-tomato-pasta"`))
	}))
	t.Cleanup(srv.Close)

	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hub := &countingHub{invalidated: make(chan struct{}, 1)}
	a := &app{client: newClient(srv.URL, testToken), receipts: store, hub: hub}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := a.doAction(ctx, "cancel-safe-1", "mealie_import_recipe",
			[]byte(`{"url":"https://recipes.example.com/dinner"}`))
		done <- err
	}()
	<-started
	cancel()
	close(release)

	select {
	case <-hub.invalidated:
	case <-time.After(5 * time.Second):
		t.Fatal("background write did not invalidate after caller cancellation")
	}
	if hub.count() != 1 {
		t.Fatalf("invalidations=%d, want 1", hub.count())
	}
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("leader wait returned unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader wait did not return")
	}
	waitInflightDrained(t, store, "cancel-safe-1")
}
