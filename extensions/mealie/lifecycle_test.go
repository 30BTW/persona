package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type idleCloseTransport struct{ closed atomic.Int32 }

func (tr *idleCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return http.DefaultTransport.RoundTrip(req)
}

func (tr *idleCloseTransport) CloseIdleConnections() { tr.closed.Add(1) }

func mealieInitParams(t *testing.T, dir, baseURL, token string) *ext.Init {
	t.Helper()
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &wire.ExtensionInfo{ID: "mealie", DataDir: dir},
		Config:    []byte(`{"instance_url":"` + baseURL + `"}`),
		Secrets:   map[string]string{"api_token": token},
	}}
}

func TestHardeningInitClearsCredentialsWhenEmpty(t *testing.T) {
	a := newApp()
	a.client = newClient("https://old.example.com", "old-token")
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &wire.ExtensionInfo{ID: "mealie", DataDir: t.TempDir()},
	}}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}
	if a.client.token != "" {
		t.Fatalf("old token survived an empty init: %q", a.client.token)
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("state=%v, want not_configured", got)
	}
}

func TestHardeningInitClosesOldClientIdleConnections(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	tr := &idleCloseTransport{}
	a.client.http.Transport = tr
	if _, err := a.init(context.Background(), mealieInitParams(t, dir, "https://mealie.example.com", testToken), nil); err != nil {
		t.Fatal(err)
	}
	if tr.closed.Load() != 1 {
		t.Fatalf("old client close count=%d, want 1", tr.closed.Load())
	}
}

func TestHardeningInitFailureClearsAndClosesOldClient(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := newApp()
	tr := &idleCloseTransport{}
	a.client.http.Transport = tr
	_, err := a.init(context.Background(), mealieInitParams(t, blocked, "https://mealie.example.com", testToken), nil)
	if err == nil {
		t.Fatal("init expected to fail for a file data path")
	}
	if tr.closed.Load() != 1 {
		t.Fatalf("old client close count=%d, want 1", tr.closed.Load())
	}
	if a.client.token != "" {
		t.Fatalf("token survived failed init: %q", a.client.token)
	}
}

func TestHardeningNilHubIsSafeDuringWrite(t *testing.T) {
	f := newFakeMealie(t)
	dir := t.TempDir()
	a := newApp()
	in := mealieInitParams(t, dir, f.srv.URL, testToken)
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		if _, err := a.init(context.Background(), in, nil); err != nil {
			t.Fatal(err)
		}
		_, err := a.doAction(context.Background(), "nil-hub-1", "mealie_import_recipe",
			[]byte(`{"url":"https://recipes.example.com/dinner"}`))
		if err != nil {
			t.Fatal(err)
		}
	}()
	if panicked != nil {
		t.Fatalf("typed-nil hub panicked: %v", panicked)
	}
}
