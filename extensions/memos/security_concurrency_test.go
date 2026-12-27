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

func TestStartupSelfDestructDraftIDAndLargeReceipts(t *testing.T) {
	t.Run("long draft ID cannot brick write-receipts reload", func(t *testing.T) {
		f := newFakeMemos(t)
		a := f.app()
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = store

		// 125-byte DraftID previously passed readState (<=128) and wrote a 135-byte
		// "ui-create:..." receipt key that caused openWriteStore to fail on restart.
		longDraft := strings.Repeat("d", 125)
		_, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			Action:    "confirm-create",
			State:     ext.EncodeState(pageState{Mode: "review-create", DraftID: longDraft, Content: "hello"}),
		}})
		if err == nil {
			t.Fatal("confirm-create accepted DraftID whose prefixed request_id exceeds 128 bytes")
		}
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("write store became unreloadable: %v", err)
		}
	})

	t.Run("many max-size Han notes stay reloadable under 2MB receipt cap", func(t *testing.T) {
		f := newFakeMemos(t)
		a := f.app()
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = store

		bigNote := strings.Repeat("记", 10000)
		payload, err := json.Marshal(createArgs{Content: bigNote})
		if err != nil {
			t.Fatal(err)
		}
		for i := range 80 {
			id := fmt.Sprintf("bulk-%03d", i)
			if _, err := a.doAction(t.Context(), id, "memos_create", payload); err != nil {
				t.Fatalf("create %d failed: %v", i, err)
			}
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore failed after 80 valid notes: %v", err)
		}
		a.receipts = reloaded
		// Replay after reload must still match the hashed key.
		if _, err := a.doAction(t.Context(), "bulk-000", "memos_create", payload); err != nil {
			t.Fatalf("replay after reload failed: %v", err)
		}
		f.mu.Lock()
		creates := len(f.creates)
		f.mu.Unlock()
		if creates != 80 {
			t.Fatalf("expected 80 upstream creates after replay, got %d", creates)
		}
	})

	t.Run("oversized remote memo name is bounded in receipt text", func(t *testing.T) {
		hugeName := "memos/" + strings.Repeat("x", 2<<20+512)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(memo{Name: hugeName, Creator: "users/reader", Content: "ok"})
		}))
		defer srv.Close()

		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testToken), username: "reader", creator: "users/reader", receipts: store}
		if _, err := a.doAction(t.Context(), "huge-name-1", "memos_create", []byte(`{"content":"ok"}`)); err != nil {
			t.Fatalf("create failed: %v", err)
		}
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("openWriteStore failed after oversized server memo name: %v", err)
		}
	})
}

func TestWriteStoreSymlinkIntegrityAndRollback(t *testing.T) {
	t.Run("openWriteStore rejects symlink receipt file", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore followed symlinked write-receipts.json")
		}
	})

	t.Run("openWriteStore rejects over-capacity and empty-key receipts", func(t *testing.T) {
		dir := t.TempDir()
		over := make(map[string]writeReceipt, 260)
		for i := range 260 {
			over[fmt.Sprintf("id-%d", i)] = writeReceipt{Key: "k", Status: "done"}
		}
		raw, _ := json.Marshal(over)
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted >256 receipt entries")
		}

		emptyKey, _ := json.Marshal(map[string]writeReceipt{"id-1": {Key: "", Status: "done"}})
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), emptyKey, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted receipt with empty key")
		}
	})

	t.Run("final disk persist failure rolls memory back to pending", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Make data dir read-only right before returning 201 so persisting "done" fails.
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Errorf("chmod 0500: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(sampleMemo())
		}))
		defer srv.Close()
		defer func() { _ = os.Chmod(dir, 0o700) }()

		a := &app{client: newClient(srv.URL, testToken), username: "reader", creator: "users/reader", receipts: store}
		if _, err := a.doAction(t.Context(), "rollback-1", "memos_create", []byte(`{"content":"hello"}`)); err == nil {
			t.Fatal("expected error when final receipt persist fails")
		}
		_ = os.Chmod(dir, 0o700)
		// Both in-memory retry and reloaded store must report unknown outcome (pending), never done.
		if _, err := a.doAction(t.Context(), "rollback-1", "memos_create", []byte(`{"content":"hello"}`)); err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Fatalf("in-memory retry after failed done write returned err=%v, want unknown outcome", err)
		}
	})
}

func TestWriteStoreConcurrencySingleFlightAndOfflineReplay(t *testing.T) {
	t.Run("distinct request IDs run concurrently without blocking each other", func(t *testing.T) {
		reqAEntered := make(chan struct{})
		releaseA := make(chan struct{})
		var creates atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			creates.Add(1)
			if body.Content == "slow-A" {
				close(reqAEntered)
				<-releaseA
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(memo{Name: "memos/" + body.Content, Creator: "users/reader", Content: body.Content})
		}))
		defer srv.Close()

		a := &app{client: newClient(srv.URL, testToken), username: "reader", creator: "users/reader", receipts: newWriteStore("")}
		errA := make(chan error, 1)
		go func() {
			_, err := a.doAction(t.Context(), "req-A", "memos_create", []byte(`{"content":"slow-A"}`))
			errA <- err
		}()
		<-reqAEntered

		doneB := make(chan error, 1)
		go func() {
			_, err := a.doAction(t.Context(), "req-B", "memos_create", []byte(`{"content":"fast-B"}`))
			doneB <- err
		}()

		select {
		case err := <-doneB:
			if err != nil {
				t.Fatalf("req-B failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			close(releaseA)
			t.Fatal("req-B was blocked by unrelated in-flight req-A")
		}
		close(releaseA)
		if err := <-errA; err != nil {
			t.Fatalf("req-A failed: %v", err)
		}
		if creates.Load() != 2 {
			t.Fatalf("expected 2 creates, got %d", creates.Load())
		}
	})

	t.Run("same request ID shares in-flight call and reuses first result", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var creates atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := creates.Add(1)
			if n == 1 {
				close(entered)
				<-release
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(memo{Name: fmt.Sprintf("memos/created-%d", n), Creator: "users/reader", Content: "same"})
		}))
		defer srv.Close()

		a := &app{client: newClient(srv.URL, testToken), username: "reader", creator: "users/reader", receipts: newWriteStore("")}
		type res struct {
			out map[string]any
			err error
		}
		ch1 := make(chan res, 1)
		go func() {
			out, err := a.doAction(t.Context(), "dup-1", "memos_create", []byte(`{"content":"same"}`))
			ch1 <- res{out, err}
		}()
		<-entered

		// Mismatched params with same in-flight request_id must fail immediately without waiting.
		mismatchDone := make(chan error, 1)
		go func() {
			_, err := a.doAction(t.Context(), "dup-1", "memos_create", []byte(`{"content":"different"}`))
			mismatchDone <- err
		}()
		select {
		case err := <-mismatchDone:
			if err == nil {
				t.Fatal("mismatched in-flight request_id unexpectedly succeeded")
			}
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("mismatched in-flight request_id blocked on leader")
		}

		// Canceled waiter must return ctx.Err promptly without aborting leader.
		cancelCtx, cancel := context.WithCancel(t.Context())
		cancelWaiter := make(chan error, 1)
		go func() {
			_, err := a.doAction(cancelCtx, "dup-1", "memos_create", []byte(`{"content":"same"}`))
			cancelWaiter <- err
		}()
		cancel()
		select {
		case err := <-cancelWaiter:
			if !errors.Is(err, context.Canceled) {
				close(release)
				t.Fatalf("canceled waiter got %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("canceled waiter did not exit promptly")
		}

		// Matching duplicate waiter must receive the exact first result.
		ch2 := make(chan res, 1)
		go func() {
			out, err := a.doAction(t.Context(), "dup-1", "memos_create", []byte(`{"content":"same"}`))
			ch2 <- res{out, err}
		}()
		close(release)

		r1, r2 := <-ch1, <-ch2
		if r1.err != nil || r2.err != nil {
			t.Fatalf("leader=%v waiter=%v", r1.err, r2.err)
		}
		if r1.out["text"] != r2.out["text"] {
			t.Fatalf("waiter got %q, want leader text %q", r2.out["text"], r1.out["text"])
		}
		if creates.Load() != 1 {
			t.Fatalf("expected 1 upstream create, got %d", creates.Load())
		}
	})

	t.Run("offline replay of update does not require network or fabricate healthy status", func(t *testing.T) {
		f := newFakeMemos(t)
		a := f.app()
		args := []byte(`{"memo_id":"memo-1","content":"updated"}`)
		first, err := a.doAction(t.Context(), "upd-offline-1", "memos_update", args)
		if err != nil {
			t.Fatalf("initial update failed: %v", err)
		}
		// Simulate server offline AND connector in not_signed_in state.
		f.srv.Close()
		a.mu.Lock()
		a.lastErr = errToken
		a.mu.Unlock()

		second, err := a.doAction(t.Context(), "upd-offline-1", "memos_update", args)
		if err != nil {
			t.Fatalf("offline replay failed: %v", err)
		}
		if second["text"] != first["text"] {
			t.Fatalf("offline replay text = %q, want %q", second["text"], first["text"])
		}
		if got := a.status()["state"]; got != "not_signed_in" {
			t.Fatalf("offline replay cleared token error; status state = %v, want not_signed_in", got)
		}
	})
}

func TestAppNilSafetyReinitRaceAndStatusIntegrity(t *testing.T) {
	t.Run("nil init, zero app, and nil UIRequest do not panic", func(t *testing.T) {
		a := newApp()
		if _, err := a.init(t.Context(), nil, nil); err == nil {
			t.Fatal("init(nil) should return an error")
		}
		var zero app
		if got := zero.status()["state"]; got != "not_configured" {
			t.Fatalf("zero app status = %v, want not_configured", got)
		}
		if _, err := a.render(t.Context(), nil); err == nil {
			t.Fatal("render(nil) should return an error")
		}
		if _, err := a.action(t.Context(), nil); err == nil {
			t.Fatal("action(nil) should return an error")
		}
	})

	t.Run("blank reinit clears prior credentials and non-blank reinit resets lastErr", func(t *testing.T) {
		f := newFakeMemos(t)
		a := newApp()
		cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL, "username": "reader"})
		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfg,
			Secrets: map[string]string{"access_token": testToken},
		}}, nil); err != nil {
			t.Fatalf("first init: %v", err)
		}
		a.mu.Lock()
		a.lastErr = errToken
		a.mu.Unlock()

		// Re-init with new config must clear stale lastErr.
		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfg,
			Secrets: map[string]string{"access_token": testToken},
		}}, nil); err != nil {
			t.Fatalf("second init: %v", err)
		}
		if got := a.status()["state"]; got != "ok" {
			t.Fatalf("stale lastErr survived reinit: state=%v", got)
		}

		// Re-init with blank config must clear active credentials.
		if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{}`),
			Secrets: map[string]string{},
		}}, nil); err != nil {
			t.Fatalf("blank init: %v", err)
		}
		if got := a.status()["state"]; got != "not_configured" {
			t.Fatalf("blank reinit kept stale credentials: state=%v", got)
		}
	})

	t.Run("validation errors and caller cancellation do not poison status", func(t *testing.T) {
		f := newFakeMemos(t)
		a := f.app()
		if _, err := a.callTool(t.Context(), "memos_get", []byte(`{"memo_id":"../bad"}`)); err == nil {
			t.Fatal("expected invalid memo_id error")
		}
		if got := a.status()["state"]; got != "ok" {
			t.Fatalf("local validation error poisoned status to %v", got)
		}

		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := a.callTool(canceled, "memos_get", []byte(`{"memo_id":"memo-1"}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if got := a.status()["state"]; got != "ok" {
			t.Fatalf("caller cancellation poisoned status to %v", got)
		}
	})

	t.Run("concurrent init and requests have no data race", func(t *testing.T) {
		f := newFakeMemos(t)
		a := f.app()
		cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL, "username": "reader"})
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				for j := range 10 {
					switch idx % 3 {
					case 0:
						_, _ = a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
							Config:  cfg,
							Secrets: map[string]string{"access_token": testToken},
						}}, nil)
					case 1:
						_, _ = a.callTool(t.Context(), "memos_get", []byte(`{"memo_id":"memo-1"}`))
					case 2:
						_, _ = a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
						_ = j
					}
				}
			}(i)
		}
		wg.Wait()
	})
}

func TestAPISecurityURLTokenRedactionTraversalAndOwnership(t *testing.T) {
	t.Run("instanceURL rejects query/fragment/port/traversal/bidi bypasses", func(t *testing.T) {
		badURLs := []string{
			"https://memos.example.com?",
			"https://memos.example.com#",
			"https://:443",
			"https://memos.example.com:",
			"https://memos.example.com:0",
			"https://memos.example.com:99999",
			"https://memos.example.com/a/../b",
			"https://memos.example.com/a\\b",
			"https://memos.example.com/a\u202e",
			"https://memos.example.com/" + strings.Repeat("a", 2100),
		}
		for _, raw := range badURLs {
			if got, err := instanceURL(raw); err == nil {
				t.Fatalf("instanceURL(%q) accepted -> %q", raw, got)
			}
		}
	})

	t.Run("validMemoID and validUsername reject dot segments, backslashes, and controls", func(t *testing.T) {
		for _, bad := range []string{".", "..", "a\\b", "memo\t1", "memo\u202e1", "memo\u2028x", "memo 1"} {
			if err := validMemoID(bad); err == nil {
				t.Fatalf("validMemoID(%q) accepted", bad)
			}
		}
		for _, bad := range []string{".", "..", "u?x", "u#y", "u\\z", "u\t1", "u\u202e1", "u 1"} {
			if err := validUsername(bad); err == nil {
				t.Fatalf("validUsername(%q) accepted", bad)
			}
		}
	})

	t.Run("access_token with control or whitespace characters is rejected", func(t *testing.T) {
		f := newFakeMemos(t)
		cfg, _ := json.Marshal(map[string]string{"instance_url": f.srv.URL, "username": "reader"})
		for _, badTok := range []string{"tok\r\nX-Injected: 1", "tok\x00abc", "tok with space", "tok\u202e"} {
			a := newApp()
			if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  cfg,
				Secrets: map[string]string{"access_token": badTok},
			}}, nil); err == nil {
				t.Fatalf("init accepted invalid access_token %q", badTok)
			}
		}
	})

	t.Run("transport errors redact private search queries and proxy credentials", func(t *testing.T) {
		// Unreachable local port with an explicit proxy username token.
		t.Setenv("HTTP_PROXY", "http://proxy-secret-token-xyz@127.0.0.1:1")
		t.Setenv("NO_PROXY", "")
		a := &app{
			client:   newClient("http://127.0.0.1:1", testToken),
			username: "reader",
			creator:  "users/reader",
			receipts: newWriteStore(""),
		}
		_, err := a.callTool(t.Context(), "memos_list", []byte(`{"view":"search","query":"private-medical-note"}`))
		if err == nil {
			t.Fatal("expected network error")
		}
		statusErr, _ := a.status()["error"].(string)
		for _, leak := range []string{"private-medical-note", "proxy-secret-token-xyz", testToken} {
			if strings.Contains(err.Error(), leak) {
				t.Fatalf("tool error leaked %q: %v", leak, err)
			}
			if strings.Contains(statusErr, leak) {
				t.Fatalf("status error leaked %q: %q", leak, statusErr)
			}
		}
	})

	t.Run("memos_list filters foreign memos and memos_get fails closed on empty creator", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/memos":
				_ = json.NewEncoder(w).Encode(memoPage{
					Memos: []memo{
						sampleMemo(),
						{Name: "memos/other-1", Creator: "users/other", Snippet: "OTHER-SECRET", Content: "OTHER-SECRET"},
						{Name: "memos/blank-1", Creator: "", Snippet: "BLANK-CREATOR-SECRET", Content: "BLANK-CREATOR-SECRET"},
					},
					NextPageToken: "bad\ntoken",
				})
			case "/api/memos/no-creator":
				_ = json.NewEncoder(w).Encode(memo{Name: "memos/no-creator", Creator: "", Content: "UNOWNED-SECRET"})
			}
		}))
		defer srv.Close()

		a := &app{client: newClient(srv.URL, testToken), username: "reader", creator: "users/reader", receipts: newWriteStore("")}
		listText, err := a.callTool(t.Context(), "memos_list", []byte(`{}`))
		if err != nil {
			t.Fatalf("memos_list failed: %v", err)
		}
		if strings.Contains(listText, "OTHER-SECRET") || strings.Contains(listText, "BLANK-CREATOR-SECRET") {
			t.Fatalf("memos_list leaked non-owner memo: %s", listText)
		}
		if strings.Contains(listText, "bad\ntoken") {
			t.Fatalf("memos_list emitted malformed nextPageToken: %s", listText)
		}
		if _, err := a.callTool(t.Context(), "memos_get", []byte(`{"memo_id":"no-creator"}`)); err == nil {
			t.Fatal("memos_get failed open when item.Creator was empty")
		}
	})
}

func TestStrictDecodingApprovalBiDiAndUIViewBounds(t *testing.T) {
	t.Run("strict JSON decoding rejects trailing delimiters, duplicates, and case folding", func(t *testing.T) {
		f := newFakeMemos(t)
		a := f.app()

		badPayloads := []string{
			`{"content":"ok"}}`,
			`{"content":"ok"}]`,
			`{"content":"ok"} 123`,
			`{"content":"safe","content":"evil"}`,
			`{"CONTENT":"ok"}`,
			`{"content":"safe","Content":"evil"}`,
		}
		for _, raw := range badPayloads {
			if _, err := describeAction("memos_create", json.RawMessage(raw)); err == nil {
				t.Fatalf("describeAction accepted malformed/ambiguous JSON %s", raw)
			}
		}

		// Per-tool schemas must reject foreign fields.
		if _, err := a.callTool(t.Context(), "memos_list", []byte(`{"memo_id":"memo-1"}`)); err == nil {
			t.Fatal("memos_list accepted memo_id field")
		}
		if _, err := a.callTool(t.Context(), "memos_get", []byte(`{"memo_id":"memo-1","view":"recent"}`)); err == nil {
			t.Fatal("memos_get accepted view field")
		}

		// Connector envelope must reject duplicate/case-folded keys and non-objects.
		for _, badEnv := range []string{`[]`, `{"name":"memos_list","NAME":"memos_get"}`, `{"name":"memos_list","name":"memos_get"}`, `{"contribution":"memos"}}`} {
			if _, err := a.connector(t.Context(), "tools.list", json.RawMessage(badEnv)); err == nil {
				t.Fatalf("connector accepted invalid envelope %s", badEnv)
			}
		}
	})

	t.Run("approval descriptions reject BiDi spoofing and line separators", func(t *testing.T) {
		for _, content := range []string{"Pay $10\u202e000", "Note \u2066hidden\u2069", "Line1\u2028Line2"} {
			raw, _ := json.Marshal(createArgs{Content: content})
			if _, err := describeAction("memos_create", raw); err == nil {
				t.Fatalf("describeAction accepted BiDi/separator content %q", content)
			}
		}
	})

	t.Run("UI views keep state within wire.StateMost on detail transition and oversized render state", func(t *testing.T) {
		f := newFakeMemos(t)
		a := f.app()

		// Oversized Han state (>16KB) must be rejected by readState instead of producing an invalid View.
		oversized := ext.EncodeState(pageState{Mode: "review-create", DraftID: "d1", Content: strings.Repeat("字", 6000)})
		if len(oversized) <= wire.StateMost {
			t.Fatalf("test setup error: encoded state len=%d <= StateMost", len(oversized))
		}
		if v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: oversized}}); err == nil {
			if cerr := wire.CheckView(v); cerr != nil {
				t.Fatalf("render accepted oversized state and produced invalid View: %v", cerr)
			}
			t.Fatal("render accepted oversized >16KB state")
		}

		// Near-16KB list state transitioning to detail must still pass wire.CheckView.
		history := make([]string, 7)
		for i := range history {
			history[i] = fmt.Sprintf("p%d-%s", i, strings.Repeat("t", 1900))
		}
		nearLimit := pageState{
			View:      "recent",
			History:   history,
			PageToken: "p7-" + strings.Repeat("u", 1900),
			NextToken: "p8-" + strings.Repeat("v", 950),
		}
		encoded := ext.EncodeState(nearLimit)
		if len(encoded) > wire.StateMost || len(encoded) < wire.StateMost-120 {
			// Adjust NextToken so encoded state sits right under wire.StateMost.
			pad := wire.StateMost - len(encoded) - 20
			nearLimit.NextToken += strings.Repeat("v", max(0, pad))
			encoded = ext.EncodeState(nearLimit)
		}
		if len(encoded) > wire.StateMost {
			t.Fatalf("test setup error: nearLimit encoded len=%d > StateMost=%d", len(encoded), wire.StateMost)
		}
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			Action:    "detail",
			State:     encoded,
			Values:    map[string]string{"id": "memo-1"},
		}})
		if err != nil {
			t.Fatalf("detail action on near-limit state failed: %v", err)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("detail view from near-limit state failed wire.CheckView: %v", err)
		}
	})

	t.Run("redirect refusal, mid-body cancel, stale client fencing, and panic safety", func(t *testing.T) {
		// 1. Redirect must not be followed and Location must not leak into error.
		var targetHit atomic.Int32
		targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHit.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer targetSrv.Close()
		redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, targetSrv.URL+"/secret-hop?tok=abc", http.StatusFound)
		}))
		defer redirSrv.Close()

		a := &app{client: newClient(redirSrv.URL, testToken), username: "reader", creator: "users/reader", receipts: newWriteStore("")}
		_, err := a.callTool(t.Context(), "memos_get", []byte(`{"memo_id":"memo-1"}`))
		if err == nil || !strings.Contains(err.Error(), "redirect") {
			t.Fatalf("expected redirect error, got %v", err)
		}
		if strings.Contains(err.Error(), "secret-hop") || targetHit.Load() != 0 {
			t.Fatalf("redirect followed or leaked location: targetHit=%d err=%v", targetHit.Load(), err)
		}

		// 2. Mid-body context cancellation propagates context.Canceled and does not poison status.
		headersSent := make(chan struct{})
		releaseBody := make(chan struct{})
		streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"name":"memos/memo-1"`))
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			close(headersSent)
			<-releaseBody
		}))
		defer func() {
			close(releaseBody)
			streamSrv.Close()
		}()
		streamApp := &app{client: newClient(streamSrv.URL, testToken), username: "reader", creator: "users/reader", receipts: newWriteStore("")}
		cctx, cancel := context.WithCancel(t.Context())
		errCh := make(chan error, 1)
		go func() {
			_, gerr := streamApp.callTool(cctx, "memos_get", []byte(`{"memo_id":"memo-1"}`))
			errCh <- gerr
		}()
		<-headersSent
		cancel()
		if gerr := <-errCh; !errors.Is(gerr, context.Canceled) {
			t.Fatalf("mid-body cancel got %v, want context.Canceled", gerr)
		}
		if got := streamApp.status()["state"]; got != "ok" {
			t.Fatalf("mid-body cancel poisoned status to %v", got)
		}

		// 3. Stale client fencing across reinit & 404 non-poisoning & 401 write status update.
		unauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/memos/missing" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer unauthSrv.Close()
		fenced := newApp()
		cfg, _ := json.Marshal(map[string]string{"instance_url": unauthSrv.URL, "username": "reader"})
		if _, err := fenced.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfg,
			Secrets: map[string]string{"access_token": testToken},
		}}, nil); err != nil {
			t.Fatal(err)
		}
		oldSnap := fenced.snapshot()
		if _, err := fenced.callTool(t.Context(), "memos_get", []byte(`{"memo_id":"missing"}`)); !errors.Is(err, errNotFound) {
			t.Fatalf("expected errNotFound, got %v", err)
		}
		if got := fenced.status()["state"]; got != "ok" {
			t.Fatalf("404 poisoned status to %v", got)
		}
		if _, err := fenced.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  cfg,
			Secrets: map[string]string{"access_token": testToken},
		}}, nil); err != nil {
			t.Fatal(err)
		}
		// Stale generation error must be ignored after reinit.
		fenced.recordFor(oldSnap.gen, errToken)
		if got := fenced.status()["state"]; got != "ok" {
			t.Fatalf("stale generation error poisoned status to %v", got)
		}
		// Current-generation 401 on write must transition status to not_signed_in.
		if _, err := fenced.doAction(t.Context(), "unauth-write-1", "memos_create", []byte(`{"content":"hello"}`)); err == nil {
			t.Fatal("expected 401 error on memos_create")
		}
		if got := fenced.status()["state"]; got != "not_signed_in" {
			t.Fatalf("401 on write left status=%v, want not_signed_in", got)
		}

		// 4. Leader panic inside fn wakes duplicate waiter instead of deadlocking.
		ws := newWriteStore("")
		inFn := make(chan struct{})
		goPanic := make(chan struct{})
		leaderDone := make(chan any, 1)
		go func() {
			defer func() { leaderDone <- recover() }()
			_, _, _ = ws.commit(t.Context(), "panic-id", "k1", nil, func() (string, error) {
				close(inFn)
				<-goPanic
				panic("boom")
			})
		}()
		<-inFn
		waiterErr := make(chan error, 1)
		go func() {
			_, _, werr := ws.commit(t.Context(), "panic-id", "k1", nil, func() (string, error) {
				t.Error("waiter must not execute fn")
				return "unexpected", nil
			})
			waiterErr <- werr
		}()
		// Wait until waiter enters waitInflight by checking leader release.
		close(goPanic)
		if pv := <-leaderDone; pv != "boom" {
			t.Fatalf("leader panic = %v, want boom", pv)
		}
		select {
		case werr := <-waiterErr:
			if werr == nil {
				t.Fatal("waiter succeeded after leader panic")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiter deadlocked after leader panic")
		}
		// Subsequent retry must observe orphaned pending and refuse to re-execute.
		var reexec atomic.Int32
		if _, _, err := ws.commit(t.Context(), "panic-id", "k1", nil, func() (string, error) {
			reexec.Add(1)
			return "bad", nil
		}); err == nil || reexec.Load() != 0 {
			t.Fatalf("post-panic retry re-executed: reexec=%d err=%v", reexec.Load(), err)
		}
	})
}
