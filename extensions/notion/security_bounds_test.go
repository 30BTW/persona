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
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestAppInitConcurrentRaceAndReset(t *testing.T) {
	f := newFakeNotion(t)
	a := f.app()

	// nil init must not panic.
	if _, err := a.init(t.Context(), nil, nil); err == nil {
		t.Fatal("init(nil) succeeded, want error")
	}

	// Re-init must clear stale error and last_sync state.
	a.record(nil)
	a.record(errToken)
	if a.status()["state"] != "not_signed_in" {
		t.Fatalf("pre-reinit status = %+v, want not_signed_in", a.status())
	}
	dir := t.TempDir()
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: "notion", DataDir: dir},
			Secrets:   map[string]string{"integration_secret": testSecret},
		},
	}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatalf("re-init: %v", err)
	}
	st := a.status()
	if st["state"] != "ok" {
		t.Fatalf("status after re-init = %+v, want state=ok", st)
	}
	if _, hasErr := st["error"]; hasErr {
		t.Fatalf("status after re-init retained stale error: %+v", st)
	}
	if _, hasSync := st["last_sync"]; hasSync {
		t.Fatalf("status after re-init retained stale last_sync: %+v", st)
	}

	// Concurrent init vs readers/writers must be race-free under -race.
	a.mu.Lock()
	a.base = f.srv.URL
	a.client = newClient(f.srv.URL, testSecret)
	a.mu.Unlock()

	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(4)
	go func() {
		defer wg.Done()
		<-start
		for i := range 20 {
			initReq := &ext.Init{
				InitializeParams: wire.InitializeParams{
					Extension: &wire.ExtensionInfo{ID: "notion", DataDir: dir},
					Secrets:   map[string]string{"integration_secret": fmt.Sprintf("%s-%d", testSecret, i)},
				},
			}
			_, _ = a.init(t.Context(), initReq, nil)
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for range 20 {
			_ = a.status()
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for range 20 {
			_, _ = a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := range 20 {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, _ = a.doAction(ctx, fmt.Sprintf("race-req-%d", i), "notion_append", json.RawMessage(`{"page_id":"page-1","kind":"paragraph","text":"hi"}`))
		}
	}()
	close(start)
	wg.Wait()
}

func TestWriteStoreFinalPersistFailureRollsBackToPending(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores chmod 0500")
	}
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	key := "sha256:rollback-test-key"
	_, err = store.commit("req-rollback", key, func() (string, error) {
		if chErr := os.Chmod(dir, 0o500); chErr != nil {
			t.Fatalf("chmod dir read-only: %v", chErr)
		}
		return "Appended paragraph to Notion page page-1", nil
	})
	if err == nil {
		t.Fatal("commit succeeded despite final persist failure")
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("restore dir mode: %v", err)
	}

	// Disk still has status=pending; same-process retry MUST fail with unknown outcome,
	// not silently succeed from a diverged in-memory done entry.
	var called int
	_, err = store.commit("req-rollback", key, func() (string, error) {
		called++
		return "should-not-run", nil
	})
	if err == nil {
		t.Fatal("same-process retry succeeded after final persist failure (memory diverged from disk)")
	}
	if called != 0 {
		t.Fatalf("fn executed %d times on retry of pending receipt, want 0", called)
	}

	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	if got := reloaded.entries["req-rollback"].Status; got != "pending" {
		t.Fatalf("reloaded status = %q, want pending", got)
	}
}

func TestWriteStoreConcurrentDistinctWritesAndPreflightAndReplayStatus(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-populate a completed receipt for offline replay check.
	if _, err := store.commit("req-done", "key-done", func() (string, error) {
		return "done-text", nil
	}); err != nil {
		t.Fatal(err)
	}

	// Distinct concurrent writes and offline replays must not block on an in-flight fn().
	entered := make(chan struct{})
	release := make(chan struct{})
	req1Done := make(chan error, 1)
	go func() {
		_, err := store.commit("req-slow", "key-slow", func() (string, error) {
			close(entered)
			<-release
			return "slow-text", nil
		})
		req1Done <- err
	}()
	<-entered

	otherDone := make(chan error, 1)
	go func() {
		txt, err := store.commit("req-done", "key-done", func() (string, error) {
			return "unexpected", nil
		})
		if err != nil {
			otherDone <- err
			return
		}
		if txt != "done-text" {
			otherDone <- fmt.Errorf("replay text = %q, want done-text", txt)
			return
		}
		_, err = store.commit("req-fast", "key-fast", func() (string, error) {
			return "fast-text", nil
		})
		otherDone <- err
	}()

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case err := <-otherDone:
		close(release)
		if err != nil {
			t.Fatalf("concurrent distinct write / replay failed: %v", err)
		}
	case <-timer.C:
		close(release)
		t.Fatal("distinct write / replay blocked on unrelated in-flight write")
	}
	if err := <-req1Done; err != nil {
		t.Fatalf("req-slow failed: %v", err)
	}

	// Preflight: already-cancelled ctx or unconfigured token must NOT write a pending receipt.
	unconfDir := t.TempDir()
	unconfStore, err := openWriteStore(unconfDir)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(apiBase, ""), receipts: unconfStore}
	args := json.RawMessage(`{"page_id":"page-1","kind":"paragraph","text":"hello"}`)
	if _, err := a.doAction(t.Context(), "preflight-1", "notion_append", args); err == nil {
		t.Fatal("doAction succeeded without token")
	}
	if _, exists := unconfStore.entries["preflight-1"]; exists {
		t.Fatal("unconfigured doAction polluted write store with pending receipt")
	}

	f := newFakeNotion(t)
	a2 := f.app()
	cancelDir := t.TempDir()
	a2.receipts, err = openWriteStore(cancelDir)
	if err != nil {
		t.Fatal(err)
	}
	cancelledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a2.doAction(cancelledCtx, "preflight-cancel", "notion_append", args); err == nil {
		t.Fatal("doAction succeeded with cancelled context")
	}
	if _, exists := a2.receipts.entries["preflight-cancel"]; exists {
		t.Fatal("cancelled doAction polluted write store with pending receipt")
	}
	// Retrying the same request_id with a live context must now succeed.
	if _, err := a2.doAction(t.Context(), "preflight-cancel", "notion_append", args); err != nil {
		t.Fatalf("retry after cancelled preflight failed: %v", err)
	}

	// Offline replay of a completed receipt must NOT clear an existing auth error in status().
	a2.record(errToken)
	if a2.status()["state"] != "not_signed_in" {
		t.Fatalf("status = %+v, want not_signed_in", a2.status())
	}
	if _, err := a2.doAction(t.Context(), "preflight-cancel", "notion_append", args); err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	if got := a2.status()["state"]; got != "not_signed_in" {
		t.Fatalf("offline replay overwrote status state to %v, want not_signed_in", got)
	}

	// Failed write action (401/429) must update connector status.
	statusCode := http.StatusUnauthorized
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(statusCode)
	}))
	defer errSrv.Close()
	aErr := &app{client: newClient(errSrv.URL, testSecret), receipts: newWriteStore("")}
	if _, err := aErr.doAction(t.Context(), "fail-401", "notion_append", args); err == nil {
		t.Fatal("401 write succeeded")
	}
	if got := aErr.status()["state"]; got != "not_signed_in" {
		t.Fatalf("status after 401 write = %v, want not_signed_in", got)
	}
	statusCode = http.StatusTooManyRequests
	if _, err := aErr.doAction(t.Context(), "fail-429", "notion_append", args); err == nil {
		t.Fatal("429 write succeeded")
	}
	if got := aErr.status()["state"]; got != "rate_limited" {
		t.Fatalf("status after 429 write = %v, want rate_limited", got)
	}
}

func TestWriteStoreDraftIDOverflowOversizedAndSymlinkHardening(t *testing.T) {
	// (a) UI confirm-create with 120-byte DraftID must not persist a >128-byte receipt key that bricks reload.
	f := newFakeNotion(t)
	a := f.app()
	dir := t.TempDir()
	var err error
	a.receipts, err = openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	longDraft := strings.Repeat("d", 120)
	r := &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		State:     ext.EncodeState(pageState{Mode: "review", DraftID: longDraft, ParentID: "page-1", Title: "Title"}),
		Action:    "confirm-create",
	}}
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("confirm-create accepted 120-byte DraftID whose prefixed request_id exceeds 128 bytes")
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("openWriteStore bricked after long DraftID attempt: %v", err)
	}

	// (b) Huge remote page title in notion_create must not write an unreloadable >2 MiB receipt file.
	hugeTitle := strings.Repeat("T", (2<<20)+1024)
	hugeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "page",
			"id":     "new-huge",
			"url":    "https://www.notion.so/new-huge",
			"properties": map[string]any{
				"title": map[string]any{"title": []map[string]string{{"plain_text": hugeTitle}}},
			},
		})
	}))
	defer hugeSrv.Close()
	hugeDir := t.TempDir()
	aHuge := &app{client: newClient(hugeSrv.URL, testSecret)}
	aHuge.receipts, err = openWriteStore(hugeDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := aHuge.doAction(t.Context(), "huge-1", "notion_create", json.RawMessage(`{"parent_id":"page-1","title":"Short"}`)); err != nil {
		t.Fatalf("notion_create with huge remote title failed: %v", err)
	}
	if _, err := openWriteStore(hugeDir); err != nil {
		t.Fatalf("openWriteStore failed after huge remote title: %v", err)
	}

	// (c) Symlink at write-receipts.json must be rejected on both read and write.
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	symDir := t.TempDir()
	symPath := filepath.Join(symDir, "write-receipts.json")
	if err := os.Symlink(outside, symPath); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(symDir); err == nil {
		t.Fatal("openWriteStore followed symlink write-receipts.json")
	}
	symStore := newWriteStore(symPath)
	symStore.entries["req-1"] = writeReceipt{Key: "sha256:abc", Status: "done"}
	if err := symStore.write(); err == nil {
		t.Fatal("writeStore.write overwrote symlink write-receipts.json")
	}
	symParent := t.TempDir()
	symDataDir := filepath.Join(symParent, "linked-data")
	if err := os.Symlink(t.TempDir(), symDataDir); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(symDataDir); err == nil {
		t.Fatal("openWriteStore accepted symlinked data directory")
	}

	// (d) Reload validation: >256 entries, empty key, blank id, duplicate JSON keys must all fail closed.
	for name, payload := range map[string]string{
		"empty-key":     `{"req-1":{"key":"","status":"done"}}`,
		"blank-id":      `{"   ":{"key":"k","status":"done"}}`,
		"control-id":    "{\"req\\n1\":{\"key\":\"k\",\"status\":\"done\"}}",
		"duplicate-key": `{"req-1":{"key":"k","status":"pending"},"req-1":{"key":"k","status":"done"}}`,
	} {
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, "write-receipts.json"), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(d); err == nil {
			t.Fatalf("openWriteStore accepted malformed receipt store (%s)", name)
		}
	}
	tooManyDir := t.TempDir()
	many := make(map[string]writeReceipt, 257)
	for i := range 257 {
		many[fmt.Sprintf("req-%d", i)] = writeReceipt{Key: "k", Status: "done"}
	}
	manyBytes, _ := json.Marshal(many)
	if err := os.WriteFile(filepath.Join(tooManyDir, "write-receipts.json"), manyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(tooManyDir); err == nil {
		t.Fatal("openWriteStore accepted 257 entries (> 256 limit)")
	}
}

func TestNotionIDPathTraversalAndReadBlocksCycleAndBudget(t *testing.T) {
	var hitPaths sync.Map
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitPaths.Store(r.URL.Path, true)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"results":[],"has_more":false,"next_cursor":null}`)
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testSecret), receipts: newWriteStore("")}

	for _, badID := range []string{"..", ".", `a\b`, "a?x=1", "a#frag", "a%2fb", "page\x01", "page\u202e", "page id"} {
		if err := validNotionID(badID); err == nil {
			t.Errorf("validNotionID(%q) = nil, want error", badID)
		}
		if _, err := a.callTool(t.Context(), "notion_read", json.RawMessage(fmt.Sprintf(`{"id":%q}`, badID))); err == nil {
			t.Errorf("notion_read accepted bad id %q", badID)
		}
		if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     ext.EncodeState(pageState{Mode: "detail", PageID: badID}),
		}}); err == nil {
			t.Errorf("detail render accepted bad PageID %q", badID)
		}
	}
	hitPaths.Range(func(k, _ any) bool {
		t.Errorf("invalid Notion ID reached HTTP server at path %v", k)
		return true
	})

	// Remote child block returning id=".." must not cause traversal request to /children.
	var traversalHit atomic.Bool
	childBadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/blocks/root-1/children" {
			fmt.Fprint(w, `{"results":[{"id":"..","type":"toggle","has_children":true,"toggle":{"rich_text":[{"plain_text":"x"}]}}],"has_more":false}`)
			return
		}
		traversalHit.Store(true)
		fmt.Fprint(w, `{"results":[],"has_more":false}`)
	}))
	defer childBadSrv.Close()
	aChildBad := &app{client: newClient(childBadSrv.URL, testSecret), receipts: newWriteStore("")}
	if _, err := aChildBad.readBlocks(t.Context(), "root-1", 0); err == nil {
		t.Fatal("readBlocks accepted invalid child block id '..'")
	}
	if traversalHit.Load() {
		t.Fatal("readBlocks sent HTTP request for traversal child block id '..'")
	}

	// Ancestor cycle (root -> child-1 -> root) must fail closed instead of repeating.
	cycleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/blocks/root-1/children":
			fmt.Fprint(w, `{"results":[{"id":"child-1","type":"toggle","has_children":true,"toggle":{"rich_text":[{"plain_text":"c1"}]}}],"has_more":false}`)
		case "/blocks/child-1/children":
			fmt.Fprint(w, `{"results":[{"id":"root-1","type":"toggle","has_children":true,"toggle":{"rich_text":[{"plain_text":"back"}]}}],"has_more":false}`)
		}
	}))
	defer cycleSrv.Close()
	aCycle := &app{client: newClient(cycleSrv.URL, testSecret), receipts: newWriteStore("")}
	if _, err := aCycle.readBlocks(t.Context(), "root-1", 0); err == nil {
		t.Fatal("readBlocks allowed ancestor cycle root-1 -> child-1 -> root-1")
	}

	// Recursive fan-out must stay bounded by a global request budget instead of making hundreds of calls.
	var fanCalls atomic.Int64
	fanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := fanCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		var items []string
		for i := range 30 {
			items = append(items, fmt.Sprintf(`{"id":"b-%d-%d","type":"toggle","has_children":true,"toggle":{"rich_text":[{"plain_text":"item"}]}}`, n, i))
		}
		fmt.Fprintf(w, `{"results":[%s],"has_more":false}`, strings.Join(items, ","))
	}))
	defer fanSrv.Close()
	aFan := &app{client: newClient(fanSrv.URL, testSecret), receipts: newWriteStore("")}
	lines, err := aFan.readBlocks(t.Context(), "fan-root", 0)
	if err != nil {
		t.Fatalf("bounded fan-out readBlocks failed: %v", err)
	}
	if got := fanCalls.Load(); got > 64 {
		t.Fatalf("readBlocks made %d HTTP calls on fan-out, want <= 64", got)
	}
	if len(lines) == 0 || lines[len(lines)-1] != moreBlocks {
		t.Fatalf("truncated fan-out missing moreBlocks marker; got %d lines", len(lines))
	}
}

type secretLeakingTransport struct {
	err error
}

func (s secretLeakingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, s.err
}

func TestTokenValidationErrorSanitizationContextCancelAndReadBlocksStatus(t *testing.T) {
	// (a) Control characters / spaces in token must be rejected up front and reported as not_signed_in.
	var hit atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	for _, badTok := range []string{"ntn_abc\r\nX-Inject: 1", "ntn_abc\x00def", "ntn_abc def"} {
		a := &app{client: newClient(srv.URL, badTok), receipts: newWriteStore("")}
		if st := a.status(); st["state"] != "not_signed_in" {
			t.Errorf("status for malformed token %q = %+v, want not_signed_in", badTok, st)
		}
		if _, err := a.callTool(t.Context(), "notion_search", json.RawMessage(`{}`)); !errors.Is(err, errToken) {
			t.Errorf("callTool with malformed token %q err = %v, want errToken", badTok, err)
		}
	}
	if hit.Load() {
		t.Fatal("malformed token sent an HTTP request")
	}

	// (b) Secret / Bearer / proxy credential strings in transport errors must be redacted.
	secretTok := "ntn_super_secret_token_value_999"
	c := newClient("https://api.notion.com/v1", secretTok)
	c.http.Transport = secretLeakingTransport{
		err: fmt.Errorf("proxy https://alice:topsecret@proxy.example:8080 rejected Authorization: Bearer %s", secretTok),
	}
	aLeak := &app{client: c, receipts: newWriteStore("")}
	_, err := aLeak.callTool(t.Context(), "notion_search", json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected transport error")
	}
	for _, leaked := range []string{secretTok, "topsecret", "alice:topsecret"} {
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("returned error leaked %q: %s", leaked, err.Error())
		}
		if stErr, _ := aLeak.status()["error"].(string); strings.Contains(stErr, leaked) {
			t.Errorf("status error leaked %q: %s", leaked, stErr)
		}
	}

	// (c) Caller context.Canceled must preserve errors.Is(err, context.Canceled) and not poison status.
	cancelStarted := make(chan struct{})
	cancelRelease := make(chan struct{})
	cancelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(cancelStarted)
		select {
		case <-r.Context().Done():
		case <-cancelRelease:
		}
	}))
	defer cancelSrv.Close()
	defer close(cancelRelease)
	aCancel := &app{client: newClient(cancelSrv.URL, testSecret), receipts: newWriteStore("")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := aCancel.callTool(ctx, "notion_search", json.RawMessage(`{}`))
		done <- err
	}()
	<-cancelStarted
	cancel()
	err = <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled callTool err = %v, want errors.Is(context.Canceled)", err)
	}
	if got := aCancel.status()["state"]; got != "ok" {
		t.Fatalf("caller cancellation poisoned status to %v, want ok", got)
	}

	// (d) 302 redirect must NOT be followed and must never leak Authorization to redirect target.
	var targetHit atomic.Bool
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHit.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirSrv.Close()
	aRedir := &app{client: newClient(redirSrv.URL, testSecret), receipts: newWriteStore("")}
	if _, err := aRedir.callTool(t.Context(), "notion_search", json.RawMessage(`{}`)); err == nil {
		t.Fatal("302 redirect succeeded, want error")
	}
	if targetHit.Load() {
		t.Fatal("client followed HTTP redirect and leaked Authorization header")
	}

	// (e) readBlocks 401 failure and createView 429 failure must update connector status.
	rbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/pages/page-1":
			fmt.Fprint(w, `{"object":"page","id":"page-1","url":"https://www.notion.so/p","properties":{"title":{"title":[{"plain_text":"P"}]}}}`)
		case "/blocks/page-1/children":
			w.WriteHeader(http.StatusUnauthorized)
		case "/search":
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer rbSrv.Close()
	aRB := &app{client: newClient(rbSrv.URL, testSecret), receipts: newWriteStore("")}
	if _, err := aRB.callTool(t.Context(), "notion_read", json.RawMessage(`{"id":"page-1"}`)); !errors.Is(err, errToken) {
		t.Fatalf("notion_read with 401 children err = %v, want errToken", err)
	}
	if got := aRB.status()["state"]; got != "not_signed_in" {
		t.Fatalf("status after readBlocks 401 = %v, want not_signed_in", got)
	}
	if _, err := aRB.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "create", DraftID: "d1"}),
	}}); !errors.Is(err, errRateLimited) {
		t.Fatalf("createView with 429 err = %v, want errRateLimited", err)
	}
	if got := aRB.status()["state"]; got != "rate_limited" {
		t.Fatalf("status after createView 429 = %v, want rate_limited", got)
	}
}

func TestStrictJSONDecodingAndApprovalInputValidation(t *testing.T) {
	f := newFakeNotion(t)
	a := f.app()

	// Trailing delimiters (} and ]), duplicate keys, case-folded duplicate keys, and oversized payloads must fail.
	badReadPayloads := []string{
		`{"id":"page-1"}}`,
		`{"id":"page-1"}]`,
		`{"id":"page-1"}{"id":"page-2"}`,
		`{"id":"page-1","id":"page-2"}`,
		`{"id":"page-1","ID":"page-2"}`,
		`{"id":"` + strings.Repeat("a", 130<<10) + `"}`,
	}
	for _, raw := range badReadPayloads {
		if _, err := a.callTool(t.Context(), "notion_read", json.RawMessage(raw)); err == nil {
			t.Errorf("notion_read accepted malformed JSON payload (len=%d): %.60s", len(raw), raw)
		}
	}

	// Duplicate/case-folded keys on write actions must fail describeAction and doAction.
	for _, raw := range []string{
		`{"page_id":"page-1","page_id":"page-2","kind":"paragraph","text":"hi"}`,
		`{"page_id":"page-1","PAGE_ID":"page-2","kind":"paragraph","text":"hi"}`,
		`{"page_id":"page-1","kind":"paragraph","text":"hi"}}`,
	} {
		if _, err := describeAction("notion_append", json.RawMessage(raw)); err == nil {
			t.Errorf("describeAction accepted malformed payload: %s", raw)
		}
		if _, err := a.doAction(t.Context(), "dup-req", "notion_append", json.RawMessage(raw)); err == nil {
			t.Errorf("doAction accepted malformed payload: %s", raw)
		}
	}

	// Connector envelope: reject duplicate keys and oversized payloads, while keeping unknown hub fields forward-compatible.
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"notion","contribution":"notion"}`)); err == nil {
		t.Fatal("connector accepted duplicate envelope keys")
	}
	if _, err := a.connector(t.Context(), "status", json.RawMessage(`{"contribution":"notion"}}`)); err == nil {
		t.Fatal("connector accepted trailing delimiter")
	}
	if _, err := a.connector(t.Context(), "tools.call", json.RawMessage(`{"contribution":"notion","name":"notion_search","args":{},"track":"main","conversation_id":"conv-1"}`)); err != nil {
		t.Fatalf("connector rejected forward-compatible hub fields: %v", err)
	}

	// Approval card input validation: DEL, C1 controls, BiDi overrides, invalid UTF-8, and multiline title must fail.
	for _, badText := range []string{"bad\x7ftext", "bad\u0085text", "bad\u202etext", "bad\xffutf8"} {
		if err := validNote(badText, 2000); err == nil {
			t.Errorf("validNote accepted unsafe text %q", badText)
		}
	}
	for _, badTitle := range []string{"Line1\nParent ID: trusted", "Line1\rLine2", "Line1\u2028Line2", "Title\u202e"} {
		raw, _ := json.Marshal(map[string]string{"parent_id": "page-1", "title": badTitle})
		if _, err := describeAction("notion_create", raw); err == nil {
			t.Errorf("describeAction accepted unsafe title %q", badTitle)
		}
		if _, err := a.doAction(t.Context(), "bad-title-"+badTitle, "notion_create", raw); err == nil {
			t.Errorf("doAction accepted unsafe title %q", badTitle)
		}
	}

	// notion_search output must be bounded to <= 90000 runes.
	bigSearchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		results := make([]map[string]any, 50)
		title := strings.Repeat("X", 3000)
		for i := range results {
			results[i] = map[string]any{
				"object":           "page",
				"id":               fmt.Sprintf("p-%d", i),
				"url":              "https://www.notion.so/p",
				"last_edited_time": "2026-11-09T10:00:00Z",
				"properties":       map[string]any{"title": map[string]any{"title": []map[string]string{{"plain_text": title}}}},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results, "has_more": false})
	}))
	defer bigSearchSrv.Close()
	aBig := &app{client: newClient(bigSearchSrv.URL, testSecret), receipts: newWriteStore("")}
	out, err := aBig.callTool(t.Context(), "notion_search", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("notion_search huge results: %v", err)
	}
	if len([]rune(out)) > 90000 {
		t.Fatalf("notion_search returned %d runes, want <= 90000", len([]rune(out)))
	}
}

func TestUIStateBoundsListCapsAndSafeNotionLink(t *testing.T) {
	f := newFakeNotion(t)
	a := f.app()

	// (a) Oversized Mode/Kind or duplicate keys in page state must be rejected by readState.
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: strings.Repeat("x", 20000)})}}); err == nil {
		t.Fatal("readState accepted 20000-byte Mode exceeding wire.StateMost")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"list","m":"detail"}`}}); err == nil {
		t.Fatal("readState accepted duplicate keys in page state")
	}

	// Stale large draft fields must be dropped when switching to search/list so next_cursor never overflows StateMost.
	largeDraft := pageState{
		Mode:     "review",
		DraftID:  "d1",
		ParentID: "page-1",
		Title:    strings.Repeat("<", 500),
		Content:  strings.Repeat("<", 2000),
	}
	if len(ext.EncodeState(largeDraft)) > wire.StateMost {
		t.Fatalf("test setup error: largeDraft encoded size %d > %d", len(ext.EncodeState(largeDraft)), wire.StateMost)
	}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		State:     ext.EncodeState(largeDraft),
		Action:    "search",
		Values:    map[string]string{"q": strings.Repeat("<", 200)},
	}})
	if err != nil {
		t.Fatalf("search from large review state failed: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("CheckView failed after switching from review to search: %v", err)
	}

	// (b) List view with >300 results, invalid/oversized IDs, and oversized next_cursor must pass wire.CheckView.
	manySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		results := make([]map[string]any, 0, 320)
		results = append(results, map[string]any{
			"object": "page", "id": strings.Repeat("z", 2500), "url": "https://www.notion.so/bad",
			"properties": map[string]any{"title": map[string]any{"title": []map[string]string{{"plain_text": "TooLongID"}}}},
		})
		results = append(results, map[string]any{
			"object": "page", "id": "../escape", "url": "https://www.notion.so/bad2",
			"properties": map[string]any{"title": map[string]any{"title": []map[string]string{{"plain_text": "TraversalID"}}}},
		})
		for i := range 310 {
			results = append(results, map[string]any{
				"object": "page", "id": fmt.Sprintf("page-%d", i), "url": "https://www.notion.so/p",
				"last_edited_time": "2026-11-09T10:00:00Z",
				"properties":       map[string]any{"title": map[string]any{"title": []map[string]string{{"plain_text": fmt.Sprintf("Page %d", i)}}}},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results":     results,
			"has_more":    true,
			"next_cursor": strings.Repeat("c", 20000),
		})
	}))
	defer manySrv.Close()
	aMany := &app{client: newClient(manySrv.URL, testSecret), receipts: newWriteStore("")}
	vList, err := aMany.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatalf("render list with >300 results: %v", err)
	}
	if err := wire.CheckView(vList); err != nil {
		t.Fatalf("CheckView(list >300 results & oversized cursor/IDs): %v", err)
	}
	vCreate, err := aMany.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "create", DraftID: "d1"}),
	}})
	if err != nil {
		t.Fatalf("render createView with bad IDs: %v", err)
	}
	if err := wire.CheckView(vCreate); err != nil {
		t.Fatalf("CheckView(createView with bad IDs): %v", err)
	}

	// (c) detailView: uppercase HTTPS URL must pass CheckView, and non-Notion phishing URL must be dropped.
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	upperPage := notionPage{
		ID:         "page-1",
		URL:        "HTTPS://www.notion.so/page-1",
		Properties: map[string]json.RawMessage{"title": json.RawMessage(`{"title":[{"plain_text":"Upper"}]}`)},
	}
	vUpper := detailView(req, pageState{Mode: "detail", PageID: "page-1"}, upperPage, []string{"Hello"})
	if err := wire.CheckView(vUpper); err != nil {
		t.Fatalf("CheckView(detailView uppercase HTTPS URL): %v", err)
	}

	phishPage := notionPage{
		ID:         "page-1",
		URL:        "https://evil.example.com/phish",
		Properties: map[string]json.RawMessage{"title": json.RawMessage(`{"title":[{"plain_text":"Phish"}]}`)},
	}
	vPhish := detailView(req, pageState{Mode: "detail", PageID: "page-1"}, phishPage, []string{"Hello"})
	if err := wire.CheckView(vPhish); err != nil {
		t.Fatalf("CheckView(detailView phish URL): %v", err)
	}
	for _, item := range vPhish.Sections[0].Items {
		if item.Type == wire.ComponentLink {
			t.Fatalf("detailView rendered untrusted non-Notion link: %+v", item)
		}
	}
}

type countingHub struct {
	count atomic.Int32
}

func (h *countingHub) Invalidate(string) error {
	h.count.Add(1)
	return nil
}

func TestWriteStoreInFlightCoalescingAndPanicSafety(t *testing.T) {
	// (a) End-to-end overlapping actions.do with same request_id shares first result,
	// while distinct request_id runs concurrently, mismatch fails immediately, and
	// waiter ctx cancellation does not block or fail the primary request.
	primaryEntered := make(chan struct{})
	primaryRelease := make(chan struct{})
	var primaryHits atomic.Int32
	var otherHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/blocks/page-1/children":
			if primaryHits.Add(1) == 1 {
				close(primaryEntered)
				<-primaryRelease
			}
			fmt.Fprint(w, `{}`)
		case "/blocks/page-2/children":
			otherHits.Add(1)
			fmt.Fprint(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	waitStarted := make(chan struct{}, 8)
	store.onWait = func() {
		waitStarted <- struct{}{}
	}
	hub := &countingHub{}
	a := &app{base: srv.URL, client: newClient(srv.URL, testSecret), hub: hub, receipts: store}

	args1 := json.RawMessage(`{"page_id":"page-1","kind":"paragraph","text":"Shared note"}`)
	argsDiff := json.RawMessage(`{"page_id":"page-1","kind":"paragraph","text":"Different note"}`)
	argsOther := json.RawMessage(`{"page_id":"page-2","kind":"paragraph","text":"Concurrent distinct"}`)

	type actionOutcome struct {
		res actionResult
		err error
	}
	primaryDone := make(chan actionOutcome, 1)
	go func() {
		res, err := a.doAction(t.Context(), "overlap-1", "notion_append", args1)
		primaryDone <- actionOutcome{res: res, err: err}
	}()
	<-primaryEntered

	// 1. Overlapping matching waiter blocks on primary and will share its first result.
	waiter1Done := make(chan actionOutcome, 1)
	go func() {
		res, err := a.doAction(t.Context(), "overlap-1", "notion_append", args1)
		waiter1Done <- actionOutcome{res: res, err: err}
	}()
	<-waitStarted

	// 2. Overlapping matching waiter whose ctx cancels returns context.Canceled immediately
	// without blocking or failing the primary request.
	cancelCtx, cancelWaiter := context.WithCancel(t.Context())
	waiter2Done := make(chan actionOutcome, 1)
	go func() {
		res, err := a.doAction(cancelCtx, "overlap-1", "notion_append", args1)
		waiter2Done <- actionOutcome{res: res, err: err}
	}()
	<-waitStarted
	cancelWaiter()

	cancelTimer := time.NewTimer(2 * time.Second)
	defer cancelTimer.Stop()
	select {
	case out := <-waiter2Done:
		if !errors.Is(out.err, context.Canceled) {
			t.Fatalf("cancelled waiter err = %v, want context.Canceled", out.err)
		}
	case <-cancelTimer.C:
		close(primaryRelease)
		t.Fatal("cancelled waiter did not unblock on ctx cancellation")
	}

	// 3. Overlapping parameter mismatch on the same request_id is rejected immediately.
	mismatchDone := make(chan error, 1)
	go func() {
		_, err := a.doAction(t.Context(), "overlap-1", "notion_append", argsDiff)
		mismatchDone <- err
	}()
	mismatchTimer := time.NewTimer(2 * time.Second)
	defer mismatchTimer.Stop()
	select {
	case err := <-mismatchDone:
		if err == nil || !strings.Contains(err.Error(), "different Notion parameters") {
			t.Fatalf("mismatch err = %v, want different Notion parameters", err)
		}
	case <-mismatchTimer.C:
		close(primaryRelease)
		t.Fatal("mismatched concurrent call blocked on in-flight write")
	}

	// 4. Distinct request_id runs concurrently and finishes without waiting for overlap-1.
	otherDone := make(chan actionOutcome, 1)
	go func() {
		res, err := a.doAction(t.Context(), "distinct-overlap-2", "notion_append", argsOther)
		otherDone <- actionOutcome{res: res, err: err}
	}()
	otherTimer := time.NewTimer(2 * time.Second)
	defer otherTimer.Stop()
	select {
	case out := <-otherDone:
		if out.err != nil || out.res.Text != "Appended paragraph to Notion page page-2" {
			t.Fatalf("distinct concurrent write got (%+v, %v)", out.res, out.err)
		}
	case <-otherTimer.C:
		close(primaryRelease)
		t.Fatal("distinct concurrent write blocked behind overlap-1")
	}

	// Release primary; both primary and waiter1 must succeed with the identical result.
	close(primaryRelease)
	outPrimary := <-primaryDone
	outWaiter1 := <-waiter1Done
	if outPrimary.err != nil {
		t.Fatalf("primary failed: %v", outPrimary.err)
	}
	if outWaiter1.err != nil {
		t.Fatalf("matching overlapping waiter failed: %v", outWaiter1.err)
	}
	if outPrimary.res.Text != "Appended paragraph to Notion page page-1" || outWaiter1.res.Text != outPrimary.res.Text {
		t.Fatalf("primary=%q waiter1=%q, want identical first result", outPrimary.res.Text, outWaiter1.res.Text)
	}
	if got := primaryHits.Load(); got != 1 {
		t.Fatalf("overlap-1 executed remote HTTP write %d times, want 1", got)
	}
	if got := otherHits.Load(); got != 1 {
		t.Fatalf("distinct-overlap-2 executed remote HTTP write %d times, want 1", got)
	}
	if got := hub.count.Load(); got != 2 {
		t.Fatalf("hub.Invalidate count = %d, want 2 (once per distinct write, not duplicated for coalesced waiter)", got)
	}

	// (b) Owner failure and complete-persist failure propagate error to coalesced waiters;
	// historical crash-left pending (not in inFlight) still returns unknown outcome.
	errDir := t.TempDir()
	errStore, err := openWriteStore(errDir)
	if err != nil {
		t.Fatal(err)
	}
	errWait := make(chan struct{}, 4)
	errStore.onWait = func() { errWait <- struct{}{} }

	failEntered := make(chan struct{})
	failRelease := make(chan struct{})
	ownerFailDone := make(chan error, 1)
	go func() {
		_, _, err := errStore.commitWithKeys(t.Context(), "fail-id", "k-fail", "", nil, func() (string, error) {
			close(failEntered)
			<-failRelease
			return "", errors.New("upstream 500")
		})
		ownerFailDone <- err
	}()
	<-failEntered
	waiterFailDone := make(chan error, 1)
	go func() {
		_, _, err := errStore.commitWithKeys(t.Context(), "fail-id", "k-fail", "", nil, func() (string, error) {
			return "must-not-run", nil
		})
		waiterFailDone <- err
	}()
	<-errWait
	close(failRelease)
	if err := <-ownerFailDone; err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("owner fail err = %v, want unknown outcome", err)
	}
	if err := <-waiterFailDone; err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("waiter fail err = %v, want unknown outcome", err)
	}

	// Reload from disk: crash-left pending (not in inFlight) must still fail immediately.
	reloadedErrStore, err := openWriteStore(errDir)
	if err != nil {
		t.Fatal(err)
	}
	var historicalCalled int
	if _, _, err := reloadedErrStore.commitWithKeys(t.Context(), "fail-id", "k-fail", "", nil, func() (string, error) {
		historicalCalled++
		return "nope", nil
	}); err == nil || !strings.Contains(err.Error(), "inspect") || historicalCalled != 0 {
		t.Fatalf("historical pending got err=%v called=%d, want inspect error and called=0", err, historicalCalled)
	}

	// Complete disk write failure rolls back to pending and wakes waiters with error.
	var failComplete atomic.Bool
	reloadedErrStore.writeFn = func(path string, data []byte) error {
		if failComplete.Swap(false) {
			return errors.New("disk full on complete")
		}
		return os.WriteFile(path, data, 0o600)
	}
	compWait := make(chan struct{}, 4)
	reloadedErrStore.onWait = func() { compWait <- struct{}{} }
	compEntered := make(chan struct{})
	compRelease := make(chan struct{})
	ownerCompDone := make(chan error, 1)
	go func() {
		_, _, err := reloadedErrStore.commitWithKeys(t.Context(), "comp-fail-id", "k-comp", "", nil, func() (string, error) {
			close(compEntered)
			<-compRelease
			failComplete.Store(true)
			return "ok-text", nil
		})
		ownerCompDone <- err
	}()
	<-compEntered
	waiterCompDone := make(chan error, 1)
	go func() {
		_, _, err := reloadedErrStore.commitWithKeys(t.Context(), "comp-fail-id", "k-comp", "", nil, func() (string, error) {
			return "must-not-run", nil
		})
		waiterCompDone <- err
	}()
	<-compWait
	close(compRelease)
	if err := <-ownerCompDone; err == nil || !strings.Contains(err.Error(), "may have completed") {
		t.Fatalf("owner complete failure err = %v", err)
	}
	if err := <-waiterCompDone; err == nil || !strings.Contains(err.Error(), "may have completed") {
		t.Fatalf("waiter complete failure err = %v", err)
	}

	// (c) Panic inside fn() must close done, clean up inFlight, and wake waiters without deadlock.
	panicDir := t.TempDir()
	panicStore, err := openWriteStore(panicDir)
	if err != nil {
		t.Fatal(err)
	}
	panicWait := make(chan struct{}, 4)
	panicStore.onWait = func() { panicWait <- struct{}{} }
	panicEntered := make(chan struct{})
	panicRelease := make(chan struct{})
	ownerPanicked := make(chan any, 1)
	go func() {
		defer func() {
			ownerPanicked <- recover()
		}()
		_, _, _ = panicStore.commitWithKeys(t.Context(), "panic-id", "k-panic", "", nil, func() (string, error) {
			close(panicEntered)
			<-panicRelease
			panic("boom inside fn")
		})
	}()
	<-panicEntered
	waiterPanicDone := make(chan error, 1)
	go func() {
		_, _, err := panicStore.commitWithKeys(t.Context(), "panic-id", "k-panic", "", nil, func() (string, error) {
			return "must-not-run", nil
		})
		waiterPanicDone <- err
	}()
	<-panicWait
	close(panicRelease)

	if recovered := <-ownerPanicked; recovered == nil {
		t.Fatal("expected panic to propagate from owner")
	}
	panicTimer := time.NewTimer(2 * time.Second)
	defer panicTimer.Stop()
	select {
	case err := <-waiterPanicDone:
		if err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Fatalf("waiter after panic got err = %v, want unknown outcome", err)
		}
	case <-panicTimer.C:
		t.Fatal("waiter deadlocked after owner fn() panicked")
	}

	panicStore.mu.Lock()
	remainingInFlight := len(panicStore.inFlight)
	statusAfterPanic := panicStore.entries["panic-id"].Status
	panicStore.mu.Unlock()
	if remainingInFlight != 0 {
		t.Fatalf("inFlight leaked %d entries after panic, want 0", remainingInFlight)
	}
	if statusAfterPanic != "pending" {
		t.Fatalf("status after panic = %q, want pending", statusAfterPanic)
	}
	// Subsequent retry after panic cleanup must fail immediately with unknown outcome (no deadlock).
	if _, _, err := panicStore.commitWithKeys(t.Context(), "panic-id", "k-panic", "", nil, func() (string, error) {
		return "must-not-run", nil
	}); err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("post-panic retry err = %v, want inspect error", err)
	}
}
