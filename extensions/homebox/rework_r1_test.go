package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func mustOpenStore(t *testing.T) *writeStore {
	t.Helper()
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func reworkInit(t *testing.T, url, token string, dir string) *ext.Init {
	t.Helper()
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &wire.ExtensionInfo{DataDir: dir},
		Config:    json.RawMessage(`{"instance_url":"` + url + `"}`),
		Secrets:   map[string]string{"api_token": token},
	}}
}

func TestR1HalfConfiguredTokenMissingIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	a := newApp()
	if _, err := a.init(context.Background(), reworkInit(t, srv.URL, testToken, t.TempDir()), nil); err != nil {
		t.Fatalf("valid init: %v", err)
	}
	if got := a.status()["state"]; got != "ok" {
		t.Fatalf("state=%v, want ok", got)
	}

	// URL present but token missing is half configuration: clear old creds and error.
	_, err := a.init(context.Background(), reworkInit(t, srv.URL, "", t.TempDir()), nil)
	if err == nil {
		t.Fatal("init accepted an instance URL without an API token")
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("state=%v after half config, want not_configured", got)
	}

	// Invalid URL with a token must also fail and clear old credentials.
	_, err = a.init(context.Background(), reworkInit(t, "not-a-url", testToken, t.TempDir()), nil)
	if err == nil {
		t.Fatal("init accepted an invalid instance URL")
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("state=%v after invalid url, want not_configured", got)
	}

	// Both empty is the explicit disabled path and returns no error.
	_, err = a.init(context.Background(), reworkInit(t, "", "", t.TempDir()), nil)
	if err != nil {
		t.Fatalf("empty config should disable cleanly: %v", err)
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("state=%v, want not_configured", got)
	}
}

func TestR3NilReceiptStoreFailsClosed(t *testing.T) {
	var creates atomic.Int32
	srv, _, release, _, _ := gatedWriteServer(t, http.StatusCreated, `{"id":"523e4567-e89b-42d3-a456-426614174000","name":"x"}`)
	close(release)
	a := &app{client: newClient(srv.URL, testToken), receipts: nil}
	_, err := a.doAction(context.Background(), "nil-store-id", "homebox_create_item", []byte(redCreateArgs))
	if !errors.Is(err, errStoreUnavailable) {
		t.Fatalf("err=%v, want errStoreUnavailable", err)
	}
	if creates.Load() != 0 {
		t.Fatalf("creates=%d, want 0 without a receipt store", creates.Load())
	}
}

func TestR3CanceledLeaderDoesNotReplayDoneReceipt(t *testing.T) {
	srv, _, release, _, _ := gatedWriteServer(t, http.StatusCreated, `{"id":"523e4567-e89b-42d3-a456-426614174000","name":"x"}`)
	close(release)
	a := &app{client: newClient(srv.URL, testToken), receipts: mustOpenStore(t)}
	if _, err := a.doAction(context.Background(), "cancel-replay-id", "homebox_create_item", []byte(redCreateArgs)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := a.doAction(ctx, "cancel-replay-id", "homebox_create_item", []byte(redCreateArgs))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled at entry", err)
	}
}

func TestR3CanceledContextAtEntryPrecedesValidation(t *testing.T) {
	a := &app{client: newClient("https://homebox.example", testToken), receipts: mustOpenStore(t)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Entry cancellation must win over request-id/argument validation.
	_, err := a.doAction(ctx, "bad request id", "homebox_create_item", []byte(redCreateArgs))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled at entry", err)
	}
}

func TestR4NonEmptyInvalidCreatedIDRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"../bad","name":"x"}`))
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	_, err := a.doAction(context.Background(), "bad-id", "homebox_create_item", []byte(redCreateArgs))
	if err == nil {
		t.Fatal("accepted a malformed non-empty created entity id")
	}

	// Truly empty write responses (204 / empty body / null) remain success.
	for _, body := range []struct {
		code int
		raw  string
	}{{http.StatusNoContent, ""}, {http.StatusCreated, ""}, {http.StatusCreated, "null"}} {
		calls := 0
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(body.code)
			_, _ = w.Write([]byte(body.raw))
		}))
		b := &app{client: newClient(s.URL, testToken), receipts: newWriteStore("")}
		if _, err := b.doAction(context.Background(), "empty-id-"+body.raw+"-"+string(rune('a'+calls)), "homebox_create_item", []byte(redCreateArgs)); err != nil {
			t.Fatalf("empty write response code=%d body=%q rejected: %v", body.code, body.raw, err)
		}
		s.Close()
	}
}

type closeTrackingBody struct{ closed atomic.Bool }

func (b *closeTrackingBody) Read(p []byte) (int, error) { return 0, io.EOF }
func (b *closeTrackingBody) Close() error               { b.closed.Store(true); return nil }

type redirectTransport struct{ body *closeTrackingBody }

func (t redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Location", "https://homebox.example/next")
	return &http.Response{StatusCode: http.StatusFound, Header: header, Body: t.body, Request: req}, nil
}

func TestR4ResponseBodyClosedWhenDoReturnsError(t *testing.T) {
	body := &closeTrackingBody{}
	c := newClient("https://homebox.example", testToken)
	c.http = &http.Client{
		Transport:     redirectTransport{body: body},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect blocked") },
	}
	_, err := c.do(context.Background(), http.MethodGet, "/v1/entities", nil, nil, &entityPage{})
	if err == nil {
		t.Fatal("expected redirect error")
	}
	if !body.closed.Load() {
		t.Fatal("response body was not closed when http.Do returned an error")
	}
}

func r5Server(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/entity-types":
			_, _ = w.Write([]byte(`[{"id":"` + typeID + `","name":"Item","isLocation":false}]`))
			return
		case "/api/v1/entities/tree":
			_, _ = w.Write([]byte(`[{"id":"` + locationID + `","name":"Study","type":"location"}]`))
			return
		}
		handler(w, r)
	}))
}

func TestR5EmptyPageEarlyStopHidesMore(t *testing.T) {
	srv := r5Server(t, func(w http.ResponseWriter, r *http.Request) {
		page := 1
		if r.URL.Query().Get("page") == "2" {
			page = 2
			_ = json.NewEncoder(w).Encode(entityPage{Items: []entity{}, Page: page, PageSize: 30, Total: 300})
			return
		}
		items := make([]entity, 30)
		for i := range items {
			items[i] = entity{ID: moreEntityID(i + 1), Name: "x", Quantity: 1}
		}
		_ = json.NewEncoder(w).Encode(entityPage{Items: items, Page: 1, PageSize: 30, Total: 300})
	})
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Page: 2})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More button rendered after an empty early-stop page")
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("truncation footer missing after an empty early-stop page with server-more")
	}
}

func TestR5OversizedSinglePageTruncationFooter(t *testing.T) {
	srv := r5Server(t, func(w http.ResponseWriter, r *http.Request) {
		items := make([]entity, maxViewRecords+1)
		for i := range items {
			items[i] = entity{ID: moreEntityID(i + 1), Name: "x", Quantity: 1}
		}
		// The server reports the large page size and total, so the client-side
		// overflow is the only reason rows are cut.
		_ = json.NewEncoder(w).Encode(entityPage{Items: items, Page: 1, PageSize: maxViewRecords + 1, Total: maxViewRecords + 1})
	})
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("truncated oversized page has no footer")
	}
	if len(v.Sections[0].Items) != maxViewRecords {
		t.Fatalf("items=%d, want %d", len(v.Sections[0].Items), maxViewRecords)
	}
}

// Raw rows past the display cap must count as truncation even when every row
// is filtered out before rendering: the empty component keeps the ordinary
// no-match title and the countless notice moves to the footer.
func TestR5OverflowButAllRowsFiltered(t *testing.T) {
	srv := r5Server(t, func(w http.ResponseWriter, r *http.Request) {
		items := make([]entity, maxViewRecords+1)
		for i := range items {
			items[i] = entity{ID: moreEntityID(i + 1), Name: "x", Quantity: 1, Archived: true}
		}
		_ = json.NewEncoder(w).Encode(entityPage{Items: items, Page: 1, PageSize: maxViewRecords + 1, Total: maxViewRecords + 1})
	})
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Sections[0].Items[0].Title; got != textsFor("en").noItems {
		t.Fatalf("empty title=%q, want %q", got, textsFor("en").noItems)
	}
	if got := v.Sections[0].Footer; got != textsFor("en").listTruncatedEmpty {
		t.Fatalf("footer=%q, want %q", got, textsFor("en").listTruncatedEmpty)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More button rendered when the single page already covered the total")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

// Exactly at the cap with the total covered is the normal last page: no
// truncation footer and no More button.
func TestR5ExactCapIsNotTruncated(t *testing.T) {
	srv := r5Server(t, func(w http.ResponseWriter, r *http.Request) {
		items := make([]entity, maxViewRecords)
		for i := range items {
			items[i] = entity{ID: moreEntityID(i + 1), Name: "x", Quantity: 1}
		}
		_ = json.NewEncoder(w).Encode(entityPage{Items: items, Page: 1, PageSize: maxViewRecords, Total: maxViewRecords})
	})
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("unexpected footer %q", v.Sections[0].Footer)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More button rendered on the last page")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func TestR2StatusAtomicAcrossInit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	a := newApp()
	dir := t.TempDir()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				_, _ = a.init(context.Background(), reworkInit(t, srv.URL, testToken, dir), nil)
				_ = a.status()
				_, _ = a.init(context.Background(), reworkInit(t, "", "", dir), nil)
				_ = a.status()
			}
		}()
	}
	wg.Wait()
}
