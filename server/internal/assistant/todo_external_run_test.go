//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type externalRunList struct {
	Todos []struct {
		Todo
		View assistantwire.TodoSummary `json:"view"`
	} `json:"todos"`
	Counts assistantwire.TodoCounts `json:"counts"`
}

func listForExternalRun(t *testing.T, s *Service) externalRunList {
	t.Helper()
	w := serve(s, http.MethodGet, "/api/v1/todos", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET todos: %d %s", w.Code, w.Body.String())
	}
	var out externalRunList
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTodoExternalRunLifecycleAndProjection(t *testing.T) {
	s, _, _ := briefService(t, "Link the release workflow to the to-do")
	setTodosV2Enabled(t, s, true)
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Release the app"}); bad {
		t.Fatal(out)
	}
	todo, ok := todoByTitle(s, "Release the app")
	if !ok {
		t.Fatal("to-do was not created")
	}
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	first := externalRunBody("workflow", "run-1", assistantwire.TodoExternalRunStatusRunning, at)
	w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run", first)
	if w.Code != http.StatusOK {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	linked := todoNow(s, todo.ID)
	if linked.ExternalRun == nil || linked.ExternalRun.Source != "workflow" || linked.ExternalRun.RunID != "run-1" {
		t.Fatalf("linked run = %+v", linked.ExternalRun)
	}
	updatedAt := linked.UpdatedAt

	list := listForExternalRun(t, s)
	if len(list.Todos) != 1 || list.Todos[0].ExternalRun == nil || list.Todos[0].View.Phase != assistantwire.TodoPhaseWorking ||
		list.Todos[0].View.Section != assistantwire.TodoListSectionWorking || list.Counts.InProgress != 1 {
		t.Fatalf("active run projection = %+v", list)
	}

	w = serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run", first)
	if w.Code != http.StatusOK || todoNow(s, todo.ID).UpdatedAt != updatedAt {
		t.Fatalf("idempotent repeat changed the row: %d %s", w.Code, w.Body.String())
	}
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run",
		externalRunBody("workflow", "run-1", assistantwire.TodoExternalRunStatusWaiting, at.Add(-time.Second))); w.Code != http.StatusConflict {
		t.Fatalf("stale update: %d %s", w.Code, w.Body.String())
	}
	conflicting := assistantwire.TodoExternalRun{
		Source: "workflow", RunID: "run-1", Status: assistantwire.TodoExternalRunStatusRunning,
		Summary: "Different context", UpdatedAt: at,
	}
	conflictingBody, _ := json.Marshal(conflicting)
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run",
		string(conflictingBody)); w.Code != http.StatusConflict {
		t.Fatalf("same-timestamp conflict: %d %s", w.Code, w.Body.String())
	}
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run",
		externalRunBody("workflow", "run-2", assistantwire.TodoExternalRunStatusRunning, at.Add(time.Minute))); w.Code != http.StatusConflict {
		t.Fatalf("different run: %d %s", w.Code, w.Body.String())
	}

	done := externalRunBody("workflow", "run-1", assistantwire.TodoExternalRunStatusDone, at.Add(5*time.Minute))
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run", done); w.Code != http.StatusOK {
		t.Fatalf("done: %d %s", w.Code, w.Body.String())
	}
	list = listForExternalRun(t, s)
	if len(list.Todos) != 1 || list.Todos[0].View.Phase != assistantwire.TodoPhaseReady ||
		list.Todos[0].View.Section != assistantwire.TodoListSectionJustFinished {
		t.Fatalf("finished run projection = %+v", list.Todos[0].View)
	}
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run",
		externalRunBody("workflow", "run-1", assistantwire.TodoExternalRunStatusRunning, at.Add(6*time.Minute))); w.Code != http.StatusConflict {
		t.Fatalf("terminal regression: %d %s", w.Code, w.Body.String())
	}

	if w := serve(s, http.MethodDelete, "/api/v1/todos/"+todo.ID+"/external-run", ""); w.Code != http.StatusOK {
		t.Fatalf("unlink: %d %s", w.Code, w.Body.String())
	}
	if got := todoNow(s, todo.ID); got.ExternalRun != nil || got.ID != todo.ID {
		t.Fatalf("unlink deleted or kept the binding: %+v", got)
	}
}

func TestTodoExternalRunWakesSupervision(t *testing.T) {
	s, _, _ := briefService(t, "Supervise the external release workflow")
	setTodosV2Enabled(t, s, true)
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Ship the release"}); bad {
		t.Fatal(out)
	}
	todo, ok := todoByTitle(s, "Ship the release")
	if !ok {
		t.Fatal("to-do was not created")
	}
	if err := s.superviseTodo(context.Background(), todo.ID, "conv1", []string{"release completed"}, 30); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run",
		externalRunBody("workflow", "run-supervised", assistantwire.TodoExternalRunStatusRunning, at)); w.Code != http.StatusOK {
		t.Fatalf("running: %d %s", w.Code, w.Body.String())
	}
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run",
		externalRunBody("workflow", "run-supervised", assistantwire.TodoExternalRunStatusDone, at.Add(time.Minute))); w.Code != http.StatusOK {
		t.Fatalf("done: %d %s", w.Code, w.Body.String())
	}
	cur := todoNow(s, todo.ID)
	if cur.Supervision == nil || cur.Supervision.State != reviewPending || !strings.Contains(strings.Join(pendingKinds(s, todo.ID), ","), sigReview) {
		t.Fatalf("done did not wake review: ledger=%+v pending=%v", cur.Supervision, pendingKinds(s, todo.ID))
	}

	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Ship the fixed release"}); bad {
		t.Fatal(out)
	}
	failed, ok := todoByTitle(s, "Ship the fixed release")
	if !ok {
		t.Fatal("second to-do was not created")
	}
	if err := s.superviseTodo(context.Background(), failed.ID, "conv1", []string{"release completed"}, 30); err != nil {
		t.Fatal(err)
	}
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+failed.ID+"/external-run",
		externalRunBody("workflow", "run-failed", assistantwire.TodoExternalRunStatusRunning, at)); w.Code != http.StatusOK {
		t.Fatalf("running: %d %s", w.Code, w.Body.String())
	}
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+failed.ID+"/external-run",
		externalRunBody("workflow", "run-failed", assistantwire.TodoExternalRunStatusFailed, at.Add(time.Minute))); w.Code != http.StatusOK {
		t.Fatalf("failed: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(strings.Join(pendingKinds(s, failed.ID), ","), sigIdle) {
		t.Fatalf("failed run did not wake follow-up: %v", pendingKinds(s, failed.ID))
	}
}

func TestTodoExternalRunReviewRollsBackAndRetries(t *testing.T) {
	ctx := context.Background()
	database := todoTestDB(t)
	s, _, _ := briefServiceOn(t, database, "Supervise the release workflow")
	holdDigest(s)
	setTodosV2Enabled(t, s, true)
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Release"}); bad {
		t.Fatal(out)
	}
	todo, ok := todoByTitle(s, "Release")
	if !ok {
		t.Fatal("to-do was not created")
	}
	if err := s.superviseTodo(ctx, todo.ID, "conv1", []string{"release completed"}, 30); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	path := "/api/v1/todos/" + todo.ID + "/external-run"
	running := externalRunBody("workflow", "run-review", assistantwire.TodoExternalRunStatusRunning, at)
	if w := serve(s, http.MethodPut, path, running); w.Code != http.StatusOK {
		t.Fatalf("running: %d %s", w.Code, w.Body.String())
	}

	exec := func(sql string) error {
		return database.Transaction(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql)
			return err
		})
	}
	const drop = "ALTER TABLE todo_supervision DROP CONSTRAINT IF EXISTS test_reject_pending_review"
	if err := exec("ALTER TABLE todo_supervision ADD CONSTRAINT test_reject_pending_review CHECK (state <> 'pending_review') NOT VALID"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := exec(drop); err != nil {
			t.Error(err)
		}
	})
	done := externalRunBody("workflow", "run-review", assistantwire.TodoExternalRunStatusDone, at.Add(time.Minute))
	if w := serve(s, http.MethodPut, path, done); w.Code != http.StatusInternalServerError {
		t.Fatalf("rejected review: %d %s", w.Code, w.Body.String())
	}
	stored, err := database.GetTodo(ctx, todo.ID)
	if err != nil || stored.ExternalRun == nil || stored.ExternalRun.Status != assistantwire.TodoExternalRunStatusRunning {
		t.Fatalf("completion did not roll back: row = %+v, err = %v", stored, err)
	}
	if current := todoNow(s, todo.ID); current.ExternalRun == nil || current.ExternalRun.Status != assistantwire.TodoExternalRunStatusRunning ||
		current.Supervision.State == reviewPending || len(pendingKinds(s, todo.ID)) != 0 {
		t.Fatalf("failed transaction published partial state: %+v, pending = %v", current, pendingKinds(s, todo.ID))
	}
	if err := exec(drop); err != nil {
		t.Fatal(err)
	}
	if w := serve(s, http.MethodPut, path, done); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"changed":true`) {
		t.Fatalf("identical retry: %d %s", w.Code, w.Body.String())
	}
	stored, err = database.GetTodo(ctx, todo.ID)
	if err != nil || stored.ExternalRun == nil || stored.ExternalRun.Status != assistantwire.TodoExternalRunStatusDone {
		t.Fatalf("retry did not commit: row = %+v, err = %v", stored, err)
	}
	rows, err := database.ListTodoSupervision(ctx)
	if err != nil || len(rows) != 1 || rows[0].TodoID != todo.ID || rows[0].State != reviewPending || rows[0].PendingSince == nil {
		t.Fatalf("retry did not store the review: rows = %+v, err = %v", rows, err)
	}
	restarted, _, _ := briefServiceOn(t, database, "Reload the release")
	if err := restarted.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	reloaded := todoNow(restarted, todo.ID)
	if signals := watchSignals(reloaded, nil, at); len(signals) != 1 || signals[0].Kind != sigReview {
		t.Fatalf("the reloaded review cannot be recovered: %+v", signals)
	}
	if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool { v.State = reviewRework; return true }); err != nil {
		t.Fatal(err)
	}
	if w := serve(s, http.MethodPut, path, done); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"changed":false`) {
		t.Fatalf("replay after review: %d %s", w.Code, w.Body.String())
	}
	if current := todoNow(s, todo.ID); current.Supervision.State != reviewRework {
		t.Fatalf("replay reopened an already handled review: %+v", current.Supervision)
	}

	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Already finished"}); bad {
		t.Fatal(out)
	}
	direct, ok := todoByTitle(s, "Already finished")
	if !ok {
		t.Fatal("second to-do was not created")
	}
	if err := s.superviseTodo(ctx, direct.ID, "conv1", []string{"release completed"}, 30); err != nil {
		t.Fatal(err)
	}
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+direct.ID+"/external-run",
		externalRunBody("workflow", "run-already-done", assistantwire.TodoExternalRunStatusDone, at)); w.Code != http.StatusOK {
		t.Fatalf("first write already done: %d %s", w.Code, w.Body.String())
	}
	if current := todoNow(s, direct.ID); current.ExternalRun == nil || current.Supervision.State != reviewPending {
		t.Fatalf("first done binding did not start review: %+v", current)
	}
}

func TestTodoExternalRunReviewRefreshesAfterStoredUnlink(t *testing.T) {
	ctx := context.Background()
	database := todoTestDB(t)
	s, _, _ := briefServiceOn(t, database, "The external workflow was unlinked")
	setTodosV2Enabled(t, s, true)
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Unlink the workflow"}); bad {
		t.Fatal(out)
	}
	todo, ok := todoByTitle(s, "Unlink the workflow")
	if !ok {
		t.Fatal("to-do was not created")
	}
	at := time.Now().UTC()
	path := "/api/v1/todos/" + todo.ID + "/external-run"
	if w := serve(s, http.MethodPut, path, externalRunBody("workflow", "run-unlinked", assistantwire.TodoExternalRunStatusRunning, at)); w.Code != http.StatusOK {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	// Commit an unlink outside this service's to-do book while it still holds the old observation.
	if _, err := database.ClearTodoExternalRun(ctx, todo.ID, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if w := serve(s, http.MethodPut, path, externalRunBody("workflow", "run-unlinked", assistantwire.TodoExternalRunStatusDone, at.Add(time.Minute))); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "external_run_conflict") {
		t.Fatalf("stale completion: %d %s", w.Code, w.Body.String())
	}
	list := listForExternalRun(t, s)
	if len(list.Todos) != 1 || list.Todos[0].ExternalRun != nil {
		t.Fatalf("GET returned a stale binding after the conflict: %+v", list)
	}
}

func TestTodoExternalRunV2GateAndTool(t *testing.T) {
	s, _, _ := briefService(t, "External run feature gate")
	setTodosV2Enabled(t, s, false)
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Gated"}); bad {
		t.Fatal(out)
	}
	todo, _ := todoByTitle(s, "Gated")
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run",
		externalRunBody("workflow", "run-gated", assistantwire.TodoExternalRunStatusRunning, time.Now().UTC())); w.Code != http.StatusConflict {
		t.Fatalf("v2 off accepted a link: %d %s", w.Code, w.Body.String())
	}
	setTodosV2Enabled(t, s, true)
	if !externalRunToolAdvertised(t, s) {
		t.Fatal("todo_external_run is not advertised with todos_v2")
	}
	if !reservedCoreToolNames()["todo_external_run"] {
		t.Fatal("todo_external_run is not reserved from module tools")
	}
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	if out, bad := tool(t, s, "todo_external_run", map[string]any{
		"id": todo.ID, "action": "link", "source": "workflow", "run_id": "run-tool",
		"status": "running", "summary": "Checks running", "updated_at": at.Format(time.RFC3339Nano),
	}); bad {
		t.Fatal(out)
	}
	if got := todoNow(s, todo.ID); got.ExternalRun == nil || got.ExternalRun.RunID != "run-tool" {
		t.Fatalf("tool did not link: %+v", got.ExternalRun)
	}
	if out, bad := tool(t, s, "todo_external_run", map[string]any{"id": todo.ID, "action": "unlink"}); bad {
		t.Fatal(out)
	}
	if got := todoNow(s, todo.ID); got.ExternalRun != nil || got.ID == "" {
		t.Fatalf("tool unlink changed the to-do: %+v", got)
	}
}

func TestTodoExternalRunDBConflictIs409(t *testing.T) {
	w := httptest.NewRecorder()
	externalRunRouteError(w, db.ErrTodoExternalRunLinked)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"external_run_linked"`) {
		t.Fatalf("database conflict = %d %s", w.Code, w.Body.String())
	}
}

func TestTodoExternalRunRollbackIgnoresRun(t *testing.T) {
	s, _, _ := briefService(t, "Roll back the external-run feature")
	setTodosV2Enabled(t, s, true)
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Rollback"}); bad {
		t.Fatal(out)
	}
	todo, ok := todoByTitle(s, "Rollback")
	if !ok {
		t.Fatal("to-do was not created")
	}
	runAt := time.Now().UTC().Add(time.Hour)
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run",
		externalRunBody("workflow", "run-rollback", assistantwire.TodoExternalRunStatusRunning, runAt)); w.Code != http.StatusOK {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	got := todoNow(s, todo.ID)
	setTodosV2Enabled(t, s, false)

	list := listForExternalRun(t, s)
	if len(list.Todos) != 1 || list.Todos[0].View.Section != assistantwire.TodoListSectionTodo || list.Counts.InProgress != 0 {
		t.Fatalf("rolled-back projection = %+v", list)
	}
	if tr := triageTodo(listedTodo{Todo: got}, nil, time.Now(), time.Time{}, time.UTC, false); tr.Section != triageOther || tr.Rule != ruleRest {
		t.Fatalf("rolled-back triage = %+v", tr)
	}
	if last := triageLastActivity(listedTodo{Todo: got}, nil, time.Time{}, false); last.Equal(runAt) {
		t.Fatalf("legacy last activity used the external run: %v", last)
	}
	if last := triageLastActivity(listedTodo{Todo: got}, nil, time.Time{}, true); !last.Equal(runAt) {
		t.Fatalf("v2 last activity ignored the external run: %v", last)
	}
	if todoHasWork(got, false) {
		t.Fatal("rolled-back todoHasWork counted the external run")
	}
	if !todoHasWork(got, true) {
		t.Fatal("v2 todoHasWork ignored the external run")
	}
	if s.todoCompleteNeedsConfirm(context.Background(), got, "") {
		t.Fatal("rolled-back completion confirmation counted the external run")
	}
}

func TestTodoExternalRunUpdateAfterUnlinkDoesNotRelink(t *testing.T) {
	s, _, _ := briefService(t, "Unlink before an external-run update")
	setTodosV2Enabled(t, s, true)
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "No relink"}); bad {
		t.Fatal(out)
	}
	todo, ok := todoByTitle(s, "No relink")
	if !ok {
		t.Fatal("to-do was not created")
	}
	run := assistantwire.TodoExternalRun{
		Source: "workflow", RunID: "run-update", Status: assistantwire.TodoExternalRunStatusRunning,
		UpdatedAt: time.Now().UTC(),
	}
	if w := serve(s, http.MethodPut, "/api/v1/todos/"+todo.ID+"/external-run", externalRunBody(run.Source, run.RunID, run.Status, run.UpdatedAt)); w.Code != http.StatusOK {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	if w := serve(s, http.MethodDelete, "/api/v1/todos/"+todo.ID+"/external-run", ""); w.Code != http.StatusOK {
		t.Fatalf("unlink: %d %s", w.Code, w.Body.String())
	}
	if _, _, err := s.putTodoExternalRun(context.Background(), todo.ID, run, externalRunUpdate); !errors.Is(err, errTodoExternalRunNotLinked) {
		t.Fatalf("update after unlink = %v", err)
	}
	if got := todoNow(s, todo.ID); got.ExternalRun != nil {
		t.Fatalf("update after unlink re-linked the run: %+v", got.ExternalRun)
	}
}

func TestTodoExternalRunConcurrentReadWrite(t *testing.T) {
	s, _, _ := briefService(t, "Read external runs while they change")
	setTodosV2Enabled(t, s, true)
	if out, bad := tool(t, s, "todo_create", map[string]any{"title": "Concurrent"}); bad {
		t.Fatal(out)
	}
	todo, ok := todoByTitle(s, "Concurrent")
	if !ok {
		t.Fatal("to-do was not created")
	}
	run := assistantwire.TodoExternalRun{
		Source: "workflow", RunID: "run-concurrent", Status: assistantwire.TodoExternalRunStatusRunning,
		UpdatedAt: time.Now().UTC(),
	}
	ctx := context.Background()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			s.todos.mu.Lock()
			s.todos.todos[todo.ID].UpdatedAt = time.Now().UTC()
			s.todos.mu.Unlock()
			s.todoNow(todo.ID)
			_ = serve(s, http.MethodGet, "/api/v1/todos", "")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			for _, wantChanged := range []bool{true, false} {
				if _, changed, err := s.putTodoExternalRun(ctx, todo.ID, run, externalRunUpsert); err != nil || changed != wantChanged {
					t.Errorf("put changed = %t, want %t, error = %v", changed, wantChanged, err)
					return
				}
			}
			for _, wantChanged := range []bool{true, false} {
				if _, changed, err := s.clearTodoExternalRun(ctx, todo.ID); err != nil || changed != wantChanged {
					t.Errorf("clear changed = %t, want %t, error = %v", changed, wantChanged, err)
					return
				}
			}
		}
	}()
	wg.Wait()
}

func externalRunToolAdvertised(t *testing.T, s *Service) bool {
	t.Helper()
	for _, tool := range s.Tools(context.Background()) {
		if tool.Name == "todo_external_run" {
			return true
		}
	}
	return false
}
