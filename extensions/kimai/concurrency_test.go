package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func jsonEncode(w http.ResponseWriter, v any) error {
	return json.NewEncoder(w).Encode(v)
}

type blockingKimai struct {
	srv         *httptest.Server
	entered     chan struct{}
	release     chan struct{}
	stops       atomic.Int32
	mu          sync.Mutex
	paths       []string
	releaseOnce sync.Once
}

func newBlockingKimai(t *testing.T) *blockingKimai {
	t.Helper()
	b := &blockingKimai{entered: make(chan struct{}, 32), release: make(chan struct{})}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.paths = append(b.paths, r.URL.Path)
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/stop") {
			b.stops.Add(1)
			select {
			case b.entered <- struct{}{}:
			default:
			}
			<-b.release
			_ = jsonEncode(w, sampleTimesheet())
			return
		}
		switch {
		case r.URL.Path == "/api/users/me":
			_ = jsonEncode(w, map[string]any{"timezone": "Asia/Shanghai"})
		case r.URL.Path == "/api/timesheets/active" || r.URL.Path == "/api/timesheets/recent":
			_ = jsonEncode(w, []timesheet{sampleTimesheet()})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *blockingKimai) app() *app {
	return &app{client: newClient(b.srv.URL, testToken), receipts: newWriteStore("")}
}

func (b *blockingKimai) releaseAll() { b.releaseOnce.Do(func() { close(b.release) }) }

func waitEntered(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

type countingHub struct {
	mu      sync.Mutex
	invalid int
	pages   []string
}

func (h *countingHub) Invalidate(page string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.invalid++
	h.pages = append(h.pages, page)
	return nil
}

func (h *countingHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.invalid
}

type actionResult struct {
	text string
	err  error
}

func TestDifferentRequestIDsRunConcurrently(t *testing.T) {
	b := newBlockingKimai(t)
	defer b.releaseAll()
	a := b.app()

	first := make(chan actionResult, 1)
	go func() {
		_, err := a.doAction(context.Background(), "id-a", "kimai_stop_timesheet", []byte(`{"timesheet_id":42}`))
		first <- actionResult{err: err}
	}()
	waitEntered(t, b.entered, "first write")

	second := make(chan actionResult, 1)
	go func() {
		_, err := a.doAction(context.Background(), "id-b", "kimai_stop_timesheet", []byte(`{"timesheet_id":43}`))
		second <- actionResult{err: err}
	}()
	// The global mutex must not be held across the remote write: a distinct id
	// reaches the server while the first call is still blocked.
	waitEntered(t, b.entered, "second distinct-id write")

	b.releaseAll()
	for _, ch := range []chan actionResult{first, second} {
		select {
		case r := <-ch:
			if r.err != nil {
				t.Fatalf("unexpected error: %v", r.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("write did not finish after release")
		}
	}
	if got := b.stops.Load(); got != 2 {
		t.Fatalf("stops=%d want 2", got)
	}
}

func TestSameIDDifferentKeyConflictsImmediately(t *testing.T) {
	b := newBlockingKimai(t)
	defer b.releaseAll()
	a := b.app()

	go func() {
		_, _ = a.doAction(context.Background(), "id-x", "kimai_stop_timesheet", []byte(`{"timesheet_id":42}`))
	}()
	waitEntered(t, b.entered, "leader write")

	done := make(chan error, 1)
	go func() {
		_, err := a.doAction(context.Background(), "id-x", "kimai_stop_timesheet", []byte(`{"timesheet_id":43}`))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "different") {
			t.Fatalf("want immediate different-parameter conflict, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("different key waited behind the in-flight write instead of conflicting immediately")
	}
	b.releaseAll()
}

func TestLeaderCancelKeepsWriteAndInvalidatesOnce(t *testing.T) {
	b := newBlockingKimai(t)
	defer b.releaseAll()
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hub := &countingHub{}
	a := &app{client: newClient(b.srv.URL, testToken), receipts: store, hub: hub}

	leaderCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leaderDone := make(chan actionResult, 1)
	go func() {
		out, err := a.doAction(leaderCtx, "cancel-1", "kimai_stop_timesheet", []byte(`{"timesheet_id":42}`))
		text, _ := out["text"].(string)
		leaderDone <- actionResult{text: text, err: err}
	}()
	waitEntered(t, b.entered, "leader write")
	cancel()
	select {
	case r := <-leaderDone:
		if !errors.Is(r.err, context.Canceled) {
			t.Fatalf("leader err=%v want context.Canceled", r.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return on cancellation")
	}

	// A coalescing waiter shares the detached leader write and never runs it.
	waiterDone := make(chan actionResult, 1)
	go func() {
		out, err := a.doAction(context.Background(), "cancel-1", "kimai_stop_timesheet", []byte(`{"timesheet_id":42}`))
		text, _ := out["text"].(string)
		waiterDone <- actionResult{text: text, err: err}
	}()
	// Release the blocked remote write; the waiter either merges onto the
	// in-flight leader or replays the finished receipt, and gets the result.
	b.releaseAll()
	select {
	case r := <-waiterDone:
		if r.err != nil {
			t.Fatalf("waiter error: %v", r.err)
		}
		if !strings.Contains(r.text, "42") {
			t.Fatalf("waiter text=%q", r.text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not receive the shared write result")
	}
	if got := b.stops.Load(); got != 1 {
		t.Fatalf("remote writes=%d want exactly 1 despite leader cancel", got)
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("hub invalidations=%d want exactly 1 after leader cancel", got)
	}
}

func TestCanceledContextLeavesNoPendingReceipt(t *testing.T) {
	a := &app{client: newClient("http://127.0.0.1:1", testToken), receipts: newWriteStore("")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := a.doAction(ctx, "cancel-before", "kimai_stop_timesheet", []byte(`{"timesheet_id":42}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v want context.Canceled before any write", err)
	}
	a.receipts.mu.Lock()
	n := len(a.receipts.entries)
	a.receipts.mu.Unlock()
	if n != 0 {
		t.Fatalf("canceled call persisted %d receipt(s)", n)
	}
}
