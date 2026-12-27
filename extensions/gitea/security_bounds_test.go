package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestAppNilSafetyAndReinitClearsState(t *testing.T) {
	t.Run("zero app does not panic on status, render, callTool, doAction", func(t *testing.T) {
		var a app
		st := a.status()
		if st["state"] != "not_configured" {
			t.Fatalf("status=%v, want not_configured", st)
		}
		v, err := a.render(t.Context(), &ext.UIRequest{})
		if err != nil || wire.CheckView(v) != nil {
			t.Fatalf("render zero app: %v %+v", err, v)
		}
		if _, err := a.callTool(t.Context(), "gitea_prs", []byte(`{"owner":"reading","repo":"notes"}`)); err == nil {
			t.Fatal("expected unconfigured error from callTool")
		}
		if _, err := a.doAction(t.Context(), "zero-1", "gitea_approve", []byte(`{"owner":"reading","repo":"notes","number":42}`)); err == nil {
			t.Fatal("expected unconfigured error from doAction")
		}
	})

	t.Run("status reports not_configured when base is empty even if token is set", func(t *testing.T) {
		a := &app{client: newClient("", testToken), receipts: newWriteStore("")}
		if got := a.status()["state"]; got != "not_configured" {
			t.Fatalf("status state=%v, want not_configured", got)
		}
	})

	t.Run("status reports not_signed_in when configured token has control characters", func(t *testing.T) {
		a := &app{client: newClient("https://gitea.example.com", "bad\ntoken"), receipts: newWriteStore("")}
		st := a.status()
		if st["state"] != "not_signed_in" {
			t.Fatalf("status=%v, want not_signed_in", st)
		}
	})

	t.Run("init rejects nil params and resets stale credentials and prior errors", func(t *testing.T) {
		f := newFakeGitea(t)
		a := newApp()
		if _, err := a.init(t.Context(), nil, nil); err == nil {
			t.Fatal("init accepted nil params")
		}
		dir := t.TempDir()
		cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})
		initConfigured := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:    cfg,
				Secrets:   map[string]string{"access_token": testToken},
				Extension: &wire.ExtensionInfo{ID: "gitea", Version: about.Version, DataDir: dir},
			},
		}
		if _, err := a.init(t.Context(), initConfigured, nil); err != nil {
			t.Fatalf("init configured: %v", err)
		}
		a.record(errToken)
		if got := a.status()["state"]; got != "not_signed_in" {
			t.Fatalf("expected not_signed_in after recording errToken, got %v", got)
		}
		if _, err := a.init(t.Context(), initConfigured, nil); err != nil {
			t.Fatalf("reinit configured: %v", err)
		}
		if got := a.status()["state"]; got != "ok" {
			t.Fatalf("status after reinit = %v, want ok", got)
		}
		initEmpty := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Extension: &wire.ExtensionInfo{ID: "gitea", Version: about.Version, DataDir: dir},
			},
		}
		if _, err := a.init(t.Context(), initEmpty, nil); err != nil {
			t.Fatalf("reinit empty: %v", err)
		}
		if got := a.status()["state"]; got != "not_configured" {
			t.Fatalf("status after clearing config = %v, want not_configured", got)
		}
		if _, err := a.callTool(t.Context(), "gitea_prs", []byte(`{"owner":"reading","repo":"notes"}`)); err == nil {
			t.Fatal("stale credentials still succeeded after empty reinit")
		}
	})

	t.Run("concurrent init and reads do not race", func(t *testing.T) {
		f := newFakeGitea(t)
		a := f.app()
		dir := t.TempDir()
		cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL})
		in := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Config:    cfg,
				Secrets:   map[string]string{"access_token": testToken},
				Extension: &wire.ExtensionInfo{ID: "gitea", Version: about.Version, DataDir: dir},
			},
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			for range 10 {
				_, _ = a.init(t.Context(), in, nil)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			for range 10 {
				_, _ = a.callTool(t.Context(), "gitea_prs", []byte(`{"owner":"reading","repo":"notes"}`))
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			for range 10 {
				_ = a.status()
				_, _ = a.render(t.Context(), &ext.UIRequest{})
			}
		}()
		close(start)
		wg.Wait()
	})
}

func TestWriteStoreConcurrencyInFlightAndRollback(t *testing.T) {
	t.Run("distinct request IDs execute concurrently without blocking each other", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		secondDone := make(chan error, 1)

		var firstCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/pulls/1/reviews") {
				if firstCalls.Add(1) == 1 {
					close(entered)
					<-release
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"state": "APPROVED"})
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		firstDone := make(chan error, 1)
		go func() {
			_, err := a.doAction(t.Context(), "req-distinct-1", "gitea_approve", []byte(`{"owner":"reading","repo":"notes","number":1}`))
			firstDone <- err
		}()
		<-entered
		go func() {
			_, err := a.doAction(t.Context(), "req-distinct-2", "gitea_approve", []byte(`{"owner":"reading","repo":"notes","number":2}`))
			secondDone <- err
		}()
		if err := <-secondDone; err != nil {
			close(release)
			t.Fatalf("second distinct request failed: %v", err)
		}
		close(release)
		if err := <-firstDone; err != nil {
			t.Fatalf("first request failed: %v", err)
		}
	})

	t.Run("overlapping duplicate request_id waits for leader, respects waiter cancellation, and rejects mismatch", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		waitersReady := make(chan struct{}, 4)
		var calls atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"state": "APPROVED"})
		}))
		t.Cleanup(srv.Close)

		store := newWriteStore("")
		store.onWait = func() {
			waitersReady <- struct{}{}
		}
		a := &app{client: newClient(srv.URL, testToken), receipts: store}
		args := []byte(`{"owner":"reading","repo":"notes","number":42}`)

		type outcome struct {
			res actionResult
			err error
		}
		chLeader := make(chan outcome, 1)
		chWaiter := make(chan outcome, 1)
		chCanceled := make(chan outcome, 1)

		go func() {
			res, err := a.doAction(t.Context(), "dup-flight-1", "gitea_approve", args)
			chLeader <- outcome{res: res, err: err}
		}()
		<-entered

		go func() {
			res, err := a.doAction(t.Context(), "dup-flight-1", "gitea_approve", args)
			chWaiter <- outcome{res: res, err: err}
		}()
		<-waitersReady

		waiterCtx, cancelWaiter := context.WithCancel(t.Context())
		go func() {
			res, err := a.doAction(waiterCtx, "dup-flight-1", "gitea_approve", args)
			chCanceled <- outcome{res: res, err: err}
		}()
		<-waitersReady
		cancelWaiter()
		canceledOut := <-chCanceled
		if !errors.Is(canceledOut.err, context.Canceled) {
			close(release)
			t.Fatalf("canceled waiter err=%v, want context.Canceled", canceledOut.err)
		}

		if _, err := a.doAction(t.Context(), "dup-flight-1", "gitea_approve", []byte(`{"owner":"reading","repo":"notes","number":99}`)); err == nil {
			close(release)
			t.Fatal("mismatched in-flight request_id was accepted")
		}
		close(release)

		r1, r2 := <-chLeader, <-chWaiter
		if r1.err != nil || r2.err != nil {
			t.Fatalf("in-flight coalescing failed: leader=%v waiter=%v", r1.err, r2.err)
		}
		if r1.res.Text != "Approved PR #42" || r2.res.Text != r1.res.Text {
			t.Fatalf("waiter did not reuse leader result: leader=%q waiter=%q", r1.res.Text, r2.res.Text)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("upstream write calls=%d, want 1", got)
		}
	})

	t.Run("leader panic wakes waiting duplicate cleanly without deadlocking", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		waiterEntered := make(chan struct{}, 1)

		store := newWriteStore("")
		store.onWait = func() {
			waiterEntered <- struct{}{}
		}
		leaderPanicked := make(chan any, 1)
		waiterErr := make(chan error, 1)

		go func() {
			defer func() {
				leaderPanicked <- recover()
			}()
			_, _, _ = store.commitWithPreflight(t.Context(), "panic-1", "gitea_approve:k1", nil, func() (string, error) {
				close(entered)
				<-release
				panic("synthetic leader panic")
			})
		}()
		<-entered

		go func() {
			_, _, err := store.commitWithPreflight(t.Context(), "panic-1", "gitea_approve:k1", nil, func() (string, error) {
				t.Error("waiter must not execute fn")
				return "", nil
			})
			waiterErr <- err
		}()
		<-waiterEntered
		close(release)

		if rec := <-leaderPanicked; rec == nil {
			t.Fatal("expected leader panic to propagate")
		}
		err := <-waiterErr
		if err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Fatalf("waiter after leader panic got err=%v, want unknown outcome error", err)
		}
		store.mu.Lock()
		inFlightLen := len(store.inFlight)
		status := store.entries["panic-1"].Status
		store.mu.Unlock()
		if inFlightLen != 0 || status != "pending" {
			t.Fatalf("after leader panic: inFlight=%d status=%q, want 0 and pending", inFlightLen, status)
		}
	})

	t.Run("disk failure during final receipt write rolls back in-memory state to pending", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.commit("rollback-1", "gitea_approve:k1", func() (string, error) {
			if rmErr := os.Remove(store.path); rmErr != nil {
				return "", rmErr
			}
			if mkErr := os.Mkdir(store.path, 0o700); mkErr != nil {
				return "", mkErr
			}
			return "Approved PR #42", nil
		})
		if err == nil {
			t.Fatal("expected error when final receipt write fails")
		}
		store.mu.Lock()
		got := store.entries["rollback-1"]
		store.mu.Unlock()
		if got.Status != "pending" {
			t.Fatalf("in-memory receipt status=%q after write failure, want pending", got.Status)
		}
		if _, err := store.commit("rollback-1", "gitea_approve:k1", func() (string, error) {
			t.Fatal("must not re-execute pending receipt")
			return "", nil
		}); err == nil {
			t.Fatal("retrying failed-finalize receipt unexpectedly succeeded")
		}
	})

	t.Run("local unconfigured, invalid token, or pre-canceled context does not persist pending receipt", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient("", ""), receipts: store}
		if _, err := a.doAction(t.Context(), "unconf-1", "gitea_approve", []byte(`{"owner":"reading","repo":"notes","number":42}`)); err == nil {
			t.Fatal("expected unconfigured error")
		}
		f := newFakeGitea(t)
		aBadTok := &app{client: newClient(f.srv.URL, "bad\ntoken"), receipts: store}
		if _, err := aBadTok.doAction(t.Context(), "badtok-1", "gitea_approve", []byte(`{"owner":"reading","repo":"notes","number":42}`)); !errors.Is(err, errToken) {
			t.Fatalf("expected errToken, got %v", err)
		}
		aGood := &app{client: newClient(f.srv.URL, testToken), receipts: store}
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := aGood.doAction(canceledCtx, "precancel-1", "gitea_approve", []byte(`{"owner":"reading","repo":"notes","number":42}`)); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}

		store.mu.Lock()
		count := len(store.entries)
		store.mu.Unlock()
		if count != 0 {
			t.Fatalf("preflight failures polluted receipt store with %d entries", count)
		}
	})
}

func TestWriteStoreSymlinkAndSizeGuards(t *testing.T) {
	t.Run("rejects symlinked receipts file on open and write", func(t *testing.T) {
		dir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "target.json")
		if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(dir, "write-receipts.json")
		if err := os.Symlink(outside, linkPath); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore followed symlinked receipts file")
		}
		s := newWriteStore(linkPath)
		s.entries["r1"] = writeReceipt{Key: "k", Status: "done"}
		if err := s.write(); err == nil {
			t.Fatal("writeStore.write overwrote symlinked receipts file")
		}
	})

	t.Run("rejects symlinked data directory and oversized receipts file on open", func(t *testing.T) {
		realDir := t.TempDir()
		linkDir := filepath.Join(t.TempDir(), "data-link")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(linkDir); err == nil {
			t.Fatal("openWriteStore accepted symlinked data directory")
		}

		bigDir := t.TempDir()
		bigPath := filepath.Join(bigDir, "write-receipts.json")
		if err := os.WriteFile(bigPath, make([]byte, maxReceiptStoreBytes+10), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(bigDir); err == nil {
			t.Fatal("openWriteStore accepted oversized receipts file")
		}
	})

	t.Run("rejects duplicate keys, inner shadowed keys, unknown fields, empty key, or >256 entries while keeping case-sensitive top-level IDs", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "write-receipts.json")

		badContents := []string{
			`{"a":{"key":"k1","status":"done"},"a":{"key":"k2","status":"done"}}`,
			`{"a":{"key":"k1","status":"done","STATUS":"pending"}}`,
			`{"a":{"key":"k1","status":"done","extra":true}}`,
			`{"a":{"key":"","status":"done"}}`,
			`{"a":{"key":"k1","status":"done"}} trailing`,
			`null`,
		}
		for _, content := range badContents {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(dir); err == nil {
				t.Fatalf("openWriteStore accepted invalid content: %s", content)
			}
		}

		// Distinct case-only request IDs are valid top-level map keys.
		if err := os.WriteFile(path, []byte(`{"ReqA":{"key":"k1","status":"done"},"reqa":{"key":"k2","status":"done"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := openWriteStore(dir)
		if err != nil || len(s.entries) != 2 {
			t.Fatalf("case-sensitive top-level request IDs failed to load: %v", err)
		}

		entries := make(map[string]writeReceipt, 260)
		for i := range 260 {
			entries[strings.Repeat("x", 1)+string(rune('a'+i%26))+string(rune('0'+i/26))] = writeReceipt{Key: "k", Status: "done"}
		}
		raw, _ := json.Marshal(entries)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted more than 256 receipts")
		}
	})
}

func TestDraftIDAndRequestIDLengthBoundsPreventBrick(t *testing.T) {
	f := newFakeGitea(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(f.srv.URL, testToken), receipts: store}

	oversizedDraft := strings.Repeat("d", 120)
	_, err = a.action(t.Context(), withAction(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, "approve", pageState{
		Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, DraftID: oversizedDraft,
	}))
	if err == nil {
		t.Fatal("approve accepted DraftID that produces >128-byte request_id")
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("write store bricked after oversized draft attempt: %v", err)
	}

	// Exact boundary draft ID (117 bytes -> 128 bytes with "ui-approve:" prefix) succeeds and reopens cleanly.
	maxDraft := strings.Repeat("d", maxDraftIDBytes)
	res, err := a.action(t.Context(), withAction(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, "approve", pageState{
		Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, DraftID: maxDraft,
	}))
	if err != nil || !res.Pop {
		t.Fatalf("exact boundary DraftID (%d bytes) failed: %v %+v", maxDraftIDBytes, err, res)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("reopening store after boundary DraftID failed: %v", err)
	}

	for _, badDraft := range []string{"   ", "draft\u202eid", "draft\nid"} {
		_, err := a.action(t.Context(), withAction(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, "approve", pageState{
			Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, DraftID: badDraft,
		}))
		if err == nil {
			t.Fatalf("approve accepted invalid draft ID %q", badDraft)
		}
	}
}

func TestInstanceURLAndPathTraversalHardening(t *testing.T) {
	t.Run("instanceURL rejects malformed host, ports, empty query/fragment, traversal and allows valid local/HTTPS", func(t *testing.T) {
		goodURLs := map[string]string{
			"https://gitea.example.com/sub/": "https://gitea.example.com/sub",
			"HTTPS://gitea.example.com":      "https://gitea.example.com",
			"http://localhost:3000/":         "http://localhost:3000",
			"http://LOCALHOST:3000":          "http://LOCALHOST:3000",
			"http://[::1]:3000/":             "http://[::1]:3000",
		}
		for raw, want := range goodURLs {
			got, err := instanceURL(raw)
			if err != nil || got != want {
				t.Fatalf("instanceURL(%q) = (%q, %v), want (%q, nil)", raw, got, err, want)
			}
		}

		badURLs := []string{
			"https://:443",
			"https://gitea.example.com:",
			"https://gitea.example.com:0",
			"https://gitea.example.com:99999",
			"https://gitea.example.com/?",
			"https://gitea.example.com/#",
			"https://gitea.example.com/sub/../admin",
			"https://gitea.example.com/sub/%2e%2e/admin",
			"https://gitea.example.com/sub\\evil",
			"https://gitea.example.com/\u202epath",
			"http://127.0.0.1.evil.com:3000",
			"http://0.0.0.0:3000",
		}
		for _, raw := range badURLs {
			if got, err := instanceURL(raw); err == nil {
				t.Fatalf("instanceURL(%q) unexpectedly accepted as %q", raw, got)
			}
		}
	})

	t.Run("validRepo rejects dot traversal, backslashes, control chars, and BiDi while keeping dotted names", func(t *testing.T) {
		if err := validRepo("my.org-1", "service_v2.0"); err != nil {
			t.Fatalf("validRepo rejected legitimate dotted repo: %v", err)
		}
		badSegs := []string{
			".",
			"..",
			"bad\\repo",
			"bad%2erepo",
			"bad\trepo",
			"bad\x1brepo",
			"bad\vrepo",
			"bad\u202erepo",
			"bad\u2028repo",
			"bad repo",
			string([]byte{0xff, 0xfe}),
		}
		for _, seg := range badSegs {
			if err := validRepo("reading", seg); err == nil {
				t.Fatalf("validRepo accepted malicious repo segment %q", seg)
			}
			if err := validRepo(seg, "notes"); err == nil {
				t.Fatalf("validRepo accepted malicious owner segment %q", seg)
			}
		}
	})
}

func TestTokenValidationRedactionRedirectAndCancellation(t *testing.T) {
	t.Run("rejects tokens with control characters, whitespace, or BiDi before network I/O", func(t *testing.T) {
		var hit atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		for _, tok := range []string{"abc\r\nX-Injected: 1", "abc def", "abc\u202edef", "abc\x00def"} {
			c := newClient(srv.URL, tok)
			if _, err := c.pullRequests(t.Context(), "reading", "notes", 1); !errors.Is(err, errToken) {
				t.Fatalf("token %q: err=%v, want errToken", tok, err)
			}
		}
		if hit.Load() != 0 {
			t.Fatalf("invalid tokens reached server %d times", hit.Load())
		}
	})

	t.Run("redacts proxy credentials and configured token from transport errors without mangling prose", func(t *testing.T) {
		secretTok := "gtp_super_secret_token_987654"
		c := newClient("https://gitea.example.com", secretTok)
		c.http = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("proxyconnect tcp: proxy http://proxyuser:proxypass@proxy.internal:8080 failed with Authorization: token " + secretTok)
			}),
			CheckRedirect: ext.NoRedirectCheck,
		}
		_, err := c.pullRequests(t.Context(), "reading", "notes", 1)
		if err == nil {
			t.Fatal("expected transport error")
		}
		msg := err.Error()
		for _, leak := range []string{secretTok, "proxyuser", "proxypass"} {
			if strings.Contains(msg, leak) {
				t.Fatalf("transport error leaked secret %q: %s", leak, msg)
			}
		}
		if got := redactSecrets("Gitea personal access token is not configured", ""); got != "Gitea personal access token is not configured" {
			t.Fatalf("redactSecrets mangled plain prose: %q", got)
		}
	})

	t.Run("does not follow redirects and rejects oversized or empty 200 JSON responses", func(t *testing.T) {
		var redirected atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirected.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(target.Close)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/repos/reading/redir/pulls":
				http.Redirect(w, r, target.URL+"/leak", http.StatusFound)
			case "/api/v1/repos/reading/empty/pulls/1":
				w.WriteHeader(http.StatusOK)
			case "/api/v1/repos/reading/huge/pulls":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`"` + strings.Repeat("a", maxResponseBytes+10) + `"`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		c := newClient(srv.URL, testToken)
		if _, err := c.pullRequests(t.Context(), "reading", "redir", 1); err == nil {
			t.Fatal("redirect unexpectedly succeeded")
		}
		if redirected.Load() != 0 {
			t.Fatalf("client followed redirect %d times", redirected.Load())
		}
		if _, err := c.pullRequest(t.Context(), "reading", "empty", 1); err == nil {
			t.Fatal("empty 200 JSON response unexpectedly succeeded")
		}
		if _, err := c.pullRequests(t.Context(), "reading", "huge", 1); err == nil || !strings.Contains(err.Error(), "oversized") {
			t.Fatalf("oversized response err=%v, want oversized error", err)
		}
	})

	t.Run("preserves context.Canceled and does not poison connector status", func(t *testing.T) {
		f := newFakeGitea(t)
		a := f.app()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := a.callTool(ctx, "gitea_prs", []byte(`{"owner":"reading","repo":"notes"}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected wrapped context.Canceled, got %v", err)
		}
		if got := a.status()["state"]; got != "ok" {
			t.Fatalf("caller cancellation poisoned status to %v", got)
		}
	})

	t.Run("comments and write auth failures are recorded in connector status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/pulls/42") {
				_ = json.NewEncoder(w).Encode(samplePR())
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(srv.Close)

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		if _, err := a.callTool(t.Context(), "gitea_pr", []byte(`{"owner":"reading","repo":"notes","number":42}`)); !errors.Is(err, errToken) {
			t.Fatalf("expected errToken, got %v", err)
		}
		if got := a.status()["state"]; got != "not_signed_in" {
			t.Fatalf("comments auth failure not recorded in status: %v", got)
		}

		a2 := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		if _, err := a2.doAction(t.Context(), "auth-write-1", "gitea_approve", []byte(`{"owner":"reading","repo":"notes","number":42}`)); !errors.Is(err, errToken) {
			t.Fatalf("expected wrapped errToken on write, got %v", err)
		}
		if got := a2.status()["state"]; got != "not_signed_in" {
			t.Fatalf("write auth failure not recorded in status: %v", got)
		}
	})
}

func TestStrictDecodingAndApprovalSummarySafety(t *testing.T) {
	f := newFakeGitea(t)
	a := f.app()

	t.Run("rejects trailing closing delimiter, duplicate keys, case-folded shadowing, and invalid UTF-8 in args", func(t *testing.T) {
		badPayloads := [][]byte{
			[]byte(`{"owner":"reading","repo":"notes","number":42}}`),
			[]byte(`{"owner":"reading","repo":"notes","number":42}]`),
			[]byte(`{"owner":"reading","repo":"notes","number":42,"number":99}`),
			[]byte(`{"owner":"reading","OWNER":"evil","repo":"notes","number":42}`),
			[]byte(`null`),
			[]byte("{\"owner\":\"reading\",\"repo\":\"notes\",\"number\":42,\"body\":\"a\xff\"}"),
		}
		for _, payload := range badPayloads {
			if _, err := describeAction("gitea_approve", json.RawMessage(payload)); err == nil {
				t.Fatalf("describeAction(approve) accepted invalid JSON payload %q", payload)
			}
			if _, err := describeAction("gitea_comment", json.RawMessage(payload)); err == nil {
				t.Fatalf("describeAction(comment) accepted invalid JSON payload %q", payload)
			}
			if _, err := a.callTool(t.Context(), "gitea_pr", json.RawMessage(payload)); err == nil {
				t.Fatalf("callTool accepted invalid JSON payload %q", payload)
			}
		}
	})

	t.Run("rejects duplicate keys and case-folded shadowing in connector envelope while tolerating forward-compatible fields", func(t *testing.T) {
		// Control: valid envelope with forward-compatible call context fields must succeed.
		validEnv := `{"contribution":"gitea","name":"gitea_prs","args":{"owner":"reading","repo":"notes"},"track":"main","conversation_id":"conv_1"}`
		if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(validEnv)); err != nil {
			t.Fatalf("valid connector envelope with forward-compatible fields rejected: %v", err)
		}
		// Control: null params for parameterless status stays compatible.
		if _, err := a.connector(t.Context(), "status", json.RawMessage("null")); err != nil {
			t.Fatalf("status with null params rejected: %v", err)
		}

		badEnvelopes := []struct {
			method string
			raw    string
		}{
			{"tools.call", `{"name":"gitea_prs","NAME":"gitea_prs","args":{"owner":"reading","repo":"notes"}}`},
			{"tools.call", `{"name":"gitea_prs","name":"gitea_prs","args":{"owner":"reading","repo":"notes"}}`},
			{"tools.call", `{"name":"gitea_prs","args":{"owner":"reading","repo":"notes"}}}`},
			{"actions.describe", `{"name":"gitea_approve","NAME":"gitea_approve","args":{"owner":"reading","repo":"notes","number":42}}`},
		}
		for _, tc := range badEnvelopes {
			if _, err := a.connector(t.Context(), tc.method, json.RawMessage(tc.raw)); err == nil {
				t.Fatalf("connector(%s) accepted malformed envelope %s", tc.method, tc.raw)
			}
		}
	})

	t.Run("enforces per-tool and per-action argument isolation and explicit page minimum", func(t *testing.T) {
		if _, err := describeAction("gitea_approve", []byte(`{"owner":"reading","repo":"notes","number":42,"body":"unexpected"}`)); err == nil {
			t.Fatal("gitea_approve accepted unexpected body field")
		}
		if _, err := a.callTool(t.Context(), "gitea_prs", []byte(`{"owner":"reading","repo":"notes","number":42}`)); err == nil {
			t.Fatal("gitea_prs accepted unexpected number field")
		}
		if _, err := a.callTool(t.Context(), "gitea_pr", []byte(`{"owner":"reading","repo":"notes","number":42,"page":1}`)); err == nil {
			t.Fatal("gitea_pr accepted unexpected page field")
		}
		if _, err := a.callTool(t.Context(), "gitea_prs", []byte(`{"owner":"reading","repo":"notes","page":0}`)); err == nil {
			t.Fatal("gitea_prs accepted explicit page=0")
		}
	})

	t.Run("rejects BiDi overrides, line separators, and invalid UTF-8 in comments", func(t *testing.T) {
		for _, body := range []string{"looks good \u202e evil", "line1\u2028line2", "line1\u2029line2"} {
			raw, _ := json.Marshal(commentArgs{Owner: "reading", Repo: "notes", Number: 42, Body: body})
			if _, err := describeAction("gitea_comment", raw); err == nil {
				t.Fatalf("describeAction accepted unsafe comment %q", body)
			}
		}
		if err := validComment(string([]byte{'a', 0xff})); err == nil {
			t.Fatal("validComment accepted invalid UTF-8")
		}
	})
}

func TestStrictJSONUnicodeSimpleFoldDuplicateAndShadowingKeys(t *testing.T) {
	f := newFakeGitea(t)
	a := f.app()

	// 1. Connector envelope must reject Unicode simple-fold duplicate keys
	// (e.g. request_id + reque\u017ft_id, args + arg\u017f, raw and \u-escaped)
	// as well as single non-canonical folded top-level keys that Go encoding/json
	// silently folds onto lowercase struct fields.
	envCases := []struct {
		name   string
		method string
		raw    string
	}{
		{"dup_long_s_request_id", "actions.do", `{"contribution":"gitea","name":"gitea_approve","request_id":"r1","reque` + "\u017f" + `t_id":"r2","args":{"owner":"reading","repo":"notes","number":42}}`},
		{"dup_long_s_escaped_request_id", "actions.do", `{"contribution":"gitea","name":"gitea_approve","request_id":"r1","reque\u017ft_id":"r2","args":{"owner":"reading","repo":"notes","number":42}}`},
		{"dup_upper_and_long_s_request_id", "actions.do", `{"contribution":"gitea","name":"gitea_approve","REQUEST_ID":"r1","reque` + "\u017f" + `t_id":"r2","args":{"owner":"reading","repo":"notes","number":42}}`},
		{"dup_long_s_args", "tools.call", `{"contribution":"gitea","name":"gitea_prs","args":{"owner":"reading","repo":"notes"},"arg` + "\u017f" + `":{"owner":"reading","repo":"notes"}}`},
		{"single_long_s_request_id", "actions.do", `{"contribution":"gitea","name":"gitea_approve","reque` + "\u017f" + `t_id":"r-single","args":{"owner":"reading","repo":"notes","number":42}}`},
		{"single_upper_request_id", "actions.do", `{"contribution":"gitea","name":"gitea_approve","REQUEST_ID":"r-upper","args":{"owner":"reading","repo":"notes","number":42}}`},
		{"single_long_s_args", "tools.call", `{"contribution":"gitea","name":"gitea_prs","arg` + "\u017f" + `":{"owner":"reading","repo":"notes"}}`},
	}
	for _, tc := range envCases {
		t.Run("connector/"+tc.name, func(t *testing.T) {
			if _, err := a.connector(t.Context(), tc.method, json.RawMessage(tc.raw)); err == nil {
				t.Errorf("connector(%s) accepted Unicode-folded/non-canonical payload %s", tc.method, tc.raw)
			}
		})
	}
	if f.approves != 0 {
		t.Fatalf("rejected connector envelopes triggered %d upstream approvals", f.approves)
	}

	// Sanity control: verify Go encoding/json really folds U+017F (ſ) onto 's'
	// and U+212A (K) onto 'k' so the regression assertions above are non-vacuous.
	var foldProbe struct {
		RequestID string `json:"request_id"`
		Key       string `json:"key"`
	}
	if err := json.Unmarshal([]byte(`{"request_id":"r1","reque`+"\u017f"+`t_id":"r2","key":"k1","`+"\u212a"+`ey":"k2"}`), &foldProbe); err != nil {
		t.Fatalf("json.Unmarshal fold probe failed: %v", err)
	}
	if foldProbe.RequestID != "r2" || foldProbe.Key != "k2" {
		t.Fatalf("encoding/json did not fold U+017F/U+212A as expected: %+v", foldProbe)
	}

	// 2. Persistent write store must reject Unicode simple-fold duplicate and
	// non-canonical nested struct fields (status + \u017ftatus, key + \u212aey,
	// single \u017ftatus / \u212aey / KEY) while preserving distinct case-sensitive
	// top-level request_ids.
	storeCases := map[string]string{
		"dup_long_s_status":         `{"r1":{"key":"k","status":"pending","` + "\u017f" + `tatus":"done"}}`,
		"dup_long_s_escaped_status": `{"r1":{"key":"k","status":"pending","\u017ftatus":"done"}}`,
		"dup_kelvin_key":            `{"r1":{"key":"k1","` + "\u212a" + `ey":"k2","status":"done"}}`,
		"dup_kelvin_escaped_key":    `{"r1":{"key":"k1","\u212aey":"k2","status":"done"}}`,
		"dup_upper_and_kelvin_key":  `{"r1":{"KEY":"k1","` + "\u212a" + `ey":"k2","status":"done"}}`,
		"single_long_s_status":      `{"r1":{"key":"k","` + "\u017f" + `tatus":"done"}}`,
		"single_kelvin_key":         `{"r1":{"` + "\u212a" + `ey":"k","status":"done"}}`,
		"single_upper_status":       `{"r1":{"key":"k","STATUS":"done"}}`,
	}
	for name, payload := range storeCases {
		t.Run("store/"+name, func(t *testing.T) {
			d := t.TempDir()
			if err := os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(payload), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(d); err == nil {
				t.Errorf("openWriteStore accepted Unicode-folded/non-canonical nested receipt %s", name)
			}
		})
	}

	// Case-sensitive top-level request_ids (including ASCII s vs U+017F long s)
	// must continue loading as distinct persisted map entries.
	t.Run("store/distinct_top_level_map_keys", func(t *testing.T) {
		d := t.TempDir()
		payload := `{"req-s":{"key":"k1","status":"done"},"req-` + "\u017f" + `":{"key":"k2","status":"done"}}`
		if err := os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := openWriteStore(d)
		if err != nil || len(s.entries) != 2 {
			t.Fatalf("openWriteStore rejected distinct top-level request_ids: %v", err)
		}
	})

	// 3. Tool/action arguments and page state must reject single non-canonical
	// top-level keys (e.g. OWNER, O) that Go encoding/json folds onto lowercase
	// struct tags, as well as Unicode simple-fold duplicate keys.
	if _, err := describeAction("gitea_approve", []byte(`{"OWNER":"reading","repo":"notes","number":42}`)); err == nil {
		t.Errorf("describeAction accepted non-canonical uppercase key OWNER")
	}
	if _, err := a.callTool(t.Context(), "gitea_pr", []byte(`{"OWNER":"reading","repo":"notes","number":42}`)); err == nil {
		t.Errorf("callTool accepted non-canonical uppercase key OWNER")
	}
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: `{"O":"reading","r":"notes","m":"list"}`,
	}}); err == nil {
		t.Errorf("render accepted non-canonical uppercase page state key O")
	}

	// 4. Direct checkStrictJSONObject must reject Unicode simple-fold collisions
	// under both requireLowerTopLevel=false and requireLowerTopLevel=true, and
	// reject single non-canonical folded keys when requireLowerTopLevel=true.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"long_s_request_id", `{"request_id":"r1","reque` + "\u017f" + `t_id":"r2"}`},
		{"long_s_escaped", `{"request_id":"r1","reque\u017ft_id":"r2"}`},
		{"long_s_and_upper", `{"REQUEST_ID":"r1","reque` + "\u017f" + `t_id":"r2"}`},
		{"kelvin_key", `{"key":"k1","` + "\u212a" + `ey":"k2"}`},
		{"kelvin_escaped", `{"key":"k1","\u212aey":"k2"}`},
		{"kelvin_and_upper", `{"KEY":"k1","` + "\u212a" + `ey":"k2"}`},
		{"micro_vs_greek_mu", `{"` + "\u00b5" + `":"1","` + "\u03bc" + `":"2"}`},
		{"final_vs_small_sigma", `{"` + "\u03c3" + `":"1","` + "\u03c2" + `":"2"}`},
		{"nested_long_s", `{"outer":{"status":"pending","` + "\u017f" + `tatus":"done"}}`},
		{"nested_kelvin", `{"outer":{"key":"k1","` + "\u212a" + `ey":"k2"}}`},
	} {
		t.Run("direct/"+tc.name, func(t *testing.T) {
			if err := checkStrictJSONObject([]byte(tc.raw), maxArgsBytes, true, false); err == nil {
				t.Errorf("checkStrictJSONObject(true, false) accepted Unicode-folded duplicate %s", tc.raw)
			}
			if err := checkStrictJSONObject([]byte(tc.raw), maxArgsBytes, true, true); err == nil {
				t.Errorf("checkStrictJSONObject(true, true) accepted Unicode-folded duplicate %s", tc.raw)
			}
		})
	}
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"single_long_s", `{"reque` + "\u017f" + `t_id":"r2"}`},
		{"single_kelvin", `{"` + "\u212a" + `ey":"k2"}`},
		{"single_upper", `{"REQUEST_ID":"r2"}`},
	} {
		t.Run("requireLower/"+tc.name, func(t *testing.T) {
			if err := checkStrictJSONObject([]byte(tc.raw), maxArgsBytes, true, true); err == nil {
				t.Errorf("checkStrictJSONObject(true, true) accepted non-canonical top-level key %s", tc.raw)
			}
			if err := checkStrictJSONObject([]byte(tc.raw), maxArgsBytes, false, true); err == nil {
				t.Errorf("checkStrictJSONObject(false, true) accepted non-canonical top-level key %s", tc.raw)
			}
		})
	}

	// Distinct non-colliding Unicode keys and case-sensitive top-level map keys remain valid.
	if err := checkStrictJSONObject([]byte(`{"alpha":"1","beta":"2","`+"\u03b1"+`":"3","`+"\u03b2"+`":"4"}`), maxArgsBytes, true, true); err != nil {
		t.Errorf("checkStrictJSONObject rejected distinct canonical Unicode keys: %v", err)
	}
	if err := checkStrictJSONObject([]byte(`{"req-s":{"key":"k1","status":"done"},"req-`+"\u017f"+`":{"key":"k2","status":"done"}}`), maxReceiptStoreBytes, false, false); err != nil {
		t.Errorf("checkStrictJSONObject(false, false) rejected distinct top-level map keys: %v", err)
	}

	// 5. Exhaustive verification over the entire Unicode simple-fold space:
	// every pair equivalent under unicode.SimpleFold / strings.EqualFold maps
	// to the same foldJSONKey, distinct orbits never collide, every non-ToLower
	// EqualFold pair is rejected as a duplicate, and every non-ASCII rune that
	// encoding/json folds onto an ASCII letter (e.g. U+017F ſ, U+212A K) is
	// rejected both as a duplicate and as a single key under requireLowerTopLevel.
	var (
		orbitsChecked     int
		nonToLowerPairs   int
		asciiFoldedTested int
	)
	canonicalByOrbit := map[rune]rune{}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.SimpleFold(r) == r {
			if got := foldRune(r); got != r {
				t.Fatalf("foldRune(U+%04X) = U+%04X, want identity on singleton orbit", r, got)
			}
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
					t.Fatalf("requireLowerTopLevel accepted non-ASCII ASCII-folding key %q (U+%04X)", keyB, r)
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

func TestDeclarativeUIContractsAndBounds(t *testing.T) {
	t.Run("safePRLink canonicalizes uppercase scheme and rejects oversized or malformed links", func(t *testing.T) {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
		item := samplePR()
		item.HTMLURL = "HTTPS://gitea.example.com/reading/notes/pulls/42"
		item.Title = "Fix bug \u202e spoofed\nsecond line"
		v := detailView(r, pageState{Owner: "reading", Repo: "notes", PRID: 42, Mode: "detail", DraftID: "d1"}, item, nil)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("detailView with uppercase HTTPS link failed CheckView: %v", err)
		}
		for _, comp := range v.Sections[0].Items {
			if strings.ContainsRune(comp.Text, '\u202e') || (comp.Action != nil && strings.ContainsRune(comp.Action.Confirm, '\u202e')) {
				t.Fatalf("BiDi override leaked into detailView component: %+v", comp)
			}
		}
		if got := safePRLink("https://gitea.example.com/" + strings.Repeat("a", wire.StringMost+50)); got != "" {
			t.Fatalf("safePRLink accepted oversized link of len %d", len(got))
		}
		if got := safePRLink("https://gitea.example.com:99999/pulls/42"); got != "" {
			t.Fatalf("safePRLink accepted invalid port: %q", got)
		}
		if got := safePRLink("https://gitea.example.com/pulls/42\u202e"); got != "" {
			t.Fatalf("safePRLink accepted BiDi char: %q", got)
		}
	})

	t.Run("page state rejects oversized state, invalid state JSON, and clears drafts on mode switches", func(t *testing.T) {
		f := newFakeGitea(t)
		a := f.app()
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

		hugeBody := strings.Repeat("审", 6000)
		hugeReq := &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1", Body: hugeBody}),
		}}
		if _, err := a.render(t.Context(), hugeReq); err == nil {
			t.Fatal("render accepted state exceeding wire.StateMost")
		}

		res, err := a.action(t.Context(), withAction(r, "back", pageState{
			Mode: "comment", Owner: "reading", Repo: "notes", PRID: 42, DraftID: "d1", Body: "secret draft",
		}))
		if err != nil || res.View == nil {
			t.Fatalf("back action failed: %v", err)
		}
		if strings.Contains(res.View.State, "secret draft") || strings.Contains(res.View.State, `"d":"d1"`) {
			t.Fatalf("back action leaked draft fields into list state: %s", res.View.State)
		}

		if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: `{"o":"reading","O":"evil","r":"notes","m":"list"}`,
		}}); err == nil {
			t.Fatal("render accepted case-folded duplicate keys in page state")
		}
	})

	t.Run("capComponents and clipText handle zero/negative bounds safely", func(t *testing.T) {
		if got := capComponents([]wire.Component{{Type: wire.ComponentText, Text: "a"}}, 0); len(got) != 0 {
			t.Fatalf("capComponents(..., 0) = %v, want empty", got)
		}
		if got := clipText("hello", 0); got != "" {
			t.Fatalf("clipText(..., 0) = %q, want empty", got)
		}
	})

	t.Run("more action guards against page overflow and wrong mode", func(t *testing.T) {
		f := newFakeGitea(t)
		a := f.app()
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
		if _, err := a.action(t.Context(), withAction(r, "more", pageState{
			Mode: "list", Owner: "reading", Repo: "notes", Page: math.MaxInt,
		})); err == nil {
			t.Fatal("more action allowed integer overflow on Page")
		}
		if _, err := a.action(t.Context(), withAction(r, "more", pageState{
			Mode: "detail", Owner: "reading", Repo: "notes", PRID: 42, Page: 1,
		})); err == nil {
			t.Fatal("more action allowed outside list mode")
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
