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

type bookstackCloseIdleTransport struct {
	base   http.RoundTripper
	closed atomic.Int32
}

func (tr *bookstackCloseIdleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return tr.base.RoundTrip(req)
}

func (tr *bookstackCloseIdleTransport) CloseIdleConnections() {
	tr.closed.Add(1)
}

func TestBookStackInitClosesIdleConnectionsOnRotationAndClear(t *testing.T) {
	f := newFakeBookStack(t)
	a := newApp()
	cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})

	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfg,
		Secrets: map[string]string{"token_id": testTokenID, "token_secret": testTokenSecret},
	}}, nil); err != nil {
		t.Fatalf("seed init: %v", err)
	}
	tr1 := &bookstackCloseIdleTransport{base: http.DefaultTransport}
	a.mu.Lock()
	a.client.http.Transport = tr1
	a.mu.Unlock()

	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfg,
		Secrets: map[string]string{"token_id": "synthetic-id-2", "token_secret": "synthetic-secret-2"},
	}}, nil); err != nil {
		t.Fatalf("rotate init: %v", err)
	}
	if tr1.closed.Load() == 0 {
		t.Fatal("credential rotation did not close idle connections on displaced client")
	}

	tr2 := &bookstackCloseIdleTransport{base: http.DefaultTransport}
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

func TestBookStackInitFailClosedClearsPreviousCredentialsAndFencesClient(t *testing.T) {
	f := newFakeBookStack(t)
	validCfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})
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
				Config:  json.RawMessage(`[]`),
				Secrets: map[string]string{"token_id": testTokenID, "token_secret": testTokenSecret},
			}},
		},
		{
			name: "invalid_instance_url",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"instance_url":"http://remote.invalid"}`),
				Secrets: map[string]string{"token_id": testTokenID, "token_secret": testTokenSecret},
			}},
		},
		{
			name: "invalid_token_id",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  validCfg,
				Secrets: map[string]string{"token_id": "bad:id", "token_secret": testTokenSecret},
			}},
		},
		{
			name: "invalid_token_secret",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  validCfg,
				Secrets: map[string]string{"token_id": testTokenID, "token_secret": "bad\nsecret"},
			}},
		},
		{
			name: "store_open_error_configured",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    validCfg,
				Secrets:   map[string]string{"token_id": testTokenID, "token_secret": testTokenSecret},
				Extension: &wire.ExtensionInfo{ID: connectorID, Version: about.Version, DataDir: blockingFile},
			}},
		},
		{
			name: "store_open_error_blank",
			in: &ext.Init{InitializeParams: wire.InitializeParams{
				Config:    json.RawMessage(`{}`),
				Secrets:   map[string]string{},
				Extension: &wire.ExtensionInfo{ID: connectorID, Version: about.Version, DataDir: blockingFile},
			}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp()
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  validCfg,
				Secrets: map[string]string{"token_id": testTokenID, "token_secret": testTokenSecret},
			}}, nil); err != nil {
				t.Fatalf("seed init: %v", err)
			}
			tr := &bookstackCloseIdleTransport{base: http.DefaultTransport}
			a.mu.Lock()
			prevCli := a.client
			prevCli.http.Transport = tr
			a.lastOK = time.Now()
			a.lastErr = errToken
			a.mu.Unlock()

			if _, err := a.init(t.Context(), tc.in, nil); err == nil {
				t.Fatalf("init(%s) unexpectedly succeeded", tc.name)
			}

			cli, hub, _ := a.snapshot()
			if cli == prevCli || cli.configured() || cli.base != "" || cli.tokenID != "" || cli.tokenSecret != "" {
				t.Fatalf("stale credentials survived failed init(%s): base=%q id=%q secret=%q",
					tc.name, cli.base, cli.tokenID, cli.tokenSecret)
			}
			if hub != nil {
				t.Fatalf("stale hub survived failed init(%s): %#v", tc.name, hub)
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

			// Superseded in-flight work from prevCli must not pollute status.
			a.record(prevCli, errToken)
			a.mu.RLock()
			leakedErr := a.lastErr
			a.mu.RUnlock()
			if leakedErr != nil {
				t.Fatalf("stale prevCli record polluted lastErr: %v", leakedErr)
			}
		})
	}
}

func TestBookStackInitRapidFailClosedAndIdleClose(t *testing.T) {
	f := newFakeBookStack(t)
	validCfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})

	rapid.Check(t, func(rt *rapid.T) {
		a := newApp()
		steps := rapid.IntRange(2, 12).Draw(rt, "steps")
		for range steps {
			tr := &bookstackCloseIdleTransport{base: http.DefaultTransport}
			a.mu.Lock()
			prevCli := a.client
			if prevCli != nil && prevCli.http != nil {
				prevCli.http.Transport = tr
			}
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
					Secrets: map[string]string{"token_id": testTokenID, "token_secret": testTokenSecret},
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
					Config:  json.RawMessage(`{"instance_url":123}`),
					Secrets: map[string]string{"token_id": testTokenID, "token_secret": testTokenSecret},
				}}
				wantErr = true
			case 4:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(`{"instance_url":"http://remote.invalid"}`),
					Secrets: map[string]string{"token_id": testTokenID, "token_secret": testTokenSecret},
				}}
				wantErr = true
			case 5:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  validCfg,
					Secrets: map[string]string{"token_id": "bad:id", "token_secret": testTokenSecret},
				}}
				wantErr = true
			case 6:
				in = &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  validCfg,
					Secrets: map[string]string{"token_id": testTokenID, "token_secret": "bad\r\nsecret"},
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

			cli, _, _ := a.snapshot()
			if cli == prevCli {
				rt.Fatalf("op=%d reused previous client pointer", op)
			}
			if wantOK {
				if !cli.configured() || cli.tokenID != testTokenID || a.status()["state"] != "ok" {
					rt.Fatalf("op=%d expected configured ok state, got status=%+v", op, a.status())
				}
			} else {
				if cli.configured() || cli.tokenID != "" || cli.tokenSecret != "" || cli.base != "" {
					rt.Fatalf("op=%d leaked stale credentials: base=%q id=%q", op, cli.base, cli.tokenID)
				}
				if got := a.status()["state"]; got != "not_configured" {
					rt.Fatalf("op=%d status = %v, want not_configured", op, got)
				}
				a.record(prevCli, errToken)
				a.mu.RLock()
				leakedErr := a.lastErr
				a.mu.RUnlock()
				if leakedErr != nil {
					rt.Fatalf("op=%d prevCli record polluted lastErr: %v", op, leakedErr)
				}
			}
		}
	})
}
