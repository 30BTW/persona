package main

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func initParams(t *testing.T, dir, url, token string) *ext.Init {
	t.Helper()
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:    []byte(`{"instance_url":` + jsonString(url) + `}`),
			Secrets:   map[string]string{"api_token": token},
			Extension: &wire.ExtensionInfo{DataDir: dir},
		},
	}
}

func TestInitClearsCredentialsWhenConfigEmptied(t *testing.T) {
	a := newApp()
	if _, err := a.init(context.Background(), initParams(t, t.TempDir(), "http://127.0.0.1:1", "old-token"), nil); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("expected configured state, got %v", st)
	}
	empty := initParams(t, t.TempDir(), "", "")
	if _, err := a.init(context.Background(), empty, nil); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st["state"] != "not_configured" {
		t.Fatalf("emptied config left credentials reachable: %v", st)
	}
}

func TestInitFailedURLReplacesOldClient(t *testing.T) {
	a := newApp()
	if _, err := a.init(context.Background(), initParams(t, t.TempDir(), "http://127.0.0.1:1", "old-token"), nil); err != nil {
		t.Fatal(err)
	}
	bad := initParams(t, t.TempDir(), "http://kimai.example.com", "old-token")
	if _, err := a.init(context.Background(), bad, nil); err == nil {
		t.Fatal("expected non-loopback http URL to be rejected")
	}
	if st := a.status(); st["state"] != "not_configured" {
		t.Fatalf("rejected init left previous client active: %v", st)
	}
}

type closeCountTransport struct{ closes atomic.Int32 }

func (c *closeCountTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unused")
}
func (c *closeCountTransport) CloseIdleConnections() { c.closes.Add(1) }

func TestInitClosesOldClientIdleConnections(t *testing.T) {
	a := newApp()
	old := newClient("http://127.0.0.1:1", "old-token")
	rt := &closeCountTransport{}
	old.http.Transport = rt
	a.client = old

	if _, err := a.init(context.Background(), initParams(t, t.TempDir(), "http://127.0.0.1:1", "new-token"), nil); err != nil {
		t.Fatal(err)
	}
	if got := rt.closes.Load(); got != 1 {
		t.Fatalf("old idle connections closed %d times, want 1", got)
	}
}

func TestTypedNilHubDoesNotPanic(t *testing.T) {
	f := newFakeKimai(t)
	a := newApp()
	if _, err := a.init(context.Background(), initParams(t, t.TempDir(), f.srv.URL, testToken), (*ext.Hub)(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.doAction(context.Background(), "hub-1", "kimai_stop_timesheet", []byte(`{"timesheet_id":42}`)); err != nil {
		t.Fatal(err)
	}
}

func TestTokenAndURLRejectUnsafeRunes(t *testing.T) {
	a := newApp()
	for _, token := range []string{"abc def", "abc\nb", "abc‮"} {
		if _, err := a.init(context.Background(), initParams(t, t.TempDir(), "http://127.0.0.1:1", token), nil); err == nil {
			t.Fatalf("accepted unsafe token %q", token)
		}
	}
	for _, raw := range []string{"https://h‮.example.com", "https://example.com/ path"} {
		if _, err := instanceURL(raw); err == nil {
			t.Fatalf("accepted unsafe instance URL %q", raw)
		}
	}
}
