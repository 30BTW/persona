package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// TestTaskClearSomedayRoute covers DELETE /api/v1/tasks/{id}/someday (#34278): the Core Task twin of the legacy
// mark only clears an older deferral, answers with the Task write receipt, and keeps personal checklist rows on their
// own route. The database cases run against the real test Postgres; the in-memory route tests cover the role gate.
func TestTaskClearSomedayRoute(t *testing.T) {
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL is required for the database case")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	store := repositorystore.New(database)
	if err := store.PutSetting(ctx, "assistant", map[string]any{"tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, row := range []db.TodoRow{
		{ID: "task-someday", Title: "Core task", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now},
		{ID: "personal-someday", Title: "Personal item", ItemType: db.ItemTypePersonal, CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	svc := newService(assistant.Options{Hub: &inboxHub{}, Store: func() assistant.Store { return store }, Logf: safeTestLogf(t)})
	t.Cleanup(svc.Close)
	do := func(method, path, role, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(w.RoleHeader, role)
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		return rec
	}
	decodeTask := func(t *testing.T, rec *httptest.ResponseRecorder) w.TaskWriteReply {
		t.Helper()
		var reply w.TaskWriteReply
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Fatalf("decode %d %s: %v", rec.Code, rec.Body.String(), err)
		}
		return reply
	}

	// A deferral written through the legacy route is cleared by the new task route, with the Task receipt.
	if rec := do(http.MethodPut, "/api/v1/todos/task-someday/someday", "full", ""); rec.Code != http.StatusOK {
		t.Fatalf("legacy put someday: %d %s", rec.Code, rec.Body)
	}
	before, err := database.GetTodo(ctx, "task-someday")
	if err != nil {
		t.Fatal(err)
	}
	rec := do(http.MethodDelete, "/api/v1/tasks/task-someday/someday", "full", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("clear through task route: %d %s", rec.Code, rec.Body)
	}
	if reply := decodeTask(t, rec); reply.Task.ID != "task-someday" {
		t.Fatalf("receipt id = %q, want task-someday", reply.Task.ID)
	}
	after, err := database.GetTodo(ctx, "task-someday")
	if err != nil {
		t.Fatal(err)
	}
	if after.SomedayUntil != nil {
		t.Fatalf("someday_until still set after clear: %v", after.SomedayUntil)
	}
	// Clearing a mark is not an edit: updated_at stays at the legacy write's value.
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("updated_at moved: before=%v after=%v", before.UpdatedAt, after.UpdatedAt)
	}

	// Clearing again when nothing is deferred still succeeds.
	if rec := do(http.MethodDelete, "/api/v1/tasks/task-someday/someday", "full", ""); rec.Code != http.StatusOK {
		t.Fatalf("repeat clear: %d %s", rec.Code, rec.Body)
	}

	// A personal checklist row is not a Core Task: the task route answers task-not-found.
	if rec := do(http.MethodDelete, "/api/v1/tasks/personal-someday/someday", "full", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("personal row: %d %s", rec.Code, rec.Body)
	} else if code := routeErrorCode(rec); code != w.CodeTaskNotFound {
		t.Fatalf("personal row code = %q, want %q", code, w.CodeTaskNotFound)
	}

	// An unknown id is the same not-found, and the route accepts no new deferral (DELETE only).
	if rec := do(http.MethodDelete, "/api/v1/tasks/missing/someday", "full", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing id: %d %s", rec.Code, rec.Body)
	}
	if rec := do(http.MethodPut, "/api/v1/tasks/task-someday/someday", "full", `{"until":"2030-01-01T00:00:00Z"}`); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT on the task route: %d %s", rec.Code, rec.Body)
	}

	// Answer-only devices are refused before the mark.
	if rec := do(http.MethodDelete, "/api/v1/tasks/task-someday/someday", "answer", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("answer role: %d %s", rec.Code, rec.Body)
	}
}

// routeErrorCode reads the machine code of an apierr JSON reply.
func routeErrorCode(rec *httptest.ResponseRecorder) string {
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		return ""
	}
	return body.Code
}
