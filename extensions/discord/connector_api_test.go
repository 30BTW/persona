package main

import (
	"context"
	"encoding/base64"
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
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

type bodyCloseNotifyTransport struct {
	base   http.RoundTripper
	onDone func()
}

func (t *bodyCloseNotifyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = &bodyCloseNotifyReader{ReadCloser: resp.Body, onDone: t.onDone}
	return resp, nil
}

type bodyCloseNotifyReader struct {
	io.ReadCloser
	once   sync.Once
	onDone func()
}

func (b *bodyCloseNotifyReader) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.onDone)
	return err
}

// TestSecurityStartGateAfterLogoutDoesNotResurrectSession verifies that a delayed startup goroutine
// captures its generation at init and cannot resurrect a session after logout or loginStep.
func TestSecurityStartGateAfterLogoutDoesNotResurrectSession(t *testing.T) {
	f := newFakeDiscord(t)
	f.addGuild("Example Server")
	gate := make(chan struct{})
	r := start(t, f, func(c *conn) { c.startGate = gate })
	stale, _ := json.Marshal(signIn{V: 1, Token: fakeToken, AppID: f.appID.String(), BotID: f.appID.String(), BotName: "Stale Bot"})
	var loadCalls atomic.Int32
	r.h.Answer(ext.ConnectorNamespace+".secrets.load", func(json.RawMessage) (any, error) {
		loadCalls.Add(1)
		return wire.ConnectorSecret{Data: base64.StdEncoding.EncodeToString(stale)}, nil
	})

	if err := r.call("logout", wire.ConnectorParams{Contribution: connectorID}, nil); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if st := r.status(); st.State != wire.ConnectorStateNotSignedIn {
		t.Fatalf("status after logout = %+v, want not_signed_in", st)
	}

	close(gate)
	for range 200 {
		st := r.status()
		if st.State != wire.ConnectorStateNotSignedIn || st.Account != "" {
			t.Fatalf("delayed start resurrected logged-out session: status=%+v loadCalls=%d", st, loadCalls.Load())
		}
	}
	if loadCalls.Load() != 0 {
		t.Fatalf("delayed start issued %d secret loads after logout, want 0", loadCalls.Load())
	}
}

// TestSecurityLoginLogoutConcurrentLinearizability verifies that concurrent loginStep and logout
// serialize hub secret updates with in-memory session commits and never end in split-brain.
func TestSecurityLoginLogoutConcurrentLinearizability(t *testing.T) {
	f := newFakeDiscord(t)
	f.addGuild("Example Server")
	r := start(t, f, func(c *conn) { c.healthEvery = time.Hour })

	saveEntered := make(chan struct{})
	releaseSave := make(chan struct{})
	deleteStarted := make(chan struct{})
	var secretMu sync.Mutex
	var stored []byte

	r.h.Answer(ext.ConnectorNamespace+".secrets.save", func(raw json.RawMessage) (any, error) {
		var p wire.ConnectorSecretSaveParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		data, err := base64.StdEncoding.DecodeString(p.Data)
		if err != nil {
			return nil, err
		}
		secretMu.Lock()
		stored = data
		secretMu.Unlock()
		close(saveEntered)
		<-releaseSave
		return wire.Empty{}, nil
	})
	r.h.Answer(ext.ConnectorNamespace+".secrets.delete", func(json.RawMessage) (any, error) {
		secretMu.Lock()
		stored = nil
		secretMu.Unlock()
		select {
		case <-deleteStarted:
		default:
			close(deleteStarted)
		}
		return wire.Empty{}, nil
	})

	loginErr := make(chan error, 1)
	go func() {
		var pr wire.ConnectorPrompt
		err := r.call("login.step", wire.ConnectorLoginParams{
			Contribution: connectorID,
			Step:         "token",
			Values:       map[string]string{"token": fakeToken},
		}, &pr)
		if err == nil && !pr.Done {
			err = fmt.Errorf("login not done: %+v", pr)
		}
		loginErr <- err
	}()

	<-saveEntered
	logoutDone := make(chan error, 1)
	go func() {
		logoutDone <- r.call("logout", wire.ConnectorParams{Contribution: connectorID}, nil)
	}()

	// Logout must wait behind loginStep's authMu instead of deleting the secret mid-commit.
	select {
	case <-deleteStarted:
		close(releaseSave)
		t.Fatal("logout ran DeleteSecret concurrently while loginStep commit was in flight")
	case <-time.After(25 * time.Millisecond):
	}
	close(releaseSave)

	if err := <-loginErr; err != nil {
		t.Fatalf("login failed: %v", err)
	}
	if err := <-logoutDone; err != nil {
		t.Fatalf("logout failed: %v", err)
	}

	secretMu.Lock()
	hasSecret := len(stored) > 0
	secretMu.Unlock()
	st := r.status()
	hasSession := st.State != wire.ConnectorStateNotSignedIn
	if hasSecret || hasSession {
		t.Fatalf("expected signed-out consistent end state, got secret=%v status=%+v", hasSecret, st)
	}
}

// TestSecurityReinitProxyAndNilGuards verifies re-init with an invalid proxy halts the prior
// running session, clearing an init-configured proxy resets c.net, and nil hub/init do not panic.
func TestSecurityReinitProxyAndNilGuards(t *testing.T) {
	f := newFakeDiscord(t)
	f.addGuild("Example Server")
	r := start(t, f, func(c *conn) { c.healthEvery = 10 * time.Millisecond; c.healthRetry = 10 * time.Millisecond })
	r.signIn()
	r.waitState(wire.ConnectorStateOk)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.c.mu.Lock()
	hub := r.c.hub
	r.c.mu.Unlock()
	if _, err := r.c.init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Secrets: map[string]string{"proxy": "ftp://bad.proxy:21"},
		},
	}, hub); err != nil {
		t.Fatalf("re-init bad proxy: %v", err)
	}
	if r.c.session() != nil {
		t.Fatal("session must be nil when proxy is invalid")
	}
	r.c.mu.Lock()
	oldSess := r.c.sess
	r.c.mu.Unlock()
	if oldSess != nil {
		t.Fatal("re-init with invalid proxy kept old running session alive")
	}

	if _, err := r.c.init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Secrets: map[string]string{"proxy": "http://proxy.example:8080"},
		},
	}, hub); err != nil {
		t.Fatalf("re-init valid proxy: %v", err)
	}
	if _, err := r.c.init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Secrets: map[string]string{"proxy": ""},
		},
	}, hub); err != nil {
		t.Fatalf("re-init empty proxy: %v", err)
	}
	r.c.mu.Lock()
	gotProxy := r.c.net.proxy
	r.c.mu.Unlock()
	if gotProxy != nil {
		t.Fatalf("clearing proxy on re-init left stale proxy %v", gotProxy)
	}

	// Nil init and nil hub must fail cleanly without panicking.
	standalone := newConn(f.endpoints(), t.Logf)
	if _, err := standalone.init(ctx, nil, nil); err != nil {
		t.Fatalf("nil init failed: %v", err)
	}
	if _, err := standalone.logout(ctx, wire.ConnectorParams{}); err == nil {
		t.Fatal("logout with nil hub should return error")
	}
	if _, err := standalone.loginStep(ctx, wire.ConnectorLoginParams{
		Step:   "token",
		Values: map[string]string{"token": fakeToken},
	}); err == nil {
		t.Fatal("loginStep with nil hub should return error")
	}
}

// TestSecurityTokenAndProxyValidation verifies malformed tokens and out-of-range proxy ports or
// fragments are rejected fail-closed without dialing Discord or leaking credentials.
func TestSecurityTokenAndProxyValidation(t *testing.T) {
	for _, bad := range []string{
		"http://proxy.example:0",
		"http://proxy.example:65536",
		"http://proxy.example:99999",
		"http://user:pw@proxy.example:3128#fragment",
	} {
		_, err := parseProxy(bad)
		if err == nil {
			t.Errorf("parseProxy(%q) succeeded, want error", bad)
		} else if strings.Contains(err.Error(), "pw") {
			t.Errorf("parseProxy(%q) error leaked password: %v", bad, err)
		}
	}

	f := newFakeDiscord(t)
	r := start(t, f)
	before := f.requested("")
	for _, badTok := range []string{
		"bad\r\nX-Injected: 1",
		"tok with space",
		"tok\x00null",
		"tok\u200bzero-width",
	} {
		var pr wire.ConnectorPrompt
		if err := r.call("login.step", wire.ConnectorLoginParams{
			Contribution: connectorID,
			Step:         "token",
			Values:       map[string]string{"token": badTok},
		}, &pr); err != nil {
			t.Fatalf("login.step(%q): %v", badTok, err)
		}
		if pr.Done || pr.Error != locales["zh-Hans"].tokenWrong {
			t.Fatalf("bad token %q prompt = %+v, want tokenWrong error", badTok, pr)
		}
	}
	if f.requested("") != before {
		t.Fatalf("invalid tokens made %d upstream requests, want 0", f.requested("")-before)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestSecurityErrorRedactsTokenAndProxyPassword verifies bot tokens and proxy passwords echoed
// by upstream HTTP or transport errors are scrubbed before leaving api.get.
func TestSecurityErrorRedactsTokenAndProxyPassword(t *testing.T) {
	const tok = "secret-bot-token-xyz"
	const pw = "proxy-secret-pw-999"
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"code":    0,
			"message": "auth failed for Bot " + tok + " via " + pw,
		})
	}))
	t.Cleanup(proxySrv.Close)

	pu, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatalf("parse proxySrv URL: %v", err)
	}
	pu.User = url.UserPassword("alice", pw)

	c := newConn(endpoints{API: "http://discord.example", Web: "https://discord.example"}, t.Logf)
	c.healthEvery = time.Hour
	c.net = network{proxy: pu}
	c.mu.Lock()
	c.ctx = context.Background()
	c.startLocked(signIn{V: 1, Token: tok, AppID: "1", BotID: "1", BotName: "Bot"})
	sess := c.sess
	c.mu.Unlock()
	t.Cleanup(func() {
		c.mu.Lock()
		c.stopLocked()
		c.mu.Unlock()
	})

	_, err = sess.api.application(context.Background())
	if statusOf(err) != http.StatusInternalServerError {
		t.Fatalf("expected HTTP 500 error from session api, got: %v", err)
	}
	if strings.Contains(err.Error(), tok) || strings.Contains(err.Error(), pw) {
		t.Fatalf("session api error leaked secret: %s", err.Error())
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("expected redaction marker in error: %s", err.Error())
	}

	// Transport errors carrying both raw and percent-encoded proxy passwords are also scrubbed.
	const specialPW = "p@ss/word?secret"
	escapedPW := url.QueryEscape(specialPW)
	puSpecial := &url.URL{Scheme: "http", Host: "proxy.example:3128", User: url.UserPassword("alice", specialPW)}
	hc := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("proxyconnect tcp: Bot %s http://alice:%s@proxy.example:3128 (%s)", tok, escapedPW, specialPW)
		}),
	}
	a := newAPI("https://discord.example", tok, version, hc, network{proxy: puSpecial}.proxySecrets()...)
	_, err = a.application(context.Background())
	if err == nil {
		t.Fatal("expected transport error")
	}
	for _, secret := range []string{tok, specialPW, escapedPW} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("transport error leaked %q: %s", secret, err.Error())
		}
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("expected redaction marker in transport error: %s", err.Error())
	}
}

// TestSecurityCancelDuringRateLimitWaitPropagatesContextError verifies context cancellation
// propagates as ctx.Err() (non-local) instead of a fake local 429 apiError, while a short
// non-expired deadline still fast-fails with 429.
func TestSecurityCancelDuringRateLimitWaitPropagatesContextError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"message":     "rate limited",
			"retry_after": 3.0,
			"global":      false,
		})
	}))
	t.Cleanup(srv.Close)

	a := newAPI(srv.URL, "tok", version, srv.Client())

	// 1. Pre-existing bucket wait with pre-canceled context returns context.Canceled.
	a.mu.Lock()
	a.until["/applications/@me"] = time.Now().Add(3 * time.Second)
	a.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := a.application(ctx)
	if !errors.Is(err, context.Canceled) || local(err) {
		t.Fatalf("pre-canceled wait returned %v (local=%v), want non-local context.Canceled", err, local(err))
	}

	// 2. Active cancellation during 429 retry sleep returns context.Canceled.
	bodyClosed := make(chan struct{})
	var closeOnce sync.Once
	hc := &http.Client{
		Transport: &bodyCloseNotifyTransport{
			base:   srv.Client().Transport,
			onDone: func() { closeOnce.Do(func() { close(bodyClosed) }) },
		},
	}
	a2 := newAPI(srv.URL, "tok", version, hc)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go func() {
		<-bodyClosed
		cancel2()
	}()
	_, err2 := a2.application(ctx2)
	if !errors.Is(err2, context.Canceled) || local(err2) {
		t.Fatalf("cancel during 429 sleep returned %v (local=%v), want non-local context.Canceled", err2, local(err2))
	}

	// 3. Short non-expired deadline (< retry_after) fast-fails with 429 apiError carrying retry_after.
	a3 := newAPI(srv.URL, "tok", version, srv.Client())
	ctx3, cancel3 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel3()
	_, err3 := a3.application(ctx3)
	if statusOf(err3) != http.StatusTooManyRequests {
		t.Fatalf("short deadline on 3s 429 returned %v, want 429 apiError", err3)
	}
}

// TestSecurityRateLimitLockoutAndResponseBoundaries verifies:
// 1. Non-global 429 without X-RateLimit-Remaining records per-route lockout in a.until.
// 2. HTTP-date Retry-After is parsed and bounded.
// 3. Empty/null 200 OK body and missing application ID return *badAnswer.
// 4. Oversized 200 OK body returns local *badAnswer so one channel cannot abort all others.
// 5. a.until and s.held stay strictly bounded when all entries are unexpired.
func TestSecurityRateLimitLockoutAndResponseBoundaries(t *testing.T) {
	var routeHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/limited":
			routeHits.Add(1)
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"message":     "slow down",
				"retry_after": 30.0,
				"global":      false,
			})
		case "/empty":
			w.WriteHeader(http.StatusOK)
		case "/null":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("null"))
		case "/applications/@me":
			writeJSON(w, http.StatusOK, map[string]any{})
		case "/huge":
			w.WriteHeader(http.StatusOK)
			chunk := strings.Repeat("a", 1<<20)
			for range 17 {
				_, _ = w.Write([]byte(chunk))
			}
		}
	}))
	t.Cleanup(srv.Close)

	a := newAPI(srv.URL, "tok", version, srv.Client())
	ctx := context.Background()

	var out struct{}
	if _, err := a.get(ctx, "/limited", nil, &out); statusOf(err) != http.StatusTooManyRequests {
		t.Fatalf("first /limited err = %v, want 429", err)
	}
	if _, err := a.get(ctx, "/limited", nil, &out); statusOf(err) != http.StatusTooManyRequests {
		t.Fatalf("second /limited err = %v, want 429", err)
	}
	if got := routeHits.Load(); got != 1 {
		t.Fatalf("/limited hit %d times during 30s lockout, want 1", got)
	}

	// HTTP-date Retry-After parsing and clamping.
	dateHdr := http.Header{"Retry-After": []string{time.Now().Add(45 * time.Second).UTC().Format(http.TimeFormat)}}
	rl := rateLimited(dateHdr, nil)
	if rl.RetryAfter < 30*time.Second || rl.RetryAfter > time.Minute {
		t.Fatalf("HTTP-date Retry-After parsed as %v, want ~45s", rl.RetryAfter)
	}

	for _, path := range []string{"/empty", "/huge"} {
		if _, err := a.get(ctx, path, nil, &out); err == nil || !local(err) {
			t.Fatalf("%s err = %v (local=%v), want local *badAnswer", path, err, local(err))
		}
	}
	if _, err := a.application(ctx); err == nil || !local(err) {
		t.Fatalf("empty application object err = %v, want local *badAnswer", err)
	}
	// Null body for /applications/@me also fails with missing application id.
	aNull := newAPI(srv.URL+"/null", "tok", version, srv.Client())
	if _, err := aNull.get(ctx, "", nil, &application{}); err != nil {
		t.Fatalf("unexpected error reading null into struct: %v", err)
	}
	srvNullApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("null"))
	}))
	t.Cleanup(srvNullApp.Close)
	if _, err := newAPI(srvNullApp.URL, "tok", version, srvNullApp.Client()).application(ctx); err == nil || !local(err) {
		t.Fatalf("null application response err = %v, want local *badAnswer", err)
	}

	// Bounded a.until and s.held under unexpired saturation.
	h := http.Header{}
	h.Set("X-RateLimit-Remaining", "0")
	h.Set("X-RateLimit-Reset-After", "60")
	for i := range maxUntilEntries + 500 {
		a.note(fmt.Sprintf("/route/%d", i), h)
	}
	a.mu.Lock()
	nUntil := len(a.until)
	a.mu.Unlock()
	if nUntil > maxUntilEntries {
		t.Fatalf("a.until grew to %d, want <= %d", nUntil, maxUntilEntries)
	}

	sess := &session{held: map[snowflake]hold{}}
	for i := range maxHeldEntries + 300 {
		sess.hold(view{channel: channel{ID: snowflake(i + 1)}}, time.Hour, i < 10)
	}
	sess.hmu.Lock()
	nHeld := len(sess.held)
	// Refused entries (IDs 1..10) must be preserved over non-refused entries on eviction.
	refusedKept := 0
	for id := snowflake(1); id <= 10; id++ {
		if entry, ok := sess.held[id]; ok && entry.refused {
			refusedKept++
		}
	}
	sess.hmu.Unlock()
	if nHeld > maxHeldEntries {
		t.Fatalf("s.held grew to %d, want <= %d", nHeld, maxHeldEntries)
	}
	if refusedKept != 10 {
		t.Fatalf("only %d/10 refused entries preserved during non-refused eviction", refusedKept)
	}
}

// TestSecurityDiscoveryAndRoleCacheConcurrency verifies:
// 1. Waiters on an in-flight discovery unblock immediately on ctx cancellation.
// 2. Canceling discovery mid-flight does not cache a truncated partial discovery.
// 3. Global 429 on one guild fails discovery without caching a truncated guild set.
// 4. Canceling role lookup does not poison roleCache for subsequent healthy lookups.
func TestSecurityDiscoveryAndRoleCacheConcurrency(t *testing.T) {
	g1Done := make(chan struct{})
	g2Entered := make(chan struct{})
	releaseG2 := make(chan struct{})
	var g1Once, g2Once, releaseG2Once sync.Once
	var g2Global429 atomic.Bool
	roleEntered := make(chan struct{})
	var roleOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/@me/guilds":
			writeJSON(w, 200, []map[string]any{
				{"id": "100", "name": "Guild One"},
				{"id": "200", "name": "Guild Two"},
			})
		case "/guilds/100/channels":
			writeJSON(w, 200, []map[string]any{
				{"id": "0", "type": chText, "guild_id": "100", "name": "zero-id"},
				{"id": "101", "type": chText, "guild_id": "100", "name": "general"},
			})
		case "/guilds/100/threads/active":
			g1Once.Do(func() { close(g1Done) })
			writeJSON(w, 200, map[string]any{"threads": []any{}})
		case "/guilds/200/channels":
			if g2Global429.Swap(false) {
				writeJSON(w, http.StatusTooManyRequests, map[string]any{
					"message":     "global",
					"retry_after": 30.0,
					"global":      true,
				})
				return
			}
			g2Once.Do(func() { close(g2Entered) })
			select {
			case <-releaseG2:
				writeJSON(w, 200, []map[string]any{
					{"id": "201", "type": chText, "guild_id": "200", "name": "ops"},
				})
			case <-r.Context().Done():
				return
			}
		case "/guilds/200/threads/active":
			writeJSON(w, 200, map[string]any{"threads": []any{}})
		case "/guilds/100/roles":
			blocked := false
			roleOnce.Do(func() {
				blocked = true
				close(roleEntered)
				<-r.Context().Done()
			})
			if blocked || r.Context().Err() != nil {
				return
			}
			writeJSON(w, 200, []map[string]any{{"id": "20", "name": "Maintainers"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { releaseG2Once.Do(func() { close(releaseG2) }) })

	s := &session{api: newAPI(srv.URL, "tok", version, srv.Client()), roleCache: map[snowflake]roleNames{}, held: map[snowflake]hold{}}

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	err1Ch := make(chan error, 1)
	go func() {
		_, err := s.discover(ctx1)
		err1Ch <- err
	}()
	<-g1Done
	<-g2Entered

	// Canceled waiter must unblock promptly instead of waiting behind in-flight discovery.
	ctxWait, cancelWait := context.WithCancel(context.Background())
	cancelWait()
	waitDone := make(chan error, 1)
	go func() {
		_, err := s.discover(ctxWait)
		waitDone <- err
	}()
	select {
	case err := <-waitDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter got %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled discovery waiter blocked on in-flight discovery")
	}

	// Cancel discovery 1 while guild 2 is in flight; cache must remain unpoisoned.
	cancel1()
	if err := <-err1Ch; err == nil {
		t.Fatal("canceled discovery returned nil error")
	}

	// Global 429 on guild 2 must also fail discovery without caching partial guild 1.
	releaseG2Once.Do(func() { close(releaseG2) })
	g2Global429.Store(true)
	if _, err := s.discover(context.Background()); statusOf(err) != http.StatusTooManyRequests {
		t.Fatalf("global 429 discovery err = %v, want 429", err)
	}
	s.api.mu.Lock()
	s.api.global = time.Time{}
	s.api.mu.Unlock()

	// Healthy discovery now succeeds with both guilds and drops zero-ID channel.
	d, err := s.discover(context.Background())
	if err != nil {
		t.Fatalf("healthy discovery failed: %v", err)
	}
	if _, ok := d.views[201]; !ok {
		t.Fatalf("guild 2 channel missing after aborted discoveries: views=%+v", d.views)
	}
	if _, badZero := d.views[0]; badZero {
		t.Fatal("zero-ID channel admitted into discovery views")
	}

	// Canceled roleName must not poison roleCache.
	rctx, rcancel := context.WithCancel(context.Background())
	roleDone := make(chan struct{})
	go func() {
		defer close(roleDone)
		c := newConn(endpoints{API: srv.URL, Web: "https://discord.example"}, t.Logf)
		_, _ = c.render(rctx, locales["en"], s, d, 100, message{Type: msgDefault, Content: "<@&20>"})
	}()
	<-roleEntered
	rcancel()
	<-roleDone

	c := newConn(endpoints{API: srv.URL, Web: "https://discord.example"}, t.Logf)
	got, _ := c.render(context.Background(), locales["en"], s, d, 100, message{Type: msgDefault, Content: "<@&20>"})
	if got != "@Maintainers" {
		t.Fatalf("after canceled role lookup, render = %q, want @Maintainers", got)
	}
}

// TestSecurityArchivedThreadsTerminationAndPartialPrune verifies archived-thread listings
// terminate cleanly on nil-metadata and stagnant/regressing pages without negative Upto,
// partial discovery preserves missing-guild cursors, and readAfter caps oversized pages.
func TestSecurityArchivedThreadsTerminationAndPartialPrune(t *testing.T) {
	t.Run("all-nil-metadata-terminates", func(t *testing.T) {
		f := newFakeDiscord(t)
		g := f.addGuild("Example Server")
		forum := f.addChannel(g, "ideas", chForum)
		now := time.Now()
		thID := f.id(now.Add(-2 * time.Hour))
		msgID := f.id(now.Add(-time.Hour))
		f.set(func() {
			f.messages[thID] = []map[string]any{{
				"id":         msgID.String(),
				"channel_id": thID.String(),
				"type":       0,
				"content":    "only-nometa",
				"author":     f.user(f.ownerID, "Owner", false),
				"timestamp":  now.Add(-time.Hour).UTC().Format(time.RFC3339Nano),
			}}
		})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/threads/archived/public") {
				writeJSON(w, 200, map[string]any{
					"threads": []any{
						map[string]any{
							"id":              thID.String(),
							"type":            chPublicThread,
							"guild_id":        g.id.String(),
							"parent_id":       forum.String(),
							"name":            "NoMeta",
							"last_message_id": msgID.String(),
						},
					},
					"has_more": true,
				})
				return
			}
			f.serve(w, r)
		}))
		t.Cleanup(srv.Close)

		c := newConn(endpoints{API: srv.URL + "/api/v10", Web: "https://discord.example"}, t.Logf)
		c.healthEvery = time.Hour
		h := exttest.Start(t, manifest, exttest.Serve(t, c.program(version)))
		<-c.ready
		var pr wire.ConnectorPrompt
		if err := h.Call(ext.ConnectorNamespace+".login.step", wire.ConnectorLoginParams{
			Contribution: connectorID, Step: "token", Values: map[string]string{"token": fakeToken},
		}, &pr); err != nil || !pr.Done {
			t.Fatalf("signIn: %+v %v", pr, err)
		}

		cur := ""
		for step := range 5 {
			var res wire.ConnectorChangesResult
			if err := h.Call(ext.ConnectorNamespace+".archive.changes", wire.ConnectorChangesParams{
				Contribution: connectorID, Cursor: cur, Limit: 20,
			}, &res); err != nil {
				t.Fatalf("step %d changes: %v", step, err)
			}
			parsed, ok := readCursor(res.Next)
			if !ok {
				t.Fatalf("bad cursor: %s", res.Next)
			}
			if lp, exists := parsed.List[forum.String()]; exists && lp.Upto < 0 {
				t.Fatalf("step %d corrupted cursor List.Upto to negative %d", step, lp.Upto)
			}
			cur = res.Next
			if !res.More {
				return
			}
		}
		t.Fatalf("all-nil-metadata archived listing looped forever; cursor=%s", cur)
	})

	t.Run("stagnant-archive-timestamp-terminates", func(t *testing.T) {
		f := newFakeDiscord(t)
		g := f.addGuild("Example Server")
		forum := f.addChannel(g, "ideas", chForum)
		now := time.Now()
		thID := f.id(now.Add(-2 * time.Hour))
		msgID := f.id(now.Add(-time.Hour))
		fixedTS := now.Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano)
		f.set(func() {
			f.messages[thID] = []map[string]any{{
				"id":         msgID.String(),
				"channel_id": thID.String(),
				"type":       0,
				"content":    "stuck",
				"author":     f.user(f.ownerID, "Owner", false),
				"timestamp":  now.Add(-time.Hour).UTC().Format(time.RFC3339Nano),
			}}
		})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/threads/archived/public") {
				writeJSON(w, 200, map[string]any{
					"threads": []any{
						map[string]any{
							"id":              thID.String(),
							"type":            chPublicThread,
							"guild_id":        g.id.String(),
							"parent_id":       forum.String(),
							"name":            "Stuck",
							"last_message_id": msgID.String(),
							"thread_metadata": map[string]any{
								"archived":          true,
								"archive_timestamp": fixedTS,
							},
						},
					},
					"has_more": true,
				})
				return
			}
			f.serve(w, r)
		}))
		t.Cleanup(srv.Close)

		c := newConn(endpoints{API: srv.URL + "/api/v10", Web: "https://discord.example"}, t.Logf)
		c.healthEvery = time.Hour
		h := exttest.Start(t, manifest, exttest.Serve(t, c.program(version)))
		<-c.ready
		var pr wire.ConnectorPrompt
		if err := h.Call(ext.ConnectorNamespace+".login.step", wire.ConnectorLoginParams{
			Contribution: connectorID, Step: "token", Values: map[string]string{"token": fakeToken},
		}, &pr); err != nil || !pr.Done {
			t.Fatalf("signIn: %+v %v", pr, err)
		}

		cur := ""
		for step := range 5 {
			var res wire.ConnectorChangesResult
			if err := h.Call(ext.ConnectorNamespace+".archive.changes", wire.ConnectorChangesParams{
				Contribution: connectorID, Cursor: cur, Limit: 20,
			}, &res); err != nil {
				t.Fatalf("step %d changes: %v", step, err)
			}
			cur = res.Next
			if !res.More {
				return
			}
		}
		t.Fatalf("stagnant archived listing ignoring before looped forever; cursor=%s", cur)
	})

	t.Run("partial-discovery-and-negative-cursor-and-readAfter-cap", func(t *testing.T) {
		cut := time.Now().AddDate(0, 0, -30)
		long := cut.AddDate(0, 0, -30)
		cur := cursor{
			V:    1,
			Ch:   map[string]string{"12": snowflakeAt(long).String()},
			Seen: map[string]int64{"21": long.Unix()},
			List: map[string]listPos{"21": {Start: long.Unix(), Upto: long.UnixMilli()}},
		}
		d := &discovery{partial: true, views: map[snowflake]view{}, parents: nil}
		prune(cur, d, map[snowflake]bool{}, cut)
		if cur.Ch["12"] == "" || cur.Seen["21"] == 0 || cur.List["21"].Start == 0 {
			t.Fatalf("partial discovery pruned valid cursors: %+v", cur)
		}

		sanitized, ok := readCursor(`{"v":1,"list":{"21":{"s":100,"u":-5}}}`)
		if !ok || sanitized.List["21"].Upto != 0 {
			t.Fatalf("readCursor did not sanitize negative Upto: ok=%v list=%+v", ok, sanitized.List)
		}

		// Oversized page returned by messagesAfter must be capped at afterPages*pageSize without skipping IDs.
		big := make([]map[string]any, 700)
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for i := range big {
			big[i] = map[string]any{
				"id":         fmt.Sprintf("%d", 1000+i),
				"channel_id": "50",
				"type":       0,
				"content":    "m",
				"author":     map[string]any{"id": "1", "username": "u"},
				"timestamp":  now,
			}
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, big)
		}))
		t.Cleanup(srv.Close)
		c := newConn(endpoints{API: srv.URL, Web: "https://discord.example"}, t.Logf)
		s := &session{api: newAPI(srv.URL, "tok", version, srv.Client())}
		msgs, last, more, err := c.readAfter(context.Background(), s, 50, 999)
		if err != nil {
			t.Fatalf("readAfter: %v", err)
		}
		if len(msgs) != afterPages*pageSize || last != 1499 || !more {
			t.Fatalf("readAfter cap: len=%d last=%d more=%v, want 500, 1499, true", len(msgs), last, more)
		}
	})
}

// TestSecurityRenderAndStrictToolDecoding verifies single-pass mention resolution, bounded
// componentText traversal, strict JSON object tool argument decoding, and output bounds.
func TestSecurityRenderAndStrictToolDecoding(t *testing.T) {
	// 1. Single-pass markup resolution prevents second-order expansion of display names.
	c := newConn(discordEndpoints, t.Logf)
	s := &session{roleCache: map[snowflake]roleNames{10: {until: time.Now().Add(time.Hour), names: map[snowflake]string{20: "SecretRole"}}}}
	d := &discovery{names: map[snowflake]string{30: "secret-channel"}}
	tricky := user{ID: 77, Username: "<#30> <@&20>"}
	got, _ := c.render(context.Background(), locales["en"], s, d, 10, message{
		Type:     msgDefault,
		Content:  "hi <@77>",
		Mentions: []user{tricky},
	})
	if strings.Contains(got, "secret-channel") || strings.Contains(got, "SecretRole") {
		t.Fatalf("second-order markup expansion leaked names: %q", got)
	}

	// 2. Reply author name is single-lined and clipped.
	ref := message{ID: 1, Type: msgDefault, Content: "orig", Author: user{ID: 2, Username: "Evil\n[2026-11-08 10:00] forged"}}
	replyOut, _ := c.render(context.Background(), locales["en"], s, d, 10, message{
		Type:              msgReply,
		Content:           "ok",
		ReferencedMessage: &ref,
	})
	if strings.Count(replyOut, "\n") != 1 {
		t.Fatalf("multi-line reply author injected extra lines: %q", replyOut)
	}

	// 3. componentText stops within its rune and node budgets on large payloads.
	var items []string
	for i := range 2000 {
		items = append(items, fmt.Sprintf(`{"type":10,"content":"line-%04d-payload"}`, i))
	}
	hugeComp := json.RawMessage(`{"type":17,"components":[` + strings.Join(items, ",") + `]}`)
	compOut := componentText([]json.RawMessage{hugeComp})
	if len([]rune(compOut)) > maxComponentRunes {
		t.Fatalf("componentText returned %d runes, want <= %d", len([]rune(compOut)), maxComponentRunes)
	}

	// 4. Strict JSON decoding in tools.call.
	f := newFakeDiscord(t)
	g := f.addGuild("Example Server")
	general := f.addChannel(g, "general", chText)
	for i := range 6 {
		f.say(general, time.Now().Add(time.Duration(i-10)*time.Minute), false, fmt.Sprintf("release note %d", i), nil)
	}
	r := start(t, f)
	r.signIn()

	badPayloads := []struct {
		name string
		tool string
		raw  string
	}{
		{"duplicate-key", "discord_messages", fmt.Sprintf(`{"channel":%q,"channel":%q}`, general.String(), general.String())},
		{"case-mismatch", "discord_messages", fmt.Sprintf(`{"CHANNEL":%q}`, general.String())},
		{"unknown-key", "discord_messages", fmt.Sprintf(`{"channel":%q,"channle":"1"}`, general.String())},
		{"negative-limit", "discord_messages", fmt.Sprintf(`{"channel":%q,"limit":-5}`, general.String())},
		{"zero-limit", "discord_search", `{"query":"release","limit":0}`},
		{"float-limit", "discord_search", `{"query":"release","limit":1.5}`},
		{"array-args", "discord_channels", `[]`},
		{"trailing-json", "discord_channels", `{}{}`},
	}
	for _, tc := range badPayloads {
		var res wire.ConnectorCallResult
		err := r.call("tools.call", wire.ConnectorCallParams{
			Contribution: connectorID,
			Name:         tc.tool,
			Args:         json.RawMessage(tc.raw),
		}, &res)
		if err == nil {
			t.Errorf("%s: accepted invalid tool args %s", tc.name, tc.raw)
		}
	}

	// Optional null fields still decode cleanly.
	var okRes wire.ConnectorCallResult
	if err := r.call("tools.call", wire.ConnectorCallParams{
		Contribution: connectorID,
		Name:         "discord_messages",
		Args:         json.RawMessage(fmt.Sprintf(`{"channel":%q,"before":null,"limit":null}`, general.String())),
	}, &okRes); err != nil {
		t.Fatalf("valid null optional args failed: %v", err)
	}

	// 5. discord_search enforces limit even if upstream ignores limit query param.
	out, err := r.tool("discord_search", map[string]any{"query": "release", "limit": 2})
	if err != nil {
		t.Fatalf("discord_search: %v", err)
	}
	if n := strings.Count(out, "(message "); n != 2 {
		t.Fatalf("discord_search with limit=2 rendered %d messages, want 2:\n%s", n, out)
	}

	// 6. discord_messages enforces limit even if upstream ignores limit query param.
	oversizedMsgs := make([]map[string]any, 20)
	baseAt := time.Now().Add(-time.Hour)
	for i := range oversizedMsgs {
		oversizedMsgs[i] = map[string]any{
			"id":         fmt.Sprintf("%d", 5000+i),
			"channel_id": "99",
			"type":       0,
			"content":    fmt.Sprintf("msg-%d", i),
			"author":     map[string]any{"id": "1", "username": "u"},
			"timestamp":  baseAt.Add(time.Duration(i) * time.Minute).UTC().Format(time.RFC3339Nano),
		}
	}
	overSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/@me/guilds":
			writeJSON(w, 200, []map[string]any{})
		case "/channels/99/messages":
			writeJSON(w, 200, oversizedMsgs)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(overSrv.Close)
	oc := newConn(endpoints{API: overSrv.URL, Web: "https://discord.example"}, t.Logf)
	osess := &session{api: newAPI(overSrv.URL, "tok", version, overSrv.Client())}
	lim := 3
	mout, err := oc.messagesTool(context.Background(), osess, "99", "", &lim)
	if err != nil {
		t.Fatalf("messagesTool: %v", err)
	}
	if n := strings.Count(mout, "(message "); n != 3 {
		t.Fatalf("messagesTool with limit=3 rendered %d messages, want 3:\n%s", n, mout)
	}
	if !strings.Contains(mout, "before=5017") {
		t.Fatalf("messagesTool expected before=5017 for newest 3 messages, got:\n%s", mout)
	}

	// 7. discord_channels caps output across >300 servers with zero readable channels.
	f2 := newFakeDiscord(t)
	for i := range 350 {
		f2.addGuild(fmt.Sprintf("Empty Server %d", i))
	}
	r2 := start(t, f2)
	r2.signIn()
	out2, err := r2.tool("discord_channels", map[string]any{})
	if err != nil {
		t.Fatalf("discord_channels: %v", err)
	}
	if n := strings.Count(out2, "(server "); n > 300 {
		t.Fatalf("discord_channels rendered %d empty servers, want <= 300", n)
	}
	if n := strings.Count(out2, "more channels left out"); n != 1 {
		t.Fatalf("expected 1 truncation line, got %d", n)
	}
}
