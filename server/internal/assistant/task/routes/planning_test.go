package routes_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func servePage(t *testing.T, snap routes.ListSnapshot, q url.Values) *httptest.ResponseRecorder {
	t.Helper()
	page, err := w.ReadTaskPage(q)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?"+q.Encode(), nil)
	var cache routes.PageValidatorCache
	cache.ServeListPageAndRecord(rec, req, page, snap, "", nil, !page.HasCursor(), q.Encode(), "1",
		func() (string, string, string) { return "key", snap.Revision(), "1" })
	if rec.Code == http.StatusRequestEntityTooLarge {
		if _, _, recorded := cache.Match(q.Encode(), "key", []string{"*"}); recorded || rec.Header().Get("ETag") != "" {
			t.Fatal("oversize planning row emitted or recorded a validator")
		}
	}
	return rec
}

func TestOrdinaryListBytes(t *testing.T) {
	snap := routes.NewListSnapshot(2, "")
	for _, id := range []w.TaskID{"a", "b"} {
		snap.Add(w.TaskSummary{ID: id, Manager: "assistant", Title: "Review", Phase: w.CoreTaskPhaseDone, UpdatedAt: time.Unix(1, 0).UTC()}, "Review", "stored notes", taskview.Count)
	}
	for _, include := range []string{"", "owner_rows"} {
		key := `{"updated_at":"1970-01-01T00:00:01Z","manager":"assistant","id":"a"`
		if include != "" {
			key += `,"owner":"owner_rows"`
		}
		cursor := base64.RawURLEncoding.EncodeToString([]byte(key + "}"))
		want := `{"tasks":[{"id":"a","manager":"assistant","title":"Review","phase":"done","updated_at":"1970-01-01T00:00:01Z"}],"counts":{"open":0,"closed":2,"needs_you":0},"next_cursor":"` + cursor + `"}`
		q := url.Values{"limit": {"1"}}
		if include != "" {
			q.Set("include", include)
		}
		res := servePage(t, snap, q)
		if res.Code != 200 || res.Body.String() != want || res.Header().Get("ETag") != w.TaskListETag([]byte(want)) {
			t.Errorf("include=%q: %d bytes %s, want %d bytes %s", include, res.Body.Len(), res.Body, len(want), want)
		}
	}
}

func TestPlanningPageBounds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		notes string
		first int
	}{
		{"row limit", 201, "", 200},
		{"encoded bytes", 3, strings.Repeat("<", 200000), 2},
		{"single row too large", 1, strings.Repeat("<", 1<<19), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := routes.NewListSnapshot(tc.count, "revision")
			for i := range tc.count {
				snap.Add(w.TaskSummary{ID: w.TaskID(fmt.Sprint(i)), Manager: "assistant", Title: "Task", Phase: w.CoreTaskPhaseDone,
					UpdatedAt: time.Unix(int64(tc.count-i), 0).UTC(), Planning: taskview.Planning(tc.notes, nil, nil, false)}, "Task", tc.notes, taskview.Count)
			}
			q := url.Values{"include": {"planning"}, "limit": {"200"}}
			seen := 0
			for {
				rec := servePage(t, snap, q)
				if tc.first == 0 {
					if rec.Code != 413 || !strings.Contains(rec.Body.String(), `"code":"too_large"`) {
						t.Fatalf("oversize: %d %.180s", rec.Code, rec.Body)
					}
					return
				}
				var page w.TaskList
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || page.Counts.Closed != tc.count ||
					len(page.Tasks) == 0 || seen == 0 && len(page.Tasks) != tc.first {
					t.Fatalf("response: %d %.250s (%v)", rec.Code, rec.Body, err)
				}
				for _, row := range page.Tasks {
					if row.ID.String() != fmt.Sprint(seen) || row.Planning == nil || row.Planning.Notes != tc.notes {
						t.Fatalf("row %d: id %q or truncated planning", seen, row.ID)
					}
					seen++
				}
				if page.NextCursor == "" {
					break
				}
				q.Set("cursor", page.NextCursor.String())
			}
			if seen != tc.count {
				t.Fatalf("read %d of %d", seen, tc.count)
			}
		})
	}
}
