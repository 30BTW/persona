package hub

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata" // named zones on hosts without system zoneinfo

	"github.com/nwverse/persona/sdk/go/ext"
)

type taskCall struct {
	method, path string
	opID         string
	body         []byte
}

// planningRow is the real GET /tasks row envelope with the required planning object. Mutations
// delete or null keys to prove strict decoding.
func planningRow(id string, mutate func(map[string]any)) map[string]any {
	row := map[string]any{
		"id":             id,
		"manager":        "assistant",
		"title":          "任务",
		"state_revision": 3,
		"planning": map[string]any{
			"notes":                  "",
			"after":                  []string{},
			"agents":                 []any{},
			"prerequisite_blockers":  []string{},
			"require_accepted_after": false,
			"dependencies_complete":  true,
		},
	}
	if mutate != nil {
		mutate(row)
	}
	return row
}

func newTaskHub(t *testing.T, h http.HandlerFunc) (*Client, *[]taskCall) {
	t.Helper()
	var mu sync.Mutex
	calls := &[]taskCall{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		*calls = append(*calls, taskCall{r.Method, r.URL.Path, r.Header.Get("X-Persona-Op-Id"), body})
		mu.Unlock()
		if r.Header.Get("Authorization") == "" {
			t.Error("missing authorization")
		}
		w.Header().Set("Content-Type", "application/json")
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	c, err := New(nil, srv.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	return c, calls
}

func writeJSON(w http.ResponseWriter, v any) {
	_ = json.NewEncoder(w).Encode(v)
}

func taskListPage(w http.ResponseWriter, rows []map[string]any, next string) {
	w.Header().Set(ext.TaskOwnerRowsHeader, "1")
	page := map[string]any{"tasks": rows, "counts": map[string]int{"open": len(rows)}}
	if next != "" {
		page["next_cursor"] = next
	}
	writeJSON(w, page)
}

func isIncompleteErr(err error) bool {
	return errors.Is(err, ErrTodoIncomplete)
}

func TestSnapshotPlanningFieldsMergeAndPersonal(t *testing.T) {
	var personalMissing bool
	c, calls := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == tasksPath && r.Method == http.MethodGet:
			if r.URL.Query().Get("include") != "owner_rows,planning" {
				t.Errorf("include = %q, want owner_rows,planning", r.URL.Query().Get("include"))
			}
			row := planningRow("task-1", func(m map[string]any) {
				p := m["planning"].(map[string]any)
				p["notes"] = "说明"
				p["after"] = []string{"task-0"}
				p["agents"] = []map[string]any{
					{"machine_id": "m1", "session_id": "s1", "linked_at": "2026-12-29T08:00:00Z"},
				}
				p["prerequisite_blockers"] = []string{"task-0"}
				p["require_accepted_after"] = true
			})
			shared := planningRow("shared", nil)
			taskListPage(w, []map[string]any{row, shared}, "")
		case r.URL.Path == personalItemsPath:
			if personalMissing {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, map[string]any{"items": []map[string]any{
				{"id": "shared", "title": "共用个人项"},
				{"id": "person-1", "title": "清单", "due_date": "2026-08-12"},
			}})
		case strings.HasPrefix(r.URL.Path, "/api/v1/todos"):
			t.Errorf("capable hub must not read legacy ledger: %s", r.URL.Path)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	snap, err := c.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Todos) != 3 {
		t.Fatalf("rows = %d, want 3 after merge/dedupe", len(snap.Todos))
	}
	byID := map[string]ext.Todo{}
	for _, todo := range snap.Todos {
		byID[todo.ID] = todo
	}
	task := byID["task-1"]
	if task.Notes != "说明" || len(task.After) != 1 || task.After[0] != "task-0" ||
		len(task.Agents) != 1 || task.Agents[0].SessionID != "s1" ||
		!task.RequireAcceptedAfter || len(task.PrerequisiteBlockers) != 1 {
		t.Fatalf("planning not mapped: %+v", task)
	}
	if !snap.DependenciesComplete["task-1"] || !snap.DependenciesComplete["shared"] {
		t.Fatalf("deps complete = %+v", snap.DependenciesComplete)
	}
	if snap.Domains["person-1"] != DomainPersonal || snap.Domains["task-1"] != DomainTask {
		t.Fatalf("domains = %+v", snap.Domains)
	}
	if byID["person-1"].DueDate != "2026-08-12" {
		t.Fatalf("personal due_date lost: %+v", byID["person-1"])
	}
	for _, call := range *calls {
		if strings.HasPrefix(call.path, "/api/v1/todos") {
			t.Fatalf("legacy call %+v", call)
		}
	}

	personalMissing = true
	snap, err = c.Snapshot(t.Context())
	if err != nil || len(snap.Todos) != 2 {
		t.Fatalf("module-off snapshot = %d rows err=%v", len(snap.Todos), err)
	}
}

func TestSnapshotStrictPlanningValidation(t *testing.T) {
	cases := map[string]func(map[string]any){
		"missing planning object": func(m map[string]any) { delete(m, "planning") },
		"null planning object":    func(m map[string]any) { m["planning"] = nil },
		"missing notes": func(m map[string]any) {
			delete(m["planning"].(map[string]any), "notes")
		},
		"null notes": func(m map[string]any) {
			m["planning"].(map[string]any)["notes"] = nil
		},
		"missing after": func(m map[string]any) {
			delete(m["planning"].(map[string]any), "after")
		},
		"null after": func(m map[string]any) {
			m["planning"].(map[string]any)["after"] = nil
		},
		"missing agents": func(m map[string]any) {
			delete(m["planning"].(map[string]any), "agents")
		},
		"missing blockers": func(m map[string]any) {
			delete(m["planning"].(map[string]any), "prerequisite_blockers")
		},
		"missing accepted flag": func(m map[string]any) {
			delete(m["planning"].(map[string]any), "require_accepted_after")
		},
		"missing deps flag": func(m map[string]any) {
			delete(m["planning"].(map[string]any), "dependencies_complete")
		},
		"null deps flag": func(m map[string]any) {
			m["planning"].(map[string]any)["dependencies_complete"] = nil
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c, calls := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tasksPath {
					http.NotFound(w, r)
					return
				}
				taskListPage(w, []map[string]any{planningRow("bad", mutate)}, "")
			})
			_, err := c.Snapshot(t.Context())
			if err == nil || !isIncompleteErr(err) {
				t.Fatalf("err = %v, want incomplete", err)
			}
			for _, call := range *calls {
				if strings.HasPrefix(call.path, "/api/v1/todos") {
					t.Fatalf("incomplete planning must not fall back: %+v", call)
				}
			}
		})
	}
}

// Servers from v0.18 to v0.22 ignore include and answer core summaries without the marker or planning.
func TestSnapshotMarkerMissingFallsBackToLegacy(t *testing.T) {
	c, calls := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == tasksPath:
			writeJSON(w, map[string]any{
				"tasks":  []map[string]any{{"id": "core", "manager": "assistant", "title": "任务", "phase": "idle"}},
				"counts": map[string]int{"open": 1},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/todos":
			writeJSON(w, map[string]any{
				"todos":  []map[string]any{{"id": "core", "after": []string{"concern"}}, {"id": "concern"}},
				"counts": map[string]int{"open": 2},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/todos/core":
			writeJSON(w, map[string]any{"todo": map[string]any{"id": "core", "title": "新标题"}})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	snap, err := c.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Todos) != 2 || snap.Todos[0].ID != "core" || !slices.Equal(snap.Todos[0].After, []string{"concern"}) || snap.Todos[1].ID != "concern" {
		t.Fatalf("legacy ledger not used: %+v", snap.Todos)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls=%+v, want one task read and one legacy read", *calls)
	}
	title := "新标题"
	if _, _, err := c.UpdateTodo(t.Context(), "core", snap.Domains["core"], ext.UpdateTodoRequest{Title: &title}, nil); err != nil {
		t.Fatalf("write after fallback: %v", err)
	}
}

func TestSnapshotFallbackOnInvalidIncludeAndRouteAbsence(t *testing.T) {
	t.Run("invalid_task_include", func(t *testing.T) {
		c, calls := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == tasksPath:
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]any{"code": "invalid_task_include", "error": "unknown include"})
			case r.URL.Path == "/api/v1/todos":
				writeJSON(w, map[string]any{"todos": []map[string]any{{"id": "old"}}, "counts": map[string]int{"open": 1}})
			default:
				http.NotFound(w, r)
			}
		})
		snap, err := c.Snapshot(t.Context())
		if err != nil || len(snap.Todos) != 1 || snap.Todos[0].ID != "old" {
			t.Fatalf("fallback snap=%+v err=%v", snap, err)
		}
		if !containsPath(*calls, "/api/v1/todos") {
			t.Fatalf("calls=%+v", *calls)
		}
	})
	t.Run("other 400 does not fallback", func(t *testing.T) {
		c, calls := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == tasksPath {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]any{"code": "invalid_task_filter"})
				return
			}
			if strings.HasPrefix(r.URL.Path, "/api/v1/todos") {
				t.Fatal("must not fallback on unrelated 400")
			}
			http.NotFound(w, r)
		})
		if _, err := c.Snapshot(t.Context()); err == nil {
			t.Fatal("want error")
		}
		if containsPath(*calls, "/api/v1/todos") {
			t.Fatalf("calls=%+v", *calls)
		}
	})
}

func containsPath(calls []taskCall, prefix string) bool {
	for _, call := range calls {
		if strings.HasPrefix(call.path, prefix) {
			return true
		}
	}
	return false
}

func TestTaskPagingRepeatsCursorRejected(t *testing.T) {
	c, _ := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "" {
			taskListPage(w, []map[string]any{planningRow("a", nil)}, "x")
			return
		}
		taskListPage(w, []map[string]any{planningRow("a", nil)}, "x")
	})
	if _, err := c.Snapshot(t.Context()); err != ErrTodoCursor {
		t.Fatalf("err = %v, want ErrTodoCursor", err)
	}
}

func TestGetTodoRoutesByDomain(t *testing.T) {
	c, _ := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tasks/task-1":
			writeJSON(w, map[string]any{"task": map[string]any{"id": "task-1", "notes": "n", "state_revision": 4}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tasks/person-1":
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"code": "task_not_found", "error": "gone"})
		case r.Method == http.MethodGet && r.URL.Path == personalItemsPath:
			writeJSON(w, map[string]any{"items": []map[string]any{{"id": "person-1", "title": "清单"}}})
		default:
			http.NotFound(w, r)
		}
	})
	c.setGeneration(genTasks)
	detail, err := c.GetTodo(t.Context(), "task-1")
	if err != nil || detail.Todo.ID != "task-1" {
		t.Fatalf("task detail: %+v err=%v", detail, err)
	}
	detail, err = c.GetTodo(t.Context(), "person-1")
	if err != nil || detail.Todo.ID != "person-1" {
		t.Fatalf("business 404 should probe personal: %+v err=%v", detail, err)
	}
}

func TestWriteRoutesAndExpectedVersion(t *testing.T) {
	c, calls := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/tasks" && r.Method == http.MethodPost:
			writeJSON(w, map[string]any{"task": map[string]any{"id": "new-1", "title": "x"}})
		case r.URL.Path == "/api/v1/tasks/new-1" && r.Method == http.MethodPatch:
			writeJSON(w, map[string]any{"task": map[string]any{"id": "new-1"}})
		case r.URL.Path == "/api/v1/tasks/new-1/decisions" && r.Method == http.MethodGet:
			writeJSON(w, map[string]any{"decisions": []map[string]any{{"id": "d1"}}})
		case strings.HasPrefix(r.URL.Path, "/api/v1/tasks/new-1/agents/"):
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	})
	c.setGeneration(genTasks)

	created, _, err := c.CreateTodo(t.Context(), ext.CreateTodoRequest{Title: "x"})
	if err != nil || created.ID != "new-1" {
		t.Fatalf("create: %+v err=%v", created, err)
	}
	if !hasOpID(*calls, "POST /api/v1/tasks") {
		t.Fatal("create missing operation id")
	}
	rev := int64(7)
	updated, _, err := c.UpdateTodo(t.Context(), "new-1", DomainTask,
		ext.UpdateTodoRequest{After: &[]string{"a"}}, &rev)
	if err != nil || updated.ID != "new-1" {
		t.Fatalf("update: %+v err=%v", updated, err)
	}
	var patchBody map[string]any
	for _, call := range *calls {
		if call.method == "PATCH" && call.path == "/api/v1/tasks/new-1" {
			_ = json.Unmarshal(call.body, &patchBody)
		}
	}
	if patchBody["expected_version"] != float64(7) {
		t.Fatalf("expected_version missing: %+v", patchBody)
	}
	decisions, err := c.Decisions(t.Context(), "new-1")
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions: %+v err=%v", decisions, err)
	}
	if err := c.Bind(t.Context(), "new-1", "m1", "s1", false, false); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := c.Bind(t.Context(), "new-1", "m1", "s1", true, false); err != nil {
		t.Fatalf("detach: %v", err)
	}
	for _, call := range *calls {
		if strings.HasPrefix(call.path, "/api/v1/todos") {
			t.Fatalf("capable hub must not write legacy: %+v", call)
		}
	}
}

func hasOpID(calls []taskCall, prefix string) bool {
	for _, call := range calls {
		if call.method+" "+call.path == prefix && call.opID != "" {
			return true
		}
	}
	return false
}

func TestWritesFallbackOnceWhenTaskRouteAbsentWithSameOpID(t *testing.T) {
	c, calls := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/tasks" && r.Method == http.MethodPost:
			http.NotFound(w, r)
		case r.URL.Path == "/api/v1/todos" && r.Method == http.MethodPost:
			writeJSON(w, map[string]any{"todo": map[string]any{"id": "old-1"}})
		default:
			http.NotFound(w, r)
		}
	})
	c.setGeneration(genTasks)
	created, _, err := c.CreateTodo(t.Context(), ext.CreateTodoRequest{Title: "x"})
	if err != nil || created.ID != "old-1" {
		t.Fatalf("fallback create: %+v err=%v", created, err)
	}
	if len(*calls) != 2 || (*calls)[0].opID == "" || (*calls)[0].opID != (*calls)[1].opID {
		t.Fatalf("calls=%+v", *calls)
	}
}

func TestFallbackCreatePreservesDayDate(t *testing.T) {
	c, calls := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/tasks" && r.Method == http.MethodPost:
			http.NotFound(w, r)
		case r.URL.Path == "/api/v1/todos" && r.Method == http.MethodPost:
			writeJSON(w, map[string]any{"todo": map[string]any{"id": "old-1"}})
		default:
			http.NotFound(w, r)
		}
	})
	c.setGeneration(genTasks)
	_, _, err := c.CreateTodo(t.Context(), ext.CreateTodoRequest{Title: "x", DueDate: "2026-12-29"})
	if err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 {
		t.Fatalf("calls=%+v", *calls)
	}
	var body map[string]any
	_ = json.Unmarshal((*calls)[1].body, &body)
	if body["due_date"] != "2026-12-29" {
		t.Fatalf("legacy fallback body must keep due_date: %v", body)
	}
	if _, ok := body["due_at"]; ok {
		t.Fatalf("legacy fallback must not send converted due_at: %v", body)
	}
}

func TestPersonalInvalidItemFailsWholeSnapshot(t *testing.T) {
	c, _ := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tasksPath {
			taskListPage(w, []map[string]any{planningRow("task-1", nil)}, "")
			return
		}
		if r.URL.Path == personalItemsPath {
			writeJSON(w, map[string]any{"items": []map[string]any{{"title": "no id"}}})
			return
		}
		http.NotFound(w, r)
	})
	if _, err := c.Snapshot(t.Context()); !isIncompleteErr(err) {
		t.Fatalf("want incomplete error, got %v", err)
	}
}

func TestDependenciesCompleteStricterAcrossManagers(t *testing.T) {
	c, _ := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != tasksPath {
			http.NotFound(w, r)
			return
		}
		complete := planningRow("dup", func(m map[string]any) { m["manager"] = "m1" })
		incomplete := planningRow("dup", func(m map[string]any) {
			m["manager"] = "m2"
			m["planning"].(map[string]any)["dependencies_complete"] = false
		})
		taskListPage(w, []map[string]any{complete, incomplete}, "")
	})
	snap, err := c.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if snap.DependenciesComplete["dup"] {
		t.Fatalf("must take stricter completeness across managers: %+v", snap.DependenciesComplete)
	}
}

func TestUpdateFallbackPreservesDayDate(t *testing.T) {
	c, calls := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/tasks/x" && r.Method == http.MethodPatch:
			http.NotFound(w, r)
		case r.URL.Path == "/api/v1/todos/x" && r.Method == http.MethodPatch:
			writeJSON(w, map[string]any{"todo": map[string]any{"id": "x"}})
		default:
			http.NotFound(w, r)
		}
	})
	c.setGeneration(genTasks)
	_, _, err := c.UpdateTodo(t.Context(), "x", DomainTask,
		ext.UpdateTodoRequest{DueDate: ptrString("2026-12-29")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]any
	for _, call := range *calls {
		if call.path == "/api/v1/todos/x" {
			_ = json.Unmarshal(call.body, &legacy)
		}
	}
	if legacy["due_date"] != "2026-12-29" {
		t.Fatalf("legacy update must keep due_date: %v", legacy)
	}
}

func TestNewOpIDIsUUID(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := newOpID()
		if !re.MatchString(id) {
			t.Fatalf("op id %q is not a UUIDv4", id)
		}
		if seen[id] {
			t.Fatalf("op id reused: %s", id)
		}
		seen[id] = true
	}
}

func ptrString(v string) *string { return &v }

// An owner who switches the personal module off must not have its rows edited through another route.
func TestPersonalWriteWithModuleOffDoesNotUseOtherRoutes(t *testing.T) {
	c, calls := newTaskHub(t, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	c.setGeneration(genTasks)
	title := "清单"
	if _, _, err := c.UpdateTodo(t.Context(), "person-1", DomainPersonal, ext.UpdateTodoRequest{Title: &title}, nil); err == nil {
		t.Fatal("want the module's refusal")
	}
	if len(*calls) != 1 || (*calls)[0].method != http.MethodPatch || (*calls)[0].path != personalItemsPath+"/person-1" {
		t.Fatalf("calls = %+v, want only the personal item PATCH", *calls)
	}
}

// Havana and Beirut skip 00:00 when clocks go forward; Nuuk skips the last hour of the day before.
func TestEndOfLocalDayStaysOnTheDay(t *testing.T) {
	for _, name := range []string{"UTC", "Asia/Shanghai", "America/New_York", "America/Nuuk", "America/Havana", "Asia/Beirut"} {
		zone, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		for day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC); day.Year() == 2026; day = day.AddDate(0, 0, 1) {
			want := day.Format(time.DateOnly)
			got, err := endOfLocalDay(zone, want)
			next := day.AddDate(0, 0, 1).Format(time.DateOnly)
			if err != nil || got.Format(time.DateOnly) != want || (got.Format(time.TimeOnly) != "23:59:59" && got.Add(time.Second).Format(time.DateOnly) != next) {
				t.Fatalf("%s %s: got %v err=%v", name, want, got, err)
			}
		}
	}
}
