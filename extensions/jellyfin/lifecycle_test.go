package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type countingHub struct {
	mu      sync.Mutex
	count   int
	signals chan struct{}
}

func (h *countingHub) Invalidate(string) error {
	h.mu.Lock()
	h.count++
	h.mu.Unlock()
	select {
	case h.signals <- struct{}{}:
	default:
	}
	return nil
}

func (h *countingHub) invalidations() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count
}

func initParams(url, token, dir string) *ext.Init {
	cfg, _ := json.Marshal(map[string]string{"instance_url": url})
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    cfg,
		Secrets:   map[string]string{"api_token": token},
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
}

func TestInitRejectsInvalidConfigAndClears(t *testing.T) {
	f := newFakeJellyfin(t)
	dir := t.TempDir()
	a := newApp()
	ctx := context.Background()
	if _, err := a.init(ctx, initParams(f.srv.URL, testToken, dir), nil); err != nil {
		t.Fatal(err)
	}
	first, _, _ := a.snapshot()
	if first == nil || first.token != testToken {
		t.Fatal("client not installed")
	}

	// Invalid URL must tear down the working client.
	if _, err := a.init(ctx, initParams("http://example.com", testToken, dir), nil); err == nil {
		t.Fatal("plain HTTP remote URL accepted")
	}
	current, _, _ := a.snapshot()
	if current == first || current.token != "" {
		t.Fatal("invalid URL did not clear the client")
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("state=%v", got)
	}

	// Reinstall, then clear credentials.
	if _, err := a.init(ctx, initParams(f.srv.URL, testToken, dir), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.init(ctx, initParams("", "", dir), nil); err != nil {
		t.Fatal(err)
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("cleared state=%v", got)
	}
}

func TestInitTypedNilHubIsNotStored(t *testing.T) {
	f := newFakeJellyfin(t)
	dir := t.TempDir()
	a := newApp()
	var hub *ext.Hub // typed nil, must not become a non-nil interface
	if _, err := a.init(context.Background(), initParams(f.srv.URL, testToken, dir), hub); err != nil {
		t.Fatal(err)
	}
	_, gotHub, _ := a.snapshot()
	if gotHub != nil {
		t.Fatalf("typed-nil hub stored as %T", gotHub)
	}
}

func TestRecordIsGenerationBound(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	old := newClient("http://127.0.0.1:1", "old-token")
	a.install(old, nil, newWriteStore(dir))
	a.install(newClient("http://127.0.0.1:2", "new-token"), nil, newWriteStore(dir))
	// A late error from the old client must not overwrite the new status.
	a.record(old, errToken)
	if got := a.status()["error"]; got != nil {
		t.Fatalf("stale client error recorded: %v", got)
	}
	_, _, _ = a.snapshot()
	a.record(a.client, errToken)
	if got := a.status()["state"]; got != "not_signed_in" {
		t.Fatalf("current client error not recorded: %v", got)
	}
}

// The success effect (status + hub invalidation) runs exactly once inside the
// detached write even when the leader stops waiting early; a coalesced replay
// runs it zero additional times.
func TestSuccessEffectsOnceWhenLeaderCanceled(t *testing.T) {
	var favorites atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Users/Me" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(user{ID: userID})
			return
		}
		if r.URL.Path == "/UserFavoriteItems/"+itemID {
			favorites.Add(1)
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	hub := &countingHub{signals: make(chan struct{}, 1)}
	a := &app{client: newClient(srv.URL, testToken), hub: hub, receipts: store}
	args := []byte(`{"item_id":"` + itemID + `","favorite":true}`)

	ctx, cancel := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := a.doAction(ctx, "effect-1", "jellyfin_set_favorite", args)
		leaderErr <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("favorite write never started")
	}
	cancel()
	select {
	case err := <-leaderErr:
		if err == nil {
			t.Fatal("canceled leader should return an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not stop waiting after cancel")
	}

	// Release the detached write, then replay: it coalesces onto the same
	// in-flight leader and must not execute the closure again.
	close(release)
	out, err := a.doAction(context.Background(), "effect-1", "jellyfin_set_favorite", args)
	if err != nil {
		t.Fatalf("replay after detached completion: %v", err)
	}
	if out["text"] == nil {
		t.Fatal("replay returned no text")
	}
	if got := hub.invalidations(); got != 1 {
		t.Fatalf("invalidations=%d, want exactly 1", got)
	}
	if got := favorites.Load(); got != 1 {
		t.Fatalf("remote writes=%d, want exactly 1", got)
	}
	store.mu.Lock()
	status := store.entries["effect-1"].Status
	store.mu.Unlock()
	if status != "done" {
		t.Fatalf("receipt status=%q, want done", status)
	}
}

func TestInitRejectsHalfConfigAndControlToken(t *testing.T) {
	f := newFakeJellyfin(t)
	dir := t.TempDir()
	a := newApp()
	ctx := context.Background()
	if _, err := a.init(ctx, initParams(f.srv.URL, testToken, dir), nil); err != nil {
		t.Fatal(err)
	}
	if got := a.status()["state"]; got != "ok" {
		t.Fatalf("configured state=%v", got)
	}

	// Instance URL present but API key missing is a half configuration: it must
	// error and tear down the previous client instead of silently serving.
	if _, err := a.init(ctx, initParams(f.srv.URL, "", dir), nil); err == nil {
		t.Fatal("half configuration (URL without token) was accepted")
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("half config state=%v, want not_configured", got)
	}

	// A token consisting of whitespace/control characters must be rejected,
	// not treated as an empty token and silently cleared.
	if _, err := a.init(ctx, initParams(f.srv.URL, "\r\n", dir), nil); err == nil {
		t.Fatal("control-only token was accepted")
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("control token state=%v, want not_configured", got)
	}
}
