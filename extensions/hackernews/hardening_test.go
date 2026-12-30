package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestConcurrentInitAndReadsNoRace(t *testing.T) {
	f := newFakeSite(t)
	sample(f)
	a := testApp(t, f, Config{})

	initReq := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config: json.RawMessage(`{"list":"ask","min_score":10}`),
		},
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = a.init(context.Background(), initReq, nil)
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = a.render(context.Background(), req("en", 3, nil, "", nil))
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = a.callTool(context.Background(), "hn_stories", json.RawMessage(`{"list":"top"}`))
		}
	}()
	wg.Wait()
}

func TestEmptyTitleAndUnsafeOrOversizedLinkPassCheckView(t *testing.T) {
	f := newFakeSite(t)
	f.set("/topstories.json", "[101,102,103]")
	f.item(map[string]any{
		"id": 101, "type": "story", "by": "alice", "time": testNow - 60,
		"title": "   ", "url": "https://example.com/" + strings.Repeat("a", 2100), "score": 10,
	})
	f.item(map[string]any{
		"id": 102, "type": "story", "by": "bob", "time": testNow - 60,
		"title": "Creds URL", "url": "https://user:pass@example.com/secret", "score": 12,
	})
	f.item(map[string]any{
		"id": 103, "type": "comment", "by": "carol", "time": testNow - 60,
		"title": "", "text": "Direct comment view",
	})
	a := testApp(t, f, Config{})

	listView, err := a.render(context.Background(), req("en", 3, nil, "", nil))
	if err != nil {
		t.Fatalf("list render failed: %v", err)
	}
	checkView(t, listView)

	for _, id := range []int64{101, 102, 103} {
		sv, err := a.render(context.Background(), req("en", 3, pageState{List: "top", Story: id}, "", nil))
		if err != nil {
			t.Fatalf("story %d render failed: %v", id, err)
		}
		checkView(t, sv)
		if strings.TrimSpace(sv.Title) == "" {
			t.Fatalf("story %d produced empty view title", id)
		}
	}
}

func TestDuplicateAndNonPositiveIDsFilteredInStoriesAndThread(t *testing.T) {
	f := newFakeSite(t)
	f.set("/topstories.json", "[1,1,2,0,-5]")
	f.item(map[string]any{"id": 1, "type": "story", "by": "alice", "time": testNow - 60, "title": "One", "score": 10, "kids": []int{11, 11, 0, -1, 13}})
	f.item(map[string]any{"id": 2, "type": "story", "by": "bob", "time": testNow - 60, "title": "Two", "score": 5})
	f.item(map[string]any{"id": 11, "type": "comment", "by": "c1", "time": testNow - 30, "text": "first"})
	f.item(map[string]any{"id": 13, "type": "comment", "by": "c2", "time": testNow - 10, "text": "second"})
	a := testApp(t, f, Config{})

	l, err := a.stories(context.Background(), "top", listMost, false)
	if err != nil {
		t.Fatalf("stories failed: %v", err)
	}
	if len(l.stories) != 2 {
		t.Fatalf("expected 2 deduplicated stories, got %d: %+v", len(l.stories), l.stories)
	}
	if f.hit("/item/0.json") != 0 || f.hit("/item/-5.json") != 0 {
		t.Fatalf("non-positive IDs should not be requested: hit0=%d hitNeg=%d", f.hit("/item/0.json"), f.hit("/item/-5.json"))
	}

	th, err := a.thread(context.Background(), 1, commentsShow, false)
	if err != nil {
		t.Fatalf("thread failed: %v", err)
	}
	if len(th.comments) != 2 {
		t.Fatalf("expected 2 deduplicated comments, got %d: %+v", len(th.comments), th.comments)
	}
}

func TestWhitespaceNullAndBadShapeDoNotPoisonCache(t *testing.T) {
	var itemHits, listHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/item/99.json":
			_, _ = w.Write([]byte("  null\n"))
		case "/item/77.json":
			if itemHits.Add(1) == 1 {
				_, _ = w.Write([]byte(`{"error":"temporary"}`))
			} else {
				_, _ = w.Write([]byte(`{"id":77,"type":"story","by":"ann","title":"Recovered"}`))
			}
		case "/topstories.json":
			if listHits.Add(1) == 1 {
				_, _ = w.Write([]byte(`{"error":"temporary"}`))
			} else {
				_, _ = w.Write([]byte(`[77]`))
			}
		default:
			_, _ = w.Write([]byte("null"))
		}
	}))
	t.Cleanup(srv.Close)

	a := newApp()
	a.logf = t.Logf
	a.site = newSite(srv.URL)

	// Whitespace-padded null must be classified as errNotFound, not errBadAnswer / status error.
	if _, err := a.item(context.Background(), 99, false); !errors.Is(err, errNotFound) {
		t.Fatalf("whitespace null err = %v, want errNotFound", err)
	}
	if st := a.status(); st.State != "ok" {
		t.Fatalf("whitespace null poisoned connector status: %+v", st)
	}

	// Wrong-shape JSON must not be cached and must recover on the next call.
	if _, err := a.item(context.Background(), 77, false); !errors.Is(err, errBadAnswer) {
		t.Fatalf("first bad-shape item err = %v, want errBadAnswer", err)
	}
	it, err := a.item(context.Background(), 77, false)
	if err != nil || it.Title != "Recovered" {
		t.Fatalf("second item call failed due to poisoned cache: it=%+v err=%v", it, err)
	}

	if _, err := a.stories(context.Background(), "top", 5, false); !errors.Is(err, errBadAnswer) {
		t.Fatalf("first bad-shape list err = %v, want errBadAnswer", err)
	}
	l, err := a.stories(context.Background(), "top", 5, false)
	if err != nil || len(l.stories) != 1 || l.stories[0].ID != 77 {
		t.Fatalf("second stories call failed due to poisoned cache: l=%+v err=%v", l, err)
	}
}

type staticErrTransport struct{ err error }

func (tr staticErrTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, tr.err
}

func TestTransportErrorRedactsProxyCredentialsAcrossLogsStatusAndUI(t *testing.T) {
	const proxyPass = "hn_proxy_secret_98765"
	var logged []string
	a := newApp()
	a.logf = func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}
	a.site = newSite("https://hacker-news.firebaseio.com/v0")
	a.site.http.Transport = staticErrTransport{
		err: fmt.Errorf(`proxyconnect tcp: dial tcp: proxy http://proxyuser:%s@proxy.example.com:8080: connection refused`, proxyPass),
	}

	_, toolErr := a.callTool(t.Context(), "hn_stories", json.RawMessage(`{"list":"top"}`))
	if toolErr == nil {
		t.Fatal("expected tool error on proxy failure")
	}
	v, renderErr := a.render(t.Context(), req("en", 3, nil, "", nil))
	if renderErr != nil {
		t.Fatalf("render failed: %v", renderErr)
	}
	st := a.status()

	surfaces := []string{
		toolErr.Error(),
		st.Error,
		joined(v),
		strings.Join(logged, "\n"),
	}
	for _, s := range surfaces {
		for _, leaked := range []string{proxyPass, "proxyuser:"} {
			if strings.Contains(s, leaked) {
				t.Fatalf("leaked proxy credential %q in %q", leaked, s)
			}
		}
	}
}

func TestTransportErrorRedactsProxyPasswordsWithUserinfoPunctuation(t *testing.T) {
	cases := []struct {
		name     string
		user     string
		pass     string
		rawErr   string
		wantHost string
	}{
		{
			name:     "closing_paren_in_password",
			user:     "proxyuser",
			pass:     "sec)ret_1234",
			rawErr:   "proxyconnect tcp: dial tcp: proxy http://proxyuser:sec)ret_1234@proxy.example.com:8080: connection refused",
			wantHost: "proxy.example.com:8080",
		},
		{
			name:     "opening_paren_and_single_quote",
			user:     "proxyuser",
			pass:     "p(a's)s_5678",
			rawErr:   "Get \"https://hacker-news.firebaseio.com/v0/topstories.json\": proxyconnect tcp: http://proxyuser:p(a's)s_5678@proxy.example.com:8080/connect",
			wantHost: "proxy.example.com:8080",
		},
		{
			name:     "brackets_and_ipv6_host",
			user:     "proxyuser",
			pass:     "br[a]ck_9012",
			rawErr:   "proxyconnect tcp: http://proxyuser:br[a]ck_9012@[::1]:8080: refused",
			wantHost: "[::1]:8080",
		},
		{
			name:     "adjacent_url_before_proxy_url",
			user:     "proxyuser",
			pass:     "adj)pass_3456",
			rawErr:   "upstream=https://hn.example.com,proxy=http://proxyuser:adj)pass_3456@proxy.example.com:8080",
			wantHost: "proxy.example.com:8080",
		},
		{
			name:     "two_adjacent_credentialed_urls",
			user:     "proxyuser",
			pass:     "two)pass_7890",
			rawErr:   "first=https://u1:p1@a.example.com,proxy=http://proxyuser:two)pass_7890@proxy.example.com:8080",
			wantHost: "proxy.example.com:8080",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logged []string
			a := newApp()
			a.logf = func(format string, args ...any) {
				logged = append(logged, fmt.Sprintf(format, args...))
			}
			a.site = newSite("https://hacker-news.firebaseio.com/v0")
			a.site.http.Transport = staticErrTransport{err: errors.New(tc.rawErr)}

			_, toolErr := a.callTool(t.Context(), "hn_stories", json.RawMessage(`{"list":"top"}`))
			if toolErr == nil {
				t.Fatal("expected tool error")
			}
			v, renderErr := a.render(t.Context(), req("en", 3, nil, "", nil))
			if renderErr != nil {
				t.Fatalf("render failed: %v", renderErr)
			}
			st := a.status()

			surfaces := []string{
				toolErr.Error(),
				st.Error,
				joined(v),
				strings.Join(logged, "\n"),
			}
			for _, s := range surfaces {
				for _, leaked := range []string{tc.pass, tc.user + ":"} {
					if strings.Contains(s, leaked) {
						t.Fatalf("leaked proxy credential %q in %q", leaked, s)
					}
				}
			}
			if !strings.Contains(toolErr.Error(), "[redacted]@"+tc.wantHost) {
				t.Fatalf("expected redacted host %q in %q", tc.wantHost, toolErr.Error())
			}
		})
	}
}

func TestScrubTransportTextProxyPunctuation_RapidProperty(t *testing.T) {
	// RFC 3986 userinfo sub-delims plus colon and brackets that may appear in proxy passwords.
	punct := []rune{'\'', '(', ')', '!', '$', '&', '*', '+', ',', ';', '=', ':', '[', ']', '@'}
	rapid.Check(t, func(rt *rapid.T) {
		user := rapid.StringMatching(`[a-z]{4,10}`).Draw(rt, "user")
		prefix := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "prefix")
		mid := punct[rapid.IntRange(0, len(punct)-1).Draw(rt, "punct1")]
		mid2 := punct[rapid.IntRange(0, len(punct)-1).Draw(rt, "punct2")]
		suffix := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "suffix")
		pass := prefix + string(mid) + string(mid2) + suffix

		scheme := rapid.SampledFrom([]string{"http", "https", "socks5"}).Draw(rt, "scheme")
		host := rapid.SampledFrom([]string{"proxy.example.com:8080", "127.0.0.1:3128", "[::1]:8080"}).Draw(rt, "host")
		wrap := rapid.IntRange(0, 3).Draw(rt, "wrap")

		rawURL := fmt.Sprintf("%s://%s:%s@%s", scheme, user, pass, host)
		var rawErr string
		switch wrap {
		case 0:
			rawErr = "proxyconnect tcp: dial tcp: proxy " + rawURL + ": connection refused"
		case 1:
			rawErr = `Get "https://hacker-news.firebaseio.com/v0/topstories.json": proxy "` + rawURL + `/tunnel": eof`
		case 2:
			rawErr = "failed via (" + rawURL + "): timeout"
		default:
			rawErr = "origin=https://hacker-news.firebaseio.com,proxy=" + rawURL + "?x=1"
		}

		got := requestError(errors.New(rawErr)).Error()
		for _, secret := range []string{pass, prefix, suffix, user + ":"} {
			if strings.Contains(got, secret) {
				rt.Fatalf("leaked secret fragment %q from raw=%q in scrubbed=%q", secret, rawErr, got)
			}
		}
		if !strings.Contains(got, scheme+"://[redacted]@"+host) {
			rt.Fatalf("missing redacted proxy URL for host=%q in scrubbed=%q (raw=%q)", host, got, rawErr)
		}
	})
}

type cancelAfterDoTransport struct {
	cancel context.CancelFunc
	err    error
}

func (tr cancelAfterDoTransport) RoundTrip(*http.Request) (*http.Response, error) {
	tr.cancel()
	return nil, tr.err
}

func TestFetchClassifiesCallerCancelEvenWhenTransportReturnsUnwrappedError(t *testing.T) {
	a := newApp()
	a.logf = t.Logf
	a.site = newSite("https://hacker-news.firebaseio.com/v0")
	// Seed an expired cache entry so s.get must attempt a live fetch.
	a.site.store("/topstories.json", []byte("[1]"), time.Now().Add(-time.Hour))

	ctx, cancel := context.WithCancel(context.Background())
	a.site.http.Transport = cancelAfterDoTransport{
		cancel: cancel,
		err:    errors.New("use of closed network connection"),
	}

	_, err := a.read(ctx, "/topstories.json", listFor, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("read err = %v, want context.Canceled when caller canceled mid-request", err)
	}
	if st := a.status(); st.State != "ok" {
		t.Fatalf("caller cancellation poisoned connector status: %+v", st)
	}

	// Also verify body read error while ctx is canceled maps to context.Canceled.
	ctx2, cancel2 := context.WithCancel(context.Background())
	a.site.http.Transport = staticBodyErrTransport{
		cancel: cancel2,
		err:    io.ErrUnexpectedEOF,
	}
	_, err = a.read(ctx2, "/topstories.json", listFor, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("body read cancel err = %v, want context.Canceled", err)
	}
	if st := a.status(); st.State != "ok" {
		t.Fatalf("body read cancellation poisoned connector status: %+v", st)
	}

	// Verify a body reader that cancels ctx and returns io.EOF (which ReadBounded treats
	// as a clean EOF) still classifies as context.Canceled rather than errBadAnswer/stale.
	ctx3, cancel3 := context.WithCancel(context.Background())
	a.site.http.Transport = staticBodyErrTransport{
		cancel: cancel3,
		err:    io.EOF,
	}
	if rd, err := a.read(ctx3, "/topstories.json", listFor, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("body EOF cancel err = %v (rd.stale=%v), want context.Canceled", err, rd.stale)
	}
	if st := a.status(); st.State != "ok" {
		t.Fatalf("body EOF cancellation poisoned connector status: %+v", st)
	}
}

type staticBodyErrTransport struct {
	cancel context.CancelFunc
	err    error
}

type errBodyReader struct {
	cancel context.CancelFunc
	err    error
}

func (r errBodyReader) Read([]byte) (int, error) {
	r.cancel()
	return 0, r.err
}

func (r errBodyReader) Close() error { return nil }

func (tr staticBodyErrTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       errBodyReader{cancel: tr.cancel, err: tr.err},
	}, nil
}

func TestStoriesAndThreadPropagateMidBatchCancelAndTimeout(t *testing.T) {
	t.Run("stories_cancel_mid_batch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/topstories.json":
				_, _ = w.Write([]byte("[1,2]"))
			case "/item/1.json":
				cancel()
				<-r.Context().Done()
			case "/item/2.json":
				<-r.Context().Done()
			default:
				_, _ = w.Write([]byte("null"))
			}
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		a.logf = t.Logf
		a.site = newSite(srv.URL)

		if _, err := a.stories(ctx, "top", 5, false); !errors.Is(err, context.Canceled) {
			t.Fatalf("stories mid-batch cancel err = %v, want context.Canceled", err)
		}
	})

	t.Run("stories_timeout_mid_batch", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/topstories.json":
				_, _ = w.Write([]byte("[1,2]"))
			default:
				<-r.Context().Done()
			}
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		a.logf = t.Logf
		a.site = newSite(srv.URL)

		if _, err := a.stories(ctx, "top", 5, false); !errors.Is(err, errSlow) {
			t.Fatalf("stories mid-batch timeout err = %v, want errSlow", err)
		}
	})

	t.Run("thread_cancel_mid_batch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/item/1.json":
				_, _ = w.Write([]byte(`{"id":1,"type":"story","by":"alice","title":"Story","kids":[11,12]}`))
			case "/item/11.json":
				cancel()
				<-r.Context().Done()
			default:
				<-r.Context().Done()
			}
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		a.logf = t.Logf
		a.site = newSite(srv.URL)

		if _, err := a.thread(ctx, 1, 5, false); !errors.Is(err, context.Canceled) {
			t.Fatalf("thread mid-batch cancel err = %v, want context.Canceled", err)
		}
	})

	t.Run("thread_timeout_mid_batch", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/item/1.json":
				_, _ = w.Write([]byte(`{"id":1,"type":"story","by":"alice","title":"Story","kids":[11,12]}`))
			default:
				<-r.Context().Done()
			}
		}))
		t.Cleanup(srv.Close)

		a := newApp()
		a.logf = t.Logf
		a.site = newSite(srv.URL)

		if _, err := a.thread(ctx, 1, 5, false); !errors.Is(err, errSlow) {
			t.Fatalf("thread mid-batch timeout err = %v, want errSlow", err)
		}
	})

	t.Run("negative_limits_do_not_panic", func(t *testing.T) {
		f := newFakeSite(t)
		sample(f)
		a := testApp(t, f, Config{})
		l, err := a.stories(context.Background(), "top", -5, false)
		if err != nil || len(l.stories) != 0 {
			t.Fatalf("stories with negative n: l=%+v err=%v", l, err)
		}
		th, err := a.thread(context.Background(), 1, -5, false)
		if err != nil || len(th.comments) != 0 {
			t.Fatalf("thread with negative comments: th=%+v err=%v", th, err)
		}
	})
}

func TestReadLastOKIsMonotonicAndPreservesMonotonicClock(t *testing.T) {
	a := newApp()
	a.logf = t.Logf
	t1 := time.Now()
	t2 := t1.Add(10 * time.Millisecond)
	t3 := t1.Add(20 * time.Millisecond)

	// Simulate an error at t2 followed by a newer live success at t3, then a late goroutine
	// arriving with an older live success timestamp t1.
	a.mu.Lock()
	a.lastErr = errors.New("HTTP 500")
	a.lastErrAt = t2
	a.lastOK = t3
	a.mu.Unlock()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":1,"type":"story","title":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	a.site = newSite(srv.URL)

	// Directly invoke read via a fake older live reading by checking a.recordRead / a.read monotonic update:
	// First force a newer live read at tFuture, then perform a live read at current time.Now() (< tFuture).
	a.mu.Lock()
	a.lastErr = errors.New("HTTP 500")
	a.lastErrAt = time.Now().Add(5 * time.Minute)
	a.lastOK = time.Now().Add(10 * time.Minute)
	a.mu.Unlock()

	if _, err := a.read(context.Background(), "/item/1.json", 0, nil); err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if st := a.status(); st.State != "ok" {
		t.Fatalf("older live read regressed lastOK behind lastErrAt, flipping status to error: %+v", st)
	}
	a.mu.Lock()
	// Check monotonic clock preserved on lastOK after a fresh read from zero state.
	a.lastOK = time.Time{}
	a.lastErr = nil
	a.lastErrAt = time.Time{}
	a.mu.Unlock()
	if _, err := a.read(context.Background(), "/item/1.json", 0, nil); err != nil {
		t.Fatalf("fresh read failed: %v", err)
	}
	a.mu.Lock()
	gotLastOK := a.lastOK
	a.mu.Unlock()
	if !strings.Contains(gotLastOK.String(), "m=") {
		t.Fatalf("a.lastOK stripped monotonic clock reading: %s", gotLastOK.String())
	}
	if st := a.status(); st.LastSync == nil || st.LastSync.Location() != time.UTC {
		t.Fatalf("status().LastSync should still be UTC: %+v", st.LastSync)
	}
}

func TestToolsReuseDisplayTitleForUntitledItems(t *testing.T) {
	f := newFakeSite(t)
	f.set("/topstories.json", "[201,202]")
	f.item(map[string]any{"id": 201, "type": "story", "by": "alice", "time": testNow - 60, "title": "   ", "score": 10})
	f.item(map[string]any{"id": 202, "type": "comment", "by": "", "time": testNow - 60, "title": "", "text": "hello"})
	a := testApp(t, f, Config{})

	out, err := a.callTool(context.Background(), "hn_stories", json.RawMessage(`{"filtered":false}`))
	if err != nil {
		t.Fatalf("hn_stories failed: %v", err)
	}
	if !strings.Contains(out, "1. story by alice (id 201)") || !strings.Contains(out, "2. Item 202 (id 202)") {
		t.Fatalf("hn_stories did not use displayTitle fallback:\n%s", out)
	}

	out, err = a.callTool(context.Background(), "hn_item", json.RawMessage(`{"item":202}`))
	if err != nil {
		t.Fatalf("hn_item failed: %v", err)
	}
	if !strings.Contains(out, `"Item 202"`) {
		t.Fatalf("hn_item did not use displayTitle fallback:\n%s", out)
	}
}

func TestClipAndChunksNonPositiveLimitGuard(t *testing.T) {
	if got := clip("hello", 0); got != "" {
		t.Fatalf("clip(hello, 0) = %q, want empty", got)
	}
	if got := clip("hello", -3); got != "" {
		t.Fatalf("clip(hello, -3) = %q, want empty", got)
	}
	if got := clip("hello", 1); got != "…" {
		t.Fatalf("clip(hello, 1) = %q, want ellipsis", got)
	}
	if got := chunks("hello\nworld", 0); len(got) != 0 {
		t.Fatalf("chunks(hello, 0) = %q, want empty", got)
	}
	if got := chunks("hello\nworld", -1); len(got) != 0 {
		t.Fatalf("chunks(hello, -1) = %q, want empty", got)
	}
	if got := utf8.RuneCountInString(clip("hello world", 5)); got > 5 {
		t.Fatalf("clipped rune count = %d, want <= 5", got)
	}

	// Verify site.store also preserves monotonic cache timestamps against older concurrent writes.
	s := newSite("https://example.invalid")
	newer := time.Now()
	older := newer.Add(-time.Minute)
	s.store("/item/1.json", []byte(`{"id":1,"title":"new"}`), newer)
	s.store("/item/1.json", []byte(`{"id":1,"title":"old"}`), older)
	gotCache, ok := s.lookup("/item/1.json")
	if !ok || string(gotCache.body) != `{"id":1,"title":"new"}` {
		t.Fatalf("site.store overwrote newer entry with older timestamp: %q", string(gotCache.body))
	}
}

func TestClipChunksDisplayTitleRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		n := rapid.IntRange(-10, 40).Draw(rt, "n")

		clipped := clip(s, n)
		if n <= 0 {
			if clipped != "" {
				rt.Fatalf("clip(%q, %d) = %q, want empty", s, n, clipped)
			}
		} else if got := utf8.RuneCountInString(clipped); got > n {
			rt.Fatalf("clip(%q, %d) rune count %d > %d: %q", s, n, got, n, clipped)
		}

		parts := chunks(s, n)
		if n <= 0 {
			if len(parts) != 0 {
				rt.Fatalf("chunks(%q, %d) = %q, want empty", s, n, parts)
			}
		} else {
			for _, part := range parts {
				if strings.TrimSpace(part) == "" {
					rt.Fatalf("chunks(%q, %d) emitted blank chunk: %q", s, n, parts)
				}
				if got := utf8.RuneCountInString(part); got > n {
					rt.Fatalf("chunks(%q, %d) emitted chunk longer than %d (%d): %q", s, n, n, got, part)
				}
			}
		}

		it := item{
			ID:    rapid.Int64Range(1, 1_000_000).Draw(rt, "id"),
			Type:  rapid.SampledFrom([]string{"", "story", "comment", "poll"}).Draw(rt, "type"),
			By:    rapid.SampledFrom([]string{"", "alice", "bob"}).Draw(rt, "by"),
			Title: rapid.SampledFrom([]string{"", "   \n\t ", "Hello\nWorld", "Normal Title"}).Draw(rt, "title"),
		}
		dt := it.displayTitle()
		if strings.TrimSpace(dt) == "" || strings.ContainsAny(dt, "\r\n") {
			rt.Fatalf("displayTitle(%+v) = %q, want non-empty single-line title", it, dt)
		}
	})
}

type gatedRoundTrip struct {
	mu      sync.Mutex
	handler func(*http.Request) (*http.Response, error)
}

func (g *gatedRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	g.mu.Lock()
	h := g.handler
	g.mu.Unlock()
	return h(req)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}
}

func TestNotFoundEvictsStaleCacheEntry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "json_null", status: http.StatusOK, body: "null"},
		{name: "http_404", status: http.StatusNotFound, body: "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mode atomic.Int32 // 0=ok, 1=not_found, 2=500
			a := newApp()
			a.logf = t.Logf
			a.site = newSite("https://hacker-news.firebaseio.com/v0")
			a.site.http.Transport = &gatedRoundTrip{
				handler: func(req *http.Request) (*http.Response, error) {
					switch mode.Load() {
					case 0:
						return jsonResponse(http.StatusOK, `{"id":42,"type":"story","by":"alice","title":"Live Story","score":10}`), nil
					case 1:
						return jsonResponse(tc.status, tc.body), nil
					default:
						return jsonResponse(http.StatusInternalServerError, "down"), nil
					}
				},
			}

			it, err := a.item(context.Background(), 42, false)
			if err != nil || it.Title != "Live Story" {
				t.Fatalf("initial read: it=%+v err=%v", it, err)
			}

			// Age cached entry past refreshFloor (30s) while keeping it within itemFor (5m).
			a.site.mu.Lock()
			c := a.site.cache[itemPath(42)]
			c.at = c.at.Add(-2 * time.Minute)
			a.site.cache[itemPath(42)] = c
			a.site.mu.Unlock()

			// Refresh observes deletion (404 / null) and must evict the cache entry.
			mode.Store(1)
			if _, err := a.item(context.Background(), 42, true); !errors.Is(err, errNotFound) {
				t.Fatalf("refresh after deletion err = %v, want errNotFound", err)
			}

			// Subsequent normal read (fresh=5m) must not resurrect the deleted item from cache.
			if _, err := a.item(context.Background(), 42, false); !errors.Is(err, errNotFound) {
				t.Fatalf("normal read after eviction err = %v, want errNotFound", err)
			}

			// Subsequent transient outage must fail rather than resurrecting the evicted entry as stale.
			mode.Store(2)
			if got, err := a.item(context.Background(), 42, false); err == nil {
				t.Fatalf("transient outage after eviction resurrected cached item: %+v", got)
			}
		})
	}
}

func TestConcurrentOutOfOrderFetchesFenceCacheAndFallback(t *testing.T) {
	runPair := func(
		t *testing.T,
		seedBody string,
		resp1 func() (*http.Response, error),
		resp2 func() (*http.Response, error),
	) (a *app, rd1, rd2 reading, err1, err2 error) {
		t.Helper()
		a = newApp()
		a.logf = t.Logf
		a.site = newSite("https://hacker-news.firebaseio.com/v0")
		if seedBody != "" {
			a.site.store("/item/1.json", []byte(seedBody), time.Now().Add(-time.Hour))
		}

		entered1 := make(chan struct{})
		release1 := make(chan struct{})
		entered2 := make(chan struct{})
		release2 := make(chan struct{})
		var reqNum atomic.Int32
		a.site.http.Transport = &gatedRoundTrip{
			handler: func(req *http.Request) (*http.Response, error) {
				switch reqNum.Add(1) {
				case 1:
					close(entered1)
					<-release1
					return resp1()
				case 2:
					close(entered2)
					<-release2
					return resp2()
				default:
					return jsonResponse(http.StatusNotFound, "null"), nil
				}
			},
		}

		done1 := make(chan struct{})
		go func() {
			defer close(done1)
			rd1, err1 = a.read(context.Background(), "/item/1.json", 0, nil)
		}()
		<-entered1

		done2 := make(chan struct{})
		go func() {
			defer close(done2)
			rd2, err2 = a.read(context.Background(), "/item/1.json", 0, nil)
		}()
		<-entered2

		// Complete request 2 first, then request 1 (out of order).
		close(release2)
		<-done2
		close(release1)
		<-done1
		return a, rd1, rd2, err1, err2
	}

	t.Run("older_200_does_not_overwrite_newer_200", func(t *testing.T) {
		a, rd1, rd2, err1, err2 := runPair(
			t,
			"",
			func() (*http.Response, error) {
				return jsonResponse(http.StatusOK, `{"id":1,"title":"old"}`), nil
			},
			func() (*http.Response, error) {
				return jsonResponse(http.StatusOK, `{"id":1,"title":"new"}`), nil
			},
		)
		if err1 != nil || err2 != nil {
			t.Fatalf("unexpected errors: err1=%v err2=%v", err1, err2)
		}
		if string(rd2.body) != `{"id":1,"title":"new"}` {
			t.Fatalf("rd2 body = %q, want new", string(rd2.body))
		}
		if string(rd1.body) != `{"id":1,"title":"new"}` {
			t.Fatalf("superseded rd1 body = %q, want new", string(rd1.body))
		}
		got, ok := a.site.lookup("/item/1.json")
		if !ok || string(got.body) != `{"id":1,"title":"new"}` {
			t.Fatalf("cache = (%q, %v), want new", string(got.body), ok)
		}
	})

	t.Run("older_200_does_not_resurrect_newer_404", func(t *testing.T) {
		a, _, _, err1, err2 := runPair(
			t,
			`{"id":1,"title":"seed"}`,
			func() (*http.Response, error) {
				return jsonResponse(http.StatusOK, `{"id":1,"title":"stale"}`), nil
			},
			func() (*http.Response, error) {
				return jsonResponse(http.StatusNotFound, "null"), nil
			},
		)
		if err1 != nil {
			t.Fatalf("older 200 err1 = %v, want nil", err1)
		}
		if !errors.Is(err2, errNotFound) {
			t.Fatalf("newer 404 err2 = %v, want errNotFound", err2)
		}
		if got, ok := a.site.lookup("/item/1.json"); ok {
			t.Fatalf("older 200 resurrected deleted cache entry: %q", string(got.body))
		}
	})

	t.Run("older_404_does_not_evict_newer_200", func(t *testing.T) {
		a, rd1, _, err1, err2 := runPair(
			t,
			`{"id":1,"title":"seed"}`,
			func() (*http.Response, error) {
				return jsonResponse(http.StatusNotFound, "null"), nil
			},
			func() (*http.Response, error) {
				return jsonResponse(http.StatusOK, `{"id":1,"title":"new"}`), nil
			},
		)
		if err2 != nil {
			t.Fatalf("newer 200 err2 = %v, want nil", err2)
		}
		if err1 != nil || string(rd1.body) != `{"id":1,"title":"new"}` {
			t.Fatalf("older 404 got (%q, %v), want newer cached body with nil err", string(rd1.body), err1)
		}
		got, ok := a.site.lookup("/item/1.json")
		if !ok || string(got.body) != `{"id":1,"title":"new"}` {
			t.Fatalf("older 404 evicted newer 200: (%q, %v)", string(got.body), ok)
		}
	})

	t.Run("older_500_does_not_fallback_after_newer_404_eviction", func(t *testing.T) {
		a, rd1, _, err1, err2 := runPair(
			t,
			`{"id":1,"title":"seed"}`,
			func() (*http.Response, error) {
				return jsonResponse(http.StatusInternalServerError, "down"), nil
			},
			func() (*http.Response, error) {
				return jsonResponse(http.StatusNotFound, "null"), nil
			},
		)
		if !errors.Is(err2, errNotFound) {
			t.Fatalf("newer 404 err2 = %v, want errNotFound", err2)
		}
		if err1 == nil {
			t.Fatalf("older 500 resurrected evicted entry as stale fallback: %+v", rd1)
		}
		if got, ok := a.site.lookup("/item/1.json"); ok {
			t.Fatalf("cache unexpectedly repopulated: %q", string(got.body))
		}
	})

	t.Run("older_500_returns_newer_200_without_stale_error", func(t *testing.T) {
		a, rd1, _, err1, err2 := runPair(
			t,
			`{"id":1,"title":"seed"}`,
			func() (*http.Response, error) {
				return jsonResponse(http.StatusInternalServerError, "down"), nil
			},
			func() (*http.Response, error) {
				return jsonResponse(http.StatusOK, `{"id":1,"title":"new"}`), nil
			},
		)
		if err2 != nil {
			t.Fatalf("newer 200 err2 = %v, want nil", err2)
		}
		if err1 != nil || rd1.stale != nil || string(rd1.body) != `{"id":1,"title":"new"}` {
			t.Fatalf("older 500 got (body=%q stale=%v err=%v), want clean newer body", string(rd1.body), rd1.stale, err1)
		}
		if st := a.status(); st.State != "ok" {
			t.Fatalf("superseded 500 poisoned status: %+v", st)
		}
	})
}

func TestConcurrentOutOfOrderHealthStatus(t *testing.T) {
	t.Run("older_slow_500_does_not_clobber_newer_live_200", func(t *testing.T) {
		a := newApp()
		a.logf = t.Logf
		a.site = newSite("https://hacker-news.firebaseio.com/v0")

		entered1 := make(chan struct{})
		release1 := make(chan struct{})
		entered2 := make(chan struct{})
		release2 := make(chan struct{})
		a.site.http.Transport = &gatedRoundTrip{
			handler: func(req *http.Request) (*http.Response, error) {
				switch strings.TrimPrefix(req.URL.Path, "/v0") {
				case "/item/1.json":
					close(entered1)
					<-release1
					return jsonResponse(http.StatusInternalServerError, "down"), nil
				case "/item/2.json":
					close(entered2)
					<-release2
					return jsonResponse(http.StatusOK, `{"id":2,"title":"healthy"}`), nil
				default:
					return jsonResponse(http.StatusNotFound, "null"), nil
				}
			},
		}

		done1 := make(chan struct{})
		go func() {
			defer close(done1)
			_, _ = a.read(context.Background(), "/item/1.json", 0, nil)
		}()
		<-entered1

		done2 := make(chan struct{})
		go func() {
			defer close(done2)
			_, _ = a.read(context.Background(), "/item/2.json", 0, nil)
		}()
		<-entered2

		close(release2)
		<-done2
		if st := a.status(); st.State != "ok" {
			t.Fatalf("after newer 200 status = %+v, want ok", st)
		}

		close(release1)
		<-done1
		if st := a.status(); st.State != "ok" {
			t.Fatalf("older slow 500 clobbered newer healthy status: %+v", st)
		}
	})

	t.Run("older_slow_200_does_not_hide_newer_500", func(t *testing.T) {
		a := newApp()
		a.logf = t.Logf
		a.site = newSite("https://hacker-news.firebaseio.com/v0")

		entered1 := make(chan struct{})
		release1 := make(chan struct{})
		entered2 := make(chan struct{})
		release2 := make(chan struct{})
		a.site.http.Transport = &gatedRoundTrip{
			handler: func(req *http.Request) (*http.Response, error) {
				switch strings.TrimPrefix(req.URL.Path, "/v0") {
				case "/item/1.json":
					close(entered1)
					<-release1
					return jsonResponse(http.StatusOK, `{"id":1,"title":"older"}`), nil
				case "/item/2.json":
					close(entered2)
					<-release2
					return jsonResponse(http.StatusInternalServerError, "down"), nil
				default:
					return jsonResponse(http.StatusNotFound, "null"), nil
				}
			},
		}

		done1 := make(chan struct{})
		go func() {
			defer close(done1)
			_, _ = a.read(context.Background(), "/item/1.json", 0, nil)
		}()
		<-entered1

		done2 := make(chan struct{})
		go func() {
			defer close(done2)
			_, _ = a.read(context.Background(), "/item/2.json", 0, nil)
		}()
		<-entered2

		close(release2)
		<-done2
		if st := a.status(); st.State != "error" {
			t.Fatalf("after newer 500 status = %+v, want error", st)
		}

		close(release1)
		<-done1
		if st := a.status(); st.State != "error" {
			t.Fatalf("older slow 200 hid newer 500 failure: %+v", st)
		}
	})

	t.Run("older_slow_500_fenced_by_newer_404", func(t *testing.T) {
		a := newApp()
		a.logf = t.Logf
		a.site = newSite("https://hacker-news.firebaseio.com/v0")

		entered1 := make(chan struct{})
		release1 := make(chan struct{})
		entered2 := make(chan struct{})
		release2 := make(chan struct{})
		a.site.http.Transport = &gatedRoundTrip{
			handler: func(req *http.Request) (*http.Response, error) {
				switch strings.TrimPrefix(req.URL.Path, "/v0") {
				case "/item/1.json":
					close(entered1)
					<-release1
					return jsonResponse(http.StatusInternalServerError, "down"), nil
				case "/item/2.json":
					close(entered2)
					<-release2
					return jsonResponse(http.StatusNotFound, "null"), nil
				default:
					return jsonResponse(http.StatusNotFound, "null"), nil
				}
			},
		}

		done1 := make(chan struct{})
		go func() {
			defer close(done1)
			_, _ = a.read(context.Background(), "/item/1.json", 0, nil)
		}()
		<-entered1

		done2 := make(chan struct{})
		go func() {
			defer close(done2)
			_, _ = a.read(context.Background(), "/item/2.json", 0, nil)
		}()
		<-entered2

		close(release2)
		<-done2
		if st := a.status(); st.State != "ok" {
			t.Fatalf("after newer 404 status = %+v, want ok", st)
		}

		close(release1)
		<-done1
		if st := a.status(); st.State != "ok" {
			t.Fatalf("older slow 500 clobbered status fenced by newer 404: %+v", st)
		}
	})

	t.Run("newer_404_preserves_existing_error_status", func(t *testing.T) {
		a := newApp()
		a.logf = t.Logf
		a.site = newSite("https://hacker-news.firebaseio.com/v0")
		a.site.http.Transport = &gatedRoundTrip{
			handler: func(req *http.Request) (*http.Response, error) {
				switch strings.TrimPrefix(req.URL.Path, "/v0") {
				case "/item/1.json":
					return jsonResponse(http.StatusInternalServerError, "down"), nil
				default:
					return jsonResponse(http.StatusNotFound, "null"), nil
				}
			},
		}

		if _, err := a.read(context.Background(), "/item/1.json", 0, nil); err == nil {
			t.Fatal("expected HTTP 500 error")
		}
		if _, err := a.read(context.Background(), "/item/2.json", 0, nil); !errors.Is(err, errNotFound) {
			t.Fatalf("expected errNotFound, got %v", err)
		}
		if st := a.status(); st.State != "error" {
			t.Fatalf("newer 404 cleared existing error status: %+v", st)
		}
	})
}

func TestCapacityEvictionDuringRefreshPreservesStaleFallback(t *testing.T) {
	defer func(n int) { cacheEntries = n }(cacheEntries)
	cacheEntries = 1

	a := newApp()
	a.logf = t.Logf
	a.site = newSite("https://hacker-news.firebaseio.com/v0")
	a.site.store("/item/1.json", []byte(`{"id":1,"title":"cached-v1"}`), time.Now().Add(-time.Hour))

	entered1 := make(chan struct{})
	release1 := make(chan struct{})
	a.site.http.Transport = &gatedRoundTrip{
		handler: func(req *http.Request) (*http.Response, error) {
			switch strings.TrimPrefix(req.URL.Path, "/v0") {
			case "/item/1.json":
				close(entered1)
				<-release1
				return jsonResponse(http.StatusInternalServerError, "down"), nil
			case "/item/2.json":
				return jsonResponse(http.StatusOK, `{"id":2,"title":"evictor"}`), nil
			default:
				return jsonResponse(http.StatusNotFound, "null"), nil
			}
		},
	}

	var (
		rd1  reading
		err1 error
	)
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		rd1, err1 = a.read(context.Background(), "/item/1.json", itemFor, nil)
	}()
	<-entered1

	// An unrelated successful fetch evicts /item/1.json due to cacheEntries=1.
	if _, err := a.read(context.Background(), "/item/2.json", 0, nil); err != nil {
		t.Fatalf("evictor read failed: %v", err)
	}
	if _, ok := a.site.lookup("/item/1.json"); ok {
		t.Fatal("expected /item/1.json to be evicted by capacity")
	}

	close(release1)
	<-done1

	if err1 != nil || rd1.stale == nil || string(rd1.body) != `{"id":1,"title":"cached-v1"}` {
		t.Fatalf("capacity-evicted refresh got (body=%q stale=%v err=%v), want stale fallback to cached-v1",
			string(rd1.body), rd1.stale, err1)
	}
}

func TestSiteCacheAndHealthInterleaving_Rapid(t *testing.T) {
	paths := []string{"/item/1.json", "/item/2.json"}
	const (
		outcomeOK = iota
		outcomeNotFound
		outcomeServerErr
		outcomeCancel
	)

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 6).Draw(rt, "n")
		seed1 := rapid.Bool().Draw(rt, "seed1")
		seed2 := rapid.Bool().Draw(rt, "seed2")

		reqPaths := make([]string, n)
		outcomes := make([]int, n)
		for i := range n {
			reqPaths[i] = rapid.SampledFrom(paths).Draw(rt, fmt.Sprintf("path_%d", i))
			outcomes[i] = rapid.IntRange(outcomeOK, outcomeCancel).Draw(rt, fmt.Sprintf("outcome_%d", i))
		}
		perm := rapid.Permutation(func() []int {
			out := make([]int, n)
			for i := range n {
				out[i] = i
			}
			return out
		}()).Draw(rt, "completion_order")

		a := newApp()
		a.logf = func(string, ...any) {}
		a.site = newSite("https://hacker-news.firebaseio.com/v0")
		if seed1 {
			a.site.store(paths[0], []byte(`{"id":1,"v":"seed"}`), time.Now().Add(-time.Hour))
		}
		if seed2 {
			a.site.store(paths[1], []byte(`{"id":2,"v":"seed"}`), time.Now().Add(-time.Hour))
		}

		entered := make([]chan struct{}, n)
		release := make([]chan struct{}, n)
		done := make([]chan struct{}, n)
		ctxs := make([]context.Context, n)
		cancels := make([]context.CancelFunc, n)
		for i := range n {
			entered[i] = make(chan struct{})
			release[i] = make(chan struct{})
			done[i] = make(chan struct{})
			ctxs[i], cancels[i] = context.WithCancel(context.Background())
		}

		var idx atomic.Int32
		a.site.http.Transport = &gatedRoundTrip{
			handler: func(req *http.Request) (*http.Response, error) {
				i := int(idx.Add(1) - 1)
				close(entered[i])
				<-release[i]
				switch outcomes[i] {
				case outcomeOK:
					return jsonResponse(http.StatusOK, fmt.Sprintf(`{"v":%d}`, i)), nil
				case outcomeNotFound:
					return jsonResponse(http.StatusNotFound, "null"), nil
				case outcomeServerErr:
					return jsonResponse(http.StatusInternalServerError, "down"), nil
				default:
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
			},
		}

		// Launch in deterministic fetch-start order 0..n-1 so seq(i) = i+1.
		for i := range n {
			go func(i int) {
				defer close(done[i])
				_, _ = a.read(ctxs[i], reqPaths[i], 0, nil)
			}(i)
			<-entered[i]
		}

		// Complete in arbitrary Rapid-chosen permutation.
		for _, i := range perm {
			if outcomes[i] == outcomeCancel {
				cancels[i]()
			}
			close(release[i])
			<-done[i]
		}
		for i := range n {
			cancels[i]()
		}

		// Model oracle: final cache per path must match the highest-seq definitive (200/404) outcome.
		seeded := map[string]string{}
		if seed1 {
			seeded[paths[0]] = `{"id":1,"v":"seed"}`
		}
		if seed2 {
			seeded[paths[1]] = `{"id":2,"v":"seed"}`
		}
		for _, p := range paths {
			wantExists := false
			wantBody := ""
			if body, ok := seeded[p]; ok {
				wantExists = true
				wantBody = body
			}
			for i := range n {
				if reqPaths[i] != p {
					continue
				}
				switch outcomes[i] {
				case outcomeOK:
					wantExists = true
					wantBody = fmt.Sprintf(`{"v":%d}`, i)
				case outcomeNotFound:
					wantExists = false
					wantBody = ""
				}
			}
			got, ok := a.site.lookup(p)
			if ok != wantExists || (wantExists && string(got.body) != wantBody) {
				rt.Fatalf("path %s cache = (%q, %v), want (%q, %v) (paths=%v outcomes=%v perm=%v)",
					p, string(got.body), ok, wantBody, wantExists, reqPaths, outcomes, perm)
			}
		}

		// Model oracle: final connector status follows completion order with monotonic
		// healthSeq fencing (200 sets ok, 500 sets error, 404 advances fence preserving state).
		type cacheSlot struct {
			exists bool
			seq    int
		}
		oracleCache := map[string]cacheSlot{}
		if seed1 {
			oracleCache[paths[0]] = cacheSlot{exists: true, seq: 0}
		}
		if seed2 {
			oracleCache[paths[1]] = cacheSlot{exists: true, seq: 0}
		}
		oracleFence := map[string]int{}
		oracleHealthSeq := 0
		wantState := "ok"
		for _, i := range perm {
			seq := i + 1
			p := reqPaths[i]
			slot := oracleCache[p]
			switch outcomes[i] {
			case outcomeOK:
				if slot.exists && slot.seq > seq {
					if slot.seq > oracleHealthSeq {
						oracleHealthSeq = slot.seq
						wantState = "ok"
					}
				} else {
					if seq >= oracleFence[p] {
						oracleFence[p] = seq
						oracleCache[p] = cacheSlot{exists: true, seq: seq}
					}
					if seq > oracleHealthSeq {
						oracleHealthSeq = seq
						wantState = "ok"
					}
				}
			case outcomeNotFound:
				if slot.exists && slot.seq > seq {
					if slot.seq > oracleHealthSeq {
						oracleHealthSeq = slot.seq
						wantState = "ok"
					}
				} else {
					if seq >= oracleFence[p] {
						oracleFence[p] = seq
						oracleCache[p] = cacheSlot{}
					}
					if seq > oracleHealthSeq {
						oracleHealthSeq = seq
					}
				}
			case outcomeServerErr:
				if slot.exists && slot.seq > seq {
					if slot.seq > oracleHealthSeq {
						oracleHealthSeq = slot.seq
						wantState = "ok"
					}
				} else if seq > oracleHealthSeq {
					oracleHealthSeq = seq
					wantState = "error"
				}
			case outcomeCancel:
				// Ignored for cache and connector health.
			}
		}
		if st := a.status(); st.State != wantState {
			rt.Fatalf("status = %+v, want state=%q (paths=%v outcomes=%v perm=%v)",
				st, wantState, reqPaths, outcomes, perm)
		}

		// No in-flight or fence metadata may leak once all requests settle.
		a.site.mu.Lock()
		inFlightLen := len(a.site.inFlight)
		fenceLen := len(a.site.fence)
		notFoundFenceLen := len(a.site.notFoundFence)
		a.site.mu.Unlock()
		if inFlightLen != 0 || fenceLen != 0 || notFoundFenceLen != 0 {
			rt.Fatalf("leaked fencing state: inFlight=%d fence=%d notFoundFence=%d", inFlightLen, fenceLen, notFoundFenceLen)
		}
	})
}
