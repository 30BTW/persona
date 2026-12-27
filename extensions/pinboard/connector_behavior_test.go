package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type auditHub struct {
	mu          sync.Mutex
	invalidates int
	lastPage    string
	called      chan struct{}
}

func newAuditHub() *auditHub {
	return &auditHub{called: make(chan struct{}, 8)}
}

func (h *auditHub) Invalidate(page string) error {
	h.mu.Lock()
	h.invalidates++
	h.lastPage = page
	h.mu.Unlock()
	select {
	case h.called <- struct{}{}:
	default:
	}
	return nil
}

func (h *auditHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.invalidates
}

type auditBlockServer struct {
	srv     *httptest.Server
	entered chan struct{}
	release chan struct{}
	done    chan struct{}
	adds    atomic.Int64
	once    sync.Once
}

func newAuditBlockServer(t *testing.T) *auditBlockServer {
	b := &auditBlockServer{
		entered: make(chan struct{}, 16),
		release: make(chan struct{}),
		done:    make(chan struct{}, 16),
	}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("auth_token") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/posts/add" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		b.adds.Add(1)
		select {
		case b.entered <- struct{}{}:
		default:
		}
		<-b.release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result_code":"done"}`))
		select {
		case b.done <- struct{}{}:
		default:
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *auditBlockServer) releaseNow() { b.once.Do(func() { close(b.release) }) }

func auditAddArgs(url string) []byte {
	return []byte(`{"url":"` + url + `","title":"T"}`)
}

func TestAuditDifferentIDsRunConcurrently(t *testing.T) {
	b := newAuditBlockServer(t)
	defer b.releaseNow()
	a := &app{client: newClient(b.srv.URL, testToken), receipts: newWriteStore("")}

	firstDone := make(chan error, 1)
	go func() {
		_, err := a.doAction(context.Background(), "id-a", "pinboard_add", auditAddArgs("https://example.com/a"))
		firstDone <- err
	}()
	select {
	case <-b.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first write never reached the server")
	}

	secondDone := make(chan error, 1)
	go func() {
		_, err := a.doAction(context.Background(), "id-b", "pinboard_add", auditAddArgs("https://example.com/b"))
		secondDone <- err
	}()
	select {
	case <-b.entered:
	case <-time.After(time.Second):
		t.Fatal("different request id was serialized behind the in-flight write")
	}

	b.releaseNow()
	for _, ch := range []chan error{firstDone, secondDone} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("write did not finish after release")
		}
	}
	if got := b.adds.Load(); got != 2 {
		t.Fatalf("remote adds = %d, want 2", got)
	}
}

func TestAuditSameIDDifferentKeyConflictsImmediately(t *testing.T) {
	b := newAuditBlockServer(t)
	defer b.releaseNow()
	a := &app{client: newClient(b.srv.URL, testToken), receipts: newWriteStore("")}

	go func() {
		_, _ = a.doAction(context.Background(), "id-c", "pinboard_add", auditAddArgs("https://example.com/c"))
	}()
	select {
	case <-b.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("leader never entered")
	}

	conflict := make(chan error, 1)
	go func() {
		_, err := a.doAction(context.Background(), "id-c", "pinboard_add", auditAddArgs("https://example.com/other"))
		conflict <- err
	}()
	select {
	case err := <-conflict:
		if err == nil || !strings.Contains(err.Error(), "different") {
			t.Fatalf("want immediate mismatch, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("same id different key waited on the global lock instead of conflicting")
	}
	b.releaseNow()
}

func TestAuditLeaderCancelStillFiresFirstSuccessSideEffectsOnce(t *testing.T) {
	b := newAuditBlockServer(t)
	defer b.releaseNow()
	hub := newAuditHub()
	a := &app{client: newClient(b.srv.URL, testToken), receipts: newWriteStore(""), hub: hub}

	ctx, cancel := context.WithCancel(context.Background())
	leaderDone := make(chan error, 1)
	go func() {
		_, err := a.doAction(ctx, "cancel-1", "pinboard_add", auditAddArgs("https://example.com/x"))
		leaderDone <- err
	}()
	select {
	case <-b.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("leader never entered")
	}
	cancel()
	select {
	case err := <-leaderDone:
		if err == nil {
			t.Fatal("canceled leader should return an error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not return on cancel")
	}

	b.releaseNow()
	select {
	case <-b.done:
	case <-time.After(3 * time.Second):
		t.Fatal("detached write never completed")
	}
	select {
	case <-hub.called:
	case <-time.After(2 * time.Second):
		t.Fatal("Invalidate did not fire after detached success")
	}
	if got := hub.count(); got != 1 {
		t.Fatalf("Invalidate calls = %d, want exactly 1 after detached success", got)
	}
	a.mu.RLock()
	ok := !a.lastOK.IsZero()
	a.mu.RUnlock()
	if !ok {
		t.Fatal("last_sync was not recorded after detached first success")
	}
}

func TestAuditLongDraftIDDoesNotBrickStore(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := newFakePinboard(t)
	a := &app{client: newClient(f.srv.URL, testToken), receipts: store}

	// 128-char drafts produce a 138-char request id and must be rejected before
	// any receipt is persisted, so the store stays loadable.
	_, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-create",
		State: ext.EncodeState(pageState{Mode: "review-create", DraftID: strings.Repeat("d", 128),
			URL: "https://example.com/long", Title: "T"}),
	}})
	if err == nil {
		t.Fatal("128-char draft must be rejected before building the request id")
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("store must remain loadable after an oversized draft: %v", err)
	}

	// The 118-char boundary fits the ui-create: prefix inside maxRequestIDBytes.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-create",
		State: ext.EncodeState(pageState{Mode: "review-create", DraftID: strings.Repeat("d", maxDraftIDLen),
			URL: "https://example.com/ok", Title: "T"}),
	}}); err != nil {
		t.Fatalf("boundary draft rejected: %v", err)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("store must reload after a boundary draft: %v", err)
	}
}

func TestAuditConfirmCreateRequiresReviewMode(t *testing.T) {
	f := newFakePinboard(t)
	a := f.app()
	before := f.adds
	_, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-create",
		State: ext.EncodeState(pageState{Mode: "recent", DraftID: "d1",
			URL: "https://example.com/x", Title: "T"}),
	}})
	if err == nil {
		t.Fatal("confirm-create accepted outside review-create mode")
	}
	if f.adds != before {
		t.Fatalf("write happened outside review mode: adds %d", f.adds)
	}
}

func auditInitParams(dir string, token string) *ext.Init {
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &wire.ExtensionInfo{DataDir: dir},
		Secrets:   map[string]string{"api_token": token},
	}}
}

func TestAuditEmptyTokenClearsCredentialsAndClosesClient(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	if _, err := a.init(t.Context(), auditInitParams(dir, testToken), nil); err != nil {
		t.Fatal(err)
	}
	if a.status()["state"] != "ok" {
		t.Fatalf("state after token = %v", a.status())
	}
	if _, err := a.init(t.Context(), auditInitParams(dir, ""), nil); err != nil {
		t.Fatal(err)
	}
	st := a.status()
	if st["state"] != "not_configured" {
		t.Fatalf("empty token did not clear credentials: %v", st)
	}
	a.mu.RLock()
	token := a.client.token
	a.mu.RUnlock()
	if token != "" {
		t.Fatalf("old token remained in client: %q", token)
	}
}

func TestAuditTypedNilHubDoesNotPanic(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	var nilHub *ext.Hub
	if _, err := a.init(t.Context(), auditInitParams(dir, testToken), nilHub); err != nil {
		t.Fatal(err)
	}
	f := newFakePinboard(t)
	a.client = newClient(f.srv.URL, testToken)
	if _, err := a.doAction(t.Context(), "nilhub-1", "pinboard_add", auditAddArgs("https://example.com/z")); err != nil {
		t.Fatalf("doAction with typed-nil hub: %v", err)
	}
}

func TestAuditReadEndpointsFailClosedOnEmptyNullAnd204(t *testing.T) {
	cases := []struct {
		name string
		body string
		code int
	}{
		{"empty", "", http.StatusOK},
		{"whitespace", "   \n\t ", http.StatusOK},
		{"null", "null", http.StatusOK},
		{"no content", "", http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("auth_token") != testToken {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
			_, err := a.callTool(t.Context(), "pinboard_recent", []byte(`{}`))
			if err == nil {
				t.Fatalf("%s body accepted as a successful read", tc.name)
			}
		})
	}
}

func TestAuditCanceledReadReturnsContextCanceled(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := a.callTool(ctx, "pinboard_recent", []byte(`{}`))
		done <- err
	}()
	<-entered
	cancel()
	close(release)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("read did not return after cancel")
	}
}

func TestAuditStrictDecodeRejectsDuplicateKeys(t *testing.T) {
	var in struct {
		Tags string `json:"tags"`
	}
	if err := decodeStrictObject([]byte(`{"tags":"a","tags":"b"}`), maxArgsBytes, &in, true, "tags"); err == nil {
		t.Fatal("duplicate JSON key accepted")
	}
}

func TestAuditReceiptStoreRejectsUnknownAndDuplicateFields(t *testing.T) {
	dir := t.TempDir()
	raw := `{"r1":{"key":"k","status":"done","started_at":"2026-12-27T00:00:00Z","text":"x","bogus":1}}`
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("unknown nested receipt field accepted")
	}

	dup := `{"r1":{"key":"k","key":"k2","status":"done","started_at":"2026-12-27T00:00:00Z"}}`
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(dup), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("duplicate nested receipt key accepted")
	}
}

func TestAuditReceiptStoreRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("symlinked receipt file accepted")
	}
}

func TestAuditPersistedKeyIsDigest(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	key := "pinboard_add:" + `{"url":"https://example.com/a","title":"T"}`
	if _, _, err := store.commitCtx(context.Background(), "digest-1", key, func() (string, error) { return "ok", nil }); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "write-receipts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"sha256:`) {
		t.Fatalf("receipt key was not stored as digest: %s", data)
	}
}

func TestAuditStartIsBounded(t *testing.T) {
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{
		State: ext.EncodeState(pageState{Start: 1_000_000}),
	}}); err == nil {
		t.Fatal("huge start accepted by readState")
	}
}

func TestAuditMoreStopsAtHardCap(t *testing.T) {
	f := newFakePinboard(t)
	a := f.app()
	_, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more",
		State: ext.EncodeState(pageState{Mode: "archive", Start: 1_000_000}),
	}})
	if err == nil {
		t.Fatal("Load more beyond the hard cap was accepted")
	}
}

func TestAuditTruncationFooterAndRealShownCount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("auth_token") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		items := make([]bookmark, 320)
		for i := range items {
			items[i] = bookmark{Href: fmt.Sprintf("https://example.com/%d", i), Description: fmt.Sprintf("B%d", i)}
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("truncated list has no footer notice")
	}
}

func TestAuditFullInvalidPageStopsMore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("auth_token") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		items := make([]bookmark, 50)
		for i := range items {
			items[i] = bookmark{Description: "", Href: ""}
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6,
		State: ext.EncodeState(pageState{Mode: "archive", Start: 0}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More shown for a page with zero visible rows")
	}
}
