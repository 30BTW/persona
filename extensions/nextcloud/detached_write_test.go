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

type nextcloudTestHub struct {
	invalidations atomic.Int32
}

func (h *nextcloudTestHub) Invalidate(string) error {
	h.invalidations.Add(1)
	return nil
}

func TestNextcloudCreateNoteDetachedFromLeaderCancel(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	var reqCanceled atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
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
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	waitAttached := make(chan struct{}, 1)
	store.onWait = func() {
		select {
		case waitAttached <- struct{}{}:
		default:
		}
	}

	hub := &nextcloudTestHub{}
	cl := newClient(srv.URL, testUsername, testPassword)
	cl.http = srv.Client()
	a := &app{client: cl, hub: hub, receipts: store}

	rawArgs, _ := json.Marshal(createArgs{
		Path: "Notes/detached.md",
		Text: "# Detached\nBody text.",
	})

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()

	type res struct {
		out actionResult
		err error
	}
	leaderCh := make(chan res, 1)
	go func() {
		out, err := a.doAction(leaderCtx, "nc-detach-1", "nextcloud_create_note", rawArgs)
		leaderCh <- res{out, err}
	}()

	<-started

	waiterCh := make(chan res, 1)
	go func() {
		out, err := a.doAction(t.Context(), "nc-detach-1", "nextcloud_create_note", rawArgs)
		waiterCh <- res{out, err}
	}()

	<-waitAttached

	cancelLeader()
	lr := <-leaderCh
	if !errors.Is(lr.err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", lr.err)
	}

	close(release)

	wr := <-waiterCh
	if wr.err != nil {
		t.Fatalf("waiter failed after leader cancel: %v", wr.err)
	}
	wantText := "Created Nextcloud Markdown note: Notes/detached.md"
	if wr.out.Text != wantText {
		t.Fatalf("waiter text = %q, want %q", wr.out.Text, wantText)
	}
	if reqCanceled.Load() {
		t.Fatalf("upstream WebDAV PUT was canceled by leader cancellation")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream PUT calls = %d, want 1", got)
	}
	if got := hub.invalidations.Load(); got != 1 {
		t.Fatalf("hub.Invalidate calls = %d, want 1", got)
	}
	if st := a.status(); st["last_sync"] == nil {
		t.Fatalf("expected status last_sync after detached write completion, got %#v", st)
	}

	// Reopen from disk and confirm replay works without calling upstream or re-invalidating.
	reopened, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reopen writeStore: %v", err)
	}
	a.receipts = reopened
	replay, err := a.doAction(t.Context(), "nc-detach-1", "nextcloud_create_note", rawArgs)
	if err != nil {
		t.Fatalf("replay after reopen failed: %v", err)
	}
	if replay.Text != wantText {
		t.Fatalf("replay text = %q, want %q", replay.Text, wantText)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream calls after replay = %d, want 1", got)
	}
	if got := hub.invalidations.Load(); got != 1 {
		t.Fatalf("hub.Invalidate calls after replay = %d, want 1", got)
	}
}

func TestNextcloudDetachedWriteStoreProperty(t *testing.T) {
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
		store.onWait = func() {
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
			replayed bool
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
			txt, rep, err := store.commitWithKeys(leaderCtx, "nc-prop", "sha256:prop", "", nil, func() (string, error) {
				execs.Add(1)
				select {
				case started <- struct{}{}:
				default:
				}
				<-release
				switch outcome {
				case "ok":
					return "note-created", nil
				case "err":
					return "", errors.New("dav failure")
				default:
					panic("synthetic panic")
				}
			})
			leaderCh <- callResult{text: txt, replayed: rep, err: err}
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
				txt, rep, err := store.commitWithKeys(waiterCtx, "nc-prop", "sha256:prop", "", nil, func() (string, error) {
					execs.Add(1)
					return "should-not-run", nil
				})
				waiterCh <- callResult{text: txt, replayed: rep, err: err}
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
				if lr.panicked || lr.err != nil || lr.text != "note-created" || lr.replayed {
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
				if wr.err != nil || wr.text != "note-created" || !wr.replayed {
					rt.Fatalf("live waiter ok got %+v", wr)
				}
			case "err", "panic":
				if wr.err == nil || !strings.Contains(wr.err.Error(), "unknown") {
					rt.Fatalf("live waiter %s got %+v, want unknown error", outcome, wr)
				}
			}
		}

		finalText, finalRep, finalErr := store.commitWithKeys(t.Context(), "nc-prop", "sha256:prop", "", nil, func() (string, error) {
			execs.Add(1)
			return "should-not-run", nil
		})
		if got := execs.Load(); got != 1 {
			rt.Fatalf("fn executed %d times, want 1", got)
		}
		if outcome == "ok" {
			if finalErr != nil || finalText != "note-created" || !finalRep {
				rt.Fatalf("post-settle replay ok got (%q, %v, %v)", finalText, finalRep, finalErr)
			}
		} else if finalErr == nil {
			rt.Fatalf("post-settle retry on %s unexpectedly succeeded", outcome)
		}

		reopened, err := openWriteStore(dir)
		if err != nil {
			rt.Fatalf("reopen writeStore: %v", err)
		}
		rec, ok := reopened.entries["nc-prop"]
		if !ok {
			rt.Fatalf("persisted receipt missing")
		}
		if outcome == "ok" && (rec.Status != "done" || rec.Text != "note-created") {
			rt.Fatalf("reopened receipt = %+v, want done/note-created", rec)
		}
		if outcome != "ok" && rec.Status != "pending" {
			rt.Fatalf("reopened receipt = %+v, want pending", rec)
		}
	})
}
