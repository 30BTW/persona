package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSecurityInstanceURLBounds(t *testing.T) {
	bad := []string{
		"",
		"   ",
		"https://:443",
		"https://bitbucket.example.com:",
		"https://bitbucket.example.com:0",
		"https://bitbucket.example.com:99999",
		"https://bitbucket.example.com:abc",
		"https://bitbucket.example.com?",
		"https://bitbucket.example.com#",
		"https://bitbucket.example.com/sub/../admin",
		"https://bitbucket.example.com/sub/%2e%2e/admin",
		"https://bitbucket.example.com/sub/a%2fb",
		"https://bitbucket.example.com/sub\\admin",
		"https://bitbucket.example.com/path\tbad",
		"https://bitbucket.example.com/path\u202e",
		"https://169.254.169.254",
		"https://[::ffff:169.254.169.254]",
		"https://0.0.0.0",
		"https://[::]",
		"https://[::ffff:0.0.0.0]",
		"https://[fe80::1]",
		"https://224.0.0.1",
		"http://169.254.169.254:80",
		"https://" + strings.Repeat("a", maxInstanceURLLen),
	}
	for _, raw := range bad {
		if got, err := instanceURL(raw); err == nil {
			t.Errorf("instanceURL(%q) accepted -> %q", raw, got)
		}
	}

	good := map[string]string{
		"https://bitbucket.example.com":              "https://bitbucket.example.com/rest/api/1.0",
		"https://bitbucket.example.com/bitbucket/":   "https://bitbucket.example.com/bitbucket/rest/api/1.0",
		"https://bitbucket.example.com/rest/api/1.0": "https://bitbucket.example.com/rest/api/1.0",
		"http://127.0.0.1:7990":                      "http://127.0.0.1:7990/rest/api/1.0",
		"http://localhost:7990":                      "http://localhost:7990/rest/api/1.0",
		"http://[::1]:7990":                          "http://[::1]:7990/rest/api/1.0",
		"https://192.0.2.5:8443":                     "https://192.0.2.5:8443/rest/api/1.0",
	}
	for raw, want := range good {
		got, err := instanceURL(raw)
		if err != nil || got != want {
			t.Errorf("instanceURL(%q) = (%q, %v), want (%q, nil)", raw, got, err, want)
		}
	}
}

func TestSecurityProjectRepoTraversalAndInjection(t *testing.T) {
	bad := []struct {
		project, repo string
	}{
		{"..", "reader"},
		{".", "reader"},
		{"ENG", ".."},
		{"ENG", "."},
		{"ENG\\admin", "reader"},
		{"ENG", "reader\\.."},
		{"ENG%2f..", "reader"},
		{"ENG%2e%2e", "reader"},
		{"ENG?admin=1", "reader"},
		{"ENG#frag", "reader"},
		{"ENG\tX", "reader"},
		{"ENG\x1b[31m", "reader"},
		{"ENG\u202eADMIN", "reader"},
		{"ENG evil", "reader"},
		{"ENG", "reader evil"},
		{strings.Repeat("a", 129), "reader"},
	}
	for _, tc := range bad {
		if err := validProjectRepo(tc.project, tc.repo); err == nil {
			t.Errorf("validProjectRepo(%q, %q) accepted", tc.project, tc.repo)
		}
	}

	good := []struct {
		project, repo string
	}{
		{"ENG", "reader"},
		{"~jdoe", "my-repo_1.0"},
		{"~first.last", ".dotfiles"},
	}
	for _, tc := range good {
		if err := validProjectRepo(tc.project, tc.repo); err != nil {
			t.Errorf("validProjectRepo(%q, %q) rejected: %v", tc.project, tc.repo, err)
		}
	}

	// Defense in depth: client methods reject traversal segments and non-positive PR IDs directly.
	dialed := false
	c := newClient("https://bitbucket.example.com/rest/api/1.0", testToken)
	c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		dialed = true
		return nil, errors.New("should not dial")
	})
	if _, err := c.pullRequests(t.Context(), "..", "reader", 0); err == nil {
		t.Error("client.pullRequests accepted traversal project")
	}
	if _, err := c.pullRequest(t.Context(), "ENG", "..", 1); err == nil {
		t.Error("client.pullRequest accepted traversal repo")
	}
	if _, err := c.pullRequest(t.Context(), "ENG", "reader", 0); err == nil {
		t.Error("client.pullRequest accepted zero PR ID")
	}
	if _, err := c.activities(t.Context(), "ENG", "reader", -1); err == nil {
		t.Error("client.activities accepted negative PR ID")
	}
	if err := c.approve(t.Context(), "..", "reader", 1); err == nil {
		t.Error("client.approve accepted traversal project")
	}
	if err := c.unapprove(t.Context(), "ENG", "reader", 0); err == nil {
		t.Error("client.unapprove accepted zero PR ID")
	}
	if dialed {
		t.Fatal("invalid client arguments reached HTTP transport")
	}
}

func TestSecurityStrictJSONDecode(t *testing.T) {
	bad := []string{
		`{"project":"ENG","repo":"reader","id":42}}`,
		`{"project":"ENG","repo":"reader","id":42}]`,
		`{"project":"ENG","repo":"reader","id":42} true`,
		`{"project":"ENG","repo":"reader","id":1,"id":42}`,
		`{"project":"ENG","repo":"reader","id":1,"ID":42}`,
		`{"Project":"ENG","repo":"reader","id":42}`,
		`{"project":"ENG","Project":"OTHER","repo":"reader","id":42}`,
		`null`,
		`[]`,
		`"ENG"`,
		`{"project":"` + strings.Repeat("a", maxArgsBytes) + `","repo":"reader","id":1}`,
	}
	for _, raw := range bad {
		var in reviewArgs
		if err := decode(json.RawMessage(raw), &in); err == nil {
			t.Errorf("decode(%s) accepted -> %+v", clipText(raw, 80), in)
		}
	}

	// Connector envelope must also reject duplicate/case-folded keys, oversized params, and non-object payloads.
	a := newApp()
	for _, raw := range []string{
		`{"contribution":"bitbucket","request_id":"a","request_id":"b"}`,
		`{"contribution":"bitbucket","request_id":"a","Request_ID":"b"}`,
		`{"name":"bitbucket_approve","Name":"bitbucket_unapprove"}`,
		`[]`,
		`{"contribution":"bitbucket"} trailing`,
		`{"contribution":"` + strings.Repeat("a", maxConnectorParamBytes) + `"}`,
	} {
		if _, err := a.connector(t.Context(), "status", json.RawMessage(raw)); err == nil {
			t.Errorf("connector(%s) accepted", clipText(raw, 80))
		}
	}

	// Additive hub envelope fields must still be accepted for rolling-upgrade compatibility.
	res, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"bitbucket","track":"main","conversation_id":"conv-1"}`))
	if err != nil || res == nil {
		t.Fatalf("connector rejected additive hub fields: %v %+v", err, res)
	}

	// actions.do must reject control/BiDi characters in request_id.
	for _, badID := range []string{"", "   ", "req\n1", "req\x001", "req\u202e1", strings.Repeat("r", 129)} {
		raw, _ := json.Marshal(struct {
			Contribution string     `json:"contribution"`
			Name         string     `json:"name"`
			RequestID    string     `json:"request_id"`
			Args         reviewArgs `json:"args"`
		}{
			Contribution: connectorID,
			Name:         "bitbucket_approve",
			RequestID:    badID,
			Args:         reviewArgs{Project: "ENG", Repo: "reader", ID: 42},
		})
		if _, err := a.connector(t.Context(), "actions.do", raw); err == nil {
			t.Errorf("actions.do accepted invalid request_id %q", badID)
		}
	}
}

func TestSecurityTokenValidationRedirectOversizedAndRedaction(t *testing.T) {
	secret := "bb-secret-token-xyz987"
	proxyPass := "proxy-super-secret-pass"
	t.Setenv("HTTPS_PROXY", "http://alice:"+proxyPass+"@proxy.internal:8080")
	proxyErr := fmt.Errorf("proxyconnect tcp: dial tcp http://alice:%s@proxy.internal:8080: Bearer %s failed (%s)", proxyPass, secret, proxyPass)

	c := newClient("https://bitbucket.example.com/rest/api/1.0", secret)
	c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, proxyErr
	})
	a := &app{client: c, receipts: newWriteStore("")}

	_, err := a.callTool(t.Context(), "bitbucket_prs", json.RawMessage(`{"project":"ENG","repo":"reader"}`))
	if err == nil {
		t.Fatal("expected error from failing transport")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), proxyPass) {
		t.Errorf("transport error leaked secret: %v", err)
	}
	st := a.status()
	if errText, _ := st["error"].(string); strings.Contains(errText, secret) || strings.Contains(errText, proxyPass) {
		t.Errorf("status error leaked secret: %q", errText)
	}

	// Token with control characters or whitespace must be rejected before any HTTP call and reflected in status.
	for _, badTok := range []string{"tok\r\nX-Injected: 1", "tok\nnext", "tok\x00null", "tok space", "tok\u202e"} {
		called := false
		bc := newClient("https://bitbucket.example.com/rest/api/1.0", badTok)
		bc.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			called = true
			return nil, errors.New("should not dial")
		})
		if err := bc.do(t.Context(), http.MethodGet, "/projects/ENG/repos/reader/pull-requests", nil, nil, nil); !errors.Is(err, errToken) {
			t.Errorf("bad token %q: got err=%v, want errToken", badTok, err)
		}
		if called {
			t.Errorf("bad token %q reached HTTP transport", badTok)
		}
		ba := &app{client: bc, receipts: newWriteStore("")}
		if ba.status()["state"] != "not_signed_in" {
			t.Errorf("bad token %q status = %+v, want not_signed_in", badTok, ba.status())
		}
	}

	// Redirects must never be followed and must not leak Authorization to another host.
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redir.Close)
	rc := newClient(redir.URL, secret)
	if _, err := rc.pullRequest(t.Context(), "ENG", "reader", 42); err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("redirect returned %v, want HTTP 307 rejection", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target was contacted %d times", targetHits.Load())
	}

	// Oversized response body (>4 MiB) must be rejected cleanly.
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.Repeat([]byte("a"), maxResponseBytes+16))
	}))
	t.Cleanup(bigSrv.Close)
	if _, err := newClient(bigSrv.URL, secret).pullRequest(t.Context(), "ENG", "reader", 42); err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Fatalf("oversized response returned %v", err)
	}

	// Null or empty 200 OK body for structured GET must fail closed rather than returning zero-value structs.
	for _, body := range []string{"", "   ", "null", " null "} {
		nullSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		}))
		_, err := newClient(nullSrv.URL, secret).pullRequest(t.Context(), "ENG", "reader", 42)
		nullSrv.Close()
		if err == nil {
			t.Errorf("pullRequest accepted 200 OK with body %q", body)
		}
	}

	// Context cancellation must propagate through client.do and must not poison status.
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	cc := newClient("https://bitbucket.example.com/rest/api/1.0", secret)
	cc.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	})
	ca := &app{client: cc, receipts: newWriteStore("")}
	_, err = ca.callTool(cancelCtx, "bitbucket_prs", json.RawMessage(`{"project":"ENG","repo":"reader"}`))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("canceled request lost context.Canceled: %v", err)
	}
	if ca.status()["state"] != "ok" {
		t.Errorf("canceled request poisoned status: %+v", ca.status())
	}
}

func TestSecurityUIDraftIDAndTamperedState(t *testing.T) {
	f := newFakeBitbucket(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(f.srv.URL, testToken), receipts: store}

	// 120-byte DraftID + "ui-unapprove:" (13 bytes) = 133 bytes > 128 bytes.
	longDraft := strings.Repeat("a", 120)
	req := &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		Action:    "unapprove",
		State:     ext.EncodeState(pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, DraftID: longDraft}),
	}}
	if _, err := a.action(t.Context(), req); err == nil {
		t.Fatal("expected oversized DraftID to be rejected before persisting")
	}
	if _, reloadErr := openWriteStore(dir); reloadErr != nil {
		t.Fatalf("store reload failed after rejected DraftID: %v", reloadErr)
	}

	// Boundary: exact maxDraftIDLen (115 bytes) + "ui-unapprove:" (13 bytes) = 128 bytes succeeds and reloads cleanly.
	exactDraft := strings.Repeat("b", maxDraftIDLen)
	reqExact := &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		Action:    "unapprove",
		State:     ext.EncodeState(pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, DraftID: exactDraft}),
	}}
	if _, err := a.action(t.Context(), reqExact); err != nil {
		t.Fatalf("exact maxDraftIDLen action failed: %v", err)
	}
	if _, reloadErr := openWriteStore(dir); reloadErr != nil {
		t.Fatalf("store reload failed after exact maxDraftIDLen: %v", reloadErr)
	}

	// Tampered page states must be rejected by readState / render.
	badStates := []string{
		ext.EncodeState(pageState{Project: "..", Repo: "reader"}),
		ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Start: maxViewStart + 1}),
		ext.EncodeState(pageState{Project: "ENG", Repo: "reader", DraftID: "bad\u202eid"}),
		ext.EncodeState(pageState{Project: "ENG", Repo: "reader", DraftID: "bad\nid"}),
		`{"p":"ENG","p":"OTHER","r":"reader"}`,
		`{"p":"ENG","P":"OTHER","r":"reader"}`,
		`{"p":"ENG","r":"reader","unknown":1}`,
		`null`,
		`[]`,
	}
	for _, rawState := range badStates {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: rawState}}); err == nil {
			t.Errorf("readState accepted tampered state %q", rawState)
		}
	}

	// Detail mode with PRID=0 must be rejected without calling Bitbucket.
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en",
		State:  ext.EncodeState(pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 0}),
	}}); err == nil {
		t.Fatal("render accepted detail mode with PRID=0")
	}

	// Configured URL with missing token must show missingConfig view consistently with status().
	half := &app{client: newClient(f.srv.URL, ""), receipts: newWriteStore("")}
	if half.status()["state"] != "not_configured" {
		t.Fatalf("half-configured status = %+v, want not_configured", half.status())
	}
	v, err := half.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}})
	if err != nil || v == nil || len(v.Sections) == 0 || !strings.Contains(v.Sections[0].Items[0].Title, "instance URL") {
		t.Fatalf("half-configured render = (%+v, %v), want missingConfig view", v, err)
	}
}

func TestSecurityReceiptPersistFailureRollsBackMemory(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var failWrite atomic.Bool
	var writes atomic.Int32
	injectedErr := errors.New("injected persist failure")
	store.writeFn = func(path string, data []byte) error {
		writes.Add(1)
		if failWrite.Load() {
			return injectedErr
		}
		return pluginkit.WriteFileAtomic(path, data, 0o600)
	}
	called := 0
	key := `{"action":"bitbucket_approve","id":42,"project":"ENG","repo":"reader"}`
	_, err = store.commit("req-rollback", key, func() (string, error) {
		called++
		failWrite.Store(true)
		return "Approved PR #42", nil
	})
	if !errors.Is(err, injectedErr) {
		t.Fatalf("expected injected persist failure on final receipt write, got %v", err)
	}
	if writes.Load() != 2 {
		t.Fatalf("write attempts = %d, want 2 (pending persist + failed done persist)", writes.Load())
	}
	failWrite.Store(false)
	_, retryErr := store.commit("req-rollback", key, func() (string, error) {
		called++
		return "Approved PR #42", nil
	})
	if retryErr == nil || !strings.Contains(retryErr.Error(), "inspect") {
		t.Fatalf("after failed done-write, retry returned %v (want unknown-outcome inspect error)", retryErr)
	}
	if called != 1 {
		t.Fatalf("fn called %d times, want 1", called)
	}
	// Reload from disk to confirm on-disk receipt remained pending and aligned with memory.
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if got := reloaded.entries["req-rollback"].Status; got != "pending" {
		t.Fatalf("reloaded receipt status = %q, want pending", got)
	}
}

func TestSecurityWriteStoreSymlinkSizeAndValidation(t *testing.T) {
	// Symlink write-receipts.json must be rejected on open.
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Error("openWriteStore followed symlinked write-receipts.json")
	}

	// Symlink swapped in after open must be rejected on write.
	dirSwap := t.TempDir()
	storeSwap, err := openWriteStore(dirSwap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dirSwap, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := storeSwap.commit("req-swap", "k1", func() (string, error) { return "ok", nil }); err == nil {
		t.Error("writeStore wrote over symlinked write-receipts.json")
	}

	// Symlinked data dir must be rejected.
	realDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "link-dir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(linkDir); err == nil {
		t.Error("openWriteStore accepted symlinked data directory")
	}

	// Oversized write-receipts.json must be rejected without loading past maxReceiptFile.
	dirBig := t.TempDir()
	bigPath := filepath.Join(dirBig, "write-receipts.json")
	bigFile, err := os.OpenFile(bigPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := bigFile.Truncate(maxReceiptFile + 1); err != nil {
		_ = bigFile.Close()
		t.Fatal(err)
	}
	_ = bigFile.Close()
	if _, err := openWriteStore(dirBig); err == nil {
		t.Error("openWriteStore accepted oversized write-receipts.json")
	}

	// Receipt file with empty key, duplicate keys, or >256 entries must be rejected.
	for name, content := range map[string]string{
		"empty-key":      `{"id1":{"key":"","status":"done"}}`,
		"duplicate-keys": `{"id1":{"key":"k1","status":"done"},"id1":{"key":"k2","status":"done"}}`,
		"control-id":     "{\"id\n1\":{\"key\":\"k1\",\"status\":\"done\"}}",
	} {
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(d); err == nil {
			t.Errorf("openWriteStore accepted %s", name)
		}
	}

	dMany := t.TempDir()
	many := map[string]writeReceipt{}
	for i := range maxReceipts + 1 {
		many[fmt.Sprintf("id-%d", i)] = writeReceipt{Key: "k", Status: "done"}
	}
	rawMany, _ := json.Marshal(many)
	if err := os.WriteFile(filepath.Join(dMany, "write-receipts.json"), rawMany, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dMany); err == nil {
		t.Error("openWriteStore accepted more than maxReceipts entries")
	}
}

func TestSecurityViewCheckEdgeCasesAndPromptSanitization(t *testing.T) {
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	t.Run("newline-only description omits empty section and passes CheckView", func(t *testing.T) {
		pr := pullRequest{ID: 42, Title: "Clean PR", Description: "\n\n\n"}
		v := detailView(r, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, DraftID: "d1"}, pr, nil)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView failed on newline-only description: %v", err)
		}
		if len(v.Sections) != 1 {
			t.Fatalf("sections=%d, want 1 (empty description section omitted)", len(v.Sections))
		}
	})

	t.Run("uppercase HTTPS link is omitted and passes CheckView", func(t *testing.T) {
		pr := pullRequest{ID: 42, Title: "Clean PR"}
		pr.Links.Self = []struct {
			Href string `json:"href"`
		}{{Href: "HTTPS://bitbucket.example.com/projects/ENG/repos/reader/pull-requests/42"}}
		v := detailView(r, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, DraftID: "d1"}, pr, nil)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView failed on uppercase HTTPS link: %v", err)
		}
		for _, c := range v.Sections[0].Items {
			if c.Type == wire.ComponentLink {
				t.Fatalf("uppercase HTTPS link should be omitted, got %q", c.URL)
			}
		}
	})

	t.Run("confirm prompt strips newlines ANSI escapes and BiDi overrides", func(t *testing.T) {
		pr := pullRequest{ID: 42, Title: "Fix bug\nFake approval\x1b[31m\u202e line"}
		var blankAct activity
		blankAct.Comment.Author.DisplayName = "Ghost"
		blankAct.Comment.Text = "\n\n\u202e"
		v := detailView(r, pageState{Mode: "detail", Project: "ENG", Repo: "reader", PRID: 42, DraftID: "d1"}, pr, []activity{blankAct})
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView failed: %v", err)
		}
		if len(v.Sections) != 1 {
			t.Fatalf("blank comment should not emit dangling author section, got %d sections", len(v.Sections))
		}
		for _, c := range v.Sections[0].Items {
			if c.Type == wire.ComponentButton && c.Action != nil && (c.Action.ID == "approve" || c.Action.ID == "unapprove") {
				if strings.Contains(c.Action.Confirm, "\u202e") || strings.Contains(c.Action.Confirm, "\x1b") {
					t.Errorf("button %s confirm contains control/BiDi sequence: %q", c.Action.ID, c.Action.Confirm)
				}
				if strings.Count(c.Action.Confirm, "\n") > 1 {
					t.Errorf("button %s confirm contains injected newline: %q", c.Action.ID, c.Action.Confirm)
				}
			}
		}
	})
}

func TestSecurityPaginationUsesNextPageStartAndBoundsRequests(t *testing.T) {
	t.Run("follows smaller nextPageStart without skipping items", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Query().Get("start") {
			case "0":
				next := 25
				_ = json.NewEncoder(w).Encode(prPage{
					Values:        []pullRequest{{ID: 1, Title: "First"}},
					Size:          1,
					Limit:         25,
					Start:         0,
					IsLastPage:    false,
					NextPageStart: &next,
				})
			case "25":
				_ = json.NewEncoder(w).Encode(prPage{
					Values:     []pullRequest{{ID: 2, Title: "Second"}},
					Size:       1,
					Limit:      25,
					Start:      25,
					IsLastPage: true,
				})
			default:
				_ = json.NewEncoder(w).Encode(prPage{IsLastPage: true})
			}
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		items, _, _, err := a.collectPullRequests(t.Context(), "ENG", "reader", 25, -1)
		if err != nil {
			t.Fatalf("collectPullRequests failed: %v", err)
		}
		if len(items) != 2 || items[1].ID != 2 {
			t.Fatalf("collectPullRequests skipped page at NextPageStart=25: got %+v", items)
		}
	})

	t.Run("fails closed on non-advancing cursor in both UI and tool", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			stalled := 0
			_ = json.NewEncoder(w).Encode(prPage{
				Values:        []pullRequest{{ID: 1, Title: "Stalled"}},
				IsLastPage:    false,
				NextPageStart: &stalled,
			})
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		if _, _, _, err := a.collectPullRequests(t.Context(), "ENG", "reader", 50, -1); err == nil {
			t.Error("collectPullRequests accepted stalled cursor")
		}
		if _, err := a.callTool(t.Context(), "bitbucket_prs", json.RawMessage(`{"project":"ENG","repo":"reader","start":0}`)); err == nil {
			t.Error("bitbucket_prs accepted stalled cursor")
		}
	})

	t.Run("caps total page fetches on empty advancing pages", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := int(hits.Add(1))
			next := n * 50
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(prPage{
				Values:        nil,
				IsLastPage:    false,
				NextPageStart: &next,
			})
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		_, _, more, err := a.collectPullRequests(t.Context(), "ENG", "reader", maxViewStart, -1)
		if err != nil {
			t.Fatalf("collectPullRequests failed: %v", err)
		}
		if got := int(hits.Load()); got != maxListPages {
			t.Fatalf("page fetches = %d, want cap %d", got, maxListPages)
		}
		if more {
			t.Fatal("more should be false once maxListPages cap is reached")
		}
	})
}

func TestSecurityNilSafetyAndReinitClearsStaleError(t *testing.T) {
	// Zero-value app and nil init/request must never panic.
	var zero app
	if zero.status()["state"] != "not_configured" {
		t.Fatalf("zero app status = %+v", zero.status())
	}
	if _, err := zero.init(t.Context(), nil, nil); err == nil {
		t.Fatal("init accepted nil params")
	}
	if _, err := zero.render(t.Context(), nil); err == nil {
		t.Fatal("render accepted nil request")
	}
	if _, err := zero.doAction(t.Context(), "req-1", "bitbucket_approve", []byte(`{"project":"ENG","repo":"reader","id":1}`)); err == nil {
		t.Fatal("doAction succeeded on zero app without store")
	}

	// Re-init must clear stale errors so status recovers.
	f := newFakeBitbucket(t)
	a := f.app()
	a.record(errToken)
	if a.status()["state"] != "not_signed_in" {
		t.Fatalf("expected not_signed_in before re-init, got %+v", a.status())
	}
	cfgRaw, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgRaw,
		Secrets: map[string]string{"access_token": testToken},
	}}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatalf("re-init failed: %v", err)
	}
	if a.status()["state"] != "ok" {
		t.Fatalf("re-init kept stale status: %+v", a.status())
	}
}

func TestSecurityConcurrentInitAndReadsNoRace(t *testing.T) {
	f := newFakeBitbucket(t)
	a := f.app()
	cfgRaw, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfgRaw,
		Secrets: map[string]string{"access_token": testToken},
	}}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 10 {
			_, _ = a.init(t.Context(), in, nil)
		}
	}()
	go func() {
		defer wg.Done()
		for range 10 {
			_, _ = a.callTool(t.Context(), "bitbucket_prs", json.RawMessage(`{"project":"ENG","repo":"reader"}`))
			_ = a.status()
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 5 {
			reqID := fmt.Sprintf("conc-init-%d", i)
			_, _ = a.doAction(t.Context(), reqID, "bitbucket_approve", []byte(`{"project":"ENG","repo":"reader","id":42}`))
		}
	}()
	wg.Wait()
}

func TestSecurityStrictJSONUnicodeSimpleFoldAndNestedReceipts(t *testing.T) {
	// 1. Direct checkStrictJSONObject must reject Unicode simple-fold collisions
	// matching Go encoding/json (unicode.SimpleFold / strings.EqualFold):
	// U+017F (ſ -> s/S), U+212A (K -> k/K), U+00B5 (µ -> μ/Μ), U+03C2 (ς -> σ/Σ).
	foldedCollisions := []struct {
		name string
		raw  string
	}{
		{"long_s_single", `{"s":1,"` + "\u017f" + `":2}`},
		{"long_s_args", `{"args":{},"arg` + "\u017f" + `":{}}`},
		{"long_s_start", `{"start":0,"` + "\u017f" + `tart":50}`},
		{"long_s_escaped", `{"start":0,"\u017ftart":50}`},
		{"kelvin_key", `{"key":"a","` + "\u212a" + `ey":"b"}`},
		{"kelvin_escaped", `{"key":"a","\u212aey":"b"}`},
		{"long_s_and_upper", `{"START":0,"` + "\u017f" + `tart":50}`},
		{"kelvin_and_upper", `{"KEY":"a","` + "\u212a" + `ey":"b"}`},
		{"micro_vs_greek_mu", `{"` + "\u00b5" + `":"1","` + "\u03bc" + `":"2"}`},
		{"final_vs_small_sigma", `{"` + "\u03c3" + `":"1","` + "\u03c2" + `":"2"}`},
		{"nested_long_s", `{"outer":{"start":0,"` + "\u017f" + `tart":50}}`},
		{"nested_kelvin", `{"outer":{"key":"a","` + "\u212a" + `ey":"b"}}`},
	}
	for _, tc := range foldedCollisions {
		t.Run("strict/"+tc.name, func(t *testing.T) {
			if err := checkStrictJSONObject([]byte(tc.raw), maxArgsBytes, true, false); err == nil {
				t.Errorf("checkStrictJSONObject(caseInsensitive=true, lowercaseKeysOnly=false) accepted folded duplicate %s", tc.raw)
			}
			if err := checkStrictJSONObject([]byte(tc.raw), maxArgsBytes, true, true); err == nil {
				t.Errorf("checkStrictJSONObject(caseInsensitive=true, lowercaseKeysOnly=true) accepted folded duplicate %s", tc.raw)
			}
		})
	}

	// 2. Single non-ASCII Unicode simple-fold keys at top level must be rejected
	// when lowercaseKeysOnly=true so encoding/json cannot fold them onto lowercase ASCII tags.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"single_long_s", `{"project":"ENG","repo":"reader","` + "\u017f" + `tart":50}`},
		{"single_kelvin", `{"` + "\u212a" + `ey":"val"}`},
	} {
		t.Run("lowercase/"+tc.name, func(t *testing.T) {
			if err := checkStrictJSONObject([]byte(tc.raw), maxArgsBytes, true, true); err == nil {
				t.Errorf("checkStrictJSONObject(lowercaseKeysOnly=true) accepted non-canonical key %s", tc.raw)
			}
		})
	}

	// 3. End-to-end tool call, connector envelope, and page state must reject folded keys.
	f := newFakeBitbucket(t)
	a := f.app()
	if _, err := a.callTool(t.Context(), "bitbucket_prs", json.RawMessage(`{"project":"ENG","repo":"reader","start":0,"`+"\u017f"+`tart":50}`)); err == nil {
		t.Errorf("callTool accepted Unicode-folded duplicate start key")
	}
	if _, err := a.callTool(t.Context(), "bitbucket_prs", json.RawMessage(`{"project":"ENG","repo":"reader","`+"\u017f"+`tart":50}`)); err == nil {
		t.Errorf("callTool accepted single Unicode-folded start key")
	}
	envDupReqID := `{"contribution":"bitbucket","request_id":"req-1","reque` + "\u017f" + `t_id":"req-2","name":"bitbucket_approve","args":{"project":"ENG","repo":"reader","id":42}}`
	if _, err := a.connector(t.Context(), "actions.do", json.RawMessage(envDupReqID)); err == nil {
		t.Errorf("connector accepted Unicode-folded duplicate request_id")
	}
	envDupArgs := `{"contribution":"bitbucket","name":"bitbucket_prs","args":{"project":"ENG","repo":"reader"},"arg` + "\u017f" + `":{"project":"OTHER","repo":"evil"}}`
	if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(envDupArgs)); err == nil {
		t.Errorf("connector accepted Unicode-folded duplicate args key")
	}
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{State: `{"p":"ENG","r":"reader","s":0,"` + "\u017f" + `":50}`}}); err == nil {
		t.Errorf("render accepted Unicode-folded duplicate page state key")
	}
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{State: `{"p":"ENG","r":"reader","` + "\u017f" + `":50}`}}); err == nil {
		t.Errorf("render accepted single Unicode-folded page state key")
	}

	// 4. Persistent write store must reject ASCII-case and Unicode simple-fold duplicate
	// nested struct fields while preserving distinct case-sensitive top-level request_ids.
	for name, payload := range map[string]string{
		"upper_status":  `{"r1":{"key":"k","status":"pending","STATUS":"done"}}`,
		"long_s_status": `{"r1":{"key":"k","status":"pending","` + "\u017f" + `tatus":"done"}}`,
		"kelvin_key":    `{"r1":{"key":"k1","` + "\u212a" + `ey":"k2","status":"done"}}`,
	} {
		t.Run("store/"+name, func(t *testing.T) {
			d := t.TempDir()
			if err := os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(payload), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(d); err == nil {
				t.Errorf("openWriteStore accepted folded duplicate nested field %s", name)
			}
		})
	}
	validStoreDir := t.TempDir()
	validPayload := `{"req-s":{"key":"k1","status":"done"},"req-` + "\u017f" + `":{"key":"k2","status":"done"},"REQ-S":{"key":"k3","status":"done"}}`
	if err := os.WriteFile(filepath.Join(validStoreDir, "write-receipts.json"), []byte(validPayload), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := openWriteStore(validStoreDir)
	if err != nil {
		t.Fatalf("openWriteStore rejected distinct case-sensitive top-level request_ids: %v", err)
	}
	if len(st.entries) != 3 {
		t.Fatalf("expected 3 distinct top-level receipts, got %d", len(st.entries))
	}

	// 5. Distinct non-colliding Unicode keys remain valid.
	if err := checkStrictJSONObject([]byte(`{"alpha":"1","beta":"2","`+"\u03b1"+`":"3","`+"\u03b2"+`":"4"}`), maxArgsBytes, true, false); err != nil {
		t.Errorf("checkStrictJSONObject rejected distinct Unicode keys: %v", err)
	}

	// 6. Exhaustive check over the entire Unicode simple-fold space with anti-vacuity assertions.
	var (
		orbitsChecked     int
		nonToLowerPairs   int
		asciiFoldedTested int
	)
	canonicalByOrbit := map[rune]rune{}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.SimpleFold(r) == r {
			continue
		}
		orbitsChecked++
		rep := foldRune(r)
		if prev, ok := canonicalByOrbit[rep]; ok && !strings.EqualFold(string(prev), string(r)) {
			t.Fatalf("foldRune collision across non-EqualFold runes U+%04X and U+%04X -> U+%04X", prev, r, rep)
		}
		canonicalByOrbit[rep] = r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if !strings.EqualFold(string(r), string(f)) {
				t.Fatalf("SimpleFold runes U+%04X and U+%04X not EqualFold", r, f)
			}
			if foldJSONKey(string(r)) != foldJSONKey(string(f)) {
				t.Fatalf("foldJSONKey mismatch for EqualFold pair U+%04X vs U+%04X", r, f)
			}
			if strings.ToLower(string(r)) != strings.ToLower(string(f)) {
				nonToLowerPairs++
				rawPair := []byte(`{` + string(mustJSONString(t, string(r))) + `:"1",` + string(mustJSONString(t, string(f))) + `:"2"}`)
				if err := checkStrictJSONObject(rawPair, maxArgsBytes, true, false); err == nil {
					t.Fatalf("checkStrictJSONObject accepted non-ToLower EqualFold pair U+%04X / U+%04X", r, f)
				}
			}
			if f >= 'a' && f <= 'z' && r > unicode.MaxASCII {
				asciiFoldedTested++
				keyA := "x" + string(f)
				keyB := "x" + string(r)
				pair := []byte(`{` + string(mustJSONString(t, keyA)) + `:"1",` + string(mustJSONString(t, keyB)) + `:"2"}`)
				if err := checkStrictJSONObject(pair, maxArgsBytes, true, false); err == nil {
					t.Fatalf("accepted ASCII+Unicode folded duplicate %q / %q", keyA, keyB)
				}
				single := []byte(`{` + string(mustJSONString(t, keyB)) + `:"1"}`)
				if err := checkStrictJSONObject(single, maxArgsBytes, true, true); err == nil {
					t.Fatalf("lowercaseKeysOnly accepted non-ASCII ASCII-folding key %q (U+%04X)", keyB, r)
				}
			}
		}
	}
	if orbitsChecked == 0 || nonToLowerPairs == 0 || asciiFoldedTested < 2 {
		t.Fatalf("anti-vacuity failure: orbits=%d nonToLowerPairs=%d asciiFolded=%d",
			orbitsChecked, nonToLowerPairs, asciiFoldedTested)
	}
}

func mustJSONString(t *testing.T, s string) []byte {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSecurityReinitEmptyClearsPreviousCredentials(t *testing.T) {
	f := newFakeBitbucket(t)
	a := f.app()
	if a.status()["state"] != "ok" {
		t.Fatalf("expected ok before clearing config, got %+v", a.status())
	}
	emptyIn := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"instance_url":""}`),
		Secrets: map[string]string{},
	}}
	if _, err := a.init(t.Context(), emptyIn, nil); err != nil {
		t.Fatalf("empty re-init failed: %v", err)
	}
	if got := a.status()["state"]; got != "not_configured" {
		t.Fatalf("expected not_configured after clearing config, got %+v", a.status())
	}
	if _, err := a.callTool(t.Context(), "bitbucket_prs", json.RawMessage(`{"project":"ENG","repo":"reader"}`)); !errors.Is(err, errNotConfigured) {
		t.Fatalf("expected errNotConfigured after clearing config, got %v", err)
	}
}
