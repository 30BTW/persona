package routes

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestPageValidatorCacheEarly304AndIsolation(t *testing.T) {
	var cache PageValidatorCache
	qAll := TaskListQueryKey(url.Values{"filter": {"active"}}, i18n.En, true)
	qSearch := TaskListQueryKey(url.Values{"filter": {"active"}, "q": {"deploy"}}, i18n.En, true)
	qZh := TaskListQueryKey(url.Values{"filter": {"active"}}, i18n.ZhHans, true)
	qGuest := TaskListQueryKey(url.Values{"filter": {"active"}}, i18n.En, false)

	// Cold miss.
	if _, _, ok := cache.Match(qAll, "rev-1", []string{`W/"tasks-v1-abc"`}); ok {
		t.Fatal("cold cache unexpectedly hit")
	}

	// Record and match with weak ETag, strong variant, and wildcard.
	cache.Record(qAll, "rev-1", `W/"tasks-v1-abc"`, `W/"tr-1"`)
	for _, inm := range [][]string{{`W/"tasks-v1-abc"`}, {`"tasks-v1-abc"`}, {"*"}} {
		tag, rev, ok := cache.Match(qAll, "rev-1", inm)
		if !ok || tag != `W/"tasks-v1-abc"` || rev != `W/"tr-1"` {
			t.Fatalf("Match(%v) = (%q, %q, %v)", inm, tag, rev, ok)
		}
	}

	// Mismatched ETag, changed revision, or different query/language/role must miss.
	if _, _, ok := cache.Match(qAll, "rev-1", []string{`W/"tasks-v1-other"`}); ok {
		t.Fatal("mismatched ETag unexpectedly hit")
	}
	if _, _, ok := cache.Match(qAll, "rev-2", []string{`W/"tasks-v1-abc"`}); ok {
		t.Fatal("stale revision unexpectedly hit")
	}
	for name, otherKey := range map[string]string{"search": qSearch, "lang": qZh, "role": qGuest} {
		if _, _, ok := cache.Match(otherKey, "rev-1", []string{`W/"tasks-v1-abc"`}); ok {
			t.Fatalf("%s key unexpectedly matched qAll entry", name)
		}
	}

	// Recording a newer revision for the same query replaces the previous revision.
	cache.Record(qAll, "rev-2", `W/"tasks-v1-def"`, `W/"tr-2"`)
	if _, _, ok := cache.Match(qAll, "rev-1", []string{`W/"tasks-v1-abc"`}); ok {
		t.Fatal("superseded revision still matched")
	}
	if tag, rev, ok := cache.Match(qAll, "rev-2", []string{`W/"tasks-v1-def"`}); !ok || tag != `W/"tasks-v1-def"` || rev != `W/"tr-2"` {
		t.Fatalf("updated revision match = (%q, %q, %v)", tag, rev, ok)
	}

	// ServeNotModified matches ServeListPageTagged headers.
	page, err := assistantwire.ReadTaskPage(url.Values{"include": {"owner_rows"}})
	if err != nil {
		t.Fatal(err)
	}
	snap := NewListSnapshot(1, `W/"tr-2"`)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?include=owner_rows", nil)
	full := httptest.NewRecorder()
	emittedTag := ServeListPageTagged(full, req, page, snap, "", nil)
	if emittedTag == "" || full.Code != http.StatusOK {
		t.Fatalf("full page = %d tag=%q", full.Code, emittedTag)
	}

	early := httptest.NewRecorder()
	ServeNotModified(early, page, emittedTag, snap.Revision())
	if early.Code != http.StatusNotModified || early.Body.Len() != 0 {
		t.Fatalf("early 304 = %d body=%d", early.Code, early.Body.Len())
	}
	for _, header := range []string{
		"Cache-Control", "Content-Type", "ETag",
		assistantwire.TaskRevisionHeader, assistantwire.TaskOwnerRowsHeader, assistantwire.TaskCloseGuardHeader,
	} {
		if got, want := early.Header().Get(header), full.Header().Get(header); got != want {
			t.Errorf("header %s = %q, want %q", header, got, want)
		}
	}
}

func TestPageValidatorCacheBoundedAndConcurrent(t *testing.T) {
	var cache PageValidatorCache
	for i := range pageValidatorCacheLimit + 10 {
		q := "q=" + strconv.Itoa(i)
		cache.Record(q, "r1", `W/"t-`+strconv.Itoa(i)+`"`, "tr1")
	}
	cache.mu.Lock()
	gotLen := len(cache.entries)
	cache.mu.Unlock()
	if gotLen != pageValidatorCacheLimit {
		t.Fatalf("cache len = %d, want %d", gotLen, pageValidatorCacheLimit)
	}

	var wg sync.WaitGroup
	for g := range 12 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			q := "concurrent=" + strconv.Itoa(id%4)
			for step := range 50 {
				rev := "rev-" + strconv.Itoa(step%3)
				tag := `W/"tag-` + strconv.Itoa(step%3) + `"`
				cache.Record(q, rev, tag, rev)
				_, _, _ = cache.Match(q, rev, []string{tag})
			}
		}(g)
	}
	wg.Wait()
}

func TestServeListPageValidatorEarly304SkipsHydration(t *testing.T) {
	var cache PageValidatorCache
	page, err := assistantwire.ReadTaskPage(url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	storeVer := "1"
	taskRev := `W/"tr-1"`
	rowsRev := uint64(10)
	title := "Initial task"
	var builds int

	serveReq := func(ifNoneMatch string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
		if ifNoneMatch != "" {
			r.Header.Set("If-None-Match", ifNoneMatch)
		}
		w := httptest.NewRecorder()
		revFn := func() (string, string, string) {
			return TaskValidatorKey(taskRev, rowsRev, 1, 2, 3, storeVer), taskRev, storeVer
		}
		qKey, beforeStoreVer, early := cache.TryEarlyNotModified(w, r, page, true, i18n.En, true, revFn)
		if early {
			return w
		}
		builds++
		snap := BuildSnapshot([]string{title}, taskRev, true, true, false,
			func(string) bool { return true },
			func(s string) (assistantwire.TaskSummary, string, string) {
				return assistantwire.TaskSummary{ID: "todo_1", Title: assistantwire.TaskTitle(s), Phase: assistantwire.CoreTaskPhaseWorking}, s, ""
			},
			func(c *assistantwire.TaskListCounts, _ assistantwire.CoreTaskPhase) { c.Open++ },
			func(string) (any, any) { return nil, nil },
		)
		cache.ServeListPageAndRecord(w, r, page, snap, "", nil, true, qKey, beforeStoreVer, revFn)
		return w
	}

	first := serveReq("")
	tag1 := first.Header().Get("ETag")
	if first.Code != http.StatusOK || tag1 == "" || builds != 1 {
		t.Fatalf("cold = (%d, tag=%q, builds=%d)", first.Code, tag1, builds)
	}

	// Matching conditional GET hits early 304 without calling build again.
	for i := range 3 {
		hit := serveReq(tag1)
		if hit.Code != http.StatusNotModified || hit.Header().Get("ETag") != tag1 ||
			hit.Header().Get(assistantwire.TaskRevisionHeader) != taskRev || hit.Body.Len() != 0 {
			t.Fatalf("early 304 %d = (%d, tag=%q, rev=%q)", i, hit.Code, hit.Header().Get("ETag"), hit.Header().Get(assistantwire.TaskRevisionHeader))
		}
	}
	if builds != 1 {
		t.Fatalf("builds after early 304s = %d, want 1", builds)
	}

	// Store version bump bypasses early 304 and triggers a rebuild.
	storeVer = "2"
	afterStore := serveReq(tag1)
	if afterStore.Code != http.StatusNotModified && afterStore.Code != http.StatusOK {
		t.Fatalf("after store bump = %d", afterStore.Code)
	}
	if builds != 2 {
		t.Fatalf("builds after store version bump = %d, want 2", builds)
	}

	// Task content + revision change invalidates and serves a fresh 200 ETag.
	taskRev = `W/"tr-2"`
	rowsRev = 11
	title = "Updated task"
	afterWrite := serveReq(tag1)
	tag2 := afterWrite.Header().Get("ETag")
	if afterWrite.Code != http.StatusOK || tag2 == "" || tag2 == tag1 || builds != 3 {
		t.Fatalf("after task rev bump = (%d, tag2=%q, tag1=%q, builds=%d)", afterWrite.Code, tag2, tag1, builds)
	}
}
