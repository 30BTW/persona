package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

// TestHubEditFallsBackToLegacyRouteWhenTasksRouteAbsent verifies that File and
// UpdatePersonal (via hubTodos.edit) switch to modeLegacy and retry
// PATCH /api/v1/todos/{id} when PATCH /api/v1/tasks/{id} returns a route-absent
// 404/405/501, instead of prematurely collapsing the HubHTTPError into errTodoRefused.
func TestHubEditFallsBackToLegacyRouteWhenTasksRouteAbsent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "404_plain", status: http.StatusNotFound, body: "404 page not found\n"},
		{name: "405_method_not_allowed", status: http.StatusMethodNotAllowed, body: "method not allowed"},
		{name: "501_not_implemented", status: http.StatusNotImplemented, body: "not implemented"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu    sync.Mutex
				calls []string
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				calls = append(calls, r.Method+" "+r.URL.Path)
				mu.Unlock()
				switch r.URL.Path {
				case "/api/v1/tasks/todo_1":
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				case "/api/v1/todos/todo_1":
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"ok":true}`))
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte("404 page not found\n"))
				}
			}))
			defer srv.Close()

			h, err := newHubTodos(srv.URL, "synthetic-token")
			if err != nil {
				t.Fatal(err)
			}
			row := todoRow{StateRevision: 3}
			row.ID = "todo_1"

			if err := h.File(t.Context(), row, "dir-a"); err != nil {
				t.Fatalf("File failed instead of falling back to legacy route: %v", err)
			}
			if h.currentMode() != modeLegacy {
				t.Fatalf("mode = %v, want modeLegacy", h.currentMode())
			}
			mu.Lock()
			got := slices.Clone(calls)
			mu.Unlock()
			want := []string{"PATCH /api/v1/tasks/todo_1", "PATCH /api/v1/todos/todo_1"}
			if !slices.Equal(got, want) {
				t.Fatalf("calls = %v, want %v", got, want)
			}

			// Subsequent edits should stay on modeLegacy without probing /api/v1/tasks again.
			if err := h.File(t.Context(), row, "dir-b"); err != nil {
				t.Fatalf("second File failed: %v", err)
			}
			mu.Lock()
			got = slices.Clone(calls)
			mu.Unlock()
			want = append(want, "PATCH /api/v1/todos/todo_1")
			if !slices.Equal(got, want) {
				t.Fatalf("calls after second edit = %v, want %v", got, want)
			}
		})
	}
}

// TestHubEditDoesNotFallbackOnBusiness404 verifies that a structured domain 404
// (e.g. todo_not_found) is not misclassified as a missing route and does not fall back.
func TestHubEditDoesNotFallbackOnBusiness404(t *testing.T) {
	var (
		mu    sync.Mutex
		calls []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"todo_not_found","message":"no such task"}`))
	}))
	defer srv.Close()

	h, err := newHubTodos(srv.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	row := todoRow{StateRevision: 2}
	row.ID = "todo_missing"

	err = h.File(t.Context(), row, "dir-a")
	if !errors.Is(err, errTodoRefused) {
		t.Fatalf("err = %v, want errTodoRefused", err)
	}
	if h.currentMode() == modeLegacy {
		t.Fatalf("business 404 must not pin modeLegacy")
	}
	mu.Lock()
	got := slices.Clone(calls)
	mu.Unlock()
	if !slices.Equal(got, []string{"PATCH /api/v1/tasks/todo_missing"}) {
		t.Fatalf("calls = %v, must not retry /api/v1/todos", got)
	}
}

// TestHubListSplitCountsClosedTaskStateRevision verifies that when active tasks and
// personal items are empty (or lack state_revision) but closed tasks project
// state_revision, List stays on modeTasks and does not falsely fall back to /api/v1/todos.
func TestHubListSplitCountsClosedTaskStateRevision(t *testing.T) {
	w := newSyncWorld(t)
	w.todo("todo_closed", "Finished agent task", map[string]any{
		"item_type":      "task",
		"origin":         "conv",
		"done_at":        "2026-12-01T08:00:00Z",
		"state_revision": 4.0,
	})

	rows, partial, err := w.a.sync.hub.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if partial {
		t.Fatal("partial = true, want false")
	}
	if len(rows) != 1 || rows[0].ID != "todo_closed" || rows[0].source != sourceTask {
		t.Fatalf("rows = %+v, want single closed task row from sourceTask", rows)
	}
	if got := w.readsContaining("/api/v1/todos"); len(got) != 0 {
		t.Fatalf("closed task state_revision was ignored; fell back to legacy ledger: %v", got)
	}
}

// TestHubEditAndListSplitRapidProperties checks bounded state-machine invariants for
// hubTodos.edit fallback/error classification and hubTodos.listSplit revision detection.
func TestHubEditAndListSplitRapidProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		activeCount := rapid.IntRange(0, 3).Draw(rt, "activeCount")
		closedCount := rapid.IntRange(0, 3).Draw(rt, "closedCount")
		personalCount := rapid.IntRange(0, 2).Draw(rt, "personalCount")
		activeHasRev := rapid.Bool().Draw(rt, "activeHasRev")
		closedHasRev := rapid.Bool().Draw(rt, "closedHasRev")
		personalHasRev := rapid.Bool().Draw(rt, "personalHasRev")
		tasksAbsent := rapid.Bool().Draw(rt, "tasksAbsent")
		editRouteAbsent := rapid.Bool().Draw(rt, "editRouteAbsent")
		editStatus := rapid.SampledFrom([]int{
			http.StatusOK,
			http.StatusConflict,
			http.StatusGone,
			http.StatusBadRequest,
			http.StatusUnauthorized,
			http.StatusTooManyRequests,
			http.StatusInternalServerError,
		}).Draw(rt, "editStatus")

		var (
			mu          sync.Mutex
			legacyReads int
			legacyPatch int
			tasksPatch  int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tasks":
				if tasksAbsent {
					w.Header().Set("Content-Type", "text/plain")
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte("404 page not found\n"))
					return
				}
				filter := r.URL.Query().Get("filter")
				n, hasRev := activeCount, activeHasRev
				prefix := "act"
				if filter == "closed" {
					n, hasRev = closedCount, closedHasRev
					prefix = "cls"
				}
				items := make([]map[string]any, 0, n)
				for i := range n {
					row := map[string]any{"id": fmt.Sprintf("%s_%d", prefix, i), "title": "Task"}
					if hasRev {
						row["state_revision"] = float64(i + 1)
					}
					items = append(items, row)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"tasks": items})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/modules/personal-todos/items":
				items := make([]map[string]any, 0, personalCount)
				for i := range personalCount {
					row := map[string]any{"id": fmt.Sprintf("per_%d", i), "title": "Item"}
					if personalHasRev {
						row["state_revision"] = float64(i + 1)
					}
					items = append(items, row)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/todos":
				mu.Lock()
				legacyReads++
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"todos": []map[string]any{}})
			case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/tasks/todo_p":
				mu.Lock()
				tasksPatch++
				mu.Unlock()
				if editRouteAbsent {
					w.Header().Set("Content-Type", "text/plain")
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte("404 page not found\n"))
					return
				}
				w.WriteHeader(editStatus)
				_, _ = w.Write([]byte(`{"code":"err","message":"status"}`))
			case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/todos/todo_p":
				mu.Lock()
				legacyPatch++
				mu.Unlock()
				w.WriteHeader(editStatus)
				_, _ = w.Write([]byte(`{"code":"err","message":"status"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		h, err := newHubTodos(srv.URL, "synthetic-token")
		if err != nil {
			rt.Fatal(err)
		}

		// Invariant 1: listSplit only falls back to /api/v1/todos when /api/v1/tasks is absent
		// or when rows exist and NONE of active, closed, or personal rows carried state_revision.
		_, _, err = h.List(context.Background())
		if err != nil {
			rt.Fatalf("List failed: %v", err)
		}
		anyRows := activeCount+closedCount+personalCount > 0
		anyRev := (activeCount > 0 && activeHasRev) || (closedCount > 0 && closedHasRev) || (personalCount > 0 && personalHasRev)
		wantLegacyList := tasksAbsent || (anyRows && !anyRev)
		mu.Lock()
		gotLegacyReads := legacyReads
		mu.Unlock()
		if (gotLegacyReads > 0) != wantLegacyList {
			rt.Fatalf("legacyReads=%d, wantLegacyList=%t (tasksAbsent=%t active=%d/%t closed=%d/%t personal=%d/%t)",
				gotLegacyReads, wantLegacyList, tasksAbsent, activeCount, activeHasRev, closedCount, closedHasRev, personalCount, personalHasRev)
		}

		// Invariant 2: fresh edit on modeUnknown falls back to /api/v1/todos iff /api/v1/tasks
		// returned a route-absent response, and maps the final HTTP status consistently.
		h2, err := newHubTodos(srv.URL, "synthetic-token")
		if err != nil {
			rt.Fatal(err)
		}
		row := todoRow{StateRevision: 1}
		row.ID = "todo_p"
		editErr := h2.File(context.Background(), row, "dir-a")

		mu.Lock()
		gotTasksPatch, gotLegacyPatch := tasksPatch, legacyPatch
		mu.Unlock()
		if gotTasksPatch != 1 {
			rt.Fatalf("tasksPatch=%d, want 1", gotTasksPatch)
		}
		if editRouteAbsent {
			if gotLegacyPatch != 1 || h2.currentMode() != modeLegacy {
				rt.Fatalf("route absent must fall back once and pin modeLegacy (legacyPatch=%d mode=%v)", gotLegacyPatch, h2.currentMode())
			}
		} else if gotLegacyPatch != 0 || h2.currentMode() == modeLegacy {
			rt.Fatalf("non-absent status %d must not fall back (legacyPatch=%d mode=%v)", editStatus, gotLegacyPatch, h2.currentMode())
		}

		switch editStatus {
		case http.StatusOK:
			if editErr != nil {
				rt.Fatalf("HTTP 200 returned error: %v", editErr)
			}
		case http.StatusConflict:
			if !errors.Is(editErr, errTodoChanged) {
				rt.Fatalf("HTTP 409 returned %v, want errTodoChanged", editErr)
			}
		case http.StatusGone:
			if !errors.Is(editErr, errTodoGone) {
				rt.Fatalf("HTTP 410 returned %v, want errTodoGone", editErr)
			}
		case http.StatusBadRequest:
			if !errors.Is(editErr, errTodoRefused) {
				rt.Fatalf("HTTP 400 returned %v, want errTodoRefused", editErr)
			}
		default:
			if !errors.Is(editErr, errTodoLater) {
				rt.Fatalf("HTTP %d returned %v, want errTodoLater", editStatus, editErr)
			}
		}
	})
}
