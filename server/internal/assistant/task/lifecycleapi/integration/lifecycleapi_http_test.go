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

func doExtJSON(svc *assistant.Service, ext, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(assistantwire.RoleHeader, "extension")
	req.Header.Set(assistantwire.ExtensionHeader, ext)
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func TestStorelessLifecycleWritesAdvanceRevision(t *testing.T) {
	svc := newService(t)
	rec := doJSON(svc, http.MethodPost, "/api/v1/todos", `{"title":"Track storeless revisions"}`, "")
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create todo: %d %s", rec.Code, rec.Body.String())
	}
	var todoReply struct {
		Todo struct {
			ID            string `json:"id"`
			StateRevision int64  `json:"state_revision"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &todoReply); err != nil {
		t.Fatal(err)
	}
	id, rev := todoReply.Todo.ID, todoReply.Todo.StateRevision
	if rev != 0 {
		t.Fatalf("initial rev = %d, want 0", rev)
	}

	// PUT /someday advances revision from 0 -> 1 and rejects stale expected_version=0.
	rec = doJSON(svc, http.MethodPut, "/api/v1/todos/"+id+"/someday", `{}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("put someday: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &todoReply); err != nil {
		t.Fatal(err)
	}
	if todoReply.Todo.StateRevision != 1 {
		t.Fatalf("after put someday rev = %d, want 1", todoReply.Todo.StateRevision)
	}
	if stale := doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"notes":"stale","expected_version":0}`, ""); stale.Code != http.StatusConflict {
		t.Fatalf("stale PATCH after put someday = %d, want 409", stale.Code)
	}

	// DELETE /someday advances revision from 1 -> 2.
	rec = doJSON(svc, http.MethodDelete, "/api/v1/todos/"+id+"/someday", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete someday: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &todoReply); err != nil {
		t.Fatal(err)
	}
	if todoReply.Todo.StateRevision != 2 {
		t.Fatalf("after delete someday rev = %d, want 2", todoReply.Todo.StateRevision)
	}

	// Close (2 -> 3), then PUT /seen (3 -> 4) and DELETE /seen (4 -> 5).
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"done":true,"expected_version":2}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("close todo: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(svc, http.MethodPut, "/api/v1/todos/"+id+"/seen", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("put seen: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &todoReply); err != nil {
		t.Fatal(err)
	}
	if todoReply.Todo.StateRevision != 4 {
		t.Fatalf("after put seen rev = %d, want 4", todoReply.Todo.StateRevision)
	}
	if stale := doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"notes":"stale","expected_version":3}`, ""); stale.Code != http.StatusConflict {
		t.Fatalf("stale PATCH after put seen = %d, want 409", stale.Code)
	}

	rec = doJSON(svc, http.MethodDelete, "/api/v1/todos/"+id+"/seen", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete seen: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &todoReply); err != nil {
		t.Fatal(err)
	}
	if todoReply.Todo.StateRevision != 5 {
		t.Fatalf("after delete seen rev = %d, want 5", todoReply.Todo.StateRevision)
	}
	if stale := doJSON(svc, http.MethodPatch, "/api/v1/todos/"+id, `{"notes":"stale","expected_version":4}`, ""); stale.Code != http.StatusConflict {
		t.Fatalf("stale PATCH after delete seen = %d, want 409", stale.Code)
	}
}

func TestStaleCASDoesNotWithdrawPendingOutsideDecision(t *testing.T) {
	svc := newService(t)
	rev := true
	reqBody, err := json.Marshal(assistantwire.OutsideDecisionRequest{
		Ref:           "cas-guard-ref-1",
		Title:         "Ship release?",
		Background:    "Checks passed.",
		WhyOwner:      "priority",
		Recommend:     "Hold",
		CostOfWaiting: "Next cut waits",
		Reversible:    &rev,
		Options: []assistantwire.OutsideDecisionOption{
			{Label: "Ship", LeadsTo: "Goes out"},
			{Label: "Hold", LeadsTo: "Stays queued"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := doExtJSON(svc, "nightly", http.MethodPost, "/api/v1/decisions", string(reqBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("raise outside decision: %d %s", rec.Code, rec.Body.String())
	}
	var raised assistantwire.OutsideDecisionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &raised); err != nil || raised.Decision == nil {
		t.Fatalf("decode outside decision: err=%v body=%s", err, rec.Body.String())
	}
	askTodoID := string(raised.Decision.AskTodoID)
	decisionID := string(raised.Decision.ID)

	pollState := func() assistantwire.OutsideDecisionState {
		t.Helper()
		p := doExtJSON(svc, "nightly", http.MethodGet, "/api/v1/decisions/"+decisionID, "")
		if p.Code != http.StatusOK {
			t.Fatalf("poll outside decision: %d %s", p.Code, p.Body.String())
		}
		var out assistantwire.OutsideDecisionReply
		if err := json.Unmarshal(p.Body.Bytes(), &out); err != nil || out.Decision == nil {
			t.Fatalf("decode polled decision: err=%v body=%s", err, p.Body.String())
		}
		return out.Decision.State
	}

	// Bump backing todo's state_revision from 0 -> 1 and attach an external wait so we can also test strict close guard.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+askTodoID, `{"notes":"bumped","waiting_kind":"external","waiting_on":"Waiting on QA"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("bump backing todo: %d %s", rec.Code, rec.Body.String())
	}

	// 1. Stale PATCH {done: true, expected_version: 0} must fail with 409 version_conflict and keep decision pending.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+askTodoID, `{"done":true,"expected_version":0}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale owner close: %d %s, want 409", rec.Code, rec.Body.String())
	}
	if got := pollState(); got != assistantwire.OutsideDecisionPending {
		t.Fatalf("outside decision state after stale PATCH close = %q, want pending", got)
	}

	// 2. Strict close guard failure on owner PATCH must also leave the outside decision pending.
	rec = doJSON(svc, http.MethodPatch, "/api/v1/todos/"+askTodoID, `{"done":true,"expected_version":1,"require_close_guard":true}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("strict-blocked owner close: %d %s, want 409", rec.Code, rec.Body.String())
	}
	if got := pollState(); got != assistantwire.OutsideDecisionPending {
		t.Fatalf("outside decision state after blocked close = %q, want pending", got)
	}

	// 3. Stale POST /cancel with expected_version: 0 must fail with 409 version_conflict and keep decision pending.
	rec = doJSON(svc, http.MethodPost, "/api/v1/todos/"+askTodoID+"/cancel", `{"reason":"stale cancel","expected_version":0}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale cancel: %d %s, want 409", rec.Code, rec.Body.String())
	}
	if got := pollState(); got != assistantwire.OutsideDecisionPending {
		t.Fatalf("outside decision state after stale cancel = %q, want pending", got)
	}

	// 4. Matching expected_version=1 cancels the backing todo AND withdraws the outside decision.
	rec = doJSON(svc, http.MethodPost, "/api/v1/todos/"+askTodoID+"/cancel", `{"reason":"owner cancelled","expected_version":1}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("matching cancel: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if got := pollState(); got != assistantwire.OutsideDecisionWithdrawn {
		t.Fatalf("outside decision state after valid cancel = %q, want withdrawn", got)
	}
}

type typedActionRollbackStore struct {
	*platformtest.MemStore
	claims                 map[string]bool
	failNextCancel         bool
	cancelCtxDuringCancel  context.CancelFunc
	lastRestoreHadDeadline bool
	cancelRev              int64
}

func (s *typedActionRollbackStore) SaveOutsideAction(_ context.Context, write db.OutsideActionWrite, asks, outside any) (*db.TodoRow, error) {
	key := write.ID + "|" + write.Caller + "|" + write.Key
	if write.Create {
		if _, exists := s.claims[key]; exists {
			return nil, db.ErrActionConsumed
		}
		s.claims[key] = !write.Receipt.FinishedAt.IsZero()
	} else {
		consumed, exists := s.claims[key]
		if !exists || consumed {
			return nil, db.ErrActionConsumed
		}
		s.claims[key] = !write.Receipt.FinishedAt.IsZero()
	}
	_ = s.PutSetting(context.Background(), "assistant.acceptance", asks)
	_ = s.PutSetting(context.Background(), "assistant.outside_decisions", outside)
	return nil, nil
}

func (s *typedActionRollbackStore) RestoreOutsideAction(ctx context.Context, write db.OutsideActionWrite, asks, outside any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, s.lastRestoreHadDeadline = ctx.Deadline()
	key := write.ID + "|" + write.Caller + "|" + write.Key
	if !s.claims[key] {
		return db.ErrActionConsumed
	}
	s.claims[key] = false
	_ = s.PutSetting(context.Background(), "assistant.acceptance", asks)
	_ = s.PutSetting(context.Background(), "assistant.outside_decisions", outside)
	return nil
}

func (s *typedActionRollbackStore) CancelTodo(ctx context.Context, id, reason string, expectedVersion *int64, updatedAt time.Time) (*db.TodoRow, error) {
	if s.cancelCtxDuringCancel != nil {
		cancel := s.cancelCtxDuringCancel
		s.cancelCtxDuringCancel = nil
		cancel()
		return nil, ctx.Err()
	}
	if s.failNextCancel {
		s.failNextCancel = false
		return nil, db.NewTodoVersionConflict(0, 1)
	}
	if err := db.CheckExpectedVersion(expectedVersion, s.cancelRev); err != nil {
		return nil, err
	}
	row := db.TodoRow{ID: id, Title: "Typed action", CreatedAt: updatedAt, UpdatedAt: updatedAt, StateRevision: s.cancelRev}
	row.ProjectCancelled(reason, updatedAt)
	s.cancelRev = row.StateRevision
	return &row, nil
}

func TestTypedActionClaimRolledBackOnDBCASConflict(t *testing.T) {
	st := &typedActionRollbackStore{
		MemStore:       &platformtest.MemStore{},
		claims:         map[string]bool{},
		failNextCancel: true,
	}
	svc := assistant.New(assistant.Options{
		ID:      assistantwire.AssistantID,
		Hub:     stubHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})

	// Raise a typed_action outside decision (creates an unconsumed action claim).
	reqBody := `{"typed_action":{"target_kind":"todo","target_id":"todo_target_1","expected_version":123456,"idempotency_key":"idem-rb-1","action":"set_priority","priority":"high"}}`
	rec := doExtJSON(svc, "nightly", http.MethodPost, "/api/v1/decisions", reqBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("raise typed action decision: %d %s", rec.Code, rec.Body.String())
	}
	var raised assistantwire.OutsideDecisionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &raised); err != nil || raised.Decision == nil {
		t.Fatalf("decode typed action decision: err=%v body=%s", err, rec.Body.String())
	}
	askTodoID := string(raised.Decision.AskTodoID)
	decisionID := string(raised.Decision.ID)

	poll := func() assistantwire.OutsideDecisionReply {
		t.Helper()
		p := doExtJSON(svc, "nightly", http.MethodGet, "/api/v1/decisions/"+decisionID, "")
		if p.Code != http.StatusOK {
			t.Fatalf("poll decision: %d %s", p.Code, p.Body.String())
		}
		var out assistantwire.OutsideDecisionReply
		if err := json.Unmarshal(p.Body.Bytes(), &out); err != nil || out.Decision == nil {
			t.Fatalf("decode polled decision: err=%v body=%s", err, p.Body.String())
		}
		return out
	}

	// Simulate an out-of-band DB CAS conflict during CancelTodo AFTER ow.commit consumed the action claim.
	rec = doJSON(svc, http.MethodPost, "/api/v1/todos/"+askTodoID+"/cancel", `{"reason":"conflict","expected_version":0}`, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("conflicted cancel: got %d %s, want 409", rec.Code, rec.Body.String())
	}

	// Rollback must restore BOTH the decision state/receipt AND unconsume the action claim.
	afterConflict := poll()
	if afterConflict.Decision.State != assistantwire.OutsideDecisionPending {
		t.Fatalf("decision state after CAS conflict = %q, want pending", afterConflict.Decision.State)
	}
	if afterConflict.Receipt == nil || afterConflict.Receipt.Status != "pending" || !afterConflict.Receipt.FinishedAt.IsZero() {
		t.Fatalf("typed action receipt after CAS conflict = %+v, want pending with zero FinishedAt", afterConflict.Receipt)
	}

	// A subsequent retry with the matching version must succeed (proving the claim was unconsumed).
	rec = doJSON(svc, http.MethodPost, "/api/v1/todos/"+askTodoID+"/cancel", `{"reason":"retry ok","expected_version":0}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("retry cancel after rollback: got %d %s, want 200", rec.Code, rec.Body.String())
	}
	afterSuccess := poll()
	if afterSuccess.Decision.State != assistantwire.OutsideDecisionWithdrawn || afterSuccess.Receipt == nil || afterSuccess.Receipt.Status != "revoked" {
		t.Fatalf("decision after retry cancel = %+v, want withdrawn/revoked", afterSuccess)
	}
}

func TestTypedActionRollbackSucceedsWhenRequestContextCanceled(t *testing.T) {
	st := &typedActionRollbackStore{
		MemStore: &platformtest.MemStore{},
		claims:   map[string]bool{},
	}
	svc := assistant.New(assistant.Options{
		ID:      assistantwire.AssistantID,
		Hub:     stubHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})

	reqBody := `{"typed_action":{"target_kind":"todo","target_id":"todo_target_2","expected_version":654321,"idempotency_key":"idem-ctx-cancel-1","action":"set_priority","priority":"low"}}`
	rec := doExtJSON(svc, "nightly", http.MethodPost, "/api/v1/decisions", reqBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("raise typed action decision: %d %s", rec.Code, rec.Body.String())
	}
	var raised assistantwire.OutsideDecisionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &raised); err != nil || raised.Decision == nil {
		t.Fatalf("decode raised decision: err=%v body=%s", err, rec.Body.String())
	}
	askTodoID := string(raised.Decision.AskTodoID)
	decisionID := string(raised.Decision.ID)

	// Cancel the HTTP request context mid-flight inside CancelTodo after ow.commit consumed the action claim.
	reqCtx, cancelReq := context.WithCancel(t.Context())
	defer cancelReq()
	st.cancelCtxDuringCancel = cancelReq
	req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+askTodoID+"/cancel", strings.NewReader(`{"reason":"disconnect","expected_version":0}`)).WithContext(reqCtx)
	req.Header.Set("Content-Type", "application/json")
	cancelRec := httptest.NewRecorder()
	svc.ServeHTTP(cancelRec, req)
	if cancelRec.Code != http.StatusInternalServerError {
		t.Fatalf("canceled request status = %d %s, want 500", cancelRec.Code, cancelRec.Body.String())
	}
	if !st.lastRestoreHadDeadline {
		t.Fatal("expected RestoreOutsideAction compensation write to run with a bounded detached deadline")
	}

	// Polling must still observe pending state and receipt, and a fresh retry must succeed without ErrActionConsumed.
	pollRec := doExtJSON(svc, "nightly", http.MethodGet, "/api/v1/decisions/"+decisionID, "")
	if pollRec.Code != http.StatusOK {
		t.Fatalf("poll after canceled request: %d %s", pollRec.Code, pollRec.Body.String())
	}
	var polled assistantwire.OutsideDecisionReply
	if err := json.Unmarshal(pollRec.Body.Bytes(), &polled); err != nil || polled.Decision == nil {
		t.Fatalf("decode polled: err=%v body=%s", err, pollRec.Body.String())
	}
	if polled.Decision.State != assistantwire.OutsideDecisionPending || polled.Receipt == nil || polled.Receipt.Status != "pending" {
		t.Fatalf("expected pending decision/receipt after canceled request rollback, got %+v", polled)
	}

	retryRec := doJSON(svc, http.MethodPost, "/api/v1/todos/"+askTodoID+"/cancel", `{"reason":"retry ok","expected_version":0}`, "")
	if retryRec.Code != http.StatusOK {
		t.Fatalf("retry cancel after detached rollback: %d %s, want 200", retryRec.Code, retryRec.Body.String())
	}
}

var _ = db.ErrTodoNotFound
