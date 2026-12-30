package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestHardening404EvictsCacheAndOversizedErrorBody(t *testing.T) {
	t.Run("404_evicts_cached_entry_and_blocks_stale_fallback", func(t *testing.T) {
		var mode atomic.Int32 // 0=200, 1=404, 2=500
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			switch mode.Load() {
			case 0:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":101,"title":"Alive","url":"https://dev.to/u/alive","user":{"name":"A","username":"a"}}`))
			case 1:
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		defer srv.Close()

		c := newClient(srv.URL)
		if _, err := c.article(t.Context(), 101); err != nil {
			t.Fatalf("seed cache: %v", err)
		}

		// Expire cached entry so the next read hits upstream.
		c.mu.Lock()
		entry := c.cache["/articles/101"]
		entry.at = time.Now().Add(-10 * time.Minute)
		c.cache["/articles/101"] = entry
		c.mu.Unlock()

		mode.Store(1)
		if _, err := c.article(t.Context(), 101); !errors.Is(err, errNotFound) {
			t.Fatalf("404 err = %v, want errNotFound", err)
		}

		c.mu.Lock()
		_, stillCached := c.cache["/articles/101"]
		c.mu.Unlock()
		if stillCached {
			t.Fatal("404 left deleted article in cache")
		}

		mode.Store(2)
		data, err := c.get(t.Context(), "/articles/101", 0)
		if err == nil {
			t.Fatal("expected HTTP 500 error after 404 eviction")
		}
		if strings.Contains(err.Error(), "stale") || len(data) != 0 {
			t.Fatalf("500 after 404 returned stale data: data=%q err=%v", string(data), err)
		}
	})

	t.Run("oversized_404_and_503_preserve_status_classification", func(t *testing.T) {
		var statusCode atomic.Int32
		oversized := bytes.Repeat([]byte("x"), 4<<20+128)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(int(statusCode.Load()))
			_, _ = w.Write(oversized)
		}))
		defer srv.Close()

		a := &app{client: newClient(srv.URL)}
		statusCode.Store(http.StatusNotFound)
		_, err := a.callTool(t.Context(), "devto_read", json.RawMessage(`{"id":55}`))
		if !errors.Is(err, errNotFound) {
			t.Fatalf("oversized 404 err = %v, want errNotFound", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("oversized 404 poisoned status: %+v", st)
		}

		statusCode.Store(http.StatusServiceUnavailable)
		_, err = a.callTool(t.Context(), "devto_articles", json.RawMessage(`{}`))
		if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
			t.Fatalf("oversized 503 err = %v, want HTTP 503", err)
		}
	})

	t.Run("comments_rejects_non_positive_id_without_network", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		}))
		defer srv.Close()

		c := newClient(srv.URL)
		for _, id := range []int64{0, -1, -999} {
			_, err := c.comments(t.Context(), id)
			var ie inputError
			if !errors.As(err, &ie) {
				t.Fatalf("comments(%d) err = %v, want inputError", id, err)
			}
		}
		if hits.Load() != 0 {
			t.Fatalf("invalid comments IDs made %d network requests", hits.Load())
		}
	})
}

func TestHardeningConcurrentFetchAndEvictionFencing(t *testing.T) {
	t.Run("slow_older_fetch_does_not_overwrite_newer_cache_entry", func(t *testing.T) {
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				close(firstStarted)
				<-releaseFirst
				_, _ = w.Write([]byte(`{"id":7,"title":"OLD","url":"https://dev.to/u/old","user":{"name":"A","username":"a"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":7,"title":"NEW","url":"https://dev.to/u/new","user":{"name":"A","username":"a"}}`))
		}))
		defer srv.Close()
		defer release()

		c := newClient(srv.URL)
		errCh := make(chan error, 1)
		go func() {
			_, err := c.article(t.Context(), 7)
			errCh <- err
		}()
		<-firstStarted

		// Second request starts and finishes while first is still blocked.
		got2, err := c.article(t.Context(), 7)
		if err != nil || got2.Title != "NEW" {
			t.Fatalf("second fetch = %+v, %v", got2, err)
		}

		release()
		if err := <-errCh; err != nil {
			t.Fatalf("first fetch err: %v", err)
		}

		// Subsequent cache hit must serve NEW, not OLD.
		cachedItem, err := c.article(t.Context(), 7)
		if err != nil {
			t.Fatalf("cached read: %v", err)
		}
		if cachedItem.Title != "NEW" {
			t.Fatalf("slow older fetch overwrote newer cache entry: got %q, want NEW", cachedItem.Title)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected cached read without 3rd HTTP hit, got %d hits", calls.Load())
		}
	})

	t.Run("slow_older_fetch_does_not_resurrect_404_eviction", func(t *testing.T) {
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			switch n {
			case 1:
				close(firstStarted)
				<-releaseFirst
				_, _ = w.Write([]byte(`{"id":8,"title":"ZOMBIE","url":"https://dev.to/u/z","user":{"name":"A","username":"a"}}`))
			case 2:
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		defer release()

		c := newClient(srv.URL)
		errCh := make(chan error, 1)
		go func() {
			_, err := c.article(t.Context(), 8)
			errCh <- err
		}()
		<-firstStarted

		if _, err := c.article(t.Context(), 8); !errors.Is(err, errNotFound) {
			t.Fatalf("second fetch err = %v, want errNotFound", err)
		}

		release()
		if err := <-errCh; err != nil {
			t.Fatalf("first fetch err: %v", err)
		}

		// Cache must remain empty so the next read hits upstream (404), not ZOMBIE.
		item, err := c.article(t.Context(), 8)
		if !errors.Is(err, errNotFound) {
			t.Fatalf("slow older fetch resurrected 404 entry: item=%+v err=%v", item, err)
		}
	})

	t.Run("503_after_concurrent_404_eviction_does_not_return_stale_cache", func(t *testing.T) {
		var mode atomic.Int32 // 0=seed 200, 1=block then 503, 2=immediate 404
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			switch mode.Load() {
			case 0:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":9,"title":"Seed","url":"https://dev.to/u/s","user":{"name":"A","username":"a"}}`))
			case 1:
				close(firstStarted)
				<-releaseFirst
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		defer release()

		c := newClient(srv.URL)
		if _, err := c.article(t.Context(), 9); err != nil {
			t.Fatalf("seed: %v", err)
		}
		c.mu.Lock()
		e := c.cache["/articles/9"]
		e.at = time.Now().Add(-10 * time.Minute)
		c.cache["/articles/9"] = e
		c.mu.Unlock()

		mode.Store(1)
		type getRes struct {
			data []byte
			err  error
		}
		resCh := make(chan getRes, 1)
		go func() {
			d, err := c.get(t.Context(), "/articles/9", 5*time.Minute)
			resCh <- getRes{d, err}
		}()
		<-firstStarted

		mode.Store(2)
		if _, err := c.article(t.Context(), 9); !errors.Is(err, errNotFound) {
			t.Fatalf("concurrent 404 err = %v", err)
		}

		release()
		got := <-resCh
		if got.err == nil {
			t.Fatal("expected 503 error")
		}
		if strings.Contains(got.err.Error(), "stale") || len(got.data) != 0 {
			t.Fatalf("503 after concurrent 404 returned deleted stale entry: data=%q err=%v", string(got.data), got.err)
		}
	})
}

func TestHardeningCacheHitPreservesHealthStatus(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("tag") == "broken" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		switch r.URL.Path {
		case "/articles":
			_, _ = w.Write([]byte(`[{"id":101,"title":"Cached","url":"https://dev.to/u/c","user":{"name":"A","username":"a"}}]`))
		case "/articles/101":
			_, _ = w.Write([]byte(`{"id":101,"title":"Cached","url":"https://dev.to/u/c","user":{"name":"A","username":"a"}}`))
		case "/comments":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL)}
	if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("seed articles: %v", err)
	}
	if _, err := a.callTool(t.Context(), "devto_read", json.RawMessage(`{"id":101}`)); err != nil {
		t.Fatalf("seed article+comments: %v", err)
	}
	initialSync, ok := a.status()["last_sync"].(time.Time)
	if !ok || initialSync.IsZero() {
		t.Fatalf("expected non-zero last_sync after live fetch, got %+v", a.status())
	}

	// Trigger a live upstream failure on a different query.
	if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"tag":"broken"}`)); err == nil {
		t.Fatal("expected 502 error for broken tag")
	}
	if st := a.status(); st["state"] != "error" {
		t.Fatalf("expected error status after 502, got %+v", st)
	}

	hitsBefore := hits.Load()
	// Pure cache hits via tools and UI must preserve active error and last_sync.
	if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("cached devto_articles: %v", err)
	}
	if _, err := a.callTool(t.Context(), "devto_read", json.RawMessage(`{"id":101}`)); err != nil {
		t.Fatalf("cached devto_read: %v", err)
	}
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}); err != nil {
		t.Fatalf("cached list render: %v", err)
	}
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "detail", ArticleID: 101}),
	}}); err != nil {
		t.Fatalf("cached detail render: %v", err)
	}
	if hits.Load() != hitsBefore {
		t.Fatalf("expected 0 network calls on cache hits, got %d", hits.Load()-hitsBefore)
	}

	st := a.status()
	if st["state"] != "error" {
		t.Fatalf("cache hits cleared active error status: %+v", st)
	}
	gotSync, _ := st["last_sync"].(time.Time)
	if !gotSync.Equal(initialSync) {
		t.Fatalf("cache hits altered last_sync: got %v, want %v", gotSync, initialSync)
	}

	// A genuine network success recovers status to ok.
	if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"tag":"go"}`)); err != nil {
		t.Fatalf("live recovery fetch: %v", err)
	}
	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("live fetch did not recover status: %+v", st)
	}
}

func TestHardeningOutOfOrderHealthRecordFencing(t *testing.T) {
	t.Run("stale_failure_does_not_overwrite_newer_success", func(t *testing.T) {
		slowStarted := make(chan struct{})
		releaseSlow := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseSlow) }) }

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("tag") == "slowfail" {
				close(slowStarted)
				<-releaseSlow
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		}))
		defer srv.Close()
		defer release()

		a := &app{client: newClient(srv.URL)}
		slowDone := make(chan error, 1)
		go func() {
			_, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"tag":"slowfail"}`))
			slowDone <- err
		}()
		<-slowStarted

		if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"tag":"fastok"}`)); err != nil {
			t.Fatalf("fast ok failed: %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("status after fast ok = %+v, want ok", st)
		}

		release()
		if err := <-slowDone; err == nil {
			t.Fatal("expected slow failure")
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("stale failure overwrote newer success: %+v", st)
		}
	})

	t.Run("stale_success_does_not_clear_newer_error_but_records_last_sync", func(t *testing.T) {
		slowStarted := make(chan struct{})
		releaseSlow := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseSlow) }) }

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("tag") == "slowok" {
				close(slowStarted)
				<-releaseSlow
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[]`))
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer srv.Close()
		defer release()

		a := &app{client: newClient(srv.URL)}
		slowDone := make(chan error, 1)
		go func() {
			_, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"tag":"slowok"}`))
			slowDone <- err
		}()
		<-slowStarted

		if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"tag":"fastfail"}`)); err == nil {
			t.Fatal("expected fast failure")
		}
		if st := a.status(); st["state"] != "error" {
			t.Fatalf("status after fast fail = %+v, want error", st)
		}

		release()
		if err := <-slowDone; err != nil {
			t.Fatalf("slow ok err: %v", err)
		}
		st := a.status()
		if st["state"] != "error" {
			t.Fatalf("stale success cleared newer error: %+v", st)
		}
		if syncAt, ok := st["last_sync"].(time.Time); !ok || syncAt.IsZero() {
			t.Fatalf("out-of-order success failed to record last_sync: %+v", st)
		}
	})

	t.Run("paginated_render_records_later_page_failure_after_concurrent_success", func(t *testing.T) {
		page1Started := make(chan struct{})
		releasePage1 := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePage1) }) }

		fullPage := make([]map[string]any, feedPageSize)
		for i := range fullPage {
			fullPage[i] = map[string]any{
				"id":       i + 1,
				"title":    "Page1",
				"url":      "https://dev.to/u/p",
				"tag_list": []string{"go"},
				"user":     map[string]string{"name": "A", "username": "a"},
			}
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("tag") == "concurrent" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			switch r.URL.Query().Get("page") {
			case "1":
				close(page1Started)
				<-releasePage1
				_ = json.NewEncoder(w).Encode(fullPage)
			case "2":
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				_, _ = w.Write([]byte(`[]`))
			}
		}))
		defer srv.Close()
		defer release()

		a := &app{client: newClient(srv.URL)}
		renderDone := make(chan error, 1)
		go func() {
			_, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale:    "en",
				UIVersion: 6,
				State:     ext.EncodeState(pageState{Page: 1, Mode: "list"}),
			}})
			renderDone <- err
		}()
		<-page1Started

		// A concurrent tool call succeeds while page 1 is in flight.
		if _, err := a.callTool(t.Context(), "devto_articles", json.RawMessage(`{"tag":"concurrent"}`)); err != nil {
			t.Fatalf("concurrent tool call failed: %v", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("status after concurrent success = %+v, want ok", st)
		}

		// Releasing page 1 triggers page 2, which fails with 503 after the
		// concurrent success and must transition health status to error.
		release()
		err := <-renderDone
		if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
			t.Fatalf("paginated render err = %v, want HTTP 503", err)
		}
		if st := a.status(); st["state"] != "error" {
			t.Fatalf("later page 2 503 was discarded by stale render seq: %+v", st)
		}
	})
}

func TestHardeningPathSeqBoundAndFloorFencing(t *testing.T) {
	c := newClient("https://dev.to/api")
	// Mint an old sequence for /articles/1 before populating > maxPathSeqEntries other paths.
	c.mu.Lock()
	c.nextSeq++
	staleSeq := c.nextSeq
	c.mu.Unlock()

	for i := 2; i <= maxPathSeqEntries+50; i++ {
		path := "/articles/" + strconv.Itoa(i)
		c.mu.Lock()
		c.nextSeq++
		seq := c.nextSeq
		c.mu.Unlock()
		c.evictCacheSeq(path, seq)
	}

	c.mu.Lock()
	pathSeqLen := len(c.pathSeq)
	floor := c.floorSeq
	c.mu.Unlock()
	if pathSeqLen > maxPathSeqEntries {
		t.Fatalf("pathSeq grew to %d, want <= %d", pathSeqLen, maxPathSeqEntries)
	}
	if floor < staleSeq {
		t.Fatalf("floorSeq = %d, expected >= %d after overflow eviction", floor, staleSeq)
	}

	// A stale fetch below floorSeq cannot populate cache.
	c.storeCacheSeq("/articles/1", staleSeq, []byte(`{"id":1}`))
	if _, ok := c.currentCached("/articles/1"); ok {
		t.Fatal("stale fetch below floorSeq populated cache")
	}

	// A fresh fetch above floorSeq still caches normally.
	c.mu.Lock()
	c.nextSeq++
	freshSeq := c.nextSeq
	c.mu.Unlock()
	c.storeCacheSeq("/articles/1", freshSeq, []byte(`{"id":1,"title":"Fresh"}`))
	got, ok := c.currentCached("/articles/1")
	if !ok || !strings.Contains(string(got), "Fresh") {
		t.Fatalf("fresh fetch after floor advance failed to cache: ok=%v got=%q", ok, string(got))
	}
}

func TestHardeningCacheAndStatusStateMachineRapid(t *testing.T) {
	type serverReply struct {
		status int
		title  string
	}

	var mu sync.Mutex
	replies := map[string]serverReply{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		rep, ok := replies[r.URL.Path]
		mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if rep.status != http.StatusOK {
			w.WriteHeader(rep.status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":1,"title":%q,"url":"https://dev.to/u/1","user":{"name":"A","username":"a"}}`, rep.title)
	}))
	defer srv.Close()

	rapid.Check(t, func(rt *rapid.T) {
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		nowFn := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}

		c := newClient(srv.URL)
		c.clock = nowFn
		a := &app{client: c, clock: nowFn}

		// Model state for 3 article IDs and app health.
		type modelCache struct {
			present bool
			title   string
			at      time.Time
		}
		cacheModel := map[int64]modelCache{}
		wantErr := false
		wantLastOK := time.Time{}

		steps := rapid.IntRange(5, 25).Draw(rt, "steps")
		for step := range steps {
			id := int64(rapid.IntRange(1, 3).Draw(rt, "id"))
			path := "/articles/" + strconv.FormatInt(id, 10)
			op := rapid.IntRange(0, 5).Draw(rt, "op")

			switch op {
			case 0: // Advance clock past article TTL (5m)
				advance(6 * time.Minute)
			case 1: // Live or cached read when server returns 200 OK
				title := fmt.Sprintf("v-%d-%d", id, step)
				mu.Lock()
				replies[path] = serverReply{status: http.StatusOK, title: title}
				mu.Unlock()

				_, gen, seq := a.begin()
				item, fromCache, err := c.articleWithSource(context.Background(), id)
				if err != nil || !fromCache {
					a.recordSeq(gen, seq, err)
				}
				if err != nil {
					rt.Fatalf("step %d: 200 read failed: %v", step, err)
				}
				mc := cacheModel[id]
				if mc.present && nowFn().Sub(mc.at) < 5*time.Minute {
					if !fromCache || item.Title != mc.title {
						rt.Fatalf("step %d: expected fresh cache hit %q, got fromCache=%v title=%q", step, mc.title, fromCache, item.Title)
					}
				} else {
					if fromCache || item.Title != title {
						rt.Fatalf("step %d: expected live fetch %q, got fromCache=%v title=%q", step, title, fromCache, item.Title)
					}
					cacheModel[id] = modelCache{present: true, title: title, at: nowFn()}
					wantErr = false
					wantLastOK = nowFn()
				}
			case 2: // Read when server returns 404 (evicts expired cache, preserves status)
				mu.Lock()
				replies[path] = serverReply{status: http.StatusNotFound}
				mu.Unlock()

				_, gen, seq := a.begin()
				item, fromCache, err := c.articleWithSource(context.Background(), id)
				if err != nil || !fromCache {
					a.recordSeq(gen, seq, err)
				}
				mc := cacheModel[id]
				if mc.present && nowFn().Sub(mc.at) < 5*time.Minute {
					if err != nil || !fromCache || item.Title != mc.title {
						rt.Fatalf("step %d: fresh cache should satisfy before 404: item=%+v fromCache=%v err=%v", step, item, fromCache, err)
					}
				} else {
					if !errors.Is(err, errNotFound) {
						rt.Fatalf("step %d: expected errNotFound, got %v", step, err)
					}
					delete(cacheModel, id)
				}
			case 3: // Read when server returns 502 (sets error only on cache miss)
				mu.Lock()
				replies[path] = serverReply{status: http.StatusBadGateway}
				mu.Unlock()

				_, gen, seq := a.begin()
				item, fromCache, err := c.articleWithSource(context.Background(), id)
				if err != nil || !fromCache {
					a.recordSeq(gen, seq, err)
				}
				mc := cacheModel[id]
				if mc.present && nowFn().Sub(mc.at) < 5*time.Minute {
					if err != nil || !fromCache || item.Title != mc.title {
						rt.Fatalf("step %d: fresh cache should satisfy before 502: item=%+v fromCache=%v err=%v", step, item, fromCache, err)
					}
				} else {
					if err == nil {
						rt.Fatalf("step %d: expected 502 error", step)
					}
					wantStale := mc.present
					if strings.Contains(err.Error(), "stale") != wantStale {
						rt.Fatalf("step %d: stale error mismatch: err=%v wantStale=%v", step, err, wantStale)
					}
					wantErr = true
				}
			case 4: // Out-of-order stale recordSeq (older seq must not clobber newer state)
				_, gen, seqOld := a.begin()
				seqNew := a.nextSeq(gen)
				failNew := rapid.Bool().Draw(rt, "failNew")
				if failNew {
					a.recordSeq(gen, seqNew, errors.New("newer outage"))
					wantErr = true
					advance(time.Second)
					a.recordSeq(gen, seqOld, nil)
					// seqOld is newer than any prior success, so last_sync advances
					// while lastErr stays pinned to seqNew's failure.
					wantLastOK = nowFn()
				} else {
					advance(time.Second)
					a.recordSeq(gen, seqNew, nil)
					wantErr = false
					wantLastOK = nowFn()
					a.recordSeq(gen, seqOld, errors.New("stale outage"))
				}
			case 5: // Re-init resets health state
				if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
					Config: json.RawMessage(`{"tags":["go"]}`),
				}}, nil); err != nil {
					rt.Fatalf("step %d: init: %v", step, err)
				}
				wantErr = false
				wantLastOK = time.Time{}
			}

			st := a.status()
			wantState := "ok"
			if wantErr {
				wantState = "error"
			}
			if st["state"] != wantState {
				rt.Fatalf("step %d: status state = %v, want %s (status=%+v)", step, st["state"], wantState, st)
			}
			if wantLastOK.IsZero() {
				if _, present := st["last_sync"]; present {
					rt.Fatalf("step %d: unexpected last_sync = %v", step, st["last_sync"])
				}
			} else {
				gotOK, ok := st["last_sync"].(time.Time)
				if !ok || !gotOK.Equal(wantLastOK) {
					rt.Fatalf("step %d: last_sync = %v, want %v", step, gotOK, wantLastOK)
				}
			}
		}
	})
}
