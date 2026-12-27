package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type stubHub struct {
	mu    sync.Mutex
	calls []string
}

func (h *stubHub) Invalidate(ui string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, ui)
	return nil
}

func (h *stubHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func makeInit(dir, token string, config json.RawMessage) *ext.Init {
	secrets := map[string]string{}
	if token != "" {
		secrets["access_token"] = token
	}
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:    config,
			Secrets:   secrets,
			Extension: &wire.ExtensionInfo{ID: connectorID, Version: about.Version, DataDir: dir},
		},
	}
}

func TestInitNilSafetyTypedNilHubAndEmptyReinitClearsCredentials(t *testing.T) {
	var nilApp *app
	if _, err := nilApp.init(t.Context(), nil, nil); err == nil {
		t.Fatal("nil app init should fail")
	}
	if nilApp.status()["state"] != "not_configured" {
		t.Fatalf("nil app status = %v", nilApp.status())
	}
	if _, err := nilApp.connector(t.Context(), "status", nil); err == nil {
		t.Fatal("nil app connector should fail")
	}
	if _, err := nilApp.render(t.Context(), &ext.UIRequest{}); err == nil {
		t.Fatal("nil app render should fail")
	}
	if _, err := nilApp.action(t.Context(), &ext.UIRequest{}); err == nil {
		t.Fatal("nil app action should fail")
	}

	var zeroApp app
	if zeroApp.status()["state"] != "not_configured" {
		t.Fatalf("zero app status = %v", zeroApp.status())
	}

	a := newApp()
	if _, err := a.init(t.Context(), nil, nil); err == nil {
		t.Fatal("nil Init should fail")
	}
	if _, err := a.init(t.Context(), makeInit(t.TempDir(), testToken, json.RawMessage(`[]`)), nil); err == nil {
		t.Fatal("non-object config should fail")
	}
	if _, err := a.init(t.Context(), makeInit(t.TempDir(), testToken, json.RawMessage(`{"a":1,"A":2}`)), nil); err == nil {
		t.Fatal("case-conflicting config should fail")
	}
	// Forward-compatible unknown fields in config are accepted.
	dir := t.TempDir()
	if _, err := a.init(t.Context(), makeInit(dir, "  "+testToken+"\r\n", json.RawMessage(`{"future_flag":true}`)), nil); err != nil {
		t.Fatalf("valid init with trimmed token and future config failed: %v", err)
	}

	// Verify typed-nil (*ext.Hub)(nil) was NOT stored in a.hub interface.
	f := newFakeAsana(t)
	a.mu.Lock()
	a.client = newClient(f.srv.URL, testToken)
	a.mu.Unlock()
	if a.hub != nil {
		t.Fatal("init stored typed-nil (*ext.Hub)(nil) into hubNotifier interface")
	}
	if _, err := a.doAction(t.Context(), "typed-nil-hub-1", "asana_complete_task", []byte(`{"task_gid":"task-1"}`)); err != nil {
		t.Fatalf("doAction after nil-hub init failed: %v", err)
	}

	// Record an error and verify empty/whitespace re-init clears credentials AND error state.
	a.record(a.client, errToken)
	if a.status()["state"] != "not_signed_in" {
		t.Fatalf("expected not_signed_in before empty re-init, got %v", a.status())
	}
	if _, err := a.init(t.Context(), makeInit(dir, "   \t\n  ", nil), nil); err != nil {
		t.Fatalf("empty re-init failed: %v", err)
	}
	st := a.status()
	if st["state"] != "not_configured" || st["error"] != nil || st["last_sync"] != nil {
		t.Fatalf("empty re-init did not clear credentials and error state: %v", st)
	}
	if _, err := a.callTool(t.Context(), "asana_workspaces", json.RawMessage(`{}`)); err == nil {
		t.Fatal("old credentials remained usable after empty re-init")
	}

	// Re-init with a fresh token resets prior lastOK/lastErr.
	a.record(a.client, errRateLimited)
	if _, err := a.init(t.Context(), makeInit(dir, testToken, nil), nil); err != nil {
		t.Fatalf("re-init with new token failed: %v", err)
	}
	st = a.status()
	if st["state"] != "ok" || st["error"] != nil || st["last_sync"] != nil {
		t.Fatalf("re-init did not reset status state: %v", st)
	}
}

func TestConcurrentInitStatusReadsAndWritesRace(t *testing.T) {
	f := newFakeAsana(t)
	a := f.app()
	dir := t.TempDir()

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(4)
		go func(idx int) {
			defer wg.Done()
			tok := testToken
			if idx%2 == 0 {
				tok = ""
			}
			_, _ = a.init(t.Context(), makeInit(dir, tok, nil), nil)
			a.mu.Lock()
			if tok != "" {
				a.client = newClient(f.srv.URL, testToken)
			}
			a.mu.Unlock()
		}(i)
		go func() {
			defer wg.Done()
			_ = a.status()
			_, _ = a.callTool(t.Context(), "asana_workspaces", json.RawMessage(`{}`))
		}()
		go func() {
			defer wg.Done()
			_, _ = a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
		}()
		go func(idx int) {
			defer wg.Done()
			_, _ = a.doAction(t.Context(), fmt.Sprintf("race-req-%d", idx), "asana_complete_task", []byte(`{"task_gid":"task-1"}`))
		}(i)
	}
	wg.Wait()
}

func TestRecordStaleClientCancelAndLocalValidationDoNotPoisonStatus(t *testing.T) {
	f := newFakeAsana(t)
	a := f.app()
	hub := &stubHub{}
	a.hub = hub

	if _, err := a.callTool(t.Context(), "asana_workspaces", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if a.status()["state"] != "ok" {
		t.Fatalf("status = %v", a.status())
	}

	// Local validation errors must not poison status.
	if _, err := a.callTool(t.Context(), "asana_tasks", json.RawMessage(`{"workspace_gid":"../bad"}`)); err == nil {
		t.Fatal("invalid workspace_gid should fail")
	}
	if _, err := a.callTool(t.Context(), "asana_workspaces", json.RawMessage(`{"offset":"bad\noffset"}`)); err == nil {
		t.Fatal("invalid offset should fail")
	}
	if a.status()["state"] != "ok" || a.status()["error"] != nil {
		t.Fatalf("local validation error poisoned status: %v", a.status())
	}

	// Caller cancellation must not poison status.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(canceledCtx, "asana_workspaces", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if a.status()["state"] != "ok" || a.status()["error"] != nil {
		t.Fatalf("context.Canceled poisoned status: %v", a.status())
	}

	// Stale client failure after re-init must not poison new client's status.
	oldClient := a.client
	a.mu.Lock()
	a.client = newClient(f.srv.URL, testToken)
	a.mu.Unlock()
	a.record(oldClient, errToken)
	if a.status()["state"] != "ok" || a.status()["error"] != nil {
		t.Fatalf("stale client poisoned status: %v", a.status())
	}

	// Idempotent replay must not trigger another hub invalidation.
	for range 3 {
		if _, err := a.doAction(t.Context(), "inv-once-1", "asana_complete_task", []byte(`{"task_gid":"task-1"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if hub.count() != 1 {
		t.Fatalf("hub.Invalidate called %d times, want 1", hub.count())
	}
}

func TestWriteStoreSingleflightCoalescingPanicRecoveryCancelAndUnrelatedConcurrency(t *testing.T) {
	t.Run("unrelated_requests_do_not_block_each_other", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		entered1 := make(chan struct{})
		entered2 := make(chan struct{})
		release := make(chan struct{})

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _, err := store.commit(ctx, "req-A", "k-A", "", nil, func(context.Context) (string, error) {
				close(entered1)
				select {
				case <-release:
					return "ok-A", nil
				case <-ctx.Done():
					return "", ctx.Err()
				}
			})
			if err != nil {
				t.Errorf("req-A failed: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			_, _, err := store.commit(ctx, "req-B", "k-B", "", nil, func(context.Context) (string, error) {
				close(entered2)
				select {
				case <-release:
					return "ok-B", nil
				case <-ctx.Done():
					return "", ctx.Err()
				}
			})
			if err != nil {
				t.Errorf("req-B failed: %v", err)
			}
		}()

		select {
		case <-entered1:
		case <-ctx.Done():
			close(release)
			t.Fatal("req-A did not enter mutate")
		}
		select {
		case <-entered2:
		case <-ctx.Done():
			close(release)
			t.Fatal("req-B blocked behind unrelated req-A")
		}
		close(release)
		wg.Wait()
	})

	t.Run("same_request_coalesces_mismatches_and_waiter_cancel", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		waitHit := make(chan string, 4)
		store.onWait = func(id string) { waitHit <- id }

		var calls atomic.Int32
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		leaderRes := make(chan struct {
			text     string
			executed bool
			err      error
		}, 1)
		go func() {
			text, executed, err := store.commit(ctx, "dup-1", "k-same", "", nil, func(context.Context) (string, error) {
				calls.Add(1)
				close(entered)
				<-release
				return "created-once", nil
			})
			leaderRes <- struct {
				text     string
				executed bool
				err      error
			}{text, executed, err}
		}()
		<-entered

		// Conflicting parameter fails immediately without waiting.
		if _, _, err := store.commit(ctx, "dup-1", "k-different", "", nil, func(context.Context) (string, error) {
			t.Fatal("conflicting request executed mutate")
			return "", nil
		}); err == nil {
			t.Fatal("conflicting overlapping request_id unexpectedly succeeded")
		}

		// Canceled waiter returns promptly without aborting the active leader.
		wCtx, wCancel := context.WithCancel(ctx)
		wCancel()
		if _, _, err := store.commit(wCtx, "dup-1", "k-same", "", nil, func(context.Context) (string, error) {
			t.Fatal("canceled waiter executed mutate")
			return "", nil
		}); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter err = %v, want context.Canceled", err)
		}
		<-waitHit

		// Coalescing waiter receives first outcome with executed=false.
		waiterRes := make(chan struct {
			text     string
			executed bool
			err      error
		}, 1)
		go func() {
			text, executed, err := store.commit(ctx, "dup-1", "k-same", "", nil, func(context.Context) (string, error) {
				calls.Add(1)
				return "duplicate", nil
			})
			waiterRes <- struct {
				text     string
				executed bool
				err      error
			}{text, executed, err}
		}()
		<-waitHit

		close(release)
		lr := <-leaderRes
		wr := <-waiterRes
		if lr.err != nil || !lr.executed || lr.text != "created-once" {
			t.Fatalf("leader got %+v", lr)
		}
		if wr.err != nil || wr.executed || wr.text != "created-once" {
			t.Fatalf("waiter got %+v", wr)
		}
		if calls.Load() != 1 {
			t.Fatalf("mutate executed %d times, want 1", calls.Load())
		}
	})

	t.Run("leader_cancel_does_not_hang_if_mutate_blocks", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		released := false
		releaseOnce := func() {
			if !released {
				released = true
				close(release)
			}
		}
		defer releaseOnce()

		leaderCtx, leaderCancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, _, err := store.commit(leaderCtx, "leader-cancel-1", "k-lc", "", nil, func(context.Context) (string, error) {
				close(entered)
				<-release
				return "finished-late", nil
			})
			done <- err
		}()
		<-entered
		leaderCancel()

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("leader hung after context cancellation")
		}

		// Release the background worker and join via a second commit so the
		// singleflight completes cleanly before TempDir cleanup runs.
		releaseOnce()
		got, executed, err := store.commit(t.Context(), "leader-cancel-1", "k-lc", "", nil, func(context.Context) (string, error) {
			t.Fatal("follow-up commit re-executed mutate")
			return "", nil
		})
		if err != nil || executed || got != "finished-late" {
			t.Fatalf("follow-up after leader cancel = (%q, %v, %v)", got, executed, err)
		}
	})

	t.Run("panic_in_preflight_mutate_and_write_recovers_without_deadlock", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		// 1. Panic in preflight: must recover, wake waiters, leave no pending entry.
		entered := make(chan struct{})
		proceed := make(chan struct{})
		waitHit := make(chan string, 1)
		store.onWait = func(id string) { waitHit <- id }

		var wg sync.WaitGroup
		wg.Add(2)
		var lErr, wErr error
		go func() {
			defer wg.Done()
			_, _, lErr = store.commit(t.Context(), "panic-pre", "k-pre", "", func(context.Context) error {
				close(entered)
				<-proceed
				panic("boom-preflight")
			}, func(context.Context) (string, error) {
				return "never", nil
			})
		}()
		<-entered
		go func() {
			defer wg.Done()
			_, _, wErr = store.commit(t.Context(), "panic-pre", "k-pre", "", nil, func(context.Context) (string, error) {
				return "never", nil
			})
		}()
		<-waitHit
		close(proceed)
		wg.Wait()
		if lErr == nil || wErr == nil || !strings.Contains(lErr.Error(), "aborted unexpectedly") || !strings.Contains(wErr.Error(), "aborted unexpectedly") {
			t.Fatalf("preflight panic errors: leader=%v waiter=%v", lErr, wErr)
		}
		// Because preflight panicked before pending write, retrying succeeds cleanly.
		store.onWait = nil
		if text, executed, err := store.commit(t.Context(), "panic-pre", "k-pre", "", nil, func(context.Context) (string, error) {
			return "recovered-ok", nil
		}); err != nil || !executed || text != "recovered-ok" {
			t.Fatalf("retry after preflight panic failed: text=%q executed=%v err=%v", text, executed, err)
		}

		// 2. Panic in mutate: must recover, keep pending on disk so retries do not duplicate.
		if _, _, err := store.commit(t.Context(), "panic-mut", "k-mut", "", nil, func(context.Context) (string, error) {
			panic("boom-mutate")
		}); err == nil || !strings.Contains(err.Error(), "aborted unexpectedly") {
			t.Fatalf("mutate panic err = %v", err)
		}
		if _, _, err := store.commit(t.Context(), "panic-mut", "k-mut", "", nil, func(context.Context) (string, error) {
			t.Fatal("retry after mutate panic re-executed mutate")
			return "", nil
		}); err == nil || !strings.Contains(err.Error(), "unknown outcome") {
			t.Fatalf("retry after mutate panic err = %v", err)
		}

		// 3. Panic inside writeFn during Phase 2: must unlock mutex, roll back to pending, and recover.
		var writeCalls atomic.Int32
		store.writeFn = func(path string, data []byte) error {
			if writeCalls.Add(1) == 2 {
				panic("boom-write-phase2")
			}
			return os.WriteFile(path, data, 0o600)
		}
		if _, _, err := store.commit(t.Context(), "panic-write2", "k-w2", "", nil, func(context.Context) (string, error) {
			return "done-text", nil
		}); err == nil || !strings.Contains(err.Error(), "aborted unexpectedly") {
			t.Fatalf("phase2 write panic err = %v", err)
		}
		store.mu.Lock()
		got := store.entries["panic-write2"]
		inflightLeft := len(store.inflight)
		store.mu.Unlock()
		if got.Status != "pending" || inflightLeft != 0 {
			t.Fatalf("phase2 write panic state = %+v inflight=%d, want pending/0", got, inflightLeft)
		}
	})

	t.Run("preflight_runs_after_receipt_lookup", func(t *testing.T) {
		var projectCalls atomic.Int32
		archived := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/projects/project-1":
				projectCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": project{
					GID: "project-1", Name: "Reading", Archived: archived,
					Workspace: &resource{GID: "workspace-1"},
				}})
			case "/tasks":
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": task{GID: "task-9", Name: "Created"}})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		raw := []byte(`{"workspace_gid":"workspace-1","project_gid":"project-1","name":"Created"}`)
		if _, err := a.doAction(t.Context(), "preflight-order-1", "asana_create_task", raw); err != nil {
			t.Fatalf("first create failed: %v", err)
		}
		// Archive the project and replay: must return cached receipt with zero additional network calls.
		archived = true
		if out, err := a.doAction(t.Context(), "preflight-order-1", "asana_create_task", raw); err != nil || !strings.Contains(out.Text, "Created") {
			t.Fatalf("replay after archive failed: out=%+v err=%v", out, err)
		}
		// Conflicting parameters with same request_id must fail without calling project endpoint.
		if _, err := a.doAction(t.Context(), "preflight-order-1", "asana_create_task", []byte(`{"workspace_gid":"workspace-1","project_gid":"project-1","name":"Different"}`)); err == nil {
			t.Fatal("conflicting replay succeeded")
		}
		if projectCalls.Load() != 1 {
			t.Fatalf("project preflight called %d times, want 1", projectCalls.Load())
		}
	})
}

func TestWriteStoreFinalPersistFailureRollsBackMemoryAndMatchesDisk(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	store.writeFn = func(path string, data []byte) error {
		if writes.Add(1) == 2 {
			return errors.New("injected disk full on done persist")
		}
		return os.WriteFile(path, data, 0o600)
	}

	if _, _, err := store.commit(t.Context(), "rb-1", "k-rb", "", nil, func(context.Context) (string, error) {
		return "completed-remotely", nil
	}); err == nil || !strings.Contains(err.Error(), "may have completed") {
		t.Fatalf("expected persist failure error, got %v", err)
	}

	// In-memory state must have rolled back to pending and match disk.
	store.mu.Lock()
	mem := store.entries["rb-1"]
	store.mu.Unlock()
	if mem.Status != "pending" || mem.Text != "" {
		t.Fatalf("in-memory receipt did not roll back to pending: %+v", mem)
	}
	if _, _, err := store.commit(t.Context(), "rb-1", "k-rb", "", nil, func(context.Context) (string, error) {
		t.Fatal("retry after rollback re-executed mutate")
		return "", nil
	}); err == nil || !strings.Contains(err.Error(), "unknown outcome") {
		t.Fatalf("in-memory retry after rollback err = %v", err)
	}

	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	disk := reloaded.entries["rb-1"]
	if disk.Status != "pending" || disk.Key != "k-rb" || disk.Text != "" {
		t.Fatalf("disk receipt = %+v, want pending with k-rb", disk)
	}
}

func TestWriteStoreHashedKeyCapacityAndLegacyCompatibility(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	bigNotes := strings.Repeat("x", maxNotesChars)
	for i := range maxWriteReceipts {
		args := createArgs{
			WorkspaceGID: "workspace-1",
			Name:         fmt.Sprintf("Task %d", i),
			Notes:        bigNotes,
		}
		canonical, legacy, err := receiptKeys("asana_create_task", args)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.commit(t.Context(), fmt.Sprintf("bulk-%03d", i), canonical, legacy, nil, func(context.Context) (string, error) {
			return "Created Asana task", nil
		}); err != nil {
			t.Fatalf("commit %d failed: %v", i, err)
		}
	}
	info, err := os.Stat(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > maxWriteReceiptsBytes/4 {
		t.Fatalf("receipts file unexpectedly large: %d bytes (should use hashed keys)", info.Size())
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reloading 256 hashed receipts failed: %v", err)
	}
	if len(reloaded.entries) != maxWriteReceipts {
		t.Fatalf("reloaded %d entries, want %d", len(reloaded.entries), maxWriteReceipts)
	}

	// 257th receipt rejected.
	if _, _, err := reloaded.commit(t.Context(), "bulk-overflow", "k-over", "", nil, func(context.Context) (string, error) {
		t.Fatal("overflow executed mutate")
		return "", nil
	}); err == nil {
		t.Fatal("257th receipt unexpectedly succeeded")
	}

	// Legacy unhashed receipt on disk still matches canonical+legacy key replay.
	legacyDir := t.TempDir()
	legacyArgs := completeArgs{TaskGID: "task-1"}
	canonical, legacy, err := receiptKeys("asana_complete_task", legacyArgs)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]writeReceipt{
		"Legacy-1": {Key: legacy, Status: "done", StartedAt: time.Now().UTC(), Text: "legacy done"},
		"legacy-1": {Key: canonical, Status: "done", StartedAt: time.Now().UTC(), Text: "lower done"},
	})
	if err := os.WriteFile(filepath.Join(legacyDir, "write-receipts.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyStore, err := openWriteStore(legacyDir)
	if err != nil {
		t.Fatalf("case-sensitive legacy store open failed: %v", err)
	}
	gotUpper, executed, err := legacyStore.commit(t.Context(), "Legacy-1", canonical, legacy, nil, func(context.Context) (string, error) {
		t.Fatal("legacy replay executed mutate")
		return "", nil
	})
	if err != nil || executed || gotUpper != "legacy done" {
		t.Fatalf("Legacy-1 replay = (%q, %v, %v)", gotUpper, executed, err)
	}
	gotLower, executed, err := legacyStore.commit(t.Context(), "legacy-1", canonical, legacy, nil, func(context.Context) (string, error) {
		t.Fatal("lowercase replay executed mutate")
		return "", nil
	})
	if err != nil || executed || gotLower != "lower done" {
		t.Fatalf("legacy-1 replay = (%q, %v, %v)", gotLower, executed, err)
	}
}

func TestWriteStoreSymlinkNonRegularOversizedAndStrictReceiptJSON(t *testing.T) {
	// 1. Symlinked data directory rejected.
	realDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "link-dir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(linkDir); err == nil {
		t.Fatal("openWriteStore accepted symlinked directory")
	}

	// 2. Symlinked receipts file rejected on open AND write.
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("openWriteStore accepted symlinked receipts file")
	}
	s := newWriteStore(filepath.Join(dir, "write-receipts.json"))
	if err := s.write(); err == nil {
		t.Fatal("write accepted symlinked receipts file")
	}

	// 3. Directory in place of receipts file rejected.
	dirObs := t.TempDir()
	if err := os.Mkdir(filepath.Join(dirObs, "write-receipts.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dirObs); err == nil {
		t.Fatal("openWriteStore accepted directory in place of receipts file")
	}

	// 4. Oversized file rejected before reading into memory.
	bigDir := t.TempDir()
	bigPath := filepath.Join(bigDir, "write-receipts.json")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxWriteReceiptsBytes + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := openWriteStore(bigDir); err == nil {
		t.Fatal("openWriteStore accepted oversized file")
	}

	// 5. Malformed / duplicate / folded / invalid-ID / >256-entry receipt payloads rejected.
	badPayloads := []string{
		`[]`,
		`null`,
		`{}{}`,
		`{"r1":{"key":"k","status":"done"},"r1":{"key":"k","status":"pending"}}`,
		`{"r1":{"key":"k","status":"done","Status":"pending"}}`,
		`{"r1":{"key":"k","\u017ftatus":"done"}}`,
		`{"r1":{"\u212aey":"k","status":"done"}}`,
		`{"r1":{"key":"k","status":"done","extra":1}}`,
		`{"r1":{"key":"","status":"done"}}`,
		`{" r1 ":{"key":"k","status":"done"}}`,
		`{"r1\n2":{"key":"k","status":"done"}}`,
		fmt.Sprintf(`{"%s":{"key":"k","status":"done"}}`, strings.Repeat("a", maxRequestIDBytes+1)),
	}
	for i, payload := range badPayloads {
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(d); err == nil {
			t.Fatalf("case %d: openWriteStore accepted invalid payload %s", i, payload)
		}
	}

	// >256 entries rejected on open.
	overDir := t.TempDir()
	overMap := make(map[string]writeReceipt, maxWriteReceipts+1)
	for i := range maxWriteReceipts + 1 {
		overMap[fmt.Sprintf("r-%03d", i)] = writeReceipt{Key: "k", Status: "done"}
	}
	overBytes, _ := json.Marshal(overMap)
	if err := os.WriteFile(filepath.Join(overDir, "write-receipts.json"), overBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(overDir); err == nil {
		t.Fatal("openWriteStore accepted >256 entries")
	}
}

func TestTokenTrimmingValidationAndStatus(t *testing.T) {
	// Trimming ordinary surrounding whitespace works in both init and newClient.
	f := newFakeAsana(t)
	c := newClient(f.srv.URL, " \t"+testToken+"\r\n ")
	if !c.configured() {
		t.Fatal("trimmed token should be configured")
	}
	if _, err := c.workspaces(t.Context(), ""); err != nil {
		t.Fatalf("trimmed token request failed: %v", err)
	}

	// Bad tokens rejected in both init and newClient.
	badTokens := []string{
		"part1 part2",
		"part1\tpart2",
		"part1\r\nX-Injected: 1",
		"part1\x00part2",
		"part1\u202epart2",
		"\u202etoken",
		"tokén",
		strings.Repeat("a", maxTokenBytes+1),
	}
	for _, bad := range badTokens {
		a := newApp()
		if _, err := a.init(t.Context(), makeInit(t.TempDir(), bad, nil), nil); err == nil {
			t.Fatalf("init accepted invalid token %q", bad)
		}
		bc := newClient(f.srv.URL, bad)
		if bc.configured() {
			t.Fatalf("newClient marked invalid token %q configured", bad)
		}
		if _, err := bc.workspaces(t.Context(), ""); err == nil {
			t.Fatalf("client executed request with invalid token %q", bad)
		}
		a.mu.Lock()
		a.client = bc
		a.mu.Unlock()
		if a.status()["state"] != "not_signed_in" {
			t.Fatalf("status for invalid token = %v", a.status())
		}
	}
}

func TestNoRedirectBoundedResponseEmptyResponsesAndProxyErrorRedaction(t *testing.T) {
	// 1. Redirects must never be followed even if c.http lacks CheckRedirect.
	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirSrv.Close()

	c := newClient(redirSrv.URL, testToken)
	c.http = &http.Client{Timeout: 5 * time.Second} // deliberately omit CheckRedirect
	if _, err := c.workspaces(t.Context(), ""); !errors.Is(err, errRedirect) {
		t.Fatalf("redirect err = %v, want errRedirect", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target received %d hits, want 0", targetHits.Load())
	}

	// 2. Oversized response rejected cleanly.
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":"` + strings.Repeat("a", maxResponseBytes+64) + `"}`))
	}))
	defer bigSrv.Close()
	if _, err := newClient(bigSrv.URL, testToken).workspaces(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Fatalf("oversized err = %v", err)
	}

	// 3. Empty 200, 204, null, array, trailing token responses rejected.
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"empty-200", http.StatusOK, ""},
		{"no-content", http.StatusNoContent, ""},
		{"null-200", http.StatusOK, "null"},
		{"array-200", http.StatusOK, "[]"},
		{"trailing-200", http.StatusOK, `{"data":[]}{"extra":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			if _, err := newClient(srv.URL, testToken).workspaces(t.Context(), ""); err == nil {
				t.Fatalf("%s unexpectedly succeeded", tc.name)
			}
		})
	}

	// 4. Proxy transport error must never leak proxy credentials.
	ln, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	_, closedPort, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	_ = ln.Close()
	proxyURL, err := url.Parse("http://proxyuser:super-secret-proxy-pass@localhost:" + closedPort)
	if err != nil {
		t.Fatal(err)
	}
	pc := newClient("https://app.asana.com/api/1.0", testToken)
	pc.http = ext.NewSafeHTTPClient(2*time.Second, ext.WithProxyURL(proxyURL))
	err = pc.do(t.Context(), http.MethodGet, "/workspaces", nil, nil, &page[workspace]{})
	if err == nil {
		t.Fatal("unreachable proxy unexpectedly succeeded")
	}
	for _, leak := range []string{"proxyuser", "super-secret-proxy-pass", testToken} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("transport error leaked %q: %v", leak, err)
		}
	}

	// 5. Direct tests of redactSensitiveText including U+023A UTF-8 expansion safety.
	prefix23A := strings.Repeat("\u023a", 64) // U+023A (2 bytes) lowercases to U+2C65 (3 bytes)
	rawToken := "1/12345:secret+token/abc"
	samples := []string{
		prefix23A + " proxyconnect tcp: http://alice:p@ssword@proxy.example:8080/api failed",
		prefix23A + " Proxy-Authorization: Basic dXNlcjpwYXNz, Authorization: Bearer my-secret-pat",
		prefix23A + " failed bEaReR \"quoted-secret-99\" and access_token=tok123&ok=1",
		prefix23A + " socks5h://u:s3cr3t@proxy.example:1080 raw=" + rawToken + " q=" + url.QueryEscape(rawToken),
	}
	secrets := []string{"alice", "p@ssword", "dXNlcjpwYXNz", "my-secret-pat", "quoted-secret-99", "tok123", "s3cr3t", rawToken, url.QueryEscape(rawToken)}
	for _, sample := range samples {
		redacted := redactSensitiveText(sample, rawToken)
		for _, secret := range secrets {
			if strings.Contains(redacted, secret) {
				t.Fatalf("redactSensitiveText leaked %q in %q", secret, redacted)
			}
		}
		if !strings.Contains(redacted, "[REDACTED]") {
			t.Fatalf("redactSensitiveText produced no redaction marker: %q", redacted)
		}
	}
}

func TestGIDPathTraversalAndOffsetValidation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c := newClient(srv.URL, testToken)

	badGIDs := []string{
		"", ".", "..", "../tasks", "a/b", `a\b`, "a%2fb", "a?x=1", "a#frag",
		"a b", "a\tb", "a\nb", "a\rb", "a\x00b", "a\u202eb", "a\u2028b",
		strings.Repeat("1", maxGIDBytes+1),
	}
	for _, bad := range badGIDs {
		if err := validGID(bad); err == nil {
			t.Fatalf("validGID accepted %q", bad)
		}
		if _, err := c.task(t.Context(), bad); err == nil {
			t.Fatalf("task accepted %q", bad)
		}
		if _, err := c.completeTask(t.Context(), bad); err == nil {
			t.Fatalf("completeTask accepted %q", bad)
		}
		if _, err := c.createTask(t.Context(), bad, "", "Title", "", ""); err == nil {
			t.Fatalf("createTask accepted workspace %q", bad)
		}
		if bad != "" {
			if _, err := c.createTask(t.Context(), "workspace-1", bad, "Title", "", ""); err == nil {
				t.Fatalf("createTask accepted project %q", bad)
			}
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid GIDs triggered %d HTTP requests, want 0", hits.Load())
	}

	for _, badOff := range []string{" lead", "trail ", "a\nb", "a\rb", "a\x00b", "a\u202eb", "a\u2028b", strings.Repeat("o", maxOffsetBytes+1)} {
		if err := validOffset(badOff); err == nil {
			t.Fatalf("validOffset accepted %q", badOff)
		}
	}
}

func TestStrictJSONDecodingAndUnicodeSimpleFoldExhaustive(t *testing.T) {
	f := newFakeAsana(t)
	a := f.app()

	// 1. Connector envelope: forward-compatible unknown field allowed; duplicates/folds/non-objects/trailing rejected.
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"asana","future_meta":{"ok":1}}`)); err != nil {
		t.Fatalf("forward-compatible connector envelope failed: %v", err)
	}
	for _, bad := range []string{
		`null`, `[]`, `"str"`, `{}{}`, `{} ]`,
		`{"contribution":"asana","contribution":"asana"}`,
		`{"contribution":"asana","Contribution":"asana"}`,
		`{"name":"asana_workspaces","Name":"asana_workspaces"}`,
		`{"request_id":"r1","reque\u017ft_id":"r2"}`,
		`{"name":"asana_task","args":{"task_gid":"task-1","TASK_GID":"task-2"}}`,
		`{"name":"asana_task","args":{"task_gid":"task-1","ta\u017fk_gid":"task-2"}}`,
		`{"name":"asana_task","args":{"task_gid":"task-1","tas\u212a_gid":"task-2"}}`,
		`{"contribution":"asana","nested":[{"a":1,"A":2}]}`,
	} {
		if _, err := a.connector(t.Context(), "status", json.RawMessage(bad)); err == nil {
			t.Fatalf("connector accepted invalid JSON %s", bad)
		}
	}

	// 2. Per-tool strict args: cross-tool fields, trailing tokens, duplicate/folded keys rejected.
	for _, tc := range []struct {
		tool string
		raw  string
	}{
		{"asana_workspaces", `{"workspace_gid":"workspace-1"}`},
		{"asana_workspaces", `{"task_gid":"task-1"}`},
		{"asana_projects", `{"workspace_gid":"workspace-1","task_gid":"task-1"}`},
		{"asana_tasks", `{"workspace_gid":"workspace-1","task_gid":"task-1"}`},
		{"asana_task", `{"task_gid":"task-1","workspace_gid":"workspace-1"}`},
		{"asana_task", `{"task_gid":"task-1","offset":"abc"}`},
		{"asana_task", `{"task_gid":"task-1"} ]`},
		{"asana_task", `{"task_gid":"task-1"}{"task_gid":"task-1"}`},
		{"asana_task", `{"task_gid":"task-1","task_gid":"task-2"}`},
		{"asana_task", `{"TASK_GID":"task-1"}`},
		{"asana_task", `{"ta\u017fk_gid":"task-1"}`},
		{"asana_task", `{"tas\u212a_gid":"task-1"}`},
		{"asana_task", `[]`},
	} {
		if _, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.raw)); err == nil {
			t.Fatalf("callTool(%s, %s) unexpectedly succeeded", tc.tool, tc.raw)
		}
	}

	// 3. Action args strictness.
	for _, bad := range []string{
		`{"task_gid":"task-1","task_gid":"other"}`,
		`{"task_gid":"task-1","tas\u212a_gid":"other"}`,
		`{"task_gid":"task-1"} }`,
	} {
		if _, err := describeAction("asana_complete_task", json.RawMessage(bad)); err == nil {
			t.Fatalf("describeAction accepted %s", bad)
		}
	}

	// 4. Exhaustive check across all Unicode SimpleFold orbits.
	orbitsChecked := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !utf8ValidRune(r) {
			continue
		}
		f := unicode.SimpleFold(r)
		if f == r {
			continue
		}
		orbitsChecked++
		if foldKey(string(r)) != foldKey(string(f)) {
			t.Fatalf("foldKey mismatch for U+%04X and U+%04X", r, f)
		}
	}
	if orbitsChecked < 2000 {
		t.Fatalf("anti-vacuity failure: only %d SimpleFold runes checked", orbitsChecked)
	}
}

func utf8ValidRune(r rune) bool {
	return r >= 0 && r <= unicode.MaxRune && !(r >= 0xD800 && r <= 0xDFFF)
}

func TestApprovalSummaryAntiSpoofingAndManifestMeta(t *testing.T) {
	spoofNames := []string{
		"Safe\u2028Workspace GID: evil-ws",
		"Safe\u2029Project GID: evil-proj",
		"Safe\u202eetelpmoc",
		"Safe\u2066isolated",
		"Safe\u200fRTL",
		"Safe\x1b[31mred",
	}
	for _, name := range spoofNames {
		raw, _ := json.Marshal(createArgs{WorkspaceGID: "workspace-1", Name: name})
		if _, err := describeAction("asana_create_task", raw); err == nil {
			t.Fatalf("describeAction accepted spoofed name %q", name)
		}
	}
	spoofNotes := []string{
		"Line\u2028Break",
		"Para\u2029Break",
		"BiDi\u202eOverride",
		"Isolate\u2066Text",
		"CR\rSpoof",
		"NUL\x00Byte",
	}
	for _, notes := range spoofNotes {
		raw, _ := json.Marshal(createArgs{WorkspaceGID: "workspace-1", Name: "Clean", Notes: notes})
		if _, err := describeAction("asana_create_task", raw); err == nil {
			t.Fatalf("describeAction accepted spoofed notes %q", notes)
		}
	}

	// Embedded manifest identity checks.
	meta, err := parseManifestMeta(manifest)
	if err != nil || meta.ID != connectorID || meta.Version == "" {
		t.Fatalf("embedded manifest check failed: %+v %v", meta, err)
	}
	for _, bad := range []string{
		`{"id":"other","version":"0.1.0"}`,
		`{"id":"asana","version":"  "}`,
		`{"id":"asana","ID":"other","version":"0.1.0"}`,
		`[]`,
	} {
		if _, err := parseManifestMeta([]byte(bad)); err == nil {
			t.Fatalf("parseManifestMeta accepted %s", bad)
		}
	}
}

func TestDeclarativeUIBoundsPaginationPreviousDraftLimitConfirmBypassAndTruncation(t *testing.T) {
	f := newFakeAsana(t)
	a := f.app()

	// 1. Regression for previous off-by-one bug: more x3 -> previous x3 must produce valid readState at every step.
	st := pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"}
	for _, off := range []string{"off-1", "off-2", "off-3"} {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "more", State: ext.EncodeState(st), Values: map[string]string{"offset": off},
		}})
		if err != nil || res.View == nil || wire.CheckView(res.View) != nil {
			t.Fatalf("more %s failed: err=%v view=%+v", off, err, res)
		}
		st, err = readState(&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}})
		if err != nil {
			t.Fatalf("readState after more %s failed: %v", off, err)
		}
	}
	for _, wantOff := range []string{"off-2", "off-1", ""} {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "previous", State: ext.EncodeState(st),
		}})
		if err != nil || res.View == nil || wire.CheckView(res.View) != nil {
			t.Fatalf("previous -> %q failed: err=%v", wantOff, err)
		}
		st, err = readState(&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}})
		if err != nil {
			t.Fatalf("readState after previous -> %q failed: %v", wantOff, err)
		}
		if st.Offset != wantOff {
			t.Fatalf("previous offset = %q, want %q (history=%v)", st.Offset, wantOff, st.History)
		}
	}

	// 2. DraftID length cap prevents "ui-complete:" prefix from exceeding 128-byte receipt ID limit.
	tooLongDraft := strings.Repeat("d", maxDraftIDBytes+1) // 117 bytes -> 129 bytes after "ui-complete:"
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "detail", WorkspaceGID: "workspace-1", TaskGID: "task-1", DraftID: tooLongDraft})}}); err == nil {
		t.Fatal("readState accepted DraftID that overflows 128 bytes with ui-complete: prefix")
	}
	maxDraft := strings.Repeat("d", maxDraftIDBytes) // 116 bytes -> exact 128 bytes after "ui-complete:"
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "complete",
		State: ext.EncodeState(pageState{Mode: "detail", WorkspaceGID: "workspace-1", TaskGID: "task-1", DraftID: maxDraft}),
	}})
	if err != nil || !res.Pop {
		t.Fatalf("complete with max-length DraftID failed: res=%+v err=%v", res, err)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("receipt written by max-length DraftID broke startup reload: %v", err)
	}

	// 3. Confirmation-flow mode enforcement.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-create",
		State: ext.EncodeState(pageState{Mode: "create", WorkspaceGID: "workspace-1", DraftID: "d-bypass", Name: "Bypass"}),
	}}); err == nil {
		t.Fatal("confirm-create bypassed review-create mode")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "complete",
		State: ext.EncodeState(pageState{Mode: "tasks", WorkspaceGID: "workspace-1", TaskGID: "task-1", DraftID: "d-bypass"}),
	}}); err == nil {
		t.Fatal("complete bypassed detail mode")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more",
		State:  ext.EncodeState(pageState{Mode: "detail", WorkspaceGID: "workspace-1", TaskGID: "task-1"}),
		Values: map[string]string{"offset": "off-1"},
	}}); err == nil {
		t.Fatal("more succeeded in detail mode")
	}

	// 4. Long pagination history (10 x 1800 bytes > 16 KiB) trims cleanly within wire.StateMost.
	longState := pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"}
	for i := range 10 {
		off := fmt.Sprintf("o%02d-%s", i, strings.Repeat("x", 1796))
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "more", State: ext.EncodeState(longState), Values: map[string]string{"offset": off},
		}})
		if err != nil || res.View == nil {
			t.Fatalf("long history step %d failed: %v", i, err)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("long history step %d CheckView failed: %v", i, err)
		}
		if len(res.View.State) > wire.StateMost {
			t.Fatalf("long history step %d state len=%d > %d", i, len(res.View.State), wire.StateMost)
		}
		longState, err = readState(&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}})
		if err != nil {
			t.Fatalf("long history step %d readState failed: %v", i, err)
		}
	}

	// 5. Upstream edge cases: >2000-char offset, >250 items truncation disclosure, >49 projects disclosure,
	// invalid upstream GIDs, huge task title/URL in detailView, and huge tool output preserving Next offset.
	overOffset := strings.Repeat("z", 2020)
	longTasks := make([]task, 0, 265)
	longTasks = append(longTasks, task{GID: "../bad", Name: "Traversal"})
	for i := range 260 {
		longTasks = append(longTasks, task{
			GID:  fmt.Sprintf("task-%03d", i),
			Name: fmt.Sprintf("Task %03d %s", i, strings.Repeat("T", 400)),
		})
	}
	manyProjects := make([]resource, 0, 55)
	manyProjects = append(manyProjects, resource{GID: "../bad-proj", Name: "Evil"})
	for i := range 52 {
		manyProjects = append(manyProjects, resource{GID: fmt.Sprintf("proj-%02d", i), Name: fmt.Sprintf("Project %02d", i)})
	}
	edgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/tasks":
			_ = json.NewEncoder(w).Encode(page[task]{
				Data:     longTasks,
				NextPage: &nextPage{Offset: overOffset},
			})
		case "/projects":
			_ = json.NewEncoder(w).Encode(page[resource]{
				Data:     manyProjects,
				NextPage: &nextPage{Offset: "more-projects"},
			})
		case "/tasks/task-big":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": task{
				GID:          "task-big",
				Name:         strings.Repeat("N", 2500) + "\u202e\nInjected",
				Notes:        "Notes with \u202eBiDi\u2028line",
				PermalinkURL: "https://app.asana.com/0/" + strings.Repeat("p", 2100),
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer edgeSrv.Close()
	ea := &app{client: newClient(edgeSrv.URL, testToken), receipts: newWriteStore("")}

	// Tasks view: CheckView passes, invalid GID omitted, truncation & unpaginatable offset disclosed.
	tv, err := ea.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"}),
	}})
	if err != nil {
		t.Fatalf("edge tasks render failed: %v", err)
	}
	if err := wire.CheckView(tv); err != nil {
		t.Fatalf("edge tasks CheckView failed: %v", err)
	}
	if tv.Sections[0].More != nil {
		t.Fatal("over-2000-char offset should not populate More.Action.Values")
	}
	var sawTrunc, sawNextUnavail bool
	for _, item := range tv.Sections[0].Items {
		if item.Text == textsFor("en").listTruncated {
			sawTrunc = true
		}
		if item.Text == textsFor("en").nextPageUnavailable {
			sawNextUnavail = true
		}
	}
	if !sawTrunc || !sawNextUnavail {
		t.Fatalf("missing disclosures: trunc=%v nextUnavail=%v", sawTrunc, sawNextUnavail)
	}

	// Create view: projects truncated disclosure present and CheckView passes.
	cv, err := ea.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "create", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DraftID: "d-1"}),
	}})
	if err != nil || wire.CheckView(cv) != nil {
		t.Fatalf("edge createView failed: err=%v check=%v", err, wire.CheckView(cv))
	}
	sawProjTrunc := false
	for _, item := range cv.Sections[0].Items {
		if item.Text == textsFor("en").projectsTruncated {
			sawProjTrunc = true
		}
	}
	if !sawProjTrunc {
		t.Fatal("createView did not disclose truncated project list")
	}

	// Detail view: huge title/BiDi/oversized URL passes CheckView and strips unsafe link/BiDi.
	dv, err := ea.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "detail", WorkspaceGID: "workspace-1", TaskGID: "task-big"}),
	}})
	if err != nil || wire.CheckView(dv) != nil {
		t.Fatalf("edge detailView failed: err=%v check=%v", err, wire.CheckView(dv))
	}
	for _, item := range dv.Sections[0].Items {
		if item.Type == wire.ComponentLink {
			t.Fatalf("oversized permalink should have been dropped: %q", item.URL)
		}
		if item.Action != nil && strings.ContainsRune(item.Action.Confirm, '\u202e') {
			t.Fatal("BiDi leaked into confirm dialog")
		}
	}

	// safeTaskLink rejects non-443 ports and BiDi/whitespace/non-https links.
	for _, badLink := range []string{
		"http://app.asana.com/0/1",
		"https://app.asana.com:8443/0/1",
		"https://user:pass@app.asana.com/0/1",
		"https://app.asana.com/0/1\u202e",
		" https://app.asana.com/0/1 ",
		"javascript:alert(1)",
	} {
		if got := safeTaskLink(badLink); got != "" {
			t.Fatalf("safeTaskLink accepted %q -> %q", badLink, got)
		}
	}
	if got := safeTaskLink("https://app.asana.com/0/proj/task-1"); got == "" {
		t.Fatal("safeTaskLink rejected valid Asana permalink")
	}

	// Tool list output truncation preserves Next offset and discloses truncation.
	toolOut, err := ea.callTool(t.Context(), "asana_tasks", json.RawMessage(`{"workspace_gid":"workspace-1"}`))
	if err != nil {
		t.Fatalf("edge asana_tasks tool failed: %v", err)
	}
	if !strings.Contains(toolOut, "[output truncated") {
		t.Fatal("truncated tool output missing disclosure")
	}
	if !strings.Contains(toolOut, "Next offset: "+overOffset) {
		t.Fatal("truncated tool output dropped Next offset")
	}
}
