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
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type cursorRequestRecorder struct {
	cursors []int
}

func cursorServer(t *testing.T, pages map[int]string, recorder *cursorRequestRecorder) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/search" {
			fmt.Fprint(w, `{"response":[]}`)
			return
		}
		cursor := 0
		if c := r.URL.Query().Get("cursor"); c != "" {
			fmt.Sscanf(c, "%d", &cursor)
		}
		recorder.cursors = append(recorder.cursors, cursor)
		body, ok := pages[cursor]
		if !ok {
			body = `{"data":{"links":[],"nextCursor":null}}`
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRedNextCursorZeroStopsPagination(t *testing.T) {
	rec := &cursorRequestRecorder{}
	body := `{"data":{"links":[{"id":1,"name":"a","url":"https://example.com/1"}],"nextCursor":0}}`
	srv := cursorServer(t, map[int]string{0: body}, rec)
	c := newClient(srv.URL, testKey)

	res, err := c.search(context.Background(), "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.hasMore {
		t.Fatal("nextCursor 0 must not mean more pages")
	}
	rec.cursors = nil
	items, serverMore, err := collectSearch(context.Background(), c, "", 0, maxSearchPages)
	if err != nil {
		t.Fatal(err)
	}
	if serverMore {
		t.Fatal("collectSearch reported more pages for nextCursor 0")
	}
	if len(items) != 1 {
		t.Fatalf("items=%d want 1", len(items))
	}
	if len(rec.cursors) != 1 || rec.cursors[0] != 0 {
		t.Fatalf("search calls=%v want exactly one cursor-0 call", rec.cursors)
	}
}

func TestRedNegativeCursorStopsPagination(t *testing.T) {
	rec := &cursorRequestRecorder{}
	body := `{"data":{"links":[{"id":1}],"nextCursor":-5}}`
	srv := cursorServer(t, map[int]string{0: body}, rec)
	c := newClient(srv.URL, testKey)
	res, err := c.search(context.Background(), "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.hasMore {
		t.Fatal("negative nextCursor must not mean more pages")
	}
}

func TestRedDuplicateCursorStopsWithoutFalseTruncation(t *testing.T) {
	rec := &cursorRequestRecorder{}
	first := `{"data":{"links":[{"id":1},{"id":2}],"nextCursor":50}}`
	second := `{"data":{"links":[{"id":3},{"id":4}],"nextCursor":50}}`
	srv := cursorServer(t, map[int]string{0: first, 50: second}, rec)
	c := newClient(srv.URL, testKey)

	items, serverMore, err := collectSearch(context.Background(), c, "", 0, maxSearchPages)
	if err != nil {
		t.Fatal(err)
	}
	if serverMore {
		t.Fatal("repeated nextCursor must stop pagination instead of reporting more")
	}
	if len(items) != 4 {
		t.Fatalf("items=%d want 4 from two distinct pages", len(items))
	}
	if len(rec.cursors) != 2 {
		t.Fatalf("calls=%v want 2 (0 then 50), no loop", rec.cursors)
	}

	a := &app{client: c, receipts: newWriteStore("")}
	v, err := a.page(context.Background(), uiRequest("en", 6), pageState{Mode: "list", Pages: 1})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatal("Load more must be hidden when the cursor repeats")
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("footer must not claim truncation on a repeated cursor: %q", v.Sections[0].Footer)
	}
}

func TestRedReadRejectsJSONNullBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/collections" {
			fmt.Fprint(w, "null")
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	if _, err := newClient(srv.URL, testKey).collections(context.Background()); err == nil {
		t.Fatal("200 + null body must fail closed for a read")
	}
}

func TestRedInitConfigErrorClearsOldClient(t *testing.T) {
	dir := t.TempDir()
	srv := normalizedLinkwardenServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"response":[]}`)
	})
	a := newApp()
	if _, err := a.init(context.Background(), testInitParams(t, fmt.Sprintf(`{"instance_url":%q}`, srv.URL), dir), nil); err != nil {
		t.Fatal(err)
	}
	bad := &ext.Init{}
	bad.InitializeParams.Config = []byte(`{not-json`)
	bad.Extension = &wire.ExtensionInfo{DataDir: dir}
	if _, err := a.init(context.Background(), bad, nil); err == nil {
		t.Fatal("malformed config accepted")
	}
	if a.status()["state"] != "not_configured" {
		t.Fatalf("old credential survived a config parse error: %v", a.status())
	}
}

func TestRedInvalidAPITokenClearsOldClient(t *testing.T) {
	dir := t.TempDir()
	srv := normalizedLinkwardenServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"response":[]}`)
	})
	for _, token := range []string{"has space", "has\tTab", "bidi‮", "bad\xffutf8"} {
		a := newApp()
		if _, err := a.init(context.Background(), testInitParams(t, fmt.Sprintf(`{"instance_url":%q}`, srv.URL), dir), nil); err != nil {
			t.Fatal(err)
		}
		bad := &ext.Init{}
		bad.InitializeParams.Config = []byte(fmt.Sprintf(`{"instance_url":%q}`, srv.URL))
		bad.Secrets = map[string]string{"api_key": token}
		bad.Extension = &wire.ExtensionInfo{DataDir: dir}
		if _, err := a.init(context.Background(), bad, nil); err == nil {
			t.Fatalf("invalid token %q accepted", token)
		}
		if a.status()["state"] != "not_configured" {
			t.Fatalf("token %q did not clear old client: %v", token, a.status())
		}
	}
}

func TestStatusErrorIsRedacted(t *testing.T) {
	a := newApp()
	a.client = newClient("https://linkwarden.example.com", "secret-token")
	a.lastErr = errors.New(`Get "https://x/": proxyconnect http://proxyuser:proxypass@proxy.example:8080`)
	out := a.status()
	msg, _ := out["error"].(string)
	if strings.Contains(msg, "proxypass") || strings.Contains(msg, "proxyuser") {
		t.Fatalf("status leaked proxy credentials: %q", msg)
	}
}

func TestNilCollaboratorsDoNotPanic(t *testing.T) {
	a := &app{}
	v, err := a.page(context.Background(), uiRequest("en", 6), pageState{Mode: "list"})
	if err != nil {
		t.Fatalf("page on zero app returned error: %v", err)
	}
	if v == nil || len(v.Sections) == 0 {
		t.Fatal("expected a missing-config view")
	}
	store, _ := openWriteStore(t.TempDir())
	a2 := &app{receipts: store}
	if _, err := a2.doAction(context.Background(), "id-1", "linkwarden_archive", []byte(`{"id":1}`)); err == nil {
		t.Fatal("doAction with nil client must fail closed")
	}
}

func TestLongURLKeyIsDigestAndReloads(t *testing.T) {
	f := newFakeLinkwarden(t)
	a := f.app()
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store

	prefix := "https://example.com/path?"
	longURL := prefix + strings.Repeat("a", 8192-len(prefix))
	if len(longURL) > 8192 {
		t.Fatalf("test url len=%d", len(longURL))
	}
	args, _ := json.Marshal(map[string]string{"url": longURL})
	if _, err := a.doAction(context.Background(), "long-1", "linkwarden_save", args); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(store.path)
	if info.Size() > 64<<10 {
		t.Fatalf("receipt file %d bytes unexpectedly large", info.Size())
	}
	var entries map[string]writeReceipt
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	got := entries["long-1"]
	if !strings.HasPrefix(got.Key, "sha256:") || len(got.Key) != 7+64 {
		t.Fatalf("key=%q want sha256 digest", got.Key)
	}

	// Replay after a fresh open: no second POST.
	before := len(f.posts)
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = reloaded
	if _, err := a.doAction(context.Background(), "long-1", "linkwarden_save", args); err != nil {
		t.Fatal(err)
	}
	if len(f.posts) != before {
		t.Fatalf("replay performed another POST (%d -> %d)", before, len(f.posts))
	}
}

func TestLegacyPlaintextKeyStillMatches(t *testing.T) {
	f := newFakeLinkwarden(t)
	dir := t.TempDir()
	u := "https://example.com/legacy"
	keyBytes, _ := json.Marshal(map[string]any{"action": "linkwarden_save", "url": u})
	legacy := map[string]writeReceipt{
		"legacy-1": {Key: string(keyBytes), Status: receiptStatusDone, Text: "legacy-text"},
	}
	raw, _ := json.Marshal(legacy)
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store
	before := len(f.posts)
	text, err := a.doAction(context.Background(), "legacy-1", "linkwarden_save", []byte(fmt.Sprintf(`{"url":%q}`, u)))
	if err != nil {
		t.Fatalf("legacy plaintext key did not match: %v", err)
	}
	if text["text"] != "legacy-text" {
		t.Fatalf("text=%v want legacy-text", text)
	}
	if len(f.posts) != before {
		t.Fatal("legacy replay ran the write")
	}

	// Legacy pending plaintext stays blocked for the same parameters.
	pending := map[string]writeReceipt{
		"legacy-p": {Key: string(keyBytes), Status: receiptStatusPending},
	}
	rawP, _ := json.Marshal(pending)
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), rawP, 0o600); err != nil {
		t.Fatal(err)
	}
	pStore, _ := openWriteStore(dir)
	a.receipts = pStore
	if _, err := a.doAction(context.Background(), "legacy-p", "linkwarden_save", []byte(fmt.Sprintf(`{"url":%q}`, u))); err == nil ||
		!strings.Contains(err.Error(), "unknown outcome") {
		t.Fatalf("legacy pending should remain blocked, got %v", err)
	}
}
