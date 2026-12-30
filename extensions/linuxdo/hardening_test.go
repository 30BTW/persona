package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
	"pgregory.net/rapid"
)

func TestHardeningConfigureRaceAndTZReset(t *testing.T) {
	f := newFakeSite(t)
	sample(f)
	p := testPlugin(t, f, map[string]any{"tz": "UTC"})

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := range 20 {
			cfg := `{"tz":"UTC","categories":["开发调优"]}`
			if i%2 == 1 {
				cfg = `{"exclude_categories":["前沿快讯"]}`
			}
			_ = p.configure(pluginkit.InitParams{Protocol: 1, Config: json.RawMessage(cfg)})
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = p.uiRender(context.Background(), nil, json.RawMessage(`{"contribution":"hot","state":""}`))
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = p.cToolsCall(context.Background(), nil, json.RawMessage(`{"name":"linuxdo_hot","args":{}}`))
		}
	}()
	wg.Wait()

	// Clearing tz on re-init must reset p.loc back to time.Local.
	if err := p.configure(pluginkit.InitParams{Protocol: 1, Config: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if p.loc != time.Local {
		t.Fatalf("p.loc after clearing tz = %s, want %s", p.loc, time.Local)
	}
}

func TestHardeningListAndTopicViewBoundsEmptyTitleAndClip(t *testing.T) {
	f := newFakeSite(t)
	var items []item
	for i := range 320 {
		items = append(items, item{
			id:     int64(100 + i),
			title:  fmt.Sprintf("Topic %d", i),
			author: strings.Repeat("a", 1500),
			cat:    strings.Repeat("类", 1500),
			posts:  10,
			people: 5,
			ago:    time.Minute,
		})
	}
	// Blank title + duplicate ID + invalid ID=0.
	items = append(items,
		item{id: 500, title: "   ", author: "bob", cat: "开发", posts: 1, people: 1, ago: time.Minute},
		item{id: 100, title: "Duplicate 100", author: "dup", cat: "开发", posts: 1, people: 1, ago: time.Minute},
		item{id: 0, title: "Invalid zero id", author: "zero", cat: "开发", posts: 1, people: 1, ago: time.Minute},
	)
	f.feeds["/hot.rss"] = rss(items...)

	// Huge config filter to test footer clipping too.
	p := testPlugin(t, f, map[string]any{
		"exclude_keywords": []string{strings.Repeat("屏", 2500)},
	})
	v := render(t, p, "") // calls checkView (<=300 items, <=2000 runes, non-empty titles)
	page := texts(v)
	if strings.Contains(page, "→topic:0") {
		t.Fatalf("topic id 0 must not appear:\n%s", page)
	}

	// Verify blank-title topic in RSS still renders with fallback title and valid checkView.
	f.feeds["/top.rss?period=daily"] = rss(item{id: 500, title: "   ", author: "bob", cat: "开发", posts: 1, people: 1, ago: time.Minute})
	dv, _ := act(t, p, "", "list:daily")
	if !strings.Contains(texts(dv), "帖子 500") {
		t.Fatalf("blank RSS title missing fallback:\n%s", texts(dv))
	}

	// Topic page with blank title, huge username/tags, and zero reply timestamp.
	longTag := strings.Repeat("标", 1500)
	longUser := strings.Repeat("u", 2500)
	rawTopic, _ := json.Marshal(map[string]any{
		"id": 777, "title": "   ", "posts_count": 2, "like_count": 1, "views": 10, "participant_count": 2,
		"tags": []string{longTag, longTag},
		"post_stream": map[string]any{"posts": []map[string]any{
			{"id": 1, "username": longUser, "cooked": "<p>hello</p>", "post_number": 1, "post_type": 1},
			{"id": 2, "username": longUser, "cooked": "<p>reply</p>", "post_number": 2, "post_type": 1, "score": 10},
		}},
	})
	f.topics[777] = string(rawTopic)
	tv, _ := act(t, p, "", "topic:777")
	if tv.Title == "" {
		t.Fatal("topicPage title should have fallback when blank")
	}

	// clip must never exceed n runes and must not panic for n <= 0.
	if got := clip("一二三四五", 3); utf8.RuneCountInString(got) > 3 {
		t.Fatalf("clip(%q, 3) = %q (%d runes > 3)", "一二三四五", got, utf8.RuneCountInString(got))
	}
	if got := clip("hello", 0); got != "" {
		t.Fatalf("clip(hello, 0) = %q, want empty", got)
	}
	if got := clip("hello", -1); got != "" {
		t.Fatalf("clip(hello, -1) = %q, want empty", got)
	}
}

func TestHardeningTopicIDRejectsZero(t *testing.T) {
	for _, raw := range []string{`0`, `"0"`, `"https://linux.do/t/topic/0"`} {
		if id, err := topicID(json.RawMessage(raw)); err == nil {
			t.Errorf("topicID(%s) = %d, want error", raw, id)
		}
	}
}

func TestHardeningBadBodyDoesNotPoisonCacheAndCapsRetryAfter(t *testing.T) {
	f := newFakeSite(t)
	sample(f)
	p := testPlugin(t, f, nil)
	ctx := context.Background()

	// Seed good cache.
	if ts, err := p.hot(ctx, "hot", false); err != nil || len(ts) != 5 {
		t.Fatalf("initial hot: %d %v", len(ts), err)
	}
	// Upstream returns HTTP 200 HTML maintenance page (not RSS).
	f.mu.Lock()
	f.feeds["/hot.rss"] = "<html><body>maintenance</body></html>"
	f.mu.Unlock()

	// Refresh must NOT overwrite the good cached feed with HTML; stale good copy stands in and status becomes error.
	ts, err := p.hot(ctx, "hot", true)
	if err != nil || len(ts) != 5 {
		t.Fatalf("HTML 200 should fall back to cached feed: len=%d err=%v", len(ts), err)
	}
	st, _ := p.cStatus(ctx, nil, nil)
	if s := st.(connectorStatus); s.State != "error" {
		t.Fatalf("status after HTML 200 stand-in: %+v, want error", s)
	}
	// Fresh cached read must still parse cleanly (not poisoned!).
	if ts, err := p.hot(ctx, "hot", false); err != nil || len(ts) != 5 {
		t.Fatalf("cache was poisoned by HTML 200: len=%d err=%v", len(ts), err)
	}

	// Huge Retry-After must be capped at pauseMost (1 hour), not locking out for years.
	srv := newFakeSite(t)
	srv.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "99999999")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	s := newSite(srv.srv.URL)
	_, _ = s.fetch(ctx, "/hot.rss")
	if left := time.Until(s.paused); left > time.Hour+5*time.Second {
		t.Fatalf("Retry-After was not capped: paused for %v", left)
	}
}

func TestHardeningFetchCancelsWhileWaitingOnGate(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	defer unblock()

	s := newSite(srv.URL)
	s.http = srv.Client()

	firstDone := make(chan error, 1)
	go func() {
		_, err := s.fetch(t.Context(), "/hot.rss")
		firstDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first fetch never reached server")
	}

	ctx2, cancel2 := context.WithCancel(t.Context())
	secondDone := make(chan error, 1)
	go func() {
		_, err := s.fetch(ctx2, "/latest.rss")
		secondDone <- err
	}()
	cancel2()

	select {
	case err := <-secondDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("second fetch err = %v, want context.Canceled", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("second fetch remained blocked on site.gate after context cancellation")
	}

	unblock()
	if err := <-firstDone; err != nil {
		t.Fatalf("first fetch failed: %v", err)
	}
}

func TestHardeningNotFoundEvictsStaleTopicCache(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusForbidden} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			f := newFakeSite(t)
			sample(f)
			p := testPlugin(t, f, nil)
			ctx := context.Background()

			// Seed cache with topic 1001.
			if _, err := p.topic(ctx, 1001); err != nil {
				t.Fatalf("initial topic read: %v", err)
			}

			// Expire cached topic and make upstream return 404/403 (topic gone/locked).
			p.site.mu.Lock()
			entry := p.site.cache["/t/topic/1001.json"]
			entry.at = time.Now().Add(-topicFor - time.Minute)
			p.site.cache["/t/topic/1001.json"] = entry
			p.site.mu.Unlock()

			f.mu.Lock()
			f.status = code
			f.body = "gone"
			f.mu.Unlock()

			if _, err := p.topic(ctx, 1001); !errors.Is(err, errNoTopic) {
				t.Fatalf("expected errNoTopic on %d, got %v", code, err)
			}

			// Switch upstream to transient 503 outage: stale deleted topic must NOT be resurrected.
			f.mu.Lock()
			f.status = http.StatusServiceUnavailable
			f.body = "down"
			f.mu.Unlock()

			if _, err := p.topic(ctx, 1001); err == nil {
				t.Fatal("stale topic was resurrected from cache after errNoTopic eviction")
			}
		})
	}

	t.Run("validate_errNoTopic", func(t *testing.T) {
		f := newFakeSite(t)
		sample(f)
		p := testPlugin(t, f, nil)
		ctx := context.Background()

		if _, err := p.topic(ctx, 1001); err != nil {
			t.Fatalf("initial topic read: %v", err)
		}
		p.site.mu.Lock()
		entry := p.site.cache["/t/topic/1001.json"]
		entry.at = time.Now().Add(-topicFor - time.Minute)
		p.site.cache["/t/topic/1001.json"] = entry
		p.site.mu.Unlock()

		f.mu.Lock()
		f.topics[1001] = `{"id":0,"post_stream":{"posts":[]}}`
		f.mu.Unlock()

		if _, err := p.topic(ctx, 1001); !errors.Is(err, errNoTopic) {
			t.Fatalf("expected errNoTopic from empty topic payload, got %v", err)
		}

		f.mu.Lock()
		f.status = http.StatusServiceUnavailable
		f.body = "down"
		f.mu.Unlock()

		if _, err := p.topic(ctx, 1001); err == nil {
			t.Fatal("stale topic was resurrected after validate errNoTopic eviction")
		}
	})
}

func TestHardeningConcurrentEvictionBlocksPreGateStaleStandIn(t *testing.T) {
	path := "/t/topic/1001.json"
	firstEntered := make(chan struct{}, 1)
	secondAtGate := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	var reqCount atomic.Int32
	var gateCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqCount.Add(1)
		if n == 1 {
			firstEntered <- struct{}{}
			<-releaseFirst
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errors":["not found"]}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("down"))
	}))
	defer srv.Close()
	defer release()

	s := newSite(srv.URL)
	s.http = srv.Client()
	s.beforeGate = func() {
		if gateCalls.Add(1) == 2 {
			secondAtGate <- struct{}{}
		}
	}
	// Seed an expired cache entry so both callers bypass the fresh-cache fast path.
	s.cache[path] = cached{body: []byte("stale-topic"), at: time.Now().Add(-topicFor - time.Minute)}

	err1Ch := make(chan error, 1)
	go func() {
		_, err := s.get(t.Context(), path, topicFor)
		err1Ch <- err
	}()
	select {
	case <-firstEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("first request never reached server")
	}

	// Start second caller while first holds gate with stale cache entry still present.
	type res2 struct {
		body []byte
		err  error
	}
	res2Ch := make(chan res2, 1)
	go func() {
		b, err := s.get(t.Context(), path, topicFor)
		res2Ch <- res2{b, err}
	}()
	select {
	case <-secondAtGate:
	case <-time.After(3 * time.Second):
		t.Fatal("second request never reached gate")
	}

	release()
	if err := <-err1Ch; !errors.Is(err, errNoTopic) {
		t.Fatalf("first fetch err = %v, want errNoTopic", err)
	}
	got2 := <-res2Ch
	if got2.err == nil {
		t.Fatal("second fetch unexpectedly succeeded")
	}
	if len(got2.body) != 0 {
		t.Fatalf("second fetch resurrected evicted topic body %q after concurrent 404", string(got2.body))
	}
}

func TestHardeningCacheHitDoesNotClearErrorOrAdvanceLastSync(t *testing.T) {
	f := newFakeSite(t)
	sample(f)
	p := testPlugin(t, f, nil)
	ctx := context.Background()

	// Seed /hot.rss in cache and record real last_sync.
	if _, err := p.hot(ctx, "hot", false); err != nil {
		t.Fatalf("initial hot: %v", err)
	}
	st0 := func() connectorStatus {
		v, _ := p.cStatus(ctx, nil, nil)
		return v.(connectorStatus)
	}()
	if st0.State != "ok" || st0.LastSync == nil {
		t.Fatalf("initial status = %+v", st0)
	}
	firstSync := *st0.LastSync

	// Trigger rate limit on an uncached list.
	f.mu.Lock()
	f.status = http.StatusTooManyRequests
	f.body = "slow down"
	f.mu.Unlock()
	if _, err := p.hot(ctx, "latest", false); !errors.Is(err, errRateLimited) {
		t.Fatalf("latest under 429 = %v, want errRateLimited", err)
	}

	// Reading /hot.rss from memory cache must NOT clear rate_limited or advance last_sync.
	hitsBefore := f.hit("/hot.rss")
	if ts, err := p.hot(ctx, "hot", false); err != nil || len(ts) != 5 {
		t.Fatalf("cached hot read: len=%d err=%v", len(ts), err)
	}
	if f.hit("/hot.rss") != hitsBefore {
		t.Fatal("expected memory cache hit for /hot.rss")
	}
	stAfterCache := func() connectorStatus {
		v, _ := p.cStatus(ctx, nil, nil)
		return v.(connectorStatus)
	}()
	if stAfterCache.State != "rate_limited" {
		t.Fatalf("cache hit cleared rate_limited status: %+v", stAfterCache)
	}
	if stAfterCache.LastSync == nil || !stAfterCache.LastSync.Equal(firstSync) {
		t.Fatalf("cache hit advanced last_sync: got %v, want %v", stAfterCache.LastSync, firstSync)
	}

	// Clear pause & recover upstream: a real live fetch MUST restore ok status.
	p.site.paused = time.Time{}
	f.mu.Lock()
	f.status = 0
	f.mu.Unlock()
	if _, err := p.hot(ctx, "daily", false); err != nil {
		t.Fatalf("recovery hot(daily): %v", err)
	}
	stRecovered := func() connectorStatus {
		v, _ := p.cStatus(ctx, nil, nil)
		return v.(connectorStatus)
	}()
	if stRecovered.State != "ok" {
		t.Fatalf("live recovery did not restore ok status: %+v", stRecovered)
	}
}

func TestHardeningRetryAfterWhitespaceOverflowAndHTTPDate(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	future15m := now.Add(15 * time.Minute).Format(http.TimeFormat)
	future3h := now.Add(3 * time.Hour).Format(http.TimeFormat)
	past := now.Add(-5 * time.Minute).Format(http.TimeFormat)

	cases := []struct {
		name    string
		header  string
		wantMin time.Duration
		wantMax time.Duration
	}{
		{"trimmed seconds", " 180 ", 175 * time.Second, 185 * time.Second},
		{"overflow clamps to pauseMost", "99999999999999999999999999999", pauseMost - 5*time.Second, pauseMost + 5*time.Second},
		{"http-date future 15m", future15m, 14 * time.Minute, 16 * time.Minute},
		{"http-date future 3h clamps to pauseMost", future3h, pauseMost - 5*time.Second, pauseMost + 5*time.Second},
		{"http-date past falls back to pauseFor", past, pauseFor - 5*time.Second, pauseFor + 5*time.Second},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", tc.header)
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer srv.Close()

			s := newSite(srv.URL)
			s.http = srv.Client()
			if _, err := s.fetch(t.Context(), "/hot.rss"); !errors.Is(err, errRateLimited) {
				t.Fatalf("fetch err = %v, want errRateLimited", err)
			}
			left := time.Until(s.paused)
			if left < tc.wantMin || left > tc.wantMax {
				t.Fatalf("Retry-After %q paused for %v, want in [%v, %v]", tc.header, left, tc.wantMin, tc.wantMax)
			}
		})
	}
}

type trackingBody struct {
	closed atomic.Bool
}

func (b *trackingBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *trackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestHardeningFetchClosesBodyOnErrorAndNormalizesCancel(t *testing.T) {
	body := &trackingBody{}
	s := newSite("https://example.invalid")
	s.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"https://other.invalid/"}},
				Body:       body,
			}, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirect blocked")
		},
	}
	if _, err := s.fetch(t.Context(), "/hot.rss"); err == nil {
		t.Fatal("expected redirect error")
	}
	if !body.closed.Load() {
		t.Fatal("response body was not closed on http.Do redirect error")
	}

	// Transport returning an unrelated error after ctx is canceled must normalize to context.Canceled.
	ctx, cancel := context.WithCancel(t.Context())
	s2 := newSite("https://example.invalid")
	s2.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			cancel()
			return nil, errors.New("connection reset after abort")
		}),
	}
	if _, err := s2.fetch(ctx, "/hot.rss"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled transport err = %v, want context.Canceled", err)
	}
}

func TestHardeningSameTickAndOutOfOrderStatusFencing(t *testing.T) {
	p := newPlugin(t.Logf)
	statusOf := func() connectorStatus {
		v, _ := p.cStatus(t.Context(), nil, nil)
		return v.(connectorStatus)
	}
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	// Same-tick error immediately after success must surface as error (not suppressed by timestamp tie).
	p.recordStatus(1, base, nil)
	p.recordStatus(2, time.Time{}, errors.New("LINUX DO：HTTP 503"))
	if st := statusOf(); st.State != "error" || !strings.Contains(st.Error, "HTTP 503") || st.LastSync == nil || !st.LastSync.Equal(base) {
		t.Fatalf("same-tick error suppressed or lost sync: %+v", st)
	}

	// Newer success (seq 4) clears error; stale failure (seq 3) arriving late must NOT clobber recovery.
	t4 := base.Add(time.Minute)
	p.recordStatus(4, t4, nil)
	p.recordStatus(3, time.Time{}, errors.New("LINUX DO：HTTP 502"))
	if st := statusOf(); st.State != "ok" || st.Error != "" || st.LastSync == nil || !st.LastSync.Equal(t4) {
		t.Fatalf("stale error overwrote newer recovery: %+v", st)
	}

	// Newer error (seq 6) arrives BEFORE preceding success (seq 5):
	// both the newer failure AND the preceding successful last_sync must be retained.
	t5 := base.Add(2 * time.Minute)
	p.recordStatus(6, time.Time{}, errRateLimited)
	p.recordStatus(5, t5, nil)
	if st := statusOf(); st.State != "rate_limited" || st.LastSync == nil || !st.LastSync.Equal(t5) {
		t.Fatalf("out-of-order seq 5 success after seq 6 failure: got %+v, want rate_limited with last_sync=%v", st, t5)
	}

	// Even older success (seq 3) must NOT regress last_sync backwards.
	p.recordStatus(3, base.Add(30*time.Second), nil)
	if st := statusOf(); st.State != "rate_limited" || st.LastSync == nil || !st.LastSync.Equal(t5) {
		t.Fatalf("older success regressed last_sync: %+v", st)
	}

	// Non-connector outcomes (errNoTopic, context.Canceled, seq 0) must not advance fence or clear state.
	p.recordStatus(0, base.Add(5*time.Minute), nil)
	p.recordStatus(7, time.Time{}, errNoTopic)
	p.recordStatus(8, time.Time{}, context.Canceled)
	if st := statusOf(); st.State != "rate_limited" || st.LastSync == nil || !st.LastSync.Equal(t5) {
		t.Fatalf("ignored outcomes altered status: %+v", st)
	}
	// A real recovery at seq 7 must still apply since ignored errNoTopic/Canceled did not advance statusSeq past 6.
	t7 := base.Add(3 * time.Minute)
	p.recordStatus(7, t7, nil)
	if st := statusOf(); st.State != "ok" || st.LastSync == nil || !st.LastSync.Equal(t7) {
		t.Fatalf("recovery at seq 7 blocked by ignored outcome: %+v", st)
	}
}

type failingReadBody struct {
	closed atomic.Bool
}

func (b *failingReadBody) Read([]byte) (int, error) { return 0, errors.New("broken stream") }
func (b *failingReadBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestHardeningOversizedAndUnreadable429AndTopicGone(t *testing.T) {
	// 1. 429 with unreadable or oversized body must still apply Retry-After pause globally.
	t.Run("429_unreadable_body", func(t *testing.T) {
		body := &failingReadBody{}
		var hits atomic.Int32
		s := newSite("https://example.invalid")
		s.http = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				hits.Add(1)
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"123"}},
					Body:       body,
				}, nil
			}),
		}
		if _, err := s.fetch(t.Context(), "/hot.rss"); !errors.Is(err, errRateLimited) {
			t.Fatalf("unreadable 429 err = %v, want errRateLimited", err)
		}
		if !body.closed.Load() {
			t.Fatal("429 response body was not closed")
		}
		if left := time.Until(s.paused); left < 118*time.Second || left > 128*time.Second {
			t.Fatalf("unreadable 429 pause = %v, want ~123s", left)
		}
		if _, err := s.fetch(t.Context(), "/latest.rss"); !errors.Is(err, errRateLimited) || hits.Load() != 1 {
			t.Fatalf("subsequent call bypassed pause: err=%v hits=%d", err, hits.Load())
		}
	})

	t.Run("429_oversized_body", func(t *testing.T) {
		oldMost := answerMost
		answerMost = 64
		t.Cleanup(func() { answerMost = oldMost })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "180")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(strings.Repeat("x", 256)))
		}))
		defer srv.Close()

		s := newSite(srv.URL)
		s.http = srv.Client()
		if _, err := s.fetch(t.Context(), "/hot.rss"); !errors.Is(err, errRateLimited) {
			t.Fatalf("oversized 429 err = %v, want errRateLimited", err)
		}
		if left := time.Until(s.paused); left < 175*time.Second || left > 185*time.Second {
			t.Fatalf("oversized 429 pause = %v, want ~180s", left)
		}
	})

	// 2. Oversized non-challenge topic 404/403 must still classify as errNoTopic and evict cache;
	// oversized challenge topic 403 must classify as errChallenged and keep cached stand-in.
	for _, code := range []int{http.StatusNotFound, http.StatusForbidden} {
		t.Run(fmt.Sprintf("topic_oversized_%d", code), func(t *testing.T) {
			oldMost := answerMost
			answerMost = 4096
			t.Cleanup(func() { answerMost = oldMost })

			var mode atomic.Int32 // 0=valid, 1=oversized gone, 2=503 outage, 3=oversized challenge
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				switch mode.Load() {
				case 0:
					_, _ = w.Write([]byte(topicJSON(1001, "Live", "<p>ok</p>")))
				case 1:
					w.WriteHeader(code)
					_, _ = w.Write([]byte("missing" + strings.Repeat("x", 8192)))
				case 2:
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte("down"))
				case 3:
					w.WriteHeader(code)
					_, _ = w.Write([]byte("Just a moment" + strings.Repeat("x", 8192)))
				}
			}))
			defer srv.Close()

			p := newPlugin(t.Logf)
			p.site = newSite(srv.URL)
			p.site.http = srv.Client()

			// Seed cache and verify oversized non-challenge 404/403 evicts cache.
			if _, err := p.topic(t.Context(), 1001); err != nil {
				t.Fatalf("seed topic: %v", err)
			}
			p.site.mu.Lock()
			e := p.site.cache["/t/topic/1001.json"]
			e.at = time.Now().Add(-topicFor - time.Minute)
			p.site.cache["/t/topic/1001.json"] = e
			p.site.mu.Unlock()

			mode.Store(1)
			if _, err := p.topic(t.Context(), 1001); !errors.Is(err, errNoTopic) {
				t.Fatalf("oversized topic %d err = %v, want errNoTopic", code, err)
			}
			mode.Store(2)
			if _, err := p.topic(t.Context(), 1001); err == nil {
				t.Fatalf("oversized topic %d failed to evict cached topic", code)
			}

			// Re-seed cache and verify oversized challenge still falls back to cached stand-in.
			mode.Store(0)
			if _, err := p.topic(t.Context(), 1001); err != nil {
				t.Fatalf("re-seed topic: %v", err)
			}
			p.site.mu.Lock()
			e = p.site.cache["/t/topic/1001.json"]
			e.at = time.Now().Add(-topicFor - time.Minute)
			p.site.cache["/t/topic/1001.json"] = e
			p.site.mu.Unlock()

			mode.Store(3)
			if doc, err := p.topic(t.Context(), 1001); err != nil || doc.ID != 1001 {
				t.Fatalf("oversized challenge topic %d: doc=%+v err=%v", code, doc, err)
			}
			st, _ := p.cStatus(t.Context(), nil, nil)
			if st.(connectorStatus).State != "error" || len(st.(connectorStatus).Guide) == 0 {
				t.Fatalf("oversized challenge did not set challenge guide/error: %+v", st)
			}
		})
	}
}

func TestHardeningParseRetryAfterRapidProperty(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	minD := time.Minute
	maxSecsBig := big.NewInt(int64(pauseMost / time.Second))

	rapid.Check(t, func(rt *rapid.T) {
		switch rapid.IntRange(0, 3).Draw(rt, "kind") {
		case 0: // arbitrary unsigned digit string with optional surrounding whitespace
			nDigits := rapid.IntRange(1, 40).Draw(rt, "nDigits")
			var sb strings.Builder
			for range nDigits {
				sb.WriteByte(byte('0' + rapid.IntRange(0, 9).Draw(rt, "d")))
			}
			digits := sb.String()
			padL := strings.Repeat(" ", rapid.IntRange(0, 3).Draw(rt, "padL"))
			padR := strings.Repeat(" ", rapid.IntRange(0, 3).Draw(rt, "padR"))
			got := parseRetryAfter(padL+digits+padR, now)

			val, _ := new(big.Int).SetString(digits, 10)
			var want time.Duration
			switch {
			case val.Sign() <= 0:
				want = pauseFor
			case val.Cmp(maxSecsBig) >= 0:
				want = pauseMost
			default:
				want = max(time.Duration(val.Int64())*time.Second, minD)
			}
			if got != want {
				rt.Fatalf("parseRetryAfter(%q) = %v, want %v", padL+digits+padR, got, want)
			}
		case 1: // signed numeric strings (+N or -N) must fall back to pauseFor (RFC 9110 delay-seconds is 1*DIGIT)
			sign := rapid.SampledFrom([]string{"+", "-"}).Draw(rt, "sign")
			num := rapid.Int64Range(0, 10000).Draw(rt, "num")
			raw := fmt.Sprintf("%s%d", sign, num)
			if got := parseRetryAfter(raw, now); got != pauseFor {
				rt.Fatalf("parseRetryAfter(%q) = %v, want pauseFor (%v)", raw, got, pauseFor)
			}
		case 2: // RFC 9110 HTTP-date (IMF-fixdate / RFC850 / ANSIC)
			deltaSec := rapid.Int64Range(-7200, 14400).Draw(rt, "deltaSec")
			layout := rapid.SampledFrom([]string{http.TimeFormat, time.RFC850, time.ANSIC}).Draw(rt, "layout")
			target := now.Add(time.Duration(deltaSec) * time.Second).UTC()
			raw := target.Format(layout)
			got := parseRetryAfter(raw, now)
			var want time.Duration
			if deltaSec <= 0 {
				want = pauseFor
			} else {
				want = min(max(time.Duration(deltaSec)*time.Second, minD), pauseMost)
			}
			if got != want {
				rt.Fatalf("parseRetryAfter(%q) = %v, want %v", raw, got, want)
			}
		case 3: // arbitrary string must never panic and must stay bounded within [1m, pauseMost]
			raw := rapid.String().Draw(rt, "raw")
			got := parseRetryAfter(raw, now)
			if got < minD || got > pauseMost {
				rt.Fatalf("parseRetryAfter(%q) = %v outside [%v, %v]", raw, got, minD, pauseMost)
			}
		}
	})
}

func TestHardeningCacheAndStatusStateMachineRapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := newFakeSite(t)
		sample(f)
		p := testPlugin(t, f, nil)
		ctx := context.Background()

		// Reference model for topic cache presence/freshness and connector health.
		topicCached := false
		topicFresh := false
		listCached := false
		wantErrKind := "" // "", "error", "rate_limited"
		hasSync := false
		var lastSync time.Time

		// Part A: live/cached read & eviction state machine through plugin + site.
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.IntRange(0, 7).Draw(rt, "op")
			switch op {
			case 0: // live topic 200 (after expiring cache so it hits upstream)
				p.site.paused = time.Time{}
				p.site.mu.Lock()
				if e, ok := p.site.cache["/t/topic/1001.json"]; ok {
					e.at = time.Now().Add(-topicFor - time.Minute)
					p.site.cache["/t/topic/1001.json"] = e
				}
				p.site.mu.Unlock()
				f.mu.Lock()
				f.status = 0
				f.topics[1001] = topicJSON(1001, "Live Topic", "<p>hello</p>")
				f.mu.Unlock()
				if _, err := p.topic(ctx, 1001); err != nil {
					rt.Fatalf("step %d live topic 200: %v", step, err)
				}
				topicCached = true
				topicFresh = true
				wantErrKind = ""
				hasSync = true
				st, _ := p.cStatus(ctx, nil, nil)
				lastSync = *st.(connectorStatus).LastSync
			case 1: // expired topic -> 404/403 errNoTopic (evicts cache, preserves connector status)
				p.site.paused = time.Time{}
				p.site.mu.Lock()
				if e, ok := p.site.cache["/t/topic/1001.json"]; ok {
					e.at = time.Now().Add(-topicFor - time.Minute)
					p.site.cache["/t/topic/1001.json"] = e
				}
				p.site.mu.Unlock()
				code := rapid.SampledFrom([]int{http.StatusNotFound, http.StatusForbidden}).Draw(rt, "goneCode")
				f.mu.Lock()
				f.status = code
				f.body = "gone"
				f.mu.Unlock()
				if _, err := p.topic(ctx, 1001); !errors.Is(err, errNoTopic) {
					rt.Fatalf("step %d topic %d: got %v, want errNoTopic", step, code, err)
				}
				topicCached = false
				topicFresh = false
			case 2: // expired topic -> 503 outage (stand-in ONLY if topicCached, sets error)
				p.site.paused = time.Time{}
				p.site.mu.Lock()
				if e, ok := p.site.cache["/t/topic/1001.json"]; ok {
					e.at = time.Now().Add(-topicFor - time.Minute)
					p.site.cache["/t/topic/1001.json"] = e
				}
				p.site.mu.Unlock()
				topicFresh = false
				f.mu.Lock()
				f.status = http.StatusServiceUnavailable
				f.body = "down"
				f.mu.Unlock()
				_, err := p.topic(ctx, 1001)
				if topicCached && err != nil {
					rt.Fatalf("step %d topic 503 with cache: unexpected err %v", step, err)
				}
				if !topicCached && err == nil {
					rt.Fatalf("step %d topic 503 without cache resurrected deleted/absent topic", step)
				}
				wantErrKind = "error"
			case 3: // live list 200 (force refresh)
				p.site.paused = time.Time{}
				f.mu.Lock()
				f.status = 0
				f.mu.Unlock()
				if _, err := p.hot(ctx, "hot", true); err != nil {
					rt.Fatalf("step %d live list 200: %v", step, err)
				}
				listCached = true
				wantErrKind = ""
				hasSync = true
				st, _ := p.cStatus(ctx, nil, nil)
				lastSync = *st.(connectorStatus).LastSync
			case 4: // list 429 rate-limited (force refresh)
				p.site.paused = time.Time{}
				f.mu.Lock()
				f.status = http.StatusTooManyRequests
				f.body = "slow"
				f.mu.Unlock()
				_, err := p.hot(ctx, "hot", true)
				if listCached && err != nil {
					rt.Fatalf("step %d list 429 with cache: unexpected err %v", step, err)
				}
				if !listCached && !errors.Is(err, errRateLimited) {
					rt.Fatalf("step %d list 429 without cache: got %v", step, err)
				}
				wantErrKind = "rate_limited"
			case 5: // fresh memory-cache hit on list (if cached): must NOT clear error or move last_sync
				if !listCached {
					continue
				}
				if _, err := p.hot(ctx, "hot", false); err != nil {
					rt.Fatalf("step %d cached list hit failed: %v", step, err)
				}
			case 6: // fresh memory-cache hit on topic (if cached & fresh): must NOT clear error or move last_sync
				if !topicFresh {
					continue
				}
				if _, err := p.topic(ctx, 1001); err != nil {
					rt.Fatalf("step %d cached topic hit failed: %v", step, err)
				}
			case 7: // canceled request must never change cache or status
				cctx, cancel := context.WithCancel(ctx)
				cancel()
				_, _ = p.hot(cctx, "hot", true)
			}

			stAny, _ := p.cStatus(ctx, nil, nil)
			st := stAny.(connectorStatus)
			wantState := "ok"
			if wantErrKind != "" {
				wantState = wantErrKind
			}
			if st.State != wantState {
				rt.Fatalf("step %d (op %d): status state = %q, want %q (%+v)", step, op, st.State, wantState, st)
			}
			if hasSync {
				if st.LastSync == nil || !st.LastSync.Equal(lastSync) {
					rt.Fatalf("step %d (op %d): last_sync = %v, want %v", step, op, st.LastSync, lastSync)
				}
			} else if st.LastSync != nil {
				rt.Fatalf("step %d (op %d): unexpected last_sync %v before any success", step, op, st.LastSync)
			}
		}

		// Part B: arbitrary out-of-order recordStatus delivery against exact sequence-max reference model.
		p2 := newPlugin(nil)
		base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
		var maxOKSeq, maxStatusSeq uint64
		var wantOKAt time.Time
		var wantErr error

		nEvents := rapid.IntRange(1, 20).Draw(rt, "nEvents")
		for i := 0; i < nEvents; i++ {
			seq := uint64(rapid.IntRange(0, 12).Draw(rt, "seq"))
			kind := rapid.IntRange(0, 4).Draw(rt, "evKind")
			at := base.Add(time.Duration(seq) * time.Second)
			var err error
			switch kind {
			case 0:
				err = nil
			case 1:
				err = errors.New("LINUX DO：HTTP 503")
			case 2:
				err = errRateLimited
			case 3:
				err = errNoTopic
			case 4:
				err = context.Canceled
			}
			p2.recordStatus(seq, at, err)
			if seq != 0 && !errors.Is(err, errNoTopic) && !errors.Is(err, context.Canceled) {
				if err == nil {
					if seq > maxOKSeq {
						maxOKSeq = seq
						wantOKAt = at
					}
					if seq > maxStatusSeq {
						maxStatusSeq = seq
						wantErr = nil
					}
				} else if seq > maxStatusSeq {
					maxStatusSeq = seq
					wantErr = err
				}
			}
			gotAny, _ := p2.cStatus(ctx, nil, nil)
			got := gotAny.(connectorStatus)
			wantSt := "ok"
			if wantErr != nil {
				if errors.Is(wantErr, errRateLimited) {
					wantSt = "rate_limited"
				} else {
					wantSt = "error"
				}
			}
			if got.State != wantSt {
				rt.Fatalf("event %d: state=%q, want %q", i, got.State, wantSt)
			}
			if maxOKSeq == 0 && got.LastSync != nil {
				rt.Fatalf("event %d: got unexpected LastSync %v", i, got.LastSync)
			}
			if maxOKSeq > 0 && (got.LastSync == nil || !got.LastSync.Equal(wantOKAt)) {
				rt.Fatalf("event %d: LastSync=%v, want %v", i, got.LastSync, wantOKAt)
			}
		}
	})
}

func TestHardeningParseRetryAfterBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		header string
		want   time.Duration
	}{
		{"", pauseFor},
		{"   ", pauseFor},
		{"0", pauseFor},
		{"000000000000000000000000", pauseFor},
		{"-10", pauseFor},
		{"+120", pauseFor},
		{"30", time.Minute},
		{" 180 ", 3 * time.Minute},
		{"0000180", 3 * time.Minute},
		{"3600", pauseMost},
		{"99999999", pauseMost},
		{"18446744073709551615", pauseMost},
		{"18446744073709551616", pauseMost},
		{"99999999999999999999999999999", pauseMost},
		{now.Add(10 * time.Second).Format(http.TimeFormat), time.Minute},
		{now.Add(15 * time.Minute).Format(http.TimeFormat), 15 * time.Minute},
		{now.Add(3 * time.Hour).Format(http.TimeFormat), pauseMost},
		{"Fri, 31 Dec 9999 23:59:59 GMT", pauseMost},
		{now.Format(http.TimeFormat), pauseFor},
		{now.Add(-time.Minute).Format(http.TimeFormat), pauseFor},
		{"not-a-retry-after", pauseFor},
	}
	for _, tc := range cases {
		if got := parseRetryAfter(tc.header, now); got != tc.want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}

func TestHardeningConcurrentReadsAndStatusRace(t *testing.T) {
	f := newFakeSite(t)
	sample(f)
	p := testPlugin(t, f, nil)

	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for step := range 10 {
				ctx := t.Context()
				switch (id + step) % 4 {
				case 0:
					_, _ = p.hot(ctx, "hot", step%2 == 0)
				case 1:
					_, _ = p.topic(ctx, 1001)
				case 2:
					_, _ = p.topic(ctx, 9999)
				case 3:
					_, _ = p.cStatus(ctx, nil, nil)
				}
			}
		}(i)
	}
	wg.Wait()
}
