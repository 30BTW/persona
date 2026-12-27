package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestInitNilAndTypedNilHubSafety(t *testing.T) {
	a := newApp()
	if _, err := a.init(t.Context(), nil, nil); err == nil {
		t.Fatal("init(nil) succeeded, want error")
	}

	// Initializing with a nil *ext.Hub must not store a typed nil interface that panics on Invalidate.
	f := newFakeTodoist(t)
	a2 := newApp()
	if _, err := a2.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets: map[string]string{"api_token": testToken},
	}}, nil); err != nil {
		t.Fatalf("init with nil hub failed: %v", err)
	}
	a2.mu.Lock()
	a2.client = newClient(f.srv.URL, testToken)
	a2.mu.Unlock()

	if _, err := a2.doAction(t.Context(), "req-nil-hub", "todoist_create", []byte(`{"content":"Hello"}`)); err != nil {
		t.Fatalf("doAction after nil-hub init failed: %v", err)
	}

	// Re-initialization must clear stale lastOK/lastErr and fence stale client recordings.
	staleClient := a2.api()
	a2.recordFor(staleClient, errToken)
	if st := a2.status(); st["state"] != "not_signed_in" {
		t.Fatalf("status before re-init = %v, want not_signed_in", st)
	}
	if _, err := a2.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Secrets: map[string]string{"api_token": "fresh-token"},
	}}, nil); err != nil {
		t.Fatalf("re-init failed: %v", err)
	}
	if st := a2.status(); st["state"] != "ok" || st["error"] != nil || st["last_sync"] != nil {
		t.Fatalf("status after re-init = %v, want clean ok", st)
	}
	// Stale client recording must not overwrite new client status.
	a2.recordFor(staleClient, errRateLimited)
	if st := a2.status(); st["state"] != "ok" {
		t.Fatalf("stale client poisoned status: %v", st)
	}
}

func TestConcurrentInitAndHandlerAccess(t *testing.T) {
	f := newFakeTodoist(t)
	a := f.app()

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 6 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for j := range 10 {
				switch (worker + j) % 5 {
				case 0:
					next := newClient(f.srv.URL, testToken)
					a.mu.Lock()
					a.client = next
					a.timezone = "Asia/Shanghai"
					a.context, a.at = contextData{}, time.Time{}
					a.mu.Unlock()
				case 1:
					_ = a.status()
				case 2:
					_, _ = a.connector(t.Context(), "tools.call", json.RawMessage(`{"name":"todoist_projects","args":{}}`))
				case 3:
					_, _ = a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", TZ: "UTC"}})
				case 4:
					_, _ = a.connector(t.Context(), "status", json.RawMessage(`{}`))
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()
}

func TestStatusFencingAndOfflineReplay(t *testing.T) {
	f := newFakeTodoist(t)
	a := f.app()

	// 404, 400, and caller cancellation must not poison connector status.
	a.recordFor(a.api(), errNotFound)
	a.recordFor(a.api(), errBadRequest)
	a.recordFor(a.api(), context.Canceled)
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("request-only or canceled error poisoned status: %v", st)
	}

	// Execute one write so receipt is cached as done.
	args := []byte(`{"content":"Idempotent task"}`)
	if _, err := a.doAction(t.Context(), "replay-status-1", "todoist_create", args); err != nil {
		t.Fatalf("initial write failed: %v", err)
	}
	// Simulate subsequent auth failure on active client.
	a.recordFor(a.api(), errToken)
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("status = %v, want not_signed_in", st)
	}
	// Offline replay must succeed without fabricating healthy status or clearing errToken.
	if _, err := a.doAction(t.Context(), "replay-status-1", "todoist_create", args); err != nil {
		t.Fatalf("replay write failed: %v", err)
	}
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("offline replay cleared real auth failure: %v", st)
	}

	// Write failure with 401/429 must update connector status.
	unauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer unauthSrv.Close()
	a2 := &app{client: newClient(unauthSrv.URL, testToken), receipts: newWriteStore("")}
	if _, err := a2.doAction(t.Context(), "rate-limit-write", "todoist_create", args); !errors.Is(err, errRateLimited) {
		t.Fatalf("err = %v, want errRateLimited", err)
	}
	if st := a2.status(); st["state"] != "rate_limited" {
		t.Fatalf("status after rate-limited write = %v, want rate_limited", st)
	}
}

func TestWriteStoreSymlinkOversizedAndValidation(t *testing.T) {
	// 1. Symlink rejected on openWriteStore.
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "write-receipts.json")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("openWriteStore followed symlink")
	}

	// 2. Symlink rejected on write() too.
	s := newWriteStore(linkPath)
	s.entries["r1"] = writeReceipt{Key: receiptKeyDigest("k"), Status: "done"}
	if err := s.write(); err == nil {
		t.Fatal("write() overwrote symlink")
	}

	// 3. Directory at receipt path rejected.
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "write-receipts.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir2); err == nil {
		t.Fatal("openWriteStore accepted directory")
	}

	// 4. Oversized file (> 2 MiB) rejected.
	dir3 := t.TempDir()
	oversized := filepath.Join(dir3, "write-receipts.json")
	f, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxReceiptFile + 16); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if _, err := openWriteStore(dir3); err == nil {
		t.Fatal("openWriteStore accepted >2 MiB file")
	}

	// 5. Invalid receipt payloads rejected: >256 entries, blank ID, control ID, empty key, duplicate/case-shadowed nested key, trailing data.
	badPayloads := map[string]string{
		"blank-id":          `{"   ":{"key":"k","status":"done"}}`,
		"control-id":        "{\"a\\nb\":{\"key\":\"k\",\"status\":\"done\"}}",
		"empty-key":         `{"r1":{"key":"","status":"done"}}`,
		"dup-top-key":       `{"r1":{"key":"k","status":"done"},"r1":{"key":"k","status":"done"}}`,
		"case-shadow-inner": `{"r1":{"key":"k","status":"pending","STATUS":"done"}}`,
		"trailing-brace":    `{"r1":{"key":"k","status":"done"}}}`,
		"non-object":        `[]`,
	}
	for name, raw := range badPayloads {
		t.Run(name, func(t *testing.T) {
			d := t.TempDir()
			if err := os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(d); err == nil {
				t.Fatalf("openWriteStore accepted invalid payload %s", name)
			}
		})
	}

	// >256 entries rejected.
	dOver := t.TempDir()
	overMap := make(map[string]writeReceipt, maxReceipts+1)
	for i := range maxReceipts + 1 {
		overMap["r-"+string(rune('a'+i/26))+string(rune('a'+i%26))+"-"+strings.Repeat("x", i%3)] = writeReceipt{Key: "k", Status: "done"}
	}
	if len(overMap) <= maxReceipts {
		for len(overMap) <= maxReceipts {
			overMap["extra-"+strings.Repeat("z", len(overMap)-maxReceipts+1)] = writeReceipt{Key: "k", Status: "done"}
		}
	}
	rawOver, _ := json.Marshal(overMap)
	if err := os.WriteFile(filepath.Join(dOver, "write-receipts.json"), rawOver, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dOver); err == nil {
		t.Fatal("openWriteStore accepted >256 entries")
	}

	// 6. Mixed-case distinct request_ids stay distinct on reload, and legacy raw-JSON keys still match.
	dValid := t.TempDir()
	legacyKey := `{"action":"todoist_create","args":{"content":"Legacy"}}`
	validRaw, _ := json.Marshal(map[string]writeReceipt{
		"Req-A":  {Key: receiptKeyDigest("a"), Status: "done", Text: "upper"},
		"req-a":  {Key: receiptKeyDigest("b"), Status: "done", Text: "lower"},
		"legacy": {Key: legacyKey, Status: "done", Text: "from-legacy"},
	})
	if err := os.WriteFile(filepath.Join(dValid, "write-receipts.json"), validRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := openWriteStore(dValid)
	if err != nil {
		t.Fatalf("openWriteStore rejected valid mixed-case / legacy store: %v", err)
	}
	if got, err := reloaded.commit("Req-A", "a", func() (string, error) { t.Fatal("should replay"); return "", nil }); err != nil || got != "upper" {
		t.Fatalf("Req-A = (%q, %v)", got, err)
	}
	if got, err := reloaded.commit("req-a", "b", func() (string, error) { t.Fatal("should replay"); return "", nil }); err != nil || got != "lower" {
		t.Fatalf("req-a = (%q, %v)", got, err)
	}
	if got, err := reloaded.commit("legacy", legacyKey, func() (string, error) { t.Fatal("should replay"); return "", nil }); err != nil || got != "from-legacy" {
		t.Fatalf("legacy = (%q, %v)", got, err)
	}
}

func TestWriteStorePersistenceRollbackAndSizeBound(t *testing.T) {
	// 1. Second disk write failure rolls back memory to pending so memory matches disk.
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.commitContext(t.Context(), "rb-1", "key-1", func() (string, error) {
		if cerr := os.Chmod(dir, 0o500); cerr != nil {
			t.Fatal(cerr)
		}
		return "done-text", nil
	})
	_ = os.Chmod(dir, 0o700)
	if err == nil {
		t.Fatal("expected second write error")
	}
	if _, _, retryErr := s.commitContext(t.Context(), "rb-1", "key-1", func() (string, error) {
		t.Fatal("retry should not execute fn on pending receipt")
		return "", nil
	}); !errors.Is(retryErr, errUnknownOutcome) {
		t.Fatalf("retry after write-back failure = %v, want errUnknownOutcome", retryErr)
	}

	// 2. First disk write failure deletes memory entry and never invokes fn.
	dirRO := t.TempDir()
	sRO, err := openWriteStore(dirRO)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dirRO, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dirRO, 0o700)
	called := false
	if _, _, err := sRO.commitContext(t.Context(), "first-fail", "k", func() (string, error) {
		called = true
		return "ok", nil
	}); err == nil {
		t.Fatal("expected first write failure on read-only dir")
	}
	if called {
		t.Fatal("fn ran despite pending write failure")
	}
	if err := os.Chmod(dirRO, 0o700); err != nil {
		t.Fatal(err)
	}
	if text, executed, err := sRO.commitContext(t.Context(), "first-fail", "k", func() (string, error) {
		return "ok-now", nil
	}); err != nil || !executed || text != "ok-now" {
		t.Fatalf("retry after first-write rollback = (%q, %v, %v), want (ok-now, true, nil)", text, executed, err)
	}

	// 3. 256 max-description / huge-response commits remain strictly below 2 MiB and reload cleanly.
	dirBig := t.TempDir()
	sBig, err := openWriteStore(dirBig)
	if err != nil {
		t.Fatal(err)
	}
	hugeKey := strings.Repeat("描述description\"", 2000)
	hugeText := strings.Repeat("\"<escaped>中文", 1000)
	for i := range maxReceipts {
		id := strings.Repeat("r", 100) + "-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		if _, _, err := sBig.commitContext(t.Context(), id, hugeKey+id, func() (string, error) {
			return hugeText, nil
		}); err != nil {
			t.Fatalf("commit %d failed: %v", i, err)
		}
	}
	info, err := os.Stat(sBig.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > maxReceiptFile {
		t.Fatalf("persisted store size %d exceeds maxReceiptFile %d", info.Size(), maxReceiptFile)
	}
	if _, err := openWriteStore(dirBig); err != nil {
		t.Fatalf("reopening full 256-entry store failed: %v", err)
	}
}

func TestWriteStoreTwoPhaseSingleflightConcurrency(t *testing.T) {
	// 1. Distinct request_ids execute concurrently (barrier proves overlap without fixed delays).
	s := newWriteStore("")
	enteredA := make(chan struct{})
	enteredB := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _, _ = s.commitContext(t.Context(), "distinct-A", "key-A", func() (string, error) {
			close(enteredA)
			<-enteredB
			<-release
			return "res-A", nil
		})
	}()
	go func() {
		defer wg.Done()
		_, _, _ = s.commitContext(t.Context(), "distinct-B", "key-B", func() (string, error) {
			close(enteredB)
			<-enteredA
			<-release
			return "res-B", nil
		})
	}()
	<-enteredA
	<-enteredB
	close(release)
	wg.Wait()

	// 2. Concurrent duplicate request_id waits for leader and reuses first result; fn runs once.
	var calls atomic.Int32
	inFn := make(chan struct{})
	finishLeader := make(chan struct{})
	type outcome struct {
		text     string
		executed bool
		err      error
	}
	leaderRes := make(chan outcome, 1)
	go func() {
		text, exec, err := s.commitContext(t.Context(), "dup-1", "same-key", func() (string, error) {
			calls.Add(1)
			close(inFn)
			<-finishLeader
			return "first-result", nil
		})
		leaderRes <- outcome{text, exec, err}
	}()
	<-inFn

	// Mismatched key fails immediately while leader is in flight.
	if _, _, err := s.commitContext(t.Context(), "dup-1", "other-key", func() (string, error) {
		t.Fatal("mismatched duplicate must not call fn")
		return "", nil
	}); !errors.Is(err, errReceiptMismatch) {
		t.Fatalf("mismatched in-flight err = %v, want errReceiptMismatch", err)
	}

	// Waiter with canceled context unblocks immediately without affecting leader.
	waiterJoined := make(chan struct{}, 2)
	s.mu.Lock()
	s.onInflightWait = func(string) { waiterJoined <- struct{}{} }
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.onInflightWait = nil
		s.mu.Unlock()
	}()

	cancelCtx, cancel := context.WithCancel(t.Context())
	cancelDone := make(chan error, 1)
	go func() {
		_, _, err := s.commitContext(cancelCtx, "dup-1", "same-key", func() (string, error) {
			return "", errors.New("canceled waiter unexpectedly ran fn")
		})
		cancelDone <- err
	}()
	<-waiterJoined
	cancel()
	if err := <-cancelDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter err = %v, want context.Canceled", err)
	}

	// Normal duplicate waiter receives leader's exact result once leader completes.
	waiterRes := make(chan outcome, 1)
	go func() {
		text, exec, err := s.commitContext(t.Context(), "dup-1", "same-key", func() (string, error) {
			return "", errors.New("duplicate waiter unexpectedly ran fn")
		})
		waiterRes <- outcome{text, exec, err}
	}()
	<-waiterJoined
	close(finishLeader)

	lr := <-leaderRes
	wr := <-waiterRes
	if lr.err != nil || !lr.executed || lr.text != "first-result" {
		t.Fatalf("leader outcome = %+v", lr)
	}
	if wr.err != nil || wr.executed || wr.text != "first-result" {
		t.Fatalf("waiter outcome = %+v, want reused first-result with executed=false", wr)
	}
	if calls.Load() != 1 {
		t.Fatalf("fn called %d times, want 1", calls.Load())
	}

	// 3. Leader panic cleans up inflight and unblocks concurrent waiter without deadlock.
	panicEnter := make(chan struct{})
	allowPanic := make(chan struct{})
	leaderPanicked := make(chan any, 1)
	go func() {
		defer func() { leaderPanicked <- recover() }()
		_, _, _ = s.commitContext(t.Context(), "panic-1", "panic-key", func() (string, error) {
			close(panicEnter)
			<-allowPanic
			panic("boom")
		})
	}()
	<-panicEnter

	waiterErr := make(chan error, 1)
	go func() {
		_, _, err := s.commitContext(t.Context(), "panic-1", "panic-key", func() (string, error) {
			return "", nil
		})
		waiterErr <- err
	}()
	<-waiterJoined
	close(allowPanic)

	if r := <-leaderPanicked; r != "boom" {
		t.Fatalf("leader panic = %v, want boom", r)
	}
	if err := <-waiterErr; !errors.Is(err, errInflightAborted) {
		t.Fatalf("waiter after leader panic = %v, want errInflightAborted", err)
	}
	// Subsequent retry sees pending receipt -> unknown outcome (never repeats fn).
	if _, _, err := s.commitContext(t.Context(), "panic-1", "panic-key", func() (string, error) {
		t.Fatal("retry after panic must not re-run fn")
		return "", nil
	}); !errors.Is(err, errUnknownOutcome) {
		t.Fatalf("post-panic retry = %v, want errUnknownOutcome", err)
	}

	// 4. Already-canceled context on fresh request_id does not reserve a receipt slot.
	preCanceled, preCancel := context.WithCancel(t.Context())
	preCancel()
	if _, _, err := s.commitContext(preCanceled, "pre-canceled", "k", func() (string, error) {
		t.Fatal("pre-canceled ctx must not run fn")
		return "", nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled err = %v, want context.Canceled", err)
	}
	if text, exec, err := s.commitContext(t.Context(), "pre-canceled", "k", func() (string, error) {
		return "fresh-ok", nil
	}); err != nil || !exec || text != "fresh-ok" {
		t.Fatalf("fresh commit after pre-canceled = (%q, %v, %v)", text, exec, err)
	}
}

func TestDraftIDPrefixLengthBoundAndUIActions(t *testing.T) {
	f := newFakeTodoist(t)
	a := f.app()
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store

	// 117-byte CreateID would become 129 bytes with "ui-complete:" and must be rejected.
	tooLong := strings.Repeat("d", maxDraftIDLen+1)
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en",
		TZ:     "UTC",
		State:  ext.EncodeState(pageState{Mode: "detail", TaskID: "opaque-long-task-1", CreateID: tooLong}),
		Action: "complete",
	}}); err == nil {
		t.Fatal("accepted CreateID exceeding maxDraftIDLen")
	}

	// Max-length valid CreateID (116 bytes) -> 128-byte request_id persists and reloads cleanly.
	exactMax := strings.Repeat("d", maxDraftIDLen)
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en",
		TZ:     "UTC",
		State:  ext.EncodeState(pageState{Mode: "detail", TaskID: "opaque-long-task-1", CreateID: exactMax}),
		Action: "complete",
	}}); err != nil {
		t.Fatalf("exact maxDraftIDLen complete failed: %v", err)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("store failed to reload after exact maxDraftIDLen complete: %v", err)
	}
}

type stubRoundTripper func(*http.Request) (*http.Response, error)

func (f stubRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAPISecurityRedactionRedirectsSSRFAndCancellation(t *testing.T) {
	// 1. Token with whitespace/CRLF/control/BiDi fails closed before any network call.
	var hit atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	for _, bad := range []string{"tok\r\nX-Evil: 1", "tok with space", "tok\x00zero", "tok\u202ebidi"} {
		c := newClient(srv.URL, bad)
		if err := c.do(t.Context(), http.MethodGet, "/tasks", nil, nil, nil); !errors.Is(err, errBadToken) {
			t.Fatalf("token %q: err = %v, want errBadToken", bad, err)
		}
	}
	if hit.Load() != 0 {
		t.Fatalf("invalid tokens reached network %d times", hit.Load())
	}

	// 2. Token and proxy credentials (including token-only proxy usernames) are scrubbed from errors and status.
	secretTok := "super-secret-todoist-token-999"
	c := newClient(srv.URL, secretTok)
	c.http = ext.NewSafeHTTPClient(5*time.Second, ext.WithTransport(stubRoundTripper(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("proxyconnect tcp: http://proxy-user:proxy-pass-secret@proxy.example:8080 and http://token-only-user@proxy.example:8080 Bearer " + secretTok + " " + basicToken(secretTok))
	})))
	a := &app{client: c, receipts: newWriteStore("")}
	err := c.do(t.Context(), http.MethodGet, "/tasks", nil, nil, nil)
	if err == nil {
		t.Fatal("expected transport error")
	}
	for _, leak := range []string{secretTok, basicToken(secretTok), "proxy-pass-secret", "token-only-user", "proxy-user:proxy-pass-secret"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaked secret %q: %s", leak, err.Error())
		}
	}
	a.recordFor(c, err)
	statusErr, _ := a.status()["error"].(string)
	for _, leak := range []string{secretTok, "proxy-pass-secret", "token-only-user"} {
		if strings.Contains(statusErr, leak) {
			t.Fatalf("status leaked secret %q: %s", leak, statusErr)
		}
	}

	// 3. Redirects are refused and never leak Authorization to a second host.
	var leakHit atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakHit.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirSrv.Close()
	rc := newClient(redirSrv.URL, testToken)
	if err := rc.do(t.Context(), http.MethodGet, "/tasks", nil, nil, nil); !errors.Is(err, errRedirect) {
		t.Fatalf("redirect err = %v, want errRedirect", err)
	}
	if leakHit.Load() != 0 {
		t.Fatal("redirect target received request")
	}

	// 4. Oversized response (>4 MiB) rejected cleanly.
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(strings.Repeat("a", maxResponseBody+10)))
	}))
	defer bigSrv.Close()
	if err := newClient(bigSrv.URL, testToken).do(t.Context(), http.MethodGet, "/tasks", nil, nil, nil); err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Fatalf("oversized err = %v, want oversized error", err)
	}

	// 5. Invalid base URLs and path traversal IDs are rejected without hitting network.
	for _, badBase := range []string{"", "ftp://api.todoist.com", "https://user:pass@api.todoist.com", "https://api.todoist.com?x=1", "https://api.todoist.com#frag"} {
		if err := newClient(badBase, testToken).do(t.Context(), http.MethodGet, "/tasks", nil, nil, nil); !errors.Is(err, errForeignHost) {
			t.Fatalf("bad base %q: err = %v, want errForeignHost", badBase, err)
		}
	}
	for _, badID := range []string{"", ".", "..", "../other", "a/b", `a\b`, "a?x=1", "a#frag", "a\tb", "a\x1bb", "a\u202eb", " leading", "trailing "} {
		if err := validID(badID); err == nil {
			t.Fatalf("validID accepted %q", badID)
		}
		if _, err := newClient(srv.URL, testToken).task(t.Context(), badID); err == nil {
			t.Fatalf("client.task accepted %q", badID)
		}
	}
	// Opaque IDs containing % or + must be escaped once, not double-escaped.
	var gotRawPath string
	pathSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRawPath = r.URL.EscapedPath()
		_, _ = w.Write([]byte(`{"id":"id+1%2","content":"ok"}`))
	}))
	defer pathSrv.Close()
	if _, err := newClient(pathSrv.URL, testToken).task(t.Context(), "id+1%2"); err != nil {
		t.Fatalf("opaque ID task fetch failed: %v", err)
	}
	if gotRawPath != "/tasks/id+1%252" {
		t.Fatalf("escaped path = %q, want /tasks/id+1%%252 (no double escaping)", gotRawPath)
	}

	// 6. Cancellation propagates on both request setup/Do and response body reads.
	cCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := newClient(srv.URL, testToken).do(cCtx, http.MethodGet, "/tasks", nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Do err = %v, want context.Canceled", err)
	}
	bodyCtx, cancelBody := context.WithCancel(t.Context())
	bodyClient := newClient(srv.URL, testToken)
	bodyClient.http = ext.NewSafeHTTPClient(5*time.Second, ext.WithTransport(stubRoundTripper(func(*http.Request) (*http.Response, error) {
		cancelBody()
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(errReader{err: context.Canceled}),
		}, nil
	})))
	if err := bodyClient.do(bodyCtx, http.MethodGet, "/tasks", nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled body read err = %v, want context.Canceled", err)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestStrictJSONDecodingAndTodoistTasksProjectID(t *testing.T) {
	f := newFakeTodoist(t)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{TZ: "Asia/Shanghai"}}

	// Documented project_id parameter must decode and be sent to Todoist API.
	if _, err := a.callTool(t.Context(), r, "todoist_tasks", json.RawMessage(`{"view":"all","project_id":"project-work","pages":1,"limit":10}`)); err != nil {
		t.Fatalf("todoist_tasks with project_id failed: %v", err)
	}
	f.mu.Lock()
	sawProjectQuery := len(f.paths) > 0 && strings.Contains(f.paths[0], "project_id=project-work")
	f.mu.Unlock()
	if !sawProjectQuery {
		t.Fatalf("project_id was not forwarded in query: %v", f.paths)
	}

	// Traversal project_id and explicit pages:0 / limit:0 must fail.
	for _, raw := range []string{
		`{"view":"all","project_id":".."}`,
		`{"view":"all","pages":0}`,
		`{"view":"all","limit":0}`,
		`{"view":"search","query":"bad\u202e"}`,
	} {
		if _, err := a.callTool(t.Context(), r, "todoist_tasks", json.RawMessage(raw)); err == nil {
			t.Fatalf("todoist_tasks accepted invalid args %s", raw)
		}
	}

	// todoist_projects must reject unknown arguments and invalid JSON.
	if _, err := a.callTool(t.Context(), r, "todoist_projects", json.RawMessage(`{"unexpected":1}`)); err == nil {
		t.Fatal("todoist_projects accepted unknown argument")
	}

	// Strict single-object JSON decoding rejects trailing delimiters, duplicate/case-shadowed keys, non-objects, and deep nesting.
	var out createArgs
	for _, bad := range []string{
		`{"content":"ok"}}`,
		`{"content":"ok"}]`,
		`{"content":"ok"}{"content":"two"}`,
		`{"content":"safe","content":"evil"}`,
		`{"content":"safe","CONTENT":"evil"}`,
		`{"CONTENT":"evil"}`,
		`[]`,
		`"hello"`,
		`123`,
		strings.Repeat(`{"a":`, maxJSONNestDepth+2) + `1` + strings.Repeat(`}`, maxJSONNestDepth+2),
		`{"content":"` + strings.Repeat("a", maxToolArgBytes) + `"}`,
	} {
		if err := decode(json.RawMessage(bad), &out); err == nil {
			t.Fatalf("decode accepted malformed/unsafe JSON: %s", clipText(bad, 80))
		}
	}

	// Connector envelope rejects duplicate/case-shadowed keys and trailing garbage, while tolerating additive hub fields.
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"todoist","CONTRIBUTION":"other"}`)); err == nil {
		t.Fatal("connector accepted case-shadowed duplicate envelope key")
	}
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"todoist"}}`)); err == nil {
		t.Fatal("connector accepted trailing brace in envelope")
	}
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"todoist","track":"main","categories":["general"]}`)); err != nil {
		t.Fatalf("connector rejected forward-compatible additive hub fields: %v", err)
	}
}

func TestStrictJSONUnicodeSimpleFoldDuplicateAndShadowingKeys(t *testing.T) {
	// 1. Direct checkStrictJSONObject must reject Unicode simple-fold collisions
	// matching Go encoding/json (unicode.SimpleFold / strings.EqualFold):
	// U+017F (ſ -> s/S), U+212A (K -> k/K), U+00B5 (µ -> μ/Μ), U+03C2 (ς -> σ/Σ).
	foldedCollisions := []struct {
		name string
		raw  string
	}{
		{"long_s_task_id", `{"task_id":"1","ta` + "\u017f" + `k_id":"2"}`},
		{"long_s_escaped", `{"task_id":"1","ta\u017fk_id":"2"}`},
		{"kelvin_task_id", `{"task_id":"1","tas` + "\u212a" + `_id":"2"}`},
		{"kelvin_escaped", `{"task_id":"1","tas\u212a_id":"2"}`},
		{"long_s_and_upper", `{"TASK_ID":"1","ta` + "\u017f" + `k_id":"2"}`},
		{"kelvin_and_upper", `{"TASK_ID":"1","tas` + "\u212a" + `_id":"2"}`},
		{"long_s_section_id", `{"section_id":"safe","` + "\u017f" + `ection_id":"evil"}`},
		{"micro_vs_greek_mu", `{"` + "\u00b5" + `":"1","` + "\u03bc" + `":"2"}`},
		{"final_vs_small_sigma", `{"` + "\u03c3" + `":"1","` + "\u03c2" + `":"2"}`},
		{"nested_long_s", `{"outer":{"task_id":"1","ta` + "\u017f" + `k_id":"2"}}`},
		{"nested_kelvin", `{"outer":{"task_id":"1","tas` + "\u212a" + `_id":"2"}}`},
	}
	for _, tc := range foldedCollisions {
		t.Run("strict/"+tc.name, func(t *testing.T) {
			if err := checkStrictJSONObject([]byte(tc.raw), maxToolArgBytes, true, false); err == nil {
				t.Errorf("checkStrictJSONObject(caseInsensitive=true, requireLower=false) accepted folded duplicate %s", tc.raw)
			}
			if err := checkStrictJSONObject([]byte(tc.raw), maxToolArgBytes, true, true); err == nil {
				t.Errorf("checkStrictJSONObject(caseInsensitive=true, requireLower=true) accepted folded duplicate %s", tc.raw)
			}
		})
	}

	// Single non-canonical Unicode simple-fold keys at top level must also be
	// rejected when requireLowerTopLevel=true so encoding/json cannot silently
	// fold them onto lowercase ASCII struct tags.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"single_long_s", `{"content":"hi","` + "\u017f" + `ection_id":"sec-evil"}`},
		{"single_kelvin", `{"tas` + "\u212a" + `_id":"2"}`},
	} {
		t.Run("requireLower/"+tc.name, func(t *testing.T) {
			if err := checkStrictJSONObject([]byte(tc.raw), maxToolArgBytes, true, true); err == nil {
				t.Errorf("checkStrictJSONObject(requireLower=true) accepted non-canonical folded key %s", tc.raw)
			}
		})
	}

	// 2. End-to-end tool/action decode must reject Unicode simple-fold duplicates
	// and non-canonical folded field names instead of letting encoding/json
	// silently overwrite or decode into struct fields.
	var createOut createArgs
	for _, raw := range []string{
		`{"content":"ok","section_id":"safe","` + "\u017f" + `ection_id":"evil"}`,
		`{"content":"ok","` + "\u017f" + `ection_id":"evil"}`,
		`{"content":"ok","description":"safe","de` + "\u017f" + `cription":"evil"}`,
	} {
		if err := decode(json.RawMessage(raw), &createOut); err == nil {
			t.Errorf("decode accepted Unicode-folded payload %s -> %+v", raw, createOut)
		}
	}

	// 3. Connector envelope must reject Unicode simple-fold duplicate request_id.
	f := newFakeTodoist(t)
	a := f.app()
	envDup := `{"contribution":"todoist","request_id":"req-1","reque` + "\u017f" + `t_id":"req-2","name":"todoist_create","args":{"content":"x"}}`
	if _, err := a.connector(t.Context(), "actions.do", json.RawMessage(envDup)); err == nil {
		t.Errorf("connector accepted Unicode-folded duplicate request_id")
	}

	// 4. Persistent write store must reject Unicode simple-fold duplicate nested
	// struct fields (e.g. status + ſtatus, key + Key) while preserving distinct
	// case-sensitive top-level request_ids.
	for name, payload := range map[string]string{
		"long_s_status": `{"r1":{"key":"k","status":"pending","` + "\u017f" + `tatus":"done"}}`,
		"kelvin_key":    `{"r1":{"key":"k1","` + "\u212a" + `ey":"k2","status":"done"}}`,
	} {
		t.Run("store/"+name, func(t *testing.T) {
			d := t.TempDir()
			if err := os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(payload), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(d); err == nil {
				t.Errorf("openWriteStore accepted Unicode-folded nested field %s", name)
			}
		})
	}

	// 5. Page state nested createArgs must reject Unicode simple-fold duplicates.
	badState := `{"m":"review","d":{"content":"hi","section_id":"safe","` + "\u017f" + `ection_id":"evil"}}`
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{State: badState}}); err == nil {
		t.Errorf("render accepted Unicode-folded nested page state")
	}

	// 6. Distinct non-colliding keys and top-level map keys remain valid.
	if err := checkStrictJSONObject([]byte(`{"alpha":"1","beta":"2","`+"\u03b1"+`":"3","`+"\u03b2"+`":"4"}`), maxToolArgBytes, true, false); err != nil {
		t.Errorf("checkStrictJSONObject rejected distinct Unicode keys: %v", err)
	}
	if err := checkStrictJSONObject([]byte(`{"req-s":{"key":"k1","status":"done"},"req-`+"\u017f"+`":{"key":"k2","status":"done"}}`), maxReceiptFile, false, false); err != nil {
		t.Errorf("checkStrictJSONObject(caseInsensitive=false) rejected distinct top-level map keys: %v", err)
	}

	// 7. Exhaustive check over the entire Unicode simple-fold space: every pair
	// equivalent under unicode.SimpleFold / strings.EqualFold maps to the same
	// foldJSONKey, distinct orbits stay distinct, and every non-ASCII rune that
	// encoding/json folds onto an ASCII letter (e.g. U+017F ſ, U+212A K) is
	// rejected both as a duplicate and under requireLowerTopLevel=true.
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
				if err := checkStrictJSONObject(rawPair, maxToolArgBytes, true, false); err == nil {
					t.Fatalf("checkStrictJSONObject accepted non-ToLower EqualFold pair U+%04X / U+%04X", r, f)
				}
			}
			if f >= 'a' && f <= 'z' && r > unicode.MaxASCII {
				asciiFoldedTested++
				keyA := "x" + string(f)
				keyB := "x" + string(r)
				pair := []byte(`{` + string(mustJSONString(t, keyA)) + `:"1",` + string(mustJSONString(t, keyB)) + `:"2"}`)
				if err := checkStrictJSONObject(pair, maxToolArgBytes, true, false); err == nil {
					t.Fatalf("accepted ASCII+Unicode folded duplicate %q / %q", keyA, keyB)
				}
				single := []byte(`{` + string(mustJSONString(t, keyB)) + `:"1"}`)
				if err := checkStrictJSONObject(single, maxToolArgBytes, true, true); err == nil {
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

func TestApprovalSummaryAntiSpoofingAndCompleteAlignment(t *testing.T) {
	f := newFakeTodoist(t)
	a := f.app()

	// BiDi overrides and Unicode line/paragraph separators must be rejected in validText.
	for _, bad := range []string{
		"Safe\u202eEvil",
		"Safe\u2066Isolate\u2069",
		"Safe\u200fRLM",
		"Safe\u061cALM",
		"Line1\u2028Line2",
		"Para1\u2029Para2",
	} {
		if err := validText(bad, 500, false); err == nil {
			t.Fatalf("validText(single) accepted %q", bad)
		}
		if err := validText(bad, 500, true); err == nil {
			t.Fatalf("validText(multi) accepted %q", bad)
		}
	}

	// todoist_complete describe must always include task ID alongside content, AND doAction must accept exact same args.
	args := []byte(`{"id":"opaque-long-task-1","content":"Prepare weekly review"}`)
	desc, err := a.describe("todoist_complete", args)
	if err != nil {
		t.Fatalf("describe failed: %v", err)
	}
	summary := desc["summary"].(string)
	if !strings.Contains(summary, "opaque-long-task-1") || !strings.Contains(summary, "Prepare weekly review") {
		t.Fatalf("complete summary missing ID or content: %q", summary)
	}
	if _, err := a.doAction(t.Context(), "complete-aligned-1", "todoist_complete", args); err != nil {
		t.Fatalf("doAction rejected exact args approved by describe: %v", err)
	}

	// todoist_update summary omits unset fields, bounds huge descriptions, and rejects duplicate labels.
	uDesc, err := a.describe("todoist_update", []byte(`{"id":"opaque-long-task-1","content":"Short"}`))
	if err != nil {
		t.Fatalf("update describe failed: %v", err)
	}
	if strings.Contains(uDesc["summary"].(string), `"description":null`) {
		t.Fatalf("update summary flooded with unset null fields: %s", uDesc["summary"])
	}
	if _, err := a.describe("todoist_update", []byte(`{"id":"opaque-long-task-1","labels":["Work","work"]}`)); err == nil {
		t.Fatal("update accepted duplicate case-insensitive labels")
	}
}

func TestDeclarativeUIHardeningAndCheckViewBounds(t *testing.T) {
	f := newFakeTodoist(t)
	a := f.app()

	// Nil UIRequest fails cleanly without panic.
	if _, err := a.render(t.Context(), nil); err == nil {
		t.Fatal("render(nil) succeeded")
	}
	if _, err := a.action(t.Context(), nil); err == nil {
		t.Fatal("action(nil) succeeded")
	}

	// Crafted detail state with traversal or empty TaskID fails before any network call.
	before := len(f.paths)
	for _, badState := range []string{
		`{"m":"detail","t":".."}`,
		`{"m":"detail","t":"../projects"}`,
		`{"m":"detail","t":""}`,
		`{"m":"list","m":"detail"}`,
		`{"m":"list"}}`,
	} {
		if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{State: badState}}); err == nil {
			t.Fatalf("render accepted invalid state %s", badState)
		}
	}
	f.mu.Lock()
	after := len(f.paths)
	f.mu.Unlock()
	if after != before {
		t.Fatal("invalid render state reached API")
	}

	// Oversized IDs in taskRow and createView stay CheckView-valid.
	rowView := &wire.View{Sections: []wire.Section{{Items: []wire.Component{
		taskRow(task{ID: strings.Repeat("x", 2005), Content: "Safe\nFake\u202eTitle"}, contextData{}, time.UTC),
	}}}}
	if err := wire.CheckView(rowView); err != nil {
		t.Fatalf("taskRow with oversized ID failed CheckView: %v", err)
	}
	if rowView.Sections[0].Items[0].Action != nil {
		t.Fatal("taskRow attached detail action to invalid oversized ID")
	}
	if strings.ContainsAny(rowView.Sections[0].Items[0].Title, "\n\r\u202e") {
		t.Fatalf("taskRow title retained unsafe chars: %q", rowView.Sections[0].Items[0].Title)
	}

	a.mu.Lock()
	a.context = contextData{Projects: map[string]project{
		"bad":  {ID: strings.Repeat("p", 2005), Name: "Oversized"},
		"trav": {ID: "..", Name: "Traversal"},
		"ok":   {ID: "proj-1", Name: "Work\u202e\nLine2"},
	}}
	a.at = time.Now()
	a.mu.Unlock()
	cv, err := a.createView(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}}, pageState{Mode: "create", CreateID: "c1"})
	if err != nil {
		t.Fatalf("createView failed: %v", err)
	}
	if err := wire.CheckView(cv); err != nil {
		t.Fatalf("createView failed CheckView: %v", err)
	}

	// detailView omits external link for traversal/empty ID and sanitizes confirmation prompt.
	dv := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}}, pageState{Mode: "detail", TaskID: "opaque-long-task-1", CreateID: "c1"}, task{
		ID:      "..",
		Content: "Real\nFake confirm\u202e",
	}, contextData{}, time.UTC)
	if err := wire.CheckView(dv); err != nil {
		t.Fatalf("detailView failed CheckView: %v", err)
	}
	for _, item := range dv.Sections[0].Items {
		if item.Type == wire.ComponentLink {
			t.Fatalf("detailView emitted link for traversal task ID: %+v", item)
		}
		if item.Action != nil && strings.ContainsRune(item.Action.Confirm, '\u202e') {
			t.Fatalf("detailView confirm retained BiDi override: %q", item.Action.Confirm)
		}
	}

	// Leaving a near-16 KiB review draft via search/back/view/detail/create clears st.Create and stays under StateMost.
	bigReview := pageState{
		Mode:     "review",
		CreateID: "c1",
		Create: createArgs{
			Content:     "Task",
			Description: strings.Repeat("a", 16050),
			Priority:    4,
		},
	}
	encodedReview := ext.EncodeState(bigReview)
	if len(encodedReview) > wire.StateMost {
		t.Fatalf("test setup: encodedReview %d > StateMost %d", len(encodedReview), wire.StateMost)
	}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en",
		TZ:     "UTC",
		State:  encodedReview,
		Action: "search",
		Values: map[string]string{"q": strings.Repeat("q", 180)},
	}})
	if err != nil {
		t.Fatalf("search from review failed: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("search from review violated CheckView: %v", err)
	}
}
