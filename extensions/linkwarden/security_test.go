package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// normalizedLinkwardenServer serves the API with or without the /api/v1 prefix
// that instanceURL appends.
func normalizedLinkwardenServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/v1")
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestReadRejectsEmptyBodyAndWriteAcceptsEmpty(t *testing.T) {
	var mu sync.Mutex
	archiveStatus := 0
	srv := normalizedLinkwardenServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/collections":
			w.WriteHeader(http.StatusOK) // empty 200 body for a read
		case r.URL.Path == "/links/101/archive":
			mu.Lock()
			archiveStatus++
			n := archiveStatus
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(http.StatusOK) // empty body for a write
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	c := newClient(srv.URL, testKey)
	if _, err := c.collections(context.Background()); err == nil {
		t.Fatal("read accepted an empty 200 response")
	}
	if err := c.archive(context.Background(), 101); err != nil {
		t.Fatalf("write rejected empty 200: %v", err)
	}
	if err := c.archive(context.Background(), 101); err != nil {
		t.Fatalf("write rejected 204: %v", err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	targetHit := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHit = true
		fmt.Fprint(w, `{"response":[]}`)
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer srv.Close()
	c := newClient(srv.URL, testKey)
	if _, err := c.collections(context.Background()); err == nil {
		t.Fatal("followed a redirect instead of failing closed")
	}
	if targetHit {
		t.Fatal("redirect target was requested")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNetworkErrorRedactsProxyAndSecret(t *testing.T) {
	c := newClient("https://linkwarden.example.com", "secret-token")
	c.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("Get \"https://x/\": proxyconnect http://proxyuser:proxypass@proxy.example:8080")
	})}
	_, err := c.collections(context.Background())
	if err == nil {
		t.Fatal("expected transport error")
	}
	msg := err.Error()
	if strings.Contains(msg, "proxypass") || strings.Contains(msg, "proxyuser") {
		t.Fatalf("proxy userinfo leaked: %s", msg)
	}

	// U+023A changes byte length under Unicode case folding; byte-wise scanning
	// must not slice at shifted offsets or panic.
	weird := "Prefix Ⱥ http://u:pw@proxy.example:8080/end suffix"
	out := redactNetworkError(weird, "secret-token")
	if strings.Contains(out, "pw") || strings.Contains(out, "u:") {
		t.Fatalf("redaction failed around non-ASCII fold: %q", out)
	}
	if !strings.Contains(out, "http://[REDACTED]@proxy.example:8080/end") {
		t.Fatalf("unexpected redaction output: %q", out)
	}
}

func TestInstanceURLRejectsControlAndInvalidAddress(t *testing.T) {
	for _, raw := range []string{
		"https://example.com/\npath",
		"https://example.com/a b",
		"https://example.com\\path",
		"https://example.com:bad",
		"https://0.0.0.0",
		"https://169.254.1.1",
		"http://linkwarden.example.com",
	} {
		if _, err := instanceURL(raw); err == nil {
			t.Fatalf("accepted invalid instance URL %q", raw)
		}
	}
	for _, raw := range []string{
		"https://linkwarden.example.com",
		"http://127.0.0.1:3000",
		"http://localhost:3000",
		"https://8.8.8.8",
	} {
		if _, err := instanceURL(raw); err != nil {
			t.Fatalf("rejected valid self-hosted URL %q: %v", raw, err)
		}
	}
}

func testInitParams(t *testing.T, cfg, dir string) *ext.Init {
	t.Helper()
	in := &ext.Init{}
	in.InitializeParams.Config = []byte(cfg)
	in.Secrets = map[string]string{"api_key": testKey}
	in.Extension = &wire.ExtensionInfo{DataDir: dir}
	return in
}

func TestInitClearsClientOnRemovalAndBadConfig(t *testing.T) {
	dir := t.TempDir()
	srv := normalizedLinkwardenServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/collections":
			fmt.Fprint(w, `{"response":[]}`)
		case "/search":
			fmt.Fprint(w, `{"data":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	a := newApp()
	if _, err := a.init(context.Background(), testInitParams(t, fmt.Sprintf(`{"instance_url":%q}`, srv.URL), dir), nil); err != nil {
		t.Fatal(err)
	}
	if a.status()["state"] == "not_configured" {
		t.Fatal("configured instance reported as not configured")
	}

	empty := &ext.Init{}
	empty.InitializeParams.Config = []byte(`{}`)
	empty.Extension = &wire.ExtensionInfo{DataDir: dir}
	if _, err := a.init(context.Background(), empty, nil); err != nil {
		t.Fatal(err)
	}
	if a.status()["state"] != "not_configured" {
		t.Fatalf("stale credential survived removal: %v", a.status())
	}
	if _, err := a.callTool(context.Background(), "linkwarden_collections", nil); err == nil {
		t.Fatal("collections call succeeded after credential removal")
	}

	// Reconfigure, then send an invalid URL: old credential must not survive.
	a2 := newApp()
	if _, err := a2.init(context.Background(), testInitParams(t, fmt.Sprintf(`{"instance_url":%q}`, srv.URL), dir), nil); err != nil {
		t.Fatal(err)
	}
	bad := testInitParams(t, `{"instance_url":"http://linkwarden.example.com"}`, dir)
	if _, err := a2.init(context.Background(), bad, nil); err == nil {
		t.Fatal("invalid URL config accepted")
	}
	if a2.status()["state"] != "not_configured" {
		t.Fatalf("invalid URL left old client configured: %v", a2.status())
	}
}

func TestTypedNilHubNotBoxed(t *testing.T) {
	var h *ext.Hub
	if toHubNotifier(h) != nil {
		t.Fatal("typed-nil *ext.Hub was stored as a non-nil interface")
	}
}

// TestSnapshotConcurrentInitAndRead runs the page and status paths concurrently
// with reconfiguration under -race.
func TestSnapshotConcurrentInitAndRead(t *testing.T) {
	dir := t.TempDir()
	srv := normalizedLinkwardenServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			fmt.Fprint(w, `{"data":{"links":[],"nextCursor":null}}`)
		case "/collections":
			fmt.Fprint(w, `{"response":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	a := newApp()
	ctx := t.Context()
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for range 20 {
				if i%2 == 0 {
					in := testInitParams(t, fmt.Sprintf(`{"instance_url":%q}`, srv.URL), dir)
					_, _ = a.init(ctx, in, nil)
				} else {
					empty := &ext.Init{}
					empty.InitializeParams.Config = []byte(`{}`)
					empty.Extension = &wire.ExtensionInfo{DataDir: dir}
					_, _ = a.init(ctx, empty, nil)
				}
			}
		}(0)
	}
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
			for range 20 {
				_ = a.status()
				_, _ = a.page(ctx, req, pageState{Mode: "list"})
			}
		}()
	}
	wg.Wait()
}

// TestCanceledReadDoesNotPolluteLastErr proves a canceled transport returns
// context.Canceled and record() skips it, so status() keeps no error.
func TestCanceledReadDoesNotPolluteLastErr(t *testing.T) {
	entered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	a := &app{client: newClient(srv.URL, testKey), receipts: newWriteStore("")}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, derr := a.callTool(ctx, "linkwarden_collections", nil)
		errCh <- derr
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("read never reached the server")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("read error=%v want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled read did not return")
	}
	if _, ok := a.status()["error"]; ok {
		t.Fatalf("canceled request polluted status error: %v", a.status())
	}
}

// TestCanceledBodyReadPropagatesCanceled covers the io.ReadAll branch: the
// server sends headers and a partial body, then the caller cancels while the
// body is still open.
func TestCanceledBodyReadPropagatesCanceled(t *testing.T) {
	flushed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"response":[`)
		w.(http.Flusher).Flush()
		close(flushed)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	c := newClient(srv.URL, testKey)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, derr := c.collections(ctx)
		errCh <- derr
	}()
	select {
	case <-flushed:
	case <-time.After(5 * time.Second):
		t.Fatal("server never flushed a partial body")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("body read error=%v want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled body read did not return")
	}
}

func TestRead204FailsClosedButWrite204Allowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/collections":
			w.WriteHeader(http.StatusNoContent)
		case "/links/101/archive":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	c := newClient(srv.URL, testKey)
	if _, err := c.collections(context.Background()); err == nil {
		t.Fatal("read endpoint 204 must fail closed instead of returning an empty zero value")
	}
	if err := c.archive(context.Background(), 101); err != nil {
		t.Fatalf("write endpoint with out==nil must still accept 204: %v", err)
	}
}
