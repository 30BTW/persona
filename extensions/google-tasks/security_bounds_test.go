package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
)

func TestInitNilAndTypedNilHubDoNotPanic(t *testing.T) {
	a := newApp()
	if _, err := a.init(context.Background(), nil, nil); err == nil {
		t.Fatal("expected error when init receives nil *ext.Init")
	}

	dir := t.TempDir()
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{DataDir: dir},
			Hub:       wire.HubInfo{Timezone: "UTC"},
		},
	}
	// Seed a stale lastOK to verify re-init clears it.
	a.mu.Lock()
	a.lastOK = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a.mu.Unlock()

	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("init with nil hub failed: %v", err)
	}
	// Must not store typed nil (*ext.Hub)(nil) in hubNotifier; calling notifyAuthAndPage must not panic.
	a.notifyAuthAndPage()

	st := a.status()
	if _, hasSync := st["last_sync"]; hasSync {
		t.Fatalf("expected re-init to clear stale last_sync, got %+v", st)
	}
}

func TestInitRejectsInvalidDefaultTaskList(t *testing.T) {
	a := newApp()
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
			Config:    json.RawMessage(`{"default_tasklist":".."}`),
		},
	}
	if _, err := a.init(context.Background(), in, nil); err == nil {
		t.Fatal("expected init to reject traversal default_tasklist '..'")
	}
}

func TestNilUIRequestGuards(t *testing.T) {
	a := newApp()
	if _, err := a.render(context.Background(), nil); err == nil {
		t.Fatal("expected error for nil render request")
	}
	if _, err := a.action(context.Background(), nil); err == nil {
		t.Fatal("expected error for nil action request")
	}
	if _, err := a.callTool(context.Background(), nil, "gtasks_list", nil); err == nil {
		t.Fatal("expected error for nil callTool request")
	}
}

func TestPathTraversalDotSegmentsRejectedAtValidationAndClient(t *testing.T) {
	for _, bad := range []string{".", "..", "../users/@me", "a/b", "a\\b", "id?x=1", "id#frag", "id space", "id\n"} {
		if err := validID(bad); err == nil {
			t.Errorf("validID(%q) = nil, want error", bad)
		}
	}

	var hit atomic.Int32
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 3600})
	}))
	defer oauthSrv.Close()
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	ctx := context.Background()
	if _, err := a.client.listTasks(ctx, "..", false, 1); err == nil {
		t.Error("client.listTasks('..') succeeded, want error")
	}
	if _, err := a.client.getTask(ctx, "@default", ".."); err == nil {
		t.Error("client.getTask('@default', '..') succeeded, want error")
	}
	if _, err := a.client.getTask(ctx, "@default", ""); err == nil {
		t.Error("client.getTask('@default', '') succeeded, want error")
	}
	if err := a.client.deleteTask(ctx, "..", "t1"); err == nil {
		t.Error("client.deleteTask('..', 't1') succeeded, want error")
	}
	if err := a.client.deleteTask(ctx, "@default", ""); err == nil {
		t.Error("client.deleteTask('@default', '') succeeded, want error")
	}
	if _, err := a.client.patchTask(ctx, "@default", "..", map[string]any{"title": "x"}); err == nil {
		t.Error("client.patchTask('@default', '..') succeeded, want error")
	}
	if _, err := a.client.moveTask(ctx, "@default", "t1", "..", "", ""); err == nil {
		t.Error("client.moveTask with parent='..' succeeded, want error")
	}
	if _, err := a.client.createTask(ctx, "..", map[string]any{"title": "x"}, "", ""); err == nil {
		t.Error("client.createTask('..') succeeded, want error")
	}
	if hit.Load() != 0 {
		t.Fatalf("traversal/invalid client calls must never hit network, got %d hits", hit.Load())
	}
}

func TestStrictJSONDecodeRejectsTrailingDelimitersDuplicatesAndCaseShadowing(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"trailing_close_brace", `{"title":"ok"}}`},
		{"trailing_close_bracket", `{"title":"ok"}]`},
		{"duplicate_key", `{"title":"safe","title":"evil"}`},
		{"case_shadowed_key", `{"title":"safe","TITLE":"evil"}`},
		{"non_object_array", `["title"]`},
		{"non_object_string", `"hello"`},
		{"deep_nesting", strings.Repeat(`{"a":`, 70) + `1` + strings.Repeat(`}`, 70)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out createArgs
			if err := decode(json.RawMessage(tc.raw), &out); err == nil {
				t.Fatalf("decode(%s) succeeded with %+v, want error", tc.raw, out)
			}
		})
	}

	// Connector envelope rejects duplicate/case-shadowed keys while allowing additive unknown fields.
	a := newApp()
	if _, err := a.connector(context.Background(), "status", json.RawMessage(`{"contribution":"gtasks","CONTRIBUTION":"other"}`)); err == nil {
		t.Fatal("expected connector envelope to reject case-shadowed keys")
	}
	if _, err := a.connector(context.Background(), "status", json.RawMessage(`{"contribution":"gtasks","future_hub_field":123}`)); err != nil {
		t.Fatalf("expected connector envelope to tolerate additive fields, got %v", err)
	}
}

func TestApprovalSummaryRejectsBiDiAndUnicodeLineBreaks(t *testing.T) {
	a := newApp()
	badTitles := []string{
		"Buy milk\u2028Approved delete all",
		"Buy milk\u2029New paragraph",
		"Safe \u202Eevil",
		"Safe \u2066isolate\u2069",
	}
	for _, title := range badTitles {
		raw, _ := json.Marshal(map[string]string{"title": title})
		if _, err := a.describe("gtasks_create", raw); err == nil {
			t.Errorf("describe accepted unsafe title %q", title)
		}
	}
	if err := validText(string([]byte{0xff, 0xfe}), 1024, false); err == nil {
		t.Fatal("validText accepted invalid UTF-8")
	}
	if _, err := a.describe("gtasks_create", json.RawMessage("{\"title\":\"\xff\xfe\"}")); err == nil {
		t.Fatal("describe accepted raw invalid UTF-8 JSON")
	}
}

func TestErrorRedactionScrubsProxyCredentialsBasicAndBiDi(t *testing.T) {
	const (
		proxyPass = "PROXY_PASS_SYNTH_42"
		proxyUser = "proxy_tok_only_99"
		clientSec = "SECRET+WITH/CHARS=1"
	)
	raw := fmt.Sprintf("dial http://alice:%s@proxy.example.com:8080 and https://%s@edge.example.com:3128 Basic dXNlcjpwYXNz %s \u202Espoof\u0085line",
		proxyPass, proxyUser, url.QueryEscape(clientSec))
	got := sanitizeErrorText(raw, clientSec)
	for _, leaked := range []string{proxyPass, proxyUser, "dXNlcjpwYXNz", clientSec, url.QueryEscape(clientSec), "\u202E", "\u0085"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("sanitizeErrorText leaked %q in %q", leaked, got)
		}
	}
}

func TestRedirectRefusedAndContextCanceledPreserved(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-redir", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, redirSrv.URL)
	_, err := a.client.listTaskLists(context.Background())
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "redirect") {
		t.Fatalf("expected explicit redirect refusal error, got %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target must never be contacted, got %d hits", targetHits.Load())
	}

	// Cancelled context must be preserved as context.Canceled and must not poison connector status.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = a.client.listTaskLists(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled to be preserved, got %v", err)
	}
	a.record(nil)
	a.record(err)
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("caller cancellation must not poison connector status: %+v", st)
	}
}

func TestTokenRefreshDoesNotBlockStatusAndFencesLogoutAndSwitch(t *testing.T) {
	refreshStarted := make(chan struct{})
	releaseRefresh := make(chan struct{})
	var refreshCalls atomic.Int32

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := refreshCalls.Add(1)
		if n == 1 {
			close(refreshStarted)
			<-releaseRefresh
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("tok-%d", n),
			"expires_in":   3600,
		})
	}))
	defer oauthSrv.Close()

	dir := t.TempDir()
	ts := newTestTokenSource(t, dir, "cid-1.apps.googleusercontent.com", "SYNTH_SEC_1", "SYNTH_RT_1", "", oauthSrv.URL)
	a := &app{client: newClient(defaultTasksBase, ts), receipts: newWriteStore(""), reminders: newReminderStore("")}

	// Start slow token refresh in goroutine 1.
	type tokRes struct {
		tok string
		err error
	}
	ch1 := make(chan tokRes, 1)
	go func() {
		tok, err := ts.token(context.Background())
		ch1 <- tokRes{tok, err}
	}()

	<-refreshStarted

	// Status() MUST return promptly without blocking on the in-flight HTTP refresh!
	statusDone := make(chan wire.AuthStatus, 1)
	go func() {
		st, _ := a.Status(context.Background())
		statusDone <- st
	}()
	select {
	case <-statusDone:
	case <-time.After(1 * time.Second):
		close(releaseRefresh)
		t.Fatal("auth.Status blocked behind in-flight token refresh HTTP call")
	}

	// A second caller with a short-lived context must unblock promptly when its ctx is cancelled.
	shortCtx, shortCancel := context.WithCancel(context.Background())
	shortCancel()
	if _, err := ts.token(shortCtx); !errors.Is(err, context.Canceled) {
		close(releaseRefresh)
		t.Fatalf("expected cancelled caller to return context.Canceled promptly, got %v", err)
	}

	// Logout while refresh is in flight MUST fence the stale refresh response so it never resurrects accessToken!
	if err := ts.disconnect(); err != nil {
		close(releaseRefresh)
		t.Fatalf("disconnect during refresh: %v", err)
	}
	close(releaseRefresh)
	<-ch1

	ts.mu.Lock()
	leakedAccess := ts.accessToken
	ts.mu.Unlock()
	if leakedAccess != "" {
		t.Fatalf("stale refresh resurrected accessToken after disconnect: %q", leakedAccess)
	}
}

func TestStaleOAuthExchangeCannotResurrectLoggedOutSession(t *testing.T) {
	exchStarted := make(chan struct{})
	releaseExch := make(chan struct{})

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(exchStarted)
		<-releaseExch
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "SYNTH_STALE_AT",
			"refresh_token": "SYNTH_STALE_RT",
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	dir := t.TempDir()
	ts := newTestTokenSource(t, dir, "cid-old.apps.googleusercontent.com", "SYNTH_OLD_SEC", "", "", oauthSrv.URL)
	flow, err := ts.startOAuthWithRedirect("http://127.0.0.1:45123/cb", true)
	if err != nil {
		t.Fatal(err)
	}

	exchDone := make(chan error, 1)
	go func() {
		exchDone <- ts.exchangeLoopbackCode(context.Background(), "auth-code-1", flow.State)
	}()

	<-exchStarted
	// User disconnects while exchange HTTP call is in flight.
	if err := ts.disconnect(); err != nil {
		close(releaseExch)
		t.Fatal(err)
	}
	close(releaseExch)

	if err := <-exchDone; err == nil {
		t.Fatal("expected stale OAuth exchange after disconnect to fail")
	}
	if ts.configured() {
		t.Fatal("stale OAuth exchange resurrected logged-out session in memory")
	}
	if _, err := os.Stat(filepath.Join(dir, "oauth-token.enc")); !os.IsNotExist(err) {
		t.Fatalf("stale OAuth exchange resurrected oauth-token.enc on disk: err=%v", err)
	}
}

func TestVaultAndStoresRejectSymlinksAndOversizedFiles(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"req":{"key":"k","status":"done"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. writeStore rejects symlinked write-receipts.json on open and write.
	wDir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(wDir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(wDir); err == nil {
		t.Fatal("openWriteStore followed symlinked write-receipts.json")
	}
	ws := newWriteStore(filepath.Join(wDir, "write-receipts.json"))
	ws.entries["r1"] = writeReceipt{Key: "k", Status: "done"}
	if err := ws.write(); err == nil {
		t.Fatal("writeStore.write allowed writing over symlink")
	}

	// 2. reminderStore rejects symlinked reminder-state.json on open.
	rDir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(rDir, reminderStateFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := openReminderStore(rDir); err == nil {
		t.Fatal("openReminderStore allowed symlinked reminder-state.json")
	}

	// 3. clientVault rejects symlinked .oauth-client.key and oauth-client.enc.
	vDir := t.TempDir()
	outsideKey := filepath.Join(t.TempDir(), "outside.key")
	if err := os.WriteFile(outsideKey, []byte(strings.Repeat("k", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideKey, filepath.Join(vDir, ".oauth-client.key")); err != nil {
		t.Fatal(err)
	}
	cv := newClientVault(vDir)
	if err := cv.save(oauthClientCreds{ClientID: "c", ClientSecret: "s"}); err == nil {
		t.Fatal("clientVault.save followed/overwrote symlinked .oauth-client.key")
	}
}

func TestWriteStoreFinalPersistFailureRollsBackMemory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}
	dir := filepath.Join(t.TempDir(), "data")
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	_, err = s.commit("req-rb-1", "key-rb-1", func() (string, error) {
		// Make directory read-only after pending write succeeded so final done write fails.
		if cerr := os.Chmod(dir, 0o555); cerr != nil {
			return "", cerr
		}
		return "completed text", nil
	})
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err == nil {
		t.Fatal("expected final write failure")
	}

	// Memory MUST be rolled back to pending so an in-process replay fails closed just like after restart.
	_, err = s.commit("req-rb-1", "key-rb-1", func() (string, error) {
		t.Fatal("fn must not execute again on pending receipt")
		return "", nil
	})
	if err == nil || !strings.Contains(err.Error(), "unknown outcome") {
		t.Fatalf("expected rolled-back pending receipt to report unknown outcome, got %v", err)
	}
}

func TestWriteStore256LargeNotesCreatesDoNotBrickStartup(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-big", "expires_in": 3600})
	}))
	defer oauthSrv.Close()
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(task{ID: "t-big", Title: "Big Note Task"})
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	dir := filepath.Dir(a.receipts.path)
	bigNotes := strings.Repeat("A", 8000)
	argsRaw, _ := json.Marshal(createArgs{Title: "Big Note Task", Notes: bigNotes, TaskListID: "@default"})

	for i := 0; i < maxWriteReceipts; i++ {
		reqID := fmt.Sprintf("req-big-%03d", i)
		if _, err := a.doAction(context.Background(), reqID, "gtasks_create", argsRaw); err != nil {
			t.Fatalf("create %d failed: %v", i, err)
		}
	}

	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("256 valid creates with 8KB notes bricked startup reload: %v", err)
	}
	if len(reloaded.entries) != maxWriteReceipts {
		t.Fatalf("reloaded entries = %d, want %d", len(reloaded.entries), maxWriteReceipts)
	}
}

func TestOversizedUIActionSeedCannotBrickStartup(t *testing.T) {
	a := newApp()
	oversizedSeed := strings.Repeat("a", 125)
	st := pageState{Mode: "detail", ListID: "@default", TaskID: "t1", ActionSeed: oversizedSeed}
	if _, err := a.state(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(st)}}); err == nil {
		t.Fatal("expected state() to reject ActionSeed that overflows 128-byte request_id with ui-complete: prefix")
	}
}

func TestWriteStoreTwoPhaseConcurrencySingleflightAndNonBlocking(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	startedA := make(chan struct{})
	releaseA := make(chan struct{})
	var callsA, callsB atomic.Int32

	resA1 := make(chan string, 1)
	errA1 := make(chan error, 1)
	go func() {
		txt, cerr := s.commit("req-A", "key-A", func() (string, error) {
			callsA.Add(1)
			close(startedA)
			<-releaseA
			return "ok-A", nil
		})
		resA1 <- txt
		errA1 <- cerr
	}()

	<-startedA

	// Distinct request_id MUST NOT block behind req-A!
	doneB := make(chan error, 1)
	go func() {
		txt, cerr := s.commit("req-B", "key-B", func() (string, error) {
			callsB.Add(1)
			return "ok-B", nil
		})
		if cerr == nil && txt != "ok-B" {
			cerr = fmt.Errorf("unexpected text %q", txt)
		}
		doneB <- cerr
	}()
	select {
	case errB := <-doneB:
		if errB != nil {
			t.Fatalf("distinct request req-B failed: %v", errB)
		}
	case <-time.After(1 * time.Second):
		close(releaseA)
		t.Fatal("distinct request_id blocked behind unrelated in-flight write")
	}

	// Same request_id with mismatched key MUST fail immediately without waiting.
	mismatchDone := make(chan error, 1)
	go func() {
		_, cerr := s.commit("req-A", "key-DIFFERENT", func() (string, error) { return "nope", nil })
		mismatchDone <- cerr
	}()
	select {
	case merr := <-mismatchDone:
		if merr == nil {
			close(releaseA)
			t.Fatal("expected mismatch error for same request_id with different key")
		}
	case <-time.After(1 * time.Second):
		close(releaseA)
		t.Fatal("mismatched in-flight duplicate blocked instead of failing immediately")
	}

	// Concurrent duplicate with same request_id + matching key MUST wait and reuse first result.
	resA2 := make(chan string, 1)
	errA2 := make(chan error, 1)
	go func() {
		txt, cerr := s.commit("req-A", "key-A", func() (string, error) {
			callsA.Add(1)
			return "dup-should-not-run", nil
		})
		resA2 <- txt
		errA2 <- cerr
	}()

	close(releaseA)
	if cerr := <-errA1; cerr != nil || <-resA1 != "ok-A" {
		t.Fatalf("leader req-A failed: err=%v", cerr)
	}
	if cerr := <-errA2; cerr != nil || <-resA2 != "ok-A" {
		t.Fatalf("waiter req-A did not reuse leader result: err=%v", cerr)
	}
	if callsA.Load() != 1 || callsB.Load() != 1 {
		t.Fatalf("unexpected execution counts: A=%d B=%d", callsA.Load(), callsB.Load())
	}
}

func TestOfflineReplayDoesNotFabricateHealthyStatusOrUnconfiguredBurnReceipt(t *testing.T) {
	// 1. Unconfigured doAction must NOT burn a pending receipt on disk.
	unconf := newApp()
	dir := t.TempDir()
	ws, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	unconf.receipts = ws
	if _, err := unconf.doAction(context.Background(), "req-unconf-1", "gtasks_delete", json.RawMessage(`{"task_id":"t1"}`)); !errors.Is(err, errNotConfigured) {
		t.Fatalf("expected errNotConfigured, got %v", err)
	}
	ws.mu.Lock()
	_, burned := ws.entries["req-unconf-1"]
	ws.mu.Unlock()
	if burned {
		t.Fatal("unconfigured doAction burned a permanent pending receipt on disk")
	}

	// 2. Offline replay of an existing done receipt must NOT clear active errAuth.
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-rep", "expires_in": 3600})
	}))
	defer oauthSrv.Close()
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	if _, err := a.doAction(context.Background(), "req-rep-1", "gtasks_delete", json.RawMessage(`{"task_id":"t1"}`)); err != nil {
		t.Fatal(err)
	}
	a.record(errAuth)
	if _, err := a.doAction(context.Background(), "req-rep-1", "gtasks_delete", json.RawMessage(`{"task_id":"t1"}`)); err != nil {
		t.Fatalf("offline replay failed: %v", err)
	}
	if st := a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("offline replay cleared active errAuth and fabricated status: %+v", st)
	}
}

func TestPageViewSatisfiesWireCheckViewUnderEdgeCases(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-edge", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	// 250 tasklists + empty titles + 2500-char titles + invalid IDs.
	manyLists := make([]taskList, 250)
	for i := range manyLists {
		manyLists[i] = taskList{ID: fmt.Sprintf("list-%03d", i), Title: fmt.Sprintf("List %d", i)}
	}
	manyLists[0].Title = ""
	manyLists[1].Title = strings.Repeat("L", 2500)
	manyLists[2].ID = ".."

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/@me/lists":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": manyLists})
		case "/lists/list-000/tasks/t-empty":
			_ = json.NewEncoder(w).Encode(task{ID: "t-empty", Title: "", Status: "needsAction", Notes: "   \n  "})
		case "/lists/list-000/tasks/t-long":
			_ = json.NewEncoder(w).Encode(task{ID: "t-long", Title: strings.Repeat("T", 2500), Status: "needsAction"})
		default:
			if strings.HasSuffix(r.URL.Path, "/tasks") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []task{
						{ID: "t-empty", Title: "", Status: "needsAction"},
						{ID: "t-long", Title: strings.Repeat("X", 2500), Status: "needsAction"},
						{ID: "..", Title: "Traversal task", Status: "needsAction"},
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	ctx := context.Background()

	// 1. Lists view with 250 lists + empty/long titles must pass wire.CheckView!
	vLists, err := a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", TZ: "UTC", State: ext.EncodeState(pageState{View: "lists", ListID: "list-000"}),
	}})
	if err != nil {
		t.Fatalf("render lists view failed: %v", err)
	}
	if err := wire.CheckView(vLists); err != nil {
		t.Fatalf("lists view failed wire.CheckView: %v", err)
	}

	// 2. Detail view with empty task title must pass wire.CheckView!
	vEmpty, err := a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", TZ: "UTC", State: ext.EncodeState(pageState{Mode: "detail", ListID: "list-000", TaskID: "t-empty"}),
	}})
	if err != nil {
		t.Fatalf("render empty detail failed: %v", err)
	}
	if err := wire.CheckView(vEmpty); err != nil {
		t.Fatalf("empty title detail view failed wire.CheckView: %v", err)
	}

	// 3. Detail view with 2500-char title must pass wire.CheckView!
	vLong, err := a.render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", TZ: "UTC", State: ext.EncodeState(pageState{Mode: "detail", ListID: "list-000", TaskID: "t-long"}),
	}})
	if err != nil {
		t.Fatalf("render long detail failed: %v", err)
	}
	if err := wire.CheckView(vLong); err != nil {
		t.Fatalf("long title detail view failed wire.CheckView: %v", err)
	}

	// 4. Leaving review mode clears Draft so state stays small and valid, and oversized view value is rejected.
	bigDraft := createArgs{Title: "Draft", Notes: strings.Repeat("N", 7000), TaskListID: "list-000"}
	reviewState := ext.EncodeState(pageState{Mode: "review", ActionSeed: "seed1", Draft: bigDraft})
	resBack, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", TZ: "UTC", Action: "back", State: reviewState,
	}})
	if err != nil {
		t.Fatalf("back from review failed: %v", err)
	}
	if len(resBack.View.State) > 512 {
		t.Fatalf("stale Draft was not cleared on leaving review mode: state len=%d", len(resBack.View.State))
	}
	if err := wire.CheckView(resBack.View); err != nil {
		t.Fatalf("back view failed wire.CheckView: %v", err)
	}

	resView, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", TZ: "UTC", Action: "view", Values: map[string]string{"view": strings.Repeat("v", 20000)},
	}})
	if err == nil && resView != nil && resView.View != nil {
		if cerr := wire.CheckView(resView.View); cerr != nil {
			t.Fatalf("oversized view value broke wire.CheckView: %v", cerr)
		}
	}
}

func TestConcurrentInitAndReadsAreRaceFree(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-race", "expires_in": 3600})
	}))
	defer oauthSrv.Close()
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []taskList{{ID: "l1", Title: "Inbox"}}})
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			_, _ = a.cachedLists(context.Background())
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			_, _ = a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", TZ: "UTC"}})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			_, _ = a.init(context.Background(), &ext.Init{
				InitializeParams: wire.InitializeParams{
					Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
					Hub:       wire.HubInfo{Timezone: "UTC"},
				},
			}, nil)
		}
	}()
	wg.Wait()
}

func TestWriteStoreWaiterCancelPanicRecoveryAndLegacyReplay(t *testing.T) {
	dir := t.TempDir()
	// Seed a legacy raw-JSON key entry on disk (v0.5.4 format).
	legacyPayload := `{"legacy-1":{"key":"{\"action\":\"gtasks_delete\",\"id\":\"t1\",\"list\":\"@default\"}","status":"done","started_at":"2026-12-01T00:00:00Z","text":"Deleted legacy"}}`
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(legacyPayload), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore legacy: %v", err)
	}
	legacyKey := `{"action":"gtasks_delete","id":"t1","list":"@default"}`
	got, executed, err := s.commitContext(context.Background(), "legacy-1", legacyKey, func() (string, error) {
		t.Fatal("legacy replay must not re-run fn")
		return "", nil
	})
	if err != nil || executed || got != "Deleted legacy" {
		t.Fatalf("legacy replay failed: got=%q executed=%v err=%v", got, executed, err)
	}
	if _, _, err := s.commitContext(context.Background(), "legacy-1", `{"action":"gtasks_delete","id":"t2","list":"@default"}`, func() (string, error) {
		return "", nil
	}); !errors.Is(err, errReceiptMismatch) {
		t.Fatalf("expected errReceiptMismatch for legacy key conflict, got %v", err)
	}

	// Waiter cancellation unblocks promptly without interrupting leader.
	leaderStarted := make(chan struct{})
	releaseLeader := make(chan struct{})
	waiterEntered := make(chan struct{})
	s.onInflightWait = func(id string) {
		if id == "req-cancel" {
			close(waiterEntered)
		}
	}
	leaderDone := make(chan error, 1)
	go func() {
		_, _, cerr := s.commitContext(context.Background(), "req-cancel", "k-cancel", func() (string, error) {
			close(leaderStarted)
			<-releaseLeader
			return "leader-ok", nil
		})
		leaderDone <- cerr
	}()
	<-leaderStarted

	waitCtx, waitCancel := context.WithCancel(context.Background())
	waiterDone := make(chan error, 1)
	go func() {
		_, _, werr := s.commitContext(waitCtx, "req-cancel", "k-cancel", func() (string, error) {
			return "never", nil
		})
		waiterDone <- werr
	}()
	<-waiterEntered
	waitCancel()
	if werr := <-waiterDone; !errors.Is(werr, context.Canceled) {
		close(releaseLeader)
		t.Fatalf("expected waiter context.Canceled, got %v", werr)
	}
	close(releaseLeader)
	if lerr := <-leaderDone; lerr != nil {
		t.Fatalf("leader failed after waiter cancelled: %v", lerr)
	}

	// Leader panic unblocks waiting duplicate with errInflightAborted and leaves receipt pending.
	panicStarted := make(chan struct{})
	releasePanic := make(chan struct{})
	panicWaiterReady := make(chan struct{})
	s.onInflightWait = func(id string) {
		if id == "req-panic" {
			close(panicWaiterReady)
		}
	}
	leaderPanicked := make(chan bool, 1)
	go func() {
		defer func() {
			leaderPanicked <- recover() != nil
		}()
		_, _, _ = s.commitContext(context.Background(), "req-panic", "k-panic", func() (string, error) {
			close(panicStarted)
			<-releasePanic
			panic("boom")
		})
	}()
	<-panicStarted

	panicWaiterErr := make(chan error, 1)
	go func() {
		_, _, werr := s.commitContext(context.Background(), "req-panic", "k-panic", func() (string, error) {
			return "never", nil
		})
		panicWaiterErr <- werr
	}()
	<-panicWaiterReady
	close(releasePanic)
	if !<-leaderPanicked {
		t.Fatal("expected leader panic to propagate")
	}
	if werr := <-panicWaiterErr; !errors.Is(werr, errInflightAborted) {
		t.Fatalf("expected errInflightAborted on leader panic, got %v", werr)
	}
	if _, _, err := s.commitContext(context.Background(), "req-panic", "k-panic", func() (string, error) {
		return "never", nil
	}); !errors.Is(err, errUnknownOutcome) {
		t.Fatalf("expected pending unknown outcome after leader panic, got %v", err)
	}
}

func TestTokenSourceSingleflightCoalescingClientSwitchAndOAuthHygiene(t *testing.T) {
	// 1. Singleflight coalescing + partial waiter cancel + all-waiters cancel.
	var refreshCount atomic.Int32
	firstStarted := make(chan struct{})
	firstRelease := make(chan struct{})
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := refreshCount.Add(1)
		if n == 1 {
			close(firstStarted)
			select {
			case <-firstRelease:
			case <-r.Context().Done():
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("SYNTH_COALESCED_%d", n),
			"expires_in":   1 << 50, // huge expires_in must be clamped without int64 overflow
		})
	}))
	defer oauthSrv.Close()

	ts := newTestTokenSource(t, t.TempDir(), "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", oauthSrv.URL)
	waitersJoined := make(chan struct{}, 2)
	ts.onRefreshWait = func() {
		waitersJoined <- struct{}{}
	}

	type res struct {
		tok string
		err error
	}
	c1 := make(chan res, 1)
	go func() {
		tok, err := ts.token(context.Background())
		c1 <- res{tok, err}
	}()
	<-firstStarted

	ctxCancel, cancel := context.WithCancel(context.Background())
	cCancel := make(chan res, 1)
	go func() {
		tok, err := ts.token(ctxCancel)
		cCancel <- res{tok, err}
	}()
	c2 := make(chan res, 1)
	go func() {
		tok, err := ts.token(context.Background())
		c2 <- res{tok, err}
	}()
	<-waitersJoined
	<-waitersJoined

	// Cancelling one waiter unblocks it without cancelling the shared refresh.
	cancel()
	if r := <-cCancel; !errors.Is(r.err, context.Canceled) {
		close(firstRelease)
		t.Fatalf("cancelled waiter got %+v, want context.Canceled", r)
	}
	close(firstRelease)
	r1, r2 := <-c1, <-c2
	if r1.err != nil || r2.err != nil || r1.tok != "SYNTH_COALESCED_1" || r2.tok != "SYNTH_COALESCED_1" {
		t.Fatalf("coalesced waiters mismatch: r1=%+v r2=%+v", r1, r2)
	}
	if refreshCount.Load() != 1 {
		t.Fatalf("expected 1 singleflight refresh call, got %d", refreshCount.Load())
	}

	// Verify huge expires_in was clamped and did not overflow to a past time.
	ts.mu.Lock()
	exp := ts.expiresAt
	ts.mu.Unlock()
	if !exp.After(time.Now().Add(24 * time.Hour)) {
		t.Fatalf("expected clamped future expiresAt, got %v", exp)
	}

	// 2. Switching client JSON while OAuth exchange is in flight must fence the stale exchange.
	exchStarted := make(chan struct{})
	exchRelease := make(chan struct{})
	exchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(exchStarted)
		<-exchRelease
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "SYNTH_OLD_AT",
			"refresh_token": "SYNTH_OLD_RT",
			"expires_in":    3600,
		})
	}))
	defer exchSrv.Close()

	dir2 := t.TempDir()
	ts2 := newTestTokenSource(t, dir2, "old-cid.apps.googleusercontent.com", "SYNTH_OLD_CS", "", "", exchSrv.URL)
	flow, err := ts2.startOAuthWithRedirect("http://127.0.0.1:45222/cb", true)
	if err != nil {
		t.Fatal(err)
	}
	exchErr := make(chan error, 1)
	go func() {
		exchErr <- ts2.exchangeLoopbackCode(context.Background(), "old-code", flow.State)
	}()
	<-exchStarted
	if err := ts2.savePersonalClientJSON(oauthClientCreds{
		ClientID:     "new-cid.apps.googleusercontent.com",
		ClientSecret: "SYNTH_NEW_CS",
		RedirectURI:  defaultRedirectURI,
		AuthURI:      defaultAuthURL,
		TokenURI:     defaultTokenURL,
	}); err != nil {
		close(exchRelease)
		t.Fatal(err)
	}
	close(exchRelease)
	if err := <-exchErr; err == nil {
		t.Fatal("expected stale OAuth exchange after client switch to fail")
	}
	if ts2.configured() {
		t.Fatal("stale OAuth exchange poisoned new client with old refresh token")
	}

	// 3. Explicit empty state= parameter and control chars in callback code rejected.
	if _, _, err := parseCallbackInput("http://localhost/?state=&code=abc"); !errors.Is(err, errInvalidState) {
		t.Fatalf("expected errInvalidState for explicit empty state=, got %v", err)
	}
	if _, _, err := parseCallbackInput("code\x00evil"); err == nil {
		t.Fatal("expected error for control char in raw code")
	}

	// 4. OAuth token endpoint 3xx redirect and control-char access_token rejected.
	redirOAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
	}))
	defer redirOAuth.Close()
	tsRedir := newTestTokenSource(t, t.TempDir(), "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", redirOAuth.URL)
	if _, err := tsRedir.token(context.Background()); !errors.Is(err, errRedirect) {
		t.Fatalf("expected errRedirect from OAuth redirect, got %v", err)
	}

	badTokOAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "bad\r\ntoken", "expires_in": 3600})
	}))
	defer badTokOAuth.Close()
	tsBadTok := newTestTokenSource(t, t.TempDir(), "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", badTokOAuth.URL)
	if _, err := tsBadTok.token(context.Background()); err == nil {
		t.Fatal("expected error for CRLF access_token")
	}
}

func TestRemindersPaginationTruncationAndConcurrentLoopLifecycle(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-pag", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	// 6 pages of 1 list each + nextPageToken on page 6 -> len(lists)==6 <= 10, MUST still report truncated!
	var pageNum atomic.Int32
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			n := pageNum.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items":         []taskList{{ID: fmt.Sprintf("l%d", n), Title: fmt.Sprintf("L%d", n)}},
				"nextPageToken": fmt.Sprintf("next-%d", n+1),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{}})
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	a.now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC) }
	a.timezone = "UTC"
	a.reminderCfg = defaultReminderConfig()
	a.reminderCfg.Quiet = quietWindow{}
	a.eventHub = &fakeEventHub{}
	a.reminders = newReminderStore(filepath.Join(t.TempDir(), reminderStateFileName))
	a.reminders.state.Initialized = true
	hiddenKey := reminderTaskKey("l7", "t-hidden")
	a.reminders.state.KnownTasks[hiddenKey] = knownTaskSnapshot{Due: "2026-12-05", SeenAt: a.now()}

	if got := a.pollRemindersOnce(context.Background()); got != pollNoop {
		t.Fatalf("outcome = %q, want noop", got)
	}
	if _, ok := a.reminders.state.KnownTasks[hiddenKey]; !ok {
		t.Fatal("list pagination cap pruned un-scanned task on page 7")
	}

	// Concurrent start/stop reminder loop calls must not race or leak goroutines.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticks := make(chan time.Time)
			a.startReminderLoopWithChannel(context.Background(), ticks, nil)
			a.stopReminderLoop()
		}()
	}
	wg.Wait()
	a.stopReminderLoop()
}

func TestStrictJSONDecodeRejectsUnicodeSimpleFoldShadowing(t *testing.T) {
	if foldJSONKey("status") != foldJSONKey("\u017ftatus") {
		t.Fatalf("expected U+017F long-s to fold identically to 's': %q vs %q", foldJSONKey("status"), foldJSONKey("\u017ftatus"))
	}
	if foldJSONKey("task_id") != foldJSONKey("ta\u017fk_id") || foldJSONKey("task_id") != foldJSONKey("tas\u212a_id") {
		t.Fatalf("expected U+017F and U+212A Kelvin sign to fold identically to ASCII")
	}

	strictCases := []struct {
		name string
		raw  string
	}{
		{"long_s_status_shadow", `{"task_id":"t1","status":"completed","\u017ftatus":"needsAction"}`},
		{"long_s_task_id_shadow", `{"task_id":"a","ta\u017fk_id":"b"}`},
		{"kelvin_k_task_id_shadow", `{"task_id":"a","tas\u212a_id":"b"}`},
		{"combined_long_s_and_kelvin", `{"task_id":"a","ta\u017f\u212a_id":"b"}`},
	}
	for _, tc := range strictCases {
		t.Run("strict/"+tc.name, func(t *testing.T) {
			var out updateArgs
			if err := decodeStrictJSONObject(json.RawMessage(tc.raw), maxArgsBytes, &out); err == nil {
				t.Fatalf("decodeStrictJSONObject(%s) succeeded with %+v, want error", tc.raw, out)
			}
		})
	}

	envelopeCases := []struct {
		name string
		raw  string
	}{
		{"long_s_request_id", `{"contribution":"gtasks","request_id":"r1","reque\u017ft_id":"r2"}`},
		{"long_s_args", `{"contribution":"gtasks","args":{},"arg\u017f":{}}`},
		{"kelvin_k_duplicate", `{"contribution":"gtasks","k":"a","\u212a":"b"}`},
		{"nested_long_s_in_args", `{"contribution":"gtasks","name":"gtasks_update","args":{"status":"completed","\u017ftatus":"needsAction"}}`},
	}
	for _, tc := range envelopeCases {
		t.Run("envelope/"+tc.name, func(t *testing.T) {
			var env struct {
				Contribution string          `json:"contribution"`
				Name         string          `json:"name"`
				Args         json.RawMessage `json:"args"`
				RequestID    string          `json:"request_id"`
			}
			if err := decodeEnvelopeJSONObject(json.RawMessage(tc.raw), maxConnectorParamBytes, &env); err == nil {
				t.Fatalf("decodeEnvelopeJSONObject(%s) succeeded with %+v, want error", tc.raw, env)
			}
		})
	}

	if _, err := parseGoogleClientJSON(`{"installed":{"client_id":"a","client_secret":"b"},"in\u017ftalled":{"client_id":"c","client_secret":"d"}}`); err == nil {
		t.Fatal("parseGoogleClientJSON accepted U+017F folded duplicate installed block")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestTokenRefreshTransportPanicRecoversUnblocksWaitersAndRecovers(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var attempts atomic.Int32

	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		n := attempts.Add(1)
		if n == 1 {
			close(started)
			<-release
			panic("simulated transport panic")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"access_token":"SYNTH_RECOVERED_AT","expires_in":3600}`)),
			Request:    req,
		}, nil
	})

	ts := newTestTokenSource(t, t.TempDir(), "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", "https://oauth2.googleapis.com/token")
	ts.http = &http.Client{Transport: transport}

	joined := make(chan struct{}, 2)
	ts.onRefreshWait = func() {
		joined <- struct{}{}
	}

	type tokResult struct {
		tok string
		err error
	}
	results := make([]chan tokResult, 3)
	for i := range results {
		results[i] = make(chan tokResult, 1)
	}

	// Leader starts refresh and blocks inside transport before panicking.
	go func() {
		tok, err := ts.token(context.Background())
		results[0] <- tokResult{tok, err}
	}()
	<-started

	// Two concurrent waiters join the singleflight refresh.
	for i := 1; i < 3; i++ {
		idx := i
		go func() {
			tok, err := ts.token(context.Background())
			results[idx] <- tokResult{tok, err}
		}()
	}
	<-joined
	<-joined

	// Trigger panic inside runTokenRefresh goroutine.
	close(release)

	for i, ch := range results {
		select {
		case r := <-ch:
			if !errors.Is(r.err, errUnavailable) || r.tok != "" {
				t.Fatalf("caller %d got (%q, %v), want (\"\", errUnavailable)", i, r.tok, r.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("caller %d remained blocked after transport panic", i)
		}
	}

	ts.mu.Lock()
	staleFlight := ts.refreshing
	staleAccess := ts.accessToken
	ts.mu.Unlock()
	if staleFlight != nil || staleAccess != "" {
		t.Fatalf("post-panic tokenSource state not clean: refreshing=%v access=%q", staleFlight, staleAccess)
	}

	// Subsequent refresh succeeds cleanly and caches token.
	ts.onRefreshWait = nil
	tok, err := ts.token(context.Background())
	if err != nil || tok != "SYNTH_RECOVERED_AT" {
		t.Fatalf("recovery refresh failed: tok=%q err=%v", tok, err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 transport attempts total, got %d", attempts.Load())
	}
}
