package main

import (
	"context"
	"encoding/json"
	"fmt"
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

type planeCloseIdleTransport struct {
	base   http.RoundTripper
	closed atomic.Int32
}

func (tr *planeCloseIdleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return tr.base.RoundTrip(req)
}

func (tr *planeCloseIdleTransport) CloseIdleConnections() {
	tr.closed.Add(1)
}

func TestPlaneInitClosesIdleConnectionsOnRotationAndClear(t *testing.T) {
	f := newFakePlane(t)
	a := newApp()
	validCfg := json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"personal"}`, f.srv.URL))

	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  validCfg,
		Secrets: map[string]string{"api_key": testToken},
	}}, nil); err != nil {
		t.Fatalf("seed init: %v", err)
	}
	tr1 := &planeCloseIdleTransport{base: http.DefaultTransport}
	a.mu.Lock()
	a.client.http.Transport = tr1
	a.mu.Unlock()

	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  validCfg,
		Secrets: map[string]string{"api_key": "synthetic-plane-token-2"},
	}}, nil); err != nil {
		t.Fatalf("rotate init: %v", err)
	}
	if tr1.closed.Load() == 0 {
		t.Fatal("credential rotation did not close idle connections on displaced client")
	}

	tr2 := &planeCloseIdleTransport{base: http.DefaultTransport}
	a.mu.Lock()
	a.client.http.Transport = tr2
	a.mu.Unlock()

	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{}`),
		Secrets: map[string]string{},
	}}, nil); err != nil {
		t.Fatalf("clear init: %v", err)
	}
	if tr2.closed.Load() == 0 {
		t.Fatal("blank clear init did not close idle connections on displaced client")
	}
}

func TestPlaneInitFailClosedClearsPreviousCredentialsAndFencesGen(t *testing.T) {
	f := newFakePlane(t)
	validCfg := json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"personal"}`, f.srv.URL))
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
				Config:  json.RawMessage(`{"instance_url":123,"workspace_slug":"personal"}`),
				Secrets: map[string]string{"api_key": testToken},
			}},
		},
		{
			name: "invalid_api_key",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  validCfg,
				Secrets: map[string]string{"api_key": "bad\nkey"},
			}},
		},
		{
			name: "invalid_instance_url",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"instance_url":"http://remote.invalid","workspace_slug":"personal"}`),
				Secrets: map[string]string{"api_key": testToken},
			}},
		},
		{
			name: "invalid_workspace_slug",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"../bad"}`, f.srv.URL)),
				Secrets: map[string]string{"api_key": testToken},
			}},
		},
		{
			name: "store_open_error",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    validCfg,
				Secrets:   map[string]string{"api_key": testToken},
				Extension: &wire.ExtensionInfo{ID: connectorID, Version: about.Version, DataDir: blockingFile},
			}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp()
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  validCfg,
				Secrets: map[string]string{"api_key": testToken},
			}}, nil); err != nil {
				t.Fatalf("seed init: %v", err)
			}
			tr := &planeCloseIdleTransport{base: http.DefaultTransport}
			a.mu.Lock()
			a.client.http.Transport = tr
			a.lastOK = time.Now()
			a.lastErr = errToken
			prevGen := a.gen
			a.mu.Unlock()

			if _, err := a.init(t.Context(), tc.in, nil); err == nil {
				t.Fatalf("init(%s) unexpectedly succeeded", tc.name)
			}

			cli, ws, hub, _, gen := a.snapshot()
			if cli.configured() || cli.token != "" || cli.base != "" || ws != "" {
				t.Fatalf("stale credentials survived failed init(%s): base=%q token=%q workspace=%q",
					tc.name, cli.base, cli.token, ws)
			}
			if hub != nil {
				t.Fatalf("stale hub survived failed init(%s): %#v", tc.name, hub)
			}
			if gen <= prevGen {
				t.Fatalf("gen did not advance on failed init(%s): got %d, prev %d", tc.name, gen, prevGen)
			}
			if tr.closed.Load() == 0 {
				t.Fatalf("old client idle connections were not closed on failed init(%s)", tc.name)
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
			a.record(prevGen, errToken)
			if got := a.status()["state"]; got != "not_configured" {
				t.Fatalf("stale prevGen write polluted status to %v", got)
			}
		})
	}
}

func TestPlaneInitRapidFailClosedAndIdleClose(t *testing.T) {
	f := newFakePlane(t)
	validCfg := json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"personal"}`, f.srv.URL))

	rapid.Check(t, func(rt *rapid.T) {
		a := newApp()
		steps := rapid.IntRange(2, 12).Draw(rt, "steps")
		for range steps {
			tr := &planeCloseIdleTransport{base: http.DefaultTransport}
			a.mu.Lock()
			if a.client != nil && a.client.http != nil {
				a.client.http.Transport = tr
			}
			prevGen := a.gen
			a.mu.Unlock()

			op := rapid.IntRange(0, 6).Draw(rt, "op")
			var (
				in      *ext.Init
				wantErr bool
				wantOK  bool
			)
			switch op {
			case 0:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  validCfg,
					Secrets: map[string]string{"api_key": testToken},
				}}
				wantOK = true
			case 1:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{}`),
					Secrets: map[string]string{},
				}}
			case 2:
				in = nil
				wantErr = true
			case 3:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{"instance_url":[]}`),
					Secrets: map[string]string{"api_key": testToken},
				}}
				wantErr = true
			case 4:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  validCfg,
					Secrets: map[string]string{"api_key": "bad\r\nkey"},
				}}
				wantErr = true
			case 5:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{"instance_url":"http://remote.invalid","workspace_slug":"personal"}`),
					Secrets: map[string]string{"api_key": testToken},
				}}
				wantErr = true
			case 6:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"bad/slug"}`, f.srv.URL)),
					Secrets: map[string]string{"api_key": testToken},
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
			if tr.closed.Load() == 0 {
				rt.Fatalf("op=%d did not close displaced client idle connections", op)
			}

			cli, ws, hub, _, gen := a.snapshot()
			if gen <= prevGen {
				rt.Fatalf("op=%d did not advance gen: got %d, prev %d", op, gen, prevGen)
			}
			if hub != nil {
				rt.Fatalf("op=%d kept non-nil hub: %#v", op, hub)
			}
			if wantOK {
				if !cli.configured() || cli.token != testToken || ws != "personal" || a.status()["state"] != "ok" {
					rt.Fatalf("op=%d expected configured ok state, got ws=%q status=%+v", op, ws, a.status())
				}
			} else {
				if cli.configured() || cli.token != "" || ws != "" {
					rt.Fatalf("op=%d leaked stale credentials: token=%q ws=%q", op, cli.token, ws)
				}
				if got := a.status()["state"]; got != "not_configured" {
					rt.Fatalf("op=%d status = %v, want not_configured", op, got)
				}
				a.record(prevGen, errToken)
				if got := a.status()["state"]; got != "not_configured" {
					rt.Fatalf("op=%d prevGen record polluted status to %v", op, got)
				}
			}
		}
	})
}
