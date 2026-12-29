package main

import (
	"context"
	"encoding/json"
	"errors"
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

const itemID2 = "323e4567e89b42d3a456426614174000"

type jfRTFunc func(*http.Request) (*http.Response, error)

func (fn jfRTFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestReinitPreservesWriteStoreInFlightAndReceipts(t *testing.T) {
	t.Run("disk-backed reinit keeps singleflight and prevents receipt clobber", func(t *testing.T) {
		var slowEntered atomic.Bool
		enteredCh := make(chan struct{})
		releaseSlow := make(chan struct{})
		var favorites atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != `MediaBrowser Token="`+testToken+`"` {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/Users/Me" {
				_ = json.NewEncoder(w).Encode(user{ID: userID, Name: "Reader"})
				return
			}
			if strings.HasPrefix(r.URL.Path, "/UserFavoriteItems/") {
				favorites.Add(1)
				if r.URL.Path == "/UserFavoriteItems/"+itemID && slowEntered.CompareAndSwap(false, true) {
					close(enteredCh)
					<-releaseSlow
				}
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		a := newApp()
		if _, err := a.init(context.Background(), initParams(srv.URL, testToken, dir), nil); err != nil {
			t.Fatalf("init 1: %v", err)
		}

		type resErr struct {
			out map[string]any
			err error
		}
		slowCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(context.Background(), "req-slow", "jellyfin_set_favorite",
				[]byte(`{"item_id":"`+itemID+`","favorite":true}`))
			slowCh <- resErr{out, err}
		}()

		select {
		case <-enteredCh:
		case <-time.After(3 * time.Second):
			t.Fatal("slow favorite write did not reach upstream")
		}

		// Hot re-init on the same DataDir while req-slow is still in flight.
		if _, err := a.init(context.Background(), initParams(srv.URL, testToken, dir), nil); err != nil {
			close(releaseSlow)
			t.Fatalf("re-init: %v", err)
		}

		retryCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(context.Background(), "req-slow", "jellyfin_set_favorite",
				[]byte(`{"item_id":"`+itemID+`","favorite":true}`))
			retryCh <- resErr{out, err}
		}()

		otherOut, err := a.doAction(context.Background(), "req-other", "jellyfin_set_favorite",
			[]byte(`{"item_id":"`+itemID2+`","favorite":true}`))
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
		if favorites.Load() != 2 {
			t.Fatalf("upstream favorite calls = %d, want 2", favorites.Load())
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

	t.Run("in-memory and transient-error reinit preserve idempotency receipts", func(t *testing.T) {
		var favorites atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/Users/Me" {
				_ = json.NewEncoder(w).Encode(user{ID: userID, Name: "Reader"})
				return
			}
			favorites.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		if _, err := a.init(context.Background(), initParams(srv.URL, testToken, ""), nil); err != nil {
			t.Fatalf("init 1: %v", err)
		}
		args := []byte(`{"item_id":"` + itemID + `","favorite":true}`)
		first, err := a.doAction(context.Background(), "req-mem", "jellyfin_set_favorite", args)
		if err != nil {
			t.Fatalf("first favorite: %v", err)
		}

		// Transient bad URL followed by valid re-init must not wipe receipts.
		if _, err := a.init(context.Background(), initParams("http://remote.example.com", testToken, ""), nil); err == nil {
			t.Fatal("expected non-loopback http URL error")
		}
		if _, err := a.init(context.Background(), initParams(srv.URL, testToken, ""), nil); err != nil {
			t.Fatalf("re-init: %v", err)
		}

		second, err := a.doAction(context.Background(), "req-mem", "jellyfin_set_favorite", args)
		if err != nil {
			t.Fatalf("replay after re-init: %v", err)
		}
		if second["text"] != first["text"] || favorites.Load() != 1 {
			t.Fatalf("favorites=%d first=%v second=%v", favorites.Load(), first["text"], second["text"])
		}
	})
}

func TestRedactSecretsMediaBrowserQuotedStandaloneAndAmbientProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.corp:8080")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")

	token := "jf_tok/with+special=chars"
	c := newClient("https://jellyfin.example.com", token)
	c.doer = &http.Client{
		Timeout: 5 * time.Second,
		Transport: jfRTFunc(func(*http.Request) (*http.Response, error) {
			msg := strings.Join([]string{
				"proxy failed user=envuser",
				"decoded=p ss@word",
				"query=" + url.QueryEscape("p ss@word"),
				"path=" + url.PathEscape("p ss@word"),
				"raw=p%20ss%40word",
				`Authorization: MediaBrowser Token="jf-other-secret-token"`,
				`Authorization: Basic "YWxpY2U6cEBzcw=="`,
				`Proxy-Authorization: Basic "cHJveHk6c2VjcmV0"`,
				`X-Emby-Token: "quoted-emby-secret"`,
				`X-MediaBrowser-Token: "quoted-mb-secret"`,
				"Bearer standalone-bearer-secret",
				`Basic "c2Vjb25kOnNlY3JldA=="`,
				"tokpath=" + url.PathEscape(token),
			}, "; ")
			return nil, errors.New(msg)
		}),
	}

	a := &app{client: c, receipts: newWriteStore("")}
	_, err := a.callTool(context.Background(), "jellyfin_items", []byte(`{"view":"resume"}`))
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("want errUnavailable, got %v", err)
	}
	statusErr, _ := a.status()["error"].(string)
	for _, out := range []string{err.Error(), statusErr} {
		for _, leaked := range []string{
			"envuser",
			"p ss@word",
			"p+ss%40word",
			"p%20ss@word",
			"p%20ss%40word",
			"jf-other-secret-token",
			"YWxpY2U6cEBzcw==",
			"cHJveHk6c2VjcmV0",
			"quoted-emby-secret",
			"quoted-mb-secret",
			"standalone-bearer-secret",
			"c2Vjb25kOnNlY3JldA==",
			token,
			url.PathEscape(token),
		} {
			if strings.Contains(out, leaked) {
				t.Fatalf("secret fragment %q leaked in %q", leaked, out)
			}
		}
	}
}

func TestCustomHTTPClientBlocksRedirectsAndNilDoerSafe(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(user{ID: userID, Name: "Reader"})
	}))
	t.Cleanup(target.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/Users/Me", http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	c := newClient(origin.URL, testToken)
	c.doer = &http.Client{Timeout: 5 * time.Second}
	_, err := c.currentUser(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("want HTTP 302 refusal, got %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target contacted %d times", targetHits.Load())
	}

	cNil := &client{base: origin.URL, token: testToken}
	_, err = cNil.currentUser(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("nil doer/http want HTTP 302 refusal, got %v", err)
	}
}

func TestJellyfinReinitAndRedactionRapidProperty(t *testing.T) {
	var (
		totalWrites     int
		totalReplays    int
		totalValidInits int
		totalFailInits  int
		totalRedactions int
	)

	rapid.Check(t, func(rt *rapid.T) {
		var (
			mu   sync.Mutex
			hits = map[string]int{}
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/Users/Me" {
				_ = json.NewEncoder(w).Encode(user{ID: userID, Name: "Reader"})
				return
			}
			mu.Lock()
			hits[r.URL.Path]++
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		useDisk := rapid.Bool().Draw(rt, "useDisk")
		dir := ""
		if useDisk {
			dir = t.TempDir()
		}

		a := newApp()
		initValid := func() {
			if _, err := a.init(context.Background(), initParams(srv.URL, testToken, dir), nil); err != nil {
				rt.Fatalf("init: %v", err)
			}
		}
		initValid()
		configured := true

		type rec struct {
			itemID string
			text   string
		}
		model := map[string]rec{}
		var reqIDs []string

		steps := rapid.IntRange(8, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // set favorite
				reqID := fmt.Sprintf("jf-req-%d", step)
				id := fmt.Sprintf("%08xe89b42d3a456426614174000", step+1)
				raw := []byte(fmt.Sprintf(`{"item_id":%q,"favorite":true}`, id))
				out, err := a.doAction(context.Background(), reqID, "jellyfin_set_favorite", raw)
				if configured {
					if err != nil {
						rt.Fatalf("favorite %s: %v", reqID, err)
					}
					model[reqID] = rec{itemID: id, text: out["text"].(string)}
					reqIDs = append(reqIDs, reqID)
					totalWrites++
				} else if !errors.Is(err, errNotConfigured) {
					rt.Fatalf("unconfigured write err=%v want errNotConfigured", err)
				}

			case 1: // replay existing request_id
				if len(reqIDs) == 0 {
					continue
				}
				reqID := reqIDs[rapid.IntRange(0, len(reqIDs)-1).Draw(rt, "replayIdx")]
				want := model[reqID]
				raw := []byte(fmt.Sprintf(`{"item_id":%q,"favorite":true}`, want.itemID))
				out, err := a.doAction(context.Background(), reqID, "jellyfin_set_favorite", raw)
				if !configured {
					if !errors.Is(err, errNotConfigured) {
						rt.Fatalf("unconfigured replay err=%v want errNotConfigured", err)
					}
					continue
				}
				if err != nil {
					rt.Fatalf("replay %s: %v", reqID, err)
				}
				if out["text"] != want.text {
					rt.Fatalf("replay %s text=%v want %q", reqID, out["text"], want.text)
				}
				totalReplays++

			case 2: // valid hot re-init
				initValid()
				configured = true
				totalValidInits++

			case 3: // failed re-init (must fail closed without wiping receipts)
				if _, err := a.init(context.Background(), initParams("http://remote.example.com", testToken, dir), nil); err == nil {
					rt.Fatal("invalid init unexpectedly succeeded")
				}
				configured = false
				totalFailInits++
				if st := a.status()["state"]; st != "not_configured" {
					rt.Fatalf("failed init state=%v want not_configured", st)
				}

			case 4: // redaction invariant with MediaBrowser Token="..." + multi-byte prefix
				secret := rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "secret")
				sample := fmt.Sprintf("\u0130 Authorization: MediaBrowser Token=\"%s\" Bearer %s Basic \"%s %s\"", secret, secret, secret, secret)
				redacted := redactSecrets(sample, "")
				if strings.Contains(redacted, secret) {
					rt.Fatalf("secret %q leaked in %q", secret, redacted)
				}
				totalRedactions++
			}
		}

		mu.Lock()
		for id, r := range model {
			path := "/UserFavoriteItems/" + r.itemID
			if hits[path] != 1 {
				mu.Unlock()
				rt.Fatalf("request %s path %s executed %d times, want 1", id, path, hits[path])
			}
		}
		mu.Unlock()
	})

	if totalWrites == 0 || totalReplays == 0 || totalValidInits == 0 || totalFailInits == 0 || totalRedactions == 0 {
		t.Fatalf("anti-vacuity failed: writes=%d replays=%d validInits=%d failInits=%d redactions=%d",
			totalWrites, totalReplays, totalValidInits, totalFailInits, totalRedactions)
	}
}
