package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func initPinboardForServer(t *testing.T, a *app, dir, srvURL, token string) {
	t.Helper()
	if _, err := a.init(context.Background(), auditInitParams(dir, token), nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	a.mu.Lock()
	a.client.base = srvURL
	a.mu.Unlock()
}

func TestReinitPreservesWriteStoreInFlightAndReceipts(t *testing.T) {
	t.Run("disk-backed reinit keeps singleflight and prevents receipt clobber", func(t *testing.T) {
		var slowEntered atomic.Bool
		enteredCh := make(chan struct{})
		releaseSlow := make(chan struct{})
		var adds atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("auth_token") != testToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			adds.Add(1)
			if r.URL.Query().Get("url") == "https://example.com/slow" && slowEntered.CompareAndSwap(false, true) {
				close(enteredCh)
				<-releaseSlow
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"result_code":"done"}`)
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		a := newApp()
		initPinboardForServer(t, a, dir, srv.URL, testToken)

		type resErr struct {
			out map[string]any
			err error
		}
		slowCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(context.Background(), "req-slow", "pinboard_add",
				[]byte(`{"url":"https://example.com/slow","title":"Slow"}`))
			slowCh <- resErr{out, err}
		}()

		select {
		case <-enteredCh:
		case <-time.After(3 * time.Second):
			t.Fatal("slow add did not reach upstream")
		}

		// Hot re-init on the same DataDir while req-slow is still in flight.
		initPinboardForServer(t, a, dir, srv.URL, testToken)

		retryCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(context.Background(), "req-slow", "pinboard_add",
				[]byte(`{"url":"https://example.com/slow","title":"Slow"}`))
			retryCh <- resErr{out, err}
		}()

		otherOut, err := a.doAction(context.Background(), "req-other", "pinboard_add",
			[]byte(`{"url":"https://example.com/other","title":"Other"}`))
		if err != nil {
			close(releaseSlow)
			t.Fatalf("req-other: %v", err)
		}

		close(releaseSlow)
		slowRes := <-slowCh
		retryRes := <-retryCh
		if slowRes.err != nil {
			t.Fatalf("req-slow failed: %v", slowRes.err)
		}
		if retryRes.err != nil {
			t.Fatalf("coalesced retry after re-init failed: %v", retryRes.err)
		}
		if retryRes.out["text"] != slowRes.out["text"] {
			t.Fatalf("retry text %v != leader %v", retryRes.out["text"], slowRes.out["text"])
		}
		if adds.Load() != 2 {
			t.Fatalf("upstream add count = %d, want 2", adds.Load())
		}

		diskStore, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore: %v", err)
		}
		if got, ok := diskStore.entries["req-slow"]; !ok || got.Status != "done" || got.Text != slowRes.out["text"] {
			t.Fatalf("disk req-slow = (%+v, %v)", got, ok)
		}
		if got, ok := diskStore.entries["req-other"]; !ok || got.Status != "done" || got.Text != otherOut["text"] {
			t.Fatalf("disk req-other clobbered = (%+v, %v)", got, ok)
		}
	})

	t.Run("in-memory reinit keeps idempotency receipts", func(t *testing.T) {
		var adds atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			adds.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"result_code":"done"}`)
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		initPinboardForServer(t, a, "", srv.URL, testToken)
		args := []byte(`{"url":"https://example.com/mem","title":"Mem"}`)
		first, err := a.doAction(context.Background(), "req-mem", "pinboard_add", args)
		if err != nil {
			t.Fatalf("first add: %v", err)
		}

		initPinboardForServer(t, a, "", srv.URL, testToken)
		second, err := a.doAction(context.Background(), "req-mem", "pinboard_add", args)
		if err != nil {
			t.Fatalf("replay after re-init: %v", err)
		}
		if second["text"] != first["text"] || adds.Load() != 1 {
			t.Fatalf("adds=%d first=%v second=%v", adds.Load(), first["text"], second["text"])
		}
	})
}

func TestRedactNetworkErrorQuotedAuthStandaloneSchemesAndAmbientProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.corp:8080")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")

	token := "alice:tok/with+special=chars"
	raw := strings.Join([]string{
		"proxy failed user=envuser",
		"decoded=p ss@word",
		"query=" + url.QueryEscape("p ss@word"),
		"path=" + url.PathEscape("p ss@word"),
		"raw=p%20ss%40word",
		`Authorization: "quoted-raw-secret"`,
		`Authorization: Basic "YWxpY2U6cEBzcw=="`,
		`Proxy-Authorization: Basic "cHJveHk6c2VjcmV0"`,
		`Bearer "quoted bearer secret"`,
		"Bearer standalone-bearer-secret",
		`Basic "c2Vjb25kOnNlY3JldA=="`,
		`X-API-Key: "header-secret-val"`,
	}, "; ")

	got := redactNetworkError(raw, token)
	for _, leaked := range []string{
		"envuser",
		"p ss@word",
		"p+ss%40word",
		"p%20ss@word",
		"p%20ss%40word",
		"quoted-raw-secret",
		"YWxpY2U6cEBzcw==",
		"cHJveHk6c2VjcmV0",
		"quoted bearer secret",
		"standalone-bearer-secret",
		"c2Vjb25kOnNlY3JldA==",
		"header-secret-val",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("secret fragment %q leaked in %q", leaked, got)
		}
	}
}

func TestCustomHTTPClientBlocksRedirectsAndNilClientSafe(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(target.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/tags/get", http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	c := newClient(origin.URL, testToken)
	c.http = &http.Client{Timeout: 5 * time.Second}
	_, err := c.tags(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("want HTTP 302 refusal, got %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target contacted %d times", targetHits.Load())
	}

	cNil := &client{base: origin.URL, token: testToken}
	_, err = cNil.tags(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("nil c.http want HTTP 302 refusal, got %v", err)
	}
}

func TestPinboardReinitAndRedactionRapidProperty(t *testing.T) {
	var (
		totalAdds       int
		totalReplays    int
		totalReinits    int
		totalRedactions int
	)

	rapid.Check(t, func(rt *rapid.T) {
		var (
			mu   sync.Mutex
			hits = map[string]int{}
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u := r.URL.Query().Get("url")
			mu.Lock()
			hits[u]++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"result_code":"done"}`)
		}))
		defer srv.Close()

		useDisk := rapid.Bool().Draw(rt, "useDisk")
		dir := ""
		if useDisk {
			dir = t.TempDir()
		}

		a := newApp()
		initPinboardForServer(t, a, dir, srv.URL, testToken)

		type rec struct {
			url  string
			text string
		}
		model := map[string]rec{}
		var reqIDs []string

		steps := rapid.IntRange(8, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // add bookmark
				reqID := fmt.Sprintf("pb-req-%d", step)
				itemURL := fmt.Sprintf("https://example.com/p/%d", step)
				raw := []byte(fmt.Sprintf(`{"url":%q,"title":"Title %d"}`, itemURL, step))
				out, err := a.doAction(context.Background(), reqID, "pinboard_add", raw)
				if err != nil {
					rt.Fatalf("add %s: %v", reqID, err)
				}
				model[reqID] = rec{url: itemURL, text: out["text"].(string)}
				reqIDs = append(reqIDs, reqID)
				totalAdds++

			case 1: // replay existing request_id
				if len(reqIDs) == 0 {
					continue
				}
				reqID := reqIDs[rapid.IntRange(0, len(reqIDs)-1).Draw(rt, "replayIdx")]
				want := model[reqID]
				// Match original step index from URL suffix for exact title parity.
				parts := strings.Split(want.url, "/")
				raw := []byte(fmt.Sprintf(`{"url":%q,"title":"Title %s"}`, want.url, parts[len(parts)-1]))
				out, err := a.doAction(context.Background(), reqID, "pinboard_add", raw)
				if err != nil {
					rt.Fatalf("replay %s: %v", reqID, err)
				}
				if out["text"] != want.text {
					rt.Fatalf("replay %s text=%v want %q", reqID, out["text"], want.text)
				}
				totalReplays++

			case 2: // hot re-init with same DataDir
				initPinboardForServer(t, a, dir, srv.URL, testToken)
				totalReinits++

			case 3: // redaction invariant with quoted headers + multi-byte prefix
				secret := rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "secret")
				sample := fmt.Sprintf("\u023a Authorization: Basic \"%s %s\" Bearer %s X-API-Key: \"%s\"", secret, secret, secret, secret)
				redacted := redactNetworkError(sample, "")
				if strings.Contains(redacted, secret) {
					rt.Fatalf("secret %q leaked in %q", secret, redacted)
				}
				totalRedactions++
			}
		}

		mu.Lock()
		for id, r := range model {
			if hits[r.url] != 1 {
				mu.Unlock()
				rt.Fatalf("request %s url %s executed %d times, want 1", id, r.url, hits[r.url])
			}
		}
		mu.Unlock()
	})

	if totalAdds == 0 || totalReplays == 0 || totalReinits == 0 || totalRedactions == 0 {
		t.Fatalf("anti-vacuity failed: adds=%d replays=%d reinits=%d redactions=%d",
			totalAdds, totalReplays, totalReinits, totalRedactions)
	}
}
