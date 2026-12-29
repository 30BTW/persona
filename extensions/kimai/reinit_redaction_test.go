package main

import (
	"context"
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

type kimaiRTFunc func(*http.Request) (*http.Response, error)

func (fn kimaiRTFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestReinitPreservesWriteStoreInFlightAndReceipts(t *testing.T) {
	t.Run("disk-backed reinit keeps singleflight and prevents receipt clobber", func(t *testing.T) {
		var slowEntered atomic.Bool
		enteredCh := make(chan struct{})
		releaseSlow := make(chan struct{})
		var stops atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/stop") {
				stops.Add(1)
				if r.URL.Path == "/api/timesheets/101/stop" && slowEntered.CompareAndSwap(false, true) {
					close(enteredCh)
					<-releaseSlow
				}
				fmt.Fprint(w, `{"id":101,"begin":"2026-11-10T10:00:00+0800","end":"2026-11-10T11:00:00+0800","duration":3600}`)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		a := newApp()
		if _, err := a.init(context.Background(), initParams(t, dir, srv.URL, testToken), nil); err != nil {
			t.Fatalf("init 1: %v", err)
		}

		type resErr struct {
			out map[string]any
			err error
		}
		slowCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(context.Background(), "req-slow", "kimai_stop_timesheet", []byte(`{"timesheet_id":101}`))
			slowCh <- resErr{out, err}
		}()

		select {
		case <-enteredCh:
		case <-time.After(3 * time.Second):
			t.Fatal("slow stop did not reach upstream")
		}

		// Hot re-init on the same DataDir while req-slow is in flight.
		if _, err := a.init(context.Background(), initParams(t, dir, srv.URL, testToken), nil); err != nil {
			close(releaseSlow)
			t.Fatalf("re-init: %v", err)
		}

		retryCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(context.Background(), "req-slow", "kimai_stop_timesheet", []byte(`{"timesheet_id":101}`))
			retryCh <- resErr{out, err}
		}()

		otherOut, err := a.doAction(context.Background(), "req-other", "kimai_stop_timesheet", []byte(`{"timesheet_id":202}`))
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
		if stops.Load() != 2 {
			t.Fatalf("upstream stop calls = %d, want 2", stops.Load())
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
		var stops atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			stops.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":42,"begin":"2026-11-10T10:00:00+0800","end":"2026-11-10T11:00:00+0800","duration":3600}`)
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		if _, err := a.init(context.Background(), initParams(t, "", srv.URL, testToken), nil); err != nil {
			t.Fatalf("init 1: %v", err)
		}
		first, err := a.doAction(context.Background(), "req-mem", "kimai_stop_timesheet", []byte(`{"timesheet_id":42}`))
		if err != nil {
			t.Fatalf("first stop: %v", err)
		}

		// Transient bad config followed by valid re-init must NOT wipe receipts.
		if _, err := a.init(context.Background(), initParams(t, "", "http://kimai.example.com", testToken), nil); err == nil {
			t.Fatal("expected non-loopback http URL error")
		}
		if _, err := a.init(context.Background(), initParams(t, "", srv.URL, testToken), nil); err != nil {
			t.Fatalf("re-init: %v", err)
		}

		second, err := a.doAction(context.Background(), "req-mem", "kimai_stop_timesheet", []byte(`{"timesheet_id":42}`))
		if err != nil {
			t.Fatalf("replay after re-init: %v", err)
		}
		if second["text"] != first["text"] || stops.Load() != 1 {
			t.Fatalf("stops=%d first=%v second=%v", stops.Load(), first["text"], second["text"])
		}
	})
}

func TestRedactSecretsStandaloneSchemesQuotedHeadersAndAmbientProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.corp:8080")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")

	token := "km_tok/with+special=chars"
	c := newClient("https://kimai.example.com", token)
	c.http = &http.Client{
		Timeout: 5 * time.Second,
		Transport: kimaiRTFunc(func(*http.Request) (*http.Response, error) {
			msg := strings.Join([]string{
				"proxy failed user=envuser",
				"decoded=p ss@word",
				"query=" + url.QueryEscape("p ss@word"),
				"path=" + url.PathEscape("p ss@word"),
				"raw=p%20ss%40word",
				"Bearer standalone-bearer-secret",
				`Basic "YWxpY2U6cEBzcw=="`,
				`Authorization: Bearer "quoted tok val"`,
				`Authorization: "raw-quoted-token"`,
				`Proxy-Authorization: Basic "cHJveHk6c2VjcmV0"`,
				`X-API-Key: "header-secret-val"`,
			}, "; ")
			return nil, errors.New(msg)
		}),
	}

	a := &app{client: c, receipts: newWriteStore("")}
	_, err := a.callTool(context.Background(), "kimai_projects", []byte(`{}`))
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
			"standalone-bearer-secret",
			"YWxpY2U6cEBzcw==",
			"quoted tok val",
			"raw-quoted-token",
			"cHJveHk6c2VjcmV0",
			"header-secret-val",
			token,
		} {
			if strings.Contains(out, leaked) {
				t.Fatalf("secret fragment %q leaked in %q", leaked, out)
			}
		}
	}
}

func TestCustomHTTPClientBlocksRedirectsAndNilClientSafe(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `[]`)
	}))
	t.Cleanup(target.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/projects", http.StatusFound)
	}))
	t.Cleanup(origin.Close)

	c := newClient(origin.URL, testToken)
	c.http = &http.Client{Timeout: 5 * time.Second}
	_, err := c.projects(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("want HTTP 302 refusal, got %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target contacted %d times", targetHits.Load())
	}

	// Nil c.http must not panic.
	cNil := &client{base: origin.URL + "/api", token: testToken}
	_, err = cNil.projects(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("nil c.http want HTTP 302 refusal, got %v", err)
	}
}

func TestKimaiReinitAndRedactionRapidProperty(t *testing.T) {
	var (
		totalStops      int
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
			mu.Lock()
			hits[r.URL.Path]++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":1,"begin":"2026-11-10T10:00:00+0800","end":"2026-11-10T11:00:00+0800","duration":3600}`)
		}))
		defer srv.Close()

		useDisk := rapid.Bool().Draw(rt, "useDisk")
		dir := ""
		if useDisk {
			dir = t.TempDir()
		}

		a := newApp()
		initValid := func() {
			if _, err := a.init(context.Background(), initParams(t, dir, srv.URL, testToken), nil); err != nil {
				rt.Fatalf("init: %v", err)
			}
		}
		initValid()
		configured := true

		type rec struct {
			id   int
			text string
		}
		model := map[string]rec{}
		var reqIDs []string

		steps := rapid.IntRange(8, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // stop timesheet
				reqID := fmt.Sprintf("km-req-%d", step)
				tsID := step + 1
				raw := []byte(fmt.Sprintf(`{"timesheet_id":%d}`, tsID))
				out, err := a.doAction(context.Background(), reqID, "kimai_stop_timesheet", raw)
				if configured {
					if err != nil {
						rt.Fatalf("stop %s: %v", reqID, err)
					}
					model[reqID] = rec{id: tsID, text: out["text"].(string)}
					reqIDs = append(reqIDs, reqID)
					totalStops++
				} else if err == nil {
					rt.Fatal("unconfigured stop unexpectedly succeeded")
				}

			case 1: // replay existing request_id
				if len(reqIDs) == 0 {
					continue
				}
				reqID := reqIDs[rapid.IntRange(0, len(reqIDs)-1).Draw(rt, "replayIdx")]
				want := model[reqID]
				raw := []byte(fmt.Sprintf(`{"timesheet_id":%d}`, want.id))
				out, err := a.doAction(context.Background(), reqID, "kimai_stop_timesheet", raw)
				if !configured {
					if err == nil {
						rt.Fatal("unconfigured replay unexpectedly succeeded")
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
				if _, err := a.init(context.Background(), initParams(t, dir, "http://kimai.example.com", testToken), nil); err == nil {
					rt.Fatal("invalid init unexpectedly succeeded")
				}
				configured = false
				totalFailInits++
				if st := a.status()["state"]; st != "not_configured" {
					rt.Fatalf("failed init state=%v want not_configured", st)
				}

			case 4: // redaction invariant with standalone schemes, quoted headers & multi-byte prefix
				secret := rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "secret")
				sample := fmt.Sprintf("\u023a Bearer %s Basic \"%s %s\" X-API-Key: \"%s\"", secret, secret, secret, secret)
				redacted := redactSecrets(sample, "")
				if strings.Contains(redacted, secret) {
					rt.Fatalf("secret %q leaked in %q", secret, redacted)
				}
				totalRedactions++
			}
		}

		mu.Lock()
		for id, r := range model {
			path := fmt.Sprintf("/api/timesheets/%d/stop", r.id)
			if hits[path] != 1 {
				mu.Unlock()
				rt.Fatalf("request %s path %s executed %d times, want 1", id, path, hits[path])
			}
		}
		mu.Unlock()
	})

	if totalStops == 0 || totalReplays == 0 || totalValidInits == 0 || totalFailInits == 0 || totalRedactions == 0 {
		t.Fatalf("anti-vacuity failed: stops=%d replays=%d validInits=%d failInits=%d redactions=%d",
			totalStops, totalReplays, totalValidInits, totalFailInits, totalRedactions)
	}
}
