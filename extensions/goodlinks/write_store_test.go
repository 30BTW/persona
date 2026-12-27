package main

import (
	"context"
	"encoding/json"
	"errors"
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

type blockingWrites struct {
	srv      *httptest.Server
	entered  chan struct{}
	release  chan struct{}
	updates  atomic.Int32
	mu       sync.Mutex
	paths    []string
	closeOne sync.Once
}

func newBlockingWrites(t *testing.T) *blockingWrites {
	b := &blockingWrites{entered: make(chan struct{}, 16), release: make(chan struct{})}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		b.mu.Lock()
		b.paths = append(b.paths, r.URL.Path)
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch && r.URL.Path == "/api/v1/links/link-1" {
			b.updates.Add(1)
			select {
			case b.entered <- struct{}{}:
			default:
			}
			<-b.release
			_ = json.NewEncoder(w).Encode(sampleLink())
			return
		}
		_ = json.NewEncoder(w).Encode(sampleLink())
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *blockingWrites) app() *app {
	return &app{client: newClient(b.srv.URL, testToken), receipts: newWriteStore("")}
}

func (b *blockingWrites) releaseOnce() { b.closeOne.Do(func() { close(b.release) }) }

// Different request ids must run concurrently: one slow write must not hold
// back unrelated writes.
func TestDifferentRequestIDsRunConcurrently(t *testing.T) {
	b := newBlockingWrites(t)
	defer b.releaseOnce()
	a := b.app()

	first := make(chan error, 1)
	go func() {
		_, err := a.doAction(context.Background(), "id-a", "goodlinks_mark_read", []byte(`{"link_id":"link-1"}`))
		first <- err
	}()
	select {
	case <-b.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("leader write never reached the server")
	}

	second := make(chan error, 1)
	go func() {
		_, err := a.doAction(context.Background(), "id-b", "goodlinks_mark_read", []byte(`{"link_id":"link-1"}`))
		second <- err
	}()
	select {
	case <-b.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("different request id was blocked by the in-flight global write")
	}
	b.releaseOnce()
	for _, ch := range []chan error{first, second} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("write did not finish after release")
		}
	}
	if got := b.updates.Load(); got != 2 {
		t.Fatalf("updates = %d, want 2", got)
	}
}

// Same request id with different parameters must conflict immediately while
// the first write is still in flight, instead of waiting on the global lock.
func TestSameIDDifferentKeyConflictsImmediately(t *testing.T) {
	b := newBlockingWrites(t)
	defer b.releaseOnce()
	a := b.app()

	go func() {
		_, _ = a.doAction(context.Background(), "id-c", "goodlinks_mark_read", []byte(`{"link_id":"link-1"}`))
	}()
	select {
	case <-b.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("leader write never reached the server")
	}

	done := make(chan error, 1)
	go func() {
		_, err := a.doAction(context.Background(), "id-c", "goodlinks_toggle_star",
			[]byte(`{"link_id":"link-1","starred":true}`))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "different") {
			t.Fatalf("want immediate mismatch error, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("different key did not conflict while the first write was in flight")
	}
	b.releaseOnce()
}

func TestOpenWriteStoreRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "receipts.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("accepted a symlinked receipt file")
	}
}

func TestDraftIDCannotBrickReceiptStore(t *testing.T) {
	f := newFakeGoodLinks(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	longDraft := strings.Repeat("d", 128)
	_, err = a.action(t.Context(), withAction(r, "read", pageState{
		Mode: "detail", LinkID: "link-1", DraftID: longDraft,
	}))
	if err == nil {
		t.Fatal("128-char draft id must be rejected before building the request id")
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("receipt store must remain loadable: %v", err)
	}
}

type commitResult struct {
	text     string
	replayed bool
	err      error
}

func TestWriteStoreRollsBackToPendingWhenDonePersistFails(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	store.writeFn = func(path string, data []byte) error {
		if writes.Add(1) == 2 {
			return errors.New("injected done-write failure")
		}
		return os.WriteFile(path, data, 0o600)
	}
	_, _, err = store.commitCtx(context.Background(), "rb", "k", func(context.Context) (string, error) {
		return "ok", nil
	})
	if err == nil || !strings.Contains(err.Error(), "may have completed") {
		t.Fatalf("want done-write failure, got %v", err)
	}
	store.mu.Lock()
	got := store.entries["rb"]
	store.mu.Unlock()
	if got.Status != "pending" {
		t.Fatalf("memory status=%q want pending", got.Status)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if disk := reloaded.entries["rb"]; disk.Status != "pending" || disk.Text != "" {
		t.Fatalf("disk receipt=%+v want pending without text", disk)
	}
}

func TestWriteStoreDigestKeysAndLegacyPlaintextMatch(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	key := "goodlinks_mark_read:" + `{"link_id":"link-1"}`
	if _, _, err := store.commitCtx(context.Background(), "digest-1", key, func(context.Context) (string, error) {
		return "done", nil
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.entries["digest-1"].Key; !strings.HasPrefix(got, "sha256:") {
		t.Fatalf("persisted key = %q, want sha256 digest", got)
	}

	legacy := map[string]writeReceipt{
		"legacy-1": {Key: key, Status: "done", StartedAt: time.Now().UTC(), Text: "old result"},
	}
	raw, _ := json.Marshal(legacy)
	if err := os.WriteFile(dir+"/write-receipts.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyStore, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("legacy plaintext key rejected: %v", err)
	}
	calls := 0
	text, replayed, err := legacyStore.commitCtx(context.Background(), "legacy-1", key, func(context.Context) (string, error) {
		calls++
		return "new", nil
	})
	if err != nil || !replayed || text != "old result" || calls != 0 {
		t.Fatalf("legacy replay text=%q replayed=%v err=%v calls=%d", text, replayed, err, calls)
	}
	if _, _, err := legacyStore.commitCtx(context.Background(), "legacy-1", key+"changed", func(context.Context) (string, error) {
		t.Errorf("mismatch must not run fn")
		return "", nil
	}); err == nil {
		t.Fatal("legacy key mismatch accepted")
	}
}

func TestOpenWriteStoreRejectsUnknownAndFoldedReceiptFields(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cases := map[string]string{
		"unknown field": `{"r1":{"key":"k","status":"done","started_at":"` + now + `","text":"x","extra":1}}`,
		"folded key":    `{"r2":{"KEY":"k","status":"done","started_at":"` + now + `"}}`,
		"bad status":    `{"r3":{"key":"k","status":"weird","started_at":"` + now + `"}}`,
	}
	for name, raw := range cases {
		caseDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(caseDir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(caseDir); err == nil {
			t.Fatalf("%s accepted invalid receipt", name)
		}
	}

	validDir := t.TempDir()
	valid := `{"r4":{"key":"k","status":"done","started_at":"` + now + `","text":"ok"}}`
	if err := os.WriteFile(filepath.Join(validDir, "write-receipts.json"), []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(validDir); err != nil {
		t.Fatalf("valid receipt rejected: %v", err)
	}
}

func TestWriteStoreLeaderCancelDoesNotKillSharedWrite(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	leaderCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	waited := make(chan struct{}, 1)
	store.onWait = func() {
		select {
		case waited <- struct{}{}:
		default:
		}
	}
	var calls atomic.Int32
	leaderDone := make(chan commitResult, 1)
	go func() {
		text, replayed, err := store.commitCtx(leaderCtx, "cancel-1", "k", func(ctx context.Context) (string, error) {
			calls.Add(1)
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return "shared", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		})
		leaderDone <- commitResult{text, replayed, err}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("leader never entered")
	}
	cancel()
	select {
	case r := <-leaderDone:
		if !errors.Is(r.err, context.Canceled) || r.replayed {
			t.Fatalf("leader result=%+v want canceled first call", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return on request cancellation")
	}

	waiterDone := make(chan commitResult, 1)
	go func() {
		text, replayed, err := store.commitCtx(context.Background(), "cancel-1", "k", func(context.Context) (string, error) {
			t.Errorf("coalescing waiter must not run the write")
			return "", nil
		})
		waiterDone <- commitResult{text, replayed, err}
	}()
	select {
	case <-waited:
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not park on the in-flight write")
	}
	close(release)
	select {
	case r := <-waiterDone:
		if r.err != nil || r.text != "shared" || !r.replayed {
			t.Fatalf("waiter result=%+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter never received the shared result")
	}
	if calls.Load() != 1 {
		t.Fatalf("external writes=%d want 1", calls.Load())
	}
}
