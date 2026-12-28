package main

import (
	"context"
	"encoding/json"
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
	"time"
)

func TestOpenLoginStartUsesRuntimeSnapshotDataDir(t *testing.T) {
	oldTransport := http.DefaultTransport
	http.DefaultTransport = redirectRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/oauth/authorize/qrcode" {
			return nil, fmt.Errorf("unexpected open platform path %s", req.URL.Path)
		}
		body := `{"sid":"sid-snapshot","qrCodeUrl":"https://example.invalid/qr"}`
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			Header:        make(http.Header),
			Body:          io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)),
			Request:       req,
		}, nil
	})
	defer func() { http.DefaultTransport = oldTransport }()

	dirs := []string{t.TempDir(), t.TempDir()}
	a := newApp()
	if _, err := a.init(context.Background(), initParamsWithAppID(dirs[0]), nil); err != nil {
		t.Fatal(err)
	}
	checkStart := func(out any) {
		m, ok := out.(map[string]any)
		if !ok {
			t.Errorf("openLoginStart returned %T", out)
			return
		}
		if m["status"] != loginWaiting {
			t.Errorf("openLoginStart status=%v message=%v want waiting", m["status"], m["message"])
			return
		}
		p, _ := m["qr_image_path"].(string)
		if p == "" {
			t.Errorf("openLoginStart missing qr_image_path: %v", m)
			return
		}
		inside := false
		for _, d := range dirs {
			clean := filepath.Clean(d) + string(filepath.Separator)
			if strings.HasPrefix(p, clean) {
				inside = true
				break
			}
		}
		if !inside {
			t.Errorf("qr_image_path=%q outside configured data dirs %v", p, dirs)
			return
		}
		if _, err := os.Stat(p); err != nil {
			t.Errorf("qr_image_path=%q not written: %v", p, err)
		}
	}
	initial, err := a.openLoginStart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checkStart(initial)

	start := make(chan struct{})
	var wg sync.WaitGroup
	var completed atomic.Int32
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 100; i++ {
			out, err := a.openLoginStart(context.Background())
			if err != nil {
				t.Errorf("openLoginStart: %v", err)
				return
			}
			m, _ := out.(map[string]any)
			if m != nil && m["status"] == loginWaiting {
				checkStart(out)
				completed.Add(1)
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 100; i++ {
			if _, err := a.init(context.Background(), initParamsWithAppID(dirs[i%2]), nil); err != nil {
				t.Errorf("init: %v", err)
				return
			}
		}
	}()
	close(start)
	wg.Wait()
	if completed.Load() == 0 {
		t.Log("no concurrent start stayed in the current generation; initial start covered the snapshot path")
	}
}

func TestOpenTokenRefreshSingleFlight(t *testing.T) {
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	if err := store.saveOpen(&openTokenRecord{
		AccessToken: "at-old", RefreshToken: "rt-old",
		ExpireAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	entered := make(chan struct{}, 16)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var wg sync.WaitGroup
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/access_token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hits.Add(1)
		entered <- struct{}{}
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at-new", "refresh_token": "rt-new", "expires_in": 3600,
		})
	}))
	defer func() {
		unblock()
		srv.Close()
		wg.Wait()
	}()

	c := newOpenClient(openCredentials{AppID: "app"}, store)
	c.base = srv.URL

	const callers = 8
	results := make(chan *openTokenRecord, callers)
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runOpenTokenCaller(c, results, errs)
		}()
	}
	waitUntil(t, 5*time.Second, "single-flight open refresh", func() bool {
		return hits.Load() > 1 || countBlockedGoroutines("runOpenTokenCaller") >= callers-1
	})
	if hits.Load() > 1 {
		unblock()
		wg.Wait()
		t.Fatalf("concurrent open token refresh started: HTTP hits=%d want 1", hits.Load())
	}
	unblock()
	wg.Wait()
	close(results)
	close(errs)

	for err := range errs {
		t.Fatalf("token() error: %v", err)
	}
	got := 0
	for rec := range results {
		got++
		if rec.AccessToken != "at-new" {
			t.Fatalf("token() returned access_token=%q want at-new", rec.AccessToken)
		}
	}
	if got != callers {
		t.Fatalf("token() results=%d want %d", got, callers)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("refresh HTTP hits=%d want 1", n)
	}
	persisted, err := store.loadOpen()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.AccessToken != "at-new" || persisted.RefreshToken != "rt-new" {
		t.Fatalf("persisted token=%+v want at-new/rt-new", persisted)
	}
}

func TestOpenTokenRefreshSerializesWithNewLoginSave(t *testing.T) {
	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	if err := store.saveOpen(&openTokenRecord{
		AccessToken: "at-old", RefreshToken: "rt-old",
		ExpireAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/access_token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at-refreshed", "refresh_token": "rt-refreshed", "expires_in": 3600,
		})
	}))
	defer func() {
		unblock()
		srv.Close()
	}()

	c := newOpenClient(openCredentials{AppID: "app"}, store)
	c.base = srv.URL

	refreshDone := make(chan error, 1)
	go func() {
		_, err := c.token(context.Background())
		refreshDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("open token refresh never entered")
	}

	saveDone := make(chan error, 1)
	go runOpenTokenSave(c, &openTokenRecord{
		AccessToken: "at-login", RefreshToken: "rt-login",
		ExpireAt: time.Now().Add(time.Hour),
	}, saveDone)
	waitUntil(t, 5*time.Second, "login save serialized with refresh", func() bool {
		if countBlockedGoroutines("runOpenTokenSave") >= 1 {
			return true
		}
		select {
		case err := <-saveDone:
			unblock()
			<-refreshDone
			t.Fatalf("login save completed while refresh was in flight (err=%v)", err)
			return false
		default:
			return false
		}
	})
	unblock()
	if err := <-saveDone; err != nil {
		t.Fatalf("saveToken: %v", err)
	}
	if err := <-refreshDone; err != nil {
		t.Fatalf("token: %v", err)
	}
	rec, err := store.loadOpen()
	if err != nil {
		t.Fatal(err)
	}
	if rec.AccessToken != "at-login" || rec.RefreshToken != "rt-login" {
		t.Fatalf("persisted token=%+v want newest login token", rec)
	}
}

func TestOpenLoginPollStaleGenerationDoesNotSaveToken(t *testing.T) {
	exchangeEntered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/qrcode/sid-1/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "LoginSuccess", "authCode": "code-1",
		})
	})
	mux.HandleFunc("/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		select {
		case exchangeEntered <- struct{}{}:
		default:
		}
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "stale-at", "refresh_token": "stale-rt", "expires_in": 3600,
		})
	})
	srv := httptest.NewServer(mux)
	defer func() {
		unblock()
		srv.Close()
	}()

	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	c := newOpenClient(openCredentials{AppID: "app", AppSecret: "secret"}, store)
	c.base = srv.URL
	var epoch atomic.Uint64
	epoch.Store(1)
	sess := newOpenAuthSession(c, dir, time.Now, &epoch, 1)
	sess.mu.Lock()
	sess.status = loginWaiting
	sess.qr = &openQRChallenge{SID: "sid-1", QRCodeURL: "https://example.invalid/qr", CodeVerifier: "verifier-1"}
	sess.mu.Unlock()

	type pollResult struct {
		out map[string]any
		err error
	}
	done := make(chan pollResult, 1)
	go func() {
		out, err := sess.poll(context.Background())
		done <- pollResult{out: out, err: err}
	}()
	select {
	case <-exchangeEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("open token exchange never entered")
	}
	epoch.Store(2)
	unblock()
	var res pollResult
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("open login poll did not return")
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.out["status"] != loginFailed {
		t.Fatalf("stale session status=%v want failed", res.out["status"])
	}
	if _, err := os.Stat(openTokenPath(store.path)); !os.IsNotExist(err) {
		t.Fatalf("stale generation wrote open token file (err=%v)", err)
	}
}

func TestOpenLoginPollStopsAfterTerminalStatus(t *testing.T) {
	var statusCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/qrcode/sid-expired/status" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		statusCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "QRCodeExpired"})
	}))
	defer srv.Close()

	dir := t.TempDir()
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	c := newOpenClient(openCredentials{AppID: "app"}, store)
	c.base = srv.URL
	sess := newOpenAuthSession(c, dir, time.Now, nil, 0)
	sess.mu.Lock()
	sess.status = loginWaiting
	sess.qr = &openQRChallenge{SID: "sid-expired", QRCodeURL: "https://example.invalid/qr", CodeVerifier: "verifier-1"}
	sess.mu.Unlock()

	out, err := sess.poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != loginExpired {
		t.Fatalf("first poll status=%v want expired", out["status"])
	}
	out, err = sess.poll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != loginExpired {
		t.Fatalf("second poll status=%v want expired", out["status"])
	}
	if got := statusCalls.Load(); got != 1 {
		t.Fatalf("status endpoint called %d times after terminal expired; want 1", got)
	}
}

func TestOpenLoginStartUsesPortableDataDirPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/authorize/qrcode" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sid": "sid-portable", "qrCodeUrl": "https://example.invalid/open-qr",
		})
	}))
	defer srv.Close()

	dir := t.TempDir() + string(filepath.Separator)
	store := &tokenStore{path: filepath.Join(dir, "official-token.json")}
	c := newOpenClient(openCredentials{AppID: "app"}, store)
	c.base = srv.URL
	sess := newOpenAuthSession(c, dir, time.Now, nil, 0)
	out, err := sess.start(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if out["status"] != loginWaiting {
		t.Fatalf("start status=%v want waiting", out["status"])
	}
	qrPath, _ := out["qr_image_path"].(string)
	if qrPath == "" {
		t.Fatalf("start returned no qr_image_path: %v", out)
	}
	want := filepath.Join(dir, "qrcode", filepath.Base(qrPath))
	if qrPath != want {
		t.Fatalf("qr_image_path=%q want portable path %q", qrPath, want)
	}
	if strings.Contains(qrPath, "//") {
		t.Fatalf("qr_image_path=%q contains doubled separators", qrPath)
	}
	if _, err := os.Stat(qrPath); err != nil {
		t.Fatalf("qr image missing at %q: %v", qrPath, err)
	}
}
