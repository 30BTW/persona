package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestInitTypedNilHubReinitAndNilGuards(t *testing.T) {
	t.Run("nil receivers and nil inputs do not panic", func(t *testing.T) {
		var nilApp *app
		if st := nilApp.status(); st["state"] != "not_configured" {
			t.Fatalf("nil app status = %v, want not_configured", st)
		}
		a := newApp()
		if _, err := a.init(t.Context(), nil, nil); err == nil {
			t.Fatal("init(nil) unexpectedly succeeded")
		}
		if _, err := a.render(t.Context(), nil); err == nil {
			t.Fatal("render(nil) unexpectedly succeeded")
		}
		if _, err := a.action(t.Context(), nil); err == nil {
			t.Fatal("action(nil) unexpectedly succeeded")
		}
	})

	t.Run("init with nil hub does not store typed-nil interface and panic on write", func(t *testing.T) {
		f := newFakeBookStack(t)
		a := newApp()
		cfg, _ := json.Marshal(struct {
			InstanceURL string `json:"instance_url"`
		}{InstanceURL: f.srv.URL})
		in := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:  cfg,
				Secrets: map[string]string{"token_id": testTokenID, "token_secret": testTokenSecret},
				Extension: &wire.ExtensionInfo{
					ID:      connectorID,
					DataDir: t.TempDir(),
				},
			},
		}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("init with nil hub failed: %v", err)
		}
		if _, err := a.doAction(t.Context(), "nil-hub-1", "bookstack_create_page", []byte(`{"book_id":7,"name":"Safe","markdown":"Body"}`)); err != nil {
			t.Fatalf("doAction after nil hub init failed: %v", err)
		}
	})

	t.Run("reinit to empty clears active credentials and reinit with new creds clears stale error", func(t *testing.T) {
		f := newFakeBookStack(t)
		a := newApp()
		dir := t.TempDir()
		cfg, _ := json.Marshal(struct {
			InstanceURL string `json:"instance_url"`
		}{InstanceURL: f.srv.URL})
		makeInit := func(rawCfg []byte, id, secret string) *ext.Init {
			return &ext.Init{
				InitializeParams: wire.InitializeParams{
					Config:  rawCfg,
					Secrets: map[string]string{"token_id": id, "token_secret": secret},
					Extension: &wire.ExtensionInfo{
						ID:      connectorID,
						DataDir: dir,
					},
				},
			}
		}

		// Configure with bad secret and trigger auth failure.
		if _, err := a.init(t.Context(), makeInit(cfg, testTokenID, "wrong-secret"), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := a.callTool(t.Context(), "bookstack_books", json.RawMessage(`{}`)); !errors.Is(err, errToken) {
			t.Fatalf("expected errToken, got %v", err)
		}
		if st := a.status(); st["state"] != "not_signed_in" {
			t.Fatalf("expected not_signed_in after auth failure, got %v", st)
		}

		// Re-initialize with valid credentials: stale error must clear.
		if _, err := a.init(t.Context(), makeInit(cfg, testTokenID, testTokenSecret), nil); err != nil {
			t.Fatal(err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("reinit did not clear stale error: %v", st)
		}

		// Re-initialize to empty configuration: credentials must be cleared.
		if _, err := a.init(t.Context(), makeInit([]byte(`{}`), "", ""), nil); err != nil {
			t.Fatal(err)
		}
		if st := a.status(); st["state"] != "not_configured" {
			t.Fatalf("reinit to empty left extension configured: %v", st)
		}
		if _, err := a.callTool(t.Context(), "bookstack_books", json.RawMessage(`{}`)); err == nil {
			t.Fatal("callTool succeeded after clearing credentials via reinit")
		}
	})

	t.Run("concurrent init and requests are race-free", func(t *testing.T) {
		f := newFakeBookStack(t)
		a := f.app()
		dir := t.TempDir()
		cfg, _ := json.Marshal(struct {
			InstanceURL string `json:"instance_url"`
		}{InstanceURL: f.srv.URL})
		in := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:  cfg,
				Secrets: map[string]string{"token_id": testTokenID, "token_secret": testTokenSecret},
				Extension: &wire.ExtensionInfo{
					ID:      connectorID,
					DataDir: dir,
				},
			},
		}

		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 10 {
					_, _ = a.init(t.Context(), in, nil)
				}
			}()
		}
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 10 {
					_, _ = a.callTool(t.Context(), "bookstack_books", json.RawMessage(`{}`))
					_ = a.status()
					_, _ = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
				}
			}()
		}
		wg.Wait()
	})
}

func TestWriteStoreRollbackOnFinalPersistFailure(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeBookStack(t)
	a := f.app()
	a.receipts = store

	// After the initial pending write succeeds, make the final persist fail
	// portably (even as root) by removing the file and placing a directory at
	// store.path during the remote HTTP call.
	var injected atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/books/7":
			_ = json.NewEncoder(w).Encode(book{ID: 7, Name: "Reading"})
		case "/api/pages":
			if injected.CompareAndSwap(false, true) {
				_ = os.Remove(store.path)
				_ = os.Mkdir(store.path, 0o700)
			}
			item := samplePage()
			item.ID = 43
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(item)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a.client = newClient(srv.URL, testTokenID, testTokenSecret)

	args := []byte(`{"book_id":7,"name":"Rollback test","markdown":"Body"}`)
	if _, err := a.doAction(t.Context(), "rb-1", "bookstack_create_page", args); err == nil {
		t.Fatal("expected error when final receipt persistence fails")
	}

	// Restore writable file path; memory MUST have rolled back to pending, not done.
	_ = os.Remove(store.path)
	if _, err := a.doAction(t.Context(), "rb-1", "bookstack_create_page", args); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("expected unknown outcome after rollback, got err=%v", err)
	}

	t.Run("read-only directory leaves existing receipts intact without leftover temp files", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permission bits")
		}
		roDir := filepath.Join(t.TempDir(), "private", "data")
		roStore, err := openWriteStore(roDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := roStore.commit(t.Context(), "ro-1", "k-1", "", nil, func(context.Context) (string, error) {
			return "ok-1", nil
		}); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(roStore.path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(roDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })

		if _, _, err := roStore.commit(t.Context(), "ro-2", "k-2", "", nil, func(context.Context) (string, error) {
			t.Fatal("mutate must not execute when initial pending persist fails")
			return "", nil
		}); err == nil {
			t.Fatal("expected failure writing to read-only directory")
		}
		after, err := os.ReadFile(roStore.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before) {
			t.Fatal("existing receipt file changed after failed write")
		}
		leftovers, err := filepath.Glob(filepath.Join(roDir, ".*.tmp"))
		if err != nil {
			t.Fatal(err)
		}
		if len(leftovers) != 0 {
			t.Fatalf("temporary files left behind: %v", leftovers)
		}
	})
}

func TestWriteStoreConcurrentUnrelatedAndSingleflight(t *testing.T) {
	t.Run("unrelated request_ids do not block each other", func(t *testing.T) {
		var inFlight atomic.Int32
		bothEntered := make(chan struct{})
		release := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/books/7":
				_ = json.NewEncoder(w).Encode(book{ID: 7, Name: "Reading"})
			case "/api/pages":
				if inFlight.Add(1) == 2 {
					close(bothEntered)
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				item := samplePage()
				item.ID = 43
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(item)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testTokenID, testTokenSecret), receipts: store}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()

		errs := make(chan error, 2)
		for _, id := range []string{"req-a", "req-b"} {
			go func(reqID string) {
				_, err := a.doAction(ctx, reqID, "bookstack_create_page", []byte(`{"book_id":7,"name":"Concurrent","markdown":"Body"}`))
				errs <- err
			}(id)
		}

		select {
		case <-bothEntered:
			close(release)
		case <-ctx.Done():
			close(release)
			t.Fatal("unrelated request_ids serialized behind global lock")
		}
		for range 2 {
			if err := <-errs; err != nil {
				t.Fatalf("concurrent unrelated write failed: %v", err)
			}
		}
	})

	t.Run("overlapping duplicate coalesces, mismatch fails fast, waiter cancel preserves leader", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var postCount atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/books/7":
				_ = json.NewEncoder(w).Encode(book{ID: 7, Name: "Reading"})
			case "/api/pages":
				if postCount.Add(1) == 1 {
					close(entered)
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				item := samplePage()
				item.ID = 44
				item.Name = "Coalesced"
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(item)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testTokenID, testTokenSecret), receipts: store}
		args := []byte(`{"book_id":7,"name":"Coalesced","markdown":"Body"}`)

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()

		leaderDone := make(chan error, 1)
		go func() {
			_, err := a.doAction(ctx, "same-1", "bookstack_create_page", args)
			leaderDone <- err
		}()

		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("leader did not enter remote POST")
		}

		// Mismatched parameters with same request_id must fail immediately while leader is in flight.
		mismatchCtx, mismatchCancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer mismatchCancel()
		if _, err := a.doAction(mismatchCtx, "same-1", "bookstack_create_page", []byte(`{"book_id":7,"name":"Different","markdown":"Body"}`)); err == nil || errors.Is(err, context.DeadlineExceeded) {
			close(release)
			t.Fatalf("expected immediate mismatch error while leader in flight, got %v", err)
		}

		// Waiter with cancelled context must unblock without aborting the active leader.
		waiterJoined := make(chan struct{}, 4)
		store.mu.Lock()
		store.onWait = func(string) {
			waiterJoined <- struct{}{}
		}
		store.mu.Unlock()

		waiterCancelCtx, cancelWaiter := context.WithCancel(ctx)
		cancelWaiter()
		if _, err := a.doAction(waiterCancelCtx, "same-1", "bookstack_create_page", args); !errors.Is(err, context.Canceled) {
			close(release)
			t.Fatalf("cancelled waiter returned %v, want context.Canceled", err)
		}
		<-waiterJoined

		// Coalescing duplicate waiter genuinely joins in-flight call before leader finishes.
		dupDone := make(chan error, 1)
		dupText := make(chan string, 1)
		go func() {
			res, err := a.doAction(ctx, "same-1", "bookstack_create_page", args)
			dupText <- res.Text
			dupDone <- err
		}()

		select {
		case <-waiterJoined:
		case <-ctx.Done():
			close(release)
			t.Fatal("coalescing waiter did not join active in-flight call")
		}

		close(release)
		if err := <-leaderDone; err != nil {
			t.Fatalf("leader failed: %v", err)
		}
		if err := <-dupDone; err != nil {
			t.Fatalf("coalesced duplicate failed: %v", err)
		}
		if gotText := <-dupText; !strings.Contains(gotText, "#44") {
			t.Fatalf("coalesced duplicate got %q, want result mentioning #44", gotText)
		}
		if got := postCount.Load(); got != 1 {
			t.Fatalf("POST count = %d, want 1", got)
		}

		// Replay after server is closed must succeed from local receipt without network.
		srv.Close()
		if _, err := a.doAction(ctx, "same-1", "bookstack_create_page", args); err != nil {
			t.Fatalf("local replay of completed receipt failed when server was down: %v", err)
		}
	})

	t.Run("leader panic wakes blocked waiters cleanly and preserves pending state", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		releasePanic := make(chan struct{})
		waiterJoined := make(chan struct{}, 2)
		store.onWait = func(string) { waiterJoined <- struct{}{} }

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()

		leaderPanicked := make(chan any, 1)
		go func() {
			defer func() { leaderPanicked <- recover() }()
			_, _, _ = store.commit(ctx, "panic-1", "k-panic", "", nil, func(context.Context) (string, error) {
				close(entered)
				<-releasePanic
				panic("synthetic leader panic")
			})
		}()

		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("leader did not enter mutate")
		}

		waiterErr := make(chan error, 1)
		go func() {
			_, _, err := store.commit(ctx, "panic-1", "k-panic", "", nil, func(context.Context) (string, error) {
				return "never", nil
			})
			waiterErr <- err
		}()

		select {
		case <-waiterJoined:
		case <-ctx.Done():
			close(releasePanic)
			t.Fatal("waiter did not join before panic")
		}

		close(releasePanic)
		select {
		case p := <-leaderPanicked:
			if p == nil {
				t.Fatal("expected leader panic to propagate")
			}
		case <-ctx.Done():
			t.Fatal("leader did not exit after panic")
		}
		select {
		case err := <-waiterErr:
			if err == nil || !strings.Contains(err.Error(), "inspect") {
				t.Fatalf("waiter after panic got err=%v, want inspect error", err)
			}
		case <-ctx.Done():
			t.Fatal("waiter deadlocked after leader panic")
		}

		// Subsequent retry sees persisted pending unknown outcome.
		if _, _, err := store.commit(ctx, "panic-1", "k-panic", "", nil, func(context.Context) (string, error) {
			return "never", nil
		}); err == nil || !strings.Contains(err.Error(), "unknown outcome") {
			t.Fatalf("post-panic retry got %v, want unknown outcome", err)
		}
	})

	t.Run("preflight panic wakes waiters without burning pending receipt", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		releasePanic := make(chan struct{})
		waiterJoined := make(chan struct{}, 2)
		store.onWait = func(string) { waiterJoined <- struct{}{} }

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()

		leaderPanicked := make(chan any, 1)
		go func() {
			defer func() { leaderPanicked <- recover() }()
			_, _, _ = store.commit(ctx, "preflight-panic-1", "k-pf", "", func(context.Context) error {
				close(entered)
				<-releasePanic
				panic("synthetic preflight panic")
			}, func(context.Context) (string, error) {
				return "never", nil
			})
		}()

		<-entered
		waiterErr := make(chan error, 1)
		go func() {
			_, _, err := store.commit(ctx, "preflight-panic-1", "k-pf", "", nil, func(context.Context) (string, error) {
				return "never", nil
			})
			waiterErr <- err
		}()
		<-waiterJoined
		close(releasePanic)

		if p := <-leaderPanicked; p == nil {
			t.Fatal("expected preflight panic to propagate")
		}
		if err := <-waiterErr; err == nil {
			t.Fatal("waiter expected error after preflight panic")
		}
		// Because preflight panicked before pending write, retry succeeds cleanly.
		store.onWait = nil
		got, executed, err := store.commit(ctx, "preflight-panic-1", "k-pf", "", nil, func(context.Context) (string, error) {
			return "ok-after-preflight-panic", nil
		})
		if err != nil || !executed || got != "ok-after-preflight-panic" {
			t.Fatalf("retry after preflight panic: got=%q executed=%v err=%v", got, executed, err)
		}
	})
}

func TestWriteStoreLargeReceiptsAndDraftIDRestartSafety(t *testing.T) {
	t.Run("14 valid 60000-rune Han page writes survive restart under 2 MiB file limit", func(t *testing.T) {
		f := newFakeBookStack(t)
		a := f.app()
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = store

		bigMD := strings.Repeat("汉", maxMarkdownChars)
		raw, err := json.Marshal(createArgs{BookID: 7, Name: "Large page", Markdown: bigMD})
		if err != nil {
			t.Fatal(err)
		}
		for i := range 14 {
			if _, err := a.doAction(t.Context(), "big-"+string(rune('a'+i)), "bookstack_create_page", raw); err != nil {
				t.Fatalf("write %d failed: %v", i, err)
			}
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore failed after 14 valid writes: %v", err)
		}
		if len(reloaded.entries) != 14 {
			t.Fatalf("reloaded entries = %d, want 14", len(reloaded.entries))
		}
	})

	t.Run("long DraftID cannot write >128-byte receipt ID that bricks startup", func(t *testing.T) {
		f := newFakeBookStack(t)
		a := f.app()
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = store

		longDraft := strings.Repeat("d", 125)
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
		_, err = a.action(t.Context(), withAction(r, "confirm-create", pageState{
			Mode:     "review-create",
			BookID:   7,
			DraftID:  longDraft,
			Name:     "Note",
			Markdown: "Body",
		}))
		if err == nil {
			// Check whether it actually bricked restart.
			if _, reopenErr := openWriteStore(dir); reopenErr != nil {
				t.Fatalf("confirm-create with 125-char DraftID succeeded and bricked openWriteStore: %v", reopenErr)
			}
			t.Fatal("confirm-create accepted 125-char DraftID whose prefixed request_id exceeds 128 bytes")
		}
	})
}

func TestWriteStoreRejectsSymlinksExcessAndCorruptReceipts(t *testing.T) {
	t.Run("rejects symlinked receipt file", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore followed symlinked write-receipts.json")
		}
	})

	t.Run("rejects symlinked data directory", func(t *testing.T) {
		realDir := t.TempDir()
		linkDir := filepath.Join(t.TempDir(), "link-data")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(linkDir); err == nil {
			t.Fatal("openWriteStore followed symlinked data directory")
		}
	})

	t.Run("rejects excess entries and duplicate JSON keys", func(t *testing.T) {
		dir := t.TempDir()
		entries := make(map[string]writeReceipt, 257)
		for i := range 257 {
			entries[strings.Repeat("k", 4)+string(rune('a'+i/26))+string(rune('a'+i%26))] = writeReceipt{
				Key:       "bookstack_create_page:sha256:00",
				Status:    "done",
				StartedAt: time.Now().UTC(),
			}
		}
		raw, _ := json.Marshal(entries)
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted >256 entries")
		}

		dupDir := t.TempDir()
		dup := `{"r1":{"key":"k1","status":"done"},"r1":{"key":"k2","status":"done"}}`
		if err := os.WriteFile(filepath.Join(dupDir, "write-receipts.json"), []byte(dup), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dupDir); err == nil {
			t.Fatal("openWriteStore accepted duplicate receipt keys in JSON")
		}
	})
}

type staticErrTransport struct{ err error }

func (s staticErrTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, s.err }

func TestCredentialsRedactionCancellationAndStatusHygiene(t *testing.T) {
	t.Run("trims surrounding whitespace on valid tokens and sends trimmed Authorization header", func(t *testing.T) {
		var gotAuth atomic.Value
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth.Store(r.Header.Get("Authorization"))
			if r.Header.Get("Authorization") != "Token "+testTokenID+":"+testTokenSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(listPage[book]{Data: []book{{ID: 7, Name: "Reading", Slug: "reading"}}, Total: 1})
		}))
		t.Cleanup(srv.Close)

		cfg, _ := json.Marshal(struct {
			InstanceURL string `json:"instance_url"`
		}{InstanceURL: srv.URL})
		a := newApp()
		in := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config: cfg,
				Secrets: map[string]string{
					"token_id":     " \t " + testTokenID + " \r\n",
					"token_secret": "\n " + testTokenSecret + "\t ",
				},
				Extension: &wire.ExtensionInfo{ID: connectorID, DataDir: t.TempDir()},
			},
		}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("init rejected valid tokens with surrounding whitespace: %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("status after trimmed token init = %v, want ok", st)
		}
		text, err := a.callTool(t.Context(), "bookstack_books", json.RawMessage(`{}`))
		if err != nil || !strings.Contains(text, "Reading") {
			t.Fatalf("callTool with trimmed tokens failed: err=%v text=%q", err, text)
		}
		wantAuth := "Token " + testTokenID + ":" + testTokenSecret
		if got, _ := gotAuth.Load().(string); got != wantAuth {
			t.Fatalf("Authorization header = %q, want %q", got, wantAuth)
		}

		// Direct newClient construction also trims ordinary surrounding whitespace.
		direct := newClient(srv.URL, "  "+testTokenID+"\n", "\t"+testTokenSecret+"\r\n")
		if !direct.configured() {
			t.Fatal("newClient did not treat trimmed valid tokens as configured")
		}
		if _, err := direct.books(t.Context(), 0); err != nil {
			t.Fatalf("direct client with trimmed tokens failed: %v", err)
		}
	})

	t.Run("whitespace-only tokens are treated as unconfigured without invalid-token error", func(t *testing.T) {
		f := newFakeBookStack(t)
		cfg, _ := json.Marshal(struct {
			InstanceURL string `json:"instance_url"`
		}{InstanceURL: f.srv.URL})

		// Empty URL + whitespace-only secrets => unconfigured, no error.
		aEmpty := newApp()
		if _, err := aEmpty.init(t.Context(), &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:    []byte(`{}`),
				Secrets:   map[string]string{"token_id": "  \n", "token_secret": "\t \r\n"},
				Extension: &wire.ExtensionInfo{ID: connectorID, DataDir: t.TempDir()},
			},
		}, nil); err != nil {
			t.Fatalf("init with empty URL and whitespace-only secrets failed: %v", err)
		}
		if st := aEmpty.status(); st["state"] != "not_configured" {
			t.Fatalf("status = %v, want not_configured", st)
		}

		// Valid URL + whitespace-only secrets => unconfigured, not invalid-token error.
		aURLOnly := newApp()
		if _, err := aURLOnly.init(t.Context(), &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:    cfg,
				Secrets:   map[string]string{"token_id": "  \n", "token_secret": "\t "},
				Extension: &wire.ExtensionInfo{ID: connectorID, DataDir: t.TempDir()},
			},
		}, nil); err != nil {
			t.Fatalf("init with valid URL and whitespace-only secrets failed: %v", err)
		}
		if st := aURLOnly.status(); st["state"] != "not_configured" {
			t.Fatalf("status = %v, want not_configured", st)
		}
		if _, err := aURLOnly.callTool(t.Context(), "bookstack_books", json.RawMessage(`{}`)); err == nil || errors.Is(err, errInvalidToken) {
			t.Fatalf("callTool with whitespace-only secrets returned %v, want not-configured error", err)
		}

		direct := newClient(f.srv.URL, "  \n", "\t ")
		if direct.tokenInvalid || direct.configured() {
			t.Fatalf("newClient whitespace-only tokens: tokenInvalid=%v configured=%v", direct.tokenInvalid, direct.configured())
		}
		if err := direct.configError(); err == nil || errors.Is(err, errInvalidToken) {
			t.Fatalf("newClient whitespace-only configError = %v, want not-configured", err)
		}
	})

	t.Run("rejects internal whitespace, CRLF injection, colon, NUL/DEL, BiDi anywhere, and overlong tokens", func(t *testing.T) {
		f := newFakeBookStack(t)
		cfg, _ := json.Marshal(struct {
			InstanceURL string `json:"instance_url"`
		}{InstanceURL: f.srv.URL})
		overlong := strings.Repeat("a", maxTokenPartLen+1)
		badTokens := []struct{ id, secret string }{
			{"id:colon", testTokenSecret},
			{testTokenID, "sec:colon"},
			{"id part", testTokenSecret},
			{testTokenID, "sec part"},
			{"id\tpart", testTokenSecret},
			{testTokenID, "sec\tpart"},
			{"id\npart", testTokenSecret},
			{testTokenID, "sec\npart"},
			{"id\r\nInjected: 1", testTokenSecret},
			{testTokenID, "sec\r\nX-Injected: 1"},
			{"\x00id", testTokenSecret},
			{"id\x00", testTokenSecret},
			{" \x00 ", testTokenSecret},
			{testTokenID, "\x00sec"},
			{testTokenID, "sec\x00"},
			{"\x7fid", testTokenSecret},
			{"id\x7f", testTokenSecret},
			{" \x7f ", testTokenSecret},
			{testTokenID, "\x7fsec"},
			{testTokenID, "sec\x7f"},
			{"\u202Eid", testTokenSecret},
			{"i\u202Ed", testTokenSecret},
			{"id\u202E", testTokenSecret},
			{"  \u202E  ", testTokenSecret},
			{"\u2066id", testTokenSecret},
			{testTokenID, "\u202Esec"},
			{testTokenID, "s\u202Eec"},
			{testTokenID, "sec\u202E"},
			{testTokenID, "  \u200F  "},
			{overlong, testTokenSecret},
			{testTokenID, overlong},
		}
		for _, tc := range badTokens {
			a := newApp()
			in := &ext.Init{
				InitializeParams: wire.InitializeParams{
					Config:    cfg,
					Secrets:   map[string]string{"token_id": tc.id, "token_secret": tc.secret},
					Extension: &wire.ExtensionInfo{ID: connectorID, DataDir: t.TempDir()},
				},
			}
			if _, err := a.init(t.Context(), in, nil); !errors.Is(err, errInvalidToken) {
				t.Fatalf("init(%q, %q) err = %v, want errInvalidToken", tc.id, tc.secret, err)
			}
			c := newClient(f.srv.URL, tc.id, tc.secret)
			if _, err := c.books(t.Context(), 0); !errors.Is(err, errInvalidToken) {
				t.Fatalf("newClient(%q, %q).books() err = %v, want errInvalidToken", tc.id, tc.secret, err)
			}
		}
	})

	t.Run("redacts proxy credentials and tokens from transport errors", func(t *testing.T) {
		proxySecret := "proxy-super-secret-token-999"
		c := newClient("https://docs.example.com", testTokenID, testTokenSecret)
		c.http = &http.Client{
			Transport: staticErrTransport{
				err: errors.New("proxyconnect tcp: http://alice:" + proxySecret + "@proxy.internal:8080/api failed with Token " + testTokenID + ":" + testTokenSecret),
			},
		}
		a := &app{client: c, receipts: newWriteStore("")}
		_, err := a.callTool(t.Context(), "bookstack_books", json.RawMessage(`{}`))
		if err == nil {
			t.Fatal("expected transport error")
		}
		for _, leak := range []string{proxySecret, testTokenID, testTokenSecret, "proxy.internal"} {
			if strings.Contains(err.Error(), leak) {
				t.Fatalf("error leaked sensitive data %q: %v", leak, err)
			}
			if stErr, _ := a.status()["error"].(string); strings.Contains(stErr, leak) {
				t.Fatalf("status error leaked sensitive data %q: %s", leak, stErr)
			}
		}
	})

	t.Run("cancellation and local validation errors do not poison status, empty base is not_configured", func(t *testing.T) {
		f := newFakeBookStack(t)
		a := f.app()

		// Local validation error must not poison status.
		if _, err := a.callTool(t.Context(), "bookstack_books", json.RawMessage(`{"offset":-1}`)); err == nil {
			t.Fatal("expected negative offset error")
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("local validation error poisoned status: %v", st)
		}

		// Cancelled context must preserve context.Canceled and not poison status.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := a.callTool(ctx, "bookstack_books", json.RawMessage(`{}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled request returned %v, want context.Canceled", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("cancelled request poisoned status: %v", st)
		}

		// Empty base with tokens set must report not_configured.
		noBase := &app{client: newClient("", testTokenID, testTokenSecret), receipts: newWriteStore("")}
		if st := noBase.status(); st["state"] != "not_configured" {
			t.Fatalf("empty base reported state %v, want not_configured", st)
		}
	})
}

func TestInstanceURLRedirectsResponseAndPaginationBounds(t *testing.T) {
	t.Run("instanceURL rejects query/fragment markers, bad ports, empty host, traversal, and BiDi", func(t *testing.T) {
		bad := []string{
			"https://docs.example.com?",
			"https://docs.example.com#",
			"https://:443",
			"https://docs.example.com:",
			"https://docs.example.com:0",
			"https://docs.example.com:99999",
			"https://docs.example.com/a/../b",
			"https://docs.example.com/%2e%2e/b",
			`https://docs.example.com\evil`,
			"https://docs.example.com/\u202E",
		}
		for _, raw := range bad {
			if got, err := instanceURL(raw); err == nil {
				t.Fatalf("instanceURL(%q) unexpectedly accepted %q", raw, got)
			}
		}
	})

	t.Run("replaced http.Client still refuses redirects without leaking Authorization", func(t *testing.T) {
		var leaked atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				leaked.Store(true)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[]}`))
		}))
		t.Cleanup(target.Close)

		redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/api/books", http.StatusTemporaryRedirect)
		}))
		t.Cleanup(redirector.Close)

		c := newClient(redirector.URL, testTokenID, testTokenSecret)
		c.http = redirector.Client()
		if _, err := c.books(t.Context(), 0); err == nil {
			t.Fatal("client followed redirect after c.http replacement")
		}
		if leaked.Load() {
			t.Fatal("Authorization header leaked across redirect")
		}
	})

	t.Run("204, empty, null, and trailing-brace JSON bodies are rejected for object endpoints", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/books/7":
				w.WriteHeader(http.StatusNoContent)
			case "/api/books/8":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":8,"name":"Book"}}`))
			case "/api/pages":
				w.WriteHeader(http.StatusCreated)
			default:
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("null"))
			}
		}))
		t.Cleanup(srv.Close)
		c := newClient(srv.URL, testTokenID, testTokenSecret)
		if _, err := c.book(t.Context(), 7); err == nil {
			t.Fatal("book() accepted 204 No Content")
		}
		if _, err := c.book(t.Context(), 8); err == nil {
			t.Fatal("book() accepted trailing closing brace in JSON response")
		}
		if _, err := c.createPage(t.Context(), 7, "Title", "Body"); err == nil {
			t.Fatal("createPage() accepted empty 201 body")
		}
		if _, err := c.page(t.Context(), 42); err == nil {
			t.Fatal("page() accepted null JSON body")
		}
		if got := safePageLinkForBase("https://docs.example.com/wiki", "https://docs.example.com/other/page"); got != "" {
			t.Fatalf("safePageLinkForBase allowed off-subpath link %q", got)
		}
		if got := safePageLinkForBase("https://docs.example.com/wiki", "https://docs.example.com/wiki/books/1"); got == "" {
			t.Fatal("safePageLinkForBase rejected valid subpath link")
		}
	})

	t.Run("extreme pagination offset and search page are rejected before overflow", func(t *testing.T) {
		f := newFakeBookStack(t)
		a := f.app()
		rawOffset, _ := json.Marshal(struct {
			Offset int `json:"offset"`
		}{Offset: math.MaxInt})
		if _, err := a.callTool(t.Context(), "bookstack_books", rawOffset); err == nil {
			t.Fatal("bookstack_books accepted math.MaxInt offset")
		}
		rawPage, _ := json.Marshal(struct {
			Query string `json:"query"`
			Page  int    `json:"page"`
		}{Query: "context", Page: math.MaxInt})
		if _, err := a.callTool(t.Context(), "bookstack_search", rawPage); err == nil {
			t.Fatal("bookstack_search accepted math.MaxInt page")
		}
	})
}

func TestStrictJSONDecodingAndCrossToolIsolation(t *testing.T) {
	f := newFakeBookStack(t)
	a := f.app()

	t.Run("rejects trailing brace, duplicate keys, and Unicode/ASCII case-folded shadowing", func(t *testing.T) {
		cases := []string{
			`{"book_id":7}}`,
			`{"book_id":7}{}`,
			`{"book_id":1,"book_id":7}`,
			`{"BOOK_ID":7}`,
			`{"book_id":1,"Book_ID":7}`,
			`{"boo\u212a_id":7}`,
		}
		for _, raw := range cases {
			if _, err := a.callTool(t.Context(), "bookstack_pages", json.RawMessage(raw)); err == nil {
				t.Fatalf("bookstack_pages accepted invalid JSON %s", raw)
			}
		}
		if _, err := a.callTool(t.Context(), "bookstack_books", json.RawMessage(`{"off\u017fet":50}`)); err == nil {
			t.Fatal("bookstack_books accepted Unicode long-s folded key")
		}
		if _, err := a.connector(t.Context(), "actions.do", json.RawMessage(`{"contribution":"bookstack","name":"bookstack_create_page","request_id":"r1","reque\u017ft_id":"r2","args":{"book_id":7,"name":"A","markdown":"B"}}`)); err == nil {
			t.Fatal("connector accepted Unicode long-s shadowed request_id")
		}
	})

	t.Run("rejects cross-tool unknown fields and explicit page 0", func(t *testing.T) {
		if _, err := a.callTool(t.Context(), "bookstack_books", json.RawMessage(`{"page_id":42}`)); err == nil {
			t.Fatal("bookstack_books accepted page_id")
		}
		if _, err := a.callTool(t.Context(), "bookstack_page", json.RawMessage(`{"page_id":42,"offset":50}`)); err == nil {
			t.Fatal("bookstack_page accepted offset")
		}
		if _, err := a.callTool(t.Context(), "bookstack_search", json.RawMessage(`{"query":"context","page":0}`)); err == nil {
			t.Fatal("bookstack_search accepted explicit page: 0")
		}
	})

	t.Run("connector envelope rejects duplicate/case-folded keys while allowing unknown future fields", func(t *testing.T) {
		if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"contribution":"bookstack","name":"bookstack_page","NAME":"bookstack_books"}`)); err == nil {
			t.Fatal("connector accepted case-folded duplicate key")
		}
		if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"bookstack","future_field":"ok"}`)); err != nil {
			t.Fatalf("connector rejected forward-compatible unknown envelope field: %v", err)
		}
	})

	t.Run("manifest identity parser validates embedded ID and version", func(t *testing.T) {
		meta, err := parseManifestMeta(manifest)
		if err != nil || meta.ID != connectorID || meta.Version == "" {
			t.Fatalf("embedded manifest meta invalid: %+v %v", meta, err)
		}
		for _, bad := range []string{
			`{"id":"other","version":"1.0.0"}`,
			`{"id":"bookstack","version":""}`,
			`{"id":"bookstack","ID":"other","version":"1.0.0"}`,
		} {
			if _, err := parseManifestMeta([]byte(bad)); err == nil {
				t.Fatalf("parseManifestMeta accepted invalid manifest %s", bad)
			}
		}
	})

	t.Run("stale client errors after reinit do not overwrite new client status", func(t *testing.T) {
		f := newFakeBookStack(t)
		a := f.app()
		oldClient := a.client
		a.mu.Lock()
		a.client = newClient(f.srv.URL, testTokenID, testTokenSecret)
		a.lastErr = nil
		a.mu.Unlock()
		a.record(oldClient, errToken)
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("stale client poisoned new client status: %v", st)
		}
	})
}

func TestApprovalSummaryTitleAndBiDiSpoofing(t *testing.T) {
	t.Run("bookstack_update_page approval summary includes new title when provided", func(t *testing.T) {
		desc, err := describeAction("bookstack_update_page", json.RawMessage(`{"page_id":42,"name":"Renamed Page","markdown":"Body"}`))
		if err != nil {
			t.Fatalf("describeAction failed: %v", err)
		}
		summary, _ := desc["summary"].(string)
		if !strings.Contains(summary, "Renamed Page") {
			t.Fatalf("update approval summary omitted new title: %q", summary)
		}
	})

	t.Run("rejects Unicode line separators and BiDi override characters in title and markdown", func(t *testing.T) {
		for _, badTitle := range []string{"Safe\u2028Fake", "Safe\u2029Fake", "Safe\u202EFake", "Safe\u2066Fake"} {
			raw, _ := json.Marshal(createArgs{BookID: 7, Name: badTitle, Markdown: "Body"})
			if _, err := describeAction("bookstack_create_page", raw); err == nil {
				t.Fatalf("describeAction accepted spoofable title %q", badTitle)
			}
		}
		for _, badMD := range []string{"Body\u202Ereverse", "Body\u2066isolate"} {
			raw, _ := json.Marshal(createArgs{BookID: 7, Name: "Safe", Markdown: badMD})
			if _, err := describeAction("bookstack_create_page", raw); err == nil {
				t.Fatalf("describeAction accepted BiDi markdown %q", badMD)
			}
		}
	})
}

func TestDeclarativeUICheckViewLinksAndStateHygiene(t *testing.T) {
	t.Run("searchView drops cross-origin, uppercase-scheme, and oversized links and passes CheckView", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(listPage[searchResult]{
				Data: []searchResult{
					{ID: 1, BookID: 7, Name: "Evil link", Type: "book", URL: "https://evil.attacker.example/phish"},
					{ID: 2, BookID: 7, Name: "Upper scheme", Type: "book", URL: "HTTPS://127.0.0.1/books/2"},
					{ID: 3, BookID: 7, Name: "Huge URL", Type: "book", URL: srv.URL + "/" + strings.Repeat("a", 2500)},
					{ID: 4, BookID: 7, Name: "Same origin", Type: "book", URL: srv.URL + "/books/4"},
					{ID: 5, BookID: 7, Name: "\u202E\n\t", Type: "book", URL: srv.URL + "/books/5"},
				},
				Total: 5,
			})
		}))
		t.Cleanup(srv.Close)

		c := newClient(srv.URL, testTokenID, testTokenSecret)
		c.http = srv.Client()
		a := &app{client: c, receipts: newWriteStore("")}
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "search", Search: "hit", SearchPage: 1})
		if err != nil {
			t.Fatalf("searchView failed: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("searchView failed wire.CheckView: %v", err)
		}
		var links []string
		for _, item := range v.Sections[0].Items {
			if item.Type == wire.ComponentLink {
				links = append(links, item.URL)
			}
		}
		if len(links) != 1 || links[0] != srv.URL+"/books/4" {
			t.Fatalf("searchView emitted unexpected links %v, want only [%s/books/4]", links, srv.URL)
		}
	})

	t.Run("detail view never emits state exceeding wire.StateMost", func(t *testing.T) {
		f := newFakeBookStack(t)
		a := f.app()
		nearLimit := pageState{
			Mode:     "detail",
			PageID:   42,
			Markdown: strings.Repeat("a", wire.StateMost-60),
		}
		encoded := ext.EncodeState(nearLimit)
		if len(encoded) > wire.StateMost {
			t.Fatalf("test setup error: encoded len %d > %d", len(encoded), wire.StateMost)
		}
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: encoded}})
		if err == nil {
			if cerr := wire.CheckView(v); cerr != nil {
				t.Fatalf("detail render returned invalid view exceeding CheckView: %v", cerr)
			}
		}
	})

	t.Run("search resets stale book context and confirm requires review mode", func(t *testing.T) {
		f := newFakeBookStack(t)
		a := f.app()
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Values: map[string]string{"q": "context"}}}
		searchRes, err := a.action(t.Context(), withAction(r, "search", pageState{Mode: "pages", BookID: 7, BookName: "Reading"}))
		if err != nil || searchRes.View == nil {
			t.Fatalf("search from pages failed: %v", err)
		}
		detailRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "detail", State: searchRes.View.State, Values: map[string]string{"id": "42"},
		}})
		if err != nil || detailRes.View == nil {
			t.Fatalf("detail from search failed: %v", err)
		}
		backRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "back", State: detailRes.View.State,
		}})
		if err != nil || backRes.View == nil {
			t.Fatalf("back failed: %v", err)
		}
		if backRes.View.Search == nil || backRes.View.Search.Value != "context" {
			t.Fatalf("expected back to return to search view, got title=%q search=%+v", backRes.View.Title, backRes.View.Search)
		}

		// confirm-create must not bypass review-create mode.
		if _, err := a.action(t.Context(), withAction(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, "confirm-create", pageState{
			Mode: "create", BookID: 7, DraftID: "d-1", Name: "Bypass", Markdown: "Body",
		})); err == nil {
			t.Fatal("confirm-create bypassed review-create mode")
		}
		if _, err := a.action(t.Context(), withAction(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, "confirm-edit", pageState{
			Mode: "edit", PageID: 42, DraftID: "d-2", Name: "Bypass", Markdown: "Body",
		})); err == nil {
			t.Fatal("confirm-edit bypassed review-edit mode")
		}
	})
}
