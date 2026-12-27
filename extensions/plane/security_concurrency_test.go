package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newInitPlaneServer(t *testing.T) (*httptest.Server, *fakePlane) {
	t.Helper()
	f := newFakePlane(t)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/api/v1")
		f.srv.Config.Handler.ServeHTTP(w, r2)
	}))
	t.Cleanup(proxy.Close)
	return proxy, f
}

func TestInitNilSafetyTypedNilHubAndReinitReset(t *testing.T) {
	t.Run("nil init and zero app guards", func(t *testing.T) {
		a := newApp()
		if _, err := a.init(t.Context(), nil, nil); err == nil {
			t.Fatal("init(nil) succeeded")
		}
		var nilApp *app
		if st := nilApp.status(); st["state"] != "not_configured" {
			t.Fatalf("nil app status = %v", st)
		}
		zero := &app{}
		if st := zero.status(); st["state"] != "not_configured" {
			t.Fatalf("zero app status = %v", st)
		}
		if _, err := zero.render(t.Context(), nil); err == nil {
			t.Fatal("render(nil) succeeded")
		}
		if _, err := zero.action(t.Context(), nil); err == nil {
			t.Fatal("action(nil) succeeded")
		}
		if _, err := zero.callTool(t.Context(), "plane_projects", []byte(`{}`)); err == nil {
			t.Fatal("zero app callTool succeeded")
		}
		if _, err := zero.doAction(t.Context(), "req-zero", "plane_update_work_item", []byte(`{"workspace_slug":"personal","project_id":"project-1","work_item_id":"item-1","priority":"low"}`)); err == nil {
			t.Fatal("zero app doAction succeeded")
		}
	})

	t.Run("typed-nil hub does not panic on write invalidation", func(t *testing.T) {
		srv, _ := newInitPlaneServer(t)
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"personal"}`, srv.URL)),
			Secrets: map[string]string{"api_key": testToken},
		}}
		var nilHub *ext.Hub
		if _, err := a.init(t.Context(), in, nilHub); err != nil {
			t.Fatalf("init with nil hub: %v", err)
		}
		if _, err := a.doAction(t.Context(), "typed-nil-hub-1", "plane_update_work_item", []byte(`{"project_id":"project-1","work_item_id":"item-1","priority":"low"}`)); err != nil {
			t.Fatalf("doAction after init with nil hub failed: %v", err)
		}
	})

	t.Run("empty re-init clears credentials workspace and stale error state", func(t *testing.T) {
		srv, _ := newInitPlaneServer(t)
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"personal"}`, srv.URL)),
			Secrets: map[string]string{"api_key": testToken},
		}}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatalf("initial init: %v", err)
		}
		if _, err := a.callTool(t.Context(), "plane_projects", []byte(`{}`)); err != nil {
			t.Fatalf("initial callTool: %v", err)
		}
		// Record an auth error before empty re-init.
		_, _, _, _, oldGen := a.snapshot()
		a.record(oldGen, errToken)
		if st := a.status(); st["state"] != "not_signed_in" {
			t.Fatalf("status before reset = %v, want not_signed_in", st)
		}

		// Re-init with empty/whitespace credentials must clear everything.
		emptyIn := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"   ","workspace_slug":"   "}`),
			Secrets: map[string]string{"api_key": " \t\r\n "},
		}}
		if _, err := a.init(t.Context(), emptyIn, nil); err != nil {
			t.Fatalf("empty re-init: %v", err)
		}
		st := a.status()
		if st["state"] != "not_configured" {
			t.Fatalf("status after empty re-init = %v, want not_configured", st)
		}
		if _, hasErr := st["error"]; hasErr {
			t.Fatalf("stale error survived empty re-init: %v", st)
		}
		if _, hasSync := st["last_sync"]; hasSync {
			t.Fatalf("stale last_sync survived empty re-init: %v", st)
		}
		if _, err := a.callTool(t.Context(), "plane_projects", []byte(`{}`)); err == nil {
			t.Fatal("callTool succeeded after empty re-init")
		}
		// Stale generation error must not overwrite reset health.
		a.record(oldGen, errUnavailable)
		if st := a.status(); st["state"] != "not_configured" || st["error"] != nil {
			t.Fatalf("stale generation polluted status: %v", st)
		}
	})

	t.Run("valid re-init resets stale error and context.Canceled does not poison status", func(t *testing.T) {
		srv, _ := newInitPlaneServer(t)
		a := newApp()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"personal"}`, srv.URL)),
			Secrets: map[string]string{"api_key": testToken},
		}}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatal(err)
		}
		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := a.callTool(cctx, "plane_projects", []byte(`{}`)); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled callTool err = %v, want context.Canceled", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("context.Canceled poisoned status: %v", st)
		}

		_, _, _, _, gen1 := a.snapshot()
		a.record(gen1, errRateLimited)
		if st := a.status(); st["state"] != "rate_limited" {
			t.Fatalf("status = %v, want rate_limited", st)
		}
		if _, err := a.init(t.Context(), in, nil); err != nil {
			t.Fatal(err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("valid re-init left stale error: %v", st)
		}
		// Old generation cannot poison new generation.
		a.record(gen1, errToken)
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("stale generation poisoned new config: %v", st)
		}
	})
}

func TestConcurrentInitAndOperationsRaceFree(t *testing.T) {
	srv, _ := newInitPlaneServer(t)
	a := newApp()
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"personal"}`, srv.URL)),
		Secrets: map[string]string{"api_key": testToken},
	}}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 5 {
				switch idx % 4 {
				case 0:
					_, _ = a.init(t.Context(), in, nil)
				case 1:
					_, _ = a.callTool(t.Context(), "plane_projects", []byte(`{}`))
				case 2:
					_, _ = a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
				case 3:
					id := fmt.Sprintf("race-%d-%d", idx, j)
					_, _ = a.doAction(t.Context(), id, "plane_update_work_item", []byte(`{"project_id":"project-1","work_item_id":"item-1","priority":"low"}`))
				}
				_ = a.status()
			}
		}(i)
	}
	wg.Wait()
}

func TestAPIKeyValidationAndTrimming(t *testing.T) {
	t.Run("trims ordinary surrounding whitespace end to end", func(t *testing.T) {
		srv, f := newInitPlaneServer(t)
		for _, raw := range []string{
			"  " + testToken + "\n",
			"\t" + testToken + "\r\n",
			" \r\n\t " + testToken + " \t\n ",
		} {
			got, err := parseAPIKey(raw)
			if err != nil || got != testToken {
				t.Fatalf("parseAPIKey(%q) = (%q, %v), want (%q, nil)", raw, got, err, testToken)
			}
			a := newApp()
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"personal"}`, srv.URL)),
				Secrets: map[string]string{"api_key": raw},
			}}
			if _, err := a.init(t.Context(), in, nil); err != nil {
				t.Fatalf("init(%q) failed: %v", raw, err)
			}
			if st := a.status()["state"]; st != "ok" {
				t.Fatalf("status after init(%q) = %v, want ok", raw, st)
			}
			if _, err := a.callTool(t.Context(), "plane_projects", []byte(`{}`)); err != nil {
				t.Fatalf("callTool with trimmed key %q failed: %v", raw, err)
			}
			c := newClient(f.srv.URL, raw)
			if _, err := c.projects(t.Context(), "personal", ""); err != nil {
				t.Fatalf("newClient(%q).projects failed: %v", raw, err)
			}
		}
	})

	t.Run("treats whitespace-only keys as unconfigured and defaults whitespace-only URL", func(t *testing.T) {
		for _, raw := range []string{"", "   ", "\t\r\n  "} {
			got, err := parseAPIKey(raw)
			if err != nil || got != "" {
				t.Fatalf("parseAPIKey(%q) = (%q, %v), want (\"\", nil)", raw, got, err)
			}
			for _, cfg := range []string{
				`{"instance_url":"   ","workspace_slug":"personal"}`,
				`{"instance_url":"https://api.plane.so","workspace_slug":"personal"}`,
				`{"instance_url":"   ","workspace_slug":"   "}`,
			} {
				a := newApp()
				in := &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(cfg),
					Secrets: map[string]string{"api_key": raw},
				}}
				if _, err := a.init(t.Context(), in, nil); err != nil {
					t.Fatalf("init(%s, %q) failed: %v", cfg, raw, err)
				}
				if st := a.status()["state"]; st != "not_configured" {
					t.Fatalf("status(%s, %q) = %v, want not_configured", cfg, raw, st)
				}
				if _, err := a.callTool(t.Context(), "plane_projects", []byte(`{"workspace_slug":"personal"}`)); err == nil || errors.Is(err, errInvalidToken) {
					t.Fatalf("callTool(%s, %q) err = %v, want unconfigured error", cfg, raw, err)
				}
			}
		}
	})

	t.Run("rejects internal whitespace control characters leading/trailing NUL DEL and BiDi", func(t *testing.T) {
		for _, bad := range []string{
			"tok\r\nX-Injected: 1",
			"  tok\r\nX-Injected: 1\n",
			"tok\nnext",
			"tok\x00null",
			"tok space",
			"  tok space\n",
			"tok\tspace",
			"tok\u00a0space",
			"\x00valid-key",
			"valid-key\x00",
			"  \x00valid-key\n",
			"\x7fvalid-key",
			"valid-key\x7f",
			"  \x00  ",
			"  \x7f  ",
			"tok\u202enext",
			"\u202evalid-key",
			"valid-key\u202e",
			"  \u200evalid-key\n",
			"\u2066valid-key\u2069",
			"  \u202e  ",
			string([]byte{0xff, 0xfe}),
		} {
			if _, err := parseAPIKey(bad); !errors.Is(err, errInvalidToken) {
				t.Fatalf("parseAPIKey(%q) err = %v, want errInvalidToken", bad, err)
			}
			a := newApp()
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"instance_url":"https://api.plane.so","workspace_slug":"personal"}`),
				Secrets: map[string]string{"api_key": bad},
			}}
			if _, err := a.init(t.Context(), in, nil); !errors.Is(err, errInvalidToken) {
				t.Fatalf("init(%q) err = %v, want errInvalidToken", bad, err)
			}
			c := newClient("https://api.plane.so/api/v1", bad)
			if _, err := c.projects(t.Context(), "personal", ""); !errors.Is(err, errInvalidToken) {
				t.Fatalf("client(%q).projects err = %v, want errInvalidToken", bad, err)
			}
			badApp := &app{client: c, workspace: "personal", receipts: newWriteStore("")}
			if st := badApp.status()["state"]; st != "not_signed_in" {
				t.Fatalf("status for invalid key %q = %v, want not_signed_in", bad, st)
			}
		}
	})
}

func TestInstanceURLRedirectRedactionBodyAndPathBoundaries(t *testing.T) {
	t.Run("instanceURL rejects unsafe URLs and accepts clean HTTPS or loopback", func(t *testing.T) {
		for _, good := range []string{
			"  https://api.plane.so  \n",
			"https://plane.example.com/subpath/",
			"http://localhost:8080",
			"http://127.0.0.1:8080/api/v1",
			"http://[::1]:8080",
		} {
			if _, err := instanceURL(good); err != nil {
				t.Fatalf("instanceURL(%q) failed: %v", good, err)
			}
		}
		for _, bad := range []string{
			"",
			"   ",
			"http://plane.example.com",
			"https://user:pass@plane.example.com",
			"https://api.plane.so?",
			"https://api.plane.so?a=1",
			"https://api.plane.so#",
			"https://api.plane.so#frag",
			"https://api.plane.so/a\\b",
			"https://api.plane.so/a b",
			"https://api.plane.so/\u202eevil",
			"https://api.plane.so\x00",
			"  \x00  ",
			"https://api.plane.so:",
			"https://api.plane.so:0",
			"https://api.plane.so:99999",
			"https://api.plane.so/a/../b",
			"https://api.plane.so/%2e%2e/b",
			"https://api.plane.so/a%2fb",
			"https://0.0.0.0",
			"https://[::]",
			"https://169.254.169.254",
			"https://[fe80::1]",
			"https://224.0.0.1",
			"https://api.plane.so/" + strings.Repeat("a", 2100),
		} {
			if got, err := instanceURL(bad); err == nil {
				t.Fatalf("instanceURL(%q) accepted -> %q", bad, got)
			}
		}
	})

	t.Run("path traversal IDs rejected before reaching network", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		c := newClient(srv.URL, testToken)
		for _, badID := range []string{
			"", ".", "..", "a/b", "a\\b", "a%2eb", "a?x=1", "a#frag",
			" id", "id ", "a b", "a\tb", "id\x00", "id\n", "id\x7f",
			"id\u202e", strings.Repeat("x", 129), string([]byte{0xff}),
		} {
			if err := validID(badID); err == nil {
				t.Fatalf("validID(%q) accepted", badID)
			}
			if _, err := c.workItems(t.Context(), "personal", badID, ""); err == nil {
				t.Fatalf("workItems accepted bad project ID %q", badID)
			}
			if _, err := c.workItem(t.Context(), "personal", "project-1", badID); err == nil {
				t.Fatalf("workItem accepted bad item ID %q", badID)
			}
			if _, err := c.states(t.Context(), "personal", badID); err == nil {
				t.Fatalf("states accepted bad project ID %q", badID)
			}
		}
		if hits.Load() != 0 {
			t.Fatalf("bad IDs caused %d outbound requests", hits.Load())
		}
	})

	t.Run("no-redirect does not leak API key to redirect target", func(t *testing.T) {
		var targetHits atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
		}))
		defer redirector.Close()

		c := newClient(redirector.URL, testToken)
		if _, err := c.projects(t.Context(), "personal", ""); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
			t.Fatalf("redirect returned %v, want HTTP 302 error", err)
		}
		if targetHits.Load() != 0 {
			t.Fatalf("redirect target was hit %d times", targetHits.Load())
		}
	})

	t.Run("rejects oversized body and empty or null JSON responses", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/workspaces/big/projects/":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(strings.Repeat("a", maxResponseBytes+10)))
			case "/workspaces/empty/projects/":
				w.WriteHeader(http.StatusOK)
			case "/workspaces/nullbody/projects/":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("  null  "))
			case "/workspaces/nocontent/projects/":
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		c := newClient(srv.URL, testToken)
		if _, err := c.projects(t.Context(), "big", ""); err == nil || !strings.Contains(err.Error(), "oversized") {
			t.Fatalf("oversized err = %v", err)
		}
		for _, ws := range []string{"empty", "nullbody", "nocontent"} {
			if _, err := c.projects(t.Context(), ws, ""); err == nil {
				t.Fatalf("workspace %s unexpectedly succeeded with empty/null/204 body", ws)
			}
		}
	})

	t.Run("redacts API key and proxy credentials from transport errors and status", func(t *testing.T) {
		t.Setenv("HTTPS_PROXY", "http://proxyuser:p@ss-word-99@proxy.invalid:8080")
		secretKey := "plane-secret-key-xyz"
		rawErr := errors.New("Post \"https://user:urlpass@plane.invalid/x\": proxyconnect http://proxyuser:p@ss-word-99@proxy.invalid:8080 X-API-Key: " + secretKey + " Bearer b-tok Basic dXNlcjpw")
		san := sanitizeTransportError(t.Context(), rawErr, secretKey)
		msg := san.Error()
		for _, leaked := range []string{secretKey, "p@ss-word-99", "urlpass", "b-tok", "dXNlcjpw"} {
			if strings.Contains(msg, leaked) {
				t.Fatalf("sanitized transport error leaked %q: %s", leaked, msg)
			}
		}
		a := &app{client: newClient("https://api.plane.so/api/v1", secretKey), workspace: "personal", receipts: newWriteStore("")}
		a.record(0, rawErr)
		statusErr, _ := a.status()["error"].(string)
		for _, leaked := range []string{secretKey, "p@ss-word-99", "urlpass"} {
			if strings.Contains(statusErr, leaked) {
				t.Fatalf("status error leaked %q: %s", leaked, statusErr)
			}
		}
	})

	t.Run("outbound same-origin check rejects path escape", func(t *testing.T) {
		c := newClient("https://api.plane.so/api/v1", testToken)
		for _, badPath := range []string{"//evil.example/x", "http://evil.example/x", "/ok?x=1", "/ok#frag", "/a\\b"} {
			if err := c.do(t.Context(), http.MethodGet, badPath, nil, nil, nil); err == nil {
				t.Fatalf("client.do accepted bad path %q", badPath)
			}
		}
	})
}

func TestStrictJSONUnicodeSimpleFoldAndForwardCompat(t *testing.T) {
	t.Run("decode rejects duplicate, case-folded, Unicode SimpleFold, unknown, and trailing JSON", func(t *testing.T) {
		for _, bad := range []string{
			`{"project_id":"p1","project_id":"p2"}`,
			`{"project_id":"p1","PROJECT_ID":"p2"}`,
			`{"PROJECT_ID":"p1"}`,
			`{"workspace_slug":"a","work` + "\u017f" + `pace_slug":"b"}`,    // U+017F Latin small letter long s folds to 's'
			`{"work_item_id":"1","wor` + "\u212a" + `_item_id":"2"}`,        // U+212A Kelvin sign folds to 'k'
			`{"work` + "\u017f" + `pace_slug":"a"}`,                         // Unicode-folded single key rejected by lowercaseKeysOnly
			`{"project_id":"p1","unknown_field":1}`,                         // unknown field
			`[]`,                                                            // non-object
			`123`,                                                           // non-object
			`{"project_id":"p1"} {"project_id":"p2"}`,                       // trailing object
			`{"project_id":"p1"} 123`,                                       // trailing token
			strings.Repeat(`{"a":`, 70) + `{}` + strings.Repeat(`}`, 70),    // excessive depth
			`{"project_id":"` + strings.Repeat("a", maxArgsBytes+10) + `"}`, // oversized
		} {
			var out createArgs
			if err := decode(json.RawMessage(bad), &out); err == nil {
				t.Fatalf("decode accepted invalid JSON %q", bad)
			}
		}
	})

	t.Run("connector hub envelope rejects Unicode-folded duplicates but stays forward-compatible with unknown fields", func(t *testing.T) {
		f := newFakePlane(t)
		a := f.app()

		// Unknown top-level hub field must succeed (forward compatibility).
		res, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"contribution":"plane","name":"plane_projects","args":{},"future_hub_field":{"nested":"ok"}}`))
		if err != nil || res == nil {
			t.Fatalf("connector rejected forward-compatible unknown hub field: %v", err)
		}

		// Duplicate and Unicode SimpleFold keys in envelope or nested object must be rejected.
		for _, bad := range []string{
			`{"name":"plane_projects","name":"plane_work_items"}`,
			`{"name":"plane_projects","NAME":"plane_work_items"}`,
			`{"request_id":"a","reque` + "\u017f" + `t_id":"b","name":"plane_update_work_item","args":{}}`,
			`{"name":"plane_projects","extra":{"k":1,"` + "\u212a" + `":2}}`,
			`{"name":"plane_projects"} {"trailing":true}`,
			`["not-an-object"]`,
		} {
			if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(bad)); err == nil {
				t.Fatalf("connector accepted malformed envelope %q", bad)
			}
		}
	})

	t.Run("init rejects duplicate Unicode-folded config keys while accepting unknown config keys", func(t *testing.T) {
		f := newFakePlane(t)
		a := newApp()
		okIn := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q,"workspace_slug":"personal","future_flag":true}`, f.srv.URL)),
			Secrets: map[string]string{"api_key": testToken},
		}}
		if _, err := a.init(t.Context(), okIn, nil); err != nil {
			t.Fatalf("init rejected unknown forward-compat config field: %v", err)
		}
		badIn := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"https://api.plane.so","in` + "\u017f" + `tance_url":"https://evil.example","workspace_slug":"personal"}`),
			Secrets: map[string]string{"api_key": testToken},
		}}
		if _, err := a.init(t.Context(), badIn, nil); err == nil {
			t.Fatal("init accepted Unicode-folded duplicate config key")
		}
	})
}

func TestWriteStoreSecurityHashingRollbackSymlinksAndDraftBounds(t *testing.T) {
	t.Run("hashed keys avoid plaintext leak and stay below maxReceiptFile at full capacity", func(t *testing.T) {
		dir := t.TempDir()
		f := newFakePlane(t)
		a := f.app()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = store

		secretDesc := "TOP-SECRET-DESCRIPTION-" + strings.Repeat("x", 9000)
		args, _ := json.Marshal(createArgs{ProjectID: "project-1", Name: "Sensitive Task", Description: secretDesc})
		if _, err := a.doAction(t.Context(), "hash-1", "plane_create_work_item", args); err != nil {
			t.Fatalf("create failed: %v", err)
		}
		rawDisk, err := os.ReadFile(store.path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rawDisk), "TOP-SECRET-DESCRIPTION") {
			t.Fatal("write-receipts.json persisted plaintext description")
		}
		var onDisk map[string]writeReceipt
		if err := json.Unmarshal(rawDisk, &onDisk); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(onDisk["hash-1"].Key, "sha256:") {
			t.Fatalf("receipt key = %q, want sha256: prefix", onDisk["hash-1"].Key)
		}

		// Reload and replay with equivalent explicit workspace_slug must reuse receipt.
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = reloaded
		argsWithWS, _ := json.Marshal(createArgs{WorkspaceSlug: "personal", ProjectID: "project-1", Name: "Sensitive Task", Description: secretDesc})
		if _, err := a.doAction(t.Context(), "hash-1", "plane_create_work_item", argsWithWS); err != nil {
			t.Fatalf("replay after restart failed: %v", err)
		}
		if f.creates != 1 {
			t.Fatalf("creates = %d, want 1", f.creates)
		}

		// Switching workspace with omitted workspace_slug must fail mismatch check.
		a.mu.Lock()
		a.workspace = "other-ws"
		a.mu.Unlock()
		if _, err := a.doAction(t.Context(), "hash-1", "plane_create_work_item", args); err == nil {
			t.Fatal("replay across switched workspace succeeded")
		}
	})

	t.Run("done persist failure rolls back in-memory receipt to pending (root-safe writeFn)", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		writes := 0
		store.writeFn = func(path string, data []byte) error {
			writes++
			if writes == 2 {
				return errors.New("simulated disk full on done persist")
			}
			return os.WriteFile(path, data, 0o600)
		}
		if _, _, err := store.commitCtx(t.Context(), "rb-1", "k1", "k1", func() (string, error) {
			return "Created #1", nil
		}); err == nil || !strings.Contains(err.Error(), "inspect") {
			t.Fatalf("expected inspect error on done persist failure, got %v", err)
		}
		// Retry in same process MUST see pending (unknown outcome), NOT done.
		if _, _, err := store.commitCtx(t.Context(), "rb-1", "k1", "k1", func() (string, error) {
			t.Fatal("fn re-executed after done-persist rollback")
			return "", nil
		}); err == nil || !strings.Contains(err.Error(), "inspect") {
			t.Fatalf("retry after rollback returned %v, want pending unknown-outcome error", err)
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.entries["rb-1"].Status != "pending" {
			t.Fatalf("disk status = %q, want pending", reloaded.entries["rb-1"].Status)
		}
	})

	t.Run("rejects symlinks directories oversized files duplicate nested keys and preserves top-level case sensitivity", func(t *testing.T) {
		// Symlinked data directory.
		parent := t.TempDir()
		realDir := filepath.Join(parent, "real")
		if err := os.MkdirAll(realDir, 0o700); err != nil {
			t.Fatal(err)
		}
		linkDir := filepath.Join(parent, "linkdir")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(linkDir); err == nil {
			t.Fatal("openWriteStore accepted symlinked data directory")
		}

		// Symlinked write-receipts.json.
		dir1 := t.TempDir()
		outside := filepath.Join(t.TempDir(), "target.json")
		if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir1, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir1); err == nil {
			t.Fatal("openWriteStore accepted symlinked receipt file")
		}
		// write() also refuses symlink target.
		sWrite := newWriteStore(filepath.Join(dir1, "write-receipts.json"))
		if err := sWrite.write(); err == nil {
			t.Fatal("writeStore.write accepted symlink target")
		}

		// Directory standing in for write-receipts.json (root-safe write failure too).
		dir2 := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir2, "write-receipts.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir2); err == nil {
			t.Fatal("openWriteStore accepted directory as receipt file")
		}

		// Oversized file rejected before full read.
		dir3 := t.TempDir()
		f, err := os.Create(filepath.Join(dir3, "write-receipts.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(maxReceiptFile + 1024); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
		if _, err := openWriteStore(dir3); err == nil {
			t.Fatal("openWriteStore accepted oversized receipt file")
		}

		// Case-sensitive top-level request_ids coexist, while folded nested receipt fields fail.
		dir4 := t.TempDir()
		validMixedCase := `{"Req-1":{"key":"k1","status":"done"},"req-1":{"key":"k2","status":"done"}}`
		if err := os.WriteFile(filepath.Join(dir4, "write-receipts.json"), []byte(validMixedCase), 0o600); err != nil {
			t.Fatal(err)
		}
		loaded, err := openWriteStore(dir4)
		if err != nil || len(loaded.entries) != 2 {
			t.Fatalf("case-sensitive top-level request_ids failed: %v %+v", err, loaded)
		}

		for _, badJSON := range []string{
			`{"Req-1":{"key":"k1","status":"done"},"Req-1":{"key":"k2","status":"done"}}`,
			`{"Req-1":{"key":"k1","status":"done","STATUS":"pending"}}`,
			`{"Req-1":{"key":"k1","status":"done","` + "\u017f" + `tatus":"pending"}}`,
			`{"Req-1":{"key":"","status":"done"}}`,
			`{"bad\nid":{"key":"k1","status":"done"}}`,
		} {
			if err := os.WriteFile(filepath.Join(dir4, "write-receipts.json"), []byte(badJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(dir4); err == nil {
				t.Fatalf("openWriteStore accepted invalid JSON %q", badJSON)
			}
		}

		// More than maxReceipts (256) entries on disk must be rejected.
		tooMany := make(map[string]writeReceipt, maxReceipts+1)
		for i := range maxReceipts + 1 {
			tooMany[fmt.Sprintf("r-%03d", i)] = writeReceipt{Key: "sha256:abc", Status: "done"}
		}
		tooManyRaw, _ := json.Marshal(tooMany)
		if err := os.WriteFile(filepath.Join(dir4, "write-receipts.json"), tooManyRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir4); err == nil {
			t.Fatal("openWriteStore accepted >256 receipt entries")
		}
	})

	t.Run("legacy plaintext done receipt replays cleanly and rejects mismatch", func(t *testing.T) {
		dir := t.TempDir()
		legacyArgs, _ := json.Marshal(updateArgs{ProjectID: "project-1", WorkItemID: "item-1", Priority: "high"})
		legacyRaw, _ := json.Marshal(map[string]writeReceipt{
			"legacy-done-1": {Key: "plane_update_work_item:" + string(legacyArgs), Status: "done", Text: "Updated Plane work item item-1"},
		})
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), legacyRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore legacy done: %v", err)
		}
		f := newFakePlane(t)
		f.srv.Close() // server offline: replay must not touch network
		a := f.app()
		a.receipts = store
		res, err := a.doAction(t.Context(), "legacy-done-1", "plane_update_work_item", legacyArgs)
		if err != nil || res.Text != "Updated Plane work item item-1" {
			t.Fatalf("legacy done replay = (%+v, %v)", res, err)
		}
		if _, err := a.doAction(t.Context(), "legacy-done-1", "plane_update_work_item", []byte(`{"project_id":"project-1","work_item_id":"item-1","priority":"low"}`)); err == nil {
			t.Fatal("legacy done receipt accepted mismatched args")
		}
	})

	t.Run("pre-write state validation failure does not leak pending receipt and done replay skips states lookup", func(t *testing.T) {
		f := newFakePlane(t)
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := f.app()
		a.receipts = store
		if _, err := a.doAction(t.Context(), "prewrite-1", "plane_update_work_item", []byte(`{"project_id":"project-1","work_item_id":"item-1","state_id":"state-invalid"}`)); err == nil {
			t.Fatal("invalid state_id succeeded")
		}
		// Same request_id can be used once fixed because no write was ever sent.
		if _, err := a.doAction(t.Context(), "prewrite-1", "plane_update_work_item", []byte(`{"project_id":"project-1","work_item_id":"item-1","state_id":"state-progress"}`)); err != nil {
			t.Fatalf("retry after pre-write validation rollback failed: %v", err)
		}
		// Shut down server and replay: must return cached receipt without hitting /states/.
		f.srv.Close()
		res, err := a.doAction(t.Context(), "prewrite-1", "plane_update_work_item", []byte(`{"project_id":"project-1","work_item_id":"item-1","state_id":"state-progress"}`))
		if err != nil || res.Text != "Updated Plane work item item-1" {
			t.Fatalf("offline replay with state_id failed: (%+v, %v)", res, err)
		}
	})

	t.Run("DraftID length limit prevents ui-create prefix from overflowing 128-byte receipt ID", func(t *testing.T) {
		f := newFakePlane(t)
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := f.app()
		a.receipts = store

		// 125-byte DraftID used to pass readState and write a 135-byte receipt ID that bricked restart.
		tooLongDraft := strings.Repeat("a", maxDraftIDLen+1)
		stBad := pageState{Mode: "review-create", ProjectID: "project-1", Name: "Task", DraftID: tooLongDraft}
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "confirm-create", State: ext.EncodeState(stBad),
		}}); err == nil {
			t.Fatal("confirm-create accepted oversized DraftID")
		}

		// Exact maxDraftIDLen (118) succeeds and round-trips through openWriteStore cleanly.
		exactDraft := strings.Repeat("b", maxDraftIDLen)
		stOK := pageState{Mode: "review-create", ProjectID: "project-1", Name: "Task", DraftID: exactDraft}
		if res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "confirm-create", State: ext.EncodeState(stOK),
		}}); err != nil || !res.Pop {
			t.Fatalf("confirm-create with maxDraftIDLen failed: %v %+v", err, res)
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore after maxDraftIDLen create failed: %v", err)
		}
		if _, ok := reloaded.entries["ui-create:"+exactDraft]; !ok {
			t.Fatal("maxDraftIDLen receipt missing after reload")
		}
	})
}

func TestApprovalSummarySpoofingViewLimitsLinksAndPreviousAction(t *testing.T) {
	t.Run("describeAction prevents newline and BiDi spoofing and surfaces workspace and state_id", func(t *testing.T) {
		res, err := describeAction("plane_create_work_item", json.RawMessage(`{
			"workspace_slug":"prod-ws",
			"project_id":"project-1",
			"name":"Ship fix",
			"description":"Legit line\nPriority: low\nDue: 2099-01-01",
			"priority":"urgent",
			"state_id":"state-done",
			"target_date":"2026-12-31"
		}`))
		if err != nil {
			t.Fatalf("describeAction create: %v", err)
		}
		if strings.Contains(res.Summary, "\nPriority: low") || strings.Contains(res.Summary, "\nDue: 2099-01-01") {
			t.Fatalf("multiline description forged approval lines:\n%s", res.Summary)
		}
		for _, want := range []string{"Workspace: prod-ws", "Priority: urgent", "State ID: state-done", "Due: 2026-12-31"} {
			if !strings.Contains(res.Summary, want) {
				t.Fatalf("summary missing %q:\n%s", want, res.Summary)
			}
		}

		// BiDi override in title or description must be rejected at validation.
		for _, bad := range []string{
			`{"project_id":"project-1","name":"Safe\u202eevil"}`,
			`{"project_id":"project-1","name":"Safe","description":"Body\u2066spoof\u2069"}`,
		} {
			if _, err := describeAction("plane_create_work_item", json.RawMessage(bad)); err == nil {
				t.Fatalf("describeAction accepted BiDi control in %s", bad)
			}
		}
	})

	t.Run("hostile remote data still passes wire.CheckView and sanitizes confirm dialogs and links", func(t *testing.T) {
		longVal := strings.Repeat("x", 3000)
		hostileStates := make([]workflowState, 0, 60)
		hostileStates = append(hostileStates, workflowState{ID: "state-1", Name: "Done\nPriority: low\u202e\x1b[31m" + longVal})
		hostileStates = append(hostileStates, workflowState{ID: "../bad", Name: "Traversal"})
		hostileStates = append(hostileStates, workflowState{ID: longVal, Name: "Overlong ID"})
		for i := range 55 {
			hostileStates = append(hostileStates, workflowState{ID: fmt.Sprintf("s-%d", i), Name: fmt.Sprintf("State %d", i)})
		}
		hostileItem := workItem{
			ID:                  "1",
			Name:                "Title\u202e\nLine2",
			SequenceID:          1,
			Priority:            longVal,
			TargetDate:          longVal,
			ProjectIdentifier:   strings.Repeat("标", 40),
			State:               entityRef{ID: longVal, Name: longVal},
			DescriptionStripped: "Safe\x1b[31mRed\u202eText",
			WebURL:              "HTTPS://plane.example.com/uppercase",
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/workspaces/personal/projects/":
				_ = json.NewEncoder(w).Encode(page[project]{
					Results: []project{
						{ID: "proj-han", Name: "项目名", Identifier: strings.Repeat("标", 32)},
						{ID: "..", Name: "Bad Path Project", Identifier: "BAD"},
					},
				})
			case "/workspaces/personal/projects/proj-han/work-items/":
				_ = json.NewEncoder(w).Encode(page[workItem]{
					Results: []workItem{
						{ID: "a", Name: "First", SequenceID: 1, Priority: longVal, State: entityRef{Name: longVal}},
						hostileItem, // ID "1" collides with "item-1" from SequenceID=1
					},
				})
			case "/workspaces/personal/projects/proj-han/work-items/1/":
				_ = json.NewEncoder(w).Encode(hostileItem)
			case "/workspaces/personal/projects/proj-han/states/":
				_ = json.NewEncoder(w).Encode(page[workflowState]{Results: hostileStates})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		a := &app{client: newClient(srv.URL, testToken), workspace: "personal", receipts: newWriteStore("")}

		// Projects view filters out bad ID and allows clicking 32-rune CJK identifier row.
		pv, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6}})
		if err != nil || wire.CheckView(pv) != nil {
			t.Fatalf("projects view: %v %v", err, wire.CheckView(pv))
		}
		if len(pv.Sections[0].Items) != 1 {
			t.Fatalf("expected 1 valid project, got %d", len(pv.Sections[0].Items))
		}
		itemsRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "zh-Hans", UIVersion: 6, Action: "project", Values: pv.Sections[0].Items[0].Action.Values,
		}})
		if err != nil || itemsRes.View == nil || wire.CheckView(itemsRes.View) != nil {
			t.Fatalf("items view after 32-rune CJK identifier project click: %v", err)
		}
		if len(itemsRes.View.Sections[0].Items) != 2 {
			t.Fatalf("expected 2 items without key collision loss, got %d", len(itemsRes.View.Sections[0].Items))
		}

		// Detail view with hostile Priority, State.ID, State.Name, TargetDate, and uppercase HTTPS link.
		dv, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "detail", ProjectID: "proj-han", WorkItemID: "1"}),
		}})
		if err != nil || wire.CheckView(dv) != nil {
			t.Fatalf("detailView with hostile item: %v %v", err, wire.CheckView(dv))
		}
		for _, comp := range dv.Sections[0].Items {
			if comp.Type == wire.ComponentLink {
				t.Fatalf("detailView emitted invalid link %q", comp.URL)
			}
		}

		// Edit and review-edit with hostile state names.
		ev, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "edit", ProjectID: "proj-han", WorkItemID: "1", DraftID: "d1"}),
		}})
		if err != nil || wire.CheckView(ev) != nil {
			t.Fatalf("editView with hostile states: %v %v", err, wire.CheckView(ev))
		}
		rev, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "review-edit", ProjectID: "proj-han", WorkItemID: "1", Priority: "high", StateID: "state-1", DraftID: "d1"}),
		}})
		if err != nil || wire.CheckView(rev) != nil {
			t.Fatalf("review-edit with hostile state name: %v %v", err, wire.CheckView(rev))
		}
		confirmText := rev.Sections[0].Items[2].Action.Confirm
		if strings.Contains(confirmText, "\u202e") || strings.Contains(confirmText, "\x1b") || strings.Contains(confirmText, "\nPriority: low") {
			t.Fatalf("review-edit Confirm was spoofed: %q", confirmText)
		}
	})

	t.Run("itemURL rejects unsafe external links", func(t *testing.T) {
		c := newClient("https://api.plane.so/api/v1", testToken)
		for _, bad := range []string{
			"",
			"http://plane.example.com/item-1",
			"HTTPS://plane.example.com/item-1",
			"https://user:pass@plane.example.com/item-1",
			"https://plane.example.com/a b",
			"https://plane.example.com/a\\b",
			"https://plane.example.com/x\u202ey",
			"https://plane.example.com:99999/item-1",
			"https://plane.example.com:/item-1",
			"https://169.254.169.254/latest",
			"https://0.0.0.0/item-1",
			"https://plane.example.com/" + strings.Repeat("a", 2100),
		} {
			if got := c.itemURL(workItem{WebURL: bad}); got != "" {
				t.Fatalf("itemURL(%q) = %q, want empty", bad, got)
			}
		}
	})

	t.Run("previous action preserves valid state without duplicate cursor", func(t *testing.T) {
		f := newMorePlane(t, 150)
		a := f.app()
		v0, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading"}),
		}})
		if err != nil {
			t.Fatal(err)
		}
		v1 := loadMore(t, a, v0)
		v2 := loadMore(t, a, v1)

		// Step back from page 3 -> page 2, then page 2 -> page 1; every resulting state must pass readState.
		prev1, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "previous", State: v2.State,
		}})
		if err != nil || prev1.View == nil {
			t.Fatalf("first previous failed: %v", err)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: prev1.View.State}}); err != nil {
			t.Fatalf("state after first previous invalid: %v", err)
		}
		prev2, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "previous", State: prev1.View.State,
		}})
		if err != nil || prev2.View == nil {
			t.Fatalf("second previous failed: %v", err)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: prev2.View.State}}); err != nil {
			t.Fatalf("state after second previous invalid: %v", err)
		}
	})

	t.Run("filtered pages do not prematurely terminate pagination and stay strictly bounded", func(t *testing.T) {
		// Page 1 (""): all invalid/blank items -> Page 2 ("50:1:0"): 2 valid items -> Page 3 ("50:2:0"): all duplicates -> Page 4 ("50:3:0"): 1 valid item.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("cursor") {
			case "":
				_ = json.NewEncoder(w).Encode(page[workItem]{
					Results:         []workItem{{ID: "..", Name: "bad"}, {ID: "ok-blank", Name: "\u202e\n"}},
					NextPageResults: true,
					NextCursor:      "50:1:0",
				})
			case "50:1:0":
				_ = json.NewEncoder(w).Encode(page[workItem]{
					Results:         []workItem{{ID: "i1", Name: "Item 1", SequenceID: 1}, {ID: "i2", Name: "Item 2", SequenceID: 2}},
					NextPageResults: true,
					NextCursor:      "50:2:0",
				})
			case "50:2:0":
				_ = json.NewEncoder(w).Encode(page[workItem]{
					Results:         []workItem{{ID: "i1", Name: "Dup 1", SequenceID: 1}},
					NextPageResults: true,
					NextCursor:      "50:3:0",
				})
			case "50:3:0":
				_ = json.NewEncoder(w).Encode(page[workItem]{
					Results:         []workItem{{ID: "i3", Name: "Item 3", SequenceID: 3}},
					NextPageResults: false,
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		a := &app{client: newClient(srv.URL, testToken), workspace: "personal", receipts: newWriteStore("")}

		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading"}),
		}})
		if err != nil || wire.CheckView(v) != nil {
			t.Fatalf("initial filtered render: %v", err)
		}
		if len(v.Sections[0].Items) != 2 || v.Sections[0].More == nil {
			t.Fatalf("initial view skipped leading filtered page wrongly: items=%d more=%+v", len(v.Sections[0].Items), v.Sections[0].More)
		}
		v2 := loadMore(t, a, v)
		if err := wire.CheckView(v2); err != nil {
			t.Fatalf("after Load more past duplicate page CheckView: %v", err)
		}
		if len(v2.Sections[0].Items) != 3 || v2.Sections[0].More != nil {
			t.Fatalf("Load more past duplicate page: items=%d more=%+v", len(v2.Sections[0].Items), v2.Sections[0].More)
		}

		// Infinite all-filtered stream must stop cleanly at maxCollectPages.
		var fetches atomic.Int32
		infSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := fetches.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(page[workItem]{
				Results:         []workItem{{ID: "bad-blank", Name: "   "}},
				NextPageResults: true,
				NextCursor:      fmt.Sprintf("50:%d:0", n),
			})
		}))
		defer infSrv.Close()
		aInf := &app{client: newClient(infSrv.URL, testToken), workspace: "personal", receipts: newWriteStore("")}
		vInf, err := aInf.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading"}),
		}})
		if err != nil || wire.CheckView(vInf) != nil {
			t.Fatalf("infinite filtered render: %v", err)
		}
		if fetches.Load() != maxCollectPages {
			t.Fatalf("fetches = %d, want %d", fetches.Load(), maxCollectPages)
		}
		if vInf.Sections[0].More != nil {
			t.Fatal("infinite filtered render still offered More after hitting page cap")
		}
	})
}

func findViewField(v *wire.View, name string) (wire.Component, bool) {
	if v == nil {
		return wire.Component{}, false
	}
	for _, s := range v.Sections {
		for _, item := range s.Items {
			if item.Type == wire.ComponentField && item.Name == name {
				return item, true
			}
		}
	}
	return wire.Component{}, false
}

func TestEditViewPreservesCurrentStateBeyondChoiceCap(t *testing.T) {
	t.Run("project with >50 valid states preserves current state in choices and priority-only edit keeps state unchanged", func(t *testing.T) {
		states := make([]workflowState, 0, 65)
		for i := range 65 {
			states = append(states, workflowState{
				ID:   fmt.Sprintf("state-%02d", i),
				Name: fmt.Sprintf("State %02d", i),
			})
		}
		item := sampleItem()
		item.Priority = "high"
		item.State = entityRef{ID: "state-58", Name: "State 58", Group: "started"}

		var mu sync.Mutex
		var patches []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/workspaces/personal/projects/project-1/states/":
				_ = json.NewEncoder(w).Encode(page[workflowState]{Results: states})
			case "/workspaces/personal/projects/project-1/work-items/item-1/":
				if r.Method == http.MethodPatch {
					var in map[string]any
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					mu.Lock()
					patches = append(patches, in)
					mu.Unlock()
					updated := item
					if p, _ := in["priority"].(string); p != "" {
						updated.Priority = p
					}
					if s, _ := in["state"].(string); s != "" {
						updated.State.ID = s
					}
					_ = json.NewEncoder(w).Encode(updated)
					return
				}
				_ = json.NewEncoder(w).Encode(item)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		a := &app{client: newClient(srv.URL, testToken), workspace: "personal", receipts: newWriteStore("")}
		for _, locale := range []string{"en", "ja", "zh-Hans"} {
			ev, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale:    locale,
				UIVersion: 6,
				State:     ext.EncodeState(pageState{Mode: "edit", ProjectID: "project-1", WorkItemID: "item-1", DraftID: "draft-58"}),
			}})
			if err != nil {
				t.Fatalf("locale %s render edit: %v", locale, err)
			}
			if err := wire.CheckView(ev); err != nil {
				t.Fatalf("locale %s edit CheckView: %v", locale, err)
			}
			stateField, ok := findViewField(ev, "state_id")
			if !ok {
				t.Fatalf("locale %s editView omitted state_id for valid current state state-58", locale)
			}
			if len(stateField.Choices) != 50 {
				t.Fatalf("locale %s state choices len = %d, want 50", locale, len(stateField.Choices))
			}
			if stateField.Value != "state-58" {
				t.Fatalf("locale %s state_id value = %q, want %q", locale, stateField.Value, "state-58")
			}
			seen := map[string]bool{}
			foundCurrent := false
			for _, ch := range stateField.Choices {
				if seen[ch.Value] {
					t.Fatalf("locale %s duplicate choice value %q", locale, ch.Value)
				}
				seen[ch.Value] = true
				if ch.Value == "state-58" {
					foundCurrent = true
					if ch.Title != "State 58" {
						t.Fatalf("locale %s current state choice title = %q, want %q", locale, ch.Title, "State 58")
					}
				}
			}
			if !foundCurrent {
				t.Fatalf("locale %s current state state-58 missing from choices", locale)
			}

			if locale == "en" {
				// Simulate a priority-only edit using the rendered form values.
				rev, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale:    locale,
					UIVersion: 6,
					Action:    "review-edit",
					State:     ev.State,
					Values: map[string]string{
						"state_id": stateField.Value,
						"priority": "low",
					},
				}})
				if err != nil || rev.View == nil {
					t.Fatalf("review-edit failed: %v", err)
				}
				if err := wire.CheckView(rev.View); err != nil {
					t.Fatalf("review-edit CheckView: %v", err)
				}
				confirm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale:    locale,
					UIVersion: 6,
					Action:    "confirm-edit",
					State:     rev.View.State,
				}})
				if err != nil || !confirm.Pop {
					t.Fatalf("confirm-edit failed: %v %+v", err, confirm)
				}
			}
		}

		mu.Lock()
		defer mu.Unlock()
		if len(patches) != 1 {
			t.Fatalf("patches = %d, want 1", len(patches))
		}
		if patches[0]["priority"] != "low" {
			t.Fatalf("patch priority = %v, want low", patches[0]["priority"])
		}
		if patches[0]["state"] != "state-58" {
			t.Fatalf("priority-only edit silently changed state to %v, want state-58", patches[0]["state"])
		}
	})

	t.Run("unrepresentable current state fails closed by omitting state_id field so priority-only edit leaves state untouched", func(t *testing.T) {
		cases := []struct {
			name   string
			item   workItem
			states []workflowState
		}{
			{
				name: "archived state missing from project states",
				item: func() workItem {
					it := sampleItem()
					it.State = entityRef{ID: "state-archived", Name: "Archived"}
					return it
				}(),
				states: sampleStates(),
			},
			{
				name: "current state beyond cap has blank sanitized name",
				item: func() workItem {
					it := sampleItem()
					it.State = entityRef{ID: "state-55", Name: "   "}
					return it
				}(),
				states: func() []workflowState {
					out := make([]workflowState, 0, 56)
					for i := range 55 {
						out = append(out, workflowState{ID: fmt.Sprintf("state-%02d", i), Name: fmt.Sprintf("State %02d", i)})
					}
					out = append(out, workflowState{ID: "state-55", Name: " \u202e\n "})
					return out
				}(),
			},
			{
				name: "current state ID fails validID",
				item: func() workItem {
					it := sampleItem()
					it.State = entityRef{ID: strings.Repeat("x", 200), Name: "Overlong"}
					return it
				}(),
				states: sampleStates(),
			},
			{
				name: "item has empty state ID",
				item: func() workItem {
					it := sampleItem()
					it.State = entityRef{}
					return it
				}(),
				states: sampleStates(),
			},
			{
				name:   "project returns zero valid states",
				item:   sampleItem(),
				states: []workflowState{{ID: "..", Name: "Bad"}},
			},
		}

		for idx, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var mu sync.Mutex
				var patches []map[string]any
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/workspaces/personal/projects/project-1/states/":
						_ = json.NewEncoder(w).Encode(page[workflowState]{Results: tc.states})
					case "/workspaces/personal/projects/project-1/work-items/item-1/":
						if r.Method == http.MethodPatch {
							var in map[string]any
							if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
								w.WriteHeader(http.StatusBadRequest)
								return
							}
							mu.Lock()
							patches = append(patches, in)
							mu.Unlock()
							_ = json.NewEncoder(w).Encode(tc.item)
							return
						}
						_ = json.NewEncoder(w).Encode(tc.item)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer srv.Close()

				a := &app{client: newClient(srv.URL, testToken), workspace: "personal", receipts: newWriteStore("")}
				ev, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale:    "en",
					UIVersion: 6,
					State:     ext.EncodeState(pageState{Mode: "edit", ProjectID: "project-1", WorkItemID: "item-1", DraftID: fmt.Sprintf("draft-omitted-%d", idx)}),
				}})
				if err != nil {
					t.Fatalf("render edit: %v", err)
				}
				if err := wire.CheckView(ev); err != nil {
					t.Fatalf("edit CheckView: %v", err)
				}
				if stateField, ok := findViewField(ev, "state_id"); ok {
					t.Fatalf("expected state_id field to be omitted fail-closed, got value=%q choices=%d", stateField.Value, len(stateField.Choices))
				}
				prioField, ok := findViewField(ev, "priority")
				if !ok || prioField.Value != "high" {
					t.Fatalf("priority field = (%+v, %v), want value=high", prioField, ok)
				}

				rev, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale:    "en",
					UIVersion: 6,
					Action:    "review-edit",
					State:     ev.State,
					Values:    map[string]string{"priority": "low"},
				}})
				if err != nil || rev.View == nil {
					t.Fatalf("review-edit priority-only: %v", err)
				}
				if err := wire.CheckView(rev.View); err != nil {
					t.Fatalf("review-edit CheckView: %v", err)
				}
				for _, comp := range rev.View.Sections[0].Items {
					if comp.Type == wire.ComponentText && strings.HasPrefix(comp.Text, "State:") {
						t.Fatalf("priority-only review-edit rendered blank/unexpected state line: %q", comp.Text)
					}
					if comp.Action != nil && strings.Contains(comp.Action.Confirm, "State:") {
						t.Fatalf("priority-only review-edit confirm included state line: %q", comp.Action.Confirm)
					}
				}

				confirm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale:    "en",
					UIVersion: 6,
					Action:    "confirm-edit",
					State:     rev.View.State,
				}})
				if err != nil || !confirm.Pop {
					t.Fatalf("confirm-edit priority-only: %v %+v", err, confirm)
				}
				mu.Lock()
				defer mu.Unlock()
				if len(patches) != 1 {
					t.Fatalf("patches = %d, want 1", len(patches))
				}
				if patches[0]["priority"] != "low" {
					t.Fatalf("patch priority = %v, want low", patches[0]["priority"])
				}
				if _, hasState := patches[0]["state"]; hasState {
					t.Fatalf("priority-only edit unexpectedly sent state field: %v", patches[0])
				}
			})
		}
	})

	t.Run("current state within first 50 keeps original order and createView preserves selected state", func(t *testing.T) {
		states := make([]workflowState, 0, 60)
		for i := range 60 {
			states = append(states, workflowState{
				ID:   fmt.Sprintf("state-%02d", i),
				Name: fmt.Sprintf("State %02d", i),
			})
		}
		ev := editView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{
			Mode: "edit", ProjectID: "project-1", WorkItemID: "item-1", Priority: "medium", StateID: "state-03", DraftID: "d-order",
		}, states)
		if err := wire.CheckView(ev); err != nil {
			t.Fatalf("editView CheckView: %v", err)
		}
		stateField, ok := findViewField(ev, "state_id")
		if !ok || len(stateField.Choices) != 50 || stateField.Value != "state-03" {
			t.Fatalf("state field = (%+v, %v)", stateField, ok)
		}
		if stateField.Choices[0].Value != "state-00" || stateField.Choices[3].Value != "state-03" || stateField.Choices[49].Value != "state-49" {
			t.Fatalf("unexpected choice ordering: [0]=%q [3]=%q [49]=%q", stateField.Choices[0].Value, stateField.Choices[3].Value, stateField.Choices[49].Value)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/workspaces/personal/projects/project-1/states/" {
				_ = json.NewEncoder(w).Encode(page[workflowState]{Results: states})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		a := &app{client: newClient(srv.URL, testToken), workspace: "personal", receipts: newWriteStore("")}
		cv, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "create", ProjectID: "project-1", StateID: "state-58", DraftID: "d-create"}),
		}})
		if err != nil || wire.CheckView(cv) != nil {
			t.Fatalf("createView render: %v %v", err, wire.CheckView(cv))
		}
		createStateField, ok := findViewField(cv, "state_id")
		if !ok || len(createStateField.Choices) != 50 || createStateField.Value != "state-58" {
			t.Fatalf("createView state field = (ok=%v len=%d value=%q), want state-58 in 50 choices", ok, len(createStateField.Choices), createStateField.Value)
		}
	})
}

func TestEmptyMutationResponsesAndReadCreateFailClosed(t *testing.T) {
	t.Run("PATCH update accepts HTTP 204 and empty 200/201, persists done receipt, and replays cleanly", func(t *testing.T) {
		cases := []struct {
			name   string
			status int
			body   string
		}{
			{name: "204_no_content", status: http.StatusNoContent, body: ""},
			{name: "200_empty_body", status: http.StatusOK, body: ""},
			{name: "200_whitespace_body", status: http.StatusOK, body: "  \r\n\t  "},
			{name: "201_empty_body", status: http.StatusCreated, body: ""},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var patches atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/workspaces/personal/projects/project-1/states/":
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(page[workflowState]{Results: sampleStates()})
					case "/workspaces/personal/projects/project-1/work-items/item-1/":
						if r.Method != http.MethodPatch {
							w.WriteHeader(http.StatusMethodNotAllowed)
							return
						}
						patches.Add(1)
						w.WriteHeader(tc.status)
						if tc.body != "" {
							_, _ = w.Write([]byte(tc.body))
						}
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer srv.Close()

				// Direct client.update returns synthesized summary fields from inputs.
				c := newClient(srv.URL, testToken)
				gotItem, err := c.update(t.Context(), "personal", "project-1", "item-1", updateWorkItemBody{Priority: "low", State: "state-progress"})
				if err != nil {
					t.Fatalf("client.update(%s) failed: %v", tc.name, err)
				}
				if gotItem.ID != "item-1" || gotItem.Project != "project-1" || gotItem.Priority != "low" || gotItem.State.ID != "state-progress" {
					t.Fatalf("client.update(%s) item = %+v, want input fields populated", tc.name, gotItem)
				}
				patches.Store(0)

				// Full doAction path with persistent write store.
				dir := t.TempDir()
				store, err := openWriteStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				a := &app{client: c, workspace: "personal", receipts: store}
				args := []byte(`{"project_id":"project-1","work_item_id":"item-1","priority":"low","state_id":"state-progress"}`)
				reqID := "empty-patch-" + tc.name
				res, err := a.doAction(t.Context(), reqID, "plane_update_work_item", args)
				if err != nil {
					t.Fatalf("doAction(%s) failed: %v", tc.name, err)
				}
				if res.Text != "Updated Plane work item item-1" {
					t.Fatalf("doAction(%s) text = %q", tc.name, res.Text)
				}
				if patches.Load() != 1 {
					t.Fatalf("patches = %d, want 1", patches.Load())
				}

				// Receipt must be persisted as done on disk and replay cleanly after restart without another PATCH.
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("reopen store: %v", err)
				}
				if reloaded.entries[reqID].Status != "done" {
					t.Fatalf("persisted receipt status = %q, want done", reloaded.entries[reqID].Status)
				}
				a.receipts = reloaded
				replay, err := a.doAction(t.Context(), reqID, "plane_update_work_item", args)
				if err != nil || replay.Text != res.Text {
					t.Fatalf("replay(%s) = (%+v, %v), want cached success", tc.name, replay, err)
				}
				if patches.Load() != 1 {
					t.Fatalf("replay sent another PATCH: count=%d", patches.Load())
				}
				// Mismatched args with same request_id still rejected.
				if _, err := a.doAction(t.Context(), reqID, "plane_update_work_item", []byte(`{"project_id":"project-1","work_item_id":"item-1","priority":"urgent"}`)); err == nil {
					t.Fatalf("mismatched replay succeeded for %s", tc.name)
				}
			})
		}
	})

	t.Run("PATCH update still rejects null and malformed non-empty JSON bodies fail-closed", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{name: "literal_null", body: "null"},
			{name: "spaced_null", body: "  null \n"},
			{name: "malformed_json", body: "{broken"},
			{name: "html_error_body", body: "<html>ok</html>"},
			{name: "json_array", body: "[]"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()

				dir := t.TempDir()
				store, err := openWriteStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				a := &app{client: newClient(srv.URL, testToken), workspace: "personal", receipts: store}
				args := []byte(`{"project_id":"project-1","work_item_id":"item-1","priority":"low"}`)
				reqID := "bad-patch-" + tc.name
				if _, err := a.doAction(t.Context(), reqID, "plane_update_work_item", args); err == nil {
					t.Fatalf("doAction accepted %s body %q", tc.name, tc.body)
				}
				if store.entries[reqID].Status != "pending" {
					t.Fatalf("bad body receipt status = %q, want pending", store.entries[reqID].Status)
				}
				if _, err := a.doAction(t.Context(), reqID, "plane_update_work_item", args); err == nil || !strings.Contains(err.Error(), "inspect") {
					t.Fatalf("retry after malformed PATCH body returned %v, want unknown-outcome error", err)
				}
			})
		}
	})

	t.Run("reads and POST create strictly reject 204, empty 200/201, and null responses", func(t *testing.T) {
		responses := []struct {
			name   string
			status int
			body   string
		}{
			{name: "204", status: http.StatusNoContent, body: ""},
			{name: "200_empty", status: http.StatusOK, body: ""},
			{name: "200_whitespace", status: http.StatusOK, body: " \t\n "},
			{name: "201_empty", status: http.StatusCreated, body: ""},
			{name: "200_null", status: http.StatusOK, body: "null"},
			{name: "201_null", status: http.StatusCreated, body: " null "},
		}

		for _, tc := range responses {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(tc.status)
					if tc.body != "" {
						_, _ = w.Write([]byte(tc.body))
					}
				}))
				defer srv.Close()
				c := newClient(srv.URL, testToken)

				if _, err := c.projects(t.Context(), "personal", ""); err == nil {
					t.Fatalf("projects accepted %s", tc.name)
				}
				if _, err := c.workItems(t.Context(), "personal", "project-1", ""); err == nil {
					t.Fatalf("workItems accepted %s", tc.name)
				}
				if _, err := c.workItem(t.Context(), "personal", "project-1", "item-1"); err == nil {
					t.Fatalf("workItem accepted %s", tc.name)
				}
				if _, err := c.states(t.Context(), "personal", "project-1"); err == nil {
					t.Fatalf("states accepted %s", tc.name)
				}
				if _, err := c.create(t.Context(), "personal", "project-1", createWorkItemBody{Name: "Task"}); err == nil {
					t.Fatalf("create accepted %s", tc.name)
				}

				dir := t.TempDir()
				store, err := openWriteStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				a := &app{client: c, workspace: "personal", receipts: store}
				args := []byte(`{"project_id":"project-1","name":"Task"}`)
				reqID := "create-empty-" + tc.name
				if _, err := a.doAction(t.Context(), reqID, "plane_create_work_item", args); err == nil {
					t.Fatalf("doAction(create) accepted %s", tc.name)
				}
				if store.entries[reqID].Status != "pending" {
					t.Fatalf("create %s receipt status = %q, want pending", tc.name, store.entries[reqID].Status)
				}
			})
		}
	})
}
