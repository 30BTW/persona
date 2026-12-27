package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNilSafetyAndTypedNilHubInit(t *testing.T) {
	var nilApp *app
	if _, err := nilApp.init(t.Context(), &ext.Init{}, nil); err == nil {
		t.Fatal("nil app init succeeded")
	}
	if got := nilApp.status()["state"]; got != "not_configured" {
		t.Fatalf("nil app status = %v, want not_configured", got)
	}
	nilApp.record(0, errors.New("ignored"))

	a := newApp()
	if _, err := a.init(t.Context(), nil, nil); err == nil {
		t.Fatal("init with nil Init succeeded")
	}
	if _, err := readState(nil); err == nil {
		t.Fatal("readState(nil) succeeded")
	}
	if _, err := a.page(t.Context(), nil, pageState{}); err == nil {
		t.Fatal("page(nil req) succeeded")
	}

	f := newFakeRedmine(t)
	initCfg := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"` + f.srv.URL + `"}`),
			Secrets: map[string]string{"api_key": "  " + testToken + "  "},
		},
	}
	if _, err := a.init(t.Context(), initCfg, nil); err != nil {
		t.Fatalf("init with nil hub failed: %v", err)
	}
	if _, hub, _, _ := a.snapshot(); hub != nil {
		t.Fatal("init stored typed-nil hubNotifier instead of untyped nil")
	}
	out, err := a.doAction(t.Context(), "typed-nil-hub-1", "redmine_create_issue", []byte(`{"project_id":7,"subject":"No panic"}`))
	if err != nil {
		t.Fatalf("doAction after nil hub init failed: %v", err)
	}
	if !strings.Contains(out.Text, "#43") {
		t.Fatalf("unexpected action result: %+v", out)
	}
}

func TestReinitClearsCredentialsAndStaleHealth(t *testing.T) {
	f := newFakeRedmine(t)
	a := newApp()
	dir := t.TempDir()
	validInit := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{DataDir: dir},
			Config:    json.RawMessage(`{"instance_url":"` + f.srv.URL + `"}`),
			Secrets:   map[string]string{"api_key": testToken},
		},
	}
	if _, err := a.init(t.Context(), validInit, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.callTool(t.Context(), "redmine_projects", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	_, _, _, gen1 := a.snapshot()
	a.record(gen1, errToken)
	if got := a.status()["state"]; got != "not_signed_in" {
		t.Fatalf("status before reinit = %v, want not_signed_in", got)
	}

	// Empty re-init must clear old credentials, receipts, and stale error/sync state.
	emptyInit := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"   "}`),
			Secrets: map[string]string{"api_key": "   "},
		},
	}
	if _, err := a.init(t.Context(), emptyInit, nil); err != nil {
		t.Fatalf("empty reinit failed: %v", err)
	}
	st := a.status()
	if st["state"] != "not_configured" {
		t.Fatalf("status after empty reinit = %+v, want not_configured", st)
	}
	if _, hasErr := st["error"]; hasErr {
		t.Fatalf("stale error remained after empty reinit: %+v", st)
	}
	if _, hasSync := st["last_sync"]; hasSync {
		t.Fatalf("stale last_sync remained after empty reinit: %+v", st)
	}
	if _, err := a.callTool(t.Context(), "redmine_projects", json.RawMessage(`{}`)); !errors.Is(err, errNotConfigured) {
		t.Fatalf("callTool after empty reinit = %v, want errNotConfigured", err)
	}

	// Re-init again with valid config; stale gen1 error and context.Canceled must not poison status.
	if _, err := a.init(t.Context(), validInit, nil); err != nil {
		t.Fatal(err)
	}
	_, _, _, gen3 := a.snapshot()
	a.record(gen1, errUnavailable)
	a.record(gen3, fmt.Errorf("%w: %w", errUnavailable, context.Canceled))
	st = a.status()
	if st["state"] != "ok" {
		t.Fatalf("stale or canceled error poisoned status: %+v", st)
	}
	if _, hasErr := st["error"]; hasErr {
		t.Fatalf("stale or canceled error set error field: %+v", st)
	}
}

func TestConcurrentInitAndOperationsRaceFree(t *testing.T) {
	f := newFakeRedmine(t)
	a := f.app()
	dir := t.TempDir()

	validInit := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{DataDir: dir},
			Config:    json.RawMessage(`{"instance_url":"` + f.srv.URL + `"}`),
			Secrets:   map[string]string{"api_key": testToken},
		},
	}
	emptyInit := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":""}`),
			Secrets: map[string]string{"api_key": ""},
		},
	}

	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 12 {
				if (idx+j)%2 == 0 {
					_, _ = a.init(t.Context(), validInit, nil)
				} else {
					_, _ = a.init(t.Context(), emptyInit, nil)
				}
			}
		}(i)
	}
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 15 {
				_ = a.status()
				_, _ = a.callTool(t.Context(), "redmine_projects", json.RawMessage(`{}`))
				_, _ = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
				_, _ = a.doAction(t.Context(), fmt.Sprintf("race-%d-%d", idx, j), "redmine_create_issue", []byte(`{"project_id":7,"subject":"Race safe"}`))
			}
		}(i)
	}
	wg.Wait()
}

func TestWriteStoreDiskFailureRollbackAndPreWriteCleanup(t *testing.T) {
	t.Run("second write failure via writeFn rolls back memory to pending", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		var writes int
		store.writeFn = func(path string, data []byte) error {
			writes++
			if writes == 2 {
				return errors.New("injected final write failure")
			}
			return os.WriteFile(path, data, 0o600)
		}

		_, _, err = store.commitCtx(t.Context(), "rb-1", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
			return "Created Redmine issue #43: ok", nil
		})
		if err == nil || !strings.Contains(err.Error(), "may have completed") {
			t.Fatalf("expected final persistence failure, got %v", err)
		}

		// Same-process retry must match disk pending state and refuse replay.
		if _, _, err := store.commitCtx(t.Context(), "rb-1", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
			t.Fatal("fn must not re-run when pending")
			return "", nil
		}); !errors.Is(err, errUnknownOutcome) {
			t.Fatalf("same-process retry = %v, want errUnknownOutcome", err)
		}

		// Reloaded store from disk must behave identically.
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore after rollback failed: %v", err)
		}
		if _, _, err := reloaded.commitCtx(t.Context(), "rb-1", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
			t.Fatal("fn must not re-run after reload")
			return "", nil
		}); !errors.Is(err, errUnknownOutcome) {
			t.Fatalf("post-reload retry = %v, want errUnknownOutcome", err)
		}
	})

	t.Run("second write failure via directory collision is root-safe", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = store.commitCtx(t.Context(), "dircol-1", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
			if err := os.Remove(store.path); err != nil {
				return "", err
			}
			if err := os.Mkdir(store.path, 0o700); err != nil {
				return "", err
			}
			return "Created Redmine issue #43: ok", nil
		})
		if err == nil {
			t.Fatal("expected error when destination path became a directory")
		}
		if _, _, err := store.commitCtx(t.Context(), "dircol-1", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
			return "should not run", nil
		}); !errors.Is(err, errUnknownOutcome) {
			t.Fatalf("retry after directory collision = %v, want errUnknownOutcome", err)
		}
	})

	t.Run("pre-write project check failure cleans pending receipt and replay skips project fetch", func(t *testing.T) {
		var projectHits atomic.Int32
		var failProject atomic.Bool
		failProject.Store(true)
		var createHits atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/projects/7.json":
				projectHits.Add(1)
				if failProject.Load() {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"project": namedResource{ID: 7, Name: "Reading"}})
			case r.Method == http.MethodPost && r.URL.Path == "/issues.json":
				createHits.Add(1)
				item := sampleIssue()
				item.ID = 88
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"issue": item})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testToken), receipts: store}
		args := []byte(`{"project_id":7,"subject":"Retry after preflight"}`)

		if _, err := a.doAction(t.Context(), "pre-1", "redmine_create_issue", args); !errors.Is(err, errNotFound) {
			t.Fatalf("preflight failure = %v, want errNotFound", err)
		}
		if createHits.Load() != 0 {
			t.Fatalf("createHits=%d after preflight failure", createHits.Load())
		}

		// Retry with same request_id succeeds because pre-write failure removed pending receipt.
		failProject.Store(false)
		res, err := a.doAction(t.Context(), "pre-1", "redmine_create_issue", args)
		if err != nil || !strings.Contains(res.Text, "#88") {
			t.Fatalf("retry after preflight cleanup failed: %+v, %v", res, err)
		}

		// Subsequent replay returns cached receipt without touching /projects/7.json even if it fails.
		failProject.Store(true)
		hitsBeforeReplay := projectHits.Load()
		res2, err := a.doAction(t.Context(), "pre-1", "redmine_create_issue", args)
		if err != nil || res2.Text != res.Text {
			t.Fatalf("replay failed: %+v, %v", res2, err)
		}
		if projectHits.Load() != hitsBeforeReplay {
			t.Fatalf("completed replay hit /projects/7.json (%d -> %d)", hitsBeforeReplay, projectHits.Load())
		}
		if createHits.Load() != 1 {
			t.Fatalf("createHits=%d, want 1", createHits.Load())
		}
	})

	t.Run("pre-write cleanup disk failure keeps pending aligned with disk", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		writes := 0
		store.writeFn = func(path string, data []byte) error {
			writes++
			if writes == 2 {
				return errors.New("cleanup write failed")
			}
			return os.WriteFile(path, data, 0o600)
		}
		_, _, err = store.commitCtx(t.Context(), "pre-keep-1", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
			return "", asPreWriteErr(errNotFound)
		})
		if !errors.Is(err, errNotFound) {
			t.Fatalf("got %v, want errNotFound", err)
		}
		if _, _, err := store.commitCtx(t.Context(), "pre-keep-1", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
			return "should not run", nil
		}); !errors.Is(err, errUnknownOutcome) {
			t.Fatalf("retry after failed cleanup write = %v, want errUnknownOutcome", err)
		}
	})
}

func TestWriteStoreLargeDescriptionsAndSymlinkAndBounds(t *testing.T) {
	t.Run("25 large-description issues stay compact and reload cleanly", func(t *testing.T) {
		f := newFakeRedmine(t)
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := f.app()
		a.receipts = store
		desc := strings.Repeat("汉", 30000)
		raw, _ := json.Marshal(createArgs{ProjectID: 7, Subject: "Compact receipt", Description: desc})
		for i := range 25 {
			id := fmt.Sprintf("large-%02d", i)
			if _, err := a.doAction(t.Context(), id, "redmine_create_issue", raw); err != nil {
				t.Fatalf("write %d failed: %v", i, err)
			}
		}
		info, err := os.Stat(store.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() >= maxReceiptFile/4 {
			t.Fatalf("write-receipts.json unexpectedly large: %d bytes", info.Size())
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore failed after 25 large writes: %v", err)
		}
		a.receipts = reloaded
		if _, err := a.doAction(t.Context(), "large-00", "redmine_create_issue", raw); err != nil {
			t.Fatalf("replay after reload failed: %v", err)
		}
		if len(f.creates) != 25 {
			t.Fatalf("creates=%d, want 25", len(f.creates))
		}
	})

	t.Run("DraftID length bounds prevent startup self-bricking", func(t *testing.T) {
		f := newFakeRedmine(t)
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := f.app()
		a.receipts = store

		// 119-byte DraftID would produce a 129-byte request_id and must be rejected.
		tooLong := strings.Repeat("d", maxDraftIDLen+1)
		if _, err := a.action(t.Context(), withAction(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, "confirm-create", pageState{
			Mode: "review-create", ProjectID: 7, DraftID: tooLong, Subject: "Too long draft",
		})); err == nil {
			t.Fatal("confirm-create accepted DraftID exceeding maxDraftIDLen")
		}
		for _, badDraft := range []string{"has space", "ctrl\x07id", "bidi\u202eid", "line\nid"} {
			if _, err := a.action(t.Context(), withAction(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, "confirm-create", pageState{
				Mode: "review-create", ProjectID: 7, DraftID: badDraft, Subject: "Bad draft",
			})); err == nil {
				t.Fatalf("confirm-create accepted invalid DraftID %q", badDraft)
			}
		}

		// Exact boundary maxDraftIDLen (118 bytes -> 128-byte request_id) must succeed and reload cleanly.
		exact := strings.Repeat("d", maxDraftIDLen)
		res, err := a.action(t.Context(), withAction(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, "confirm-create", pageState{
			Mode: "review-create", ProjectID: 7, DraftID: exact, Subject: "Boundary draft",
		}))
		if err != nil || !res.Pop {
			t.Fatalf("confirm-create at exact maxDraftIDLen failed: %+v, %v", res, err)
		}
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("openWriteStore failed after exact maxDraftIDLen write: %v", err)
		}
	})

	t.Run("rejects symlinked dir, symlinked file, non-regular file, oversized file, >256 entries, and malformed receipts", func(t *testing.T) {
		realDir := t.TempDir()
		linkDir := filepath.Join(t.TempDir(), "link-dir")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(linkDir); err == nil {
			t.Fatal("openWriteStore accepted symlinked data directory")
		}

		outside := filepath.Join(t.TempDir(), "outside.json")
		_ = os.WriteFile(outside, []byte(`{}`), 0o600)
		dir := t.TempDir()
		_ = os.Symlink(outside, filepath.Join(dir, "write-receipts.json"))
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted symlinked write-receipts.json")
		}
		s := newWriteStore(filepath.Join(dir, "write-receipts.json"))
		if err := s.write(); err == nil {
			t.Fatal("write() wrote over symlinked write-receipts.json")
		}

		dirWithSubdir := t.TempDir()
		_ = os.Mkdir(filepath.Join(dirWithSubdir, "write-receipts.json"), 0o700)
		if _, err := openWriteStore(dirWithSubdir); err == nil {
			t.Fatal("openWriteStore accepted directory at write-receipts.json")
		}

		oversizedDir := t.TempDir()
		oversized := make([]byte, maxReceiptFile+16)
		for i := range oversized {
			oversized[i] = ' '
		}
		oversized[0], oversized[len(oversized)-1] = '{', '}'
		_ = os.WriteFile(filepath.Join(oversizedDir, "write-receipts.json"), oversized, 0o600)
		if _, err := openWriteStore(oversizedDir); err == nil {
			t.Fatal("openWriteStore accepted oversized receipt file")
		}

		tooManyDir := t.TempDir()
		many := map[string]writeReceipt{}
		for i := range maxReceipts + 1 {
			many[fmt.Sprintf("id-%d", i)] = writeReceipt{Key: "k", Status: "done"}
		}
		rawMany, _ := json.Marshal(many)
		_ = os.WriteFile(filepath.Join(tooManyDir, "write-receipts.json"), rawMany, 0o600)
		if _, err := openWriteStore(tooManyDir); err == nil {
			t.Fatal("openWriteStore accepted >256 receipt entries")
		}

		badFiles := map[string]string{
			"empty key":            `{"req-1":{"key":"","status":"done"}}`,
			"control request_id":   `{"req\u0007":{"key":"k","status":"done"}}`,
			"bidi request_id":      `{"req\u202e":{"key":"k","status":"done"}}`,
			"nested duplicate key": `{"req-1":{"key":"a","Key":"b","status":"done"}}`,
			"nested kelvin fold":   `{"req-1":{"key":"a","\u212aey":"b","status":"done"}}`,
			"trailing token":       `{}{} `,
		}
		for name, content := range badFiles {
			d := t.TempDir()
			_ = os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(content), 0o600)
			if _, err := openWriteStore(d); err == nil {
				t.Fatalf("openWriteStore accepted %s", name)
			}
		}

		// Case-sensitive top-level request_ids and forward-compatible unknown nested fields must be accepted.
		compatDir := t.TempDir()
		compatJSON := `{"Req-1":{"key":"k1","status":"done","text":"A","future_field":true},"req-1":{"key":"k2","status":"done","text":"B"}}`
		_ = os.WriteFile(filepath.Join(compatDir, "write-receipts.json"), []byte(compatJSON), 0o600)
		st, err := openWriteStore(compatDir)
		if err != nil {
			t.Fatalf("openWriteStore rejected valid case-sensitive/forward-compat receipts: %v", err)
		}
		if st.entries["Req-1"].Text != "A" || st.entries["req-1"].Text != "B" {
			t.Fatalf("case-sensitive receipt entries collided: %+v", st.entries)
		}
	})
}

func TestAPIKeyValidationRedactionAndUnicodeOffsets(t *testing.T) {
	t.Run("API key trims surrounding whitespace and rejects internal whitespace, control, BiDi, and invalid UTF-8", func(t *testing.T) {
		if got, err := parseAPIKey("  \t valid-token-123 \n "); err != nil || got != "valid-token-123" {
			t.Fatalf("parseAPIKey trimmed = (%q, %v)", got, err)
		}
		if got, err := parseAPIKey("   \t  "); err != nil || got != "" {
			t.Fatalf("parseAPIKey whitespace-only = (%q, %v)", got, err)
		}
		for _, bad := range []string{
			"key with space",
			"key\r\nX-Injected: 1",
			"key\nnext",
			"key\tmid",
			"key\x00nul",
			"\x00key",
			"key\x7fdel",
			"key\u202ebidi",
			"key\u2028sep",
			string([]byte{0xff, 0xfe, 'a'}),
		} {
			if _, err := parseAPIKey(bad); !errors.Is(err, errInvalidToken) {
				t.Fatalf("parseAPIKey(%q) = %v, want errInvalidToken", bad, err)
			}
			a := newApp()
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"instance_url":"https://redmine.example.com"}`),
				Secrets: map[string]string{"api_key": bad},
			}}, nil); !errors.Is(err, errInvalidToken) {
				t.Fatalf("init(%q) = %v, want errInvalidToken", bad, err)
			}
		}

		c := newClient("https://redmine.example.com", "bad\r\nkey")
		a := &app{client: c, receipts: newWriteStore("")}
		if got := a.status()["state"]; got != "not_signed_in" {
			t.Fatalf("status with invalid token = %v, want not_signed_in", got)
		}
		if _, err := a.callTool(t.Context(), "redmine_projects", json.RawMessage(`{}`)); !errors.Is(err, errInvalidToken) {
			t.Fatalf("callTool with invalid token = %v, want errInvalidToken", err)
		}
	})

	t.Run("error and proxy credential redaction with U+023A length-changing prefixes", func(t *testing.T) {
		proxyPass := "ProxySecret#99!"
		t.Setenv("HTTP_PROXY", "http://proxyuser:"+url.QueryEscape(proxyPass)+"@proxy.example:8080")
		t.Setenv("HTTPS_PROXY", "https://alice:TopSecret42@secure-proxy.example:8443")

		// U+023A (Ⱥ, 2 UTF-8 bytes) lowercases to U+2C65 (ⱥ, 3 UTF-8 bytes).
		// Prefixing many U+023A/U+023E/U+0130 runes would panic or shift slice offsets
		// if redaction sliced the original string using indices from strings.ToLower.
		prefix := strings.Repeat("\u023A\u023E\u0130", 80)
		loopbackV6 := netip.IPv6Loopback().String()
		samples := []string{
			prefix + ` proxyconnect tcp: HTTP://proxyuser:SuperSecretPass@proxy.example:8080/api?key=` + testToken,
			prefix + ` dial HTTPS://bob:Hunter2@redmine.example:8443/issues.json?api_key=leak-query-val: connection refused`,
			prefix + ` SOCKS5H://u:SocksSecret@[` + loopbackV6 + `]:1080/path?token=abc`,
			prefix + ` header X-Redmine-API-Key: ` + testToken + ` Authorization: Bearer BearerSecret123 Basic dXNlcjpwYXNz`,
			prefix + ` env leak ` + proxyPass + ` and ` + url.QueryEscape(proxyPass) + ` and TopSecret42`,
			prefix + ` line1\nX-Spoof: true\u202e` + "\r\nFakeHeader: 1",
		}
		forbidden := []string{
			"SuperSecretPass", "proxyuser", testToken, "Hunter2", "bob", "leak-query-val",
			"SocksSecret", "BearerSecret123", "dXNlcjpwYXNz", proxyPass, url.QueryEscape(proxyPass),
			"TopSecret42", "\n", "\r", "\u202e",
		}
		for _, sample := range samples {
			got := redactSecrets(sample, testToken)
			for _, secret := range forbidden {
				if strings.Contains(got, secret) {
					t.Fatalf("redactSecrets leaked %q in %q", secret, got)
				}
			}
			if !strings.HasPrefix(got, prefix) {
				t.Fatalf("redactSecrets corrupted Unicode prefix: got prefix len=%d", len(got))
			}
		}

		// End-to-end transport error + url.Error + status error redaction.
		a := &app{client: newClient("https://redmine.example.com", testToken), receipts: newWriteStore("")}
		a.client.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  "Get",
				URL: "https://user:UrlErrPass@redmine.example.com/projects.json?key=" + testToken,
				Err: errors.New(prefix + " proxyconnect tcp: HTTPS://proxyuser:ProxyLeakPass@proxy.example:8080/p?token=TokLeak"),
			}
		})}
		_, err := a.callTool(t.Context(), "redmine_projects", json.RawMessage(`{}`))
		if err == nil {
			t.Fatal("expected transport error")
		}
		statusErr, _ := a.status()["error"].(string)
		for _, surface := range []string{err.Error(), statusErr} {
			for _, secret := range []string{"UrlErrPass", "ProxyLeakPass", "TokLeak", testToken, "proxyuser"} {
				if strings.Contains(surface, secret) {
					t.Fatalf("leaked %q in %q", secret, surface)
				}
			}
		}
	})
}

func TestInstanceURLHTTPClientAndPathBoundaries(t *testing.T) {
	t.Run("instanceURL accepts clean HTTPS, loopback HTTP, and subpath, rejects SSRF/traversal/malformed", func(t *testing.T) {
		loopbackV6 := netip.IPv6Loopback().String()
		docHostV4 := netip.AddrFrom4([4]byte{198, 51, 100, 25}).String()
		linkLocalV4 := netip.AddrFrom4([4]byte{169, 254, 169, 254}).String()
		unspecifiedV4 := netip.IPv4Unspecified().String()
		unspecifiedV6 := netip.IPv6Unspecified().String()
		linkLocalV6 := netip.AddrFrom16([16]byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}).String()
		mappedLinkLocal := netip.AddrFrom16(netip.AddrFrom4([4]byte{169, 254, 169, 254}).As16()).String()
		mappedUnspecified := netip.AddrFrom16(netip.IPv4Unspecified().As16()).String()
		multicastV4 := netip.AddrFrom4([4]byte{224, 0, 0, 1}).String()

		for raw, want := range map[string]string{
			"  https://redmine.example.com/redmine/  ": "https://redmine.example.com/redmine",
			"http://LOCALHOST:3000/":                   "http://LOCALHOST:3000",
			"http://[" + loopbackV6 + "]:3000":         "http://[" + loopbackV6 + "]:3000",
			"https://" + docHostV4 + ":8443/redmine":   "https://" + docHostV4 + ":8443/redmine",
		} {
			got, err := instanceURL(raw)
			if err != nil || got != want {
				t.Fatalf("instanceURL(%q) = (%q, %v), want (%q, nil)", raw, got, err, want)
			}
		}
		for _, bad := range []string{
			"",
			"   ",
			"https://redmine.example.com?",
			"https://redmine.example.com?a=1",
			"https://redmine.example.com#frag",
			"https://redmine.example.com/a\\b",
			"https://redmine.example.com/a b",
			"https://redmine.example.com/\u202e",
			"https://redmine.example.com/\x00",
			"https://redmine.example.com:",
			"https://redmine.example.com:0",
			"https://redmine.example.com:99999",
			"https://redmine.example.com:abc",
			"https://" + linkLocalV4,
			"https://" + unspecifiedV4,
			"https://[" + unspecifiedV6 + "]",
			"https://[" + linkLocalV6 + "]",
			"https://[" + linkLocalV6 + "%25en0]",
			"https://[" + mappedLinkLocal + "]",
			"https://[" + mappedUnspecified + "]",
			"https://" + multicastV4,
			"http://" + docHostV4,
			"https://redmine.example.com/a/../b",
			"https://redmine.example.com/a/./b",
			"https://redmine.example.com/%2e%2e/admin",
			"https://redmine.example.com/%2Fadmin",
			"https://redmine.example.com/%5Cadmin",
			"https://redmine.example.com/" + strings.Repeat("a", maxURLLen),
		} {
			if got, err := instanceURL(bad); err == nil {
				t.Fatalf("instanceURL accepted invalid %q -> %q", bad, got)
			}
		}
	})

	t.Run("no redirects, bounded body, empty/null/zero-ID responses, and path traversal rejected", func(t *testing.T) {
		var redirectTargetHits atomic.Int32
		targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirectTargetHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(targetSrv.Close)

		mode := "redirect"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch mode {
			case "redirect":
				http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
			case "oversized":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(make([]byte, maxResponseBytes+64))
			case "empty200":
				w.WriteHeader(http.StatusOK)
			case "null200":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("null"))
			case "trailing200":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"projects":[]} {}`))
			case "nocontent":
				w.WriteHeader(http.StatusNoContent)
			case "zero-issue":
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"issue":{"id":0,"subject":"Ghost"}}`))
			}
		}))
		t.Cleanup(srv.Close)

		c := newClient(srv.URL, testToken)
		if _, err := c.projects(t.Context(), 0); err == nil {
			t.Fatal("redirect succeeded")
		}
		if redirectTargetHits.Load() != 0 {
			t.Fatal("client followed redirect and leaked API key")
		}

		for _, m := range []string{"oversized", "empty200", "null200", "trailing200", "nocontent"} {
			mode = m
			if _, err := c.projects(t.Context(), 0); err == nil {
				t.Fatalf("projects succeeded on response mode %q", m)
			}
		}

		mode = "zero-issue"
		if _, err := c.createIssue(t.Context(), 7, "Zero", ""); err == nil {
			t.Fatal("createIssue accepted issue ID 0")
		}

		// Direct path traversal / cross-origin injection attempts against c.do must fail before sending.
		for _, badPath := range []string{"issues.json", "/../admin.json", "/issues/%2e%2e/admin", "/issues/%2fadmin", "/issues?x=1", "/issues#f", "/issues\\a"} {
			if err := c.do(t.Context(), http.MethodGet, badPath, nil, nil, nil); err == nil {
				t.Fatalf("c.do accepted bad path %q", badPath)
			}
		}
		if _, err := c.issues(t.Context(), maxOffset+1); err == nil {
			t.Fatal("issues accepted offset above maxOffset")
		}
	})
}

func TestStrictJSONUnicodeSimpleFoldAndPerToolSchemas(t *testing.T) {
	t.Run("exhaustive Unicode SimpleFold orbit equivalence across all code points", func(t *testing.T) {
		nonTrivialOrbits := 0
		multiRuneOrbits := 0
		for r := rune(0); r <= unicode.MaxRune; r++ {
			if !utf8.ValidRune(r) {
				continue
			}
			first := unicode.SimpleFold(r)
			if first == r {
				continue
			}
			nonTrivialOrbits++
			want := foldRune(r)
			orbitSize := 1
			for cur := first; cur != r; cur = unicode.SimpleFold(cur) {
				orbitSize++
				if got := foldRune(cur); got != want {
					t.Fatalf("foldRune(U+%04X)=U+%04X != foldRune(U+%04X)=U+%04X", cur, got, r, want)
				}
				if !strings.EqualFold(string(r), string(cur)) {
					t.Fatalf("SimpleFold pair U+%04X / U+%04X disagreed with strings.EqualFold", r, cur)
				}
			}
			if orbitSize > 2 {
				multiRuneOrbits++
			}
		}
		// Anti-vacuity check: verify known multi-rune orbits (S/s/ſ, K/k/K) and substantial coverage.
		if nonTrivialOrbits < 2500 || multiRuneOrbits < 10 {
			t.Fatalf("vacuous fold scan: nonTrivial=%d multiRune=%d", nonTrivialOrbits, multiRuneOrbits)
		}
		if foldJSONKey("subject") != foldJSONKey("\u017fubject") {
			t.Fatal("long-s U+017F did not fold to match s")
		}
		if foldJSONKey("key") != foldJSONKey("\u212aey") {
			t.Fatal("Kelvin sign U+212A did not fold to match k")
		}
	})

	t.Run("rejects duplicate keys, SimpleFold collisions, trailing tokens, non-objects, and cross-tool fields", func(t *testing.T) {
		f := newFakeRedmine(t)
		a := f.app()

		// Tool args strict decoding.
		badCreateArgs := []string{
			`[]`,
			`"str"`,
			`123`,
			`{"project_id":7,"subject":"a","project_id":8}`,
			`{"project_id":7,"subject":"a","Subject":"b"}`,
			`{"project_id":7,"subject":"a","\u017fubject":"b"}`,
			`{"project_id":7,"Subject":"only-upper"}`,
			`{"project_id":7,"\u017fubject":"only-long-s"}`,
			`{"project_id":7,"subject":"ok"} {}`,
			`{"project_id":7,"subject":"ok"} 123`,
			string([]byte{'{', '"', 's', '"', ':', '"', 0xff, '"', '}'}),
		}
		for _, raw := range badCreateArgs {
			if _, err := describeAction("redmine_create_issue", json.RawMessage(raw)); err == nil {
				t.Fatalf("describeAction accepted bad JSON %q", raw)
			}
			if _, err := a.doAction(t.Context(), "bad-json-1", "redmine_create_issue", json.RawMessage(raw)); err == nil {
				t.Fatalf("doAction accepted bad JSON %q", raw)
			}
		}

		// Per-tool schema isolation.
		if _, err := a.callTool(t.Context(), "redmine_issues", []byte(`{"issue_id":42}`)); err == nil {
			t.Fatal("redmine_issues accepted unknown field issue_id")
		}
		if _, err := a.callTool(t.Context(), "redmine_issue", []byte(`{"issue_id":42,"offset":50}`)); err == nil {
			t.Fatal("redmine_issue accepted unknown field offset")
		}
		if _, err := a.callTool(t.Context(), "redmine_projects", []byte(`{"issue_id":42}`)); err == nil {
			t.Fatal("redmine_projects accepted unknown field issue_id")
		}

		// Connector envelope: rejects duplicate/SimpleFold keys and trailing tokens, preserves unknown fields.
		for _, badEnv := range []string{
			`{"name":"redmine_projects","name":"redmine_issues"}`,
			`{"name":"redmine_projects","Name":"redmine_issues"}`,
			`{"request_id":"a","REQUEST_ID":"b"}`,
			`{} {}`,
			`[]`,
		} {
			if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(badEnv)); err == nil {
				t.Fatalf("connector accepted bad envelope %q", badEnv)
			}
		}
		if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"redmine","future_hub_field":{"nested":1}}`)); err != nil {
			t.Fatalf("connector rejected forward-compatible unknown field: %v", err)
		}

		// Init config: rejects duplicate/SimpleFold keys, preserves unknown fields.
		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"` + f.srv.URL + `","INSTANCE_URL":"https://evil.example"}`),
			Secrets: map[string]string{"api_key": testToken},
		}}, nil); err == nil {
			t.Fatal("init accepted duplicate case-folded config key")
		}
		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"` + f.srv.URL + `","future_setting":true}`),
			Secrets: map[string]string{"api_key": testToken},
		}}, nil); err != nil {
			t.Fatalf("init rejected forward-compatible config field: %v", err)
		}

		// Page state: rejects duplicate keys, SimpleFold collisions, uppercase keys, and trailing tokens.
		for _, badState := range []string{
			`{"m":"detail","m":"projects"}`,
			`{"m":"detail","M":"projects"}`,
			`{"M":"detail"}`,
			`{"m":"detail"} {}`,
			`{"unknown_key":1}`,
		} {
			if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: badState}}); err == nil {
				t.Fatalf("readState accepted bad state %q", badState)
			}
		}
	})
}

func TestApprovalSummarySanitizationAndDeclarativeViewBounds(t *testing.T) {
	t.Run("approval summary rejects BiDi/line-sep in subject and flattens/clips description", func(t *testing.T) {
		for _, badSubject := range []string{"Hi\u202eSpoof", "Hi\u2028Fake", "Hi\u2029Fake", "Hi\nFake"} {
			raw, _ := json.Marshal(createArgs{ProjectID: 7, Subject: badSubject})
			if _, err := describeAction("redmine_create_issue", raw); err == nil {
				t.Fatalf("describeAction accepted subject %q", badSubject)
			}
		}
		rawBiDiDesc, _ := json.Marshal(createArgs{ProjectID: 7, Subject: "Safe", Description: "Look\u202eHere"})
		if _, err := describeAction("redmine_create_issue", rawBiDiDesc); err == nil {
			t.Fatal("describeAction accepted BiDi in description")
		}

		longDesc := "Line 1\nSubject: Spoofed\n" + strings.Repeat("x", 1000)
		raw, _ := json.Marshal(createArgs{ProjectID: 7, Subject: "Real subject", Description: longDesc})
		res, err := describeAction("redmine_create_issue", raw)
		if err != nil {
			t.Fatalf("describeAction failed on valid multiline description: %v", err)
		}
		lines := strings.Split(res.Summary, "\n")
		if len(lines) != 3 {
			t.Fatalf("summary had %d lines (newline spoofing!), want 3: %q", len(lines), res.Summary)
		}
		if utf8.RuneCountInString(lines[2]) > len("Description: ")+maxSummaryDescChars {
			t.Fatalf("summary description was not clipped: len=%d", utf8.RuneCountInString(lines[2]))
		}
	})

	t.Run("collectIssues stops on empty batch and view discloses truncation cleanly", func(t *testing.T) {
		var emptyHits atomic.Int32
		emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			emptyHits.Add(1)
			_ = json.NewEncoder(w).Encode(issuePage{Issues: nil, TotalCount: 10000, Limit: 50, Offset: 0})
		}))
		t.Cleanup(emptySrv.Close)
		emptyApp := &app{client: newClient(emptySrv.URL, testToken), receipts: newWriteStore("")}
		items, more, capped, _, err := emptyApp.collectIssues(t.Context(), maxViewOffset)
		if err != nil || len(items) != 0 || more || capped {
			t.Fatalf("empty batch collectIssues = (len=%d, more=%v, capped=%v, err=%v)", len(items), more, capped, err)
		}
		if emptyHits.Load() != 1 {
			t.Fatalf("empty batch made %d HTTP requests, want 1", emptyHits.Load())
		}

		// Capped issues (500 total, showing 250) must disclose truncation across all locales and pass CheckView.
		f500 := newMoreRedmine(t, 500)
		for _, locale := range []string{"en", "ja", "zh-Hans"} {
			v, err := f500.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Offset: 200})
			if err != nil {
				t.Fatalf("%s: %v", locale, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s CheckView: %v", locale, err)
			}
			if len(v.Sections[0].Items) != maxViewRecords || v.Sections[0].More != nil {
				t.Fatalf("%s items=%d more=%+v", locale, len(v.Sections[0].Items), v.Sections[0].More)
			}
			if len(v.Sections[1].Items) < 2 || v.Sections[1].Items[0].Type != wire.ComponentText || !strings.Contains(v.Sections[1].Items[0].Text, "250") || !strings.Contains(v.Sections[1].Items[0].Text, "500") {
				t.Fatalf("%s missing truncation disclosure in section 1: %+v", locale, v.Sections[1].Items)
			}
		}

		// Exact 250 of 250 must NOT show a false truncation notice.
		f250 := newMoreRedmine(t, 250)
		v250, err := f250.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Offset: 200})
		if err != nil || wire.CheckView(v250) != nil {
			t.Fatalf("250 view failed: %v", err)
		}
		if len(v250.Sections[1].Items) != 1 || v250.Sections[1].Items[0].Type != wire.ComponentButton {
			t.Fatalf("exact 250 view showed unexpected truncation notice: %+v", v250.Sections[1].Items)
		}

		// Projects view with TotalCount > returned page discloses truncation cleanly.
		projSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(projectPage{
				Projects:   []namedResource{{ID: 1, Name: "\x1b[31mAlpha\x1b[0m\u202e"}},
				TotalCount: 150,
				Limit:      100,
				Offset:     0,
			})
		}))
		t.Cleanup(projSrv.Close)
		projApp := &app{client: newClient(projSrv.URL, testToken), receipts: newWriteStore("")}
		pv, err := projApp.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "projects"})
		if err != nil || wire.CheckView(pv) != nil {
			t.Fatalf("projects view failed: %v", err)
		}
		if pv.Sections[0].Items[0].Title != "Alpha" {
			t.Fatalf("project title not sanitized: %q", pv.Sections[0].Items[0].Title)
		}
		if len(pv.Sections[1].Items) != 2 || !strings.Contains(pv.Sections[1].Items[0].Text, "150") {
			t.Fatalf("projects view missing truncation disclosure: %+v", pv.Sections[1].Items)
		}

		// Huge journal list + ANSI/BiDi in detailView stays bounded and sanitized.
		huge := sampleIssue()
		huge.Subject = "\x1b[31mCrash\x1b[0m\u202e"
		huge.Journals = notes(2000, "\n\x1b[32mline\x1b[0m\u202e")
		dv := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", IssueID: 42}, huge)
		if err := wire.CheckView(dv); err != nil {
			t.Fatalf("huge detailView CheckView: %v", err)
		}
		if dv.Title != "Crash" {
			t.Fatalf("detailView title not sanitized: %q", dv.Title)
		}
		if cnt := viewItemCount(dv); cnt > maxViewItems {
			t.Fatalf("detailView items=%d exceeds %d", cnt, maxViewItems)
		}

		// parseID rejects leading plus and whitespace.
		for _, badID := range []string{"+42", " 42", "42 ", "0", "-1", "42x"} {
			if _, err := parseID(badID); err == nil {
				t.Fatalf("parseID accepted %q", badID)
			}
		}

		// Tool output sanitization, empty projects message, and truncation disclosure.
		if out := clipToolOutput(strings.Repeat("a", maxToolOutputRunes+100)); !strings.HasSuffix(out, "[Output truncated]\n") || utf8.RuneCountInString(out) > maxToolOutputRunes {
			t.Fatalf("clipToolOutput failed: runes=%d", utf8.RuneCountInString(out))
		}
	})
}
