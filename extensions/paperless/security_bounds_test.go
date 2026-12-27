package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
func (e errReader) Close() error             { return nil }

func TestNilSafetyAcrossEntrypoints(t *testing.T) {
	a := newApp()
	if _, err := a.init(t.Context(), nil, nil); err == nil {
		t.Fatal("expected error for nil init")
	}
	var zero app
	if st := zero.status(); st["state"] != "not_configured" {
		t.Fatalf("zero app status = %+v, want not_configured", st)
	}
	v, err := zero.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil || wire.CheckView(v) != nil {
		t.Fatalf("zero app render: %v", err)
	}
	if _, err := zero.callTool(t.Context(), "paperless_search", json.RawMessage(`{}`)); !errors.Is(err, errNotConfigured) {
		t.Fatalf("zero app callTool = %v, want errNotConfigured", err)
	}
	if _, err := a.render(t.Context(), nil); err == nil {
		t.Fatal("expected error for nil render request")
	}
	if _, err := a.action(t.Context(), nil); err == nil {
		t.Fatal("expected error for nil action request")
	}
	if _, err := a.page(t.Context(), nil, pageState{}); err == nil {
		t.Fatal("expected error for nil page request")
	}
	dv := detailView(nil, pageState{Mode: "detail", DocumentID: 1}, document{ID: 1, Title: "Doc"}, "")
	if err := wire.CheckView(dv); err != nil {
		t.Fatalf("detailView(nil, ...) failed CheckView: %v", err)
	}
	var nilClient *client
	if err := nilClient.get(t.Context(), "/api/documents/", nil, &page[document]{}); !errors.Is(err, errNotConfigured) {
		t.Fatalf("nil client get = %v, want errNotConfigured", err)
	}
	if got := nilClient.originalURL(42); got != "" {
		t.Fatalf("nil client originalURL = %q, want empty", got)
	}
}

func TestReinitClearsCredentialsStatusAndIsolatesGenerations(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/documents/42/" {
			close(started)
			<-release
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srvA.Close)

	srvB := newFakePaperless(t)
	a := newApp()
	if _, err := a.init(t.Context(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srvA.URL)),
			Secrets: map[string]string{"api_token": "old-secret-token-value"},
		},
	}, nil); err != nil {
		t.Fatalf("init A: %v", err)
	}

	// Start an in-flight request against generation 1 (srvA) that will fail with 401.
	doneOld := make(chan error, 1)
	go func() {
		_, err := a.callTool(t.Context(), "paperless_document", json.RawMessage(`{"document_id":42}`))
		doneOld <- err
	}()
	<-started

	// Reinitialize to srvB (generation 2) while generation 1 is still in flight.
	if _, err := a.init(t.Context(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srvB.srv.URL)),
			Secrets: map[string]string{"api_token": testToken},
		},
	}, nil); err != nil {
		t.Fatalf("init B: %v", err)
	}

	// Release generation 1 so it fails with errToken after generation 2 is active.
	close(release)
	if err := <-doneOld; !errors.Is(err, errToken) {
		t.Fatalf("old flight err = %v, want errToken", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("stale generation error polluted generation 2 status: %+v", st)
	}
	if _, hasErr := a.status()["error"]; hasErr {
		t.Fatalf("stale generation set error on generation 2: %+v", a.status())
	}

	// Successful request on generation 2 sets last_sync, then failed init must leave generation 2 intact.
	if _, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"receipt"}`)); err != nil {
		t.Fatalf("gen 2 search failed: %v", err)
	}
	if _, hasSync := a.status()["last_sync"]; !hasSync {
		t.Fatalf("expected last_sync after gen 2 success: %+v", a.status())
	}
	if _, err := a.init(t.Context(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"http://insecure.example.com"}`),
			Secrets: map[string]string{"api_token": "another-token"},
		},
	}, nil); err == nil {
		t.Fatal("expected invalid reinit to fail")
	}
	if st := a.status(); st["state"] != "ok" || st["last_sync"] == nil {
		t.Fatalf("failed init mutated live state: %+v", st)
	}

	// Record an error on generation 2, then clear configuration completely.
	_, gen := a.snapshot()
	a.record(t.Context(), gen, errRateLimited)
	if st := a.status(); st["state"] != "rate_limited" {
		t.Fatalf("expected rate_limited before clear, got %+v", st)
	}
	if _, err := a.init(t.Context(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":""}`),
			Secrets: map[string]string{},
		},
	}, nil); err != nil {
		t.Fatalf("clear reinit: %v", err)
	}
	st := a.status()
	if st["state"] != "not_configured" {
		t.Fatalf("expected not_configured after clear, got %+v", st)
	}
	if _, hasErr := st["error"]; hasErr {
		t.Fatalf("stale error persisted after clear: %+v", st)
	}
	if _, hasSync := st["last_sync"]; hasSync {
		t.Fatalf("stale last_sync persisted after clear: %+v", st)
	}
	c, _ := a.snapshot()
	if c.base != "" || c.token != "" {
		t.Fatalf("clear reinit retained credentials: base=%q token=%q", c.base, c.token)
	}
}

func TestConcurrentInitRequestsAndStatusRaceFree(t *testing.T) {
	f1 := newFakePaperless(t)
	f2 := newFakePaperless(t)
	a := f1.app()

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		urls := []string{f1.srv.URL, f2.srv.URL, ""}
		for i := range 36 {
			u := urls[i%len(urls)]
			secrets := map[string]string{}
			if u != "" {
				secrets["api_token"] = testToken
			}
			_, _ = a.init(t.Context(), &ext.Init{
				InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, u)),
					Secrets: secrets,
				},
			}, nil)
		}
	}()
	go func() {
		defer wg.Done()
		for range 36 {
			_, _ = a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"receipt"}`))
			_, _ = a.callTool(t.Context(), "paperless_document", json.RawMessage(`{"document_id":42}`))
		}
	}()
	go func() {
		defer wg.Done()
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
		for range 36 {
			if v, err := a.page(t.Context(), r, pageState{}); err == nil {
				if checkErr := wire.CheckView(v); checkErr != nil {
					t.Errorf("concurrent list CheckView failed: %v", checkErr)
				}
			}
			if v, err := a.page(t.Context(), r, pageState{Mode: "detail", DocumentID: 42}); err == nil {
				if checkErr := wire.CheckView(v); checkErr != nil {
					t.Errorf("concurrent detail CheckView failed: %v", checkErr)
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 36 {
			_ = a.status()
		}
	}()
	wg.Wait()
}

func TestCallerCancelValidationAndNotFoundDoNotPolluteHealth(t *testing.T) {
	inHandler := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/documents/":
			if r.URL.Query().Get("query") == "block" {
				close(inHandler)
				<-r.Context().Done()
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(page[document]{Count: 1, Results: []document{sampleDocument()}})
		case "/api/documents/9999/":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken)}

	// Baseline healthy call.
	if _, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"ok"}`)); err != nil {
		t.Fatalf("baseline search failed: %v", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("baseline status = %+v", st)
	}

	// Pre-canceled caller context must preserve context.Canceled and keep status ok.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(canceledCtx, "paperless_search", json.RawMessage(`{"query":"ok"}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled err = %v, want context.Canceled", err)
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("pre-canceled call polluted status: %+v", st)
	}

	// In-flight caller cancellation must preserve context.Canceled and keep status ok.
	flightCtx, flightCancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() {
		_, err := a.callTool(flightCtx, "paperless_search", json.RawMessage(`{"query":"block"}`))
		errCh <- err
	}()
	<-inHandler
	flightCancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("in-flight canceled err = %v, want context.Canceled", err)
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("in-flight cancel polluted status: %+v", st)
	}

	// Body read error caused by canceled context must also preserve context.Canceled.
	c := newClient(srv.URL, testToken)
	c.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       errReader{err: context.Canceled},
				Header:     make(http.Header),
			}, nil
		}),
		CheckRedirect: ext.NoRedirectCheck,
	}
	if err := c.get(t.Context(), "/api/documents/", nil, &page[document]{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("body cancel err = %v, want context.Canceled", err)
	}

	// Transport timeout while caller context is still alive must record an error in connector status.
	timeoutApp := &app{client: newClient(srv.URL, testToken)}
	timeoutApp.client.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
		CheckRedirect: ext.NoRedirectCheck,
	}
	if _, err := timeoutApp.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"ok"}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("transport timeout err = %v, want DeadlineExceeded", err)
	}
	if st := timeoutApp.status(); st["state"] != "error" {
		t.Fatalf("transport timeout did not mark status error: %+v", st)
	}

	// Validation errors and HTTP 404 must not flip connector health to error.
	if _, err := a.callTool(t.Context(), "paperless_document", json.RawMessage(`{"document_id":-1}`)); err == nil {
		t.Fatal("expected negative document_id error")
	}
	if _, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"page":0}`)); err == nil {
		t.Fatal("expected page=0 error")
	}
	if _, err := a.callTool(t.Context(), "paperless_document", json.RawMessage(`{"document_id":9999}`)); !errors.Is(err, errNotFound) {
		t.Fatalf("expected errNotFound, got %v", err)
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("validation/404 errors polluted status: %+v", st)
	}
}

func TestTokenValidationAndSecretRedaction(t *testing.T) {
	a := newApp()
	for _, bad := range []string{
		"tok\r\nX-Injected: 1",
		"tok\r\n",
		"tok\n",
		"tok\x00en",
		"tok\x1ben",
		"tok\x7fen",
		"tok en",
		"tok\ten",
		"tok\u202een",
		"tok\u2066en",
		"tok\xffen",
	} {
		_, err := a.init(t.Context(), &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"instance_url":"https://paperless.example.com"}`),
				Secrets: map[string]string{"api_token": bad},
			},
		}, nil)
		if err == nil {
			t.Fatalf("init accepted invalid token %q", bad)
		}
		if strings.Contains(err.Error(), bad) {
			t.Fatalf("init error echoed invalid token %q: %v", bad, err)
		}
	}

	// Direct construction with an invalid token must fail closed in client.get and status().
	badClientApp := &app{client: newClient("https://paperless.example.com", "bad\r\ntoken")}
	if err := badClientApp.client.get(t.Context(), "/api/documents/", nil, &page[document]{}); !errors.Is(err, errToken) {
		t.Fatalf("client.get with invalid token = %v, want errToken", err)
	}
	if st := badClientApp.status(); st["state"] != "not_signed_in" {
		t.Fatalf("status with invalid token = %+v, want not_signed_in", st)
	}

	// Transport errors containing configured token, Bearer/Token headers, proxy userinfo, and BiDi/control chars must be redacted.
	secret := "super-secret-paperless-token-999"
	c := newClient("https://paperless.example.com", secret)
	c.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("proxyconnect tcp: http://proxyuser:proxypass@127.0.0.1:8080 header Token " + secret + " Bearer other-bearer-secret\u202e\x1b[31m")
		}),
		CheckRedirect: ext.NoRedirectCheck,
	}
	err := c.get(t.Context(), "/api/documents/", nil, &page[document]{})
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("expected errUnavailable, got %v", err)
	}
	for _, leaked := range []string{secret, "proxyuser", "proxypass", "other-bearer-secret", "\u202e", "\x1b"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("transport error leaked %q: %v", leaked, err)
		}
	}
	appWithErr := &app{client: c}
	_, gen := appWithErr.snapshot()
	appWithErr.record(t.Context(), gen, errors.New("dial http://alice:hunter2@proxy:8080 with "+secret+"\u202e"))
	stErr, _ := appWithErr.status()["error"].(string)
	for _, leaked := range []string{secret, "hunter2", "alice", "\u202e"} {
		if strings.Contains(stErr, leaked) {
			t.Fatalf("status error leaked %q: %q", leaked, stErr)
		}
	}
}

func TestBaseURLRedirectAndOriginalURLSafety(t *testing.T) {
	for _, good := range []string{
		"https://paperless.example.com",
		"https://paperless.example.com/",
		"https://paperless.example.com/paperless/",
		"http://127.0.0.1:8000/",
		"http://localhost:8000",
		"http://LOCALHOST:8000/",
		"http://[::1]:8000",
		"https://[::1]:8443",
	} {
		if _, err := instanceURL(good); err != nil {
			t.Fatalf("instanceURL rejected valid URL %q: %v", good, err)
		}
	}
	for _, bad := range []string{
		"",
		"not-a-url",
		"http://paperless.example.com",
		"http://127.0.0.1.evil.com:8000",
		"https://me@example.com",
		"https://user:pass@paperless.example.com",
		"https://:8000",
		"https://paperless.example.com:",
		"https://[::1]:",
		"https://paperless.example.com:0",
		"https://paperless.example.com:99999",
		"https://paperless.example.com:abc",
		"https://paperless.example.com?",
		"https://paperless.example.com?a=1",
		"https://paperless.example.com#",
		"https://paperless.example.com#frag",
		"https://paperless.example.com/../secret",
		"https://paperless.example.com/%2e%2e/secret",
		"https://paperless.example.com/./secret",
		"https://evil.com\\@paperless.example.com",
		"https://paperless.example.com/a b",
		"https://paperless.example.com/\r\n",
		"https://paperless.example.com/\u202e",
		"https://[::1%25eth0]:8443",
	} {
		if got, err := instanceURL(bad); err == nil {
			t.Fatalf("instanceURL accepted invalid URL %q -> %q", bad, got)
		}
	}

	// originalURL must fail closed on unsafe bases and detailView must omit non-HTTPS links.
	for _, unsafeBase := range []string{
		"https://user:pass@paperless.example.com",
		"https://:8000",
		"https://paperless.example.com?",
		"http://127.0.0.1:8000",
	} {
		if got := newClient(unsafeBase, "tok").originalURL(42); got != "" {
			t.Fatalf("originalURL(%q) = %q, want empty", unsafeBase, got)
		}
	}
	dv := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "detail", DocumentID: 42},
		document{ID: 42, Title: "Doc"},
		"https://user:pass@paperless.example.com/api/documents/42/download/?original=true",
	)
	if err := wire.CheckView(dv); err != nil {
		t.Fatalf("detailView with unsafe originalURL failed CheckView: %v", err)
	}
	for _, item := range dv.Sections[0].Items {
		if item.Type == wire.ComponentLink {
			t.Fatalf("detailView unexpectedly rendered unsafe link: %+v", item)
		}
	}

	// Redirect must not be followed and Authorization header must never reach redirect target.
	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(targetSrv.Close)

	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	t.Cleanup(redirectSrv.Close)

	c := newClient(redirectSrv.URL, testToken)
	err := c.get(t.Context(), "/api/documents/", nil, &page[document]{})
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("redirect error = %v, want HTTP 302", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target was contacted %d times", targetHits.Load())
	}
}

func TestResponseBoundsAndStatusPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   error
	}{
		{"oversized_401", http.StatusUnauthorized, errToken},
		{"oversized_403", http.StatusForbidden, errToken},
		{"oversized_404", http.StatusNotFound, errEndpointNotFound},
		{"oversized_429", http.StatusTooManyRequests, errRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, strings.Repeat("x", maxResponseBytes+1024))
			}))
			t.Cleanup(srv.Close)
			err := newClient(srv.URL, testToken).get(t.Context(), "/api/documents/", nil, &page[document]{})
			if !errors.Is(err, tc.want) {
				t.Fatalf("status %d err = %v, want %v", tc.status, err, tc.want)
			}
		})
	}

	// Oversized 404 on a single-document read must still classify as errNotFound before reading the full body.
	bigDoc404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, strings.Repeat("x", maxResponseBytes+1024))
	}))
	t.Cleanup(bigDoc404.Close)
	if _, err := newClient(bigDoc404.URL, testToken).document(t.Context(), 42); !errors.Is(err, errNotFound) {
		t.Fatalf("oversized document 404 err = %v, want errNotFound", err)
	}

	// Oversized 200 response must still fail closed.
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":1,"results":[{"id":1,"title":"`+strings.Repeat("a", maxResponseBytes+64)+`"}]}`)
	}))
	t.Cleanup(bigSrv.Close)
	if err := newClient(bigSrv.URL, testToken).get(t.Context(), "/api/documents/", nil, &page[document]{}); err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Fatalf("oversized 200 err = %v, want oversized", err)
	}
}

func TestStrictJSONDecodingAcrossBoundaries(t *testing.T) {
	f := newFakePaperless(t)
	a := f.app()

	// Tool argument decoding: trailing tokens, duplicate keys, EqualFold shadowing, unknown/cross-tool fields, invalid page/null.
	badToolCalls := []struct {
		tool string
		raw  string
	}{
		{"paperless_search", `{"query":"a"}}`},
		{"paperless_search", `{"query":"a"}]`},
		{"paperless_search", `{"query":"a"} 123`},
		{"paperless_search", `{"query":"a","query":"b"}`},
		{"paperless_search", `{"query":"a","QUERY":"b"}`},
		{"paperless_search", `{"page":0}`},
		{"paperless_search", `{"page":-1}`},
		{"paperless_search", `{"page":100001}`},
		{"paperless_search", `{"document_id":42}`},
		{"paperless_search", `{"query":"bad\x00query"}`},
		{"paperless_search", `{"query":"bad\u202equery"}`},
		{"paperless_search", `[]`},
		{"paperless_document", `null`},
		{"paperless_document", ``},
		{"paperless_document", `{"document_id":42,"document_id":43}`},
		{"paperless_document", `{"document_id":42,"DOCUMENT_ID":43}`},
		{"paperless_document", `{"document_id":42,"query":"extra"}`},
		{"paperless_document", `{"document_id":42}}`},
		{"paperless_tags", `{"page":0}`},
		{"paperless_tags", `{"query":"unexpected"}`},
		{"paperless_tags", `{"page":1,"PAGE":2}`},
		{"paperless_correspondents", `{"page":1,"page":2}`},
		{"paperless_correspondents", `{"document_id":1}`},
	}
	for _, tc := range badToolCalls {
		if _, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.raw)); err == nil {
			t.Fatalf("callTool(%s, %s) unexpectedly succeeded", tc.tool, tc.raw)
		}
	}

	// Unicode EqualFold shadowing (U+017F Latin small letter long s folds to 's'/'S'; U+212A Kelvin folds to 'k'/'K').
	if err := checkStrictJSONObject([]byte(`{"tags":[1],"tag`+"\u017f"+`":[2]}`), 1024, true); err == nil {
		t.Fatal("checkStrictJSONObject accepted Unicode EqualFold shadowing (s vs long-s)")
	}
	if err := checkStrictJSONObject([]byte(`{"kind":"tags","`+"\u212a"+`ind":"correspondents"}`), 1024, true); err == nil {
		t.Fatal("checkStrictJSONObject accepted Unicode EqualFold shadowing (k vs Kelvin)")
	}

	// Nesting depth > 64 and oversized payloads must be rejected.
	deep := strings.Repeat(`{"a":`, maxJSONNestDepth+1) + `{}` + strings.Repeat(`}`, maxJSONNestDepth+1)
	if err := checkStrictJSONObject([]byte(deep), 1<<20, true); err == nil {
		t.Fatal("checkStrictJSONObject accepted depth > maxJSONNestDepth")
	}
	oversized := `{"query":"` + strings.Repeat("a", maxToolArgBytes) + `"}`
	if _, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(oversized)); err == nil {
		t.Fatal("callTool accepted oversized arguments")
	}

	// Connector envelope: reject duplicate/shadowed keys and non-objects while keeping forward-compatible unknown fields.
	for _, badEnv := range []string{
		`{"contribution":"paperless","contribution":"other"}`,
		`{"name":"paperless_search","NAME":"paperless_tags"}`,
		`[]`,
		`{"contribution":"paperless"}}`,
	} {
		if _, err := a.connector(t.Context(), "status", json.RawMessage(badEnv)); err == nil {
			t.Fatalf("connector accepted bad envelope %s", badEnv)
		}
	}
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"paperless","future_hub_field":true}`)); err != nil {
		t.Fatalf("connector rejected forward-compatible envelope: %v", err)
	}

	// Init config: reject duplicate/shadowed keys while keeping forward-compatible unknown fields.
	if _, err := a.init(t.Context(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config: json.RawMessage(`{"instance_url":"https://a.example.com","INSTANCE_URL":"https://b.example.com"}`),
		},
	}, nil); err == nil {
		t.Fatal("init accepted case-shadowed config keys")
	}
	if _, err := a.init(t.Context(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"future_setting":1}`, f.srv.URL)),
			Secrets: map[string]string{"api_token": testToken},
		},
	}, nil); err != nil {
		t.Fatalf("init rejected forward-compatible config: %v", err)
	}

	// Remote API responses: reject null, arrays, trailing tokens, duplicate/shadowed keys.
	for _, badBody := range []string{
		`null`,
		`[]`,
		`"ok"`,
		`{"count":0,"results":[]}{}`,
		`{"count":0,"count":1,"results":[]}`,
		`{"count":0,"COUNT":1,"results":[]}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, badBody)
		}))
		err := newClient(srv.URL, testToken).get(t.Context(), "/api/documents/", nil, &page[document]{})
		srv.Close()
		if err == nil {
			t.Fatalf("API get accepted malformed JSON body %s", badBody)
		}
	}

	// UI pageState decoding: reject null, unknown fields, duplicates, case shadowing, out-of-range page, invalid mode, detail id 0.
	for _, badState := range []string{
		`null`,
		`[]`,
		`{"m":"detail","i":0}`,
		`{"m":"evil"}`,
		`{"p":100001}`,
		`{"p":-1}`,
		`{"i":-5}`,
		`{"unknown":1}`,
		`{"p":1,"p":2}`,
		`{"p":1,"P":2}`,
		`{"p":1}}`,
		`{"q":"bad\u202equery"}`,
		`{"q":"` + strings.Repeat("a", wire.StateMost) + `"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: badState}}); err == nil {
			t.Fatalf("readState accepted invalid state %q", badState)
		}
	}
}

func TestPaginationBoundsNamedNextAndDocumentIDMatch(t *testing.T) {
	// 1. Empty pages must stop after 1 request (zero progress).
	var emptyHits atomic.Int32
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := emptyHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"count":99999,"next":"https://paperless.example.com/api/documents/?page=%d","results":[]}`, n+1)
	}))
	t.Cleanup(emptySrv.Close)
	aEmpty := &app{client: newClient(emptySrv.URL, testToken)}
	v, err := aEmpty.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Page: 100})
	if err != nil || wire.CheckView(v) != nil {
		t.Fatalf("empty pagination page failed: %v", err)
	}
	if got := emptyHits.Load(); got != 1 {
		t.Fatalf("empty pagination made %d requests, want 1", got)
	}
	if v.Sections[0].More != nil {
		t.Fatal("empty pagination unexpectedly offered Load more")
	}

	// 2. Sparse 1-item pages must stop at maxCollectPages (20) and clear HasMore.
	var sparseHits atomic.Int32
	sparseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := sparseHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"count":500,"next":"https://paperless.example.com/api/documents/?page=%d","results":[{"id":%d,"title":"Doc %d","created":"2026-01-01","page_count":1}]}`, n+1, n, n)
	}))
	t.Cleanup(sparseSrv.Close)
	aSparse := &app{client: newClient(sparseSrv.URL, testToken)}
	v, err = aSparse.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Page: 100})
	if err != nil || wire.CheckView(v) != nil {
		t.Fatalf("sparse pagination failed: %v", err)
	}
	if got := sparseHits.Load(); got != maxCollectPages {
		t.Fatalf("sparse pagination made %d requests, want %d", got, maxCollectPages)
	}
	if v.Sections[0].More != nil {
		t.Fatal("capped sparse pagination still offered Load more")
	}

	// 3. named() (tags/correspondents) must validate next links and reject stalled/malformed/duplicate/out-of-range links.
	for _, tc := range []struct {
		name string
		next string
	}{
		{"empty_next", `""`},
		{"stalled_page", `"https://paperless.example.com/api/tags/?page=1"`},
		{"backward_page", `"https://paperless.example.com/api/tags/?page=0"`},
		{"duplicate_page_param", `"https://paperless.example.com/api/tags/?page=2&page=1"`},
		{"semicolon_query", `"https://paperless.example.com/api/tags/?page=2;foo=1"`},
		{"exceeds_max_page", `"https://paperless.example.com/api/tags/?page=100001"`},
		{"missing_page_param", `"https://paperless.example.com/api/tags/?page_size=100"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"count":10,"next":%s,"results":[{"id":1,"name":"Receipts","document_count":1}]}`, tc.next)
			}))
			a := &app{client: newClient(srv.URL, testToken)}
			_, err := a.callTool(t.Context(), "paperless_tags", json.RawMessage(`{}`))
			srv.Close()
			if err == nil {
				t.Fatalf("paperless_tags accepted bad next link %s", tc.next)
			}
		})
	}

	// Valid jumping next page in tags must report the validated page number rather than blind page+1.
	jumpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/tags/":
			fmt.Fprint(w, `{"count":200,"next":"https://paperless.example.com/api/tags/?page=3&page_size=100","results":[{"id":1,"name":"Receipts","document_count":5}]}`)
		case "/api/documents/42/":
			fmt.Fprint(w, `{"id":99,"title":"Wrong document"}`)
		case "/api/documents/43/":
			fmt.Fprint(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(jumpSrv.Close)
	aJump := &app{client: newClient(jumpSrv.URL, testToken)}
	text, err := aJump.callTool(t.Context(), "paperless_tags", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(text, "Next page: 3\n") {
		t.Fatalf("paperless_tags jump page = %q, err = %v", text, err)
	}
	if _, err := aJump.callTool(t.Context(), "paperless_document", json.RawMessage(`{"document_id":42}`)); err == nil {
		t.Fatal("paperless_document accepted mismatched document ID")
	}
	if _, err := aJump.callTool(t.Context(), "paperless_document", json.RawMessage(`{"document_id":43}`)); err == nil {
		t.Fatal("paperless_document accepted empty document object (ID 0)")
	}
}

func TestPlainTextClipTextBiDiSanitizationAndUIActions(t *testing.T) {
	// clipText edge cases including limit <= 0 and invalid UTF-8.
	if got := clipText("abc", 0); got != "" {
		t.Fatalf("clipText(abc, 0) = %q, want empty", got)
	}
	if got := clipText("abc", -5); got != "" {
		t.Fatalf("clipText(abc, -5) = %q, want empty", got)
	}
	if got := clipText("abc", 1); got != "…" {
		t.Fatalf("clipText(abc, 1) = %q, want ellipsis", got)
	}
	if got := clipText("中文😀测试", 3); !utf8.ValidString(got) || utf8.RuneCountInString(got) != 3 || got != "中文…" {
		t.Fatalf("clipText multi-byte = %q", got)
	}
	if got := clipText("bad\xffutf8", 20); !utf8.ValidString(got) {
		t.Fatalf("clipText produced invalid UTF-8: %q", got)
	}

	// plainText strips BiDi/control characters and stays linear on deeply nested HTML.
	if got := plainText("safe &#x202e; <SCRIPT>evil()</SCRIPT><SVG>bad</SVG> \x1b[31mok"); got != "safe [31mok" || strings.ContainsRune(got, '\u202e') || strings.ContainsRune(got, '\x1b') {
		t.Fatalf("plainText sanitization = %q", got)
	}
	// plainText stays linear on deeply nested HTML (within html.Parse's depth limit) and fails safely beyond it.
	nested := strings.Repeat("<b>", 400) + strings.Repeat("hello ", 8000) + strings.Repeat("</b>", 400)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	gotNested := plainText(nested)
	runtime.ReadMemStats(&after)
	if !strings.HasPrefix(gotNested, "hello hello") || !utf8.ValidString(gotNested) {
		t.Fatalf("nested plainText unexpected output len=%d", len(gotNested))
	}
	// Quadratic string-returning walk allocated ~20 MiB on 400-deep 48 KiB HTML; linear traversal stays well under 5 MiB.
	if allocDelta := after.TotalAlloc - before.TotalAlloc; allocDelta > 5<<20 {
		t.Fatalf("plainText allocated %d bytes on 400-deep HTML (expected linear < 5 MiB)", allocDelta)
	}
	if gotTooDeep := plainText(strings.Repeat("<b>", 4000) + "deep"); !utf8.ValidString(gotTooDeep) {
		t.Fatalf("over-deep plainText returned invalid UTF-8")
	}
	// Cutting an oversized multi-byte highlight with an earlier invalid UTF-8 byte stays O(1) and valid UTF-8.
	longMultiByte := "\xff" + strings.Repeat("字", maxPlainTextBytes/3+100)
	if gotLong := plainText(longMultiByte); !utf8.ValidString(gotLong) || len(gotLong) == 0 {
		t.Fatalf("oversized multi-byte plainText failed: len=%d valid=%v", len(gotLong), utf8.ValidString(gotLong))
	}

	// Untrusted document metadata with BiDi, control chars, newlines, >100 tags, >100 notes, and BiDi-only title.
	manyTags := make([]int64, 150)
	for i := range manyTags {
		manyTags[i] = int64(i + 1)
	}
	manyNotes := make([]note, 120)
	for i := range manyNotes {
		manyNotes[i] = note{
			ID:      int64(i + 1),
			Note:    fmt.Sprintf("Note %d\u202e\x1b", i+1),
			Created: "2026-01-01\nFakeHeader",
		}
		manyNotes[i].User.Username = "alice\u202e\nEvil"
	}
	advDoc := document{
		ID:               42,
		Title:            "Invoice\nDocument #99: Fake\u202e",
		Content:          "OCR line 1\r\nOCR \u202e\x00line 2\x1b[31m",
		Created:          "2026-01-01\nInjected",
		Modified:         "2026-01-02\rInjected",
		OriginalFileName: "invoice_\u202efdp.exe\n",
		MIMEType:         "application/pdf\u2066\x00",
		PageCount:        -3,
		Tags:             manyTags,
		Notes:            manyNotes,
	}
	advDoc.SearchHit.Highlights = "match &#x202e; excerpt"

	bidiOnlyDoc := document{
		ID:        43,
		Title:     "\u202e\x00\x07",
		Created:   "2026-01-01",
		PageCount: 1,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/documents/":
			_ = json.NewEncoder(w).Encode(page[document]{Count: -5, Results: []document{bidiOnlyDoc, advDoc}})
		case "/api/documents/42/":
			_ = json.NewEncoder(w).Encode(advDoc)
		case "/api/tags/":
			_ = json.NewEncoder(w).Encode(page[namedObject]{Count: 1, Results: []namedObject{{ID: 1, Name: "Tag\u202e\nEvil", DocumentCount: -2}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken)}

	// Tool output must be sanitized and bounded.
	docText, err := a.callTool(t.Context(), "paperless_document", json.RawMessage(`{"document_id":42}`))
	if err != nil {
		t.Fatalf("paperless_document: %v", err)
	}
	for _, forbidden := range []string{"\u202e", "\u2066", "\x00", "\x1b", "Document #42: Invoice\nDocument #99:", "Created: 2026-01-01\nInjected"} {
		if strings.Contains(docText, forbidden) {
			t.Fatalf("paperless_document retained forbidden substring %q in:\n%s", forbidden, docText)
		}
	}
	if !strings.Contains(docText, "+50 more") || !strings.Contains(docText, "20 additional notes omitted") {
		t.Fatalf("paperless_document did not cap tags/notes cleanly:\n%s", docText)
	}

	// Declarative UI views must pass wire.CheckView and contain no BiDi/control runes.
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	for _, st := range []pageState{{}, {Mode: "detail", DocumentID: 42}, {Mode: "tags"}} {
		v, err := a.page(t.Context(), req, st)
		if err != nil {
			t.Fatalf("page(%+v) error: %v", st, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("page(%+v) failed CheckView: %v", st, err)
		}
		encoded, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range string(encoded) {
			if isBiDiControl(r) {
				t.Fatalf("page(%+v) view leaked BiDi rune U+%04X", st, r)
			}
		}
	}

	// Action state transitions: search trims before clipping and resets stale Mode/DocumentID; more rejects > maxPageNumber and resets Mode.
	padded := "   " + strings.Repeat("a", maxQueryChars) + "   "
	res, err := a.action(t.Context(), &ext.UIRequest{
		UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			Action:    "search",
			State:     ext.EncodeState(pageState{Mode: "detail", DocumentID: 42}),
			Values:    map[string]string{"q": padded},
		},
	})
	if err != nil || res == nil || res.View == nil || wire.CheckView(res.View) != nil {
		t.Fatalf("search action failed: %+v, %v", res, err)
	}
	var decodedSt pageState
	if err := json.Unmarshal([]byte(res.View.State), &decodedSt); err != nil {
		t.Fatal(err)
	}
	if decodedSt.Mode != "" || decodedSt.DocumentID != 0 || decodedSt.Query != strings.Repeat("a", maxQueryChars) {
		t.Fatalf("unexpected search state: %+v", decodedSt)
	}
	if res, err := a.action(t.Context(), &ext.UIRequest{
		UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "more", Values: map[string]string{"page": "100001"}},
	}); err == nil || res != nil {
		t.Fatalf("more action accepted page=100001: res=%+v err=%v", res, err)
	}
}

func TestPaginationContinuesPastFilteredPagesAndRemainsBounded(t *testing.T) {
	t.Run("duplicate_only_middle_page", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("page") {
			case "1":
				fmt.Fprint(w, `{"count":2,"next":"https://paperless.example.com/api/documents/?page=2","results":[{"id":1,"title":"Invoice 1","created":"2026-01-01","page_count":1}]}`)
			case "2":
				fmt.Fprint(w, `{"count":2,"next":"https://paperless.example.com/api/documents/?page=3","results":[{"id":1,"title":"Invoice 1","created":"2026-01-01","page_count":1}]}`)
			case "3":
				fmt.Fprint(w, `{"count":2,"next":null,"results":[{"id":2,"title":"Receipt 2","created":"2026-01-02","page_count":1}]}`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken)}
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

		v2, err := a.page(t.Context(), req, pageState{Page: 2})
		if err != nil || wire.CheckView(v2) != nil {
			t.Fatalf("page 2 failed: err=%v check=%v", err, wire.CheckView(v2))
		}
		if keys := rowKeys(v2.Sections[0]); len(keys) != 1 || keys[0] != "document-1" {
			t.Fatalf("page 2 rows = %v, want [document-1]", keys)
		}
		if v2.Sections[0].More == nil || v2.Sections[0].More.Action.Values["page"] != "3" {
			t.Fatalf("page 2 after duplicate-only page must still offer Load more -> page 3, got %+v", v2.Sections[0].More)
		}

		res3, err := a.action(t.Context(), &ext.UIRequest{
			UIParams: wire.UIParams{
				Locale:    "en",
				UIVersion: 6,
				Action:    "more",
				State:     v2.State,
				Values:    v2.Sections[0].More.Action.Values,
			},
		})
		if err != nil || res3 == nil || res3.View == nil || wire.CheckView(res3.View) != nil {
			t.Fatalf("more -> page 3 failed: res=%+v err=%v", res3, err)
		}
		if keys := rowKeys(res3.View.Sections[0]); len(keys) != 2 || keys[0] != "document-1" || keys[1] != "document-2" {
			t.Fatalf("page 3 rows = %v, want [document-1 document-2]", keys)
		}
		if res3.View.Sections[0].More != nil {
			t.Fatalf("final page 3 unexpectedly offered Load more: %+v", res3.View.Sections[0].More)
		}
	})

	t.Run("sanitized_empty_title_page_before_valid_page", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("page") {
			case "1":
				_ = json.NewEncoder(w).Encode(page[document]{
					Count: 4,
					Next:  ptrString("https://paperless.example.com/api/documents/?page=2"),
					Results: []document{
						{ID: 10, Title: "\u202e\x00\x07", Created: "2026-01-01", PageCount: 1},
						{ID: 11, Title: "   \t\n  ", Created: "2026-01-01", PageCount: 1},
					},
				})
			case "2":
				_ = json.NewEncoder(w).Encode(page[document]{
					Count: 4,
					Next:  ptrString("https://paperless.example.com/api/documents/?page=3"),
					Results: []document{
						{ID: 12, Title: "Tax Return", Created: "2026-01-02", PageCount: 2},
					},
				})
			case "3":
				_ = json.NewEncoder(w).Encode(page[document]{
					Count: 4,
					Next:  nil,
					Results: []document{
						{ID: 13, Title: "Utility Bill", Created: "2026-01-03", PageCount: 1},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken)}
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

		v1, err := a.page(t.Context(), req, pageState{Page: 1})
		if err != nil || wire.CheckView(v1) != nil {
			t.Fatalf("page 1 failed: err=%v check=%v", err, wire.CheckView(v1))
		}
		if keys := rowKeys(v1.Sections[0]); len(keys) != 1 || keys[0] != "document-12" {
			t.Fatalf("page 1 after filtered-only page should advance to render [document-12], got %v", keys)
		}
		if v1.Sections[0].More == nil || v1.Sections[0].More.Action.Values["page"] != "3" {
			t.Fatalf("page 1 after advancing to page 2 must offer Load more -> page 3, got %+v", v1.Sections[0].More)
		}

		res3, err := a.action(t.Context(), &ext.UIRequest{
			UIParams: wire.UIParams{
				Locale:    "en",
				UIVersion: 6,
				Action:    "more",
				State:     v1.State,
				Values:    v1.Sections[0].More.Action.Values,
			},
		})
		if err != nil || res3 == nil || res3.View == nil || wire.CheckView(res3.View) != nil {
			t.Fatalf("more -> page 3 failed: res=%+v err=%v", res3, err)
		}
		if keys := rowKeys(res3.View.Sections[0]); len(keys) != 2 || keys[0] != "document-12" || keys[1] != "document-13" {
			t.Fatalf("page 3 rows = %v, want [document-12 document-13]", keys)
		}
		if res3.View.Sections[0].More != nil {
			t.Fatalf("final page 3 unexpectedly offered Load more: %+v", res3.View.Sections[0].More)
		}
	})

	t.Run("all_filtered_pages_capped_at_maxCollectPages", func(t *testing.T) {
		for _, startPage := range []int{1, 100} {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(page[document]{
					Count: 500,
					Next:  ptrString(fmt.Sprintf("https://paperless.example.com/api/documents/?page=%d", n+1)),
					Results: []document{
						{ID: int64(n), Title: "\u202e\x00", Created: "2026-01-01", PageCount: 1},
					},
				})
			}))
			a := &app{client: newClient(srv.URL, testToken)}
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Page: startPage})
			srv.Close()
			if err != nil || wire.CheckView(v) != nil {
				t.Fatalf("startPage=%d filtered cap failed: err=%v check=%v", startPage, err, wire.CheckView(v))
			}
			if got := hits.Load(); got != maxCollectPages {
				t.Fatalf("startPage=%d all-filtered pagination made %d requests, want %d", startPage, got, maxCollectPages)
			}
			if v.Sections[0].More != nil {
				t.Fatalf("startPage=%d capped filtered pagination still offered Load more: %+v", startPage, v.Sections[0].More)
			}
		}
	})

	t.Run("truly_empty_results_stops_immediately", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("page") {
			case "1":
				fmt.Fprint(w, `{"count":10,"next":"https://paperless.example.com/api/documents/?page=2","results":[{"id":1,"title":"Valid","created":"2026-01-01","page_count":1}]}`)
			default:
				fmt.Fprint(w, `{"count":10,"next":"https://paperless.example.com/api/documents/?page=3","results":[]}`)
			}
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken)}
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Page: 10})
		if err != nil || wire.CheckView(v) != nil {
			t.Fatalf("empty page stop failed: err=%v check=%v", err, wire.CheckView(v))
		}
		if got := hits.Load(); got != 2 {
			t.Fatalf("empty page stop made %d requests, want 2", got)
		}
		if keys := rowKeys(v.Sections[0]); len(keys) != 1 || keys[0] != "document-1" {
			t.Fatalf("rows = %v, want [document-1]", keys)
		}
		if v.Sections[0].More != nil {
			t.Fatalf("empty page stop still offered Load more: %+v", v.Sections[0].More)
		}
	})
}

func ptrString(s string) *string { return &s }

func TestCollectionEndpoint404MarksHealthErrorWhileDocument404DoesNot(t *testing.T) {
	var failCollections atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if failCollections.Load() && (r.URL.Path == "/api/documents/" || r.URL.Path == "/api/tags/" || r.URL.Path == "/api/correspondents/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.URL.Path {
		case "/api/documents/":
			_ = json.NewEncoder(w).Encode(page[document]{Count: 1, Results: []document{sampleDocument()}})
		case "/api/documents/9999/":
			w.WriteHeader(http.StatusNotFound)
		case "/api/documents/500/":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	// Verify each collection endpoint returning 404 transitions an active healthy connector to error.
	cases := []struct {
		name string
		call func(*app) error
	}{
		{"tool_search_404", func(a *app) error {
			_, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"receipt"}`))
			return err
		}},
		{"tool_tags_404", func(a *app) error {
			_, err := a.callTool(t.Context(), "paperless_tags", json.RawMessage(`{}`))
			return err
		}},
		{"tool_correspondents_404", func(a *app) error {
			_, err := a.callTool(t.Context(), "paperless_correspondents", json.RawMessage(`{}`))
			return err
		}},
		{"ui_documents_404", func(a *app) error {
			_, err := a.page(t.Context(), req, pageState{Page: 1})
			return err
		}},
		{"ui_tags_404", func(a *app) error {
			_, err := a.page(t.Context(), req, pageState{Mode: "tags"})
			return err
		}},
		{"ui_correspondents_404", func(a *app) error {
			_, err := a.page(t.Context(), req, pageState{Mode: "correspondents"})
			return err
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{client: newClient(srv.URL, testToken)}
			failCollections.Store(false)
			if _, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"ok"}`)); err != nil {
				t.Fatalf("baseline sync failed: %v", err)
			}
			if st := a.status(); st["state"] != "ok" || st["last_sync"] == nil {
				t.Fatalf("expected healthy baseline, got %+v", st)
			}

			failCollections.Store(true)
			err := tc.call(a)
			if err == nil {
				t.Fatal("expected 404 error from missing collection endpoint")
			}
			st := a.status()
			if st["state"] != "error" {
				t.Fatalf("collection 404 left connector status %+v, want state=error", st)
			}
			if !errors.Is(err, errEndpointNotFound) || errors.Is(err, errNotFound) {
				t.Fatalf("collection 404 err = %v, want errEndpointNotFound", err)
			}
			errMsg, _ := st["error"].(string)
			if errMsg == "" || strings.Contains(errMsg, "that document") {
				t.Fatalf("unexpected status error for collection 404: %q", errMsg)
			}
		})
	}

	// Non-document recorder must never suppress errNotFound even if passed directly.
	t.Run("non_document_recorder_does_not_suppress_not_found", func(t *testing.T) {
		a := &app{client: newClient(srv.URL, testToken)}
		_, gen := a.snapshot()
		a.record(t.Context(), gen, errNotFound)
		if st := a.status(); st["state"] != "error" {
			t.Fatalf("record(errNotFound) left status %+v, want state=error", st)
		}
	})

	// Single-document 404 via tool or detail view must stay healthy, while single-document 500 must mark error.
	t.Run("single_document_404_ignored_and_500_recorded", func(t *testing.T) {
		failCollections.Store(false)
		a := &app{client: newClient(srv.URL, testToken)}
		if _, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"ok"}`)); err != nil {
			t.Fatalf("baseline sync failed: %v", err)
		}
		if _, err := a.callTool(t.Context(), "paperless_document", json.RawMessage(`{"document_id":9999}`)); !errors.Is(err, errNotFound) {
			t.Fatalf("tool document 404 err = %v, want errNotFound", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("tool document 404 polluted status: %+v", st)
		}
		if _, err := a.page(t.Context(), req, pageState{Mode: "detail", DocumentID: 9999}); !errors.Is(err, errNotFound) {
			t.Fatalf("detail view 404 err = %v, want errNotFound", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("detail view 404 polluted status: %+v", st)
		}
		if _, err := a.page(t.Context(), req, pageState{Mode: "detail", DocumentID: 500}); err == nil {
			t.Fatal("expected HTTP 500 on detail view")
		}
		if st := a.status(); st["state"] != "error" {
			t.Fatalf("detail view 500 did not mark error: %+v", st)
		}
	})
}

func TestDRFInvalidPage404DoesNotPoisonHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/documents/":
			switch r.URL.Query().Get("page") {
			case "1":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(page[document]{
					Count:   25,
					Next:    ptrString("https://paperless.example.com/api/documents/?page=2"),
					Results: []document{sampleDocument()},
				})
			case "2":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"detail":"Invalid page."}`)
			case "3":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"detail":"  INVALID PAGE  ","code":"not_found"}`)
			case "4":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"detail":"Not found."}`)
			case "5":
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `<html><body>404 Not Found</body></html>`)
			case "6":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, strings.Repeat(" ", 4<<10)+`{"detail":"Invalid page."}`)
			case "7":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"detail":"Invalid page.","DETAIL":"Not found."}`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api/tags/":
			if r.URL.Query().Get("page") == "99" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"detail":"Invalid page."}`)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/api/correspondents/":
			if r.URL.Query().Get("page") == "99" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"detail":"invalid page."}`)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/api/documents/9999/":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"detail":"Invalid page."}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	// 1. Out-of-range DRF pagination 404 across search, tags, correspondents, and UI list must not poison health or blame instance URL.
	for _, tc := range []struct {
		name string
		call func(*app) error
	}{
		{"tool_search_drf_invalid_page", func(a *app) error {
			_, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"receipt","page":2}`))
			return err
		}},
		{"tool_search_drf_case_and_extra_field", func(a *app) error {
			_, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"receipt","page":3}`))
			return err
		}},
		{"tool_tags_drf_invalid_page", func(a *app) error {
			_, err := a.callTool(t.Context(), "paperless_tags", json.RawMessage(`{"page":99}`))
			return err
		}},
		{"tool_correspondents_drf_invalid_page", func(a *app) error {
			_, err := a.callTool(t.Context(), "paperless_correspondents", json.RawMessage(`{"page":99}`))
			return err
		}},
		{"ui_documents_stale_page_drf_404", func(a *app) error {
			_, err := a.page(t.Context(), req, pageState{Page: 2})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{client: newClient(srv.URL, testToken)}
			if _, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"ok","page":1}`)); err != nil {
				t.Fatalf("baseline sync failed: %v", err)
			}
			err := tc.call(a)
			if !errors.Is(err, errPageNotFound) {
				t.Fatalf("DRF invalid-page 404 err = %v, want errPageNotFound", err)
			}
			if errors.Is(err, errEndpointNotFound) || strings.Contains(err.Error(), "instance URL") {
				t.Fatalf("DRF invalid-page 404 misclassified as missing route: %v", err)
			}
			if st := a.status(); st["state"] != "ok" || st["error"] != nil {
				t.Fatalf("DRF invalid-page 404 poisoned connector status: %+v", st)
			}
		})
	}

	// 2. Non-pagination 404s (DRF "Not found.", proxy HTML 404, oversized >4 KiB body, shadowed keys) must still record errEndpointNotFound health errors.
	for _, tc := range []struct {
		name string
		page int
	}{
		{"drf_generic_not_found", 4},
		{"reverse_proxy_html_404", 5},
		{"oversized_404_body", 6},
		{"case_shadowed_json_404", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{client: newClient(srv.URL, testToken)}
			if _, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"ok","page":1}`)); err != nil {
				t.Fatalf("baseline sync failed: %v", err)
			}
			_, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(fmt.Sprintf(`{"query":"receipt","page":%d}`, tc.page)))
			if !errors.Is(err, errEndpointNotFound) {
				t.Fatalf("missing-route 404 err = %v, want errEndpointNotFound", err)
			}
			if st := a.status(); st["state"] != "error" {
				t.Fatalf("missing-route 404 did not record health error: %+v", st)
			}
		})
	}

	// 3. Single-document 404 remains errNotFound and ignored by health even if body mimics DRF invalid-page text.
	t.Run("single_document_404_stays_errNotFound", func(t *testing.T) {
		a := &app{client: newClient(srv.URL, testToken)}
		if _, err := a.callTool(t.Context(), "paperless_search", json.RawMessage(`{"query":"ok","page":1}`)); err != nil {
			t.Fatalf("baseline sync failed: %v", err)
		}
		if _, err := a.callTool(t.Context(), "paperless_document", json.RawMessage(`{"document_id":9999}`)); !errors.Is(err, errNotFound) {
			t.Fatalf("single-document 404 err = %v, want errNotFound", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("single-document 404 polluted status: %+v", st)
		}
	})
}
