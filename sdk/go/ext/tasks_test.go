package ext

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHubHTTPListTasks(t *testing.T) {
	created := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)
	done := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)
	due := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	const token = "pext_tasks_fixture"
	var lastMethod, lastPath, lastQuery, lastAuth string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMethod = r.Method
		lastPath = r.URL.EscapedPath()
		lastQuery = r.URL.RawQuery
		lastAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("cursor") {
		case "cur_2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tasks":  []map[string]any{{"id": "t2", "manager": "assistant", "title": "Second", "phase": "idle", "updated_at": updated}},
				"counts": map[string]any{"open": 1, "closed": 1, "needs_you": 0},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tasks": []map[string]any{{
					"id": "t1", "manager": "assistant", "title": "Ship sign-in", "phase": "needs_you",
					"updated_at": updated, "created_at": created, "done_at": done, "due_at": due,
					"project": "app", "effective_direction_id": "dir_1", "effective_direction_name": "Growth",
					"ask_pending": true,
					"wait":        map[string]any{"kind": "user"},
				}},
				"counts":      map[string]any{"open": 1, "closed": 1, "needs_you": 1},
				"next_cursor": "cur_2",
			})
		}
	}))
	defer srv.Close()

	c, err := NewHubHTTPClient(srv.URL, token, WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	page, err := c.ListTasks(ctx, ListTasksOptions{Filter: TaskListFilterActive, Query: "sign", Limit: 1, Cursor: "cur_1"})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if lastMethod != http.MethodGet || lastPath != "/api/v1/tasks" {
		t.Fatalf("request = %s %s", lastMethod, lastPath)
	}
	if lastAuth != "Bearer "+token {
		t.Fatalf("auth = %q", lastAuth)
	}
	wantQuery := "cursor=cur_1&filter=active&limit=1&q=sign"
	if lastQuery != wantQuery {
		t.Fatalf("query = %q, want %q", lastQuery, wantQuery)
	}
	if len(page.Tasks) != 1 || page.NextCursor != "cur_2" {
		t.Fatalf("page = %+v", page)
	}
	got := page.Tasks[0]
	if got.ID != "t1" || got.Manager != "assistant" || got.Title != "Ship sign-in" || got.Phase != "needs_you" {
		t.Fatalf("core fields = %+v", got)
	}
	if !got.CreatedAt.Equal(created) || !got.UpdatedAt.Equal(updated) || !got.DoneAt.Equal(done) || !got.DueAt.Equal(due) {
		t.Fatalf("time fields = %+v", got)
	}
	if got.Project != "app" || got.EffectiveDirectionID != "dir_1" || got.EffectiveDirectionName != "Growth" || !got.AskPending {
		t.Fatalf("additive fields = %+v", got)
	}
	if len(got.Wait) == 0 {
		t.Fatal("wait raw message not preserved")
	}
	if page.Counts != (TaskListCounts{Open: 1, Closed: 1, NeedsYou: 1}) {
		t.Fatalf("counts = %+v", page.Counts)
	}

	// The final page (cursor cur_2) has no next cursor and zero-value times decode as zero.
	last, err := c.ListTasks(ctx, ListTasksOptions{Limit: 1, Cursor: "cur_2"})
	if err != nil {
		t.Fatalf("ListTasks last page: %v", err)
	}
	if last.NextCursor != "" || len(last.Tasks) != 1 || last.Tasks[0].ID != "t2" {
		t.Fatalf("last page = %+v", last)
	}
	if !last.Tasks[0].DoneAt.IsZero() || !last.Tasks[0].DueAt.IsZero() || last.Tasks[0].AskPending {
		t.Fatalf("zero terminal/due fields = %+v", last.Tasks[0])
	}

	if _, err := c.ListTasks(ctx, ListTasksOptions{Limit: -1}); err == nil {
		t.Fatal("expected error for negative limit")
	}
}

func TestHubHTTPListTasksError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "invalid_task_filter", "error": "bad filter"})
	}))
	defer srv.Close()
	c, err := NewHubHTTPClient(srv.URL, "t", WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ListTasks(context.Background(), ListTasksOptions{Filter: TaskListFilter("bogus")})
	var he *HubHTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusBadRequest || he.Code != "invalid_task_filter" || he.Message != "bad filter" {
		t.Fatalf("error = %#v", err)
	}
}
