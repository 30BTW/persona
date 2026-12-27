package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestInitClearsCredentialsWhenSecretRemoved(t *testing.T) {
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"instance_url":"http://127.0.0.1:9428"}`),
		Secrets: map[string]string{"api_token": "synthetic-token"},
	}}
	if _, err := a.init(context.Background(), in, (*ext.Hub)(nil)); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("after token init state=%v", st)
	}

	in2 := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"instance_url":"http://127.0.0.1:9428"}`),
		Secrets: map[string]string{},
	}}
	if _, err := a.init(context.Background(), in2, (*ext.Hub)(nil)); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st["state"] != "not_configured" {
		t.Fatalf("removed token left old client active: %v", st)
	}
}

type closeCountTransport struct{ closes atomic.Int32 }

func (c *closeCountTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unused")
}
func (c *closeCountTransport) CloseIdleConnections() { c.closes.Add(1) }

func TestInstallGenerationGuardAndClosesOldClient(t *testing.T) {
	a := newApp()
	old := newClient("http://127.0.0.1:9428", "old-token")
	rt := &closeCountTransport{}
	old.http.Transport = rt
	a.install(old, nil, newWriteStore(""))
	a.record(old, nil)

	next := newClient("http://127.0.0.1:9428", "new-token")
	a.install(next, nil, newWriteStore(""))
	if rt.closes.Load() != 1 {
		t.Fatalf("old idle connections closed %d times, want 1", rt.closes.Load())
	}
	// A late result from the replaced client must not overwrite current state.
	a.record(old, errToken)
	if _, present := a.status()["error"]; present {
		t.Fatalf("stale client error leaked into status: %v", a.status())
	}
	a.record(next, errToken)
	if a.status()["state"] != "not_signed_in" {
		t.Fatalf("current client error not recorded: %v", a.status())
	}
}
