package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

type outlineTestHub struct {
	invalidations atomic.Int32
}

func (h *outlineTestHub) Invalidate(string) error {
	h.invalidations.Add(1)
	return nil
}

func TestOutlineCreateDocumentDetachedFromLeaderCancel(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	var reqCanceled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/documents.create" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			reqCanceled.Store(true)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"id":"doc-1","title":"Launch Plan"}}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	waitAttached := make(chan string, 1)
	store.onWait = func(id string) {
		select {
		case waitAttached <- id:
		default:
		}
	}

	hub := &outlineTestHub{}
	c := newClient(srv.URL, "ol_api_testtoken")
	c.http = srv.Client()
	a := &app{client: c, hub: hub, receipts: store}

	rawArgs, _ := json.Marshal(createArgs{
		CollectionID: "personal",
		Title:        "Launch Plan",
		Text:         "Milestones and rollout checklist.",
	})

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()

	type res struct {
		out map[string]any
		err error
	}
	leaderCh := make(chan res, 1)
	go func() {
		out, err := a.doAction(leaderCtx, "req-detach-1", "outline_create_document", rawArgs)
		leaderCh <- res{out, err}
	}()

	<-started

	waiterCh := make(chan res, 1)
	go func() {
		out, err := a.doAction(t.Context(), "req-detach-1", "outline_create_document", rawArgs)
		waiterCh <- res{out, err}
	}()

	<-waitAttached

	// Cancel the leader while the server is still blocked. The leader must unblock
	// promptly without canceling the shared upstream write.
	cancelLeader()
	leaderRes := <-leaderCh
	if !errors.Is(leaderRes.err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", leaderRes.err)
	}

	close(release)

	waiterRes := <-waiterCh
	if waiterRes.err != nil {
		t.Fatalf("waiter failed after leader cancel: %v", waiterRes.err)
	}
	wantText := "Created unpublished Outline document doc-1: Launch Plan"
	if got, _ := waiterRes.out["text"].(string); got != wantText {
		t.Fatalf("waiter text = %q, want %q", got, wantText)
	}
	if reqCanceled.Load() {
		t.Fatalf("upstream request was canceled by leader cancellation")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream create calls = %d, want 1", got)
	}
	if got := hub.invalidations.Load(); got != 1 {
		t.Fatalf("hub.Invalidate calls = %d, want 1", got)
	}
	if st := a.status(); st["last_sync"] == nil {
		t.Fatalf("expected status last_sync to be recorded after detached write completion, got %#v", st)
	}

	// Reopen from disk and confirm the receipt persisted as done and replays without calling upstream.
	reopened, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reopen writeStore: %v", err)
	}
	a.receipts = reopened
	replay, err := a.doAction(t.Context(), "req-detach-1", "outline_create_document", rawArgs)
	if err != nil {
		t.Fatalf("replay after reopen failed: %v", err)
	}
	if got, _ := replay["text"].(string); got != wantText {
		t.Fatalf("replay text = %q, want %q", got, wantText)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream calls after replay = %d, want 1", got)
	}
	if got := hub.invalidations.Load(); got != 1 {
		t.Fatalf("hub.Invalidate calls after replay = %d, want 1", got)
	}
}

func TestOutlineCreateDocumentLeaderCancelWithoutWaiterStillCompletes(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/documents.create" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"id":"doc-2","title":"Solo Cancel"}}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	hub := &outlineTestHub{}
	c := newClient(srv.URL, "ol_api_testtoken")
	c.http = srv.Client()
	a := &app{client: c, hub: hub, receipts: store}

	rawArgs, _ := json.Marshal(createArgs{
		CollectionID: "personal",
		Title:        "Solo Cancel",
		Text:         "Body text.",
	})

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()

	errCh := make(chan error, 1)
	go func() {
		_, err := a.doAction(leaderCtx, "req-solo-1", "outline_create_document", rawArgs)
		errCh <- err
	}()

	<-started
	cancelLeader()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}

	close(release)

	// Retry joins or replays the completed detached write and must succeed.
	out, err := a.doAction(t.Context(), "req-solo-1", "outline_create_document", rawArgs)
	if err != nil {
		t.Fatalf("retry after leader cancel failed: %v", err)
	}
	if got, _ := out["text"].(string); got != "Created unpublished Outline document doc-2: Solo Cancel" {
		t.Fatalf("retry text = %q", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
	if got := hub.invalidations.Load(); got != 1 {
		t.Fatalf("hub.Invalidate calls = %d, want 1", got)
	}
}

func TestOutlineDetachedWriteStoreProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		leaderCancel := rapid.Bool().Draw(rt, "leaderCancel")
		withWaiter := rapid.Bool().Draw(rt, "withWaiter")
		waiterCancel := withWaiter && rapid.Bool().Draw(rt, "waiterCancel")
		outcome := rapid.SampledFrom([]string{"ok", "err", "panic"}).Draw(rt, "outcome")

		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			rt.Fatalf("openWriteStore: %v", err)
		}
		waitAttached := make(chan struct{}, 1)
		store.onWait = func(string) {
			select {
			case waitAttached <- struct{}{}:
			default:
			}
		}

		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var execs atomic.Int32

		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		defer cancelLeader()

		type callResult struct {
			text     string
			err      error
			panicked bool
		}
		leaderCh := make(chan callResult, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					leaderCh <- callResult{panicked: true}
				}
			}()
			txt, err := store.commit(leaderCtx, "req-prop", "sha256:prop-key", "", func() (string, error) {
				execs.Add(1)
				select {
				case started <- struct{}{}:
				default:
				}
				<-release
				switch outcome {
				case "ok":
					return "created-ok", nil
				case "err":
					return "", errors.New("upstream error")
				default:
					panic("synthetic panic")
				}
			})
			leaderCh <- callResult{text: txt, err: err}
		}()

		<-started

		var waiterCh chan callResult
		var cancelWaiter context.CancelFunc
		if withWaiter {
			var waiterCtx context.Context
			waiterCtx, cancelWaiter = context.WithCancel(t.Context())
			defer cancelWaiter()
			waiterCh = make(chan callResult, 1)
			go func() {
				txt, err := store.commit(waiterCtx, "req-prop", "sha256:prop-key", "", func() (string, error) {
					execs.Add(1)
					return "should-not-run", nil
				})
				waiterCh <- callResult{text: txt, err: err}
			}()
			<-waitAttached
		}

		if leaderCancel {
			cancelLeader()
			lr := <-leaderCh
			if lr.panicked || !errors.Is(lr.err, context.Canceled) {
				rt.Fatalf("canceled leader got %+v, want context.Canceled", lr)
			}
		}
		if waiterCancel {
			cancelWaiter()
			wr := <-waiterCh
			if !errors.Is(wr.err, context.Canceled) {
				rt.Fatalf("canceled waiter got %+v, want context.Canceled", wr)
			}
		}

		close(release)

		if !leaderCancel {
			lr := <-leaderCh
			switch outcome {
			case "ok":
				if lr.panicked || lr.err != nil || lr.text != "created-ok" {
					rt.Fatalf("live leader ok got %+v", lr)
				}
			case "err":
				if lr.panicked || lr.err == nil {
					rt.Fatalf("live leader err got %+v", lr)
				}
			case "panic":
				if !lr.panicked {
					rt.Fatalf("live leader panic did not propagate: %+v", lr)
				}
			}
		}
		if withWaiter && !waiterCancel {
			wr := <-waiterCh
			switch outcome {
			case "ok":
				if wr.err != nil || wr.text != "created-ok" {
					rt.Fatalf("live waiter ok got %+v", wr)
				}
			case "err", "panic":
				if wr.err == nil || !strings.Contains(wr.err.Error(), "unknown") {
					rt.Fatalf("live waiter %s got %+v, want unknown error", outcome, wr)
				}
			}
		}

		// Ensure background goroutine settles before inspecting disk store.
		finalText, finalErr := store.commit(t.Context(), "req-prop", "sha256:prop-key", "", func() (string, error) {
			execs.Add(1)
			return "should-not-run", nil
		})
		if got := execs.Load(); got != 1 {
			rt.Fatalf("fn executed %d times, want 1", got)
		}
		if outcome == "ok" {
			if finalErr != nil || finalText != "created-ok" {
				rt.Fatalf("post-settle replay ok got (%q, %v)", finalText, finalErr)
			}
		} else {
			if finalErr == nil {
				rt.Fatalf("post-settle retry on %s unexpectedly succeeded", outcome)
			}
		}

		reopened, err := openWriteStore(dir)
		if err != nil {
			rt.Fatalf("reopen writeStore: %v", err)
		}
		rec, ok := reopened.entries["req-prop"]
		if !ok {
			rt.Fatalf("persisted receipt missing")
		}
		if outcome == "ok" && (rec.Status != "done" || rec.Text != "created-ok") {
			rt.Fatalf("reopened receipt = %+v, want done/created-ok", rec)
		}
		if outcome != "ok" && rec.Status != "pending" {
			rt.Fatalf("reopened receipt = %+v, want pending", rec)
		}
	})
}
