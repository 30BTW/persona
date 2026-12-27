package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type closeTrackingTransport struct {
	closed atomic.Bool
}

func (t *closeTrackingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected request")
}

func (t *closeTrackingTransport) CloseIdleConnections() { t.closed.Store(true) }

func initParams(cfg, token, dir string) *ext.Init {
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(cfg),
		Secrets: map[string]string{"api_token": token},
		Extension: &wire.ExtensionInfo{
			ID:      "immich",
			Version: "0.1.6",
			DataDir: dir,
		},
	}}
}

func TestInitRemovingCredentialsClearsOldClient(t *testing.T) {
	f := newFakeImmich(t)
	a := f.app()
	dir := t.TempDir()
	if _, err := a.init(t.Context(), initParams(`{"instance_url":`+jsonString(f.srv.URL)+`}`, testToken, dir), nil); err != nil {
		t.Fatal(err)
	}
	old := a.client
	tracker := &closeTrackingTransport{}
	old.http = &http.Client{Transport: tracker}

	if _, err := a.init(t.Context(), initParams("", "", dir), nil); err != nil {
		t.Fatalf("empty config should disable, got %v", err)
	}
	if a.client == old {
		t.Fatal("client was not replaced")
	}
	if a.client.base != "" || a.client.token != "" {
		t.Fatalf("old credentials survived: base=%q token=%q", a.client.base, a.client.token)
	}
	if !tracker.closed.Load() {
		t.Fatal("old client idle connections were not closed")
	}
}

func TestInitInvalidURLClearsOldCredentialsAndErrors(t *testing.T) {
	f := newFakeImmich(t)
	a := f.app()
	dir := t.TempDir()
	if _, err := a.init(t.Context(), initParams(`{"instance_url":`+jsonString(f.srv.URL)+`}`, testToken, dir), nil); err != nil {
		t.Fatal(err)
	}
	old := a.client
	tracker := &closeTrackingTransport{}
	old.http = &http.Client{Transport: tracker}

	// Non-loopback plain HTTP is rejected; the previous API key must not remain reachable.
	_, err := a.init(t.Context(), initParams(`{"instance_url":"http://immich.example.com"}`, testToken, dir), nil)
	if err == nil {
		t.Fatal("invalid URL accepted")
	}
	if a.client == old || a.client.token != "" || a.client.base != "" {
		t.Fatalf("stale client after failed config: %+v", a.client)
	}
	if !tracker.closed.Load() {
		t.Fatal("old client idle connections were not closed after invalid URL")
	}
}

func TestInitHalfConfigClearsOldClient(t *testing.T) {
	f := newFakeImmich(t)
	a := f.app()
	dir := t.TempDir()
	if _, err := a.init(t.Context(), initParams(`{"instance_url":`+jsonString(f.srv.URL)+`}`, testToken, dir), nil); err != nil {
		t.Fatal(err)
	}
	old := a.client
	if _, err := a.init(t.Context(), initParams(`{"instance_url":`+jsonString(f.srv.URL)+`}`, "", dir), nil); err != nil {
		t.Fatal(err)
	}
	if a.client == old || a.client.token != "" {
		t.Fatalf("missing secret left old credentials in place: %+v", a.client)
	}
}

func TestTypedNilHubIsNotStoredAsNonNilInterface(t *testing.T) {
	var hub *ext.Hub
	if got := toHubNotifier(hub); got != nil {
		t.Fatal("typed-nil *ext.Hub became a non-nil interface")
	}

	f := newFakeImmich(t)
	a := f.app()
	dir := t.TempDir()
	if _, err := a.init(t.Context(), initParams(`{"instance_url":`+jsonString(f.srv.URL)+`}`, testToken, dir), (*ext.Hub)(nil)); err != nil {
		t.Fatal(err)
	}
	a.mu.RLock()
	stored := a.hub
	a.mu.RUnlock()
	if stored != nil {
		t.Fatal("init stored a non-nil hub for typed-nil input")
	}
	// The favorite action must not panic when the hub is absent.
	if _, err := a.doAction(t.Context(), "nil-hub-1", "immich_set_favorite", []byte(`{"asset_id":"`+assetID+`","favorite":true}`)); err != nil {
		t.Fatalf("action without hub: %v", err)
	}
}

func TestSnapshotSerializesClientAndReceipts(t *testing.T) {
	a := newApp()
	c, hub, store := a.snapshot()
	if c == nil || store == nil {
		t.Fatalf("snapshot missing core state: %+v %+v", c, store)
	}
	if hub != nil {
		t.Fatal("fresh app should have no hub")
	}
}

func TestInitRejectsInvalidAPITokenAndClearsCredentials(t *testing.T) {
	f := newFakeImmich(t)
	a := f.app()
	dir := t.TempDir()
	cfg := `{"instance_url":` + jsonString(f.srv.URL) + `}`
	if _, err := a.init(t.Context(), initParams(cfg, testToken, dir), nil); err != nil {
		t.Fatal(err)
	}
	old := a.client

	for _, bad := range []string{
		"token with spaces",
		"token\r\nwith newline",
		"token\x00nul",
		"\xffinvalid-utf8",
		"token\u202eoverride",
	} {
		_, err := a.init(t.Context(), initParams(cfg, bad, dir), nil)
		if err == nil {
			t.Fatalf("init accepted invalid API token %q", bad)
		}
		if a.client == old || a.client.token != "" || a.client.base != "" {
			t.Fatalf("invalid token %q left stale client: base=%q token=%q", bad, a.client.base, a.client.token)
		}
	}
}

func TestConcurrentInitAndReadsRaceFree(t *testing.T) {
	f := newFakeImmich(t)
	a := f.app()
	dir := t.TempDir()
	cfg := `{"instance_url":` + jsonString(f.srv.URL) + `}`
	if _, err := a.init(t.Context(), initParams(cfg, testToken, dir), nil); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var wg sync.WaitGroup
	for n := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				_, _ = a.init(ctx, initParams(cfg, testToken, dir), nil)
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				_, _ = a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
				_, _ = a.callTool(ctx, "immich_albums", json.RawMessage(`{}`))
				_ = a.status()
			}
		}()
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for i := range 15 {
				id := "race-" + string(rune('a'+n)) + "-" + string(rune('a'+i%26)) + string(rune('0'+i%10))
				_, _ = a.doAction(ctx, id, "immich_set_favorite", []byte(`{"asset_id":"`+assetID+`","favorite":true}`))
			}
		}(n)
	}
	wg.Wait()
}
