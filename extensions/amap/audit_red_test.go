package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func auditInitParams(key, dataDir string) *ext.Init {
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets:   map[string]string{keySecret: key},
		Config:    json.RawMessage(`{}`),
		Extension: &wire.ExtensionInfo{ID: connectorID, DataDir: dataDir},
	}}
}

func TestAuditSettingsRejectsUnsafeKeyBytes(t *testing.T) {
	f := newFake(t)
	a := &app{logf: t.Logf, tune: tuneFor(f, newClock())}
	h := startWithKey(t, a, "")

	keys := []string{
		"0123456789abcdef\x000123456789abcdef",
		"0123456789abcdef\u202e0123456789abcdef",
		"0123456789abcdef\u061c0123456789abcdef",
		"0123456789abcdef\u00a00123456789abcdef",
	}
	for _, key := range keys {
		var res struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := h.Call("settings.check", map[string]any{
			"secrets": map[string]string{keySecret: key},
		}, &res); err != nil {
			t.Fatalf("settings.check: %v", err)
		}
		if res.OK {
			t.Errorf("unsafe key %q was accepted", key)
		}
	}
	if n := f.count(""); n != 0 {
		t.Fatalf("unsafe keys reached AMap %d times", n)
	}
}

func TestAuditConfigRejectsAmbiguousOrUnknownKeys(t *testing.T) {
	raws := []string{
		`{"home":"天安门","unknown":1}`,
		`{"home":"a","home":"b"}`,
		`{"home":"a"}{"home":"b"}`,
		`{"places":["x"],"places":["y"]}`,
		"{\"home\":\"a\"\xff}",
	}
	for _, raw := range raws {
		if err := validatePlaceConfigRaw(json.RawMessage(raw)); err == nil {
			t.Errorf("invalid config accepted: %s", raw)
		}
	}
}

func TestAuditToolArgsRejectUnknownDuplicateAndControl(t *testing.T) {
	f := newFake(t)
	a, _ := testApp(t, f)
	raws := []string{
		`{"keywords":"天安门","unknown":1}`,
		`{"keywords":"天安门","keywords":"西单"}`,
		`{"keywords":"天安门\x00"}`,
		`{"keywords":"天安门\u202e"}`,
		`{"keywords":"天安门\u061c"}`,
	}
	for _, raw := range raws {
		if _, err := a.callTool(context.Background(), "amap_search", []byte(raw)); err == nil {
			t.Errorf("invalid arguments accepted: %s", raw)
		}
	}
}

func TestAuditLegacyPlacesRejectSymlinkAndOversize(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, mustJSON(t, storedPlaces{Places: []fixedPlace{{Name: "机场", Target: "首都机场"}}}), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "places.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if got := readUIPlaces(link, nil); len(got) != 0 {
		t.Fatalf("symlinked places file was read: %+v", got)
	}

	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	realFile := filepath.Join(realDir, "places.json")
	if err := os.WriteFile(realFile, mustJSON(t, storedPlaces{Places: []fixedPlace{{Name: "机场"}}}), 0o600); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(dir, "link-dir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if got := readUIPlaces(filepath.Join(linkDir, "places.json"), nil); len(got) != 0 {
		t.Fatalf("symlinked parent directory was read: %+v", got)
	}

	big := filepath.Join(dir, "big.json")
	bigBody := `{"places":[{"name":"` + strings.Repeat("x", 2<<20) + `"}]}`
	if err := os.WriteFile(big, []byte(bigBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readUIPlaces(big, nil); len(got) != 0 {
		t.Fatalf("oversized places file was read: %d entries", len(got))
	}
}

func TestAuditUsageRejectsSymlinkAndSaveRejectsSymlinkDir(t *testing.T) {
	dir := t.TempDir()
	month := time.Now().In(beijing).Format("2006-01")
	target := filepath.Join(dir, "usage-target.json")
	body := mustJSON(t, usage{
		Month:   month,
		Key:     fingerprint(testKey),
		Counts:  map[group]int{groupLBS: 7},
		Blocked: map[group]time.Time{},
		Codes:   map[group]string{},
	})
	if err := os.WriteFile(target, body, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "usage.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	c := newClient(testKey, dir, func(string, ...any) {})
	if got := c.usage.Counts[groupLBS]; got != 0 {
		t.Fatalf("symlinked usage was loaded: count=%d", got)
	}

	realDir := t.TempDir()
	linkDir := filepath.Join(dir, "linked-data")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	c2 := newClient(testKey, linkDir, func(string, ...any) {})
	c2.usage.Counts[groupSearch] = 1
	c2.save()
	if _, err := os.Stat(filepath.Join(realDir, "usage.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("save followed symlinked directory, stat err=%v", err)
	}
}

type auditTrackingBody struct {
	io.ReadCloser
	closed atomic.Bool
}

func (b *auditTrackingBody) Close() error {
	b.closed.Store(true)
	return b.ReadCloser.Close()
}

type auditResponseErrorTransport struct {
	body *auditTrackingBody
}

func (tr *auditResponseErrorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusFound,
		Header:     make(http.Header),
		Body:       tr.body,
		Request:    &http.Request{},
	}, nil
}

func TestAuditDoErrorClosesResponseBody(t *testing.T) {
	body := &auditTrackingBody{ReadCloser: io.NopCloser(strings.NewReader("{}"))}
	c := newClient(testKey, "", func(string, ...any) {})
	c.http = &http.Client{
		Transport:     &auditResponseErrorTransport{body: body},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	_, err := c.ask(context.Background(), "/v3/geocode/geo", nil, testKey)
	if err == nil {
		t.Fatal("expected request error")
	}
	if !body.closed.Load() {
		t.Fatal("response body was not closed when Do returned an error")
	}
}

type auditCloseTransport struct {
	closes   atomic.Int32
	requests atomic.Int32
}

func (tr *auditCloseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	tr.requests.Add(1)
	return nil, errors.New("unused")
}

func (tr *auditCloseTransport) CloseIdleConnections() { tr.closes.Add(1) }

func TestAuditInitClosesPreviousIdleConnections(t *testing.T) {
	a := newApp()
	tr := &auditCloseTransport{}
	a.client.http.Transport = tr
	if _, err := a.init(context.Background(), auditInitParams(testKey, t.TempDir()), nil); err != nil {
		t.Fatal(err)
	}
	if got := tr.closes.Load(); got != 1 {
		t.Fatalf("previous client idle connections closed %d times, want 1", got)
	}
}

func TestAuditSettingsCheckClientLifecycle(t *testing.T) {
	old := newSettingsCheckClient
	t.Cleanup(func() { newSettingsCheckClient = old })

	t.Run("without proxy reuses current client", func(t *testing.T) {
		a := newApp()
		a.probe = false
		if _, err := a.init(context.Background(), auditInitParams(testKey, t.TempDir()), nil); err != nil {
			t.Fatal(err)
		}
		current := &auditCloseTransport{}
		a.currentClient().http = &http.Client{Transport: current}

		called := atomic.Bool{}
		newSettingsCheckClient = func(wire.SettingsCheckParams) *http.Client {
			called.Store(true)
			return &http.Client{Transport: &auditCloseTransport{}}
		}

		out, err := a.settings(context.Background(), "check", json.RawMessage(
			`{"secrets":{"api_key":"0123456789abcdef0123456789abcdef"}}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := out.(map[string]any); !ok {
			t.Fatalf("unexpected settings result: %#v", out)
		}
		if called.Load() {
			t.Fatal("settings check created a client without a proxy")
		}
		if got := current.requests.Load(); got != 1 {
			t.Fatalf("current client requests = %d, want 1", got)
		}
		if got := current.closes.Load(); got != 0 {
			t.Fatalf("current client closed %d times, want 0", got)
		}
	})

	t.Run("with proxy closes temporary client", func(t *testing.T) {
		a := newApp()
		a.probe = false
		if _, err := a.init(context.Background(), auditInitParams(testKey, t.TempDir()), nil); err != nil {
			t.Fatal(err)
		}
		current := &auditCloseTransport{}
		a.currentClient().http = &http.Client{Transport: current}
		temporary := &auditCloseTransport{}
		var proxy string
		newSettingsCheckClient = func(in wire.SettingsCheckParams) *http.Client {
			proxy = in.Proxy
			return &http.Client{Transport: temporary}
		}

		out, err := a.settings(context.Background(), "check", json.RawMessage(
			`{"secrets":{"api_key":"0123456789abcdef0123456789abcdef"},"proxy":"http://proxy.example:8080"}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := out.(map[string]any); !ok {
			t.Fatalf("unexpected settings result: %#v", out)
		}
		if proxy != "http://proxy.example:8080" {
			t.Fatalf("proxy = %q", proxy)
		}
		if got := temporary.requests.Load(); got != 1 {
			t.Fatalf("temporary client requests = %d, want 1", got)
		}
		if got := temporary.closes.Load(); got != 1 {
			t.Fatalf("temporary client closed %d times, want 1", got)
		}
		if got := current.closes.Load(); got != 0 {
			t.Fatalf("current client closed %d times, want 0", got)
		}
	})
}

func TestAuditStaleGenerationDoesNotPersistUsage(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		enterOnce.Do(func() { close(entered) })
		<-release
		_, _ = io.WriteString(w, `{"status":"1","info":"OK","infocode":"10000"}`)
	}))
	defer srv.Close()

	a := newApp()
	a.probe = false
	a.tune = func(c *client) {
		c.base = srv.URL
		c.gap = 0
		c.sleep = sleepCtx
	}
	oldKey := strings.Repeat("a", 32)
	dataDir := t.TempDir()
	if _, err := a.init(context.Background(), auditInitParams(oldKey, dataDir), nil); err != nil {
		t.Fatal(err)
	}
	old := a.currentClient()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = old.get(context.Background(), groupLBS, "/v3/geocode/geo", url.Values{"address": {"天安门"}}, 0)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("old request did not enter server")
	}

	newKey := strings.Repeat("b", 32)
	if _, err := a.init(context.Background(), auditInitParams(newKey, dataDir), nil); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("old request did not finish")
	}

	raw, err := os.ReadFile(filepath.Join(a.currentClient().file))
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	var saved usage
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Key != fingerprint(newKey) {
		t.Fatalf("stale generation overwrote usage key fingerprint: %q", saved.Key)
	}
}

func TestAuditCanceledRequestKeepsCanceledChain(t *testing.T) {
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := newClient(testKey, "", func(string, ...any) {})
	c.base = srv.URL
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := c.get(ctx, groupLBS, "/v3/geocode/geo", url.Values{"address": {"x"}}, 0)
		errCh <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not enter")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error chain lost context.Canceled: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request did not return after cancel")
	}
}

func TestAuditEmptyNullAndNoContentAnswersRejected(t *testing.T) {
	for _, body := range []string{"", "null", "   "} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		}))
		c := newClient(testKey, "", func(string, ...any) {})
		c.base = srv.URL
		_, err := c.get(context.Background(), groupLBS, "/v3/geocode/geo", url.Values{"address": {"x"}}, 0)
		srv.Close()
		if err == nil {
			t.Fatalf("body %q accepted", body)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c := newClient(testKey, "", func(string, ...any) {})
	c.base = srv.URL
	_, err := c.get(context.Background(), groupLBS, "/v3/geocode/geo", url.Values{"address": {"x"}}, 0)
	if err == nil {
		t.Fatal("204 answer accepted")
	}
}
