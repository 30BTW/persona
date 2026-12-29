package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestInitWithoutHubCommitsDocumentOnce(t *testing.T) {
	f := newFakeOutline(t)
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"instance_url":"` + f.srv.URL + `"}`),
		Secrets: map[string]string{"api_token": testToken},
	}}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatal(err)
	}
	args := []byte(`{"collection_id":"personal","title":"Reading","text":"Notes"}`)
	for range 2 {
		out, err := a.doAction(t.Context(), "no-hub", "outline_create_document", args)
		if text, _ := out["text"].(string); err != nil || text == "" {
			t.Fatalf("create returned %v, %v", out, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.creates) != 1 {
		t.Fatalf("created %d documents, want 1", len(f.creates))
	}
}

type idleCloseTransport struct {
	http.RoundTripper
	onClose func()
}

func (tr idleCloseTransport) CloseIdleConnections() { tr.onClose() }

func TestInitReplacesOutlineState(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	params := func(config, token, dir string) *ext.Init {
		return &ext.Init{InitializeParams: wire.InitializeParams{
			Config:    json.RawMessage(config),
			Secrets:   map[string]string{"api_token": token},
			Extension: &wire.ExtensionInfo{DataDir: dir},
		}}
	}
	hub := &ext.Hub{}
	for _, tc := range []struct {
		name    string
		in      *ext.Init
		hub     *ext.Hub
		wantErr bool
	}{
		{"missing", nil, hub, true},
		{"config", params("{", testToken, ""), hub, true},
		{"token", params("{}", "bad token", ""), hub, true},
		{"url", params(`{"instance_url":"http://example.com"}`, testToken, ""), hub, true},
		{"store", params("{}", testToken, blocked), hub, true},
		{"empty store failure", params(`{"instance_url":""}`, "", blocked), nil, true},
		{"unconfigured", params(`{"instance_url":""}`, "", ""), nil, false},
		{"configured", params("{}", testToken, ""), hub, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp()
			if _, err := a.init(t.Context(), params("{}", testToken, ""), &ext.Hub{}); err != nil {
				t.Fatal(err)
			}
			old, _, receipts := a.snapshot()
			a.lastOK, a.lastErr = time.Now(), errToken
			closed := 0
			old.http.Transport = idleCloseTransport{old.http.Transport, func() {
				closed++
				if !a.mu.TryRLock() {
					t.Error("closing idle connections while holding the app lock")
					return
				}
				defer a.mu.RUnlock()
				if a.client == old {
					t.Error("old client still installed when closing idle connections")
				}
			}}
			_, err := a.init(t.Context(), tc.in, tc.hub)
			if (err != nil) != tc.wantErr {
				t.Fatalf("init error = %v, want error = %v", err, tc.wantErr)
			}
			a.record(old, errToken)
			c, gotHub, store := a.snapshot()
			if closed != 1 || c == old || store == receipts || !a.lastOK.IsZero() || a.lastErr != nil {
				t.Errorf("stale client, receipts or status after init; idle closes = %d", closed)
			}
			if tc.wantErr {
				if c != nil || gotHub != nil || store != nil || a.status()["state"] != "not_configured" {
					t.Error("failed init retained an active client or hub")
				}
				return
			}
			if c == nil || store == nil || (tc.hub == nil && gotHub != nil) || (tc.hub != nil && gotHub != tc.hub) {
				t.Error("incorrect client, hub or receipt store after init")
			}
		})
	}
}

func TestReadAfterFailedInitCannotUpdateNewAccount(t *testing.T) {
	a := newApp()
	if _, err := a.init(t.Context(), nil, nil); err == nil {
		t.Fatal("expected missing init to fail")
	}
	stale, _, _ := a.snapshot()
	in := &ext.Init{InitializeParams: wire.InitializeParams{Secrets: map[string]string{"api_token": testToken}}}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatal(err)
	}
	a.record(stale, errUnavailable)
	if got := a.status()["state"]; got != "ok" {
		t.Fatalf("stale read changed new account status to %v", got)
	}
}
