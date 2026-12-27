package main

import (
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type idleTransport struct {
	inner http.RoundTripper
	idles atomic.Int32
}

func (t *idleTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return t.inner.RoundTrip(r)
}

func (t *idleTransport) CloseIdleConnections() {
	t.idles.Add(1)
	if c, ok := t.inner.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

func minifluxInit(cfg []byte, secrets map[string]string, dir string) *ext.Init {
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    cfg,
		Secrets:   secrets,
		Extension: &wire.ExtensionInfo{ID: "miniflux", DataDir: dir},
	}}
}

func validInitConfig(t *testing.T, base string) []byte {
	t.Helper()
	cfg, err := json.Marshal(map[string]string{"instance_url": base})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestInitRemovingCredentialsClearsClientAndIdleConnections(t *testing.T) {
	f := newFakeMiniflux(t)
	a := f.app()
	dir := t.TempDir()
	cfg := validInitConfig(t, f.srv.URL)
	if _, err := a.init(t.Context(), minifluxInit(cfg, map[string]string{"api_key": testToken}, dir), nil); err != nil {
		t.Fatal(err)
	}
	tr := &idleTransport{inner: http.DefaultTransport}
	a.mu.Lock()
	a.client.http.Transport = tr
	a.mu.Unlock()

	if _, err := a.init(t.Context(), minifluxInit(nil, map[string]string{}, dir), nil); err != nil {
		t.Fatalf("credential removal init failed: %v", err)
	}
	cli, hub, _ := a.snapshot()
	if cli.token != "" {
		t.Fatalf("stale API key retained after removal: %q", cli.token)
	}
	if hub != nil {
		t.Fatal("hub notifier retained after credential removal")
	}
	if tr.idles.Load() == 0 {
		t.Fatal("old client idle connections were not closed")
	}
}

func TestInitInvalidURLClearsStaleCredentials(t *testing.T) {
	f := newFakeMiniflux(t)
	a := f.app()
	dir := t.TempDir()
	cfg := validInitConfig(t, f.srv.URL)
	if _, err := a.init(t.Context(), minifluxInit(cfg, map[string]string{"api_key": testToken}, dir), nil); err != nil {
		t.Fatal(err)
	}
	tr := &idleTransport{inner: http.DefaultTransport}
	a.mu.Lock()
	a.client.http.Transport = tr
	a.mu.Unlock()

	bad, _ := json.Marshal(map[string]string{"instance_url": "not-a-url"})
	if _, err := a.init(t.Context(), minifluxInit(bad, map[string]string{"api_key": testToken}, dir), nil); err == nil {
		t.Fatal("invalid instance URL accepted")
	}
	cli, _, _ := a.snapshot()
	if cli.token != "" {
		t.Fatalf("stale API key survived invalid URL re-init: %q", cli.token)
	}
	if tr.idles.Load() == 0 {
		t.Fatal("old client idle connections were not closed after invalid config")
	}
}

func TestInitTypedNilHubDoesNotBecomeNonNilInterface(t *testing.T) {
	f := newFakeMiniflux(t)
	a := f.app()
	dir := t.TempDir()
	cfg := validInitConfig(t, f.srv.URL)
	var nilHub *ext.Hub
	if _, err := a.init(t.Context(), minifluxInit(cfg, map[string]string{"api_key": testToken}, dir), nilHub); err != nil {
		t.Fatal(err)
	}
	if _, hub, _ := a.snapshot(); hub != nil {
		t.Fatalf("typed-nil *ext.Hub stored in non-empty interface: %#v", hub)
	}
	// The write path must tolerate a nil notifier.
	if _, err := a.doAction(t.Context(), "nil-hub-1", "miniflux_mark_read", []byte(`{"entry_id":42}`)); err != nil {
		t.Fatalf("doAction with nil hub failed: %v", err)
	}
}

func TestSnapshotConcurrentReadersUnderRace(t *testing.T) {
	f := newFakeMiniflux(t)
	a := f.app()
	dir := t.TempDir()
	cfg := validInitConfig(t, f.srv.URL)
	if _, err := a.init(t.Context(), minifluxInit(cfg, map[string]string{"api_key": testToken}, dir), nil); err != nil {
		t.Fatal(err)
	}
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_ = a.status()
				_, _ = a.page(t.Context(), req, pageState{View: "unread"})
				_, _ = a.callTool(t.Context(), "miniflux_entries", json.RawMessage(`{}`))
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 5 {
			_, _ = a.init(t.Context(), minifluxInit(cfg, map[string]string{"api_key": testToken}, dir), nil)
		}
	}()
	wg.Wait()
}

func TestConnectorEnvelopeAdditiveFieldsAndNullArgs(t *testing.T) {
	f := newFakeMiniflux(t)
	a := f.app()
	raw := json.RawMessage(`{"contribution":"miniflux","name":"miniflux_entries","args":{"view":"unread"},"request_id":"r1","track":"main","future":{"x":1}}`)
	out, err := a.connector(t.Context(), "tools.call", raw)
	if err != nil {
		t.Fatalf("additive envelope rejected: %v", err)
	}
	if out == nil {
		t.Fatal("nil result")
	}

	// Parameterless / null-args handoff must not panic and must validate args.
	if _, err := a.connector(t.Context(), "actions.describe", json.RawMessage(`{"name":"miniflux_mark_read","args":null}`)); err == nil {
		t.Fatal("null args for a required entry_id unexpectedly accepted")
	}

	// Duplicate top-level envelope keys are ambiguous for idempotency.
	dup := json.RawMessage(`{"name":"x","request_id":"a","request_id":"b"}`)
	if _, err := a.connector(t.Context(), "actions.do", dup); err == nil {
		t.Fatal("duplicate envelope key accepted")
	}
}
