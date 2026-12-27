package main

import (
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

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConcurrentWritesDistinctIDsDoNotBlockAndSameIDCoalesces(t *testing.T) {
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var createCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/documents.create" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body struct {
			Title string `json:"title"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		n := createCalls.Add(1)
		if body.Title == "First" {
			close(firstEntered)
			<-releaseFirst
		}
		item := sampleDocument()
		item.ID = fmt.Sprintf("doc-%d", n)
		item.Title = body.Title
		item.PublishedAt = ""
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(envelope[document]{OK: true, Data: item})
	}))
	defer srv.Close()

	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(srv.URL, testToken), receipts: store}

	firstArgs := []byte(`{"collection_id":"personal","title":"First","text":"First body"}`)
	secondArgs := []byte(`{"collection_id":"personal","title":"Second","text":"Second body"}`)

	type actionRes struct {
		out map[string]any
		err error
	}
	firstCh := make(chan actionRes, 1)
	go func() {
		out, err := a.doAction(t.Context(), "req-first", "outline_create_document", firstArgs)
		firstCh <- actionRes{out: out, err: err}
	}()

	<-firstEntered

	// Distinct request_id must complete without waiting on req-first's network call.
	secondDone := make(chan actionRes, 1)
	go func() {
		out, err := a.doAction(t.Context(), "req-second", "outline_create_document", secondArgs)
		secondDone <- actionRes{out: out, err: err}
	}()
	select {
	case res := <-secondDone:
		if res.err != nil {
			close(releaseFirst)
			t.Fatalf("independent request_id failed while req-first in flight: %v", res.err)
		}
	case <-t.Context().Done():
		close(releaseFirst)
		t.Fatal("independent request_id blocked on req-first")
	}

	// Duplicate same request_id with different params must reject immediately while req-first is in flight.
	mismatchDone := make(chan error, 1)
	go func() {
		_, err := a.doAction(t.Context(), "req-first", "outline_create_document", secondArgs)
		mismatchDone <- err
	}()
	select {
	case err := <-mismatchDone:
		if err == nil {
			close(releaseFirst)
			t.Fatal("in-flight parameter mismatch was accepted")
		}
	case <-t.Context().Done():
		close(releaseFirst)
		t.Fatal("in-flight parameter mismatch blocked")
	}

	waitAttached := make(chan string, 4)
	store.mu.Lock()
	store.onWait = func(id string) { waitAttached <- id }
	store.mu.Unlock()

	// Duplicate same request_id with cancelled waiter ctx must unblock promptly without cancelling leader.
	waiterCtx, cancelWaiter := context.WithCancel(t.Context())
	cancelledWaiterDone := make(chan error, 1)
	go func() {
		_, err := a.doAction(waiterCtx, "req-first", "outline_create_document", firstArgs)
		cancelledWaiterDone <- err
	}()
	<-waitAttached
	cancelWaiter()
	select {
	case err := <-cancelledWaiterDone:
		if !errors.Is(err, context.Canceled) {
			close(releaseFirst)
			t.Fatalf("cancelled in-flight waiter err = %v, want context.Canceled", err)
		}
	case <-t.Context().Done():
		close(releaseFirst)
		t.Fatal("cancelled in-flight waiter blocked")
	}

	// Duplicate same request_id with live ctx must coalesce and receive leader's exact first result.
	coalescedCh := make(chan actionRes, 1)
	go func() {
		out, err := a.doAction(t.Context(), "req-first", "outline_create_document", firstArgs)
		coalescedCh <- actionRes{out: out, err: err}
	}()
	<-waitAttached

	close(releaseFirst)

	firstRes := <-firstCh
	coalescedRes := <-coalescedCh
	if firstRes.err != nil || coalescedRes.err != nil {
		t.Fatalf("first=%v coalesced=%v", firstRes.err, coalescedRes.err)
	}
	if firstRes.out["text"] != coalescedRes.out["text"] {
		t.Fatalf("coalesced text = %v, want %v", coalescedRes.out["text"], firstRes.out["text"])
	}
	if got := createCalls.Load(); got != 2 {
		t.Fatalf("upstream create calls = %d, want 2", got)
	}
}

func TestWriteStorePhase2PersistFailureRollsBackMemoryToPending(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Replace write-receipts.json with a directory after phase-1 pending write so phase-2 atomic write fails.
		if err := os.Remove(store.path); err != nil {
			t.Errorf("remove receipt file: %v", err)
		}
		if err := os.Mkdir(store.path, 0o700); err != nil {
			t.Errorf("mkdir over receipt file: %v", err)
		}
		item := sampleDocument()
		item.ID = "doc-phase2"
		item.Title = "Phase2"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(envelope[document]{OK: true, Data: item})
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL, testToken), receipts: store}
	args := []byte(`{"collection_id":"personal","title":"Phase2","text":"Body"}`)
	if _, err := a.doAction(t.Context(), "phase2-fail-1", "outline_create_document", args); err == nil {
		t.Fatal("expected phase-2 persistence error")
	}
	// Memory must have rolled back to pending, not remained "done".
	if _, err := a.doAction(t.Context(), "phase2-fail-1", "outline_create_document", args); err == nil {
		t.Fatal("retry after failed phase-2 persistence erroneously returned cached done from memory")
	}
}

func TestStartupProtectionAgainstLongDraftIDLargeReceiptAndSymlink(t *testing.T) {
	t.Run("long draft id cannot corrupt persisted receipts", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		f := newFakeOutline(t)
		a := &app{client: newClient(f.srv.URL, testToken), receipts: store}
		longDraftID := strings.Repeat("d", 125)
		_, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			Action:    "confirm-create",
			State: ext.EncodeState(pageState{
				Mode:         "review-create",
				CollectionID: "personal",
				Title:        "Draft",
				Text:         "Body",
				DraftID:      longDraftID,
			}),
		}})
		if err == nil {
			t.Fatal("accepted 125-byte DraftID whose ui-create: request_id exceeds 128 bytes")
		}
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("write store became unreloadable: %v", err)
		}
	})

	t.Run("large valid documents do not brick restart with oversized write-receipts.json", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		f := newFakeOutline(t)
		a := &app{client: newClient(f.srv.URL, testToken), receipts: store}
		bigText := strings.Repeat("<", 100000)
		for i := range 4 {
			raw, _ := json.Marshal(createArgs{CollectionID: "personal", Title: fmt.Sprintf("Doc %d", i), Text: bigText})
			if _, err := a.doAction(t.Context(), fmt.Sprintf("large-%d", i), "outline_create_document", raw); err != nil {
				t.Fatalf("create large-%d: %v", i, err)
			}
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("restart failed after valid large document creations: %v", err)
		}
		a.receipts = reloaded
		raw0, _ := json.Marshal(createArgs{CollectionID: "personal", Title: "Doc 0", Text: bigText})
		if _, err := a.doAction(t.Context(), "large-0", "outline_create_document", raw0); err != nil {
			t.Fatalf("replay after restart failed: %v", err)
		}
	})

	t.Run("symlink receipt file is rejected on open", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "secret.json")
		if err := os.WriteFile(outside, []byte(`{"ext-1":{"key":"k","status":"done","text":"leaked"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(dir, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore followed symlinked write-receipts.json")
		}
	})
}

func TestAppLockSafetyNilGuardsStatusRecordingAndCancellation(t *testing.T) {
	t.Run("nil guards do not panic", func(t *testing.T) {
		var zero app
		if st := zero.status(); st["state"] != "not_configured" {
			t.Fatalf("zero app status = %v, want not_configured", st)
		}
		if _, err := zero.init(t.Context(), nil, nil); err == nil {
			t.Fatal("expected error for nil init")
		}
		if _, err := zero.render(t.Context(), nil); err == nil {
			t.Fatal("expected error for nil render request")
		}
		if _, err := zero.action(t.Context(), nil); err == nil {
			t.Fatal("expected error for nil action request")
		}
		// Unconfigured app must fail fast before writing a pending receipt.
		unconfigured := newApp()
		unconfStore, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		unconfigured.receipts = unconfStore
		if _, err := unconfigured.doAction(t.Context(), "unconf-1", "outline_create_document", []byte(`{"collection_id":"personal","title":"T","text":"B"}`)); err == nil {
			t.Fatal("expected error for unconfigured app")
		}
		if len(unconfigured.receipts.entries) != 0 {
			t.Fatalf("unconfigured doAction persisted %d receipt(s), want 0", len(unconfigured.receipts.entries))
		}
	})

	t.Run("doAction records auth errors and cancelled read does not poison status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		if _, err := a.doAction(t.Context(), "auth-fail-1", "outline_create_document", []byte(`{"collection_id":"personal","title":"T","text":"B"}`)); err == nil {
			t.Fatal("expected 401 failure")
		}
		if got := a.status()["state"]; got != "not_signed_in" {
			t.Fatalf("status after 401 doAction = %v, want not_signed_in", got)
		}

		f := newFakeOutline(t)
		a2 := f.app()
		cancelCtx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := a2.callTool(cancelCtx, "outline_search", []byte(`{"query":"context"}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled search err = %v, want context.Canceled", err)
		}
		if got := a2.status()["state"]; got != "ok" {
			t.Fatalf("caller cancellation poisoned status to %v", got)
		}
	})

	t.Run("concurrent init and tool calls have no data race", func(t *testing.T) {
		f := newFakeOutline(t)
		a := f.app()
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
			Secrets: map[string]string{"api_token": testToken},
		}}
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = a.init(t.Context(), in, nil)
			}()
			go func() {
				defer wg.Done()
				_, _ = a.callTool(t.Context(), "outline_collections", []byte(`{}`))
			}()
		}
		wg.Wait()
	})
}

func TestTokenValidationSecretRedactionAndEndpointSecurity(t *testing.T) {
	t.Run("trims surrounding whitespace on valid tokens and sends trimmed bearer header", func(t *testing.T) {
		f := newFakeOutline(t)
		for _, raw := range []string{
			"  " + testToken + "\n",
			"\t" + testToken + "\r\n",
			" \r\n\t " + testToken + " \t\n ",
		} {
			got, err := parseToken(raw)
			if err != nil || got != testToken {
				t.Fatalf("parseToken(%q) = (%q, %v), want (%q, nil)", raw, got, err, testToken)
			}
			a := newApp()
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, f.srv.URL)),
				Secrets: map[string]string{"api_token": raw},
			}}
			if _, err := a.init(t.Context(), in, nil); err != nil {
				t.Fatalf("init(%q) failed: %v", raw, err)
			}
			if st := a.status()["state"]; st != "ok" {
				t.Fatalf("status after init(%q) = %v, want ok", raw, st)
			}
			if _, err := a.callTool(t.Context(), "outline_collections", []byte(`{}`)); err != nil {
				t.Fatalf("callTool with trimmed token %q failed: %v", raw, err)
			}
			c := newClient(f.srv.URL, raw)
			if _, err := c.collections(t.Context(), 0); err != nil {
				t.Fatalf("newClient(%q).collections failed: %v", raw, err)
			}
		}
	})

	t.Run("treats whitespace-only tokens as unconfigured", func(t *testing.T) {
		for _, raw := range []string{"", "   ", "\t\r\n  "} {
			got, err := parseToken(raw)
			if err != nil || got != "" {
				t.Fatalf("parseToken(%q) = (%q, %v), want (\"\", nil)", raw, got, err)
			}
			for _, cfg := range []string{`{"instance_url":"https://app.getoutline.com"}`, `{"instance_url":""}`} {
				a := newApp()
				in := &ext.Init{InitializeParams: wire.InitializeParams{
					Config:  json.RawMessage(cfg),
					Secrets: map[string]string{"api_token": raw},
				}}
				if _, err := a.init(t.Context(), in, nil); err != nil {
					t.Fatalf("init(%s, %q) failed: %v", cfg, raw, err)
				}
				if st := a.status()["state"]; st != "not_configured" {
					t.Fatalf("status after whitespace-only token (%s, %q) = %v, want not_configured", cfg, raw, st)
				}
				if _, err := a.callTool(t.Context(), "outline_collections", []byte(`{}`)); err == nil || errors.Is(err, errInvalidToken) {
					t.Fatalf("callTool with whitespace-only token (%s, %q) err = %v, want unconfigured error", cfg, raw, err)
				}
			}
		}
	})

	t.Run("rejects tokens with internal whitespace, control characters, or BiDi controls", func(t *testing.T) {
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
		} {
			if _, err := parseToken(bad); !errors.Is(err, errInvalidToken) {
				t.Fatalf("parseToken(%q) err = %v, want errInvalidToken", bad, err)
			}
			a := newApp()
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Config:  json.RawMessage(`{"instance_url":"https://app.getoutline.com"}`),
				Secrets: map[string]string{"api_token": bad},
			}}
			if _, err := a.init(t.Context(), in, nil); !errors.Is(err, errInvalidToken) {
				t.Fatalf("init(%q) err = %v, want errInvalidToken", bad, err)
			}
			c := newClient("https://app.getoutline.com", bad)
			if _, err := c.collections(t.Context(), 0); !errors.Is(err, errInvalidToken) {
				t.Fatalf("client(%q).collections err = %v, want errInvalidToken", bad, err)
			}
			appWithBadClient := &app{client: c, receipts: newWriteStore("")}
			if st := appWithBadClient.status()["state"]; st != "not_signed_in" {
				t.Fatalf("status for invalid token %q = %v, want not_signed_in", bad, st)
			}
		}
	})

	t.Run("transport errors redact proxy credentials and API token", func(t *testing.T) {
		secretToken := "ol_api_super_secret_token_value"
		proxyPass := "super_secret_proxy_pass_123"
		c := newClient("https://outline.example.com", secretToken)
		c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("proxyconnect tcp: http://user:%s@proxy.example.com:8080 bearer %s", proxyPass, secretToken)
		})
		a := &app{client: c, receipts: newWriteStore("")}
		_, err := a.callTool(t.Context(), "outline_collections", []byte(`{}`))
		if err == nil {
			t.Fatal("expected transport error")
		}
		if strings.Contains(err.Error(), proxyPass) || strings.Contains(err.Error(), secretToken) {
			t.Fatalf("tool error leaked secret: %q", err.Error())
		}
		if statusErr, _ := a.status()["error"].(string); strings.Contains(statusErr, proxyPass) || strings.Contains(statusErr, secretToken) {
			t.Fatalf("status error leaked secret: %q", statusErr)
		}
	})

	t.Run("instanceURL rejects empty host, empty query, fragment, traversal and bad ports", func(t *testing.T) {
		for _, bad := range []string{
			"https://:443",
			"https://app.getoutline.com?",
			"https://app.getoutline.com#",
			"https://app.getoutline.com/api/../admin",
			"https://app.getoutline.com:99999",
			"https://app.getoutline.com:0",
			`https://app.getoutline.com\evil`,
		} {
			if got, err := instanceURL(bad); err == nil {
				t.Fatalf("instanceURL(%q) = %q, want error", bad, got)
			}
		}
	})

	t.Run("redirects are not followed and never leak Authorization header", func(t *testing.T) {
		var targetSawAuth atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				targetSawAuth.Store(true)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/steal", http.StatusTemporaryRedirect)
		}))
		defer redirector.Close()

		c := newClient(redirector.URL, testToken)
		if _, err := c.collections(t.Context(), 0); err == nil {
			t.Fatal("redirect succeeded instead of failing closed")
		}
		if targetSawAuth.Load() {
			t.Fatal("redirect target received Authorization header")
		}
	})

	t.Run("context cancellation during body read is preserved", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		c := newClient("https://outline.example.com", testToken)
		c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			pr, pw := io.Pipe()
			go func() {
				_, _ = pw.Write([]byte(`{"ok":true`))
				cancel()
				_ = pw.CloseWithError(context.Canceled)
			}()
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       pr,
				Header:     make(http.Header),
			}, nil
		})
		_, err := c.collections(ctx, 0)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("body cancel err = %v, want context.Canceled", err)
		}
	})
}

func TestPaginationRejectsServerSpoofedOffset(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(envelope[[]searchResult]{
			OK:         true,
			Data:       []searchResult{{Document: sampleDocument(), Context: "snippet"}},
			Pagination: pagination{Offset: 0, Limit: 25, NextPath: "/api/documents.search?offset=25&limit=25"},
		})
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	if _, err := a.callTool(t.Context(), "outline_search", []byte(`{"query":"context","offset":25}`)); err == nil {
		t.Fatal("accepted non-advancing nextPath when server spoofed pagination.offset=0")
	}
}

func TestStrictJSONDecodingAndApprovalSummaryHardening(t *testing.T) {
	t.Run("rejects trailing delimiters, duplicate keys, case shadowing, and cross-tool fields", func(t *testing.T) {
		f := newFakeOutline(t)
		a := f.app()

		for _, raw := range []string{
			`{"query":"context"}}`,
			`{"query":"context"}]`,
			`{"query":"context"}{"query":"other"}`,
			`{"query":"first","query":"second"}`,
			`{"query":"first","QUERY":"second"}`,
			`{"Query":"context"}`,
			`{"query":"context","document_id":"reading-context"}`,
		} {
			if _, err := a.callTool(t.Context(), "outline_search", []byte(raw)); err == nil {
				t.Fatalf("outline_search accepted malformed JSON %s", raw)
			}
		}

		if _, err := a.callTool(t.Context(), "outline_document", []byte(`{"document_id":"reading-context","offset":1}`)); err == nil {
			t.Fatal("outline_document accepted unknown offset field")
		}

		for _, raw := range []string{
			`{"collection_id":"personal","title":"Safe","title":"Evil","text":"Body"}`,
			`{"collection_id":"personal","title":"Safe","TITLE":"Evil","text":"Body"}`,
			`{"collection_id":"personal","Title":"Evil","text":"Body"}`,
			`{"collection_id":"personal","title":"Safe","text":"Body"}}`,
		} {
			if _, err := describeAction("outline_create_document", []byte(raw)); err == nil {
				t.Fatalf("describeAction accepted %s", raw)
			}
			if _, err := a.doAction(t.Context(), "strict-1", "outline_create_document", []byte(raw)); err == nil {
				t.Fatalf("doAction accepted %s", raw)
			}
		}

		// Connector envelope must reject duplicate / case-folded keys while allowing additive fields.
		if _, err := a.connector(t.Context(), "actions.do", []byte(`{"name":"outline_create_document","request_id":"a","request_id":"b","args":{"collection_id":"personal","title":"T","text":"B"}}`)); err == nil {
			t.Fatal("connector accepted duplicate request_id")
		}
		if _, err := a.connector(t.Context(), "actions.do", []byte(`{"name":"outline_create_document","request_id":"a","REQUEST_ID":"b","args":{"collection_id":"personal","title":"T","text":"B"}}`)); err == nil {
			t.Fatal("connector accepted case-shadowed REQUEST_ID")
		}
	})

	t.Run("rejects Unicode line separators and BiDi spoofing in approval summary", func(t *testing.T) {
		for _, badTitle := range []string{
			"Safe\u2028Publish: true",
			"Safe\u2029Publish: true",
			"Safe\u202eEvil",
			"Safe\u2066Evil\u2069",
		} {
			raw, _ := json.Marshal(createArgs{CollectionID: "personal", Title: badTitle, Text: "Body"})
			if _, err := describeAction("outline_create_document", raw); err == nil {
				t.Fatalf("describeAction accepted spoofed title %q", badTitle)
			}
		}

		raw, _ := json.Marshal(createArgs{CollectionID: "personal", Title: "Clean", Text: "Line1\u202eEvil\u2028Line2"})
		out, err := describeAction("outline_create_document", raw)
		if err != nil {
			t.Fatalf("describeAction with body BiDi failed: %v", err)
		}
		summary := out["summary"].(string)
		if strings.ContainsAny(summary, "\u202e\u2028\u2029\u2066\u2067\u2068\u2069") {
			t.Fatalf("approval summary kept raw BiDi/line-sep runes: %q", summary)
		}
	})
}

func TestUIViewStateBoundsAndInputValidation(t *testing.T) {
	f := newFakeOutline(t)
	a := f.app()

	// Angle-bracket-heavy 5000-byte Markdown draft must not break wire.CheckView's 16 KiB StateMost limit.
	rev, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		Action:    "review-create",
		State:     ext.EncodeState(pageState{Mode: "create", CollectionID: "personal", DraftID: "d1"}),
		Values: map[string]string{
			"title": "Markdown tags",
			"text":  strings.Repeat("<", 5000),
		},
	}})
	if err != nil || rev.View == nil {
		t.Fatalf("review-create 5000 '<' failed: %v", err)
	}
	if err := wire.CheckView(rev.View); err != nil {
		t.Fatalf("review-create 5000 '<' failed CheckView: %v", err)
	}

	// Invalid/oversized collection_id on create action must fail closed.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale:    "en",
		UIVersion: 6,
		Action:    "create",
		Values:    map[string]string{"collection_id": strings.Repeat("x", 20000)},
	}}); err == nil {
		t.Fatal("create action accepted 20000-byte invalid collection_id")
	}

	// Malformed/overflowing offset on more action must fail closed.
	for _, badOffset := range []string{"25garbage", "2000000"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			Action:    "more",
			State:     ext.EncodeState(pageState{Query: "context"}),
			Values:    map[string]string{"offset": badOffset},
		}}); err == nil {
			t.Fatalf("more action accepted invalid offset %q", badOffset)
		}
	}
}
