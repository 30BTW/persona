package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func waitKBDiskRefresh(t *testing.T, s *Component) {
	t.Helper()
	ch := s.kbDisk.waitRefresh()
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for background kb disk refresh")
	}
}

// GET /api/v1/kb/stats counts what each kind's list shows, returns the latest disk snapshot in O(1), refreshes disk
// usage asynchronously at most every kbStatsDiskEvery (the search index apart), and reports the search index state.
func TestKBStats(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	for _, p := range []*kb.Project{{Slug: "app", Name: "App"}, {Slug: "site", Name: "Site"}, {Slug: "old", Name: "Old", Status: "merged"}} {
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Store.PutChat(&kb.Chat{ID: "lark-a", Source: "lark", SourceID: "a", Kind: "group", Name: "Team"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*kb.Person{{ID: "lark-u1", Name: "Alex"}, {ID: "lark-u2", Name: "Sam", Status: "ignored"}} {
		if err := e.Store.PutPerson(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, it := range []*kb.Item{{Kind: kb.KindDoc, ID: "d1", Title: "Plan"}, {Kind: kb.KindDoc, ID: "d2"}, {Kind: kb.KindMeeting, ID: "m1", Title: "Weekly"}} {
		if err := e.Store.PutItem(it); err != nil {
			t.Fatal(err)
		}
	}
	get := func() (int, assistantwire.KBStats, map[string]json.RawMessage) {
		t.Helper()
		rec := httptest.NewRecorder()
		serveHTTP(s, rec, httptest.NewRequest(http.MethodGet, "/api/v1/kb/stats", nil))
		var out assistantwire.KBStats
		var raw map[string]json.RawMessage
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		_ = json.Unmarshal(rec.Body.Bytes(), &raw)
		return rec.Code, out, raw
	}

	// Cold start returns O(1) without blocking, omits unmeasured disk from JSON, and kicks off the background refresh.
	start := time.Now()
	code, cold, raw := get()
	want := assistantwire.KBEntryCounts{Projects: 2, Chats: 1, People: 1, Docs: 1, Meetings: 1, Total: 6}
	if code != http.StatusOK || cold.Entries != want {
		t.Fatalf("cold %d entries %+v, want %+v", code, cold.Entries, want)
	}
	if _, hasDisk := raw["disk"]; hasDisk {
		t.Fatalf("cold start must omit unmeasured disk field, got %s", raw["disk"])
	}
	if cold.Search.Ready || !cold.Search.UpdatedAt.IsZero() || strings.Contains(string(raw["search_index"]), "updated_at") {
		t.Fatalf("cold index %+v (%s)", cold.Search, raw["search_index"])
	}
	waitKBDiskRefresh(t, s)

	code, out, raw := get()
	if code != http.StatusOK || out.Entries != want {
		t.Fatalf("%d entries %+v, want %+v", code, out.Entries, want)
	}
	if out.Disk.Bytes <= 0 || out.Disk.IndexBytes != 0 || out.Disk.MeasuredAt.Before(start.Add(-time.Second)) || out.Search.Ready ||
		!out.Search.UpdatedAt.IsZero() || strings.Contains(string(raw["search_index"]), "updated_at") {
		t.Fatalf("disk %+v index %+v (%s)", out.Disk, out.Search, raw["search_index"])
	}

	// Measured again only after kbStatsDiskEvery: a file written meanwhile shows after the next background refresh.
	if err := os.WriteFile(filepath.Join(e.Store.Dir, "docs", "extra.bin"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, again, _ := get(); again.Disk != out.Disk {
		t.Fatalf("measured again at once: %+v, then %+v", out.Disk, again.Disk)
	}
	later := out.Disk.MeasuredAt.Add(kbStatsDiskEvery)
	completedAt := later.Add(2 * time.Minute)
	s.kbDisk.nowFn = func() time.Time { return completedAt }
	st, err := s.kbStats(context.Background(), e, later)
	if err != nil || st.Disk != out.Disk {
		t.Fatalf("stale trigger must return previous snapshot in O(1): %+v (%v), want %+v", st.Disk, err, out.Disk)
	}
	waitKBDiskRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, completedAt.Add(time.Second))
	if err != nil || st.Disk.Bytes < out.Disk.Bytes+4096 || !st.Disk.MeasuredAt.Equal(completedAt.UTC()) {
		t.Fatalf("after %s: %+v (%v), want measured_at=%v before=%+v", kbStatsDiskEvery, st.Disk, err, completedAt.UTC(), out.Disk)
	}

	// Once the index is built: ready, its time, and its size apart from the files'.
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	afterIndex := completedAt.Add(kbStatsDiskEvery)
	s.kbDisk.nowFn = func() time.Time { return afterIndex }
	if _, err := s.kbStats(context.Background(), e, afterIndex); err != nil {
		t.Fatal(err)
	}
	waitKBDiskRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, afterIndex.Add(time.Second))
	if err != nil || !st.Search.Ready || st.Search.UpdatedAt.IsZero() || st.Disk.IndexBytes <= 0 || st.Disk.Bytes != out.Disk.Bytes+4096 {
		t.Fatalf("indexed: %+v (%v)", st, err)
	}
}

// GET /api/v1/kb/stats must never block behind a slow directory walk (preventing HTTP 502 timeouts).
func TestKBStatsNeverBlocksBehindSlowDiskWalk(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	if err := e.Store.PutProject(&kb.Project{Slug: "alpha", Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}

	walkStarted := make(chan struct{})
	releaseWalk := make(chan struct{})
	var walkCalls atomic.Int32
	s.kbDisk.measureFn = func(ctx context.Context, _ *kb.Store, _ func(context.Context) error) (int64, int64, error) {
		if walkCalls.Add(1) == 1 {
			close(walkStarted)
		}
		select {
		case <-releaseWalk:
			return 8192, 1024, nil
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		}
	}

	// Trigger cold-start request: must return immediately while the walk is still blocked.
	rec := httptest.NewRecorder()
	serveHTTP(s, rec, httptest.NewRequest(http.MethodGet, "/api/v1/kb/stats", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("cold status = %d, want 200", rec.Code)
	}
	select {
	case <-walkStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("background disk walk did not start")
	}

	// Additional requests while the walk is still blocked must also return O(1) and not spawn duplicate walks.
	for range 3 {
		rec2 := httptest.NewRecorder()
		serveHTTP(s, rec2, httptest.NewRequest(http.MethodGet, "/api/v1/kb/stats", nil))
		if rec2.Code != http.StatusOK {
			t.Fatalf("in-flight status = %d, want 200", rec2.Code)
		}
	}
	if got := walkCalls.Load(); got != 1 {
		t.Fatalf("concurrent walks = %d, want 1", got)
	}

	close(releaseWalk)
	waitKBDiskRefresh(t, s)

	rec3 := httptest.NewRecorder()
	serveHTTP(s, rec3, httptest.NewRequest(http.MethodGet, "/api/v1/kb/stats", nil))
	var out assistantwire.KBStats
	if err := json.Unmarshal(rec3.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Disk.Bytes != 8192 || out.Disk.IndexBytes != 1024 || out.Disk.MeasuredAt.IsZero() {
		t.Fatalf("completed snapshot = %+v, want 8192/1024", out.Disk)
	}
}

// Background disk refresh respects the #39089 backpressure gate and preserves the last valid snapshot on error.
func TestKBStatsBackgroundRefreshBackpressureAndFailureFallback(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	var pressured atomic.Bool
	pressured.Store(true)
	s.kbPressure.sample = func() kbResourceSample {
		if pressured.Load() {
			return kbResourceSample{fgWaiting: 1}
		}
		return kbResourceSample{}
	}
	walkStarted := make(chan struct{}, 1)
	var failNext atomic.Bool
	s.kbDisk.measureFn = func(ctx context.Context, _ *kb.Store, _ func(context.Context) error) (int64, int64, error) {
		select {
		case walkStarted <- struct{}{}:
		default:
		}
		if failNext.Load() {
			return 0, 0, errors.New("synthetic disk error")
		}
		return 4096, 512, nil
	}

	// One injected clock drives both the request times and the walk's completion and failure stamps (lastFailed), so
	// the retry cooldown is judged on the same timeline the test advances.
	var clock atomic.Int64
	at := func(when time.Time) time.Time { clock.Store(when.UnixNano()); return when }
	s.kbDisk.nowFn = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	now := at(time.Now().UTC())
	if _, err := s.kbStats(context.Background(), e, now); err != nil {
		t.Fatal(err)
	}
	// While pressured, the walk stays deferred at waitForKBBackground.
	select {
	case <-walkStarted:
		t.Fatal("disk walk started while host was under backpressure")
	case <-time.After(60 * time.Millisecond):
	}

	// Clear pressure and expire hold so the background walk runs.
	pressured.Store(false)
	s.kbPressure.mu.Lock()
	s.kbPressure.highUntil = time.Time{}
	s.kbPressure.lastForeground = time.Time{}
	s.kbPressure.restricted = false
	s.kbPressure.sampledAt = time.Time{}
	s.kbPressure.mu.Unlock()

	waitKBDiskRefresh(t, s)
	st, err := s.kbStats(context.Background(), e, at(now.Add(time.Second)))
	if err != nil || st.Disk.Bytes != 4096 || st.Disk.IndexBytes != 512 {
		t.Fatalf("after pressure cleared: %+v (%v)", st.Disk, err)
	}

	// A later failed refresh preserves the previous valid snapshot and applies retry cooldown.
	failNext.Store(true)
	staleTime := at(now.Add(kbStatsDiskEvery + time.Second))
	if _, err := s.kbStats(context.Background(), e, staleTime); err != nil {
		t.Fatal(err)
	}
	waitKBDiskRefresh(t, s)
	afterFail, err := s.kbStats(context.Background(), e, at(staleTime.Add(time.Second)))
	if err != nil || afterFail.Disk.Bytes != 4096 || afterFail.Disk.IndexBytes != 512 {
		t.Fatalf("failed refresh lost previous snapshot: %+v (%v)", afterFail.Disk, err)
	}
	if s.kbDisk.waitRefresh() != nil {
		t.Fatal("retry cooldown did not suppress immediate re-walk after error")
	}
}

// Sustained foreground pressure cannot starve the background disk walk indefinitely once maxYield elapses.
func TestKBStatsBackgroundRefreshYieldBudgetPreventsStarvation(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	s.kbPressure.sample = func() kbResourceSample {
		return kbResourceSample{fgWaiting: 1}
	}
	s.kbDisk.maxYield = 40 * time.Millisecond
	s.kbDisk.measureFn = func(ctx context.Context, _ *kb.Store, yield func(context.Context) error) (int64, int64, error) {
		if err := yield(ctx); err != nil {
			return 0, 0, err
		}
		return 2048, 256, nil
	}

	if _, err := s.kbStats(context.Background(), e, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	waitKBDiskRefresh(t, s)

	st, err := s.kbStats(context.Background(), e, time.Now().UTC())
	if err != nil || st.Disk.Bytes != 2048 || st.Disk.IndexBytes != 256 || st.Disk.MeasuredAt.IsZero() {
		t.Fatalf("starvation test snapshot = %+v (%v), want 2048/256", st.Disk, err)
	}
}

// With the knowledge base off the route answers as the other knowledge-base routes do.
func TestKBStatsOff(t *testing.T) {
	off := newComponent(t, newFakeHub(), nil, Options{})
	rec := httptest.NewRecorder()
	serveHTTP(off, rec, httptest.NewRequest(http.MethodGet, "/api/v1/kb/stats", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), assistantwire.CodeKBDisabled) {
		t.Fatalf("off: %d %s", rec.Code, rec.Body)
	}
}
