package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type memSecrets struct {
	mu   sync.Mutex
	data []byte
}

func (m *memSecrets) Load(context.Context) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.data, nil
}
func (m *memSecrets) Save(_ context.Context, d []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = d
	return nil
}
func (m *memSecrets) Delete(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = nil
	return nil
}

// The device flow against a made-up GitHub: straight to the code with the GitHub CLI's client ID (no step asks for
// one), waiting, slowing down, the token; it is kept sealed and used before a computer's gh login; signing out
// forgets it.
func TestDeviceLogin(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	polls, codes := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/login/device/code":
			codes++
			if r.Form.Get("client_id") != "178c6fc778ccc68e1d6a" {
				t.Errorf("device code asked with client_id %q", r.Form.Get("client_id"))
			}
			if r.Form.Get("scope") != "repo" {
				t.Errorf("scope %q", r.Form.Get("scope"))
			}
			_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
		case "/login/oauth/access_token":
			if r.Form.Get("client_id") != "178c6fc778ccc68e1d6a" {
				t.Errorf("token asked with client_id %q", r.Form.Get("client_id"))
			}
			polls++
			switch polls {
			case 1:
				_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
			case 2:
				_, _ = w.Write([]byte(`{"error":"slow_down","interval":10}`))
			default:
				_, _ = w.Write([]byte(`{"access_token":"gho_example","token_type":"bearer"}`))
			}
		case "/user":
			if r.Header.Get("Authorization") != "Bearer gho_example" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"login":"example-user"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	sec := &gatedSecrets{}
	c := New(Config{}, "", nil)
	c.web, c.api = srv.URL, srv.URL
	c.UseSecrets(sec)
	c.check(ctx)
	if st := c.Status(ctx); st.State != connectorwire.StateNotSignedIn || st.Error != notSignedIn || st.Via != "" {
		t.Fatalf("before: %+v", st)
	}

	p, err := c.LoginStep(ctx, "", nil)
	if err != nil || p.Step != "device" || p.Kind != connectorwire.PromptDeviceCode || len(p.Fields) != 0 ||
		p.UserCode != "ABCD-1234" || p.URL != "https://github.com/login/device" || p.Interval != 5 {
		t.Fatalf("first step %+v %v", p, err)
	}
	if !strings.Contains(p.Hint, "GitHub CLI") {
		t.Fatalf("the hint does not say the page shows GitHub CLI: %q", p.Hint)
	}
	if _, err := c.LoginStep(ctx, "client_id", map[string]string{"client_id": "Ov23liExample"}); err == nil {
		t.Fatal("a client_id step is still taken")
	}
	if p, _ = c.LoginStep(ctx, "device", nil); p.Step != "device" || p.Error != "" || p.Interval != 5 {
		t.Fatalf("pending %+v", p)
	}
	if p, _ = c.LoginStep(ctx, "device", nil); p.Interval != 10 {
		t.Fatalf("slow down %+v", p)
	}
	if p, err = c.LoginStep(ctx, "device", nil); err != nil || !p.Done || p.Account != "example-user" {
		t.Fatalf("done %+v %v", p, err)
	}
	if st := c.Status(ctx); st.State != connectorwire.StateOK || st.Via != "设备码登录" {
		t.Fatalf("after: %+v", st)
	}
	var kept deviceLogin
	_ = json.Unmarshal(sec.data, &kept)
	if kept.Token != "gho_example" || strings.Contains(string(sec.data), "client_id") {
		t.Fatalf("kept %s", sec.data)
	}
	if sec.saves != 2 {
		t.Fatalf("device login made %d saves, want one for the token and one for the account", sec.saves)
	}

	// A hub started again signs in from what it kept.
	c2 := New(Config{}, "", nil)
	c2.web, c2.api = srv.URL, srv.URL
	c2.UseSecrets(sec)
	c2.check(ctx)
	if st := c2.Status(ctx); st.State != connectorwire.StateOK {
		t.Fatalf("after a restart: %+v", st)
	}

	if err := c.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	kept = deviceLogin{}
	_ = json.Unmarshal(sec.data, &kept)
	if kept.Token != "" {
		t.Fatalf("after logout %+v", kept)
	}
	if sec.saves != 3 {
		t.Fatalf("login and logout made %d saves, want 3", sec.saves)
	}
	if st := c.Status(ctx); st.State != connectorwire.StateNotSignedIn {
		t.Fatalf("signed out: %+v", st)
	}
	// Signing in again starts at the code.
	if p, _ = c.LoginStep(ctx, "", nil); p.Kind != connectorwire.PromptDeviceCode {
		t.Fatalf("again %+v", p)
	}
	if p, err = c.LoginStep(ctx, "device", nil); err != nil || !p.Done || sec.saves != 4 {
		t.Fatalf("signing back in with the same token: done=%t, saves=%d, err=%v", p.Done, sec.saves, err)
	}
	mu.Lock()
	if codes != 2 {
		t.Errorf("device codes asked %d times, want 2", codes)
	}
	mu.Unlock()
	if strings.Contains(string(sec.data), "dc1") {
		t.Fatal("the device code was kept")
	}
}

// A hub from before #1089 kept the user's own OAuth App's client ID next to the token: the token still signs in, the
// client ID is never sent (a new sign-in uses the GitHub CLI's), and the next save drops it.
func TestDeviceLoginOldClientID(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/login/device/code":
			if got := r.Form.Get("client_id"); got != ghCLIClientID {
				t.Errorf("client_id %q", got)
			}
			_, _ = w.Write([]byte(`{"device_code":"dc2","user_code":"WXYZ-9876","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
		case "/user":
			if r.Header.Get("Authorization") != "Bearer gho_old" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"login":"example-user"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	sec := &memSecrets{data: []byte(`{"client_id":"Ov23liExample","token":"gho_old"}`)}
	c := New(Config{}, "", nil)
	c.web, c.api = srv.URL, srv.URL
	c.UseSecrets(sec)
	c.check(ctx)
	if st := c.Status(ctx); st.State != connectorwire.StateOK || st.Account != "example-user" {
		t.Fatalf("the old token: %+v", st)
	}
	if err := c.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sec.data), "Ov23liExample") {
		t.Fatalf("the old client ID stayed: %s", sec.data)
	}
	p, err := c.LoginStep(ctx, "", nil)
	if err != nil || p.UserCode != "WXYZ-9876" {
		t.Fatalf("sign in again %+v %v", p, err)
	}
}

// GitHub refusing to give a code is an error, not a step that asks for something.
func TestDeviceLoginRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"error":"unauthorized_client"}`))
	}))
	t.Cleanup(srv.Close)
	c := New(Config{}, "", nil)
	c.web, c.api = srv.URL, srv.URL
	c.UseSecrets(&memSecrets{})
	p, err := c.LoginStep(context.Background(), "", nil)
	if err == nil || !strings.Contains(err.Error(), "unauthorized_client") || p.Step != "" || len(p.Fields) != 0 {
		t.Fatalf("refused: %+v %v", p, err)
	}
	for _, lang := range i18n.Langs {
		want := i18n.T(lang, "connector-github.no_device_code", i18n.Args{"reason": "unauthorized_client"})
		if got := apierr.LocalizedBody(http.StatusBadGateway, "", err, lang)["error"]; got != want {
			t.Errorf("%s: refused reads %q, want %q", lang, got, want)
		}
	}
}

// The device sign-in's hint, notes and refusals read in the request's language; a request without one reads the
// hub's default language, as the text did before it moved into the catalog (#27382).
func TestDeviceLoginLanguage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/device/code":
			_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
		case "/login/oauth/access_token":
			_, _ = w.Write([]byte(`{"error":"access_denied"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	for _, lang := range append([]i18n.Lang{""}, i18n.Langs...) {
		t.Run(string(lang), func(t *testing.T) {
			ctx := i18n.With(context.Background(), lang)
			want := func(key string) string { return i18n.T(lang.Or(i18n.Default), key) }
			c := New(Config{}, "", nil)
			c.web, c.api = srv.URL, srv.URL
			c.UseSecrets(&memSecrets{})
			c.acct.Choose(gh.DefaultSource("box"))
			if p, err := c.LoginStep(ctx, "device", nil); err != nil || p.Error != want("connector-github.choose_device") {
				t.Fatalf("device step under a computer's gh: %+v %v", p, err)
			}
			c.UseDevice()
			p, err := c.LoginStep(ctx, "", nil)
			if err != nil || p.Hint != want("connector-github.device_hint") {
				t.Fatalf("first step %+v %v", p, err)
			}
			p, err = c.LoginStep(ctx, "device", nil)
			if err != nil || p.Error != want("connector-github.access_denied") || p.Hint != want("connector-github.device_hint") {
				t.Fatalf("denied %+v %v", p, err)
			}
		})
	}
	if i18n.T(i18n.En, "connector-github.device_hint") == i18n.T(i18n.Default, "connector-github.device_hint") {
		t.Fatal("the English hint is the default language's")
	}
}

// Given back by an extension that held the id (#2830), the connector reads the sign-in again: the extension may have
// signed in under the same id meanwhile.
func TestReloadReadsTheSignInAgain(t *testing.T) {
	ctx := context.Background()
	sec := &memSecrets{}
	c := New(Config{}, "", nil)
	c.UseSecrets(sec)
	if d := c.deviceState(ctx); d.Token != "" {
		t.Fatal("nothing stored yet")
	}
	sec.data = []byte(`{"token":"gho_new"}`) // the extension signed in
	if d := c.deviceState(ctx); d.Token != "" {
		t.Fatal("read once: the old state until reloaded")
	}
	c.Reload()
	if d := c.deviceState(ctx); d.Token != "gho_new" {
		t.Fatalf("after Reload: %+v", d)
	}
}

func TestDeviceSaveUsesReloadedBaseline(t *testing.T) {
	ctx := context.Background()
	c := New(Config{}, "", nil)
	first := &gatedSecrets{data: []byte(`{"token":"synthetic-first"}`)}
	c.UseSecrets(first)
	_ = c.deviceState(ctx)
	first.data = []byte(`{"token":"synthetic-reloaded"}`)
	c.Reload()

	if err := c.saveDevice(ctx, func(d *deviceLogin) { d.Token = "synthetic-reloaded" }); err != nil || first.saves != 0 {
		t.Fatalf("unchanged reloaded state made %d saves, want 0: %v", first.saves, err)
	}
	if err := c.saveDevice(ctx, func(d *deviceLogin) { d.Token = "synthetic-first" }); err != nil || first.saves != 1 {
		t.Fatalf("restoring the first value made %d saves, want 1: %v", first.saves, err)
	}

	second := &gatedSecrets{data: []byte(`{"token":"synthetic-second"}`)}
	c.UseSecrets(second)
	if err := c.saveDevice(ctx, func(d *deviceLogin) { d.Token = "synthetic-second" }); err != nil || second.saves != 0 {
		t.Fatalf("unchanged state after rebinding made %d saves, want 0: %v", second.saves, err)
	}
	if err := c.saveDevice(ctx, func(d *deviceLogin) { d.Token = "synthetic-first" }); err != nil || second.saves != 1 {
		t.Fatalf("changing the rebound store made %d saves, want 1: %v", second.saves, err)
	}
}

func pendingDeviceCode(t *testing.T) *devicePending {
	t.Helper()
	post := gh.DeviceFlow(func(_ context.Context, _ string, _ url.Values, out any) error {
		return json.Unmarshal([]byte(`{"device_code":"example-code","expires_in":60}`), out)
	})
	p, err := post.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Both device-code requests use the web host; transport failures must identify the hub's egress and keep secrets private.
func TestDeviceLoginNetworkFailure(t *testing.T) {
	for _, step := range []string{"", "device"} {
		for _, cause := range []error{context.DeadlineExceeded, errors.New("dial tcp: connection refused"),
			errors.New("proxyconnect tcp: http://proxy-user:proxy-password@proxy.example.com:3128 " + oldToken)} {
			t.Run(step+"/"+cause.Error(), func(t *testing.T) {
				c := New(Config{}, "", nil)
				c.pending = pendingDeviceCode(t)
				c.client = &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.Host != "github.com" {
						t.Errorf("host = %s", r.URL.Host)
					}
					return nil, cause
				})}
				p, err := c.LoginStep(context.Background(), step, nil)
				if err == nil || p.Done || p.UserCode != "" {
					t.Fatalf("prompt = %+v, error = %v", p, err)
				}
				for _, lang := range i18n.Langs {
					body := apierr.LocalizedBody(http.StatusBadGateway, "", err, lang)
					message := body["error"].(string)
					for _, want := range []string{"github.com", "github.proxy", "manager.json"} {
						if !strings.Contains(message, want) {
							t.Errorf("%s missing %s: %s", lang, want, message)
						}
					}
					for _, secret := range []string{"proxy.example.com", "proxy-user", "proxy-password", "3128", oldToken} {
						if strings.Contains(message, secret) {
							t.Errorf("%s exposed network details", lang)
						}
					}
				}
			})
		}
	}
}

// Concurrent device-login polls receiving slow_down and authorization_pending must not race on pending.interval.
func TestPollDeviceConcurrentIntervalRace(t *testing.T) {
	ctx := context.Background()
	const workers = 8
	var (
		mu       sync.Mutex
		n        int
		released = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/device/code":
			_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
		case "/login/oauth/access_token":
			mu.Lock()
			n++
			idx := n
			ch := released
			if n == workers {
				close(released)
			}
			mu.Unlock()
			<-ch
			if idx%2 == 0 {
				_, _ = w.Write([]byte(`{"error":"slow_down","interval":10}`))
				return
			}
			_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	c := New(Config{}, "", nil)
	c.web, c.api = srv.URL, srv.URL
	c.UseSecrets(&memSecrets{})
	if _, err := c.LoginStep(ctx, "", nil); err != nil {
		t.Fatalf("start device: %v", err)
	}

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := c.LoginStep(ctx, "device", nil)
			if err != nil {
				t.Errorf("poll device: %v", err)
				return
			}
			if p.Step != "device" || p.Interval < 5 {
				t.Errorf("unexpected prompt: %+v", p)
			}
		}()
	}
	wg.Wait()
}

type gatedSecrets struct {
	mu      sync.Mutex
	data    []byte
	saveErr error
	onLoad  func(call int, data []byte) ([]byte, error)
	onSave  func(call int, data []byte) error
	loads   int
	saves   int
}

func (g *gatedSecrets) Load(context.Context) ([]byte, error) {
	g.mu.Lock()
	g.loads++
	call := g.loads
	data := append([]byte(nil), g.data...)
	hook := g.onLoad
	g.mu.Unlock()
	if hook != nil {
		return hook(call, data)
	}
	return data, nil
}

func (g *gatedSecrets) Save(_ context.Context, d []byte) error {
	g.mu.Lock()
	g.saves++
	call := g.saves
	hook := g.onSave
	err := g.saveErr
	g.mu.Unlock()
	if hook != nil {
		if herr := hook(call, d); herr != nil {
			return herr
		}
	}
	if err != nil {
		return err
	}
	g.mu.Lock()
	g.data = append([]byte(nil), d...)
	g.mu.Unlock()
	return nil
}

func (g *gatedSecrets) Delete(context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.data = nil
	return nil
}

func TestDeviceStateStaleLoadDoesNotResurrectLogoutOrClobberLogin(t *testing.T) {
	ctx := context.Background()

	t.Run("stale load does not resurrect logged-out token", func(t *testing.T) {
		loadStarted := make(chan struct{})
		releaseLoad := make(chan struct{})
		sec := &gatedSecrets{
			data: []byte(`{"token":"gho_old"}`),
			onLoad: func(call int, data []byte) ([]byte, error) {
				if call == 1 {
					close(loadStarted)
					<-releaseLoad
				}
				return data, nil
			},
		}
		c := New(Config{}, "", nil)
		c.UseSecrets(sec)

		loadDone := make(chan deviceLogin, 1)
		go func() { loadDone <- c.deviceState(ctx) }()
		<-loadStarted

		if err := c.forgetDevice(ctx); err != nil {
			t.Fatalf("forgetDevice: %v", err)
		}

		close(releaseLoad)
		<-loadDone

		if got := c.deviceState(ctx).Token; got != "" {
			t.Fatalf("stale load resurrected logged-out token %q", got)
		}
		if err := c.saveDevice(ctx, func(d *deviceLogin) {
			d.Account = &accountRecord{Login: "alice"}
		}); err != nil {
			t.Fatalf("saveDevice after logout: %v", err)
		}
		var persisted deviceLogin
		_ = json.Unmarshal(sec.data, &persisted)
		if persisted.Token != "" {
			t.Fatalf("subsequent save re-persisted logged-out token %q", persisted.Token)
		}
	})

	t.Run("stale load does not overwrite newer saveDevice login", func(t *testing.T) {
		loadStarted := make(chan struct{})
		releaseLoad := make(chan struct{})
		sec := &gatedSecrets{
			data: []byte(`{}`),
			onLoad: func(call int, data []byte) ([]byte, error) {
				if call == 1 {
					close(loadStarted)
					<-releaseLoad
				}
				return data, nil
			},
		}
		c := New(Config{}, "", nil)
		c.UseSecrets(sec)

		loadDone := make(chan deviceLogin, 1)
		go func() { loadDone <- c.deviceState(ctx) }()
		<-loadStarted

		if err := c.saveDevice(ctx, func(d *deviceLogin) { d.Token = "gho_fresh" }); err != nil {
			t.Fatalf("saveDevice: %v", err)
		}

		close(releaseLoad)
		<-loadDone

		if got := c.deviceState(ctx).Token; got != "gho_fresh" {
			t.Fatalf("stale load overwrote saved token: got %q, want %q", got, "gho_fresh")
		}
	})

	t.Run("stale load does not mask Reload", func(t *testing.T) {
		loadStarted := make(chan struct{})
		releaseLoad := make(chan struct{})
		sec := &gatedSecrets{
			data: []byte(`{"token":"gho_before"}`),
			onLoad: func(call int, data []byte) ([]byte, error) {
				if call == 1 {
					close(loadStarted)
					<-releaseLoad
				}
				return data, nil
			},
		}
		c := New(Config{}, "", nil)
		c.UseSecrets(sec)

		loadDone := make(chan deviceLogin, 1)
		go func() { loadDone <- c.deviceState(ctx) }()
		<-loadStarted

		sec.mu.Lock()
		sec.data = []byte(`{"token":"gho_after"}`)
		sec.mu.Unlock()
		c.Reload()

		close(releaseLoad)
		<-loadDone

		if got := c.deviceState(ctx).Token; got != "gho_after" {
			t.Fatalf("stale load masked Reload: got %q, want %q", got, "gho_after")
		}
	})
}

func TestSaveDeviceFailureDoesNotPoisonInMemoryState(t *testing.T) {
	ctx := context.Background()

	t.Run("unchanged save restores memory after a failed logout", func(t *testing.T) {
		sec := &gatedSecrets{data: []byte(`{"token":"synthetic-login"}`), saveErr: errors.New("disk full")}
		c := New(Config{}, "", nil)
		c.UseSecrets(sec)
		if err := c.forgetDevice(ctx); err == nil || c.deviceState(ctx).Token != "" {
			t.Fatalf("failed logout should clear the in-memory token: %v", err)
		}
		sec.saveErr = nil
		if err := c.saveDevice(ctx, func(d *deviceLogin) { d.Token = "synthetic-login" }); err != nil || sec.saves != 1 {
			t.Fatalf("saving the persisted token: saves=%d, err=%v, want no additional save", sec.saves, err)
		}
		if got := c.deviceState(ctx).Token; got != "synthetic-login" {
			t.Fatalf("sign-in did not restore the token in memory: %q", got)
		}
		if err := c.forgetDevice(ctx); err != nil || sec.saves != 2 || string(sec.data) != `{}` {
			t.Fatalf("second logout: saves=%d, kept=%s, err=%v", sec.saves, sec.data, err)
		}
	})

	t.Run("failed token save does not leave unsaved token in memory", func(t *testing.T) {
		sec := &gatedSecrets{data: []byte(`{}`), saveErr: errors.New("disk full")}
		c := New(Config{}, "", nil)
		c.UseSecrets(sec)

		if err := c.saveDevice(ctx, func(d *deviceLogin) { d.Token = "gho_unsaved" }); err == nil {
			t.Fatal("expected saveDevice error")
		}
		if got := c.deviceState(ctx).Token; got != "" {
			t.Fatalf("failed save poisoned in-memory token: got %q, want empty", got)
		}
	})

	t.Run("failed message cursor save does not poison previousMessageLast", func(t *testing.T) {
		sec := &gatedSecrets{data: []byte(`{}`), saveErr: errors.New("disk full")}
		c := New(Config{}, "", nil)
		c.UseSecrets(sec)

		last := `gh-message:{"at":"2026-12-01T00:00:00Z","ids":["comment:1"]}`
		now := time.Now()
		if err := c.saveMessageCursors(ctx, map[string]inboxMessageRecord{
			"org/repo#1": {Last: last, Seen: now},
		}, 0, now); err == nil {
			t.Fatal("expected saveMessageCursors error")
		}
		if got := c.previousMessageLast(ctx, "org/repo#1"); got != "" {
			t.Fatalf("failed save poisoned previousMessageLast: got %q, want empty", got)
		}
	})

	t.Run("concurrent forgetDevice during in-flight save preserves both logout and account update", func(t *testing.T) {
		saveStarted := make(chan struct{})
		releaseSave := make(chan struct{})
		sec := &gatedSecrets{
			data: []byte(`{"token":"gho_old"}`),
			onSave: func(call int, _ []byte) error {
				if call == 1 {
					close(saveStarted)
					<-releaseSave
				}
				return nil
			},
		}
		c := New(Config{}, "", nil)
		c.UseSecrets(sec)
		if got := c.deviceState(ctx).Token; got != "gho_old" {
			t.Fatalf("initial token = %q", got)
		}

		saveDone := make(chan error, 1)
		go func() {
			saveDone <- c.saveDevice(ctx, func(d *deviceLogin) {
				d.Account = &accountRecord{Login: "alice"}
			})
		}()
		<-saveStarted

		forgetDone := make(chan error, 1)
		go func() {
			forgetDone <- c.forgetDevice(ctx)
		}()
		// Wait until forgetDevice has cleared the in-memory token before releasing the first save.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if c.deviceState(ctx).Token == "" {
				break
			}
			runtime.Gosched()
		}
		if got := c.deviceState(ctx).Token; got != "" {
			close(releaseSave)
			t.Fatalf("forgetDevice did not clear token in memory before save released: %q", got)
		}
		close(releaseSave)
		if err := <-saveDone; err != nil {
			t.Fatalf("saveDevice: %v", err)
		}
		if err := <-forgetDone; err != nil {
			t.Fatalf("forgetDevice: %v", err)
		}

		got := c.deviceState(ctx)
		if got.Token != "" {
			t.Fatalf("token resurrected after concurrent save + forget: %q", got.Token)
		}
		if got.Account == nil || got.Account.Login != "alice" {
			t.Fatalf("account lost after concurrent save + forget: %+v", got.Account)
		}
		var persisted deviceLogin
		sec.mu.Lock()
		raw := append([]byte(nil), sec.data...)
		sec.mu.Unlock()
		_ = json.Unmarshal(raw, &persisted)
		if persisted.Token != "" || persisted.Account == nil || persisted.Account.Login != "alice" {
			t.Fatalf("persisted = %+v", persisted)
		}
	})
}

func TestPollDeviceIgnoresSupersededFlow(t *testing.T) {
	ctx := context.Background()

	t.Run("UseMachine during in-flight token poll does not persist or hijack machine auth", func(t *testing.T) {
		pollStarted := make(chan struct{})
		releasePoll := make(chan struct{})
		var (
			mu       sync.Mutex
			seenAuth []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/device/code":
				_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
			case "/login/oauth/access_token":
				close(pollStarted)
				<-releasePoll
				_, _ = w.Write([]byte(`{"access_token":"gho_abandoned","token_type":"bearer"}`))
			case "/user":
				auth := r.Header.Get("Authorization")
				mu.Lock()
				seenAuth = append(seenAuth, auth)
				mu.Unlock()
				switch auth {
				case "Bearer gho_machine":
					_, _ = w.Write([]byte(`{"login":"mac-user"}`))
				case "Bearer gho_abandoned":
					_, _ = w.Write([]byte(`{"login":"device-user"}`))
				default:
					w.WriteHeader(http.StatusUnauthorized)
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		sec := &gatedSecrets{}
		c := New(Config{}, "", nil)
		c.web, c.api = srv.URL, srv.URL
		c.UseSecrets(sec)
		if _, err := c.LoginStep(ctx, "", nil); err != nil {
			t.Fatalf("start device: %v", err)
		}

		type pollResult struct {
			p   connectorwire.Prompt
			err error
		}
		pollDone := make(chan pollResult, 1)
		go func() {
			p, err := c.LoginStep(ctx, "device", nil)
			pollDone <- pollResult{p: p, err: err}
		}()
		<-pollStarted

		c.UseMachine(ctx, "mac", "Mac", func(context.Context, string) (string, error) {
			return "gho_machine", nil
		})
		close(releasePoll)

		res := <-pollDone
		if res.err != nil {
			t.Fatalf("pollDevice err = %v", res.err)
		}
		if res.p.Done {
			t.Fatalf("stale pollDevice completed after UseMachine: %+v", res.p)
		}
		if c.Source() != SourceMachine {
			t.Fatalf("source = %q, want %q", c.Source(), SourceMachine)
		}
		if got := c.deviceState(ctx).Token; got != "" {
			t.Fatalf("stale pollDevice left device token in memory: %q", got)
		}
		sec.mu.Lock()
		raw := append([]byte(nil), sec.data...)
		saves := sec.saves
		sec.mu.Unlock()
		var kept deviceLogin
		_ = json.Unmarshal(raw, &kept)
		if kept.Token != "" || saves != 0 {
			t.Fatalf("stale pollDevice persisted token: saves=%d data=%s", saves, raw)
		}

		c.check(ctx)
		if st := c.Status(ctx); st.State != connectorwire.StateOK || st.Account != "mac-user" {
			t.Fatalf("status after UseMachine = %+v, want mac-user", st)
		}
		mu.Lock()
		gotAuth := append([]string(nil), seenAuth...)
		mu.Unlock()
		for _, auth := range gotAuth {
			if auth == "Bearer gho_abandoned" {
				t.Fatalf("machine connector sent abandoned device token: %v", gotAuth)
			}
		}
	})

	t.Run("Logout during in-flight token poll does not resurrect session", func(t *testing.T) {
		pollStarted := make(chan struct{})
		releasePoll := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/device/code":
				_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
			case "/login/oauth/access_token":
				close(pollStarted)
				<-releasePoll
				_, _ = w.Write([]byte(`{"access_token":"gho_abandoned","token_type":"bearer"}`))
			case "/user":
				_, _ = w.Write([]byte(`{"login":"device-user"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		sec := &gatedSecrets{}
		c := New(Config{}, "", nil)
		c.web, c.api = srv.URL, srv.URL
		c.UseSecrets(sec)
		if _, err := c.LoginStep(ctx, "", nil); err != nil {
			t.Fatalf("start device: %v", err)
		}

		type pollResult struct {
			p   connectorwire.Prompt
			err error
		}
		pollDone := make(chan pollResult, 1)
		go func() {
			p, err := c.LoginStep(ctx, "device", nil)
			pollDone <- pollResult{p: p, err: err}
		}()
		<-pollStarted

		if err := c.Logout(ctx); err != nil {
			t.Fatalf("Logout: %v", err)
		}
		close(releasePoll)

		res := <-pollDone
		if res.err != nil {
			t.Fatalf("pollDevice err = %v", res.err)
		}
		if res.p.Done {
			t.Fatalf("stale pollDevice completed after Logout: %+v", res.p)
		}
		if got := c.deviceState(ctx).Token; got != "" {
			t.Fatalf("Logout token resurrected in memory: %q", got)
		}
		sec.mu.Lock()
		raw := append([]byte(nil), sec.data...)
		saves := sec.saves
		sec.mu.Unlock()
		var kept deviceLogin
		_ = json.Unmarshal(raw, &kept)
		if kept.Token != "" || saves != 0 {
			t.Fatalf("Logout token persisted: saves=%d data=%s", saves, raw)
		}
		c.check(ctx)
		if st := c.Status(ctx); st.State != connectorwire.StateNotSignedIn {
			t.Fatalf("status after Logout = %+v, want StateNotSignedIn", st)
		}
	})

	t.Run("Logout during in-flight pollDevice secrets save erases persisted token", func(t *testing.T) {
		saveStarted := make(chan struct{})
		releaseSave := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/device/code":
				_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
			case "/login/oauth/access_token":
				_, _ = w.Write([]byte(`{"access_token":"gho_abandoned","token_type":"bearer"}`))
			case "/user":
				_, _ = w.Write([]byte(`{"login":"device-user"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		sec := &gatedSecrets{
			data: []byte(`{}`),
			onSave: func(call int, _ []byte) error {
				if call == 1 {
					close(saveStarted)
					<-releaseSave
				}
				return nil
			},
		}
		c := New(Config{}, "", nil)
		c.web, c.api = srv.URL, srv.URL
		c.UseSecrets(sec)
		_ = c.deviceState(ctx)
		if _, err := c.LoginStep(ctx, "", nil); err != nil {
			t.Fatalf("start device: %v", err)
		}

		type pollResult struct {
			p   connectorwire.Prompt
			err error
		}
		pollDone := make(chan pollResult, 1)
		go func() {
			p, err := c.LoginStep(ctx, "device", nil)
			pollDone <- pollResult{p: p, err: err}
		}()
		<-saveStarted

		logoutDone := make(chan error, 1)
		go func() {
			logoutDone <- c.Logout(ctx)
		}()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			c.mu.Lock()
			cleared := c.pending == nil
			c.mu.Unlock()
			if cleared {
				break
			}
			runtime.Gosched()
		}
		close(releaseSave)

		if err := <-logoutDone; err != nil {
			t.Fatalf("Logout: %v", err)
		}
		res := <-pollDone
		if res.err != nil {
			t.Fatalf("pollDevice err = %v", res.err)
		}
		if res.p.Done {
			t.Fatalf("pollDevice reported Done after concurrent Logout during save: %+v", res.p)
		}
		if got := c.deviceState(ctx).Token; got != "" {
			t.Fatalf("token remained in memory after concurrent Logout: %q", got)
		}
		sec.mu.Lock()
		raw := append([]byte(nil), sec.data...)
		sec.mu.Unlock()
		var kept deviceLogin
		_ = json.Unmarshal(raw, &kept)
		if kept.Token != "" {
			t.Fatalf("token remained persisted after concurrent Logout: %s", raw)
		}
		c.check(ctx)
		if st := c.Status(ctx); st.State != connectorwire.StateNotSignedIn {
			t.Fatalf("status after concurrent Logout = %+v, want StateNotSignedIn", st)
		}
	})

	t.Run("UseMachine during in-flight poll error does not restart device flow", func(t *testing.T) {
		pollStarted := make(chan struct{})
		releasePoll := make(chan struct{})
		var (
			mu    sync.Mutex
			codes int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/device/code":
				mu.Lock()
				codes++
				mu.Unlock()
				_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
			case "/login/oauth/access_token":
				close(pollStarted)
				<-releasePoll
				_, _ = w.Write([]byte(`{"error":"access_denied"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		c := New(Config{}, "", nil)
		c.web, c.api = srv.URL, srv.URL
		c.UseSecrets(&memSecrets{})
		if _, err := c.LoginStep(ctx, "", nil); err != nil {
			t.Fatalf("start device: %v", err)
		}

		pollDone := make(chan error, 1)
		go func() {
			_, err := c.LoginStep(ctx, "device", nil)
			pollDone <- err
		}()
		<-pollStarted

		c.UseMachine(ctx, "mac", "Mac", func(context.Context, string) (string, error) {
			return "gho_machine", nil
		})
		close(releasePoll)

		if err := <-pollDone; err != nil {
			t.Fatalf("pollDevice err = %v", err)
		}
		mu.Lock()
		gotCodes := codes
		mu.Unlock()
		if gotCodes != 1 {
			t.Fatalf("stale pollDevice requested %d device codes, want 1", gotCodes)
		}
		c.mu.Lock()
		pending := c.pending
		c.mu.Unlock()
		if pending != nil {
			t.Fatalf("stale pollDevice installed pending device code after UseMachine: %+v", pending)
		}
	})

	t.Run("restarted device flow is not clobbered by stale poll", func(t *testing.T) {
		pollStarted := make(chan struct{})
		releasePoll := make(chan struct{})
		var (
			mu    sync.Mutex
			codes int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login/device/code":
				mu.Lock()
				codes++
				n := codes
				mu.Unlock()
				if n == 1 {
					_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"FIRST-1111","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
					return
				}
				_, _ = w.Write([]byte(`{"device_code":"dc2","user_code":"SECOND-2222","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
			case "/login/oauth/access_token":
				close(pollStarted)
				<-releasePoll
				_, _ = w.Write([]byte(`{"error":"expired_token"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		c := New(Config{}, "", nil)
		c.web, c.api = srv.URL, srv.URL
		c.UseSecrets(&memSecrets{})
		if _, err := c.LoginStep(ctx, "", nil); err != nil {
			t.Fatalf("start first device flow: %v", err)
		}

		type pollResult struct {
			p   connectorwire.Prompt
			err error
		}
		pollDone := make(chan pollResult, 1)
		go func() {
			p, err := c.LoginStep(ctx, "device", nil)
			pollDone <- pollResult{p: p, err: err}
		}()
		<-pollStarted

		p2, err := c.LoginStep(ctx, "", nil)
		if err != nil || p2.UserCode != "SECOND-2222" {
			t.Fatalf("start second device flow: %+v %v", p2, err)
		}
		close(releasePoll)

		res := <-pollDone
		if res.err != nil {
			t.Fatalf("stale pollDevice err = %v", res.err)
		}
		if res.p.UserCode != "SECOND-2222" {
			t.Fatalf("stale pollDevice returned %+v, want active prompt SECOND-2222", res.p)
		}
		mu.Lock()
		gotCodes := codes
		mu.Unlock()
		if gotCodes != 2 {
			t.Fatalf("stale pollDevice requested %d device codes, want 2", gotCodes)
		}
		c.mu.Lock()
		pending := c.pending
		c.mu.Unlock()
		if pending == nil || devicePrompt(pending, "", "").UserCode != "SECOND-2222" {
			t.Fatal("active pending flow clobbered")
		}
	})
}

func TestGitHubRedirectKeepsCredentialsOnOrigin(t *testing.T) {
	download := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Method != http.MethodGet {
			t.Error("another origin received credentials or an OAuth form")
		}
		_, _ = w.Write([]byte("log"))
	}))
	t.Cleanup(download.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, download.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(api.Close)
	c := New(Config{APIRoot: api.URL}, "", nil)
	c.web = api.URL
	c.UseSecrets(&memSecrets{data: []byte(`{"token":"synthetic-device"}`)})
	if got, err := c.raw(t.Context(), "/logs"); err != nil || got != "log" {
		t.Fatal("signed download redirect failed", err)
	}
	c.pending = pendingDeviceCode(t)
	if _, err := c.LoginStep(t.Context(), "device", nil); err == nil {
		t.Fatal("allowed an OAuth redirect")
	}
}
