package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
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

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type countingHub struct {
	calls atomic.Int32
}

func (h *countingHub) Invalidate(string) error {
	h.calls.Add(1)
	return nil
}

func TestAppConcurrencyAndLifecycle(t *testing.T) {
	f := newFakeNextcloud(t)
	a := f.app()

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := range 40 {
			cfg := `{"instance_url":"` + f.srv.URL + `"}`
			secrets := map[string]string{"username": testUsername, "app_password": testPassword}
			if i%5 == 0 {
				cfg = `{}`
				secrets = map[string]string{}
			}
			_, _ = a.init(t.Context(), &ext.Init{
				InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(cfg),
					Secrets: secrets,
				},
			}, nil)
		}
	}()
	go func() {
		defer wg.Done()
		for range 40 {
			_, _ = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
		}
	}()
	go func() {
		defer wg.Done()
		for range 40 {
			_, _ = a.callTool(t.Context(), "nextcloud_search", []byte(`{"query":"reading"}`))
		}
	}()
	go func() {
		defer wg.Done()
		for range 40 {
			_ = a.status()
		}
	}()
	wg.Wait()

	// Nil safety on zero-value app and nil parameters.
	zero := &app{}
	if st := zero.status(); st["state"] != "not_configured" {
		t.Fatalf("zero app status = %+v, want not_configured", st)
	}
	if _, err := zero.init(t.Context(), nil, nil); err == nil {
		t.Fatal("init(nil) should fail")
	}
	if _, err := zero.doAction(t.Context(), "req-nil", "nextcloud_create_note", []byte(`{"path":"Notes/a.md","text":"hi"}`)); err == nil {
		t.Fatal("doAction on nil receipts should fail")
	}
	if _, err := zero.render(t.Context(), nil); err == nil {
		t.Fatal("render(nil) should fail")
	}
	if _, err := zero.action(t.Context(), nil); err == nil {
		t.Fatal("action(nil) should fail")
	}

	// Empty base URL reports not_configured; invalid credentials report not_signed_in.
	if st := (&app{client: newClient("", "alice", "pass")}).status(); st["state"] != "not_configured" {
		t.Fatalf("empty base status = %+v, want not_configured", st)
	}
	if st := (&app{client: newClient("https://cloud.example.com", "alice:bad", "pass")}).status(); st["state"] != "not_signed_in" {
		t.Fatalf("invalid username status = %+v, want not_signed_in", st)
	}
	if st := (&app{client: newClient("https://cloud.example.com", "alice", "pass\n")}).status(); st["state"] != "not_signed_in" {
		t.Fatalf("invalid password status = %+v, want not_signed_in", st)
	}

	// Re-init with empty config clears prior credentials and stale errors.
	a2 := newApp()
	if _, err := a2.init(t.Context(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{"instance_url":"` + f.srv.URL + `"}`),
			Secrets: map[string]string{"username": testUsername, "app_password": testPassword},
		},
	}, nil); err != nil {
		t.Fatalf("initial init: %v", err)
	}
	a2.record(errToken)
	if a2.status()["state"] != "not_signed_in" {
		t.Fatalf("expected not_signed_in after errToken, got %+v", a2.status())
	}
	if _, err := a2.init(t.Context(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{}`),
			Secrets: map[string]string{},
		},
	}, nil); err != nil {
		t.Fatalf("clear init: %v", err)
	}
	if st := a2.status(); st["state"] != "not_configured" || st["error"] != nil {
		t.Fatalf("after clear init status = %+v, want clean not_configured", st)
	}
	if _, err := a2.callTool(t.Context(), "nextcloud_search", []byte(`{"query":"reading"}`)); err == nil {
		t.Fatal("cleared app still executed search with old credentials")
	}

	// Duplicate or case-shadowed config keys rejected at init.
	for _, badCfg := range []string{
		`{"instance_url":"https://a.example.com","instance_url":"https://b.example.com"}`,
		`{"instance_url":"https://a.example.com","INSTANCE_URL":"https://b.example.com"}`,
		`{"INSTANCE_URL":"https://a.example.com"}`,
	} {
		if _, err := newApp().init(t.Context(), &ext.Init{
			InitializeParams: wire.InitializeParams{Config: json.RawMessage(badCfg)},
		}, nil); err == nil {
			t.Fatalf("init accepted malformed config %s", badCfg)
		}
	}
}

func TestStatusDoesNotPoisonOnCancelOrLocalErrors(t *testing.T) {
	f := newFakeNextcloud(t)
	a := f.app()
	a.record(nil)

	// Caller cancellation must not poison status.
	a.record(fmt.Errorf("%w: %w", errUnavailable, context.Canceled))
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("context.Canceled poisoned status: %+v", st)
	}
	// 404 not found and local validation errors must not poison status.
	a.record(errNotFound)
	a.record(errors.New("filename search must be at most 100 characters without wildcards"))
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("non-service errors poisoned status: %+v", st)
	}

	// Write auth error in doAction IS recorded in status.
	badAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer badAuth.Close()
	a2 := &app{client: newClient(badAuth.URL, testUsername, testPassword), receipts: newWriteStore("")}
	if _, err := a2.doAction(t.Context(), "auth-fail-1", "nextcloud_create_note", []byte(`{"path":"Notes/a.md","text":"hello"}`)); err == nil {
		t.Fatal("expected auth failure")
	}
	if st := a2.status(); st["state"] != "not_signed_in" {
		t.Fatalf("write auth error not reflected in status: %+v", st)
	}

	// Replaying a cached write receipt does not re-invalidate hub or overwrite lastOK.
	hub := &countingHub{}
	a3 := f.app()
	a3.hub = hub
	args := []byte(`{"path":"Notes/new-note.md","text":"once"}`)
	if _, err := a3.doAction(t.Context(), "once-1", "nextcloud_create_note", args); err != nil {
		t.Fatal(err)
	}
	if hub.calls.Load() != 1 {
		t.Fatalf("hub invalidations after first write = %d, want 1", hub.calls.Load())
	}
	if _, err := a3.doAction(t.Context(), "once-1", "nextcloud_create_note", args); err != nil {
		t.Fatal(err)
	}
	if hub.calls.Load() != 1 {
		t.Fatalf("hub invalidations after replay = %d, want 1", hub.calls.Load())
	}
}

func TestWriteStoreDiskRollbackHashedKeysAndSymlinkDefense(t *testing.T) {
	t.Run("final_write_failure_rolls_back_memory_to_pending", func(t *testing.T) {
		dir := t.TempDir()
		s, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		writes := 0
		s.writeFn = func(path string, data []byte) error {
			writes++
			if writes == 2 {
				return errors.New("injected final disk error")
			}
			return pluginkit.WriteFileAtomic(path, data, 0o600)
		}
		if _, err := s.commit("rb-1", "k1", func() (string, error) { return "ok", nil }); err == nil {
			t.Fatal("expected final write error")
		}
		if _, err := s.commit("rb-1", "k1", func() (string, error) { return "should-not-run", nil }); err == nil || !strings.Contains(err.Error(), "unknown outcome") {
			t.Fatalf("second commit after rollback = %v, want unknown outcome", err)
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.entries["rb-1"].Status != "pending" {
			t.Fatalf("disk status = %q, want pending", reloaded.entries["rb-1"].Status)
		}
	})

	t.Run("reserve_write_failure_rolls_back_memory", func(t *testing.T) {
		s := newWriteStore("")
		s.writeFn = func(string, []byte) error { return errors.New("disk full") }
		ran := false
		if _, err := s.commit("rb-init", "k1", func() (string, error) {
			ran = true
			return "ok", nil
		}); err == nil {
			t.Fatal("expected reserve write error")
		}
		if ran {
			t.Fatal("fn ran despite reserve write failure")
		}
		if _, exists := s.entries["rb-init"]; exists {
			t.Fatal("failed reserve left ghost entry in memory")
		}
	})

	t.Run("80_large_notes_hashed_no_plaintext_and_reloadable", func(t *testing.T) {
		dir := t.TempDir()
		s, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		f := newFakeNextcloud(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
		}))
		defer srv.Close()
		_ = f
		a := &app{client: newClient(srv.URL, testUsername, testPassword), receipts: s}
		secretBody := "UNIQUE_PRIVATE_NOTE_MARKER_" + strings.Repeat("a", 29900)
		for i := range 80 {
			raw, _ := json.Marshal(createArgs{Path: fmt.Sprintf("Notes/big-%03d.md", i), Text: secretBody})
			if _, err := a.doAction(t.Context(), fmt.Sprintf("big-%03d", i), "nextcloud_create_note", raw); err != nil {
				t.Fatalf("note %d: %v", i, err)
			}
		}
		rawDisk, err := os.ReadFile(s.path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rawDisk), "UNIQUE_PRIVATE_NOTE_MARKER_") {
			t.Fatal("write-receipts.json persisted plaintext note body")
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("reload after 80 large notes failed: %v", err)
		}
		if len(reloaded.entries) != 80 {
			t.Fatalf("reloaded %d entries, want 80", len(reloaded.entries))
		}
	})

	t.Run("preflight_and_cancelled_ctx_do_not_burn_receipt", func(t *testing.T) {
		dir := t.TempDir()
		s, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		unconfigured := &app{client: newClient("", "", ""), receipts: s}
		args := []byte(`{"path":"Notes/new-note.md","text":"hello"}`)
		if _, err := unconfigured.doAction(t.Context(), "pre-1", "nextcloud_create_note", args); err == nil {
			t.Fatal("expected unconfigured error")
		}
		if len(s.entries) != 0 {
			t.Fatalf("unconfigured preflight burned receipt: %+v", s.entries)
		}

		f := newFakeNextcloud(t)
		a := &app{client: newClient(f.srv.URL, testUsername, testPassword), receipts: s}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := a.doAction(ctx, "pre-1", "nextcloud_create_note", args); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled pre-reserve err = %v, want context.Canceled", err)
		}
		if len(s.entries) != 0 {
			t.Fatalf("cancelled ctx burned receipt: %+v", s.entries)
		}
		// Now the same request_id succeeds cleanly!
		if _, err := a.doAction(t.Context(), "pre-1", "nextcloud_create_note", args); err != nil {
			t.Fatalf("subsequent commit with pre-1 failed: %v", err)
		}
	})

	t.Run("symlinks_oversized_and_corrupt_store_rejected", func(t *testing.T) {
		// Symlinked receipt file.
		dir1 := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside.json")
		_ = os.WriteFile(outside, []byte(`{"id1":{"key":"k","status":"done"}}`), 0o600)
		_ = os.Symlink(outside, filepath.Join(dir1, "write-receipts.json"))
		if _, err := openWriteStore(dir1); err == nil {
			t.Fatal("openWriteStore followed symlinked receipt file")
		}

		// Symlinked data directory.
		realDir := t.TempDir()
		linkDir := filepath.Join(t.TempDir(), "linkdir")
		_ = os.Symlink(realDir, linkDir)
		if _, err := openWriteStore(linkDir); err == nil {
			t.Fatal("openWriteStore followed symlinked data directory")
		}

		// Oversized receipt file rejected without OOM.
		dir2 := t.TempDir()
		oversized := filepath.Join(dir2, "write-receipts.json")
		f, err := os.Create(oversized)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(maxReceiptStoreBytes + 1024); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
		if _, err := openWriteStore(dir2); err == nil {
			t.Fatal("openWriteStore accepted oversized receipt file")
		}

		// Corrupt JSON payloads: duplicate keys, >256 entries, empty key, control ID.
		many := map[string]writeReceipt{}
		for i := range maxReceiptEntries + 1 {
			many[fmt.Sprintf("id-%d", i)] = writeReceipt{Key: "k", Status: "done"}
		}
		manyJSON, _ := json.Marshal(many)
		badPayloads := [][]byte{
			[]byte(`{"id1":{"key":"k","status":"done"},"id1":{"key":"k2","status":"done"}}`),
			[]byte(`{"id1":{"key":"k","status":"done"}} trailing`),
			[]byte(`{"id1":{"key":"","status":"done"}}`),
			[]byte(`{"   ":{"key":"k","status":"done"}}`),
			[]byte("{\"id\x00\":{\"key\":\"k\",\"status\":\"done\"}}"),
			manyJSON,
		}
		for i, payload := range badPayloads {
			dir := t.TempDir()
			_ = os.WriteFile(filepath.Join(dir, "write-receipts.json"), payload, 0o600)
			if _, err := openWriteStore(dir); err == nil {
				t.Fatalf("bad payload %d accepted by openWriteStore", i)
			}
		}

		// Write refuses symlink swapped in after open.
		dir3 := t.TempDir()
		s3, err := openWriteStore(dir3)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.Symlink(outside, s3.path)
		if _, err := s3.commit("id-sym", "k", func() (string, error) { return "ok", nil }); err == nil {
			t.Fatal("write succeeded over symlinked receipt path")
		}
	})
}

func TestWriteStoreTwoPhaseSingleflightConcurrency(t *testing.T) {
	t.Run("distinct_request_ids_do_not_block_each_other", func(t *testing.T) {
		s := newWriteStore("")
		entered1 := make(chan struct{})
		release1 := make(chan struct{})
		done1 := make(chan error, 1)

		go func() {
			_, err := s.commit("req-1", "k1", func() (string, error) {
				close(entered1)
				<-release1
				return "res-1", nil
			})
			done1 <- err
		}()
		<-entered1

		// Unrelated req-2 must complete while req-1 is still blocked in fn().
		got2, err := s.commit("req-2", "k2", func() (string, error) { return "res-2", nil })
		if err != nil || got2 != "res-2" {
			close(release1)
			t.Fatalf("req-2 while req-1 blocked: got=%q err=%v", got2, err)
		}
		close(release1)
		if err := <-done1; err != nil {
			t.Fatalf("req-1: %v", err)
		}
	})

	t.Run("same_request_id_coalesces_reuses_first_result_and_rejects_mismatch", func(t *testing.T) {
		s := newWriteStore("")
		entered := make(chan struct{})
		release := make(chan struct{})
		waiterJoined := make(chan struct{}, 2)
		s.onWait = func() { waiterJoined <- struct{}{} }

		var executions atomic.Int32
		leaderDone := make(chan string, 1)
		leaderErr := make(chan error, 1)
		go func() {
			text, replayed, err := s.commitWithKeys(t.Context(), "dup-1", "k-same", "", nil, func() (string, error) {
				executions.Add(1)
				close(entered)
				<-release
				return "first-result", nil
			})
			if replayed {
				err = errors.New("leader unexpectedly marked replayed")
			}
			leaderDone <- text
			leaderErr <- err
		}()
		<-entered

		// Overlapping mismatch must fail immediately without waiting.
		if _, _, err := s.commitWithKeys(t.Context(), "dup-1", "k-other", "", nil, func() (string, error) {
			t.Error("mismatched fn must not execute")
			return "", nil
		}); err == nil || !strings.Contains(err.Error(), "different") {
			close(release)
			t.Fatalf("mismatched in-flight err = %v, want different parameters", err)
		}

		// Two matching waiters join the active flight.
		type res struct {
			text     string
			replayed bool
			err      error
		}
		waiterCh := make(chan res, 2)
		for range 2 {
			go func() {
				text, replayed, err := s.commitWithKeys(t.Context(), "dup-1", "k-same", "", nil, func() (string, error) {
					executions.Add(1)
					return "duplicate-result", nil
				})
				waiterCh <- res{text, replayed, err}
			}()
		}
		<-waiterJoined
		<-waiterJoined

		close(release)
		if err := <-leaderErr; err != nil {
			t.Fatalf("leader err: %v", err)
		}
		if got := <-leaderDone; got != "first-result" {
			t.Fatalf("leader text = %q", got)
		}
		for i := range 2 {
			r := <-waiterCh
			if r.err != nil || !r.replayed || r.text != "first-result" {
				t.Fatalf("waiter %d = %+v, want replayed first-result", i, r)
			}
		}
		if executions.Load() != 1 {
			t.Fatalf("executions = %d, want 1", executions.Load())
		}
	})

	t.Run("waiter_cancel_does_not_abort_leader", func(t *testing.T) {
		s := newWriteStore("")
		entered := make(chan struct{})
		release := make(chan struct{})
		waiterJoined := make(chan struct{}, 1)
		s.onWait = func() { waiterJoined <- struct{}{} }

		leaderDone := make(chan error, 1)
		go func() {
			_, _, err := s.commitWithKeys(t.Context(), "wc-1", "k1", "", nil, func() (string, error) {
				close(entered)
				<-release
				return "leader-ok", nil
			})
			leaderDone <- err
		}()
		<-entered

		wctx, cancel := context.WithCancel(t.Context())
		waiterErr := make(chan error, 1)
		go func() {
			_, _, err := s.commitWithKeys(wctx, "wc-1", "k1", "", nil, func() (string, error) { return "", nil })
			waiterErr <- err
		}()
		<-waiterJoined
		cancel()
		if err := <-waiterErr; !errors.Is(err, context.Canceled) {
			close(release)
			t.Fatalf("waiter cancel err = %v, want context.Canceled", err)
		}

		close(release)
		if err := <-leaderDone; err != nil {
			t.Fatalf("leader err = %v", err)
		}
		text, replayed, err := s.commitWithKeys(t.Context(), "wc-1", "k1", "", nil, func() (string, error) {
			t.Error("post-cancel retry re-ran fn")
			return "", nil
		})
		if err != nil || !replayed || text != "leader-ok" {
			t.Fatalf("post-cancel replay = (%q, %v, %v)", text, replayed, err)
		}
	})

	t.Run("leader_panic_wakes_waiters_without_deadlock", func(t *testing.T) {
		s := newWriteStore("")
		entered := make(chan struct{})
		release := make(chan struct{})
		waiterJoined := make(chan struct{}, 1)
		s.onWait = func() { waiterJoined <- struct{}{} }

		panicked := make(chan any, 1)
		go func() {
			defer func() { panicked <- recover() }()
			_, _, _ = s.commitWithKeys(t.Context(), "panic-1", "k1", "", nil, func() (string, error) {
				close(entered)
				<-release
				panic("simulated crash")
			})
		}()
		<-entered

		waiterErr := make(chan error, 1)
		go func() {
			_, _, err := s.commitWithKeys(t.Context(), "panic-1", "k1", "", nil, func() (string, error) { return "", nil })
			waiterErr <- err
		}()
		<-waiterJoined
		close(release)

		if r := <-panicked; r == nil {
			t.Fatal("leader did not panic as expected")
		}
		if err := <-waiterErr; err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Fatalf("waiter after panic = %v, want unknown outcome", err)
		}
		if s.entries["panic-1"].Status != "pending" {
			t.Fatalf("status after panic = %q, want pending", s.entries["panic-1"].Status)
		}
	})
}

func TestTransportRedactionCancellationRedirectsAndBounds(t *testing.T) {
	secretPass := "synthetic-secret-password-999"
	basicTok := base64.StdEncoding.EncodeToString([]byte("alice:" + secretPass))
	c := newClient("https://cloud.example.com", "alice", secretPass)
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("proxyconnect tcp: http://proxyuser:proxysecret@proxy.example.com:8080 Basic %s Bearer tok123 %s\nforged", basicTok, secretPass)
	})
	a := &app{client: c, receipts: newWriteStore("")}
	_, err := a.callTool(t.Context(), "nextcloud_search", []byte(`{"query":"notes"}`))
	if err == nil {
		t.Fatal("expected transport error")
	}
	for _, leak := range []string{"proxysecret", secretPass, basicTok, "tok123", "\n"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaked %q: %q", leak, err.Error())
		}
		if stErr, _ := a.status()["error"].(string); strings.Contains(stErr, leak) {
			t.Fatalf("status error leaked %q: %q", leak, stErr)
		}
	}

	// Context cancellation & deadline propagation on Do and body read.
	cCancel := newClient("https://cloud.example.com", "alice", "pass")
	cCancel.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := cCancel.search(ctx, "alice", "notes"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Do err = %v, want context.Canceled", err)
	}
	cBodyCancel := newClient("https://cloud.example.com", "alice", "pass")
	cBodyCancel.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(errReader{err: context.DeadlineExceeded}),
		}, nil
	})
	if _, err := cBodyCancel.search(t.Context(), "alice", "notes"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline body read err = %v, want context.DeadlineExceeded", err)
	}

	// 3xx redirect refused without following or leaking Location.
	redirectHits := 0
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectHits++
		w.Header().Set("Location", "https://evil.invalid/steal?token=secret-loc")
		w.WriteHeader(http.StatusFound)
	}))
	defer redirSrv.Close()
	cRedir := newClient(redirSrv.URL, "alice", "pass")
	if _, err := cRedir.search(t.Context(), "alice", "notes"); err == nil || strings.Contains(err.Error(), "secret-loc") || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("redirect err = %v, want safe redirect rejection", err)
	}
	if redirectHits != 1 {
		t.Fatalf("redirectHits = %d, want 1", redirectHits)
	}

	// GET read is bounded tightly at maxTextFileBytes instead of buffering 1 MiB,
	// and non-text Content-Type on GET is rejected even if PROPFIND claimed text.
	var servedBytes atomic.Int64
	cBound := newClient("https://cloud.example.com", "alice", "pass")
	cBound.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.Method {
		case "PROPFIND":
			return &http.Response{
				StatusCode: http.StatusMultiStatus,
				Header:     http.Header{"Content-Type": []string{"application/xml"}},
				Body:       io.NopCloser(strings.NewReader(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:propstat><d:prop><d:getcontenttype>text/markdown</d:getcontenttype><d:getcontentlength>10</d:getcontentlength></d:prop></d:propstat></d:response></d:multistatus>`)),
			}, nil
		case http.MethodGet:
			if strings.HasSuffix(r.URL.Path, "/toctou.md") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
					Body:       io.NopCloser(strings.NewReader("binary")),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/markdown"}},
				Body:       io.NopCloser(&countingReader{r: bytes.NewReader(bytes.Repeat([]byte("x"), 2<<20)), n: &servedBytes}),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	if _, _, err := cBound.file(t.Context(), "alice", "Notes/huge.md"); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized GET err = %v, want too large", err)
	}
	if got := servedBytes.Load(); got > maxTextFileBytes+1 {
		t.Fatalf("GET read %d bytes, want at most %d", got, maxTextFileBytes+1)
	}
	if _, _, err := cBound.file(t.Context(), "alice", "Notes/toctou.md"); err == nil || !strings.Contains(err.Error(), "plain text") {
		t.Fatalf("TOCTOU binary GET err = %v, want plain text rejection", err)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

type countingReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func TestCredentialsAndInstanceURLHardening(t *testing.T) {
	for _, badUser := range []string{"alice:injected", "alice\u202e", "alice\u0085", "alice\u2028", "alice\xff"} {
		if validUsername(badUser) {
			t.Errorf("validUsername(%q) = true, want false", badUser)
		}
	}
	for _, badPass := range []string{"", " pass", "pass ", "p\rass", "p\nass", "p\x00ass", "p\u202eass", "p\u0085ass", "p\xffass", strings.Repeat("p", maxPasswordBytes+1)} {
		if validPassword(badPass) {
			t.Errorf("validPassword(%q) = true, want false", badPass)
		}
	}
	// newClient must not silently trim whitespace from credentials.
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	if _, err := newClient(srv.URL, " alice ", "pass").search(t.Context(), "alice", "notes"); !errors.Is(err, errToken) {
		t.Fatalf("leading-space client username err = %v, want errToken", err)
	}
	if _, err := newClient(srv.URL, "alice", " pass\n").search(t.Context(), "alice", "notes"); !errors.Is(err, errToken) {
		t.Fatalf("newline client password err = %v, want errToken", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid credentials sent %d HTTP requests", hits.Load())
	}

	// instanceURL valid canonical cases.
	for _, tc := range []struct{ raw, want string }{
		{"https://cloud.example.com/", "https://cloud.example.com"},
		{"HTTPS://cloud.example.com/nc/", "https://cloud.example.com/nc"},
		{"http://LOCALHOST:8080/", "http://LOCALHOST:8080"},
		{"http://[::1]:8080/", "http://[::1]:8080"},
	} {
		got, err := instanceURL(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("instanceURL(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
	}
	// instanceURL invalid bypasses.
	for _, bad := range []string{
		"",
		"https://cloud.example.com/?",
		"https://cloud.example.com/#",
		"https://:443",
		"https://cloud.example.com:",
		"https://cloud.example.com:0",
		"https://cloud.example.com:99999",
		"https://cloud.example.com:0443",
		"https://cloud.example.com/nc/../admin",
		"https://cloud.example.com/nc/%2e%2e/admin",
		"https://cloud.example.com/nc//admin",
		"https://cloud.example.com/nc%2fadmin",
		"https://cloud.example.com\\evil",
		"https://cloud.example.com\n",
		"https://cloud.example.com/\u202e",
		"https://[::1%25eth0]",
		"https://.",
		"https://..",
		"http://127.0.0.2:8080",
	} {
		if got, err := instanceURL(bad); err == nil {
			t.Errorf("instanceURL(%q) accepted -> %q", bad, got)
		}
	}
}

func TestWebDAVXMLDepthAndPathHardening(t *testing.T) {
	var sawDepth string
	var sawScope string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "SEARCH":
			body, _ := io.ReadAll(r.Body)
			sawScope = string(body)
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">` +
				`<d:response><d:href>/nc/remote.php/dav/files/alice%20smith/Notes/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>` +
				`<d:response><d:href>/remote.php/dav/files/alice%20smith/Notes/outside-webroot.md</d:href><d:propstat><d:prop><d:displayname>outside.md</d:displayname><d:getcontenttype>text/markdown</d:getcontenttype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>` +
				`<d:response><d:href>/nc/remote.php/dav/files/alice%20smith/Notes/a%2fb.md</d:href><d:propstat><d:prop><d:displayname>smuggled.md</d:displayname><d:getcontenttype>text/markdown</d:getcontenttype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>` +
				`<d:response><d:href>/nc/remote.php/dav/files/alice%20smith/Notes/ok.md</d:href><d:propstat><d:prop><d:displayname>ok.md</d:displayname><d:getcontenttype>text/markdown</d:getcontenttype><d:getcontentlength>5</d:getcontentlength><oc:fileid>7</oc:fileid></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat><d:propstat><d:prop><d:displayname/><d:getcontenttype/><d:getcontentlength/></d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat></d:response>` +
				`</d:multistatus>`))
		case "PROPFIND":
			sawDepth = r.Header.Get("Depth")
			w.WriteHeader(http.StatusMultiStatus)
			switch {
			case strings.HasSuffix(r.URL.Path, "/Folder"):
				_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/nc/remote.php/dav/files/alice%20smith/Folder</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype><d:getcontenttype>text/plain</d:getcontenttype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`))
			case strings.HasSuffix(r.URL.Path, "/only404.md"):
				_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/nc/remote.php/dav/files/alice%20smith/only404.md</d:href><d:propstat><d:prop><d:getcontenttype>text/markdown</d:getcontenttype></d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat></d:response></d:multistatus>`))
			default:
				_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/nc/remote.php/dav/files/alice%20smith/Notes/ok.md</d:href><d:propstat><d:prop><d:displayname>ok.md</d:displayname><d:getcontenttype>text/markdown</d:getcontenttype><d:getcontentlength>5</d:getcontentlength></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat><d:propstat><d:prop><d:displayname/><d:getcontenttype/><d:getcontentlength/></d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat></d:response></d:multistatus>`))
			}
		case http.MethodGet:
			w.Header().Set("Content-Type", "text/markdown")
			_, _ = w.Write([]byte("hello"))
		}
	}))
	defer srv.Close()

	c := newClient(srv.URL+"/nc", "alice smith", "pass")
	files, err := c.search(t.Context(), "alice smith", "ok")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if !strings.Contains(sawScope, "<d:href>/files/alice%20smith</d:href>") {
		t.Fatalf("search scope did not path-escape username space: %s", sawScope)
	}
	if len(files) != 1 || files[0].Href != "/remote.php/dav/files/alice smith/Notes/ok.md" || files[0].DisplayName != "ok.md" || files[0].ContentType != "text/markdown" {
		t.Fatalf("unexpected search files: %+v", files)
	}

	// Collection in PROPFIND rejected; 404-only propstat rejected; 200+404 propstat succeeds with Depth: 0.
	if _, _, err := c.file(t.Context(), "alice smith", "Folder"); err == nil {
		t.Fatal("PROPFIND collection was treated as file")
	}
	if sawDepth != "0" {
		t.Fatalf("PROPFIND Depth header = %q, want 0", sawDepth)
	}
	if _, _, err := c.file(t.Context(), "alice smith", "only404.md"); err == nil {
		t.Fatal("404-only propstat was treated as valid file")
	}
	item, text, err := c.file(t.Context(), "alice smith", "Notes/ok.md")
	if err != nil || string(text) != "hello" || item.DisplayName != "ok.md" || item.ContentType != "text/markdown" {
		t.Fatalf("200+404 propstat file = (%+v, %q, %v)", item, string(text), err)
	}

	// XML directives, deep nesting, negative length, and invalid root rejected.
	deep := strings.Repeat("<a>", maxXMLDepth+2) + strings.Repeat("</a>", maxXMLDepth+2)
	for i, badXML := range []string{
		`<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY x "y">]><d:multistatus xmlns:d="DAV:"/>`,
		`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">` + deep + `</d:multistatus>`,
		`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:propstat><d:prop><d:getcontentlength>-1</d:getcontentlength></d:prop></d:propstat></d:response></d:multistatus>`,
		`<?xml version="1.0"?><other/>`,
	} {
		if _, err := decodeMultistatus([]byte(badXML)); err == nil {
			t.Fatalf("badXML %d accepted", i)
		}
	}

	// Path & query BiDi / Unicode separator rejection.
	for _, badPath := range []string{"Notes/r\u202egnp.md", "Notes/a\u2028b.md", "Notes/a\u2029b.md", "Notes/a\u0085b.md", "Notes/a\xff.md"} {
		if validRemotePath(badPath) {
			t.Errorf("validRemotePath(%q) = true, want false", badPath)
		}
	}
	for _, badQuery := range []string{"a\x01b", "a\x1bb", "a\x7fb", "a\u202eb", "a\u0085b", "a\xffb", "a%b"} {
		if _, err := validQuery(badQuery); err == nil {
			t.Errorf("validQuery(%q) succeeded, want error", badQuery)
		}
	}

	// nextcloud_search tool enforces 50-result cap and sanitizes untrusted metadata newlines/BiDi.
	entries := make([]fileEntry, 70)
	for i := range entries {
		entries[i] = fileEntry{
			Href:          fmt.Sprintf("/remote.php/dav/files/reader/Notes/f-%02d.md", i),
			DisplayName:   fmt.Sprintf("f-%02d.md\n- File /fake\u202e", i),
			ContentType:   "text/markdown\nforged",
			ContentLength: 10,
			LastModified:  "Mon\nforged",
			FileID:        int64(i + 1),
		}
	}
	manySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		data, _ := xml.Marshal(multistatus{Responses: entries})
		_, _ = w.Write(data)
	}))
	defer manySrv.Close()
	a := &app{client: newClient(manySrv.URL, testUsername, testPassword), receipts: newWriteStore("")}
	out, err := a.callTool(t.Context(), "nextcloud_search", []byte(`{"query":"f"}`))
	if err != nil {
		t.Fatalf("search tool: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != maxSearchToolResults {
		t.Fatalf("search tool returned %d lines, want %d", len(lines), maxSearchToolResults)
	}
	if strings.Contains(out, "\u202e") || strings.Contains(out, "\n- File /fake") {
		t.Fatalf("search output was not sanitized: %s", out)
	}
}

func TestStrictJSONDecodingAndApprovalSummary(t *testing.T) {
	f := newFakeNextcloud(t)
	a := f.app()

	for _, badArgs := range []string{
		`{"path":"Notes/a.md","text":"ok"}}`,
		`{"path":"Notes/a.md","text":"ok"}]`,
		`{"path":"Notes/a.md","text":"ok"}{"path":"Notes/b.md","text":"ok"}`,
		`{"path":"Notes/a.md","path":"Notes/b.md","text":"ok"}`,
		`{"path":"Notes/a.md","Path":"Notes/b.md","text":"ok"}`,
		`{"PATH":"Notes/a.md","text":"ok"}`,
		`[]`,
		`{"path":"Notes/a.md","text":"` + strings.Repeat("a", maxArgsBytes) + `"}`,
	} {
		if _, err := describeAction("nextcloud_create_note", []byte(badArgs)); err == nil {
			t.Errorf("describeAction accepted bad JSON %s", badArgs[:min(len(badArgs), 80)])
		}
		if _, err := a.doAction(t.Context(), "strict-1", "nextcloud_create_note", []byte(badArgs)); err == nil {
			t.Errorf("doAction accepted bad JSON %s", badArgs[:min(len(badArgs), 80)])
		}
	}

	// Cross-tool unknown fields rejected.
	if _, err := a.callTool(t.Context(), "nextcloud_search", []byte(`{"query":"reading","path":"Notes/reading.md"}`)); err == nil {
		t.Fatal("nextcloud_search accepted unknown path field")
	}
	if _, err := a.callTool(t.Context(), "nextcloud_read_file", []byte(`{"path":"Notes/reading.md","query":"reading"}`)); err == nil {
		t.Fatal("nextcloud_read_file accepted unknown query field")
	}
	if _, err := a.callTool(t.Context(), "nextcloud_search", []byte(`{"QUERY":"reading"}`)); err == nil {
		t.Fatal("nextcloud_search accepted uppercase QUERY key")
	}

	// Connector envelope rejects duplicate/case-shadowed keys while allowing forward-compatible unknown fields.
	for _, badEnv := range []string{
		`{"name":"nextcloud_search","name":"other","args":{"query":"reading"}}`,
		`{"name":"nextcloud_search","Name":"other","args":{"query":"reading"}}`,
		`{"REQUEST_ID":"r1","name":"nextcloud_create_note","args":{"path":"Notes/new-note.md","text":"hi"}}`,
		`{"name":"nextcloud_search","args":{"query":"reading"}}}`,
		`[]`,
	} {
		if _, err := a.connector(t.Context(), "tools.call", []byte(badEnv)); err == nil {
			t.Errorf("connector accepted malformed envelope %s", badEnv)
		}
	}
	if _, err := a.connector(t.Context(), "tools.call", []byte(`{"name":"nextcloud_search","args":{"query":"reading"},"track":"main","conversation_id":"conv_1"}`)); err != nil {
		t.Fatalf("connector rejected forward-compatible envelope: %v", err)
	}

	// Approval summary blocks BiDi and Unicode line separators in path and BiDi in text.
	for _, bad := range []string{
		`{"path":"Notes/report_\u202egnp.md","text":"ok"}`,
		`{"path":"Notes/a\u2028b.md","text":"ok"}`,
		`{"path":"Notes/ok.md","text":"hello \u202e world"}`,
	} {
		if _, err := describeAction("nextcloud_create_note", []byte(bad)); err == nil {
			t.Errorf("describeAction accepted spoofing input %s", bad)
		}
	}
}

func TestDeclarativeUIContractHardening(t *testing.T) {
	f := newFakeNextcloud(t)
	a := f.app()
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = s

	// Exact DraftID boundary: 118 bytes accepted and persists reloadable 128-byte request_id; 119 bytes rejected.
	okDraft := strings.Repeat("d", maxDraftIDBytes)
	overDraft := strings.Repeat("d", maxDraftIDBytes+1)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "create", DraftID: overDraft})}}); err == nil {
		t.Fatal("readState accepted DraftID exceeding maxDraftIDBytes")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-create",
		State: ext.EncodeState(pageState{Mode: "review-create", DraftID: okDraft, Path: "Notes/new-note.md", Text: "ok"}),
	}}); err != nil {
		t.Fatalf("confirm-create at exact maxDraftIDBytes failed: %v", err)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("reload after exact maxDraftIDBytes confirm failed: %v", err)
	}

	// Render rejects >16 KiB encoded state and strict-decodes state JSON.
	hugeState := ext.EncodeState(pageState{Mode: "review-create", DraftID: "d1", Path: "Notes/a.md", Text: strings.Repeat(`"`, 10000)})
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: hugeState}}); err == nil {
		t.Fatal("render accepted state exceeding wire.StateMost")
	}
	for _, badState := range []string{
		`{"m":"create","m":"detail"}`,
		`{"m":"create","M":"detail"}`,
		`{"M":"create"}`,
		`{"m":"create","unknown":"x"}`,
		`{"m":"create"}}`,
		`{"m":"detail","p":"../secret"}`,
		`{"q":"bad%query"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: badState}}); err == nil {
			t.Errorf("readState accepted %s", badState)
		}
	}

	// review-create without valid DraftID rejected in both action and page render.
	if _, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "review-create", Path: "Notes/a.md", Text: "ok"}); err == nil {
		t.Fatal("page(review-create) accepted empty DraftID")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create",
		State:  ext.EncodeState(pageState{Mode: "create"}),
		Values: map[string]string{"path": "Notes/a.md", "text": "ok"},
	}}); err == nil {
		t.Fatal("action(review-create) accepted empty DraftID")
	}

	// Mode switches clear unrelated draft fields and reject unsafe search queries.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "search",
		Values: map[string]string{"q": "bad%query"},
	}}); err == nil {
		t.Fatal("action(search) accepted wildcard query")
	}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "search",
		State:  ext.EncodeState(pageState{Mode: "create", DraftID: "d1", Path: "Notes/a.md", Text: "secret draft"}),
		Values: map[string]string{"q": "reading"},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("search from create: %v", err)
	}
	if strings.Contains(res.View.State, "secret draft") || strings.Contains(res.View.State, "d1") {
		t.Fatalf("search action leaked draft fields into state: %s", res.View.State)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("search view CheckView: %v", err)
	}

	// Untrusted metadata/body BiDi & negative fileSize sanitization + clipText(0).
	if got := fileSize(-5); got != "0 B" {
		t.Fatalf("fileSize(-5) = %q, want 0 B", got)
	}
	if got := clipText("abc", 0); got != "" {
		t.Fatalf("clipText(abc, 0) = %q, want empty", got)
	}
	dv := detailView(
		&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "detail", Path: "Notes/reading.md"},
		fileEntry{DisplayName: "\u202e\n", ContentType: "text/plain\u202e", ContentLength: -10, LastModified: "Mon\nTue"},
		[]byte("line1\x00\u202e\r\nline2\xff"),
	)
	if err := wire.CheckView(dv); err != nil {
		t.Fatalf("sanitized detailView CheckView: %v", err)
	}
	if dv.Title != "reading.md" || strings.Contains(dv.Sections[0].Items[0].Text, "\u202e") || strings.Contains(dv.Sections[1].Items[0].Text, "\u202e") {
		t.Fatalf("detailView did not sanitize untrusted metadata/body: title=%q meta=%q body=%q", dv.Title, dv.Sections[0].Items[0].Text, dv.Sections[1].Items[0].Text)
	}
}
