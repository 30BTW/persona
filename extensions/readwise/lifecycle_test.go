package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestLeaderWriteCompletesAfterCallerCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/save/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		close(started)
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"new-doc"}`))
	}))
	defer srv.Close()

	hub := &countingHub{invalidated: make(chan struct{}, 1)}
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore(""), hub: hub}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := a.doAction(ctx, "cancel-safe-1", "readwise_save", []byte(`{"url":"https://example.com/a"}`))
		done <- err
	}()
	<-started
	cancel()
	close(release)

	select {
	case <-hub.invalidated:
	case <-time.After(5 * time.Second):
		t.Fatal("background write did not invalidate after caller cancellation")
	}
	if hub.count() != 1 {
		t.Fatalf("invalidations=%d, want 1", hub.count())
	}
	if _, ok := a.status()["last_sync"]; !ok {
		t.Fatal("background write did not record last_sync")
	}
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("leader wait returned unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader wait did not return")
	}
}

type idleCloseTransport struct {
	closed atomic.Int32
}

func (tr *idleCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return http.DefaultTransport.RoundTrip(req)
}

func (tr *idleCloseTransport) CloseIdleConnections() {
	tr.closed.Add(1)
}

func TestInitClosesOldClientIdleConnectionsAndGenerationFencesRecord(t *testing.T) {
	dir := t.TempDir()
	info := wire.ExtensionInfo{DataDir: dir}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &info,
		Secrets:   map[string]string{"access_token": testToken},
	}}

	a := newApp()
	oldTransport := &idleCloseTransport{}
	a.client.http.Transport = oldTransport
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}
	if oldTransport.closed.Load() != 1 {
		t.Fatalf("old client close count=%d, want 1", oldTransport.closed.Load())
	}

	_, _, _, gen := a.snapshot()
	a.record(gen, nil)
	if _, ok := a.status()["last_sync"]; !ok {
		t.Fatal("current generation status was not recorded")
	}

	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}
	a.record(gen, errors.New("late result from old generation"))
	if _, ok := a.status()["last_sync"]; ok {
		t.Fatal("stale generation updated current status")
	}
	if _, ok := a.status()["error"]; ok {
		t.Fatal("stale generation error was published")
	}
}

func TestInitFailureClearsCredentialsAndClosesOldClient(t *testing.T) {
	blockedPath := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	info := wire.ExtensionInfo{DataDir: blockedPath}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &info,
		Secrets:   map[string]string{"access_token": testToken},
	}}

	a := newApp()
	oldTransport := &idleCloseTransport{}
	a.client.http.Transport = oldTransport
	oldGen := a.gen
	if _, err := a.init(context.Background(), in, nil); err == nil {
		t.Fatal("expected init to fail for a non-directory data path")
	}
	if oldTransport.closed.Load() != 1 {
		t.Fatalf("old client close count=%d, want 1", oldTransport.closed.Load())
	}
	client, _, _, gen := a.snapshot()
	if client.token != "" {
		t.Fatal("old token remained after failed init")
	}
	if gen <= oldGen {
		t.Fatalf("generation did not advance: old=%d new=%d", oldGen, gen)
	}
	status := a.status()
	if _, ok := status["last_sync"]; ok {
		t.Fatal("last_sync survived failed init")
	}
	if _, ok := status["error"]; ok {
		t.Fatal("last error survived failed init")
	}

	invalidToken := in
	invalidToken.Secrets = map[string]string{"access_token": "bad token"}
	if _, err := a.init(context.Background(), invalidToken, nil); err == nil {
		t.Fatal("invalid token accepted")
	}
	client, _, _, _ = a.snapshot()
	if client.token != "" {
		t.Fatal("token remained after invalid-token init failure")
	}
}

func TestURLValidationRejectsWhitespaceControlAndBackslash(t *testing.T) {
	for _, raw := range []string{
		"https://example.com/a b",
		"https://example.com/‮",
		"https://example.com\\@evil.test",
		"file:///tmp/private",
		"https://user@example.com/",
	} {
		if _, err := validHTTPURL(raw); err == nil {
			t.Fatalf("accepted unsafe URL %q", raw)
		}
	}
}

func TestSuccessfulReplayDoesNotInvalidatePageAgain(t *testing.T) {
	f := newFakeReader(t)
	a := f.app()
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store
	hub := &countingHub{}
	a.hub = hub
	raw := []byte(`{"url":"https://example.com/replay"}`)

	if _, err := a.doAction(t.Context(), "replay-1", "readwise_save", raw); err != nil {
		t.Fatal(err)
	}
	if hub.count() != 1 {
		t.Fatalf("invalidations=%d, want 1", hub.count())
	}
	if _, err := a.doAction(t.Context(), "replay-1", "readwise_save", raw); err != nil {
		t.Fatal(err)
	}
	if hub.count() != 1 {
		t.Fatalf("replay invalidations=%d, want no extra invalidation", hub.count())
	}
	if len(f.posts) != 1 {
		t.Fatalf("posts=%d, want 1", len(f.posts))
	}
}

type countingHub struct {
	mu            sync.Mutex
	invalidations int
	invalidated   chan struct{}
}

func (h *countingHub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.invalidations
}

func (h *countingHub) Invalidate(string) error {
	h.mu.Lock()
	h.invalidations++
	ch := h.invalidated
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return nil
}
