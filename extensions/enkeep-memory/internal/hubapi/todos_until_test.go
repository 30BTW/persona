package hubapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona/sdk/go/ext"
)

func TestTodosPreFiltersByUpperBoundAndReusesCachedDetails(t *testing.T) {
	dayStart := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)

	var (
		mu          sync.Mutex
		deletedID   string
		listCalls   atomic.Int32
		detailCalls atomic.Int32
		hydrated    = map[string]bool{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == tasksPath:
			listCalls.Add(1)
			w.Header().Set(ext.TaskOwnerRowsHeader, "1")
			mu.Lock()
			del := deletedID
			mu.Unlock()
			rows := []map[string]any{
				{"id": "t-in-day", "title": "In day task", "created_at": dayStart.Add(2 * time.Hour), "updated_at": dayStart.Add(3 * time.Hour)},
				{"id": "t-next-day", "title": "Future task", "created_at": dayEnd.Add(time.Hour), "updated_at": dayEnd.Add(2 * time.Hour)},
				{"id": "t-missing-created", "title": "No created timestamp", "updated_at": dayStart.Add(4 * time.Hour)},
				{"id": "t-old-updated-nextday", "title": "Old task active on day and updated next day", "created_at": dayStart.Add(-48 * time.Hour), "updated_at": dayEnd.Add(5 * time.Hour)},
			}
			var out []map[string]any
			for _, row := range rows {
				if row["id"] == del {
					continue
				}
				out = append(out, row)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tasks": out})
		case r.URL.Path == personalItemsPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		case strings.HasPrefix(r.URL.Path, tasksPath+"/"):
			id := strings.TrimPrefix(r.URL.Path, tasksPath+"/")
			detailCalls.Add(1)
			mu.Lock()
			hydrated[id] = true
			mu.Unlock()
			var upd any
			switch id {
			case "t-in-day":
				upd = dayStart.Add(3 * time.Hour)
			case "t-missing-created":
				upd = dayStart.Add(4 * time.Hour)
			case "t-old-updated-nextday":
				upd = dayEnd.Add(5 * time.Hour)
			}
			taskBody := map[string]any{
				"id":          id,
				"title":       "Hydrated " + id,
				"done_reason": "finished",
				"updated_at":  upd,
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"task": taskBody})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	saved := map[string]json.RawMessage{}
	hooks := kbsrc.ReadHooks{
		LoadSource: func(key string, dst any) bool {
			raw, ok := saved[key]
			return ok && json.Unmarshal(raw, dst) == nil
		},
		SaveSource: func(key string, val any) {
			raw, _ := json.Marshal(val)
			saved[key] = raw
		},
	}

	h := &HTTP{Base: srv.URL, Token: "tok", Client: srv.Client()}
	ctx := kbsrc.WithReadHooks(WithTodosUntil(context.Background(), dayEnd), hooks)
	got1, pages, err := kbsrc.RunSource(ctx, "todos", false, func(c context.Context) ([]Todo, error) {
		return h.Todos(c, dayStart)
	})
	if err != nil {
		t.Fatalf("first Todos failed: %v", err)
	}
	if hydrated["t-next-day"] {
		t.Fatalf("future task t-next-day should not be hydrated")
	}
	if !hydrated["t-in-day"] || !hydrated["t-missing-created"] || !hydrated["t-old-updated-nextday"] {
		t.Fatalf("expected in-day, missing-created, and old-updated-nextday tasks hydrated, got %v", hydrated)
	}
	if detailCalls.Load() != 3 || len(got1) != 3 {
		t.Fatalf("expected 3 detail calls and 3 todos, got calls=%d len=%d", detailCalls.Load(), len(got1))
	}
	if pages < 5 {
		t.Fatalf("expected RunSource to count list+detail RPCs, got pages=%d", pages)
	}

	// Retry: list is allowed (1 call), detail calls must be 0 when updated_at matches.
	// Also delete t-in-day before retry: deleted todo must not come back from cache.
	listCalls.Store(0)
	detailCalls.Store(0)
	mu.Lock()
	deletedID = "t-in-day"
	mu.Unlock()
	got2, _, err := kbsrc.RunSource(ctx, "todos", false, func(c context.Context) ([]Todo, error) {
		return h.Todos(c, dayStart)
	})
	if err != nil {
		t.Fatalf("retry Todos failed: %v", err)
	}
	if listCalls.Load() != 1 {
		t.Fatalf("expected 1 list call on retry, got %d", listCalls.Load())
	}
	if detailCalls.Load() != 0 {
		t.Fatalf("expected 0 detail calls on retry, got %d", detailCalls.Load())
	}
	if len(got2) != 2 {
		t.Fatalf("deleted todo must not return on retry (want 2 remaining), got %+v", got2)
	}
	for _, td := range got2 {
		if td.ID == "t-in-day" {
			t.Fatalf("deleted todo t-in-day returned from cache: %+v", got2)
		}
	}
}
