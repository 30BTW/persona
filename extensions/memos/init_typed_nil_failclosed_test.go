package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type closeIdleTrackingTransport struct {
	base   http.RoundTripper
	closed atomic.Int32
}

func (tr *closeIdleTrackingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return tr.base.RoundTrip(req)
}

func (tr *closeIdleTrackingTransport) CloseIdleConnections() {
	tr.closed.Add(1)
}

func TestMemosInitNilHubDoesNotPanicOnWrite(t *testing.T) {
	f := newFakeMemos(t)
	a := newApp()
	cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL, "username": "reader"})
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfg,
		Secrets: map[string]string{"access_token": testToken},
	}}, nil); err != nil {
		t.Fatalf("init with nil hub: %v", err)
	}
	if snap := a.snapshot(); snap.hub != nil {
		t.Fatalf("init(..., nil) stored non-nil interface (typed nil): %#v", snap.hub)
	}

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("doAction panicked after init(..., nil): %v", r)
		}
	}()
	args, _ := json.Marshal(createArgs{Content: "hello from nil hub test"})
	if _, err := a.doAction(t.Context(), "req-nil-hub-create", "memos_create", args); err != nil {
		t.Fatalf("doAction(memos_create) failed: %v", err)
	}
}

func TestMemosInitFailClosedClearsPreviousCredentialsAndFencesGen(t *testing.T) {
	f := newFakeMemos(t)
	validCfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL, "username": "reader"})
	blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockingFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		in   *ext.Init
	}{
		{
			name: "nil_init",
			in:   nil,
		},
		{
			name: "invalid_config_json",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"instance_url":123}`),
				Secrets: map[string]string{"access_token": testToken},
			}},
		},
		{
			name: "invalid_instance_url",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"instance_url":"http://example.com","username":"reader"}`),
				Secrets: map[string]string{"access_token": testToken},
			}},
		},
		{
			name: "invalid_username",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"instance_url":"https://memos.example.com","username":"../bad"}`),
				Secrets: map[string]string{"access_token": testToken},
			}},
		},
		{
			name: "invalid_access_token",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  validCfg,
				Secrets: map[string]string{"access_token": "bad\ntoken"},
			}},
		},
		{
			name: "store_open_error",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    validCfg,
				Secrets:   map[string]string{"access_token": testToken},
				Extension: &wire.ExtensionInfo{ID: connectorID, Version: about.Version, DataDir: blockingFile},
			}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp()
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  validCfg,
				Secrets: map[string]string{"access_token": testToken},
			}}, nil); err != nil {
				t.Fatalf("seed init: %v", err)
			}
			tr := &closeIdleTrackingTransport{base: http.DefaultTransport}
			a.mu.Lock()
			a.client.http.Transport = tr
			a.lastOK = time.Now()
			a.lastErr = errToken
			prevGen := a.gen
			a.mu.Unlock()

			if _, err := a.init(t.Context(), tc.in, nil); err == nil {
				t.Fatalf("init(%s) unexpectedly succeeded", tc.name)
			}

			snap := a.snapshot()
			if snap.client.base != "" || snap.client.token != "" || snap.username != "" || snap.creator != "" {
				t.Fatalf("stale credentials survived failed init(%s): base=%q token=%q user=%q creator=%q",
					tc.name, snap.client.base, snap.client.token, snap.username, snap.creator)
			}
			if snap.hub != nil {
				t.Fatalf("hub interface is non-nil after failed init(%s): %#v", tc.name, snap.hub)
			}
			if snap.gen <= prevGen {
				t.Fatalf("gen did not advance on failed init(%s): got %d, prev %d", tc.name, snap.gen, prevGen)
			}
			if tr.closed.Load() == 0 {
				t.Fatalf("old client's idle connections were not closed on failed init(%s)", tc.name)
			}
			st := a.status()
			if st["state"] != "not_configured" {
				t.Fatalf("status state = %v, want not_configured", st["state"])
			}
			if _, hasErr := st["error"]; hasErr {
				t.Fatalf("stale error survived failed init(%s): %v", tc.name, st["error"])
			}
			if _, hasSync := st["last_sync"]; hasSync {
				t.Fatalf("stale last_sync survived failed init(%s): %v", tc.name, st["last_sync"])
			}

			// Superseded in-flight work from prevGen must not pollute status.
			a.recordFor(prevGen, errToken)
			if got := a.status()["state"]; got != "not_configured" {
				t.Fatalf("stale prevGen write polluted status to %v", got)
			}
		})
	}
}

func TestMemosInitRapidFailClosedAndHubInvariant(t *testing.T) {
	f := newFakeMemos(t)
	validCfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL, "username": "reader"})

	rapid.Check(t, func(rt *rapid.T) {
		a := newApp()
		steps := rapid.IntRange(2, 12).Draw(rt, "steps")
		for range steps {
			prevGen := a.snapshot().gen
			op := rapid.IntRange(0, 6).Draw(rt, "op")
			var (
				in      *ext.Init
				wantErr bool
				wantOK  bool
			)
			switch op {
			case 0: // valid
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  validCfg,
					Secrets: map[string]string{"access_token": testToken},
				}}
				wantOK = true
			case 1: // blank clear
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{}`),
					Secrets: map[string]string{},
				}}
			case 2: // nil
				in = nil
				wantErr = true
			case 3: // bad JSON
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{"instance_url":false}`),
					Secrets: map[string]string{"access_token": testToken},
				}}
				wantErr = true
			case 4: // bad URL
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{"instance_url":"http://remote.invalid","username":"reader"}`),
					Secrets: map[string]string{"access_token": testToken},
				}}
				wantErr = true
			case 5: // bad username
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{"instance_url":"https://memos.example.com","username":"bad/user"}`),
					Secrets: map[string]string{"access_token": testToken},
				}}
				wantErr = true
			case 6: // bad token
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  validCfg,
					Secrets: map[string]string{"access_token": "bad token\r\n"},
				}}
				wantErr = true
			}

			_, err := a.init(context.Background(), in, nil)
			if wantErr && err == nil {
				rt.Fatalf("op=%d expected error", op)
			}
			if !wantErr && err != nil {
				rt.Fatalf("op=%d unexpected error: %v", op, err)
			}

			snap := a.snapshot()
			if snap.gen <= prevGen {
				rt.Fatalf("op=%d did not advance gen: got %d, prev %d", op, snap.gen, prevGen)
			}
			if snap.hub != nil {
				rt.Fatalf("op=%d stored typed-nil hub: %#v", op, snap.hub)
			}
			if wantOK {
				if snap.client.token != testToken || snap.username != "reader" || a.status()["state"] != "ok" {
					rt.Fatalf("op=%d expected configured ok state, got snap=%+v status=%+v", op, snap, a.status())
				}
			} else {
				if snap.client.token != "" || snap.client.base != "" || snap.username != "" || snap.creator != "" {
					rt.Fatalf("op=%d leaked stale credentials: %+v", op, snap)
				}
				if got := a.status()["state"]; got != "not_configured" {
					rt.Fatalf("op=%d status = %v, want not_configured", op, got)
				}
				a.recordFor(prevGen, errToken)
				if got := a.status()["state"]; got != "not_configured" {
					rt.Fatalf("op=%d prevGen recordFor polluted status to %v", op, got)
				}
			}
		}
	})
}
