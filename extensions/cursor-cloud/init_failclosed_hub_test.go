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

type cursorCloseIdleTransport struct {
	base   http.RoundTripper
	closed atomic.Int32
}

func (tr *cursorCloseIdleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return tr.base.RoundTrip(req)
}

func (tr *cursorCloseIdleTransport) CloseIdleConnections() {
	tr.closed.Add(1)
}

type cursorSpyHub struct {
	invalidations atomic.Int32
}

func (h *cursorSpyHub) Invalidate(string) error {
	h.invalidations.Add(1)
	return nil
}

func TestCursorCloudInitClearsStaleHubWhenNil(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	spy := &cursorSpyHub{}
	a.mu.Lock()
	a.hub = spy
	a.mu.Unlock()

	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets:   map[string]string{"api_key": testKey},
		Extension: &wire.ExtensionInfo{ID: connectorID, Version: "0.1.0", DataDir: dir},
	}}, nil); err != nil {
		t.Fatalf("init with nil hub: %v", err)
	}

	a.mu.RLock()
	gotHub := a.hub
	a.mu.RUnlock()
	if gotHub != nil {
		t.Fatalf("stale hub survived init(..., nil): %#v", gotHub)
	}
	a.invalidate()
	if got := spy.invalidations.Load(); got != 0 {
		t.Fatalf("stale hub received %d invalidations after init(..., nil)", got)
	}
}

func TestCursorCloudInitFailClosedClearsPreviousCredentialsAndCaches(t *testing.T) {
	dir := t.TempDir()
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
				Config:    json.RawMessage(`{"default_model":123}`),
				Secrets:   map[string]string{"api_key": testKey},
				Extension: &wire.ExtensionInfo{ID: connectorID, Version: "0.1.0", DataDir: dir},
			}},
		},
		{
			name: "store_open_error",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    json.RawMessage(`{"default_model":"gpt-5"}`),
				Secrets:   map[string]string{"api_key": testKey},
				Extension: &wire.ExtensionInfo{ID: connectorID, Version: "0.1.0", DataDir: blockingFile},
			}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp()
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    json.RawMessage(`{"default_model":"claude-4","default_ref":"main","proxy":"http://user:pass@proxy.example.com:8080"}`),
				Secrets:   map[string]string{"api_key": testKey},
				Extension: &wire.ExtensionInfo{ID: connectorID, Version: "0.1.0", DataDir: dir},
			}}, nil); err != nil {
				t.Fatalf("seed init: %v", err)
			}
			spy := &cursorSpyHub{}
			tr := &cursorCloseIdleTransport{base: http.DefaultTransport}
			a.mu.Lock()
			prevCli := a.client
			prevCli.http.Transport = tr
			a.hub = spy
			a.repos = []repository{{URL: "https://github.com/org/repo"}}
			a.reposAt = time.Now()
			a.lastOK = time.Now()
			a.lastErr = errToken
			a.mu.Unlock()

			if _, err := a.init(t.Context(), tc.in, nil); err == nil {
				t.Fatalf("init(%s) unexpectedly succeeded", tc.name)
			}

			cli, cfg := a.api()
			if cli == prevCli || cli.key != "" || len(cli.secrets) != 0 {
				t.Fatalf("stale credentials survived failed init(%s): key=%q secrets=%d", tc.name, cli.key, len(cli.secrets))
			}
			if cfg.DefaultModel != "" || cfg.DefaultRef != "" || cfg.Proxy != "" {
				t.Fatalf("stale config survived failed init(%s): %+v", tc.name, cfg)
			}
			if tr.closed.Load() == 0 {
				t.Fatalf("old client idle connections were not closed on failed init(%s)", tc.name)
			}
			a.mu.RLock()
			gotHub := a.hub
			gotRepos := a.repos
			gotReposAt := a.reposAt
			a.mu.RUnlock()
			if gotHub != nil {
				t.Fatalf("stale hub survived failed init(%s): %#v", tc.name, gotHub)
			}
			if len(gotRepos) != 0 || !gotReposAt.IsZero() {
				t.Fatalf("stale repository cache survived failed init(%s): repos=%d reposAt=%v", tc.name, len(gotRepos), gotReposAt)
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

			// Superseded in-flight work from prevCli must not pollute status.
			a.recordFor(prevCli, errToken)
			if got := a.status()["state"]; got != "not_configured" {
				t.Fatalf("stale prevCli recordFor polluted status to %v", got)
			}
			a.invalidate()
			if got := spy.invalidations.Load(); got != 0 {
				t.Fatalf("stale hub received %d invalidations after failed init(%s)", got, tc.name)
			}
		})
	}
}

func TestCursorCloudInitRapidFailClosedAndHubInvariant(t *testing.T) {
	dir := t.TempDir()
	blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockingFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		a := newApp()
		steps := rapid.IntRange(2, 12).Draw(rt, "steps")
		for range steps {
			spy := &cursorSpyHub{}
			tr := &cursorCloseIdleTransport{base: http.DefaultTransport}
			a.mu.Lock()
			prevCli := a.client
			if prevCli != nil && prevCli.http != nil {
				prevCli.http.Transport = tr
			}
			a.hub = spy
			a.repos = []repository{{URL: "https://github.com/org/repo"}}
			a.reposAt = time.Now()
			a.mu.Unlock()

			op := rapid.IntRange(0, 4).Draw(rt, "op")
			var (
				in      *ext.Init
				wantErr bool
				wantOK  bool
			)
			switch op {
			case 0:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:    json.RawMessage(`{"default_model":"claude-4"}`),
					Secrets:   map[string]string{"api_key": testKey},
					Extension: &wire.ExtensionInfo{ID: connectorID, Version: "0.1.0", DataDir: dir},
				}}
				wantOK = true
			case 1:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:    json.RawMessage(`{}`),
					Secrets:   map[string]string{},
					Extension: &wire.ExtensionInfo{ID: connectorID, Version: "0.1.0", DataDir: dir},
				}}
			case 2:
				in = nil
				wantErr = true
			case 3:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:    json.RawMessage(`[]`),
					Secrets:   map[string]string{"api_key": testKey},
					Extension: &wire.ExtensionInfo{ID: connectorID, Version: "0.1.0", DataDir: dir},
				}}
				wantErr = true
			case 4:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:    json.RawMessage(`{}`),
					Secrets:   map[string]string{"api_key": testKey},
					Extension: &wire.ExtensionInfo{ID: connectorID, Version: "0.1.0", DataDir: blockingFile},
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

			cli, cfg := a.api()
			if cli == prevCli {
				rt.Fatalf("op=%d reused displaced client pointer", op)
			}
			a.mu.RLock()
			gotHub := a.hub
			gotRepos := len(a.repos)
			a.mu.RUnlock()
			if gotHub != nil {
				rt.Fatalf("op=%d retained stale hub after init(..., nil)", op)
			}
			if gotRepos != 0 {
				rt.Fatalf("op=%d retained stale repo cache (%d entries)", op, gotRepos)
			}
			if wantOK {
				if cli.key != testKey || cfg.DefaultModel != "claude-4" || a.status()["state"] != "ok" {
					rt.Fatalf("op=%d expected configured ok state, got key=%q cfg=%+v status=%+v", op, cli.key, cfg, a.status())
				}
			} else {
				if cli.key != "" || cfg.DefaultModel != "" || cfg.Proxy != "" {
					rt.Fatalf("op=%d leaked stale credentials/config: key=%q cfg=%+v", op, cli.key, cfg)
				}
				if got := a.status()["state"]; got != "not_configured" {
					rt.Fatalf("op=%d status = %v, want not_configured", op, got)
				}
				a.recordFor(prevCli, errToken)
				if got := a.status()["state"]; got != "not_configured" {
					rt.Fatalf("op=%d prevCli recordFor polluted status to %v", op, got)
				}
			}
		}
	})
}
