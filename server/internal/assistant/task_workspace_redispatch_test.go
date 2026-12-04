//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// redispatchHarness answers like a Node: an operation fails until the Node has
// cancelled it, and a new operation on the same workspace must name the
// cancelled one as its predecessor (operation_conflict otherwise).
func redispatchHarness(t *testing.T, failFirst string) (*containerTestHarness, *[]string) {
	t.Helper()
	return redispatchHarnessOn(t, newContainerWorkspaceMemStore(), failFirst)
}

func redispatchHarnessOn(t *testing.T, st workspaceFixtureStore, failFirst string) (*containerTestHarness, *[]string) {
	t.Helper()
	h := newWorkspaceTestHarness(t, st)
	var cancelled []string
	prepare := h.f.nodes["task.workspace.prepare"]
	h.f.nodes["task.workspace.prepare"] = func(machine string, raw json.RawMessage) (any, error) {
		var req taskworkspace.Request
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		h.mu.Lock()
		var owner *taskworkspace.Record
		for _, r := range h.physical {
			if r.WorkspaceID == req.WorkspaceID {
				owner = r
			}
		}
		h.mu.Unlock()
		if owner != nil && owner.OperationID != req.OperationID && (owner.OperationID != req.PreviousOperationID || owner.State != "cancelled") {
			return taskworkspace.Record{WorkspaceID: req.WorkspaceID, OperationID: req.OperationID, NodeOperationID: owner.OperationID,
				State: "failed", Error: taskworkspace.Failure("operation_conflict", "prepare", req.OperationID, "", "")}, nil
		}
		if req.OperationID == failFirst {
			r := taskworkspace.Record{SchemaVersion: 1, WorkspaceID: req.WorkspaceID, OperationID: req.OperationID, NodeOperationID: req.OperationID,
				Plan: req.Plan, InputDigest: taskworkspace.InputKey(req.Plan), State: "failed", Uses: []string{},
				Error: taskworkspace.Failure("git_layout_mismatch", "worktree", req.OperationID, "", req.Plan.RootPath)}
			h.mu.Lock()
			h.physical[req.OperationID] = &r
			h.mu.Unlock()
			return r, nil
		}
		if owner != nil {
			h.mu.Lock()
			delete(h.physical, owner.OperationID)
			h.mu.Unlock()
		}
		return prepare(machine, raw)
	}
	h.f.nodes["task.workspace.cancel"] = func(_ string, raw json.RawMessage) (any, error) {
		var req taskworkspace.Request
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		r, ok := h.physical[req.OperationID]
		if !ok {
			return taskworkspace.Record{Error: taskworkspace.Failure("not_found", "cancel", req.OperationID, "", "")}, nil
		}
		r.State, r.Error = "cancelled", nil
		cancelled = append(cancelled, req.OperationID)
		return *r, nil
	}
	return h, &cancelled
}

func redispatchTodo(t *testing.T, h *containerTestHarness) string {
	t.Helper()
	todo, err := h.s.createTaskTodoWithRepositories(context.Background(), "todo_redispatch", "Redispatch", "notes", "chat-a", "", "", "", []string{"repo_web"})
	if err != nil {
		t.Fatal(err)
	}
	return todo.ID
}

// planRedispatch saves the naming plan of op; rules, when given, first change the to-do's branch template so the
// new plan's input differs from the earlier one's.
func planRedispatch(t *testing.T, h *containerTestHarness, id, op string, rules json.RawMessage) {
	t.Helper()
	ctx := context.Background()
	if rules != nil {
		st := h.st.(workspaceNamingStore)
		rec, err := st.TodoWorkspaceRules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetTodoWorkspaceRules(ctx, id, rec.Revision, rules); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.s.ensureBackendWorkspacePlan(ctx, id, namingRequest{OperationID: op, MachineID: "box", Layout: repository.LayoutRoot,
		SelectedRepoIDs: []string{"repo_web"}}); err != nil {
		t.Fatal(op, err)
	}
}

var renamedBranch = json.RawMessage(`{"branch_template":"chore/{task-id}"}`)

// A re-dispatch after a failed preparation used to fail with operation_conflict
// until someone cancelled the failed operation by hand.
func TestPrepareBackendWorkspaceRetiresFailedHeadOnRedispatch(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		t.Run(store, func(t *testing.T) {
			var st workspaceFixtureStore = newContainerWorkspaceMemStore()
			if store == "postgres" {
				database, err := db.Open(t.Context(), newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(database.Close)
				st = repositorystore.New(database)
			}
			h, cancelled := redispatchHarnessOn(t, st, "op_first")
			retireFailedHead(t, h, cancelled)
		})
	}
}

func retireFailedHead(t *testing.T, h *containerTestHarness, cancelled *[]string) {
	ctx := context.Background()
	id := redispatchTodo(t, h)
	planRedispatch(t, h, id, "op_first", nil)
	first, err := h.s.PrepareBackendWorkspace(ctx, id, "op_first")
	if err != nil || first.State != "failed" || first.Error == nil || first.Error.Code != "git_layout_mismatch" {
		t.Fatalf("first prepare = %+v, %v; want failed", first, err)
	}
	planRedispatch(t, h, id, "op_second", renamedBranch)
	second, err := h.s.PrepareBackendWorkspace(ctx, id, "op_second")
	if err != nil || second.State != "ready" || second.Error != nil {
		t.Fatalf("re-dispatch = %+v, %v; want ready", second, err)
	}
	if len(*cancelled) != 1 || (*cancelled)[0] != "op_first" {
		t.Fatalf("Node cancellations = %v, want the failed operation", *cancelled)
	}
	if h.lastPrepare.PreviousOperationID != "op_first" || second.WorkspaceID != first.WorkspaceID {
		t.Fatalf("new operation did not take over the failed one: previous %q, workspace %q vs %q",
			h.lastPrepare.PreviousOperationID, second.WorkspaceID, first.WorkspaceID)
	}
	old, err := h.st.(taskWorkspaceStore).TaskWorkspace(ctx, id, "op_first")
	if err != nil || old == nil || old.State != "cancelled" {
		t.Fatalf("failed operation = %+v, %v; want cancelled", old, err)
	}
}

// A new operation with the same input retries the failed one rather than cancelling it.
func TestPrepareBackendWorkspaceRetriesFailedHeadWithSameInput(t *testing.T) {
	h, cancelled := redispatchHarness(t, "op_first")
	ctx := context.Background()
	id := redispatchTodo(t, h)
	planRedispatch(t, h, id, "op_first", nil)
	if first, err := h.s.PrepareBackendWorkspace(ctx, id, "op_first"); err != nil || first.State != "failed" {
		t.Fatalf("first prepare = %+v, %v; want failed", first, err)
	}
	planRedispatch(t, h, id, "op_same", nil)
	again, err := h.s.PrepareBackendWorkspace(ctx, id, "op_same")
	if err != nil || again.OperationID != "op_first" {
		t.Fatalf("same-input dispatch = %+v, %v; want the failed operation retried", again, err)
	}
	if len(*cancelled) != 0 {
		t.Fatalf("a same-input dispatch cancelled %v", *cancelled)
	}
}

// A failed operation that is still in use is never cancelled for a new one.
func TestPrepareBackendWorkspaceKeepsFailedHeadInUse(t *testing.T) {
	h, cancelled := redispatchHarness(t, "op_first")
	ctx := context.Background()
	id := redispatchTodo(t, h)
	planRedispatch(t, h, id, "op_first", nil)
	if first, err := h.s.PrepareBackendWorkspace(ctx, id, "op_first"); err != nil || first.State != "failed" {
		t.Fatalf("first prepare = %+v, %v; want failed", first, err)
	}
	planRedispatch(t, h, id, "op_second", renamedBranch)
	mem := h.st.(*containerWorkspaceMemStore)
	mem.wmu.Lock()
	mem.workspaces["op_first"].Uses = []string{"launch_example"}
	mem.wmu.Unlock()
	_, err := h.s.PrepareBackendWorkspace(ctx, id, "op_second")
	problem, ok := err.(*taskworkspace.Problem)
	if !ok || problem.Code != "operation_conflict" {
		t.Fatalf("re-dispatch error = %v, want operation_conflict", err)
	}
	if len(*cancelled) != 0 {
		t.Fatalf("an operation in use was cancelled: %v", *cancelled)
	}
}
