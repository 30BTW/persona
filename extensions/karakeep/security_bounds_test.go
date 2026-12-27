package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type countingHub struct {
	mu    sync.Mutex
	calls []string
}

func (h *countingHub) Invalidate(ui string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, ui)
	return nil
}

func (h *countingHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

func TestAppLifecycleNilGuardsLockSafetyAndReinit(t *testing.T) {
	t.Run("nil receivers and nil init fail closed without panic", func(t *testing.T) {
		var nilApp *app
		if _, err := nilApp.init(t.Context(), nil, nil); err == nil {
			t.Fatal("nil app init succeeded")
		}
		if _, err := newApp().init(t.Context(), nil, nil); err == nil {
			t.Fatal("init(nil) succeeded")
		}
		if st := nilApp.status()["state"]; st != "not_configured" {
			t.Fatalf("nil app status = %v, want not_configured", st)
		}
		if st := (&app{}).status()["state"]; st != "not_configured" {
			t.Fatalf("zero app status = %v, want not_configured", st)
		}
		if _, err := nilApp.connector(t.Context(), "status", nil); err == nil {
			t.Fatal("nil app connector succeeded")
		}
		if _, err := nilApp.callTool(t.Context(), "karakeep_lists", nil); err == nil {
			t.Fatal("nil app callTool succeeded")
		}
		if _, err := nilApp.doAction(t.Context(), "r1", "karakeep_save", []byte(`{"url":"https://example.com"}`)); err == nil {
			t.Fatal("nil app doAction succeeded")
		}
		if _, err := nilApp.render(t.Context(), &ext.UIRequest{}); err == nil {
			t.Fatal("nil app render succeeded")
		}
		if _, err := nilApp.action(t.Context(), &ext.UIRequest{}); err == nil {
			t.Fatal("nil app action succeeded")
		}
		if v, err := (&app{}).render(t.Context(), &ext.UIRequest{}); err != nil || v == nil {
			t.Fatalf("zero app render = (%+v, %v), want missingConfig view", v, err)
		}
		if _, err := readState(nil); err == nil {
			t.Fatal("readState(nil) succeeded")
		}
	})

	t.Run("typed nil hub does not panic on committed write", func(t *testing.T) {
		f := newFakeKarakeep(t)
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
			Secrets: map[string]string{"api_key": testKey},
		}}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("init: %v", err)
		}
		res, err := a.doAction(t.Context(), "req-nil-hub", "karakeep_save", []byte(`{"url":"https://example.com/nil-hub"}`))
		if err != nil || !strings.Contains(res.Text, "Saved to Karakeep:") {
			t.Fatalf("doAction with nil hub = (%+v, %v)", res, err)
		}
	})

	t.Run("re-init resets credentials, stale errors, and fences replaced clients", func(t *testing.T) {
		f := newFakeKarakeep(t)
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
			Secrets: map[string]string{"api_key": testKey},
		}}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatal(err)
		}
		oldClient, _, _ := a.deps()
		a.record(errToken)
		if st := a.status()["state"]; st != "not_signed_in" {
			t.Fatalf("state = %v, want not_signed_in", st)
		}

		// Empty re-init must clear active credentials and stale error state.
		emptyIn := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{}`),
			Secrets: map[string]string{},
		}}
		if _, err := a.init(t.Context(), emptyIn, nil); err != nil {
			t.Fatal(err)
		}
		st := a.status()
		if st["state"] != "not_configured" || st["error"] != nil || st["last_sync"] != nil {
			t.Fatalf("after empty re-init status = %+v, want clean not_configured", st)
		}
		if _, err := a.callTool(t.Context(), "karakeep_lists", nil); err == nil {
			t.Fatal("callTool succeeded after empty re-init")
		}

		// Valid re-init clears stale errors and fences callbacks from old clients.
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatal(err)
		}
		a.recordFor(oldClient, errToken)
		if st := a.status()["state"]; st != "ok" {
			t.Fatalf("stale client poisoned re-initialized app: state=%v", st)
		}
	})

	t.Run("concurrent init and RPC/UI operations are race-free", func(t *testing.T) {
		f := newFakeKarakeep(t)
		a := f.app()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
			Secrets: map[string]string{"api_key": testKey},
		}}
		var wg sync.WaitGroup
		wg.Add(4)
		go func() {
			defer wg.Done()
			for range 25 {
				_, _ = a.init(t.Context(), in, nil)
			}
		}()
		go func() {
			defer wg.Done()
			for range 25 {
				_, _ = a.callTool(t.Context(), "karakeep_lists", nil)
			}
		}()
		go func() {
			defer wg.Done()
			for range 25 {
				_, _ = a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
			}
		}()
		go func() {
			defer wg.Done()
			for i := range 25 {
				_ = a.status()
				_, _ = a.doAction(t.Context(), fmt.Sprintf("race-save-%d", i), "karakeep_save", []byte(`{"url":"https://example.com/race"}`))
			}
		}()
		wg.Wait()
	})
}

func TestHealthStatusRecordingCancellationAndOfflineReplay(t *testing.T) {
	f := newFakeKarakeep(t)
	hub := &countingHub{}
	a := f.app()
	a.hub = hub

	// 404 on read does not poison connector health.
	if _, err := a.callTool(t.Context(), "karakeep_read", []byte(`{"id":"does-not-exist"}`)); !errors.Is(err, errNotFound) {
		t.Fatalf("want errNotFound, got %v", err)
	}
	if st := a.status()["state"]; st != "ok" {
		t.Fatalf("404 poisoned connector state to %v", st)
	}

	// Canceled context preserves context.Canceled and does not poison health.
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := a.callTool(cctx, "karakeep_bookmarks", []byte(`{}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request did not wrap context.Canceled: %v", err)
	}
	if st := a.status()["state"]; st != "ok" {
		t.Fatalf("cancellation poisoned connector state to %v", st)
	}

	// Deadline exceeded propagates context.DeadlineExceeded.
	dctx, dcancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer dcancel()
	_, err = a.callTool(dctx, "karakeep_lists", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired deadline did not wrap context.DeadlineExceeded: %v", err)
	}

	// Successful write records last_sync and invalidates hub once; offline replay does NOT clear active error or re-invalidate.
	if _, err := a.doAction(t.Context(), "save-replay-health", "karakeep_save", []byte(`{"url":"https://example.com/h"}`)); err != nil {
		t.Fatal(err)
	}
	if hub.count() != 1 {
		t.Fatalf("hub invalidations = %d, want 1", hub.count())
	}

	// Switch to bad key -> write 401 records not_signed_in.
	a.mu.Lock()
	a.client = newClient(a.client.base, "bad-key")
	a.mu.Unlock()
	if _, err := a.doAction(t.Context(), "save-401", "karakeep_save", []byte(`{"url":"https://example.com/401"}`)); !errors.Is(err, errToken) {
		t.Fatalf("want errToken, got %v", err)
	}
	if st := a.status()["state"]; st != "not_signed_in" {
		t.Fatalf("write 401 state = %v, want not_signed_in", st)
	}

	// Offline replay of already-done request must NOT clear not_signed_in or invoke hub.Invalidate again.
	if _, err := a.doAction(t.Context(), "save-replay-health", "karakeep_save", []byte(`{"url":"https://example.com/h"}`)); err != nil {
		t.Fatalf("offline replay failed: %v", err)
	}
	if st := a.status()["state"]; st != "not_signed_in" {
		t.Fatalf("offline replay cleared active error state: got %v", st)
	}
	if hub.count() != 1 {
		t.Fatalf("offline replay spuriously invalidated hub: count=%d", hub.count())
	}
}

func TestAPIKeyWhitespaceValidationRedactionAndHTTPGuards(t *testing.T) {
	t.Run("trims surrounding whitespace on valid API keys", func(t *testing.T) {
		f := newFakeKarakeep(t)
		for _, raw := range []string{
			"  " + testKey + "\n",
			"\t" + testKey + "\r\n",
			" \r\n\t " + testKey + " \t\n ",
		} {
			got, err := parseAPIKey(raw)
			if err != nil || got != testKey {
				t.Fatalf("parseAPIKey(%q) = (%q, %v), want (%q, nil)", raw, got, err, testKey)
			}
			a := newApp()
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
				Secrets: map[string]string{"api_key": raw},
			}}
			if _, err := a.init(t.Context(), in, nil); err != nil {
				t.Fatalf("init(%q) failed: %v", raw, err)
			}
			if _, err := a.callTool(t.Context(), "karakeep_lists", nil); err != nil {
				t.Fatalf("callTool with trimmed key %q failed: %v", raw, err)
			}
		}
	})

	t.Run("treats whitespace-only API keys as unconfigured and renders missingConfig", func(t *testing.T) {
		for _, raw := range []string{"", "   ", "\t\r\n  "} {
			for _, cfg := range []string{`{"instance_url":"https://karakeep.example.com"}`, `{"instance_url":""}`} {
				a := newApp()
				in := &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(cfg),
					Secrets: map[string]string{"api_key": raw},
				}}
				if _, err := a.init(t.Context(), in, nil); err != nil {
					t.Fatalf("init(%s, %q) failed: %v", cfg, raw, err)
				}
				if st := a.status()["state"]; st != "not_configured" {
					t.Fatalf("status(%s, %q) = %v, want not_configured", cfg, raw, st)
				}
				v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
				if err != nil || v == nil || len(v.Sections) != 1 || v.Sections[0].Items[0].Type != wire.ComponentEmpty {
					t.Fatalf("render(%s, %q) = (%+v, %v), want missingConfig empty view", cfg, raw, v, err)
				}
			}
		}
	})

	t.Run("rejects malformed API keys with internal whitespace, control chars, or BiDi", func(t *testing.T) {
		for _, bad := range []string{
			"tok\r\nX-Injected: 1",
			"  tok\r\nX-Injected: 1\n",
			"tok\nnext",
			"tok space",
			"  tok space\n",
			"tok\tspace",
			"tok\u00a0space",
			"\x00valid-key",
			"valid-key\x00",
			"  \x00valid-key\n",
			"\x7fvalid-key",
			"valid-key\x7f",
			"  \x00  ",
			"  \x7f  ",
			"tok\u202enext",
			"\u202evalid-key",
			"valid-key\u202e",
			"  \u200evalid-key\n",
			"\u2066valid-key\u2069",
			"  \u202e  ",
			string([]byte{0xff, 0xfe}),
			strings.Repeat("k", maxAPIKeyBytes+1),
		} {
			if _, err := parseAPIKey(bad); !errors.Is(err, errToken) {
				t.Fatalf("parseAPIKey(%q) = %v, want errToken", bad, err)
			}
			a := newApp()
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"instance_url":"https://karakeep.example.com"}`),
				Secrets: map[string]string{"api_key": bad},
			}}
			if _, err := a.init(t.Context(), in, nil); !errors.Is(err, errToken) {
				t.Fatalf("init(%q) = %v, want errToken", bad, err)
			}
			c := newClient("https://karakeep.example.com/api/v1", bad)
			if _, err := c.lists(t.Context()); !errors.Is(err, errToken) {
				t.Fatalf("client(%q).lists = %v, want errToken", bad, err)
			}
			badApp := &app{client: c, receipts: newWriteStore("")}
			if st := badApp.status()["state"]; st != "not_signed_in" {
				t.Fatalf("status for bad key %q = %v, want not_signed_in", bad, st)
			}
		}
	})

	t.Run("redacts proxy credentials, bearer/basic headers, and API keys from transport and status errors", func(t *testing.T) {
		secretKey := "kk_live_secret_token_987654"
		c := newClient("https://karakeep.example.com/api/v1", secretKey)
		c.http = ext.NewSafeHTTPClient(5*time.Second, ext.WithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("proxyconnect tcp: http://alice:p@ssword123@proxy.internal:8080 Authorization: Bearer " + secretKey + " Basic dXNlcjpwYXNz\n\u202efake")
		})))
		a := &app{client: c, receipts: newWriteStore("")}
		_, err := a.callTool(t.Context(), "karakeep_lists", nil)
		if !errors.Is(err, errUnavailable) {
			t.Fatalf("want errUnavailable, got %v", err)
		}
		statusErr, _ := a.status()["error"].(string)
		for _, text := range []string{err.Error(), statusErr} {
			for _, leaked := range []string{secretKey, "alice", "p@ssword123", "dXNlcjpwYXNz", "\u202e", "\n"} {
				if strings.Contains(text, leaked) {
					t.Fatalf("secret or control %q leaked in %q", leaked, text)
				}
			}
		}
		// Also verify ext.WithProxyURL works with safe client and leaks no credentials.
		proxyURL, _ := url.Parse("http://proxyuser:proxypass@127.0.0.1:1")
		pc := newClient("https://karakeep.example.com/api/v1", secretKey)
		pc.http = ext.NewSafeHTTPClient(2*time.Second, ext.WithProxyURL(proxyURL))
		_, perr := pc.lists(t.Context())
		if perr == nil {
			t.Fatal("expected proxy dial failure")
		}
		if strings.Contains(perr.Error(), "proxypass") || strings.Contains(perr.Error(), "proxyuser") {
			t.Fatalf("proxy credentials leaked: %v", perr)
		}
	})

	t.Run("refuses redirects, oversized responses, and empty or null JSON bodies", func(t *testing.T) {
		var targetHits atomic.Int32
		targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			fmt.Fprint(w, `{"lists":[]}`)
		}))
		t.Cleanup(targetSrv.Close)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/redirect/api/v1/lists":
				http.Redirect(w, r, targetSrv.URL, http.StatusFound)
			case "/empty/api/v1/lists":
				w.WriteHeader(http.StatusOK)
			case "/nocontent/api/v1/lists":
				w.WriteHeader(http.StatusNoContent)
			case "/null/api/v1/lists":
				fmt.Fprint(w, "null")
			case "/huge/api/v1/lists":
				w.WriteHeader(http.StatusOK)
				chunk := strings.Repeat("a", 64*1024)
				for range (maxResponseBytes / (64 * 1024)) + 2 {
					_, _ = w.Write([]byte(chunk))
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		if _, err := newClient(srv.URL+"/redirect/api/v1", testKey).lists(t.Context()); !errors.Is(err, errServer) {
			t.Fatalf("redirect err = %v, want errServer", err)
		}
		if targetHits.Load() != 0 {
			t.Fatalf("redirect target was contacted %d times", targetHits.Load())
		}
		for _, prefix := range []string{"/empty/api/v1", "/nocontent/api/v1", "/null/api/v1"} {
			if _, err := newClient(srv.URL+prefix, testKey).lists(t.Context()); !errors.Is(err, errServer) {
				t.Fatalf("%s err = %v, want errServer", prefix, err)
			}
		}
		if _, err := newClient(srv.URL+"/huge/api/v1", testKey).lists(t.Context()); !errors.Is(err, errOversizedResponse) {
			t.Fatalf("huge response err = %v, want errOversizedResponse", err)
		}
	})
}

func TestInstanceURLAndBookmarkIDPathBoundaries(t *testing.T) {
	for raw, want := range map[string]string{
		"  https://karakeep.example.com/\n":       "https://karakeep.example.com/api/v1",
		"HTTPS://karakeep.example.com":            "https://karakeep.example.com/api/v1",
		"http://LOCALHOST:3000":                   "http://LOCALHOST:3000/api/v1",
		"http://[::1]:3000":                       "http://[::1]:3000/api/v1",
		"http://[::1]":                            "http://[::1]/api/v1",
		"https://karakeep.example.com/api/api/v1": "https://karakeep.example.com/api/api/v1",
	} {
		got, err := instanceURL(raw)
		if err != nil || got != want {
			t.Fatalf("instanceURL(%q) = (%q, %v), want (%q, nil)", raw, got, err, want)
		}
	}

	for _, bad := range []string{
		"",
		"   ",
		"http://karakeep.example.com",
		"https://me:pw@example.com",
		"https://karakeep.example.com?",
		"https://karakeep.example.com?a=1",
		"https://karakeep.example.com#",
		"https://karakeep.example.com#frag",
		"https://:443",
		"https://karakeep.example.com:",
		"https://karakeep.example.com:0",
		"https://karakeep.example.com:65536",
		"https://karakeep.example.com:080",
		"https://./",
		"https://../",
		"https://karakeep.example.com/a/../b",
		"https://karakeep.example.com/a/./b",
		"https://karakeep.example.com//double",
		"https://karakeep.example.com/%2e%2e",
		"https://karakeep.example.com/%2f",
		"https://karakeep.example.com/%5c",
		"https://karakeep.example.com/%00",
		`https://karakeep.example.com/a\b`,
		"https://karakeep.example.com/a b",
		"https://karakeep.example.com/\u202eabc",
		"https://karakeep.example.com/\x00abc",
		"https://karakeep.example.com/" + strings.Repeat("a", 2100),
		"https://karakeep.example.com/" + string([]byte{0xff}),
	} {
		if got, err := instanceURL(bad); err == nil {
			t.Fatalf("instanceURL(%q) unexpectedly accepted as %q", bad, got)
		}
	}

	f := newFakeKarakeep(t)
	a := f.app()
	for _, badID := range []string{
		"",
		".",
		"..",
		"../highlights",
		"a/b",
		`a\b`,
		"a?x=1",
		"a#frag",
		"a%2eb",
		"a%2fb",
		"a%5cb",
		"a%00b",
		" leading",
		"trailing ",
		"id\x00null",
		"id\r\n",
		"id\x7f",
		"id\u202eb",
		"id\u2028b",
		strings.Repeat("x", maxBookmarkIDBytes+1),
		string([]byte{0xff}),
	} {
		if err := validID(badID); err == nil {
			t.Fatalf("validID(%q) accepted", badID)
		}
		if _, err := a.client.bookmark(t.Context(), badID); err == nil {
			t.Fatalf("client.bookmark(%q) accepted", badID)
		}
		if _, err := a.client.bookmarkHighlights(t.Context(), badID); err == nil {
			t.Fatalf("client.bookmarkHighlights(%q) accepted", badID)
		}
		tVal := true
		if err := a.client.update(t.Context(), badID, updatePatch{Archived: &tVal}); err == nil {
			t.Fatalf("client.update(%q) accepted", badID)
		}
		stateStr := ext.EncodeState(pageState{Mode: "detail", BookmarkID: badID})
		if !utf8.ValidString(badID) {
			stateStr = `{"m":"detail","b":"` + badID + `"}`
		}
		if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, State: stateStr,
		}}); err == nil {
			t.Fatalf("render detail accepted bad BookmarkID %q", badID)
		}
	}
	if f.requested("/api/v1/highlights") || len(f.paths) != 0 {
		t.Fatalf("invalid bookmark IDs reached server: %v", f.paths)
	}
}

func TestStrictJSONDecodingAndUnicodeSimpleFold(t *testing.T) {
	t.Run("exhaustive Unicode SimpleFold orbit coverage", func(t *testing.T) {
		multiRuneOrbits := 0
		nonASCIIFolds := 0
		for r := rune(0); r <= unicode.MaxRune; r++ {
			next := unicode.SimpleFold(r)
			if next == r {
				continue
			}
			multiRuneOrbits++
			if foldRune(r) != foldRune(next) {
				t.Fatalf("foldRune mismatch across SimpleFold edge U+%04X -> U+%04X: U+%04X vs U+%04X", r, next, foldRune(r), foldRune(next))
			}
			if r > 0x7f || next > 0x7f {
				nonASCIIFolds++
			}
		}
		// Anti-vacuity checks ensuring real multi-rune and non-ASCII fold orbits were exercised.
		if multiRuneOrbits < 2000 || nonASCIIFolds < 1000 {
			t.Fatalf("unexpectedly small Unicode fold coverage: multi=%d nonASCII=%d", multiRuneOrbits, nonASCIIFolds)
		}
		for _, pair := range [][2]string{
			{"status", "\u017ftatus"},
			{"cursor", "cur\u017for"},
			{"key", "\u212aey"},
			{"\u03bc", "\u00b5"},
			{"\u03bc", "\u039c"},
			{"\u03c3", "\u03c2"},
			{"\u03c3", "\u03a3"},
		} {
			if foldJSONKey(pair[0]) != foldJSONKey(pair[1]) {
				t.Fatalf("foldJSONKey(%q) != foldJSONKey(%q)", pair[0], pair[1])
			}
		}
	})

	f := newFakeKarakeep(t)
	a := f.app()

	t.Run("rejects trailing delimiters, non-objects, duplicates, and SimpleFold shadowing on tools and actions", func(t *testing.T) {
		for _, raw := range []string{
			`{"id":"bookmark-1"}]`,
			`{"id":"bookmark-1"}}`,
			`{"id":"bookmark-1"} {"id":"bookmark-2"}`,
			`[]`,
			`"bookmark-1"`,
			`123`,
			`{"id":"bookmark-1","id":"bookmark-2"}`,
			`{"id":"bookmark-1","ID":"bookmark-2"}`,
			`{"ID":"bookmark-1"}`,
			`{"id":"bookmark-1","extra":true}`,
		} {
			if _, err := a.callTool(t.Context(), "karakeep_read", []byte(raw)); err == nil {
				t.Fatalf("karakeep_read accepted %s", raw)
			}
		}
		for _, raw := range []string{
			`{"cursor":"a","cur\u017for":"b"}`,
			`{"cur\u017for":"a"}`,
			`{"Cursor":"a"}`,
			`{"limit":0}`,
			`{"limit":51}`,
			`{"limit":-1}`,
			`{"query":"ok","extra":1}`,
			`{"query":"bad\u202e"}`,
			`{"cursor":"bad\n"}`,
		} {
			if _, err := a.callTool(t.Context(), "karakeep_bookmarks", []byte(raw)); err == nil {
				t.Fatalf("karakeep_bookmarks accepted %s", raw)
			}
		}
		for _, raw := range []string{`{"extra":1}`, `[]`, `{}}`, `{{{`} {
			if _, err := a.callTool(t.Context(), "karakeep_lists", []byte(raw)); err == nil {
				t.Fatalf("karakeep_lists accepted %s", raw)
			}
		}
		for _, raw := range []string{
			`{"url":"https://good.example","url":"https://evil.example"}`,
			`{"url":"https://good.example","URL":"https://evil.example"}`,
			`{"URL":"https://good.example"}`,
			`{"url":"https://good.example"}]`,
		} {
			if _, err := describeAction("karakeep_save", []byte(raw)); err == nil {
				t.Fatalf("describeAction save accepted %s", raw)
			}
			if _, err := a.doAction(t.Context(), "dup-save", "karakeep_save", []byte(raw)); err == nil {
				t.Fatalf("doAction save accepted %s", raw)
			}
		}
		// Excessive JSON nesting depth rejected.
		deep := strings.Repeat(`{"a":`, maxJSONNestDepth+2) + `1` + strings.Repeat(`}`, maxJSONNestDepth+2)
		if err := checkStrictJSONObject([]byte(deep), maxArgsBytes, true); err == nil {
			t.Fatal("accepted overly deep JSON object")
		}
		// Invalid UTF-8 rejected.
		if err := checkStrictJSONObject([]byte("{\"id\":\"\xff\"}"), maxArgsBytes, true); err == nil {
			t.Fatal("accepted invalid UTF-8 JSON")
		}
	})

	t.Run("connector envelope and init config enforce SimpleFold deduplication while allowing additive hub fields", func(t *testing.T) {
		// Additive unknown fields on connector envelope and init config MUST remain allowed (rolling upgrades).
		if _, err := a.connector(t.Context(), "actions.describe", []byte(`{"contribution":"karakeep","name":"karakeep_save","args":{"url":"https://example.com/ok"},"approval_protocol":"guarded-auto-confirm-v1","track":"main"}`)); err != nil {
			t.Fatalf("additive connector envelope fields rejected: %v", err)
		}
		initApp := newApp()
		if _, err := initApp.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"future_hub_flag":true}`, f.srv.URL)),
			Secrets: map[string]string{"api_key": testKey},
		}}, nil); err != nil {
			t.Fatalf("additive init config field rejected: %v", err)
		}

		// Duplicate or Unicode-SimpleFold-shadowed envelope/config keys MUST be rejected.
		for _, badEnv := range []string{
			`{"name":"karakeep_save","args":{"url":"https://good.example"},"arg\u017f":{"url":"https://evil.example"}}`,
			`{"name":"karakeep_save","arg\u017f":{"url":"https://good.example"}}`,
			`{"name":"karakeep_save","ARGS":{"url":"https://good.example"}}`,
			`{"name":"karakeep_save","args":{"url":"https://good.example"},"reque\u017ft_id":"r1"}`,
			`{"name":"karakeep_save","args":{"url":"https://good.example"}}]`,
			`[]`,
		} {
			if _, err := a.connector(t.Context(), "actions.describe", []byte(badEnv)); err == nil {
				t.Fatalf("connector accepted malformed envelope %s", badEnv)
			}
		}
		for _, badCfg := range []string{
			`{"instance_url":"https://good.example","instance_url":"https://evil.example"}`,
			`{"instance_url":"https://good.example","in\u017ftance_url":"https://evil.example"}`,
			`{"in\u017ftance_url":"https://evil.example"}`,
			`{"Instance_URL":"https://evil.example"}`,
			`[]`,
		} {
			if _, err := newApp().init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(badCfg),
				Secrets: map[string]string{"api_key": testKey},
			}}, nil); err == nil {
				t.Fatalf("init accepted malformed config %s", badCfg)
			}
		}
	})

	t.Run("write-receipts.json keeps case-sensitive top-level request_ids and folds nested struct fields", func(t *testing.T) {
		// Case-sensitive top-level map keys ("Req-1" and "req-1") must both load cleanly.
		dir := t.TempDir()
		validMixedCase := `{"Req-1":{"key":"k1","status":"done","started_at":"2026-01-01T00:00:00Z","text":"upper"},"req-1":{"key":"k2","status":"done","started_at":"2026-01-01T00:00:00Z","text":"lower"}}`
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(validMixedCase), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("valid case-sensitive request_ids rejected: %v", err)
		}
		if len(st.entries) != 2 || st.entries["Req-1"].Text != "upper" || st.entries["req-1"].Text != "lower" {
			t.Fatalf("unexpected loaded entries: %+v", st.entries)
		}

		// Exact duplicate top-level key, SimpleFold nested duplicate, non-canonical nested key, unknown nested field, or null entry MUST be rejected.
		for _, badFile := range []string{
			`{"req-1":{"key":"k1","status":"pending","started_at":"2026-01-01T00:00:00Z"},"req-1":{"key":"k1","status":"done","started_at":"2026-01-01T00:00:00Z"}}`,
			`{"req-1":{"key":"k1","status":"pending","\u017ftatus":"done","started_at":"2026-01-01T00:00:00Z"}}`,
			`{"req-1":{"\u212aey":"k1","status":"done","started_at":"2026-01-01T00:00:00Z"}}`,
			`{"req-1":{"key":"k1","Status":"done","started_at":"2026-01-01T00:00:00Z"}}`,
			`{"req-1":{"key":"k1","status":"done","started_at":"2026-01-01T00:00:00Z","extra":1}}`,
			`{"req-1":null}`,
			`{"req-1":{"key":"","status":"done","started_at":"2026-01-01T00:00:00Z"}}`,
			`{"req\n1":{"key":"k1","status":"done","started_at":"2026-01-01T00:00:00Z"}}`,
		} {
			badDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(badDir, "write-receipts.json"), []byte(badFile), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(badDir); err == nil {
				t.Fatalf("openWriteStore accepted malformed receipt file: %s", badFile)
			}
		}
	})
}

func TestApprovalSummaryAntiSpoofingAndUIViewContracts(t *testing.T) {
	t.Run("blocks BiDi, line-separator, and control injection in approval summaries", func(t *testing.T) {
		for _, badURL := range []string{
			"https://example.com/\u202espoof",
			"https://example.com/\u2066spoof\u2069",
			"https://example.com/\u2028fake-line",
			"https://example.com/\u0085fake-line",
			"https://example.com/a b",
			"https://:443/path",
			"https://example.com:/path",
			"https://example.com:99999/path",
			`https://example.com/a\b`,
		} {
			if _, err := describeAction("karakeep_save", []byte(fmt.Sprintf(`{"url":%q}`, badURL))); err == nil {
				t.Fatalf("describeAction save accepted unsafe URL %q", badURL)
			}
		}
		for _, badNote := range []string{
			"ok\u202ereversed",
			"ok\u2066iso\u2069",
			"ok\u2028line",
			"ok\u2029para",
			"ok\u0085nel",
			"ok\roverwrite",
			"ok\x00null",
			"ok\x1b[31mred",
			"ok\x7fdel",
		} {
			raw, _ := json.Marshal(map[string]any{"id": "bookmark-1", "note": badNote})
			if _, err := describeAction("karakeep_update", raw); err == nil {
				t.Fatalf("describeAction update accepted unsafe note %q", badNote)
			}
		}
		// Empty note (clears note) and normal multiline note with \n and \t remain allowed.
		for _, goodNote := range []string{"", "Line 1\n\tLine 2"} {
			raw, _ := json.Marshal(map[string]any{"id": "bookmark-1", "note": goodNote})
			desc, err := describeAction("karakeep_update", raw)
			if err != nil {
				t.Fatalf("describeAction update rejected valid note %q: %v", goodNote, err)
			}
			if !strings.HasPrefix(desc.Summary, "Update Karakeep bookmark bookmark-1\nOnly these fields: ") {
				t.Fatalf("unexpected summary: %q", desc.Summary)
			}
		}
	})

	t.Run("UI CheckView bounds, HTTPS normalization, UTF-8 keys, DraftID limit, and manifest alignment", func(t *testing.T) {
		// Uppercase HTTPS:// link is normalized and passes CheckView; unsafe links are omitted.
		v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
			pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1"},
			bookmark{ID: "bm-1", Title: "\u202e\x00", Content: bookmarkContent{Type: "\u202e\x00", URL: "HTTPS://example.com/article"}},
			nil,
		)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView with uppercase HTTPS and control title/kind failed CheckView: %v", err)
		}
		if v.Title != "HTTPS://example.com/article" {
			t.Fatalf("displayTitle fallback = %q", v.Title)
		}
		if !slices.ContainsFunc(v.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentLink && c.URL == "https://example.com/article"
		}) {
			t.Fatalf("expected normalized https:// link component, got %+v", v.Sections[0].Items)
		}

		// reviewSaveView with empty SaveURL still produces CheckView-valid fallback.
		rv := reviewSaveView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "review-save"})
		if err := wire.CheckView(rv); err != nil {
			t.Fatalf("empty reviewSaveView failed CheckView: %v", err)
		}

		// Ampersand-heavy URL exceeding StateMost (16 KB when JSON-encoded) is refused by review-save.
		f := newFakeKarakeep(t)
		a := f.app()
		ampURL := "https://example.com/?" + strings.Repeat("&", 3500)
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "review-save",
			State:  ext.EncodeState(pageState{Mode: "save", DraftID: "draft-1"}),
			Values: map[string]string{"url": ampURL},
		}}); err == nil {
			t.Fatal("review-save accepted URL overflowing 16 KB view state")
		}

		// boundedKey preserves valid UTF-8 on multi-byte IDs.
		mbID := "a" + strings.Repeat("书", 41) // 124 bytes, valid bookmark ID
		k := boundedKey("bookmark-", mbID)
		if !utf8.ValidString(k) || len(k) > 128 {
			t.Fatalf("boundedKey invalid UTF-8 or overlong: len=%d valid=%v key=%q", len(k), utf8.ValidString(k), k)
		}

		// DraftID > maxDraftIDBytes (115) is rejected so ui-favourite:<draftID> never exceeds 128 bytes.
		tooLongDraft := strings.Repeat("d", maxDraftIDBytes+1)
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{
			State: ext.EncodeState(pageState{Mode: "detail", BookmarkID: "bookmark-1", DraftID: tooLongDraft}),
		}}); err == nil {
			t.Fatal("readState accepted overlong DraftID that would exceed 128-byte request_id limit")
		}
		maxDraft := strings.Repeat("d", maxDraftIDBytes)
		storeDir := t.TempDir()
		store, err := openWriteStore(storeDir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = store
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "favourite",
			State: ext.EncodeState(pageState{Mode: "detail", BookmarkID: "bookmark-1", DraftID: maxDraft}),
		}}); err != nil {
			t.Fatalf("max-length DraftID failed: %v", err)
		}
		if _, err := openWriteStore(storeDir); err != nil {
			t.Fatalf("persisted max-length DraftID failed reload: %v", err)
		}

		// List view filters invalid/overlong IDs and overlong nextCursor and passes CheckView.
		badListSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"bookmarks":[{"id":"..","title":"Traversal","content":{"type":"link","url":"https://example.com"}},{"id":%q,"title":"TooLong","content":{"type":"link","url":"https://example.com"}},{"id":"good-1","title":"Good\u202e\nLine","content":{"type":"link","url":"https://example.com"}}],"nextCursor":%q}`,
				strings.Repeat("z", 2500), strings.Repeat("c", 20000))
		}))
		t.Cleanup(badListSrv.Close)
		la := &app{client: newClient(badListSrv.URL, testKey), receipts: newWriteStore("")}
		lv, err := la.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
		if err != nil {
			t.Fatalf("list render failed: %v", err)
		}
		if err := wire.CheckView(lv); err != nil {
			t.Fatalf("list render failed CheckView: %v", err)
		}
		if lv.Sections[0].More != nil {
			t.Fatal("oversized nextCursor should have been omitted")
		}
		if len(lv.Sections[0].Items) != 2 { // Save button + good-1 only
			t.Fatalf("expected 2 items (save + good-1), got %d", len(lv.Sections[0].Items))
		}

		// Embedded manifest ID and Version match program metadata.
		prog := program(newApp())
		var embedded struct {
			ID      string `json:"id"`
			Version string `json:"version"`
		}
		if err := json.Unmarshal(authorManifest, &embedded); err != nil {
			t.Fatal(err)
		}
		if prog.ID != embedded.ID || prog.Version != embedded.Version || prog.ID != connectorID || prog.Version == "" {
			t.Fatalf("program (%s, %s) != embedded (%s, %s)", prog.ID, prog.Version, embedded.ID, embedded.Version)
		}
	})
}
