package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestReinitPreservesWriteStoreAcrossInFlightComment(t *testing.T) {
	dir := t.TempDir()
	inFlightEntered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var firstDone atomic.Bool
	var posts atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls/28348/comments" {
			n := posts.Add(1)
			if n == 1 {
				select {
				case inFlightEntered <- struct{}{}:
				default:
				}
				<-releaseFirst
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(comment{
				ID:           fmt.Sprintf("cmt-%d", n),
				ChangeNumber: 28348,
				Author:       commentAuthor{Kind: "human", Login: "reviewer"},
				Body:         "ok",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	t.Cleanup(release)

	a := newApp()
	if _, err := a.init(t.Context(), graftInitParams(dir, srv.URL, testToken), nil); err != nil {
		t.Fatal(err)
	}
	origStore := a.receipts

	errCh := make(chan error, 1)
	args1 := json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"first comment"}`)
	go func() {
		_, err := a.doAction(t.Context(), "req-in-flight-1", "graft_comment", args1)
		firstDone.Store(true)
		errCh <- err
	}()

	<-inFlightEntered

	// Hot re-init targeting the same DataDir (with trailing slash variant) must reuse the exact *writeStore.
	if _, err := a.init(t.Context(), graftInitParams(dir+string(os.PathSeparator), srv.URL, testToken), nil); err != nil {
		t.Fatalf("hot re-init failed: %v", err)
	}
	if a.receipts != origStore {
		t.Fatal("hot re-init with same DataDir replaced active *writeStore instead of reusing it")
	}

	// Queue a second distinct write while the first is still in flight; it must wait on the same mutex
	// and must not be clobbered when the first finishes.
	args2 := json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"second comment"}`)
	errCh2 := make(chan error, 1)
	go func() {
		_, err := a.doAction(t.Context(), "req-after-reinit-2", "graft_comment", args2)
		errCh2 <- err
	}()

	release()
	if err := <-errCh; err != nil {
		t.Fatalf("first doAction failed: %v", err)
	}
	if err := <-errCh2; err != nil {
		t.Fatalf("second doAction failed: %v", err)
	}

	// Replay of the first request must succeed idempotently without re-POSTing.
	if _, err := a.doAction(t.Context(), "req-in-flight-1", "graft_comment", args1); err != nil {
		t.Fatalf("replay of first request failed after re-init: %v", err)
	}
	if posts.Load() != 2 {
		t.Fatalf("POST count=%d, want 2", posts.Load())
	}

	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore after re-init writes failed: %v", err)
	}
	for _, id := range []string{"req-in-flight-1", "req-after-reinit-2"} {
		rec, ok := reloaded.entries[id]
		if !ok || rec.Status != "done" {
			t.Fatalf("missing or non-done receipt %q after re-init: %+v (ok=%v)", id, rec, ok)
		}
	}
}

func TestOpenWriteStoreRejectsSymlinkOversizedAndMalformedLedgers(t *testing.T) {
	t.Run("rejects symlink receipt file", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "secret.json")
		if err := os.WriteFile(outside, []byte(`{"id":{"key":"k","status":"done"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore followed symlinked write-receipts.json")
		}
	})

	t.Run("rejects non-regular directory receipt path", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "write-receipts.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted directory at write-receipts.json")
		}
	})

	t.Run("rejects trailing tokens, blank IDs, empty keys, and over-cap ledger", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{"trailing_brace", `{"ok":{"key":"k","status":"done"}}}`},
			{"trailing_object", `{"ok":{"key":"k","status":"done"}} {}`},
			{"trailing_vertical_tab", "{\"ok\":{\"key\":\"k\",\"status\":\"done\"}}\v"},
			{"leading_nbsp", "\u00a0{\"ok\":{\"key\":\"k\",\"status\":\"done\"}}"},
			{"whitespace_id", `{"   ":{"key":"k","status":"done"}}`},
			{"empty_key", `{"ok":{"key":"","status":"done"}}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := openWriteStore(dir); err == nil {
					t.Fatalf("openWriteStore accepted %s", tc.name)
				}
			})
		}

		// 257 entries must be rejected on reload.
		dir := t.TempDir()
		entries := make(map[string]writeReceipt, 257)
		for i := range 257 {
			entries[fmt.Sprintf("id-%03d", i)] = writeReceipt{Key: "k", Status: "done"}
		}
		raw, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted 257 entries exceeding 256 cap")
		}
	})

	t.Run("commit rejects whitespace-only request_id", func(t *testing.T) {
		s, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		called := false
		if _, err := s.commit("   ", "k", func() (string, error) {
			called = true
			return "ok", nil
		}); err == nil || called {
			t.Fatalf("commit accepted whitespace-only id: err=%v called=%v", err, called)
		}
	})
}

func TestStatusSequencingAndErrorIsolation(t *testing.T) {
	t.Run("local validation and 404/read-only errors do not poison status", func(t *testing.T) {
		f := newFakeGraft(t)
		a := f.app(t)
		if _, err := a.callTool(t.Context(), "graft_radar", json.RawMessage(`{"owner":"acme","repo":"app"}`)); err != nil {
			t.Fatal(err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("initial status=%v, want ok", st)
		}

		// Local validation errors: bad owner, bad state, non-positive PR number.
		for _, call := range []struct {
			name string
			args string
		}{
			{"graft_prs", `{"owner":"../bad","repo":"app"}`},
			{"graft_prs", `{"owner":"acme","repo":"app","state":"bogus"}`},
			{"graft_pr", `{"owner":"acme","repo":"app","number":0}`},
			// Upstream 404 on unknown repo/PR.
			{"graft_pr", `{"owner":"acme","repo":"app","number":999999}`},
			{"graft_radar", `{"owner":"acme","repo":"missing"}`},
		} {
			if _, err := a.callTool(t.Context(), call.name, json.RawMessage(call.args)); err == nil {
				t.Fatalf("expected error for %s %s", call.name, call.args)
			}
			if st := a.status(); st["state"] != "ok" || st["error"] != nil {
				t.Fatalf("status poisoned after %s %s: %v", call.name, call.args, st)
			}
		}

		// shadow_read_only 403 on comment must not poison status.
		f.readOnly = true
		if _, err := a.doAction(t.Context(), "req-ro-status", "graft_comment",
			json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"hi"}`)); !errors.Is(err, errReadOnly) {
			t.Fatalf("expected errReadOnly, got %v", err)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("status poisoned by shadow_read_only: %v", st)
		}
	})

	t.Run("comments and live comment auth/rate-limit errors update status; replay does not clear newer error", func(t *testing.T) {
		var commentsStatus atomic.Int32
		commentsStatus.Store(http.StatusOK)
		var postStatus atomic.Int32
		postStatus.Store(http.StatusCreated)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls/28348":
				_ = json.NewEncoder(w).Encode(samplePR())
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls/28348/comments":
				code := int(commentsStatus.Load())
				w.WriteHeader(code)
				if code == http.StatusOK {
					_, _ = w.Write([]byte(`[]`))
				}
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls/28348/comments":
				code := int(postStatus.Load())
				w.WriteHeader(code)
				if code == http.StatusCreated {
					_ = json.NewEncoder(w).Encode(comment{ID: "cmt-1", ChangeNumber: 28348, Body: "ok"})
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testToken), receipts: store}

		// Record a successful live comment first.
		args := json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"cached ok"}`)
		if _, err := a.doAction(t.Context(), "req-cache-1", "graft_comment", args); err != nil {
			t.Fatal(err)
		}

		// Now /comments returns 429; graft_pr must surface rate_limited in status.
		commentsStatus.Store(http.StatusTooManyRequests)
		if _, err := a.callTool(t.Context(), "graft_pr", json.RawMessage(`{"owner":"acme","repo":"app","number":28348}`)); !errors.Is(err, errRateLimited) {
			t.Fatalf("expected errRateLimited from comments, got %v", err)
		}
		if st := a.status(); st["state"] != "rate_limited" {
			t.Fatalf("status after comments 429 = %v, want rate_limited", st)
		}

		// Idempotent replay of req-cache-1 must NOT clear the newer rate_limited status.
		if _, err := a.doAction(t.Context(), "req-cache-1", "graft_comment", args); err != nil {
			t.Fatalf("replay failed: %v", err)
		}
		if st := a.status(); st["state"] != "rate_limited" {
			t.Fatalf("idempotent replay overwrote rate_limited status: %v", st)
		}

		// Live POST returning 401 must surface not_signed_in in status.
		postStatus.Store(http.StatusUnauthorized)
		if _, err := a.doAction(t.Context(), "req-401", "graft_comment", args); !errors.Is(err, errToken) {
			t.Fatalf("expected errToken from POST 401, got %v", err)
		}
		if st := a.status(); st["state"] != "not_signed_in" {
			t.Fatalf("status after POST 401 = %v, want not_signed_in", st)
		}
	})

	t.Run("out-of-order slow error does not overwrite newer ok status", func(t *testing.T) {
		slowStarted := make(chan struct{}, 1)
		releaseSlow := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/repos/acme/slow/radar":
				select {
				case slowStarted <- struct{}{}:
				default:
				}
				<-releaseSlow
				w.WriteHeader(http.StatusInternalServerError)
			case "/api/v1/repos/acme/fast/radar":
				_ = json.NewEncoder(w).Encode(radarReport{Repo: "acme/fast", BaseBranch: "main"})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		var releaseSlowOnce sync.Once
		unblockSlow := func() { releaseSlowOnce.Do(func() { close(releaseSlow) }) }
		t.Cleanup(unblockSlow)

		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testToken), receipts: store}

		slowDone := make(chan error, 1)
		go func() {
			_, err := a.callTool(t.Context(), "graft_radar", json.RawMessage(`{"owner":"acme","repo":"slow"}`))
			slowDone <- err
		}()
		<-slowStarted

		if _, err := a.callTool(t.Context(), "graft_radar", json.RawMessage(`{"owner":"acme","repo":"fast"}`)); err != nil {
			t.Fatalf("fast call failed: %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("status after fast call = %v, want ok", st)
		}

		unblockSlow()
		if err := <-slowDone; err == nil {
			t.Fatal("expected slow 500 error")
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("stale slow failure overwrote newer ok status: %v", st)
		}
	})
}

func TestStrictToolAndResponseJSONDecoding(t *testing.T) {
	t.Run("tool decode rejects trailing closing delimiters and per-tool extraneous fields", func(t *testing.T) {
		f := newFakeGraft(t)
		a := f.app(t)

		// Trailing '}' or ']' bypassed dec.More(); non-JSON whitespace (\v, \f, NBSP) must also be rejected.
		for _, raw := range []string{
			`{"owner":"acme","repo":"app"}}`,
			`{"owner":"acme","repo":"app"}]`,
			`{"owner":"acme","repo":"app"} {}`,
			"{\"owner\":\"acme\",\"repo\":\"app\"}\v",
			"\f{\"owner\":\"acme\",\"repo\":\"app\"}",
			"{\"owner\":\"acme\",\"repo\":\"app\"}\u00a0",
			"\u00a0",
			"null\v",
			`[]`,
			`"string"`,
		} {
			if _, err := a.callTool(t.Context(), "graft_radar", json.RawMessage(raw)); err == nil {
				t.Fatalf("graft_radar accepted malformed arguments %s", raw)
			}
		}

		// Extraneous fields not in tool schema must be rejected per tool.
		for _, tc := range []struct {
			tool string
			args string
		}{
			{"graft_radar", `{"owner":"acme","repo":"app","number":1}`},
			{"graft_train", `{"owner":"acme","repo":"app","state":"open"}`},
			{"graft_shadow_report", `{"owner":"acme","repo":"app","number":1}`},
			{"graft_prs", `{"owner":"acme","repo":"app","number":1}`},
			{"graft_pr", `{"owner":"acme","repo":"app","number":28348,"state":"open"}`},
		} {
			if _, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.args)); err == nil {
				t.Fatalf("%s accepted extraneous schema field in %s", tc.tool, tc.args)
			}
		}

		// Unknown tool returns "no tool" even with arbitrary args.
		if _, err := a.callTool(t.Context(), "graft_unknown", json.RawMessage(`{"extra":1}`)); err == nil || !strings.Contains(err.Error(), "no tool") {
			t.Fatalf("expected 'no tool' error, got %v", err)
		}
	})

	t.Run("client rejects 204, empty 200, null objects, trailing JSON, and keyless pulls envelope", func(t *testing.T) {
		cases := []struct {
			name   string
			status int
			body   string
			call   func(c *client) error
		}{
			{
				name: "radar_204", status: http.StatusNoContent, body: "",
				call: func(c *client) error { _, err := c.radar(t.Context(), "acme", "app"); return err },
			},
			{
				name: "radar_empty_200", status: http.StatusOK, body: "",
				call: func(c *client) error { _, err := c.radar(t.Context(), "acme", "app"); return err },
			},
			{
				name: "radar_null_200", status: http.StatusOK, body: "null",
				call: func(c *client) error { _, err := c.radar(t.Context(), "acme", "app"); return err },
			},
			{
				name: "radar_trailing_brace", status: http.StatusOK, body: `{"repo":"acme/app"}}`,
				call: func(c *client) error { _, err := c.radar(t.Context(), "acme", "app"); return err },
			},
			{
				name: "radar_trailing_vtab", status: http.StatusOK, body: "{\"repo\":\"acme/app\"}\v",
				call: func(c *client) error { _, err := c.radar(t.Context(), "acme", "app"); return err },
			},
			{
				name: "radar_leading_nbsp", status: http.StatusOK, body: "\u00a0{\"repo\":\"acme/app\"}",
				call: func(c *client) error { _, err := c.radar(t.Context(), "acme", "app"); return err },
			},
			{
				name: "pulls_trailing_vtab", status: http.StatusOK, body: "[]\v",
				call: func(c *client) error { _, err := c.pullRequests(t.Context(), "acme", "app", "open"); return err },
			},
			{
				name: "train_null_200", status: http.StatusOK, body: "null",
				call: func(c *client) error { _, err := c.train(t.Context(), "acme", "app"); return err },
			},
			{
				name: "pr_null_200", status: http.StatusOK, body: "null",
				call: func(c *client) error { _, err := c.pullRequest(t.Context(), "acme", "app", 1); return err },
			},
			{
				name: "pulls_object_without_pulls_key", status: http.StatusOK, body: `{"error":"misrouted"}`,
				call: func(c *client) error { _, err := c.pullRequests(t.Context(), "acme", "app", "open"); return err },
			},
			{
				name: "pulls_empty_object", status: http.StatusOK, body: `{}`,
				call: func(c *client) error { _, err := c.pullRequests(t.Context(), "acme", "app", "open"); return err },
			},
			{
				name: "pulls_trailing_json", status: http.StatusOK, body: `[] {}`,
				call: func(c *client) error { _, err := c.pullRequests(t.Context(), "acme", "app", "open"); return err },
			},
			{
				name: "comments_empty_200", status: http.StatusOK, body: "",
				call: func(c *client) error { _, err := c.comments(t.Context(), "acme", "app", 1); return err },
			},
			{
				name: "comment_post_204", status: http.StatusNoContent, body: "",
				call: func(c *client) error { _, err := c.comment(t.Context(), "acme", "app", 1, "hi"); return err },
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				t.Cleanup(srv.Close)
				c := newClient(srv.URL, testToken)
				if err := tc.call(c); err == nil {
					t.Fatalf("%s unexpectedly succeeded", tc.name)
				}
			})
		}
	})
}

func TestInstanceURLRepoValidRedactionAndUINavigationHardening(t *testing.T) {
	t.Run("instanceURL and validRepo reject edge cases", func(t *testing.T) {
		for _, bad := range []string{
			"https://:8420",
			"https://graft.example.com?",
			"https://graft.example.com#",
			"https://graft.example.com/\x1b",
		} {
			if _, err := instanceURL(bad); err == nil {
				t.Fatalf("instanceURL accepted %q", bad)
			}
		}
		if got, err := instanceURL("http://LOCALHOST:8420/"); err != nil || got != "http://LOCALHOST:8420" {
			t.Fatalf("instanceURL rejected uppercase localhost: got=%q err=%v", got, err)
		}
		for _, bad := range [][2]string{
			{"ac\tme", "app"},
			{"acme", "ap\x1bp"},
			{"acme", "ap\x7fp"},
		} {
			if err := validRepo(bad[0], bad[1]); err == nil {
				t.Fatalf("validRepo accepted control chars %v", bad)
			}
		}
	})

	t.Run("redactSecrets scrubs parens in proxy userinfo, path-escaped tokens, non-Bearer auth headers, and ambient proxy secrets", func(t *testing.T) {
		tok := "graft+tok/with:special"
		proxyPass := "pw(1)secret/slash"
		t.Setenv("HTTPS_PROXY", "http://proxyuser:"+url.QueryEscape(proxyPass)+"@proxy.example.com:8080")

		raw := fmt.Sprintf(
			`proxy https://proxyuser:p(1)secret@proxy.example.com:8080 failed; tok=%s rawpw=%s Authorization: Token custom_tok_999 Proxy-Authorization: Digest response="abc_secret"`,
			url.PathEscape(tok), proxyPass,
		)
		out := redactSecrets(raw, tok)
		for _, leaked := range []string{
			"p(1)secret",
			url.PathEscape(tok),
			proxyPass,
			"custom_tok_999",
			"abc_secret",
		} {
			if strings.Contains(out, leaked) {
				t.Fatalf("redactSecrets leaked %q in %q", leaked, out)
			}
		}
		if !strings.Contains(out, "@proxy.example.com:8080") {
			t.Fatalf("redactSecrets corrupted proxy host in %q", out)
		}
	})

	t.Run("navigation clears stale comment draft and safePRLink bounds URL length", func(t *testing.T) {
		f := newFakeGraft(t)
		a := f.app(t)

		draftState := ext.EncodeState(pageState{
			Mode:    "review-comment",
			Owner:   "acme",
			Repo:    "app",
			PRID:    28348,
			DraftID: "stale-draft-id",
			Body:    "sensitive previous draft",
		})
		backRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "back", State: draftState,
		}})
		if err != nil {
			t.Fatalf("back action failed: %v", err)
		}
		if strings.Contains(string(backRes.View.State), "sensitive previous draft") ||
			strings.Contains(string(backRes.View.State), "stale-draft-id") {
			t.Fatalf("back action leaked stale draft into list state: %s", string(backRes.View.State))
		}

		// Oversized canonical URL (> wire.StringMost) must be dropped so detailView passes wire.CheckView.
		longPR := samplePR()
		longPR.CanonicalURL = "https://github.com/nwverse/persona/pull/" + strings.Repeat("1", wire.StringMost+10)
		v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
			pageState{Mode: "detail", Owner: "acme", Repo: "app", PRID: 28348, DraftID: "d1"}, longPR, nil)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView with oversized canonical URL failed wire.CheckView: %v", err)
		}
	})

	t.Run("list view keeps PR list on independent optional radar/train timeout and aborts when parent ctx cancels", func(t *testing.T) {
		radarEntered := make(chan struct{}, 2)
		releaseRadar := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/persona/repos/acme/app/pulls":
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"number": "28348", "title": "keep PR list", "state": "open", "mergeable": "clean", "author": "alice", "head_ref": "a", "base_ref": "main"},
				})
			case "/api/v1/repos/acme/app/radar":
				select {
				case radarEntered <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
				case <-releaseRadar:
				}
			case "/api/v1/repos/acme/app/train":
				_ = json.NewEncoder(w).Encode(trainReport{Repo: "acme/app", BaseBranch: "main"})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		var once sync.Once
		unblock := func() { once.Do(func() { close(releaseRadar) }) }
		t.Cleanup(unblock)

		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testToken), receipts: store}
		// Short independent per-request client timeout while parent ctx remains live.
		a.client.http.Timeout = 40 * time.Millisecond

		view, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "list", Owner: "acme", Repo: "app"}),
		}})
		if err != nil {
			t.Fatalf("list view failed when optional /radar timed out independently: %v", err)
		}
		if err := wire.CheckView(view); err != nil {
			t.Fatalf("partial list view failed CheckView: %v", err)
		}
		// Expect train + open PRs (2 sections; timed-out radar gracefully omitted).
		if len(view.Sections) != 2 {
			t.Fatalf("partial list view sections=%d, want 2 (train + open PRs)", len(view.Sections))
		}
		<-radarEntered

		// When parent ctx itself is canceled while /radar is blocked, render must abort with context.Canceled.
		a.client.http.Timeout = 5 * time.Second
		pctx, cancel := context.WithCancel(t.Context())
		go func() {
			<-radarEntered
			cancel()
		}()
		if _, err := a.render(pctx, &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "list", Owner: "acme", Repo: "app"}),
		}}); !errors.Is(err, context.Canceled) {
			t.Fatalf("parent ctx cancellation during /radar returned %v, want context.Canceled", err)
		}
		unblock()
	})
}

func TestRedactionAndStrictJSONRapidProperties(t *testing.T) {
	t.Run("redaction never leaks raw, query-escaped, or path-escaped secrets or RFC3986 userinfo", func(t *testing.T) {
		var checked int
		rapid.Check(t, func(rt *rapid.T) {
			// Generate valid ASCII token (0x21..0x7e) including symbols like +, /, :, (, ).
			tokBytes := rapid.SliceOfN(rapid.ByteRange(0x21, 0x7e), 8, 24).Draw(rt, "tok")
			tok := "tk_" + string(tokBytes)
			// Generate proxy password with RFC 3986 sub-delims including parentheses.
			pw := "pw_" + rapid.StringMatching(`[A-Za-z0-9()!$&*+=_-]{6,16}`).Draw(rt, "pw")
			scheme := rapid.SampledFrom([]string{"Token", "Bearer", "Basic", "Digest"}).Draw(rt, "scheme")
			hdrVal := "hv_" + rapid.StringMatching(`[A-Za-z0-9._-]{8,20}`).Draw(rt, "hdrVal")

			msg := fmt.Sprintf(
				`dial https://u:%s@proxy.internal:8080/path?k=1 err raw=%s qe=%s pe=%s Authorization: %s %s`,
				pw, tok, url.QueryEscape(tok), url.PathEscape(tok), scheme, hdrVal,
			)
			got := redactSecrets(msg, tok)
			for _, secret := range []string{tok, url.QueryEscape(tok), url.PathEscape(tok), pw, hdrVal} {
				if strings.Contains(got, secret) {
					rt.Fatalf("secret %q leaked in %q (raw=%q)", secret, got, msg)
				}
			}
			checked++
		})
		if checked == 0 {
			t.Fatal("anti-vacuity: no redaction property cases executed")
		}
	})

	t.Run("tool decode rejects any trailing JSON delimiter or token", func(t *testing.T) {
		var checked int
		rapid.Check(t, func(rt *rapid.T) {
			owner := rapid.StringMatching(`[a-z0-9-]{1,12}`).Draw(rt, "owner")
			repo := rapid.StringMatching(`[a-z0-9-]{1,12}`).Draw(rt, "repo")
			trailing := rapid.SampledFrom([]string{"}", "]", "{}", "[]", "0", "null", `"x"`, ",", "\v", "\f", "\u00a0"}).Draw(rt, "trailing")
			raw := fmt.Sprintf(`{"owner":%q,"repo":%q}%s`, owner, repo, trailing)
			var dst struct {
				Owner string `json:"owner"`
				Repo  string `json:"repo"`
			}
			if err := decode(json.RawMessage(raw), &dst); err == nil {
				rt.Fatalf("decode accepted trailing %q in %s", trailing, raw)
			}
			checked++
		})
		if checked == 0 {
			t.Fatal("anti-vacuity: no decode property cases executed")
		}
	})

	t.Run("status sequencing never regresses under arbitrary out-of-order completions", func(t *testing.T) {
		var checked int
		rapid.Check(t, func(rt *rapid.T) {
			a := newApp()
			dir := t.TempDir()
			if _, err := a.init(t.Context(), graftInitParams(dir, "https://graft.example.com", testToken), nil); err != nil {
				rt.Fatal(err)
			}
			type op struct {
				gen uint64
				seq uint64
				err error
			}
			nOps := rapid.IntRange(4, 16).Draw(rt, "nOps")
			ops := make([]op, 0, nOps)
			for range nOps {
				c, _, _, gen, seq := a.snapshot()
				if c == nil {
					rt.Fatal("nil client")
				}
				kind := rapid.IntRange(0, 4).Draw(rt, "kind")
				var err error
				switch kind {
				case 0:
					err = nil
				case 1:
					err = errUnavailable
				case 2:
					err = errToken
				case 3:
					err = errNotFound
				case 4:
					err = context.Canceled
				}
				ops = append(ops, op{gen: gen, seq: seq, err: err})
			}
			perm := rapid.Permutation(ops).Draw(rt, "order")
			var maxHealthSeq uint64
			var wantErr error
			var wantHasOK bool
			for _, o := range perm {
				a.record(o.gen, o.seq, o.err)
				if !shouldRecordStatus(o.err) {
					continue
				}
				if o.seq >= maxHealthSeq {
					maxHealthSeq = o.seq
					if o.err == nil {
						wantErr = nil
						wantHasOK = true
					} else {
						wantErr = o.err
					}
				}
			}
			st := a.status()
			if wantErr == nil {
				if st["state"] != "ok" || st["error"] != nil {
					rt.Fatalf("want ok status, got %v", st)
				}
				if wantHasOK {
					if _, ok := st["last_sync"]; !ok {
						rt.Fatalf("expected last_sync in %v", st)
					}
				}
			} else if errors.Is(wantErr, errToken) {
				if st["state"] != "not_signed_in" {
					rt.Fatalf("want not_signed_in, got %v", st)
				}
			} else if st["state"] != "error" {
				rt.Fatalf("want error state, got %v", st)
			}
			checked++
		})
		if checked == 0 {
			t.Fatal("anti-vacuity: no status property cases executed")
		}
	})
}
