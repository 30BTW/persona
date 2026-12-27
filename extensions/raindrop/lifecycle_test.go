package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// 1. Connector envelopes with no parameters arrive as the single JSON null.
// The old non-strict Unmarshal accepted it; strict decoding must keep that
// compatibility while still rejecting null followed by trailing tokens.
func TestConnectorAcceptsNullParams(t *testing.T) {
	a := newFakeRaindrop(t).app()
	if _, err := a.connector(t.Context(), "status", json.RawMessage("null")); err != nil {
		t.Fatalf("null connector params must be accepted for no-arg calls: %v", err)
	}
	if _, err := a.connector(t.Context(), "status", nil); err != nil {
		t.Fatalf("empty connector params must be accepted: %v", err)
	}
	if _, err := a.connector(t.Context(), "status", json.RawMessage("null {}")); err == nil {
		t.Fatal("null followed by trailing object must be rejected")
	}
}

// 1b. The connector envelope is size-bounded before any tokenization, including
// methods that do not carry args (status, tools.list).
func TestConnectorRejectsOversizedParams(t *testing.T) {
	a := newFakeRaindrop(t).app()
	big := `{"contribution":"raindrop","name":"status","padding":"` +
		strings.Repeat("a", maxConnectorBytes+64) + `"}`
	_, err := a.connector(t.Context(), "status", json.RawMessage(big))
	if err == nil {
		t.Fatal("oversized connector envelope was accepted")
	}
	var extErr *ext.Error
	if errors.As(err, &extErr) && extErr.Code != "invalid" {
		t.Fatalf("expected invalid code, got %q", extErr.Code)
	}
}

// 2. Cancelling the leader request must not cancel the detached background
// single-flight execution that coalesced waiters rely on.
func TestSaveStoreLeaderCancelDoesNotCancelBackground(t *testing.T) {
	store, err := openSaveStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	fnReturned := make(chan struct{})
	waitHit := make(chan struct{}, 1)
	store.onWait = func(id string) {
		if id == "leader-cancel" {
			select {
			case waitHit <- struct{}{}:
			default:
			}
		}
	}
	var calls atomic.Int32
	var fnCtx context.Context

	fn := func(c context.Context) (raindrop, error) {
		calls.Add(1)
		defer close(fnReturned)
		fnCtx = c
		close(entered)
		select {
		case <-release:
			return raindrop{ID: 501, Link: "https://example.com/x"}, nil
		case <-c.Done():
			return raindrop{}, c.Err()
		}
	}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	leaderDone := make(chan struct{})
	go func() {
		_, e := store.commit(leaderCtx, "leader-cancel", "k", fn)
		leaderErr <- e
		close(leaderDone)
	}()
	<-entered

	// A second caller coalesces onto the same in-flight write.
	waiterDone := make(chan struct {
		item raindrop
		err  error
	}, 1)
	go func() {
		item, e := store.commit(context.Background(), "leader-cancel", "k", fn)
		waiterDone <- struct {
			item raindrop
			err  error
		}{item, e}
	}()
	<-waitHit

	cancelLeader()
	<-leaderDone
	if !errors.Is(<-leaderErr, context.Canceled) {
		t.Fatalf("leader error should be context.Canceled, got %v", leaderErr)
	}
	if fnCtx != nil && fnCtx.Err() != nil {
		t.Fatalf("background write context was cancelled by leader: %v", fnCtx.Err())
	}

	close(release)
	<-fnReturned
	waiter := <-waiterDone
	if waiter.err != nil || waiter.item.ID != 501 {
		t.Fatalf("coalesced waiter did not receive the shared success: %+v err=%v", waiter.item, waiter.err)
	}
	if calls.Load() != 1 {
		t.Fatalf("external write ran %d times, want 1", calls.Load())
	}
}

// 3a. The list page collection-truncation notice belongs in section.Footer,
// never in section.Items, so it cannot consume the component budget.
func TestListCollectionTruncationUsesFooter(t *testing.T) {
	srv := auditCollectionsServer(t, 120, 0)
	defer srv.Close()
	a := &app{api: newAPIClient(srv.URL, syntheticToken), receipts: newSaveStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("collection truncation must be disclosed in the footer")
	}
	if !strings.Contains(v.Sections[0].Footer, "18") {
		t.Fatalf("footer %q should disclose the 18 listed collections", v.Sections[0].Footer)
	}
	for _, item := range v.Sections[0].Items {
		if item.Type == wire.ComponentText && strings.Contains(item.Text, "collections are listed") {
			t.Fatal("collection truncation must not be appended as a section item")
		}
	}
}

// 3b. When every fetched bookmark is filtered out but the API reports more,
// show a truncation notice without inventing a row count.
func TestFilteredEmptyListShowsCountlessNotice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/v1/collections", "/rest/v1/collections/childrens":
			fmt.Fprint(w, `{"result":true,"items":[]}`)
		case "/rest/v1/raindrops/0":
			items := make([]raindrop, 50)
			for i := range items {
				items[i] = raindrop{ID: 0, Link: "https://example.com/invalid"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true, "items": items, "count": 500})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := &app{api: newAPIClient(srv.URL, syntheticToken), receipts: newSaveStore("")}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}},
			pageState{Mode: "list", Pages: searchPagesMost - 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		if v.Sections[0].Footer != textsFor(locale).listFiltered {
			t.Fatalf("%s footer %q, want %q", locale, v.Sections[0].Footer, textsFor(locale).listFiltered)
		}
		if strings.ContainsAny(v.Sections[0].Footer, "0123456789") {
			t.Fatalf("%s countless notice must not fabricate a number: %q", locale, v.Sections[0].Footer)
		}
	}
}

// Collection and bookmark truncation share one footer and stay within the
// footer length cap even when both apply at the hard page limit.
func TestFooterMergesCollectionAndBookmarkTruncation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/v1/collections":
			items := make([]collection, 120)
			for i := range items {
				items[i] = collection{ID: int64(1000 + i), Title: fmt.Sprintf("Col %03d", i)}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true, "items": items})
		case "/rest/v1/collections/childrens":
			fmt.Fprint(w, `{"result":true,"items":[]}`)
		case "/rest/v1/raindrops/0":
			page := 0
			if p := r.URL.Query().Get("page"); p != "" {
				fmt.Sscanf(p, "%d", &page)
			}
			items := make([]raindrop, 50)
			for i := range items {
				items[i] = raindrop{ID: int64(page*50 + i + 1), Title: "x", Link: "https://example.com/x"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true, "items": items, "count": 1000})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := &app{api: newAPIClient(srv.URL, syntheticToken), receipts: newSaveStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "list", Pages: searchPagesMost - 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	footer := v.Sections[0].Footer
	if !strings.Contains(footer, "18 collections") || !strings.Contains(footer, "200 bookmarks") {
		t.Fatalf("footer should merge both notices, got %q", footer)
	}
	if len([]rune(footer)) > 1800 {
		t.Fatalf("footer too long: %d runes", len([]rune(footer)))
	}
}

// 3c. Strict JSON and identifiers must reject invalid UTF-8 bytes.
func TestStrictJSONAndIDsRejectInvalidUTF8(t *testing.T) {
	var out map[string]any
	if err := decodeStrictJSONObject([]byte("{\"a\":\"\xff\"}"), &out, strictJSONOptions{}); err == nil {
		t.Fatal("decoder accepted invalid UTF-8 bytes")
	}
	if validRequestID(string([]byte{0xff})) {
		t.Fatal("validRequestID accepted invalid UTF-8")
	}
	if validDraftID(string([]byte{0xff, 0xfe})) {
		t.Fatal("validDraftID accepted invalid UTF-8")
	}
}

// saveOnce validates the request id at its entry and never touches the API.
func TestSaveOnceRejectsInvalidRequestID(t *testing.T) {
	f := newFakeRaindrop(t)
	a := f.app()
	_, err := a.saveOnce(t.Context(), string([]byte{0xff}), json.RawMessage(`{"url":"https://example.com/x"}`))
	if err == nil {
		t.Fatal("saveOnce accepted an invalid UTF-8 request id")
	}
	f.mu.Lock()
	posts := len(f.posts)
	f.mu.Unlock()
	if posts != 0 {
		t.Fatalf("invalid request id triggered %d external writes", posts)
	}
}
