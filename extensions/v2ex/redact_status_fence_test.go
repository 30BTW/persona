package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"pgregory.net/rapid"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProxyCredentialsRedactedInErrorsStatusAndLogs(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://envuser:EnvProxyPass99@proxy.internal:8080")

	a := newApp()
	var logged []string
	a.logf = func(format string, args ...any) {
		logged = append(logged, strings.TrimSpace(strings.ReplaceAll(format, "%s", "")+" "+strings.Join(stringify(args), " ")))
	}
	a.site = newSite("https://v2ex.example.invalid/api")
	a.site.http = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  "Get",
				URL: r.URL.String(),
				Err: errors.New("proxyconnect tcp: http://alice:p@ssword42@proxy.internal:8080 Proxy-Authorization: Basic dXNlcjpzZWNyZXQ= EnvProxyPass99"),
			}
		}),
	}
	if _, err := a.init(context.Background(), &ext.Init{}, nil); err != nil {
		t.Fatal(err)
	}

	_, err := a.read(context.Background(), "/topics/hot.json", 0)
	if err == nil {
		t.Fatal("read succeeded, want error")
	}
	st := a.status()
	if st.State != "error" {
		t.Fatalf("status state = %q, want error", st.State)
	}
	allLogs := strings.Join(logged, "\n")
	for _, secret := range []string{"alice", "p@ssword42", "ssword42", "dXNlcjpzZWNyZXQ=", "EnvProxyPass99"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("read error leaked %q in %q", secret, err.Error())
		}
		if strings.Contains(st.Error, secret) {
			t.Errorf("status error leaked %q in %q", secret, st.Error)
		}
		if strings.Contains(allLogs, secret) {
			t.Errorf("log leaked %q in %q", secret, allLogs)
		}
	}
}

func stringify(args []any) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if s, ok := a.(string); ok {
			out[i] = s
		}
	}
	return out
}

func TestStalePreInitReadCannotOverwritePostInitStatus(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	openRelease := func() { releaseOnce.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`internal error`))
	}))
	defer srv.Close()
	defer openRelease()

	a := newApp()
	a.logf = func(string, ...any) {}
	a.site = newSite(srv.URL)
	if _, err := a.init(context.Background(), &ext.Init{}, nil); err != nil {
		t.Fatal(err)
	}

	readDone := make(chan error, 1)
	go func() {
		_, err := a.read(context.Background(), "/topics/hot.json", 0)
		readDone <- err
	}()
	<-entered

	// Re-initialize while the old read is still in flight; this resets status and bumps gen.
	if _, err := a.init(context.Background(), &ext.Init{}, nil); err != nil {
		t.Fatal(err)
	}
	openRelease()

	if err := <-readDone; err == nil {
		t.Fatal("old read succeeded, want 500 error")
	}
	if st := a.status(); st.State != "ok" || st.Error != "" {
		t.Fatalf("stale pre-init read overwrote post-init status: %+v", st)
	}
}

func TestInitResetsStatusAndNilGuardsWork(t *testing.T) {
	a := newApp()
	if _, err := a.init(context.Background(), nil, nil); err == nil {
		t.Fatal("init(nil) succeeded, want error")
	}

	f := newFakeSite(t)
	sample(f)
	a = testApp(t, f, "")
	a.mu.Lock()
	a.lastErr = errors.New("stale failure")
	a.lastErrAt = time.Now()
	a.mu.Unlock()
	if st := a.status(); st.State != "error" {
		t.Fatalf("expected error state before re-init, got %+v", st)
	}
	if _, err := a.init(context.Background(), &ext.Init{}, nil); err != nil {
		t.Fatal(err)
	}
	if st := a.status(); st.State != "ok" || st.Error != "" {
		t.Fatalf("re-init did not clear stale status error: %+v", st)
	}

	// Nil context and nil UIRequest must not panic; whitespace-padded null JSON must succeed.
	if _, err := a.connector(nil, "status", json.RawMessage("   ")); err != nil {
		t.Fatalf("connector(nil, status, whitespace): %v", err)
	}
	if _, err := a.connector(nil, "status", json.RawMessage(" null ")); err != nil {
		t.Fatalf("connector(nil, status, padded null): %v", err)
	}
	if _, err := a.callTool(nil, "v2ex_hot", json.RawMessage(" null ")); err != nil {
		t.Fatalf("callTool(nil, v2ex_hot, padded null): %v", err)
	}
	if v, err := a.render(nil, nil); err != nil || v == nil {
		t.Fatalf("render(nil, nil) = (%v, %v)", v, err)
	}
	if res, err := a.action(nil, nil); err != nil || res == nil || res.View == nil {
		t.Fatalf("action(nil, nil) = (%v, %v)", res, err)
	}
}

func TestProxyCredentialsWithDelimitersRedacted(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://maluser:sec]ret@proxy.example:8080")

	a := newApp()
	var logged []string
	a.logf = func(format string, args ...any) {
		logged = append(logged, strings.TrimSpace(strings.ReplaceAll(format, "%s", "")+" "+strings.Join(stringify(args), " ")))
	}
	a.site = newSite("https://v2ex.example.invalid/api")
	a.site.http = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, &url.Error{
				Op:  "Get",
				URL: r.URL.String(),
				Err: errors.New(`invalid proxy address "http://maluser:sec]ret@proxy.example:8080": net/url: invalid userinfo (also http://bob:pa)ss'q\"w\\e@proxy.example:8080/api)`),
			}
		}),
	}
	if _, err := a.init(context.Background(), &ext.Init{}, nil); err != nil {
		t.Fatal(err)
	}

	_, err := a.read(context.Background(), "/topics/hot.json", 0)
	if err == nil {
		t.Fatal("read succeeded, want error")
	}
	st := a.status()
	allLogs := strings.Join(logged, "\n")
	for _, secret := range []string{"maluser", "sec]ret", "bob", `pa)ss`, `q\"w\\e`} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("read error leaked %q in %q", secret, err.Error())
		}
		if strings.Contains(st.Error, secret) {
			t.Errorf("status error leaked %q in %q", secret, st.Error)
		}
		if strings.Contains(allLogs, secret) {
			t.Errorf("log leaked %q in %q", secret, allLogs)
		}
	}
	if !strings.Contains(err.Error(), `"http://[REDACTED]@proxy.example:8080":`) {
		t.Errorf("malformed proxy host damaged: %q", err.Error())
	}
	if !strings.Contains(err.Error(), `http://[REDACTED]@proxy.example:8080/api)`) {
		t.Errorf("delimited proxy host/path damaged: %q", err.Error())
	}

	// Malformed HTTPS_PROXY that fails url.Parse must still redact raw credentials via env fallback.
	if fallback := redactSecrets("proxy failed for maluser with sec]ret"); strings.Contains(fallback, "maluser") || strings.Contains(fallback, "sec]ret") {
		t.Errorf("env fallback leaked malformed proxy credentials in %q", fallback)
	}

	// Non-credential URLs with '@' in path, query, or fragment must stay intact.
	for _, intact := range []string{
		"https://example.com/user@domain",
		"https://example.com?contact=user@domain",
		"https://example.com#user@domain",
	} {
		if got := redactSecrets(intact); got != intact {
			t.Errorf("redactSecrets altered non-credential URL %q to %q", intact, got)
		}
	}
}

func TestRapidRequestErrorRedactsAllProxyCredentials(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "socks5", "socks5h"}).Draw(rt, "scheme")
		delim := rapid.SampledFrom([]string{"@", ")", "]", "'", `"`, `\`}).Draw(rt, "delim")
		user := "u" + rapid.StringMatching(`[A-Za-z0-9]{5,12}`).Draw(rt, "user")
		part1 := "p1" + rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "part1")
		part2 := "p2" + rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "part2")
		pass := part1 + delim + part2
		hdrSecret := rapid.StringMatching(`[A-Za-z0-9._-]{10,20}`).Draw(rt, "hdrSecret")
		wrap := rapid.SampledFrom([][2]string{{"", ""}, {"(", ")"}, {"[", "]"}, {`"`, `"`}}).Draw(rt, "wrap")

		rawErr := errors.New("proxyconnect tcp: " + wrap[0] + scheme + "://" + user + ":" + pass + "@proxy.example:8080" + wrap[1] + " Proxy-Authorization: Bearer " + hdrSecret)
		err := requestError(rawErr)
		msg := err.Error()
		for _, secret := range []string{user, part1, part2, pass, hdrSecret} {
			if strings.Contains(msg, secret) {
				rt.Fatalf("requestError leaked %q in %q", secret, msg)
			}
		}
		wantURL := wrap[0] + scheme + "://[REDACTED]@proxy.example:8080" + wrap[1]
		if !strings.Contains(msg, wantURL) {
			rt.Fatalf("proxy authority corrupted: got %q, want %q", msg, wantURL)
		}
	})
}

func TestRapidStatusFenceIgnoresOlderGenerations(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a := newApp()
		a.logf = func(string, ...any) {}
		steps := rapid.IntRange(4, 30).Draw(rt, "steps")
		currentGen := uint64(0)
		expectedState := "ok"
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // re-init bumps gen and clears error
				if _, err := a.init(context.Background(), &ext.Init{}, nil); err != nil {
					rt.Fatal(err)
				}
				currentGen++
				expectedState = "ok"
			case 1: // stale failure from an older gen
				if currentGen == 0 {
					continue
				}
				oldGen := rapid.Uint64Range(0, currentGen-1).Draw(rt, "oldGen")
				a.recordRead(oldGen, reading{}, errors.New("stale failure"))
			case 2: // current-gen failure
				a.recordRead(currentGen, reading{}, errors.New("current failure"))
				expectedState = "error"
			case 3: // current-gen live success clears error
				a.recordRead(currentGen, reading{live: true, at: time.Now()}, nil)
				expectedState = "ok"
			}
			if got := a.status().State; got != expectedState {
				rt.Fatalf("step %d: status=%q, want %q", step, got, expectedState)
			}
		}
	})
}
