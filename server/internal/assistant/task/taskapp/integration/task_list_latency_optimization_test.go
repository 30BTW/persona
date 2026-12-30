package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// TestTaskListInMemoryStatusUpdatePagination304AndPermissions runs without Postgres so every targeted
// -race run verifies immediate status visibility on page 1, pinned continuation pagination, 304 revision
// stability, permission isolation, and concurrent read/write safety end-to-end over Service.ServeHTTP.
func TestTaskListInMemoryStatusUpdatePagination304AndPermissions(t *testing.T) {
	svc := newService(assistant.Options{Hub: cardsNode{}, Logf: func(string, ...any) {}})
	do := func(method, target, body, role, inm string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if role != "" {
			req.Header.Set(w.RoleHeader, role)
		}
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		res := httptest.NewRecorder()
		svc.ServeHTTP(res, req)
		return res
	}

	var ids []string
	for i := range 4 {
		res := do(http.MethodPost, "/api/v1/tasks", fmt.Sprintf(`{"title":"Synthetic task %d"}`, i), "full", "")
		if res.Code != http.StatusOK && res.Code != http.StatusCreated {
			t.Fatalf("create task %d: %d %s", i, res.Code, res.Body)
		}
		var created w.TaskWriteReply
		if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil || created.Task.ID == "" {
			t.Fatalf("decode created task %d: %v %s", i, err, res.Body)
		}
		ids = append(ids, created.Task.ID.String())
	}

	// Page 1 returns a stable non-empty revision, ETag, and opaque cursor snapshot token.
	p1Res := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2", "", "full", "")
	if p1Res.Code != http.StatusOK {
		t.Fatalf("page 1: %d %s", p1Res.Code, p1Res.Body)
	}
	rev1 := p1Res.Header().Get(w.TaskRevisionHeader)
	etag1 := p1Res.Header().Get("ETag")
	if rev1 == "" || etag1 == "" {
		t.Fatalf("page 1 missing validator headers: rev=%q etag=%q", rev1, etag1)
	}
	var p1 w.TaskList
	if err := json.Unmarshal(p1Res.Body.Bytes(), &p1); err != nil {
		t.Fatal(err)
	}
	if len(p1.Tasks) != 2 || p1.NextCursor == "" || w.CursorSnapshotToken(p1.NextCursor) == "" {
		t.Fatalf("page 1 unexpected pagination: len=%d cursor=%q", len(p1.Tasks), p1.NextCursor)
	}

	// Unchanged content returns 304 Not Modified with the exact same stable non-empty revision.
	res304 := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2", "", "full", etag1)
	if res304.Code != http.StatusNotModified || res304.Header().Get(w.TaskRevisionHeader) != rev1 {
		t.Fatalf("304 check: code=%d rev=%q want %q", res304.Code, res304.Header().Get(w.TaskRevisionHeader), rev1)
	}

	// Mutate a task status (close the first task).
	targetID := p1.Tasks[0].ID.String()
	patchRes := do(http.MethodPatch, "/api/v1/todos/"+targetID, `{"done":true}`, "full", "")
	if patchRes.Code != http.StatusOK {
		t.Fatalf("close task %s: %d %s", targetID, patchRes.Code, patchRes.Body)
	}

	// Continuation page 2 with page 1's cursor hits the pinned 30s snapshot (still shows page 1's snapshot counts/rev).
	p2Res := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2&cursor="+url.QueryEscape(p1.NextCursor.String()), "", "full", "")
	if p2Res.Code != http.StatusOK {
		t.Fatalf("page 2: %d %s", p2Res.Code, p2Res.Body)
	}
	var p2 w.TaskList
	if err := json.Unmarshal(p2Res.Body.Bytes(), &p2); err != nil {
		t.Fatal(err)
	}
	if len(p2.Tasks) != 2 || p2.Counts != p1.Counts || p2Res.Header().Get(w.TaskRevisionHeader) != rev1 {
		t.Fatalf("page 2 did not serve pinned snapshot: len=%d counts=%+v want %+v rev=%q want %q",
			len(p2.Tasks), p2.Counts, p1.Counts, p2Res.Header().Get(w.TaskRevisionHeader), rev1)
	}

	// Reopening page 1 (no cursor) IMMEDIATELY shows the newly closed task state.
	freshRes := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=10", "", "full", "")
	if freshRes.Code != http.StatusOK {
		t.Fatalf("fresh page 1: %d %s", freshRes.Code, freshRes.Body)
	}
	var fresh w.TaskList
	if err := json.Unmarshal(freshRes.Body.Bytes(), &fresh); err != nil {
		t.Fatal(err)
	}
	if fresh.Counts.Closed != 1 || fresh.Counts.Open != 3 {
		t.Fatalf("reopened list did not reflect status change immediately: counts=%+v", fresh.Counts)
	}
	closedIdx := slices.IndexFunc(fresh.Tasks, func(row w.TaskSummary) bool { return row.ID.String() == targetID })
	if closedIdx < 0 || fresh.Tasks[closedIdx].Phase != w.CoreTaskPhaseDone {
		t.Fatalf("reopened list missing closed phase for %s: %+v", targetID, fresh.Tasks)
	}
	if freshRev := freshRes.Header().Get(w.TaskRevisionHeader); freshRev == "" || freshRev == rev1 {
		t.Fatalf("reopened list revision = %q, want non-empty and distinct from %q", freshRev, rev1)
	}

	// Permission isolation: non-full roles never pin snapshot tokens into their cursors or reuse owner snapshots.
	for _, role := range []string{"readonly", "answer"} {
		ro1 := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2", "", role, "")
		if ro1.Code != http.StatusOK {
			t.Fatalf("%s page 1: %d %s", role, ro1.Code, ro1.Body)
		}
		var roList w.TaskList
		if err := json.Unmarshal(ro1.Body.Bytes(), &roList); err != nil {
			t.Fatal(err)
		}
		if tok := w.CursorSnapshotToken(roList.NextCursor); tok != "" {
			t.Fatalf("%s unexpectedly received pinned snapshot token %q", role, tok)
		}
		// Even when passing the owner's pinned cursor token, non-full roles read live state (1 closed, 3 open), not the stale owner snapshot.
		ro2 := do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2&cursor="+url.QueryEscape(p1.NextCursor.String()), "", role, "")
		if ro2.Code != http.StatusOK {
			t.Fatalf("%s page 2 with owner cursor: %d %s", role, ro2.Code, ro2.Body)
		}
		var roList2 w.TaskList
		if err := json.Unmarshal(ro2.Body.Bytes(), &roList2); err != nil {
			t.Fatal(err)
		}
		if roList2.Counts.Closed != 1 {
			t.Fatalf("%s reused owner pinned snapshot counts=%+v, want live closed=1", role, roList2.Counts)
		}
	}

	// Concurrent -race stress across page-1 reads, continuation cursor reads, and task updates.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Go(func() {
			for i := range 15 {
				_ = do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2", "", "full", "")
				_ = do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2&cursor="+url.QueryEscape(p1.NextCursor.String()), "", "full", "")
				if g == 0 {
					_ = do(http.MethodPatch, "/api/v1/todos/"+ids[1], fmt.Sprintf(`{"title":"Concurrent edit %d"}`, i), "full", "")
				}
			}
		})
	}
	wg.Wait()
}

// TestTaskListCursorSnapshotZeroVersionReadsOnContinuation verifies against Postgres that continuation
// pages served from a 30s cursor snapshot perform zero TodoListSourceVersion reads while fresh page-1
// reads immediately pick up committed writes.
func TestTaskListCursorSnapshotZeroVersionReadsOnContinuation(t *testing.T) {
	r := newListReader(t, 2, 3)
	res1 := r.do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2", "", "full")
	if res1.Code != http.StatusOK {
		t.Fatalf("page 1: %d %s", res1.Code, res1.Body)
	}
	var p1 w.TaskList
	if err := json.Unmarshal(res1.Body.Bytes(), &p1); err != nil || p1.NextCursor == "" {
		t.Fatalf("page 1 decode: %v cursor=%q", err, p1.NextCursor)
	}
	r.retitle(t, "Updated between pages")
	r.store.versions.Store(0)
	res2 := r.do(http.MethodGet, "/api/v1/tasks?include=owner_rows&limit=2&cursor="+url.QueryEscape(p1.NextCursor.String()), "", "full")
	if res2.Code != http.StatusOK {
		t.Fatalf("page 2: %d %s", res2.Code, res2.Body)
	}
	if reads := r.store.versions.Load(); reads != 0 {
		t.Fatalf("continuation page hit TodoListSourceVersion %d times, want 0", reads)
	}
}
