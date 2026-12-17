package weeklyreview

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// TestServiceTodosPagesTheWholeTaskLedger verifies the migration to
// GET /api/v1/tasks keeps the complete list via cursors and maps the time and
// terminal fields the weekly report classifies on.
func TestServiceTodosPagesTheWholeTaskLedger(t *testing.T) {
	created := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	updated := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	closed := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)

	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tasks" {
			http.NotFound(w, r)
			return
		}
		queries = append(queries, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "page2" {
			_ = json.NewEncoder(w).Encode(ext.TaskListResult{Tasks: []ext.TaskSummary{{
				ID: "cancelled", Title: "Dropped idea", Project: "billing",
				CreatedAt: created, UpdatedAt: updated, CancelledAt: closed,
			}}})
			return
		}
		_ = json.NewEncoder(w).Encode(ext.TaskListResult{
			Tasks: []ext.TaskSummary{
				{ID: "done", Title: "Shipped", Project: "app", CreatedAt: created, UpdatedAt: closed, DoneAt: closed},
				{ID: "open", Title: "Still open", Project: "", CreatedAt: created, UpdatedAt: updated},
			},
			NextCursor: "page2",
		})
	}))
	defer srv.Close()

	client, err := ext.NewHubHTTPClient(srv.URL, "token", ext.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	svc := newService()
	svc.client = client

	items, err := svc.todos(context.Background())
	if err != nil {
		t.Fatalf("todos: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("got %d todos %+v, want 3 across pages", len(items), items)
	}
	if len(queries) != 2 || queries[0] != "limit=200" || queries[1] != "cursor=page2&limit=200" {
		t.Fatalf("page queries = %v", queries)
	}

	byID := map[string]todo{}
	for _, item := range items {
		byID[item.ID] = item
	}
	done := byID["done"]
	if done.Title != "Shipped" || done.Project != "app" || !done.Created.Equal(created) || !done.Closed.Equal(closed) || done.Cancelled {
		t.Fatalf("done mapping = %+v", done)
	}
	open := byID["open"]
	if !open.Closed.IsZero() || open.Cancelled || open.Project != "" {
		t.Fatalf("open mapping = %+v", open)
	}
	cancelled := byID["cancelled"]
	if !cancelled.Cancelled || !cancelled.Closed.Equal(closed) {
		t.Fatalf("cancelled mapping = %+v", cancelled)
	}
}

func TestServiceTodosWithoutClient(t *testing.T) {
	if _, err := (newService()).todos(context.Background()); !errors.Is(err, errHTTPUnavailable) {
		t.Fatalf("nil client err = %v, want %v", err, errHTTPUnavailable)
	}
}
