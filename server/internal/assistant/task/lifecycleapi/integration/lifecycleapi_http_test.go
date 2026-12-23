package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

type stubHub struct{}

func (stubHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Locale: "en", Assistant: assistantwire.Placement{MachineID: "server"}}, nil
}
func (stubHub) DeviceCall(context.Context, assistant.DeviceCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (stubHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (stubHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (stubHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (stubHub) Broadcast(context.Context, assistantwire.Broadcast) {}
func (stubHub) Snapshot(context.Context, assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
	return assistantwire.SnapshotResult{}, nil
}
func (stubHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (stubHub) Tell(string, any) error                                   { return nil }

func newService(t *testing.T) *assistant.Service {
	t.Helper()
	st := &platformtest.MemStore{}
	return assistant.New(assistant.Options{
		ID:      assistantwire.AssistantID,
		Hub:     stubHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
}

func doJSON(svc *assistant.Service, method, target, body, role string) *httptest.ResponseRecorder {
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, reader)
	req.Header.Set("Content-Type", "application/json")
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func TestPatchVersionCASOnTodosAndTasks(t *testing.T) {
	svc := newService(t)

	// Create a task via /api/v1/todos.
	rec := doJSON(svc, http.MethodPost, "/api/v1/todos", `{"title":"Ship CAS"}`, "")
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create todo: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Todo struct {
			ID            string `json:"id"`
			StateRevision int64  `json:"state_revision"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Todo.ID
	if id == "" || created.Todo.StateRevision != 0 {
		t.Fatalf("unexpected created todo: %+v", created.Todo)
	}

	// Matching expected_version=0 advances state_revision to 1.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"title":"Ship CAS v1","expected_version":0}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("patch v0->v1: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var patched struct {
		Todo struct {
			Title         string `json:"title"`
			StateRevision int64  `json:"state_revision"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &patched); err != nil {
		t.Fatal(err)
	}
	if patched.Todo.Title != "Ship CAS v1" || patched.Todo.StateRevision != 1 {
		t.Fatalf("expected title updated and state_revision=1, got %+v", patched.Todo)
	}

	// Stale expected_version=0 fails with 409 version_conflict and current_version=1.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"title":"Stale write","expected_version":0}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale patch: got status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}
	var conflict assistantwire.TodoVersionConflictReply
	if err := json.Unmarshal(rec.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Code != "version_conflict" || conflict.CurrentVersion != 1 {
		t.Fatalf("unexpected conflict reply: %+v", conflict)
	}

	// Negative expected_version returns 400.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"title":"Bad ver","expected_version":-2}`, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("negative expected_version: got status=%d, want 400", rec.Code)
	}

	// PATCH /api/v1/tasks/{id} enforces CAS and returns state_revision on TaskWritten.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/tasks/"+id, `{"notes":"via tasks","expected_version":1}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("task patch v1->v2: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var taskReply assistantwire.TaskWriteReply
	if err := json.Unmarshal(rec.Body.Bytes(), &taskReply); err != nil {
		t.Fatal(err)
	}
	if taskReply.Task.StateRevision != 2 {
		t.Fatalf("expected TaskWritten.StateRevision=2, got %d", taskReply.Task.StateRevision)
	}

	// Stale PATCH on /api/v1/tasks/{id} also returns 409 version_conflict.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/tasks/"+id, `{"notes":"stale","expected_version":1}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale task patch: status=%d, want 409", rec.Code)
	}

	// Backward compatibility: omitting expected_version still succeeds and advances revision.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"title":"No CAS header"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("unversioned patch: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &patched); err != nil {
		t.Fatal(err)
	}
	if patched.Todo.StateRevision != 3 {
		t.Fatalf("expected state_revision=3, got %d", patched.Todo.StateRevision)
	}
}

func TestDirectCancelEndpointTodosAndTasks(t *testing.T) {
	svc := newService(t)

	rec := doJSON(svc, http.MethodPost, "/api/v1/todos", `{"title":"Cancelable task"}`, "")
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create todo: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Todo struct {
			ID string `json:"id"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Todo.ID

	// Non-full role gets 403 Forbidden.
	rec = doJSON(svc, http.MethodPost, "/api/v1/todos/"+id+"/cancel", `{"reason":"no longer needed"}`, "readonly")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("readonly cancel: got %d, want 403", rec.Code)
	}

	// Wrong expected_version gets 409 version_conflict.
	rec = doJSON(svc, http.MethodPost, "/api/v1/todos/"+id+"/cancel", `{"reason":"superseded","expected_version":9}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale cancel: got %d body=%s, want 409", rec.Code, rec.Body.String())
	}
	var conflict assistantwire.TodoVersionConflictReply
	if err := json.Unmarshal(rec.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Code != "version_conflict" || conflict.CurrentVersion != 0 {
		t.Fatalf("unexpected conflict reply: %+v", conflict)
	}

	// Cancel with matching expected_version=0 via /api/v1/todos/{id}/cancel.
	rec = doJSON(svc, http.MethodPost, "/api/v1/todos/"+id+"/cancel", `{"reason":"Superseded by redesign","expected_version":0}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel todo: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var cancelled struct {
		Todo struct {
			DoneAt          *time.Time `json:"done_at"`
			CancelledAt     *time.Time `json:"cancelled_at"`
			CancelledReason string     `json:"cancelled_reason"`
			StateRevision   int64      `json:"state_revision"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cancelled); err != nil {
		t.Fatal(err)
	}
	if cancelled.Todo.DoneAt == nil || cancelled.Todo.CancelledAt == nil || cancelled.Todo.CancelledReason != "Superseded by redesign" || cancelled.Todo.StateRevision != 1 {
		t.Fatalf("unexpected cancelled todo: %+v", cancelled.Todo)
	}

	// Reopen cancelled todo with PATCH {done: false} and expected_version=1.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"done":false,"expected_version":1}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("reopen cancelled todo: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Cancel again through /api/v1/tasks/{id}/cancel with expected_version=2.
	rec = doJSON(svc, http.MethodPost, "/api/v1/tasks/"+id+"/cancel", `{"reason":"Cancelled via tasks API","expected_version":2}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel via /tasks: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var taskReply assistantwire.TaskWriteReply
	if err := json.Unmarshal(rec.Body.Bytes(), &taskReply); err != nil {
		t.Fatal(err)
	}
	if taskReply.Task.CancelledAt.IsZero() || taskReply.Task.StateRevision != 3 {
		t.Fatalf("unexpected /tasks cancel reply: %+v", taskReply.Task)
	}

	// Cancelling a missing task returns 404.
	rec = doJSON(svc, http.MethodPost, "/api/v1/tasks/todo_missing/cancel", `{}`, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing cancel: got %d, want 404", rec.Code)
	}
}

func TestManualCloseGuardWarningsStrictAndForce(t *testing.T) {
	svc := newService(t)

	// Create a task with an open structured external wait.
	rec := doJSON(svc, http.MethodPost, "/api/v1/todos", `{"title":"Wait on vendor","waiting_kind":"external","waiting_on":"Vendor API rollout"}`, "")
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create todo: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Todo struct {
			ID string `json:"id"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Todo.ID

	// Also bind an active external run via PUT /api/v1/todos/{id}/external-run.
	runBody := `{"source":"ci.example","run_id":"build-7","status":"running","summary":"Deploy pipeline running","url":"https://ci.example/7","updated_at":"2026-12-23T10:00:00Z"}`
	rec = doJSON(svc, http.MethodPut, "/api/v1/todos/"+id+"/external-run", runBody, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("put external run: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// force without done=true returns 400.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"title":"Rename","force":true,"force_reason":"oops"}`, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("force on non-close: got %d, want 400", rec.Code)
	}

	// Strict close guard blocks without force and returns structured blockers.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"done":true,"require_close_guard":true}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("strict close without force: got %d body=%s, want 409", rec.Code, rec.Body.String())
	}
	var blocked assistantwire.TodoCloseBlockedReply
	if err := json.Unmarshal(rec.Body.Bytes(), &blocked); err != nil {
		t.Fatal(err)
	}
	if blocked.Code != "todo_close_blocked" || len(blocked.Blockers) != 2 {
		t.Fatalf("expected 2 blockers (external_wait + external_run), got %+v", blocked)
	}

	// force=true without force_reason returns 400.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"done":true,"require_close_guard":true,"force":true}`, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("force without reason: got %d, want 400", rec.Code)
	}

	// force=true with force_reason succeeds, records done_reason, and returns close_warnings.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"done":true,"require_close_guard":true,"force":true,"force_reason":"Owner verified rollout offline"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("forced close: got %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var closed struct {
		Todo struct {
			DoneAt     *time.Time `json:"done_at"`
			DoneReason string     `json:"done_reason"`
		} `json:"todo"`
		CloseWarnings []assistantwire.TodoCloseBlocker `json:"close_warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &closed); err != nil {
		t.Fatal(err)
	}
	if closed.Todo.DoneAt == nil || closed.Todo.DoneReason != "Owner verified rollout offline" || len(closed.CloseWarnings) != 2 {
		t.Fatalf("unexpected forced close reply: %+v", closed)
	}

	// Reopen and verify owner one-tap close (without require_close_guard) succeeds with close_warnings populated.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"done":false}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("reopen: got %d", rec.Code)
	}
	rec = doJSON(svc, http.MethodPatch, "/api/v1/tasks/"+id, `{"done":true}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("owner task close: got %d body=%s", rec.Code, rec.Body.String())
	}
	var taskClosed assistantwire.TaskWriteReply
	if err := json.Unmarshal(rec.Body.Bytes(), &taskClosed); err != nil {
		t.Fatal(err)
	}
	if taskClosed.Task.DoneAt.IsZero() || len(taskClosed.CloseWarnings) != 2 {
		t.Fatalf("expected task close with 2 close_warnings, got %+v", taskClosed)
	}
}

var _ = db.ErrTodoNotFound
