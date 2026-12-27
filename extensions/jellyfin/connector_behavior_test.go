package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// These tests pin the audit findings against the unmodified main branch. They
// exercise only the behavior the extension already exposes, so each one fails
// deterministically before the fix and stays green afterwards.

func waitCh(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s timed out", what)
	}
}

// Independent request ids must run concurrently: the store mutex must not be
// held across the remote write.
func TestRedIndependentIDsRunConcurrently(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	leaderDone := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() {
		once.Do(func() { close(release) })
		<-leaderDone
	})
	go func() {
		defer close(leaderDone)
		_, _ = s.commit("id-a", "key-a", func() (string, error) {
			close(started)
			<-release
			return "a", nil
		})
	}()
	waitCh(t, started, "leader start")

	done := make(chan string, 1)
	go func() {
		text, err := s.commit("id-b", "key-b", func() (string, error) {
			return "b", nil
		})
		if err != nil {
			done <- "ERR:" + err.Error()
			return
		}
		done <- text
	}()
	select {
	case got := <-done:
		if got != "b" {
			t.Fatalf("independent id result=%q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("independent request id was blocked by the in-flight write")
	}
	once.Do(func() { close(release) })
}

// A request whose context is already canceled must not leave a pending receipt
// that blocks every later retry.
func TestRedCanceledBeforeWriteLeavesNoPending(t *testing.T) {
	f := newFakeJellyfin(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store
	args := []byte(`{"item_id":"` + itemID + `","favorite":true}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = a.doAction(ctx, "canceled-1", "jellyfin_set_favorite", args)
	if err == nil {
		t.Fatal("canceled action returned nil error")
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.entries["canceled-1"]; ok {
		t.Fatal("a pre-canceled request persisted a pending receipt")
	}
	if len(f.favorites) != 0 {
		t.Fatalf("canceled request reached the server: %d calls", len(f.favorites))
	}
}

// A read endpoint answering 200 null or 204 must fail closed rather than
// silently returning an empty page.
func TestRedReadNullAndNoContentFailClosed(t *testing.T) {
	for _, body := range []string{"null", ""} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if body == "" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_, _ = w.Write([]byte(body))
		}))
		c := newClient(srv.URL, testToken)
		_, err := c.items(context.Background(), userID, "resume", "", 0)
		srv.Close()
		if err == nil {
			t.Fatalf("body %q was accepted as a valid list", body)
		}
	}
}

// Clearing the instance URL and token must tear down the configured client.
func TestRedEmptyInitClearsCredentials(t *testing.T) {
	f := newFakeJellyfin(t)
	dir := t.TempDir()
	a := newApp()
	initParams := func(url, token string) *ext.Init {
		cfg, _ := json.Marshal(map[string]string{"instance_url": url})
		return &ext.Init{InitializeParams: wire.InitializeParams{
			Config:    cfg,
			Secrets:   map[string]string{"api_token": token},
			Extension: &wire.ExtensionInfo{DataDir: dir},
		}}
	}
	if _, err := a.init(context.Background(), initParams(f.srv.URL, testToken), nil); err != nil {
		t.Fatal(err)
	}
	if a.status()["state"] != "ok" {
		t.Fatalf("configured status=%v", a.status())
	}
	if _, err := a.init(context.Background(), initParams("", ""), nil); err != nil {
		t.Fatal(err)
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("after clearing credentials state=%v, want not_configured", got)
	}
}

// UI favorite drafts must be validated before they become request ids.
func TestRedUIFavoriteRejectsBadDraftID(t *testing.T) {
	for _, draft := range []string{"has space", "bad\u202eid", strings.Repeat("d", 117)} {
		f := newFakeJellyfin(t)
		a := f.app()
		st := pageState{Mode: "detail", ItemID: itemID, DraftID: draft}
		r := &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "favorite",
			Values: map[string]string{"favorite": "true"}, State: ext.EncodeState(st),
		}}
		if _, err := a.action(context.Background(), r); err == nil {
			t.Fatalf("draft %q accepted", draft)
		}
		if len(f.favorites) != 0 {
			t.Fatalf("draft %q reached the server", draft)
		}
	}
}

// Each tool accepts only its own argument keys; a key from another tool must
// be rejected rather than silently ignored.
func TestRedToolArgumentSchemasAreIndependent(t *testing.T) {
	f := newFakeJellyfin(t)
	a := f.app()
	if _, err := a.callTool(context.Background(), "jellyfin_items",
		json.RawMessage(`{"view":"resume","item_id":"`+itemID+`"}`)); err == nil {
		t.Fatal("jellyfin_items accepted item_id")
	}
	if _, err := a.callTool(context.Background(), "jellyfin_item",
		json.RawMessage(`{"item_id":"`+itemID+`","view":"resume"}`)); err == nil {
		t.Fatal("jellyfin_item accepted view")
	}
}

// JSON keys must match struct tags exactly; case folds and duplicate keys are
// ambiguous.
func TestRedStrictKeyMatching(t *testing.T) {
	args := []byte(`{"item_id":"` + itemID + `","favorite":true}`)
	for _, raw := range []string{
		`{"ITEM_ID":"` + itemID + `","FAVORITE":true}`,
		`{"item_id":"` + itemID + `","item_id":"` + itemID + `","favorite":true}`,
	} {
		if _, err := describeAction("jellyfin_set_favorite", json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted non-exact JSON: %s", raw)
		}
	}
	_ = args
}

// Errors recorded in status must never carry the configured token.
func TestRedStatusRedactsToken(t *testing.T) {
	a := &app{client: newClient("http://127.0.0.1:1", testToken), receipts: newWriteStore("")}
	a.record(a.client, errors.New("transport failure token="+testToken+" at https://host/"))
	got := a.status()["error"]
	if got == nil || strings.Contains(got.(string), testToken) {
		t.Fatalf("status leaked token: %v", got)
	}
}

// A list capped by the view limit must say so in section.Footer, not silently
// truncate.
func TestRedTruncatedListHasFooter(t *testing.T) {
	f := newMoreJellyfin(t, 300)
	a := f.app()
	v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{StartIndex: 270})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != 250 {
		t.Fatalf("items=%d", len(v.Sections[0].Items))
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("truncated list has no footer notice")
	}
	if v.Sections[0].More != nil {
		t.Fatal("truncated list still offers more")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

// A server that keeps returning the same page must not make the client offer
// another page forever.
func TestRedDuplicateCursorStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/Users/Me" {
			_ = json.NewEncoder(w).Encode(user{ID: userID})
			return
		}
		// Always the same 30 ids regardless of startIndex.
		items := make([]mediaItem, 30)
		for i := range items {
			items[i] = mediaItem{ID: moreMediaID(i + 1), Name: "x", Type: "Movie"}
		}
		_ = json.NewEncoder(w).Encode(itemPage{Items: items, TotalRecordCount: 100000, StartIndex: 0})
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	items, _, _, more, err := a.collectItems(context.Background(), a.client, userID, "resume", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) == 0 {
		t.Fatal("no items collected")
	}
	if more {
		t.Fatal("duplicate cursor page still reports more")
	}
}

// readState must bound the start index so a crafted state cannot drive a long
// fetch loop.
func TestRedStateBoundsStartIndex(t *testing.T) {
	st := pageState{View: "resume", StartIndex: 1_000_001}
	r := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(st)}}
	if _, err := readState(r); err == nil {
		t.Fatal("readState accepted start index above the hard cap")
	}
}

// Initialization must validate the token before installing it.
func TestRedInvalidTokenRejectedAtInit(t *testing.T) {
	f := newFakeJellyfin(t)
	dir := t.TempDir()
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(`{"instance_url":"` + f.srv.URL + `"}`),
		Secrets:   map[string]string{"api_token": "bad\u202etoken"},
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
	if _, err := a.init(context.Background(), in, nil); err == nil {
		t.Fatal("init accepted a bidirectional control character in the token")
	}
}

// Concurrent init swaps and reads must not race.
func TestRedConcurrentInitAndReads(t *testing.T) {
	f := newFakeJellyfin(t)
	dir := t.TempDir()
	a := newApp()
	cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config: cfg, Secrets: map[string]string{"api_token": testToken},
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_, _ = a.init(ctx, in, nil)
				_ = a.status()
			}
		}()
	}
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
			for range 20 {
				_, _ = a.page(ctx, r, pageState{})
			}
		}()
	}
	wg.Wait()
}
