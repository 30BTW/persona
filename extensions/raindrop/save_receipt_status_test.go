package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

type raindropTestHub struct {
	invalidations atomic.Int32
}

func (h *raindropTestHub) Invalidate(string) error {
	h.invalidations.Add(1)
	return nil
}

func TestRaindropUnconfiguredSaveDoesNotPoisonReceipt(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":true,"item":{"_id":42,"title":"Saved","link":"https://example.com/a"}}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := openSaveStore(dir)
	if err != nil {
		t.Fatalf("openSaveStore: %v", err)
	}
	hub := &raindropTestHub{}
	a := &app{api: newAPIClient(srv.URL, ""), hub: hub, receipts: store}
	args := json.RawMessage(`{"url":"https://example.com/a"}`)

	// Calling saveOnce while unconfigured must fail with errMissingToken and
	// must NOT persist a pending receipt on disk.
	if _, err := a.saveOnce(t.Context(), "req-unconf-1", args); !errors.Is(err, errMissingToken) {
		t.Fatalf("unconfigured saveOnce err = %v, want errMissingToken", err)
	}
	reopened, err := openSaveStore(dir)
	if err != nil {
		t.Fatalf("reopen saveStore: %v", err)
	}
	if _, exists := reopened.entries["req-unconf-1"]; exists {
		t.Fatalf("unconfigured saveOnce poisoned receipt store with %+v", reopened.entries["req-unconf-1"])
	}

	// Configuring a valid token and retrying the same request_id must now succeed.
	c := newAPIClient(srv.URL, "valid-token")
	c.http = srv.Client()
	a.api = c
	a.receipts = reopened
	item, err := a.saveOnce(t.Context(), "req-unconf-1", args)
	if err != nil {
		t.Fatalf("retry after configuring token failed: %v", err)
	}
	if item.ID != 42 || calls.Load() != 1 {
		t.Fatalf("item=%+v calls=%d, want ID=42 calls=1", item, calls.Load())
	}
}

func TestRaindropReplayDoesNotClearStatusErrorOrReInvalidate(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":true,"item":{"_id":7,"title":"Doc","link":"https://example.com/doc"}}`))
	}))
	defer srv.Close()

	store, err := openSaveStore(t.TempDir())
	if err != nil {
		t.Fatalf("openSaveStore: %v", err)
	}
	hub := &raindropTestHub{}
	c := newAPIClient(srv.URL, "valid-token")
	c.http = srv.Client()
	a := &app{api: c, hub: hub, receipts: store}
	args := json.RawMessage(`{"url":"https://example.com/doc"}`)

	if _, err := a.saveOnce(t.Context(), "req-replay-1", args); err != nil {
		t.Fatalf("first saveOnce: %v", err)
	}
	if got := hub.invalidations.Load(); got != 1 {
		t.Fatalf("invalidations after first save = %d, want 1", got)
	}

	// Simulate token revocation after the initial save.
	a.record(c, errBadToken)
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("status before replay = %+v, want not_signed_in", st)
	}

	// Replaying the saved receipt must not contact upstream, must not clear errBadToken,
	// and must not re-invalidate the page.
	item, err := a.saveOnce(t.Context(), "req-replay-1", args)
	if err != nil {
		t.Fatalf("replay saveOnce: %v", err)
	}
	if item.ID != 7 || calls.Load() != 1 {
		t.Fatalf("replay item=%+v calls=%d, want ID=7 calls=1", item, calls.Load())
	}
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("replay forged healthy status over errBadToken: %+v", st)
	}
	if got := hub.invalidations.Load(); got != 1 {
		t.Fatalf("replay triggered extra invalidations: %d, want 1", got)
	}
}

func TestRaindropLeaderCancelStillRecordsStatusAndInvalidates(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":true,"item":{"_id":99,"title":"Detached","link":"https://example.com/detached"}}`))
	}))
	defer srv.Close()

	store, err := openSaveStore(t.TempDir())
	if err != nil {
		t.Fatalf("openSaveStore: %v", err)
	}
	hub := &raindropTestHub{}
	c := newAPIClient(srv.URL, "valid-token")
	c.http = srv.Client()
	a := &app{api: c, hub: hub, receipts: store}
	args := json.RawMessage(`{"url":"https://example.com/detached"}`)

	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()

	errCh := make(chan error, 1)
	go func() {
		_, err := a.saveOnce(leaderCtx, "req-solo-detach", args)
		errCh <- err
	}()

	<-started
	cancelLeader()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}

	close(release)

	// Wait for background save to settle via replay (which must not invalidate again).
	item, err := a.saveOnce(t.Context(), "req-solo-detach", args)
	if err != nil {
		t.Fatalf("post-cancel replay: %v", err)
	}
	if item.ID != 99 {
		t.Fatalf("item.ID = %d, want 99", item.ID)
	}
	if st := a.status(); st["last_sync"] == nil {
		t.Fatalf("detached write completion failed to record last_sync: %+v", st)
	}
	if got := hub.invalidations.Load(); got != 1 {
		t.Fatalf("hub.Invalidate calls = %d, want 1", got)
	}
}

func TestRaindropSaveStatusAndReceiptProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		configured := rapid.Bool().Draw(rt, "configured")
		upstreamStatus := rapid.SampledFrom([]int{http.StatusOK, http.StatusUnauthorized, http.StatusTooManyRequests}).Draw(rt, "upstreamStatus")
		replays := rapid.IntRange(1, 3).Draw(rt, "replays")

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if upstreamStatus != http.StatusOK {
				w.WriteHeader(upstreamStatus)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":true,"item":{"_id":11,"title":"Prop","link":"https://example.com/p"}}`))
		}))
		defer srv.Close()

		dir := t.TempDir()
		store, err := openSaveStore(dir)
		if err != nil {
			rt.Fatalf("openSaveStore: %v", err)
		}
		hub := &raindropTestHub{}
		tok := ""
		if configured {
			tok = "valid-token"
		}
		c := newAPIClient(srv.URL, tok)
		c.http = srv.Client()
		a := &app{api: c, hub: hub, receipts: store}
		args := json.RawMessage(`{"url":"https://example.com/p"}`)

		_, err = a.saveOnce(t.Context(), "req-prop", args)
		if !configured {
			if !errors.Is(err, errMissingToken) {
				rt.Fatalf("unconfigured err = %v, want errMissingToken", err)
			}
			if calls.Load() != 0 || hub.invalidations.Load() != 0 {
				rt.Fatalf("unconfigured made calls=%d inv=%d", calls.Load(), hub.invalidations.Load())
			}
			reopened, rerr := openSaveStore(dir)
			if rerr != nil {
				rt.Fatalf("reopen: %v", rerr)
			}
			if len(reopened.entries) != 0 {
				rt.Fatalf("unconfigured left %d receipts on disk", len(reopened.entries))
			}
			return
		}

		if upstreamStatus == http.StatusOK {
			if err != nil {
				rt.Fatalf("ok save failed: %v", err)
			}
			if hub.invalidations.Load() != 1 || calls.Load() != 1 {
				rt.Fatalf("first ok save calls=%d inv=%d, want 1/1", calls.Load(), hub.invalidations.Load())
			}
			a.record(c, errRateLimited)
			for i := 0; i < replays; i++ {
				if _, rerr := a.saveOnce(t.Context(), "req-prop", args); rerr != nil {
					rt.Fatalf("replay %d failed: %v", i, rerr)
				}
			}
			if calls.Load() != 1 || hub.invalidations.Load() != 1 {
				rt.Fatalf("replays caused calls=%d inv=%d, want 1/1", calls.Load(), hub.invalidations.Load())
			}
			if st := a.status(); st["state"] != "rate_limited" {
				rt.Fatalf("replay overwrote rate_limited status: %+v", st)
			}
			return
		}

		if err == nil {
			rt.Fatalf("expected error for HTTP %d", upstreamStatus)
		}
		if hub.invalidations.Load() != 0 {
			rt.Fatalf("failed save invalidated page")
		}
		wantState := "not_signed_in"
		if upstreamStatus == http.StatusTooManyRequests {
			wantState = "rate_limited"
		}
		if st := a.status(); st["state"] != wantState {
			rt.Fatalf("failed save status = %+v, want state %q", st, wantState)
		}
	})
}
