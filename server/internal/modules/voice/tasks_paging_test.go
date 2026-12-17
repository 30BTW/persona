package voice

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestOpenTodosFollowsEveryTaskCursor keeps the whole active set for title search: GET /api/v1/tasks is keyset
// paged, so openTodos must follow next_cursor until the last page and drop blank titles (#33179).
func TestOpenTodosFollowsEveryTaskCursor(t *testing.T) {
	t.Parallel()
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.RequestURI())
		if r.URL.Path != "/api/v1/tasks" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tasks": []map[string]any{
					{"id": "a", "title": "Alpha"},
					{"id": "blank", "title": "   "},
					{"id": "b", "title": "Beta"},
				},
				"next_cursor": "cur2",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tasks":       []map[string]any{{"id": "c", "title": "Gamma", "ask_pending": true}},
			"next_cursor": "",
		})
	}))
	t.Cleanup(srv.Close)

	rows, err := newHubClient(srv.URL, "t").openTodos(t.Context())
	if err != nil {
		t.Fatalf("openTodos: %v", err)
	}
	var titles []string
	for _, row := range rows {
		titles = append(titles, row.Title)
	}
	if want := []string{"Alpha", "Beta", "Gamma"}; len(titles) != len(want) {
		t.Fatalf("titles %v, want %v", titles, want)
	} else {
		for i := range want {
			if titles[i] != want[i] {
				t.Fatalf("titles %v, want %v", titles, want)
			}
		}
	}
	if len(got) != 2 {
		t.Fatalf("pages requested %v, want exactly two", got)
	}
	if want0 := "/api/v1/tasks?filter=active&limit=200"; got[0] != want0 {
		t.Fatalf("first request %q, want %q", got[0], want0)
	}
	if want1 := "/api/v1/tasks?cursor=cur2&filter=active&limit=200"; got[1] != want1 {
		t.Fatalf("second request %q, want %q", got[1], want1)
	}
	if !rows[2].AskPending {
		t.Fatalf("the last row should carry ask_pending through the alias")
	}
}
