//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestTaskCloseLoopCleansOnlyExpiredCleanWorkspaces(t *testing.T) {
	ctx := t.Context()
	database, err := db.Open(ctx, newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	h := newWorkspaceTestHarness(t, repositorystore.New(database))
	h.f.answerNode("task.workspace.capabilities", func(string, json.RawMessage) (any, error) {
		return taskworkspace.Capabilities{Capability: taskworkspace.Capability, Start: true, EmptyRepositories: true}, nil
	})
	now := time.Now().UTC()
	old, recent := now.Add(-8*24*time.Hour), now.Add(-time.Hour)
	cases := map[string]*time.Time{"clean": &old, "dirty": &old, "reopened": &old, "recent": &recent, "open": nil}
	for id := range cases {
		if err := database.CreateTodo(ctx, db.TodoRow{ID: id, Title: id, Origin: "chat", CreatedAt: old, UpdatedAt: old}); err != nil {
			t.Fatal(err)
		}
	}
	for id, done := range cases {
		op := "operation_" + id
		if err := h.s.managedWorkspace().EnsurePlan(ctx, id, namingRequest{OperationID: op, MachineID: "box", Layout: "container", SelectedRepoIDs: []string{}}.intent()); err != nil {
			t.Fatal(err)
		}
		if r, err := h.s.managedWorkspace().Prepare(ctx, id, op); err != nil || r.State != "ready" {
			t.Fatalf("prepare %s: %+v %v", id, r, err)
		}
		var saved string
		if err := database.QueryRow(ctx, "UPDATE todos SET done_at=$1 WHERE id=$2 RETURNING id", done, id).Scan(&saved); err != nil {
			t.Fatal(err)
		}
	}
	h.f.answerNode("task.workspace.inspect", func(_ string, raw json.RawMessage) (any, error) {
		var req taskworkspace.Request
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		r := *h.physical[req.OperationID]
		r.IdleChecked = req.CheckIdle
		switch req.Plan.Source.TodoID {
		case "dirty":
			r.Error = taskworkspace.Failure("worktree_dirty", "inspect", req.OperationID, "", req.Plan.RootPath)
		case "reopened":
			var id string
			if err := database.QueryRow(ctx, "UPDATE todos SET done_at=NULL WHERE id='reopened' RETURNING id").Scan(&id); err != nil {
				return nil, err
			}
		}
		return r, nil
	})
	calls := make(chan string, 16)
	h.f.answerNode("task.workspace.cleanup", func(_ string, raw json.RawMessage) (any, error) {
		var req taskworkspace.Request
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.Force || req.DeleteBranch {
			t.Error("automatic cleanup requested force or branch deletion")
		}
		calls <- req.Plan.Source.TodoID
		r := *h.physical[req.OperationID]
		r.State = "removed"
		r.Cleanup = &taskworkspace.CleanupResult{Removed: true}
		return r, nil
	})
	previous := taskCloseEvery
	taskCloseEvery = 5 * time.Millisecond
	defer func() { taskCloseEvery = previous }()
	loopCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	h.s.taskCloseLoop(loopCtx)
	close(calls)
	var cleaned []string
	for id := range calls {
		cleaned = append(cleaned, id)
	}
	if len(cleaned) != 1 || cleaned[0] != "clean" {
		t.Fatalf("cleanup calls = %v, want only expired clean workspace", cleaned)
	}
	for id := range cases {
		r, err := h.st.(managedworkspace.OperationStore).TaskWorkspace(ctx, id, "operation_"+id)
		if err != nil || (r.State == "removed") != (id == "clean") {
			t.Fatalf("workspace %s: %+v %v", id, r, err)
		}
	}
}
