package taskworkspace

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

func TestTaskWorkspaceETag(t *testing.T) {
	h := &testHost{mux: http.NewServeMux()}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	board := &modapi.WorkspaceBoard{}
	h.todos.board = func(modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
		return board, nil
	}
	page := modapi.WorkspaceHistoryPage{
		Items:      []modapi.WorkspaceHistoryItem{{ID: "todo_delivery", UpdatedAt: time.Unix(123, 0).UTC()}},
		TotalCount: 1,
	}
	more := false
	h.todos.history = func(modapi.WorkspaceHistoryQuery) (modapi.WorkspaceHistoryPage, bool, error) {
		return page, more, nil
	}
	for _, tc := range []struct {
		path   string
		value  any
		change func()
	}{
		{"/board", board, func() { board.Counts.Done++ }},
		// Only the generated next_cursor changes, not the items or counts.
		{"/history", page, func() { more = true }},
	} {
		t.Run(tc.path[1:], func(t *testing.T) {
			get := func(tags ...string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodGet, modapi.TaskWorkspacePath+tc.path, nil)
				r.Header.Set("X-Persona-Role", "full")
				for _, tag := range tags {
					r.Header.Add("If-None-Match", tag)
				}
				w := httptest.NewRecorder()
				h.mux.ServeHTTP(w, r)
				return w
			}
			var want bytes.Buffer
			if err := json.NewEncoder(&want).Encode(tc.value); err != nil {
				t.Fatal(err)
			}
			first := get()
			tag := first.Header().Get("ETag")
			if first.Code != http.StatusOK || tag == "" || first.Header().Get("Content-Type") != "application/json" ||
				!bytes.Equal(first.Body.Bytes(), want.Bytes()) {
				t.Fatalf("initial response = %d %v %s, want JSON %s", first.Code, first.Header(), first.Body, &want)
			}
			for _, tags := range [][]string{{tag}, {"*"}, {`"old"`, `"a,b", ` + strings.TrimPrefix(tag, "W/")}} {
				hit := get(tags...)
				if hit.Code != http.StatusNotModified || hit.Header().Get("ETag") != tag || hit.Body.Len() != 0 {
					t.Fatalf("If-None-Match %v = %d %v %s", tags, hit.Code, hit.Header(), hit.Body)
				}
			}
			tc.change()
			changed := get(tag)
			if next := changed.Header().Get("ETag"); changed.Code != http.StatusOK || next == "" || next == tag ||
				!json.Valid(changed.Body.Bytes()) || bytes.Equal(changed.Body.Bytes(), first.Body.Bytes()) {
				t.Fatalf("changed response = %d %v %s, previous tag %s", changed.Code, changed.Header(), changed.Body, tag)
			}
		})
	}
}

func TestBoardEncodingCacheZeroReencodeOn304(t *testing.T) {
	boardV1 := &modapi.WorkspaceBoard{Counts: modapi.WorkspaceBoard{}.Counts}
	boardV1.Counts.NeedsYou = 2
	boardV1.Counts.OpenTotal = 5

	boardV2 := &modapi.WorkspaceBoard{}
	boardV2.Counts.NeedsYou = 3
	boardV2.Counts.OpenTotal = 6

	var current atomic.Pointer[modapi.WorkspaceBoard]
	current.Store(boardV1)

	todos := &testTodoPort{
		board: func(modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
			return current.Load(), nil
		},
	}
	cache := &boardEncodingCache{}
	handler := boardHandlerWithCache(todos, func(string, ...any) {}, cache)

	get := func(ifNoneMatch string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, modapi.TaskWorkspacePath+"/board", nil)
		if ifNoneMatch != "" {
			r.Header.Set("If-None-Match", ifNoneMatch)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	// 1. Cold miss encodes and caches (raw, etag).
	first := get("")
	tag1 := first.Header().Get("ETag")
	if first.Code != http.StatusOK || tag1 == "" || cache.misses != 1 || cache.hits != 0 {
		t.Fatalf("first = (%d, tag=%q, misses=%d, hits=%d)", first.Code, tag1, cache.misses, cache.hits)
	}

	// 2. Repeated polls with the same immutable pointer hit the cache and return 0-byte 304 without re-encoding.
	for i := 1; i <= 2; i++ {
		hit := get(tag1)
		if hit.Code != http.StatusNotModified || hit.Header().Get("ETag") != tag1 || hit.Body.Len() != 0 {
			t.Fatalf("304 poll %d = (%d, tag=%q, body=%d)", i, hit.Code, hit.Header().Get("ETag"), hit.Body.Len())
		}
	}
	if cache.misses != 1 || cache.hits != 2 {
		t.Fatalf("after 304 hits: misses=%d hits=%d, want 1/2", cache.misses, cache.hits)
	}

	// 3. Unconditional GET on same pointer still reuses cached bytes without re-encoding.
	second200 := get("")
	if second200.Code != http.StatusOK || !bytes.Equal(second200.Body.Bytes(), first.Body.Bytes()) || cache.misses != 1 || cache.hits != 3 {
		t.Fatalf("cached 200 = (%d, sameBody=%v, misses=%d, hits=%d)", second200.Code, bytes.Equal(second200.Body.Bytes(), first.Body.Bytes()), cache.misses, cache.hits)
	}

	// 4. New projection pointer immediately invalidates and returns 200 with a new ETag.
	current.Store(boardV2)
	updated := get(tag1)
	tag2 := updated.Header().Get("ETag")
	if updated.Code != http.StatusOK || tag2 == "" || tag2 == tag1 || cache.misses != 2 {
		t.Fatalf("after swap = (%d, tag2=%q, tag1=%q, misses=%d)", updated.Code, tag2, tag1, cache.misses)
	}

	// 5. Concurrent reads across pointer swaps stay race-free.
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for step := range 20 {
				if (id+step)%2 == 0 {
					current.Store(boardV1)
				} else {
					current.Store(boardV2)
				}
				w := get(tag2)
				if w.Code != http.StatusOK && w.Code != http.StatusNotModified {
					t.Errorf("unexpected status %d", w.Code)
				}
			}
		}(g)
	}
	wg.Wait()

	// 6. Cache size stays strictly bounded by boardEncodeCacheLimit.
	for i := range boardEncodeCacheLimit + 5 {
		b := &modapi.WorkspaceBoard{}
		b.Counts.Done = i + 10
		current.Store(b)
		if w := get(""); w.Code != http.StatusOK {
			t.Fatalf("eviction check %d: status=%d", i, w.Code)
		}
	}
	cache.mu.Lock()
	gotEntries := len(cache.entries)
	cache.mu.Unlock()
	if gotEntries != boardEncodeCacheLimit {
		t.Fatalf("cache entries = %d, want bounded %d", gotEntries, boardEncodeCacheLimit)
	}

	// 7. Replacing a slice with a different same-length backing array on the same pointer invalidates the slot.
	var reused, replacement modapi.WorkspaceBoard
	if err := json.Unmarshal([]byte(`{"status_groups":[{"key":"working"}]}`), &reused); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"status_groups":[{"key":"done"}]}`), &replacement); err != nil {
		t.Fatal(err)
	}
	current.Store(&reused)
	w1 := get("")
	reusedTag1 := w1.Header().Get("ETag")
	if w1.Code != http.StatusOK || reusedTag1 == "" {
		t.Fatalf("reused initial = (%d, tag=%q)", w1.Code, reusedTag1)
	}
	reused.StatusGroups = replacement.StatusGroups
	w2 := get(reusedTag1)
	reusedTag2 := w2.Header().Get("ETag")
	if w2.Code != http.StatusOK || reusedTag2 == "" || reusedTag2 == reusedTag1 {
		t.Fatalf("same-len slice swap = (%d, tag2=%q, tag1=%q)", w2.Code, reusedTag2, reusedTag1)
	}
}

type revisionedTodoPort struct {
	*testTodoPort
	revision func(modapi.WorkspaceBoardQuery) (string, error)
}

func (p *revisionedTodoPort) WorkspaceBoardRevision(_ context.Context, query modapi.WorkspaceBoardQuery) (string, error) {
	return p.revision(query)
}

func TestBoardEarlyRevision304ZeroBuild(t *testing.T) {
	boardV1 := &modapi.WorkspaceBoard{}
	boardV1.Counts.OpenTotal = 4
	boardV2 := &modapi.WorkspaceBoard{}
	boardV2.Counts.OpenTotal = 5

	var currentBoard atomic.Pointer[modapi.WorkspaceBoard]
	currentBoard.Store(boardV1)
	var currentRev atomic.Value
	currentRev.Store("rev-1")
	var builds atomic.Int32

	port := &revisionedTodoPort{
		testTodoPort: &testTodoPort{
			board: func(modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
				builds.Add(1)
				return currentBoard.Load(), nil
			},
		},
		revision: func(q modapi.WorkspaceBoardQuery) (string, error) {
			if q.StaleAfter != 0 {
				return "", nil
			}
			return currentRev.Load().(string), nil
		},
	}
	cache := &boardEncodingCache{}
	handler := boardHandlerWithCache(port, func(string, ...any) {}, cache)

	get := func(rawQuery, ifNoneMatch string) *httptest.ResponseRecorder {
		target := modapi.TaskWorkspacePath + "/board"
		if rawQuery != "" {
			target += "?" + rawQuery
		}
		r := httptest.NewRequest(http.MethodGet, target, nil)
		if ifNoneMatch != "" {
			r.Header.Set("If-None-Match", ifNoneMatch)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	// 1. Cold GET builds once and records the revision -> ETag mapping.
	first := get("", "")
	tag1 := first.Header().Get("ETag")
	if first.Code != http.StatusOK || tag1 == "" || builds.Load() != 1 {
		t.Fatalf("first = (%d, tag=%q, builds=%d)", first.Code, tag1, builds.Load())
	}

	// 2. Conditional GET with matching ETag returns 304 without calling WorkspaceBoard at all.
	for i := range 3 {
		hit := get("", tag1)
		if hit.Code != http.StatusNotModified || hit.Header().Get("ETag") != tag1 || hit.Body.Len() != 0 {
			t.Fatalf("early 304 %d = (%d, tag=%q, body=%d)", i, hit.Code, hit.Header().Get("ETag"), hit.Body.Len())
		}
	}
	if builds.Load() != 1 || cache.revHits != 3 || cache.hits != 0 || cache.misses != 1 {
		t.Fatalf("after early 304s: builds=%d revHits=%d encodeHits=%d encodeMisses=%d", builds.Load(), cache.revHits, cache.hits, cache.misses)
	}

	// 3. Different query does not falsely match the unfiltered entry.
	filtered := get("direction=dir_1", tag1)
	if filtered.Code != http.StatusOK && filtered.Code != http.StatusNotModified {
		t.Fatalf("filtered status = %d", filtered.Code)
	}
	if builds.Load() != 2 {
		t.Fatalf("filtered query builds = %d, want 2", builds.Load())
	}

	// 4. Revision change invalidates early 304 and rebuilds with a new ETag.
	currentBoard.Store(boardV2)
	currentRev.Store("rev-2")
	updated := get("", tag1)
	tag2 := updated.Header().Get("ETag")
	if updated.Code != http.StatusOK || tag2 == "" || tag2 == tag1 || builds.Load() != 3 {
		t.Fatalf("after rev bump = (%d, tag2=%q, builds=%d)", updated.Code, tag2, builds.Load())
	}

	// 5. Next poll at rev-2 with tag2 hits early 304 again with zero rebuild.
	hit2 := get("", tag2)
	if hit2.Code != http.StatusNotModified || hit2.Header().Get("ETag") != tag2 || builds.Load() != 3 {
		t.Fatalf("rev-2 early 304 = (%d, tag=%q, builds=%d)", hit2.Code, hit2.Header().Get("ETag"), builds.Load())
	}

	// 6. Empty revision (e.g. stale=true) falls through to WorkspaceBoard.
	staleResp := get("stale=true", tag2)
	if staleResp.Code != http.StatusNotModified && staleResp.Code != http.StatusOK {
		t.Fatalf("stale query = %d", staleResp.Code)
	}
	if builds.Load() != 4 {
		t.Fatalf("stale query builds = %d, want 4", builds.Load())
	}

	// 7. Concurrent early 304 polls and revision bumps stay race-free.
	var wg sync.WaitGroup
	for g := range 12 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for step := range 25 {
				if (id+step)%2 == 0 {
					currentBoard.Store(boardV1)
					currentRev.Store("rev-1")
				} else {
					currentBoard.Store(boardV2)
					currentRev.Store("rev-2")
				}
				w := get("", tag2)
				if w.Code != http.StatusOK && w.Code != http.StatusNotModified {
					t.Errorf("unexpected status %d", w.Code)
				}
			}
		}(g)
	}
	wg.Wait()
}
