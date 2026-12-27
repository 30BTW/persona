package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Rework round 1: an unconfigured extension must not leave a pending receipt
// for a request id that never reached Mealie.
func TestReworkUnconfiguredActionDoesNotPersistPending(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient("", ""), receipts: store}

	if _, err := a.doAction(context.Background(), "uncfg-1", "mealie_import_recipe",
		[]byte(`{"url":"https://recipes.example.com/dinner"}`)); err == nil {
		t.Fatal("unconfigured action succeeded")
	}
	store.mu.Lock()
	n := len(store.entries)
	store.mu.Unlock()
	if n != 0 {
		t.Fatalf("entries=%d, want 0 (no pending receipt)", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "write-receipts.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("receipt file should not be created, stat err=%v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.doAction(ctx, "cancel-pre-1", "mealie_import_recipe",
		[]byte(`{"url":"https://recipes.example.com/dinner"}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx err=%v, want context.Canceled", err)
	}
}

// Rework round 1: half configuration (instance URL but no token) must fail
// explicitly and fence the old client.
func TestReworkInitURLWithoutTokenFails(t *testing.T) {
	a := newApp()
	tr := &idleCloseTransport{}
	a.client.http.Transport = tr
	info := wire.ExtensionInfo{ID: "mealie", DataDir: t.TempDir()}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &info,
		Config:    []byte(`{"instance_url":"https://mealie.example.com"}`),
	}}
	if _, err := a.init(context.Background(), in, nil); err == nil {
		t.Fatal("half-configured init (URL without token) succeeded")
	}
	if tr.closed.Load() != 1 {
		t.Fatalf("old client close count=%d, want 1", tr.closed.Load())
	}
	if a.client.token != "" {
		t.Fatalf("empty-token client installed: %q", a.client.token)
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("state=%v, want not_configured", got)
	}
}

// Rework round 1: exactly 250 collected rows while the server reports more
// pages must hide Load more but still show a truncation footer.
func TestReworkExactCapWithServerMorePagesShowsFooter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var items []recipe
		// The server ignores perPage and returns the whole cap on page 1 while
		// still advertising more pages; the cap is reached before the page cap.
		if page == 1 {
			for i := 0; i < maxViewRecords; i++ {
				items = append(items, recipe{Name: fmt.Sprintf("r%d", i+1), Slug: fmt.Sprintf("recipe-%d", i+1)})
			}
		}
		_ = json.NewEncoder(w).Encode(recipePage{Items: items, Page: page, PerPage: 30, Total: 1000, TotalPages: 10})
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	st := pageState{Page: 1}
	v, err := a.page(context.Background(), stateReq("en", st), st)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != maxViewRecords {
		t.Fatalf("items=%d, want %d", len(v.Sections[0].Items), maxViewRecords)
	}
	if v.Sections[0].More != nil {
		t.Fatal("Load more must be hidden at the hard cap")
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("truncation footer missing when exactly the cap fills and more pages exist")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

// Rework round 1: search input with control or bidirectional characters must
// be rejected before it is persisted into page state.
func TestReworkSearchRejectsControlAndBidi(t *testing.T) {
	a := newApp()
	for _, q := range []string{"bad‮", "line\nbreak", "bad\xff"} {
		r := &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "search",
			Values: map[string]string{"q": q},
		}}
		if _, err := a.action(context.Background(), r); err == nil {
			t.Fatalf("accepted invalid search query %q", q)
		}
	}
}

type reworkCountingBody struct{ closed atomic.Bool }

func (b *reworkCountingBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *reworkCountingBody) Close() error             { b.closed.Store(true); return nil }

// Rework round 2: an error response with a body is closed, and nil responses
// or bodies are safe.
func TestReworkCloseResponseBodyOnError(t *testing.T) {
	body := &reworkCountingBody{}
	closeResponseBody(&http.Response{StatusCode: http.StatusInternalServerError, Body: body})
	if !body.closed.Load() {
		t.Fatal("response body was not closed")
	}
	closeResponseBody(nil)
	closeResponseBody(&http.Response{})
}

// Rework round 2: nil and zero-value stores must not panic and zero-value
// maps initialize lazily.
func TestReworkNilAndZeroValueStoreGuards(t *testing.T) {
	var nilStore *writeStore
	if _, _, err := nilStore.commitCtx(context.Background(), "id", "k", func() (string, error) {
		return "x", nil
	}); err == nil {
		t.Fatal("nil store accepted a write")
	}

	z := &writeStore{}
	text, replayed, err := z.commitCtx(context.Background(), "id", "k", func() (string, error) {
		return "ok", nil
	})
	if err != nil || text != "ok" || replayed {
		t.Fatalf("zero store commit=(%q,%v,%v)", text, replayed, err)
	}
}
