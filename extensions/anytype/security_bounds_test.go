package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type countingHub struct {
	mu    sync.Mutex
	calls []string
}

func (h *countingHub) Invalidate(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, id)
	return nil
}

func (h *countingHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func TestTwoPhaseLockDistinctWritesAndOfflineReplaysDoNotBlock(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/spaces/space-1/types":
			_, _ = w.Write([]byte(`{"data":[{"id":"type-page","key":"page","name":"Page","layout":"basic"}],"pagination":{"offset":0,"limit":50,"total":1,"has_more":false}}`))
		case "/v1/spaces/space-1/objects":
			var in createObjectRequest
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Name == "Slow" {
				close(firstStarted)
				<-releaseFirst
			}
			item := sampleObject()
			item.ID, item.Name = "obj-"+in.Name, in.Name
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(objectAnswer{Object: item})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	doneArgs := []byte(`{"space_id":"space-1","type_key":"page","name":"Done","body":"Body"}`)
	firstDoneText, err := a.doAction(t.Context(), "req-done", "anytype_create_object", doneArgs)
	if err != nil {
		t.Fatalf("seed write failed: %v", err)
	}

	slowErrCh := make(chan error, 1)
	go func() {
		_, err := a.doAction(t.Context(), "req-slow", "anytype_create_object", []byte(`{"space_id":"space-1","type_key":"page","name":"Slow","body":"Body"}`))
		slowErrCh <- err
	}()
	<-firstStarted

	// While req-slow is blocked in remote I/O, both an offline replay (req-done) and a distinct
	// request_id (req-fast) must complete BEFORE releaseFirst is ever closed.
	replayOut, err := a.doAction(t.Context(), "req-done", "anytype_create_object", doneArgs)
	if err != nil || replayOut["text"] != firstDoneText["text"] {
		close(releaseFirst)
		t.Fatalf("offline replay while another write was in flight: out=%v err=%v", replayOut, err)
	}
	fastOut, err := a.doAction(t.Context(), "req-fast", "anytype_create_object", []byte(`{"space_id":"space-1","type_key":"page","name":"Fast","body":"Body"}`))
	if err != nil || !strings.Contains(fastOut["text"].(string), "obj-Fast") {
		close(releaseFirst)
		t.Fatalf("distinct request_id while another write was in flight: out=%v err=%v", fastOut, err)
	}

	close(releaseFirst)
	if err := <-slowErrCh; err != nil {
		t.Fatalf("first write failed: %v", err)
	}
}

func TestSingleflightCoalesceMismatchCancelAndPanicSafety(t *testing.T) {
	t.Run("matching waiter reuses first result with single create and single invalidate", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		waiterWaiting := make(chan struct{})
		var creates atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/spaces/space-1/types":
				_, _ = w.Write([]byte(`{"data":[{"id":"type-page","key":"page","name":"Page","layout":"basic"}],"pagination":{"offset":0,"limit":50,"total":1,"has_more":false}}`))
			case "/v1/spaces/space-1/objects":
				creates.Add(1)
				close(started)
				<-release
				item := sampleObject()
				item.ID, item.Name = "obj-coalesced", "Coalesced"
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(objectAnswer{Object: item})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		store := newWriteStore("")
		var waitOnce sync.Once
		store.onWait = func() { waitOnce.Do(func() { close(waiterWaiting) }) }
		hub := &countingHub{}
		a := &app{client: newClient(srv.URL, testToken), hub: hub, receipts: store}
		args := []byte(`{"space_id":"space-1","type_key":"page","name":"Coalesced","body":"Body"}`)

		type result struct {
			out map[string]any
			err error
		}
		primaryCh := make(chan result, 1)
		go func() {
			out, err := a.doAction(t.Context(), "req-sf", "anytype_create_object", args)
			primaryCh <- result{out, err}
		}()
		<-started

		waiterCh := make(chan result, 1)
		go func() {
			out, err := a.doAction(t.Context(), "req-sf", "anytype_create_object", args)
			waiterCh <- result{out, err}
		}()
		<-waiterWaiting

		// Overlapping mismatched request_id fails immediately without waiting on release.
		if _, err := a.doAction(t.Context(), "req-sf", "anytype_create_object", []byte(`{"space_id":"space-1","type_key":"page","name":"Different","body":"Body"}`)); err == nil || !strings.Contains(err.Error(), "different") {
			close(release)
			t.Fatalf("overlapping mismatch must fail immediately, got %v", err)
		}

		close(release)
		r1 := <-primaryCh
		r2 := <-waiterCh
		if r1.err != nil || r2.err != nil {
			t.Fatalf("coalesced calls failed: r1=%v r2=%v", r1.err, r2.err)
		}
		if r1.out["text"] != r2.out["text"] {
			t.Fatalf("coalesced texts differ: %v vs %v", r1.out, r2.out)
		}
		if got := creates.Load(); got != 1 {
			t.Fatalf("expected 1 upstream create, got %d", got)
		}
		if got := hub.count(); got != 1 {
			t.Fatalf("expected 1 hub invalidation, got %d", got)
		}
	})

	t.Run("waiter cancellation returns ctx.Err without aborting primary write", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		waiterWaiting := make(chan struct{})

		store := newWriteStore("")
		var waitOnce sync.Once
		store.onWait = func() { waitOnce.Do(func() { close(waiterWaiting) }) }

		primaryCh := make(chan error, 1)
		go func() {
			_, _, err := store.commitWithKeys(t.Context(), "req-cancel", "k1", "", nil, func() (string, error) {
				close(started)
				<-release
				return "done-text", nil
			})
			primaryCh <- err
		}()
		<-started

		waitCtx, cancelWait := context.WithCancel(t.Context())
		waiterCh := make(chan error, 1)
		go func() {
			_, _, err := store.commitWithKeys(waitCtx, "req-cancel", "k1", "", nil, func() (string, error) {
				return "must-not-run", nil
			})
			waiterCh <- err
		}()
		<-waiterWaiting
		cancelWait()

		if err := <-waiterCh; !errors.Is(err, context.Canceled) {
			close(release)
			t.Fatalf("cancelled waiter returned %v, want context.Canceled", err)
		}
		close(release)
		if err := <-primaryCh; err != nil {
			t.Fatalf("primary write failed after waiter cancelled: %v", err)
		}
		text, replayed, err := store.commitWithKeys(t.Context(), "req-cancel", "k1", "", nil, func() (string, error) {
			return "must-not-run", nil
		})
		if err != nil || !replayed || text != "done-text" {
			t.Fatalf("replay after primary completion: text=%q replayed=%v err=%v", text, replayed, err)
		}
	})

	t.Run("primary panic wakes waiters cleanly and leaves pending receipt fail-closed", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		waiterWaiting := make(chan struct{})

		store := newWriteStore("")
		var waitOnce sync.Once
		store.onWait = func() { waitOnce.Do(func() { close(waiterWaiting) }) }

		panicked := make(chan any, 1)
		go func() {
			defer func() { panicked <- recover() }()
			_, _, _ = store.commitWithKeys(t.Context(), "req-panic", "k-panic", "", nil, func() (string, error) {
				close(started)
				<-release
				panic("synthetic panic")
			})
		}()
		<-started

		waiterCh := make(chan error, 1)
		go func() {
			_, _, err := store.commitWithKeys(t.Context(), "req-panic", "k-panic", "", nil, func() (string, error) {
				return "must-not-run", nil
			})
			waiterCh <- err
		}()
		<-waiterWaiting
		close(release)

		if rec := <-panicked; rec == nil {
			t.Fatal("expected primary goroutine to panic")
		}
		if err := <-waiterCh; err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Fatalf("waiter after primary panic got %v, want unknown outcome error", err)
		}
		// Subsequent retry must fail closed without deadlocking or re-running fn.
		if _, _, err := store.commitWithKeys(t.Context(), "req-panic", "k-panic", "", nil, func() (string, error) {
			return "must-not-run", nil
		}); err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Fatalf("subsequent retry after panic got %v, want unknown outcome error", err)
		}
	})
}

func TestFinalWriteFailureRollsBackMemoryToPending(t *testing.T) {
	t.Run("via injected write failure", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		var writes atomic.Int32
		store.writeFn = func(path string, data []byte) error {
			if writes.Add(1) == 2 {
				return errors.New("synthetic disk full")
			}
			return os.WriteFile(path, data, 0o600)
		}

		_, err = store.commit("req-diverge", "key-1", func() (string, error) {
			return "Created object-1", nil
		})
		if err == nil || !strings.Contains(err.Error(), "inspect") {
			t.Fatalf("expected final write failure error, got %v", err)
		}
		if got := store.entries["req-diverge"].Status; got != "pending" {
			t.Fatalf("in-memory receipt status after failed final write = %q, want pending", got)
		}
		store.writeFn = nil
		if _, err := store.commit("req-diverge", "key-1", func() (string, error) { return "should-not-run", nil }); err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Fatalf("retry after failed final persistence got %v, want unknown outcome error", err)
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := reloaded.entries["req-diverge"].Status; got != "pending" {
			t.Fatalf("reloaded receipt status = %q, want pending", got)
		}
	})

	t.Run("via read-only directory permissions", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permission bits")
		}
		dir := filepath.Join(t.TempDir(), "data")
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

		_, err = store.commit("req-perm", "key-1", func() (string, error) {
			if chErr := os.Chmod(dir, 0o500); chErr != nil {
				return "", chErr
			}
			return "Created object-1", nil
		})
		if err == nil {
			t.Fatal("expected final write persistence failure in read-only directory")
		}
		_ = os.Chmod(dir, 0o700)
		if got := store.entries["req-perm"].Status; got != "pending" {
			t.Fatalf("in-memory status = %q, want pending", got)
		}
	})
}

func TestHashedReceiptKeysPreventStartupSelfDestructionAndKeepLegacyReplay(t *testing.T) {
	f := newFakeAnytype(t)
	a := f.app()
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store

	largeBody := strings.Repeat("知", 30000)
	for i := range 25 {
		args, _ := json.Marshal(createArgs{
			SpaceID: "space-1",
			TypeKey: "page",
			Name:    fmt.Sprintf("Note %d", i),
			Body:    largeBody,
		})
		if _, err := a.doAction(t.Context(), fmt.Sprintf("req-large-%d", i), "anytype_create_object", args); err != nil {
			t.Fatalf("create %d failed: %v", i, err)
		}
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reopening write store after 25 large creates failed: %v", err)
	}
	if len(reloaded.entries) != 25 {
		t.Fatalf("reloaded entries = %d, want 25", len(reloaded.entries))
	}

	// Verify legacy plaintext receipt on disk still replays cleanly without hitting upstream.
	legacyArgs := createArgs{SpaceID: "space-1", TypeKey: "page", Name: "Legacy", Body: "Legacy body"}
	legacyRaw, _ := json.Marshal(legacyArgs)
	reloaded.entries["legacy-done"] = writeReceipt{Key: string(legacyRaw), Status: "done", Text: "Created legacy"}
	a.receipts = reloaded
	f.srv.Close()
	out, err := a.doAction(t.Context(), "legacy-done", "anytype_create_object", legacyRaw)
	if err != nil || out["text"] != "Created legacy" {
		t.Fatalf("legacy offline replay failed: out=%v err=%v", out, err)
	}
}

func TestOfflineReplayPreservesStatusAndDoesNotInvalidateOrTouchUpstream(t *testing.T) {
	f := newFakeAnytype(t)
	hub := &countingHub{}
	a := f.app()
	a.hub = hub
	args := []byte(`{"space_id":"space-1","type_key":"page","name":"Spec","body":"Body"}`)
	if _, err := a.doAction(t.Context(), "req-offline", "anytype_create_object", args); err != nil {
		t.Fatalf("initial create failed: %v", err)
	}
	if hub.count() != 1 {
		t.Fatalf("expected 1 invalidation after create, got %d", hub.count())
	}

	// Simulate an active auth error + offline upstream; replay must still return cached text
	// WITHOUT clearing errToken and WITHOUT triggering another invalidation.
	a.record(errToken)
	f.srv.Close()
	if _, err := a.doAction(t.Context(), "req-offline", "anytype_create_object", args); err != nil {
		t.Fatalf("offline replay failed: %v", err)
	}
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("offline replay cleared active auth error: %+v", st)
	}
	if hub.count() != 1 {
		t.Fatalf("offline replay triggered extra hub invalidation: %d", hub.count())
	}
}

func TestWriteActionPreflightGuardsAndErrorRecording(t *testing.T) {
	args := []byte(`{"space_id":"space-1","type_key":"page","name":"Spec","body":"Body"}`)

	t.Run("unconfigured client does not reserve pending entry", func(t *testing.T) {
		a := newApp()
		if _, err := a.doAction(t.Context(), "req-unconf", "anytype_create_object", args); err == nil {
			t.Fatal("expected unconfigured error")
		}
		if len(a.receipts.entries) != 0 {
			t.Fatalf("unconfigured call wrote pending receipt: %+v", a.receipts.entries)
		}
	})

	t.Run("cancelled context does not reserve pending entry", func(t *testing.T) {
		f := newFakeAnytype(t)
		a := f.app()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := a.doAction(ctx, "req-ctx", "anytype_create_object", args); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if len(a.receipts.entries) != 0 {
			t.Fatalf("cancelled call wrote pending receipt: %+v", a.receipts.entries)
		}
	})

	t.Run("nil write store fails closed instead of losing idempotency", func(t *testing.T) {
		f := newFakeAnytype(t)
		a := &app{client: newClient(f.srv.URL, testToken), receipts: nil}
		if _, err := a.doAction(t.Context(), "req-nil-store", "anytype_create_object", args); err == nil {
			t.Fatal("expected error when write store is nil")
		}
	})

	t.Run("auth failure during types preflight updates connector status", func(t *testing.T) {
		f := newFakeAnytype(t)
		a := &app{client: newClient(f.srv.URL, "wrong-token"), receipts: newWriteStore("")}
		if _, err := a.doAction(t.Context(), "req-auth", "anytype_create_object", args); !errors.Is(err, errToken) {
			t.Fatalf("expected errToken, got %v", err)
		}
		if st := a.status(); st["state"] != "not_signed_in" {
			t.Fatalf("auth error during doAction was not recorded in status: %+v", st)
		}
		if len(a.receipts.entries) != 0 {
			t.Fatalf("failed preflight wrote pending receipt: %+v", a.receipts.entries)
		}
	})

	t.Run("type discovery pagination is bounded against 1-item pages", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"t","key":"other","name":"Other","layout":"basic"}],"pagination":{"offset":0,"limit":1,"total":999,"has_more":true}}`))
		}))
		t.Cleanup(srv.Close)
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		if _, err := a.doAction(t.Context(), "req-types-cap", "anytype_create_object", args); err == nil {
			t.Fatal("expected missing compatible type error")
		}
		if got := calls.Load(); got != maxTypePages {
			t.Fatalf("type discovery sent %d requests, want %d", got, maxTypePages)
		}
	})
}

func TestWriteStoreSecurityAndValidationBounds(t *testing.T) {
	t.Run("symlink receipt file rejected on open and write", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "write-receipts.json")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore followed symlink write-receipts.json")
		}
		s := newWriteStore(link)
		s.entries["r1"] = writeReceipt{Key: "k", Status: "done"}
		if err := s.write(); err == nil {
			t.Fatal("write() wrote through symlink write-receipts.json")
		}
	})

	t.Run("symlink data dir rejected on open and write", func(t *testing.T) {
		target := t.TempDir()
		linkDir := filepath.Join(t.TempDir(), "linkdir")
		if err := os.Symlink(target, linkDir); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(linkDir); err == nil {
			t.Fatal("openWriteStore followed symlink data directory")
		}
		s := newWriteStore(filepath.Join(linkDir, "write-receipts.json"))
		s.entries["r1"] = writeReceipt{Key: "k", Status: "done"}
		if err := s.write(); err == nil {
			t.Fatal("write() wrote inside symlink data directory")
		}
	})

	t.Run("oversized receipt file rejected before reading into memory", func(t *testing.T) {
		dir := t.TempDir()
		f, err := os.Create(filepath.Join(dir, "write-receipts.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(maxReceiptStoreBytes + 4096); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted oversized file")
		}
	})

	t.Run("over-capacity, duplicate keys, whitespace ID, control ID and empty key rejected", func(t *testing.T) {
		badPayloads := map[string][]byte{
			"duplicate keys": []byte(`{"r1":{"key":"k1","status":"done"},"r1":{"key":"k2","status":"done"}}`),
			"trailing token": []byte(`{"r1":{"key":"k1","status":"done"}} }`),
			"whitespace id":  []byte(`{"   ":{"key":"k","status":"done"}}`),
			"control id":     []byte("{\"r1\\n\":{\"key\":\"k\",\"status\":\"done\"}}"),
			"bidi id":        []byte("{\"r1\\u202e\":{\"key\":\"k\",\"status\":\"done\"}}"),
			"empty key":      []byte(`{"r1":{"key":"","status":"done"}}`),
			"bad status":     []byte(`{"r1":{"key":"k","status":"other"}}`),
		}
		overCap := make(map[string]writeReceipt, maxReceiptEntries+4)
		for i := range maxReceiptEntries + 4 {
			overCap[fmt.Sprintf("id-%d", i)] = writeReceipt{Key: "k", Status: "done"}
		}
		badPayloads["over-capacity"], _ = json.Marshal(overCap)

		for name, raw := range badPayloads {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(dir); err == nil {
				t.Errorf("openWriteStore accepted invalid store (%s)", name)
			}
		}
	})

	t.Run("nil store and nil fn do not panic", func(t *testing.T) {
		var nilStore *writeStore
		if _, err := nilStore.commit("r1", "k1", func() (string, error) { return "x", nil }); err == nil {
			t.Fatal("nil store unexpectedly succeeded")
		}
		s := &writeStore{}
		if _, err := s.commit("r1", "k1", nil); err == nil {
			t.Fatal("nil fn unexpectedly succeeded")
		}
		if text, err := s.commit("r1", "k1", func() (string, error) { return "ok", nil }); err != nil || text != "ok" {
			t.Fatalf("zero-value store commit failed: text=%q err=%v", text, err)
		}
	})
}

func TestUIDraftIDBoundsAndConfirmGuard(t *testing.T) {
	f := newFakeAnytype(t)
	a := f.app()
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store

	// 119-byte DraftID exceeds maxDraftIDBytes (118) so "ui-create:" prefix can never exceed 128 bytes.
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{
		State: ext.EncodeState(pageState{Mode: "review-create", SpaceID: "space-1", DraftID: strings.Repeat("d", maxDraftIDBytes+1)}),
	}}); err == nil {
		t.Fatal("readState accepted DraftID longer than maxDraftIDBytes")
	}

	// Exactly maxDraftIDBytes (118) succeeds and reloads cleanly after restart.
	draftMax := strings.Repeat("d", maxDraftIDBytes)
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		Action:    "confirm-create",
		State: ext.EncodeState(pageState{
			Mode:    "review-create",
			SpaceID: "space-1",
			TypeKey: "page",
			Name:    "Title",
			Body:    "Body",
			DraftID: draftMax,
		}),
	}})
	if err != nil || !res.Pop {
		t.Fatalf("confirm-create with exact maxDraftIDBytes failed: res=%+v err=%v", res, err)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("reload after maxDraftIDBytes create failed: %v", err)
	}

	// confirm-create outside review-create mode must fail closed.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		Action:    "confirm-create",
		State: ext.EncodeState(pageState{
			Mode:    "create",
			SpaceID: "space-1",
			TypeKey: "page",
			Name:    "Title",
			Body:    "Body",
			DraftID: "draft-2",
		}),
	}}); err == nil {
		t.Fatal("confirm-create accepted non-review-create mode")
	}
}

func TestLifecycleReInitNilGuardsAndStrictConfig(t *testing.T) {
	var nilApp *app
	if _, err := nilApp.init(t.Context(), nil, nil); err == nil {
		t.Fatal("nil app init unexpectedly succeeded")
	}
	if st := nilApp.status(); st["state"] != "not_configured" {
		t.Fatalf("nil app status = %+v", st)
	}
	if _, err := nilApp.callTool(t.Context(), "anytype_spaces", nil); err == nil {
		t.Fatal("nil app callTool unexpectedly succeeded")
	}
	if _, err := nilApp.connector(t.Context(), "status", nil); err == nil {
		t.Fatal("nil app connector unexpectedly succeeded")
	}

	f := newFakeAnytype(t)
	a := newApp()
	if _, err := a.init(t.Context(), nil, nil); err == nil {
		t.Fatal("nil init params unexpectedly succeeded")
	}

	// Duplicate or case-folded config keys rejected; forward-compatible unknown config keys tolerated.
	for _, badCfg := range []string{
		`{"instance_url":"http://127.0.0.1:31009","instance_url":"https://evil.example.com"}`,
		`{"INSTANCE_URL":"http://127.0.0.1:31009"}`,
		`{"instance_url":"http://127.0.0.1:31009"} }`,
	} {
		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(badCfg),
			Secrets: map[string]string{"api_key": testToken},
		}}, nil); err == nil {
			t.Errorf("init accepted invalid config JSON %s", badCfg)
		}
	}

	cfgWithUnknown := json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"future_hub_flag":true}`, f.srv.URL))
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgWithUnknown,
		Secrets: map[string]string{"api_key": testToken},
	}}, nil); err != nil {
		t.Fatalf("init rejected forward-compatible config field: %v", err)
	}

	a.record(errToken)
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgWithUnknown,
		Secrets: map[string]string{"api_key": testToken},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("re-init kept stale error state: %+v", st)
	}

	// Re-init with cleared api_key resets credentials and prevents old key reuse.
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgWithUnknown,
		Secrets: map[string]string{},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st["state"] != "not_configured" {
		t.Fatalf("unconfigured re-init did not clear state: %+v", st)
	}
	if _, err := a.callTool(t.Context(), "anytype_spaces", json.RawMessage(`{}`)); err == nil {
		t.Fatal("callTool reused cleared API key")
	}
}

func TestAPIKeySecurityRedactionRedirectAndBodyBounds(t *testing.T) {
	t.Run("invalid API keys rejected with errToken without network call", func(t *testing.T) {
		var hit atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit.Store(true)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		badKeys := []string{
			"bad\r\nX-Injected: 1",
			"bad\nkey",
			"bad\tkey",
			"bad\x00key",
			"\x00key",
			"key\x00",
			" \x00key ",
			"\x7fkey",
			"key\x7f",
			" key\x7f\n",
			"\u202ekey",
			"bad\u202ekey",
			"key\u202e",
			" \u2066key\r\n",
			"internal space",
			string([]byte{0xff, 0xfe}),
			strings.Repeat("k", maxAPIKeyBytes+1),
		}
		for _, key := range badKeys {
			a := &app{client: newClient(srv.URL, key), receipts: newWriteStore("")}
			if st := a.status(); st["state"] != "not_signed_in" {
				t.Errorf("status for bad key %q = %+v, want not_signed_in", key, st)
			}
			_, err := a.client.spaces(t.Context(), 0)
			if !errors.Is(err, errToken) {
				t.Errorf("bad key %q returned %v, want errToken", key, err)
			}
		}
		if hit.Load() {
			t.Fatal("invalid API key reached network")
		}
	})

	t.Run("proxy credentials and bearer token redacted from errors and status", func(t *testing.T) {
		secret := "super-secret-anytype-token-999"
		a := &app{client: newClient("http://127.0.0.1:1", secret), receipts: newWriteStore("")}
		a.client.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("proxyconnect tcp: http://alice:proxypass123@proxy.local:8080\nBearer %s Basic dXNlcjpwYXNz", secret)
		})}
		_, err := a.callTool(t.Context(), "anytype_spaces", json.RawMessage(`{}`))
		if err == nil {
			t.Fatal("expected transport error")
		}
		for _, leaked := range []string{"proxypass123", secret, "dXNlcjpwYXNz", "\n"} {
			if strings.Contains(err.Error(), leaked) {
				t.Fatalf("error leaked %q: %v", leaked, err)
			}
			if statusErr, _ := a.status()["error"].(string); strings.Contains(statusErr, leaked) {
				t.Fatalf("status leaked %q: %q", leaked, statusErr)
			}
		}
	})

	t.Run("redirects refused without leaking Authorization header", func(t *testing.T) {
		var secondHit atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			secondHit.Store(true)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(target.Close)

		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusTemporaryRedirect)
		}))
		t.Cleanup(redirector.Close)

		c := newClient(redirector.URL, testToken)
		_, err := c.spaces(t.Context(), 0)
		if !errors.Is(err, errServer) {
			t.Fatalf("redirect returned %v, want errServer", err)
		}
		if secondHit.Load() {
			t.Fatal("HTTP client followed redirect")
		}
	})

	t.Run("oversized and empty 2xx responses fail closed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/spaces":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(strings.Repeat("a", maxResponseBytes+64)))
			case "/v1/spaces/space-1/objects/obj-empty":
				w.WriteHeader(http.StatusOK)
			case "/v1/spaces/space-1/objects/obj-204":
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		c := newClient(srv.URL, testToken)
		if _, err := c.spaces(t.Context(), 0); !errors.Is(err, errOversizedResponse) {
			t.Fatalf("oversized response returned %v, want errOversizedResponse", err)
		}
		if _, err := c.object(t.Context(), "space-1", "obj-empty"); !errors.Is(err, errServer) {
			t.Fatalf("empty 200 response returned %v, want errServer", err)
		}
		if _, err := c.object(t.Context(), "space-1", "obj-204"); !errors.Is(err, errServer) {
			t.Fatalf("empty 204 response returned %v, want errServer", err)
		}
	})

	t.Run("context cancellation and local/404 errors do not poison status", func(t *testing.T) {
		f := newFakeAnytype(t)
		a := f.app()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := a.callTool(ctx, "anytype_spaces", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("cancellation poisoned status: %+v", st)
		}

		if _, err := a.callTool(t.Context(), "anytype_object", json.RawMessage(`{"space_id":"space-1","object_id":"missing"}`)); !errors.Is(err, errNotFound) {
			t.Fatalf("expected errNotFound, got %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("404 poisoned status: %+v", st)
		}

		if _, err := a.callTool(t.Context(), "anytype_objects", json.RawMessage(`{"space_id":".."}`)); err == nil {
			t.Fatal("expected invalid object ID error")
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("validation error poisoned status: %+v", st)
		}
	})
}

func TestInstanceURLObjectIDOffsetAndSearchValidation(t *testing.T) {
	goodURLs := map[string]string{
		"http://127.0.0.1:31009":                "http://127.0.0.1:31009",
		"  http://127.0.0.1:31009\r\n":          "http://127.0.0.1:31009",
		"\thttp://localhost:31009/ \n":          "http://localhost:31009",
		"http://localhost:31009/":               "http://localhost:31009",
		"http://LOCALHOST:31009":                "http://LOCALHOST:31009",
		"http://[::1]:31009":                    "http://[::1]:31009",
		"https://anytype.example.com/api":       "https://anytype.example.com/api",
		" \thttps://anytype.example.com/api/\n": "https://anytype.example.com/api",
	}
	for raw, want := range goodURLs {
		got, err := instanceURL(raw)
		if err != nil || got != want {
			t.Errorf("instanceURL(%q) = (%q, %v), want (%q, nil)", raw, got, err, want)
		}
	}

	badURLs := []string{
		"",
		"   \t\r\n  ",
		"https://anytype.example.com?",
		"https://anytype.example.com#",
		"https://:443",
		"https://anytype.example.com:",
		"https://anytype.example.com:99999",
		"https://anytype.example.com:0",
		"https://anytype.example.com:0080",
		"https://anytype.example.com/a/../b",
		"https://anytype.example.com/a//b",
		"https://anytype.example.com/a/%2e%2e/b",
		"https://anytype.example.com\\@evil.com",
		"\x00https://anytype.example.com",
		"https://anytype.example.com\x00",
		"\x7fhttps://anytype.example.com",
		"https://anytype.example.com\x7f",
		"https://anytype.example.com\r\nX-Injected: 1",
		"https://anytype.example.com/\tpath",
		"https://anytype.example.com/\npath",
		"\u202ehttps://anytype.example.com",
		"https://anytype.example.com\u202e",
		" \u2066https://anytype.example.com\n",
		"https://.",
		"https://..",
		"https://127.0.0.1%2f.evil.com",
		"http://anytype.example.com",
		"https://anytype.example.com/" + strings.Repeat("a", 2050),
	}
	for _, raw := range badURLs {
		if got, err := instanceURL(raw); err == nil {
			t.Errorf("instanceURL(%q) unexpectedly accepted as %q", raw, got)
		}
	}

	for _, okID := range []string{"space-1", "bafyreig" + strings.Repeat("a", 120) + ".258", "obj_123"} {
		if err := validObjectID(okID); err != nil {
			t.Errorf("validObjectID(%q) rejected valid ID: %v", okID, err)
		}
	}

	for _, badID := range []string{
		"", ".", "..", "a/b", `..\admin`, "space?x=1", "space#frag", "space%2e%2e",
		"space-1\u2028Title: Spoofed", "space-1\u202e", "space-1\x1b[31m", " leading",
		string([]byte{0xff}), strings.Repeat("a", maxObjectIDBytes+1),
	} {
		if err := validObjectID(badID); err == nil {
			t.Errorf("validObjectID(%q) unexpectedly accepted", badID)
		}
	}

	if err := validOffset(-1); err == nil {
		t.Error("validOffset(-1) accepted")
	}
	if err := validOffset(math.MaxInt); err == nil {
		t.Error("validOffset(math.MaxInt) accepted")
	}
	if err := validOffset(maxOffset); err != nil {
		t.Errorf("validOffset(maxOffset) rejected: %v", err)
	}

	for _, badQ := range []string{"", "   ", "a\x00b", "a\nb", "a\u202eb", string([]byte{0xff}), strings.Repeat("a", maxQueryChars+1)} {
		if err := validSearchQuery(badQ); err == nil {
			t.Errorf("validSearchQuery(%q) unexpectedly accepted", badQ)
		}
	}
}

func TestStrictDecodingConnectorForwardCompatAndApprovalSpoofing(t *testing.T) {
	f := newFakeAnytype(t)
	a := f.app()

	t.Run("trailing tokens, nesting, duplicate keys, ASCII and Unicode case-folding rejected", func(t *testing.T) {
		badPayloads := []string{
			`{"space_id":"space-1","type_key":"page","name":"T","body":"B"} }`,
			`{"space_id":"space-1","type_key":"page","name":"T","body":"B"} []`,
			`{"space_id":"space-1","space_id":"space-2","type_key":"page","name":"T","body":"B"}`,
			`{"space_id":"space-1","SPACE_ID":"space-2","type_key":"page","name":"T","body":"B"}`,
			`{"SPACE_ID":"space-1","type_key":"page","name":"T","body":"B"}`,
			"{\"space_id\":\"space-1\",\"\u017fpace_id\":\"space-2\",\"type_key\":\"page\",\"name\":\"T\",\"body\":\"B\"}",
			"{\"\u017fpace_id\":\"space-1\",\"type_key\":\"page\",\"name\":\"T\",\"body\":\"B\"}",
			"{\"space_id\":\"space-1\",\"type_\u212aey\":\"page\",\"name\":\"T\",\"body\":\"B\"}",
			`["not-an-object"]`,
		}
		for _, payload := range badPayloads {
			if _, err := describeAction("anytype_create_object", json.RawMessage(payload)); err == nil {
				t.Errorf("describeAction accepted %s", payload)
			}
		}
		deep := strings.Repeat(`{"a":`, maxJSONNestDepth+2) + `1` + strings.Repeat(`}`, maxJSONNestDepth+2)
		if err := checkStrictJSONObject([]byte(deep), maxArgsBytes, true); err == nil {
			t.Fatal("checkStrictJSONObject accepted nesting beyond limit")
		}
	})

	t.Run("cross-tool unknown fields rejected on all tools", func(t *testing.T) {
		cases := []struct {
			tool string
			args string
		}{
			{"anytype_spaces", `{"space_id":"space-1"}`},
			{"anytype_objects", `{"space_id":"space-1","query":"extra"}`},
			{"anytype_search", `{"query":"hello","object_id":"obj-1"}`},
			{"anytype_object", `{"space_id":"space-1","object_id":"object-1","offset":0}`},
		}
		for _, tc := range cases {
			if _, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.args)); err == nil {
				t.Errorf("%s accepted foreign args %s", tc.tool, tc.args)
			}
		}
	})

	t.Run("connector envelope stays forward-compatible while blocking shadowing and bad request_id", func(t *testing.T) {
		out, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"contribution":"anytype","name":"anytype_spaces","args":{},"conversation_id":"conv_1","future_field":123}`))
		if err != nil || out == nil {
			t.Fatalf("connector rejected forward-compatible hub fields: out=%v err=%v", out, err)
		}
		if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"name":"anytype_spaces","NAME":"anytype_search","args":{}}`)); err == nil {
			t.Fatal("connector accepted case-folded duplicate key")
		}
		if _, err := a.connector(t.Context(), "actions.do", json.RawMessage(`{"name":"anytype_create_object","request_id":"req\u202e1","args":{"space_id":"space-1","type_key":"page","name":"T","body":"B"}}`)); err == nil {
			t.Fatal("connector actions.do accepted BiDi control in request_id")
		}
	})

	t.Run("BiDi and Unicode line separators rejected in createArgs", func(t *testing.T) {
		for _, payload := range []string{
			`{"space_id":"space-1","type_key":"page","name":"Safe\u2028Fake: line","body":"Body"}`,
			`{"space_id":"space-1","type_key":"page","name":"Safe\u2029Fake","body":"Body"}`,
			`{"space_id":"space-1","type_key":"page","name":"Safe \u202eoverride","body":"Body"}`,
			`{"space_id":"space-1","type_key":"page","name":"Safe","body":"Body \u2066isolate"}`,
			`{"space_id":"space-1","type_key":"page","name":"Safe","body":"Body \u2028sep"}`,
		} {
			if _, err := describeAction("anytype_create_object", json.RawMessage(payload)); err == nil {
				t.Errorf("describeAction accepted spoofable payload %s", payload)
			}
		}
	})
}

func TestUIBoundsSanitizationAndPaginationCap(t *testing.T) {
	if _, err := readState(nil); err == nil {
		t.Fatal("readState(nil) accepted")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: strings.Repeat(" ", wire.StateMost+10) + "{}"}}); err == nil {
		t.Fatal("readState accepted oversized state")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"objects","M":"create"}`}}); err == nil {
		t.Fatal("readState accepted case-folded duplicate state key")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"bogus"}`}}); err == nil {
		t.Fatal("readState accepted unknown mode")
	}
	if clipText("abc", 0) != "" {
		t.Fatalf("clipText(abc, 0) = %q, want empty", clipText("abc", 0))
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/spaces/space-1/objects":
			_ = json.NewEncoder(w).Encode(pageOf([]knowledgeObject{
				{ID: "ctrl-only", SpaceID: "space-1", Name: "\x01\x02\u202e"},
				{ID: "dup-1", SpaceID: "space-1", Name: "Clean\u202e\nName", Snippet: "Snip\u202e\r\nLine", Type: objectType{Name: "Page\u202e"}},
			}, true))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", Offset: 5000})
	if err != nil {
		t.Fatalf("objects page failed: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("objects page CheckView failed: %v", err)
	}
	if got := calls.Load(); got != maxCollectPages {
		t.Fatalf("collectObjects sent %d requests, want cap %d", got, maxCollectPages)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More must not be exposed once maxCollectPages cap is reached")
	}
	if len(v.Sections[0].Items) != 1 {
		t.Fatalf("expected 1 sanitized item (control-only name filtered out), got %d", len(v.Sections[0].Items))
	}
	if strings.Contains(v.Sections[0].Items[0].Title, "\u202e") || strings.Contains(v.Sections[0].Items[0].Title, "\n") {
		t.Fatalf("row title was not sanitized: %q", v.Sections[0].Items[0].Title)
	}

	// more action must be rejected on non-paginated modes and at offset cap.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Action: "more",
		State:  ext.EncodeState(pageState{Mode: "detail", SpaceID: "space-1", ObjectID: "obj-1"}),
	}}); err == nil {
		t.Fatal("more action accepted in detail mode")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Action: "more",
		State:  ext.EncodeState(pageState{Mode: "objects", SpaceID: "space-1", Offset: maxOffset}),
	}}); err == nil {
		t.Fatal("more action accepted at maxOffset")
	}
}

func TestConfigWhitespaceNormalizationAndSafety(t *testing.T) {
	t.Run("surrounding spaces, tabs, and newlines on api_key and instance_url work end-to-end", func(t *testing.T) {
		var gotAuth atomic.Value
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth.Store(r.Header.Get("Authorization"))
			if r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(pageOf([]space{{ID: "space-1", Name: "Personal"}}, false))
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		cfg, _ := json.Marshal(map[string]string{"instance_url": " \t " + srv.URL + "/ \r\n"})
		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfg,
			Secrets: map[string]string{"api_key": "\t  " + testToken + "  \r\n"},
		}}, nil); err != nil {
			t.Fatalf("init with trimmed whitespace failed: %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("status after trimmed init = %+v, want ok", st)
		}
		text, err := a.callTool(t.Context(), "anytype_spaces", json.RawMessage(`{}`))
		if err != nil || !strings.Contains(text, "Personal") {
			t.Fatalf("callTool with trimmed credentials failed: text=%q err=%v", text, err)
		}
		if auth, _ := gotAuth.Load().(string); auth != "Bearer "+testToken {
			t.Fatalf("sent Authorization = %q, want %q", auth, "Bearer "+testToken)
		}

		// Direct newClient construction also trims outer whitespace cleanly.
		c := newClient(" \t"+srv.URL+"/\n", " \t"+testToken+"\r\n")
		gotSpaces, err := c.spaces(t.Context(), 0)
		if err != nil || len(gotSpaces.Data) != 1 {
			t.Fatalf("newClient trimmed call failed: spaces=%+v err=%v", gotSpaces, err)
		}
	})

	t.Run("whitespace-only api_key is unconfigured and clears stale state; whitespace-only instance_url uses default", func(t *testing.T) {
		f := newFakeAnytype(t)
		a := newApp()

		// Whitespace-only instance_url falls back to default local address.
		blankURLCfg, _ := json.Marshal(map[string]string{"instance_url": " \t\r\n "})
		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  blankURLCfg,
			Secrets: map[string]string{"api_key": " " + testToken + "\n"},
		}}, nil); err != nil {
			t.Fatalf("init with whitespace-only instance_url failed: %v", err)
		}
		c, _, _ := a.deps()
		if c.base != "http://127.0.0.1:31009" {
			t.Fatalf("whitespace-only instance_url base = %q, want default local address", c.base)
		}

		// First configure against fake server and record a stale error, then re-init with whitespace-only api_key.
		cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})
		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfg,
			Secrets: map[string]string{"api_key": testToken},
		}}, nil); err != nil {
			t.Fatal(err)
		}
		a.record(errToken)

		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfg,
			Secrets: map[string]string{"api_key": "  \t\r\n  "},
		}}, nil); err != nil {
			t.Fatalf("re-init with whitespace-only api_key failed: %v", err)
		}
		st := a.status()
		if st["state"] != "not_configured" {
			t.Fatalf("whitespace-only api_key status = %+v, want not_configured", st)
		}
		if _, hasErr := st["error"]; hasErr {
			t.Fatalf("whitespace-only api_key must not leave error in status: %+v", st)
		}
		if _, err := a.callTool(t.Context(), "anytype_spaces", json.RawMessage(`{}`)); err == nil || errors.Is(err, errToken) {
			t.Fatalf("whitespace-only api_key callTool returned %v, want unconfigured error (not errToken)", err)
		}
	})

	t.Run("internal whitespace, CRLF injection, leading/trailing NUL/DEL, and BiDi controls stay rejected", func(t *testing.T) {
		var hit atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit.Store(true)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		cfg, _ := json.Marshal(map[string]string{"instance_url": srv.URL})
		badKeys := []string{
			"part1 part2",
			"part1\tpart2",
			"part1\r\nX-Injected: 1",
			"\x00" + testToken,
			testToken + "\x00",
			" \x00" + testToken + " \n",
			"\x7f" + testToken,
			testToken + "\x7f",
			"\t" + testToken + "\x7f\n",
			"\u202e" + testToken,
			testToken + "\u202e",
			"abc\u2066def",
			" \u202e" + testToken + "\n",
		}
		for _, key := range badKeys {
			a := newApp()
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  cfg,
				Secrets: map[string]string{"api_key": key},
			}}, nil); err != nil {
				t.Fatalf("init(%q) returned unexpected error: %v", key, err)
			}
			if st := a.status(); st["state"] != "not_signed_in" {
				t.Errorf("status for rejected key %q = %+v, want not_signed_in", key, st)
			}
			if _, err := a.callTool(t.Context(), "anytype_spaces", json.RawMessage(`{}`)); !errors.Is(err, errToken) {
				t.Errorf("callTool for rejected key %q returned %v, want errToken", key, err)
			}
		}
		if hit.Load() {
			t.Fatal("rejected api_key reached network")
		}

		badURLs := []string{
			"\x00" + srv.URL,
			srv.URL + "\x00",
			" \x00" + srv.URL + "\n",
			"\x7f" + srv.URL,
			srv.URL + "\x7f",
			srv.URL + "\r\nX-Injected: 1",
			srv.URL + "/\tbad",
			srv.URL + "/\nbad",
			"\u202e" + srv.URL,
			srv.URL + "\u202e",
			" \u2066" + srv.URL + " \n",
		}
		for _, rawURL := range badURLs {
			a := newApp()
			badCfg, _ := json.Marshal(map[string]string{"instance_url": rawURL})
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  badCfg,
				Secrets: map[string]string{"api_key": testToken},
			}}, nil); err == nil {
				t.Errorf("init accepted unsafe instance_url %q", rawURL)
			}
		}
	})
}
