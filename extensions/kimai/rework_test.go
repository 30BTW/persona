package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func initRawParams(t *testing.T, rawConfig string, secrets map[string]string, dir string) *ext.Init {
	t.Helper()
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:    []byte(rawConfig),
			Secrets:   secrets,
			Extension: &wire.ExtensionInfo{DataDir: dir},
		},
	}
}

func TestInitHalfConfigurationsClearAndError(t *testing.T) {
	cases := []struct {
		name    string
		config  string
		secrets map[string]string
	}{
		{"token without url", `{"instance_url":""}`, map[string]string{"api_token": "tok"}},
		{"url without token", `{"instance_url":"http://127.0.0.1:1"}`, map[string]string{}},
		{"malformed config", `{not-json`, map[string]string{"api_token": "tok"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp()
			if _, err := a.init(context.Background(), initParams(t, t.TempDir(), "http://127.0.0.1:1", "old-token"), nil); err != nil {
				t.Fatal(err)
			}
			_, err := a.init(context.Background(), initRawParams(t, tc.config, tc.secrets, t.TempDir()), nil)
			if err == nil {
				t.Fatal("half or malformed configuration was accepted")
			}
			if st := a.status(); st["state"] != "not_configured" {
				t.Fatalf("old client remained active: %v", st)
			}
		})
	}

	// Both empty stays a clean disabled state (no error).
	a := newApp()
	if _, err := a.init(context.Background(), initRawParams(t, `{"instance_url":""}`, map[string]string{}, t.TempDir()), nil); err != nil {
		t.Fatalf("disabled configuration must not error: %v", err)
	}
	if st := a.status(); st["state"] != "not_configured" {
		t.Fatalf("want not_configured, got %v", st)
	}
}

func activeServer(t *testing.T, n int, idZero bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out := make([]timesheet, 0, n)
		for i := 0; i < n; i++ {
			it := sampleTimesheet()
			if idZero {
				it.ID = 0
			} else {
				it.ID = int64(i + 1)
			}
			out = append(out, it)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
}

func TestActiveTruncationFooter(t *testing.T) {
	srv := activeServer(t, maxActiveRecords+10, false)
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{View: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("active list over the cap has no truncation footer")
	}
	if !strings.Contains(v.Sections[0].Footer, "80") {
		t.Fatalf("footer=%q should name the visible count", v.Sections[0].Footer)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.State == "" || !strings.Contains(v.State, `"m":"active"`) {
		t.Fatalf("active state missing mode: %s", v.State)
	}
}

func TestActiveEmptyTruncatedFooterIsCountLess(t *testing.T) {
	srv := activeServer(t, maxActiveRecords+10, true)
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}
		v, err := a.page(t.Context(), r, pageState{View: "active"})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if v.Sections[0].Footer != textsFor(locale).listTruncatedEmpty {
			t.Fatalf("%s footer=%q want count-less %q", locale, v.Sections[0].Footer, textsFor(locale).listTruncatedEmpty)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
	}
}

type pageServer struct {
	mu    sync.Mutex
	paths []string
	full  func(page int) []timesheet
}

func (s *pageServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.RequestURI())
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.full(page))
	})
}

func TestHistoryRepeatedPageStopsEarlyAndHidesMoreWhenEmpty(t *testing.T) {
	// The same 30 ids on every page: paging must stop after the repeat.
	srv := &pageServer{full: func(int) []timesheet {
		out := make([]timesheet, 30)
		for i := range out {
			it := sampleTimesheet()
			it.ID = int64(i + 1)
			out[i] = it
		}
		return out
	}}
	ts := httptest.NewServer(srv.handler())
	t.Cleanup(ts.Close)
	a := &app{client: newClient(ts.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{View: "timesheets", Page: 3})
	if err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	joined := strings.Join(srv.paths, "\n")
	srv.mu.Unlock()
	if strings.Contains(joined, "page=3") {
		t.Fatalf("fetched past the repeated page: %s", joined)
	}
	if v.Sections[0].More == nil {
		t.Fatal("a non-empty repeated-but-stopped list keeps More for the next page")
	}

	// Every entry invalid: shown == 0 must hide More even if the server sends full pages.
	zeroSrv := &pageServer{full: func(int) []timesheet {
		out := make([]timesheet, 30)
		for i := range out {
			it := sampleTimesheet()
			it.ID = 0
			out[i] = it
		}
		return out
	}}
	zts := httptest.NewServer(zeroSrv.handler())
	t.Cleanup(zts.Close)
	za := &app{client: newClient(zts.URL, testToken), receipts: newWriteStore("")}
	zv, err := za.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{View: "timesheets", Page: 2})
	if err != nil {
		t.Fatal(err)
	}
	if zv.Sections[0].More != nil {
		t.Fatal("More offered when no rows are shown")
	}
}

func TestHistoryMoreHiddenAtHardPageCeiling(t *testing.T) {
	srv := &pageServer{full: func(page int) []timesheet {
		out := make([]timesheet, 30)
		for i := range out {
			it := sampleTimesheet()
			it.ID = int64((page-1)*30 + i + 1)
			out[i] = it
		}
		return out
	}}
	ts := httptest.NewServer(srv.handler())
	t.Cleanup(ts.Close)
	a := &app{client: newClient(ts.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{View: "timesheets", Page: maxStatePage})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More offered at the hard page ceiling")
	}
}

type timeServer struct {
	mu      sync.Mutex
	meCalls atomic.Int32
	posts   atomic.Int32
	meFail  atomic.Bool
}

func (s *timeServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/users/me":
			s.meCalls.Add(1)
			if s.meFail.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"busy"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"timezone": "Asia/Shanghai"})
		case "/api/timesheets":
			s.posts.Add(1)
			item := sampleTimesheet()
			item.ID = 43
			_ = json.NewEncoder(w).Encode(item)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func TestLocalTimesFailureReleasesRequestIDAndReplaySkipsRead(t *testing.T) {
	srv := &timeServer{}
	srv.meFail.Store(true)
	ts := httptest.NewServer(srv.handler())
	t.Cleanup(ts.Close)
	store := newWriteStore("")
	a := &app{client: newClient(ts.URL, testToken), receipts: store}
	args := []byte(`{"project_id":7,"activity_id":3,"begin":"2026-11-10T10:00:00Z"}`)

	_, err := a.doAction(context.Background(), "prewrite-1", "kimai_create_timesheet", args)
	if err == nil || errors.Is(err, errOutcomeUnknown) {
		t.Fatalf("pre-write read failure must be retryable, got %v", err)
	}
	store.mu.Lock()
	_, present := store.entries["prewrite-1"]
	store.mu.Unlock()
	if present {
		t.Fatal("pre-write failure left a pending receipt that locks the request id")
	}
	if srv.posts.Load() != 0 {
		t.Fatalf("POST sent after failed timezone read: %d", srv.posts.Load())
	}

	srv.meFail.Store(false)
	if _, err := a.doAction(context.Background(), "prewrite-1", "kimai_create_timesheet", args); err != nil {
		t.Fatalf("retry after recovery failed: %v", err)
	}
	if srv.posts.Load() != 1 {
		t.Fatalf("posts=%d want 1", srv.posts.Load())
	}
	meAfterCreate := srv.meCalls.Load()
	if meAfterCreate != 2 {
		t.Fatalf("users/me calls=%d want 2 (one failed attempt, one success)", meAfterCreate)
	}

	// Done replay must not issue another timezone read or write.
	if _, err := a.doAction(context.Background(), "prewrite-1", "kimai_create_timesheet", args); err != nil {
		t.Fatal(err)
	}
	if srv.meCalls.Load() != meAfterCreate {
		t.Fatalf("replay issued another users/me call: %d", srv.meCalls.Load())
	}
	if srv.posts.Load() != 1 {
		t.Fatalf("replay repeated POST: %d", srv.posts.Load())
	}
}

func TestRunErrorChainsAndSingleUnknownWrap(t *testing.T) {
	store := newWriteStore("")

	// Panic: exactly one errOutcomeUnknown in the message.
	_, _, err := store.commitCtx(context.Background(), "panic-1", "k", func(context.Context) (string, error) {
		panic("boom")
	})
	if !errors.Is(err, errOutcomeUnknown) {
		t.Fatalf("panic err=%v not outcome unknown", err)
	}
	if strings.Count(err.Error(), errOutcomeUnknown.Error()) != 1 {
		t.Fatalf("panic wrapped the sentinel twice: %q", err.Error())
	}

	// Ordinary error keeps both the sentinel and the underlying chain.
	synthetic := errors.New("synthetic downstream")
	_, _, err = store.commitCtx(context.Background(), "chain-1", "k", func(context.Context) (string, error) {
		return "", synthetic
	})
	if !errors.Is(err, errOutcomeUnknown) || !errors.Is(err, synthetic) {
		t.Fatalf("error chain lost: %v", err)
	}

	// Pre-write error is not wrapped as unknown outcome.
	_, _, err = store.commitCtx(context.Background(), "pre-1", "k", func(context.Context) (string, error) {
		return "", asPreWriteErr(errors.New("read failed"))
	})
	if errors.Is(err, errOutcomeUnknown) {
		t.Fatalf("pre-write error incorrectly marked unknown outcome: %v", err)
	}
}

func TestOpenWriteStoreRejectsOversizedFileAtStat(t *testing.T) {
	dir := t.TempDir()
	big := make([]byte, maxReceiptBytes+1)
	for i := range big {
		big[i] = ' '
	}
	if err := os.WriteFile(dir+"/write-receipts.json", big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("accepted receipt file larger than the limit")
	}
}

func TestRedactHeaderValueKeepsSchemeAndRemovesSecret(t *testing.T) {
	got := redactSecrets(`proxy error: Authorization: Bearer other-secret-value; Proxy-Authorization: Basic dXNlcjpwYXNz`, "")
	for _, leak := range []string{"other-secret-value", "dXNlcjpwYXNz"} {
		if strings.Contains(got, leak) {
			t.Fatalf("header secret leaked: %s in %q", leak, got)
		}
	}
	if !strings.Contains(got, "Bearer [REDACTED]") {
		t.Fatalf("scheme not preserved: %q", got)
	}
}

type trackingBody struct {
	reader io.Reader
	closed *atomic.Bool
}

func (b *trackingBody) Read(p []byte) (int, error) { return b.reader.Read(p) }
func (b *trackingBody) Close() error               { b.closed.Store(true); return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDoClosesResponseBodyWhenDoReturnsBothResponseAndError(t *testing.T) {
	closed := &atomic.Bool{}
	c := newClient("http://127.0.0.1:1", testToken)
	c.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     make(http.Header),
			Body:       &trackingBody{reader: strings.NewReader("redirect"), closed: closed},
			Request:    req,
		}, nil
	})
	// A failing redirect check makes Client.Do return the response together
	// with the error; the connector must close that body itself.
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("redirect blocked")
	}
	if err := c.do(context.Background(), http.MethodGet, "/x", nil, nil, nil, false); err == nil {
		t.Fatal("expected the redirect error to surface")
	}
	if !closed.Load() {
		t.Fatal("response body was not closed when Do returned response plus error")
	}
}

func TestCreateTimesheetAcceptsEmptyAcknowledgementButRejectsNegativeID(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantID  int64
		wantErr bool
	}{
		{"empty 201", http.StatusCreated, "", 0, false},
		{"204", http.StatusNoContent, "", 0, false},
		{"null body", http.StatusCreated, "null", 0, false},
		{"negative id", http.StatusOK, `{"id":-5}`, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			c := newClient(srv.URL, testToken)
			item, err := c.createTimesheet(context.Background(), 7, 3, "2026-11-10T10:00:00", "", "d")
			if tc.wantErr {
				if err == nil {
					t.Fatal("negative id was accepted")
				}
				return
			}
			if err != nil {
				t.Fatalf("empty acknowledgement rejected: %v", err)
			}
			if item.ID != tc.wantID {
				t.Fatalf("id=%d want %d", item.ID, tc.wantID)
			}
		})
	}
}
