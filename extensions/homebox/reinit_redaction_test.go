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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type hbRTFunc func(*http.Request) (*http.Response, error)

func (fn hbRTFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func homeboxInit(rawURL, token, dir string) *ext.Init {
	cfg, _ := json.Marshal(map[string]string{"instance_url": rawURL})
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    cfg,
		Secrets:   map[string]string{"api_token": token},
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
}

func TestReinitPreservesWriteStoreInFlightAndReceipts(t *testing.T) {
	t.Run("disk-backed reinit keeps singleflight and prevents receipt clobber", func(t *testing.T) {
		var slowEntered atomic.Bool
		enteredCh := make(chan struct{})
		releaseSlow := make(chan struct{})
		var creates atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
			n := creates.Add(1)
			if body.Name == "Slow Item" && slowEntered.CompareAndSwap(false, true) {
				close(enteredCh)
				<-releaseSlow
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":"%08x-e89b-42d3-a456-426614174000","name":%q}`, n, body.Name)
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		a := newApp()
		if _, err := a.init(context.Background(), homeboxInit(srv.URL, testToken, dir), nil); err != nil {
			t.Fatalf("init 1: %v", err)
		}

		slowArgs := []byte(`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"Slow Item","quantity":1}`)
		otherArgs := []byte(`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"Other Item","quantity":1}`)

		type resErr struct {
			out map[string]any
			err error
		}
		slowCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(context.Background(), "req-slow", "homebox_create_item", slowArgs)
			slowCh <- resErr{out, err}
		}()

		select {
		case <-enteredCh:
		case <-time.After(3 * time.Second):
			t.Fatal("slow create did not reach upstream")
		}

		// Hot re-init on the same DataDir while req-slow is still in flight.
		if _, err := a.init(context.Background(), homeboxInit(srv.URL, testToken, dir), nil); err != nil {
			close(releaseSlow)
			t.Fatalf("re-init: %v", err)
		}

		retryCh := make(chan resErr, 1)
		go func() {
			out, err := a.doAction(context.Background(), "req-slow", "homebox_create_item", slowArgs)
			retryCh <- resErr{out, err}
		}()

		otherOut, err := a.doAction(context.Background(), "req-other", "homebox_create_item", otherArgs)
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
		if creates.Load() != 2 {
			t.Fatalf("upstream create calls = %d, want 2", creates.Load())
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
		var creates atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			creates.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%q,"name":"Mem Item"}`, entityID)
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		if _, err := a.init(context.Background(), homeboxInit(srv.URL, testToken, ""), nil); err != nil {
			t.Fatalf("init 1: %v", err)
		}
		args := []byte(`{"entity_type_id":"` + typeID + `","location_id":"` + locationID + `","name":"Mem Item","quantity":1}`)
		first, err := a.doAction(context.Background(), "req-mem", "homebox_create_item", args)
		if err != nil {
			t.Fatalf("first create: %v", err)
		}

		// Transient bad URL followed by valid re-init must not wipe receipts.
		if _, err := a.init(context.Background(), homeboxInit("http://remote.example.com", testToken, ""), nil); err == nil {
			t.Fatal("expected non-loopback http URL error")
		}
		if _, err := a.init(context.Background(), homeboxInit(srv.URL, testToken, ""), nil); err != nil {
			t.Fatalf("re-init: %v", err)
		}

		second, err := a.doAction(context.Background(), "req-mem", "homebox_create_item", args)
		if err != nil {
			t.Fatalf("replay after re-init: %v", err)
		}
		if second["text"] != first["text"] || creates.Load() != 1 {
			t.Fatalf("creates=%d first=%v second=%v", creates.Load(), first["text"], second["text"])
		}
	})
}

func TestRedactSecretsQuotedAuthStandaloneSchemesUserinfoOrderAndAmbientProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envuser:p%20ss%40word@proxy.corp:8080")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("ALL_PROXY", "")

	token := "hb_tok/with+special=chars"
	c := newClient("https://homebox.example.com", token)
	c.http = &http.Client{
		Timeout: 5 * time.Second,
		Transport: hbRTFunc(func(*http.Request) (*http.Response, error) {
			msg := strings.Join([]string{
				"proxy failed user=envuser",
				"decoded=p ss@word",
				"query=" + url.QueryEscape("p ss@word"),
				"path=" + url.PathEscape("p ss@word"),
				"raw=p%20ss%40word",
				"url=https://user:" + url.QueryEscape(token) + "leaked-after-token@proxy.example/x",
				`Authorization: Basic "YWxpY2U6cEBzcw=="`,
				`Authorization: "raw-quoted-token"`,
				`Proxy-Authorization: Basic "cHJveHk6c2VjcmV0"`,
				`X-API-Key: "header-secret-val"`,
				"Bearer standalone-bearer-secret",
				`Basic "c2Vjb25kOnNlY3JldA=="`,
				"tokpath=" + url.PathEscape(token),
			}, "; ")
			return nil, errors.New(msg)
		}),
	}

	a := &app{client: c, receipts: newWriteStore("")}
	_, err := a.callTool(context.Background(), "homebox_tags", []byte(`{}`))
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
			"leaked-after-token",
			"YWxpY2U6cEBzcw==",
			"raw-quoted-token",
			"cHJveHk6c2VjcmV0",
			"header-secret-val",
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

func TestCustomHTTPClientBlocksRedirectsAndNilClientSafe(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `[]`)
	}))
	t.Cleanup(target.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/v1/tags", http.StatusFound)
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

	cNil := &client{base: origin.URL + "/api", token: testToken}
	_, err = cNil.tags(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("nil c.http want HTTP 302 refusal, got %v", err)
	}
}

func TestHomeboxReinitAndRedactionRapidProperty(t *testing.T) {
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
			seq  int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
			mu.Lock()
			seq++
			id := seq
			hits[body.Name]++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":"%08x-e89b-42d3-a456-426614174000","name":%q}`, id, body.Name)
		}))
		defer srv.Close()

		useDisk := rapid.Bool().Draw(rt, "useDisk")
		dir := ""
		if useDisk {
			dir = t.TempDir()
		}

		a := newApp()
		initValid := func() {
			if _, err := a.init(context.Background(), homeboxInit(srv.URL, testToken, dir), nil); err != nil {
				rt.Fatalf("init: %v", err)
			}
		}
		initValid()
		configured := true

		type rec struct {
			name string
			text string
		}
		model := map[string]rec{}
		var reqIDs []string

		steps := rapid.IntRange(8, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // create item
				reqID := fmt.Sprintf("hb-req-%d", step)
				name := fmt.Sprintf("Item %d", step)
				raw := []byte(fmt.Sprintf(`{"entity_type_id":%q,"location_id":%q,"name":%q,"quantity":1}`, typeID, locationID, name))
				out, err := a.doAction(context.Background(), reqID, "homebox_create_item", raw)
				if configured {
					if err != nil {
						rt.Fatalf("create %s: %v", reqID, err)
					}
					model[reqID] = rec{name: name, text: out["text"].(string)}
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
				raw := []byte(fmt.Sprintf(`{"entity_type_id":%q,"location_id":%q,"name":%q,"quantity":1}`, typeID, locationID, want.name))
				out, err := a.doAction(context.Background(), reqID, "homebox_create_item", raw)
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
				if _, err := a.init(context.Background(), homeboxInit("http://remote.example.com", testToken, dir), nil); err == nil {
					rt.Fatal("invalid init unexpectedly succeeded")
				}
				configured = false
				totalFailInits++
				if st := a.status()["state"]; st != "not_configured" {
					rt.Fatalf("failed init state=%v want not_configured", st)
				}

			case 4: // redaction invariant with quoted headers + standalone schemes + multi-byte prefix
				secret := rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "secret")
				sample := fmt.Sprintf("\u0130 Authorization: Basic \"%s %s\" Bearer %s X-API-Key: \"%s\"", secret, secret, secret, secret)
				redacted := redactSecrets(sample, "")
				if strings.Contains(redacted, secret) {
					rt.Fatalf("secret %q leaked in %q", secret, redacted)
				}
				totalRedactions++
			}
		}

		mu.Lock()
		for id, r := range model {
			if hits[r.name] != 1 {
				mu.Unlock()
				rt.Fatalf("request %s item %q executed %d times, want 1", id, r.name, hits[r.name])
			}
		}
		mu.Unlock()
	})

	if totalWrites == 0 || totalReplays == 0 || totalValidInits == 0 || totalFailInits == 0 || totalRedactions == 0 {
		t.Fatalf("anti-vacuity failed: writes=%d replays=%d validInits=%d failInits=%d redactions=%d",
			totalWrites, totalReplays, totalValidInits, totalFailInits, totalRedactions)
	}
}
