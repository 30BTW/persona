package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type reworkWorkspaceHub struct {
	*workspaceStartHub
	releaseMu     sync.Mutex
	releaseLive   bool
	releaseCalls  int
	releasedUses  []string
	observedOwner string
}

func (h *reworkWorkspaceHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == taskworkspace.MethodPrefix+"release" {
		var req taskworkspace.Request
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &req)
		h.releaseMu.Lock()
		h.releaseCalls++
		live := h.releaseLive
		owner := h.observedOwner
		h.releaseMu.Unlock()
		h.wsMu.Lock()
		rec := h.physical[req.OperationID]
		if rec == nil {
			h.wsMu.Unlock()
			return json.Marshal(taskworkspace.Record{Error: taskworkspace.Failure("not_found", "release", req.OperationID, "", "")})
		}
		if live {
			out := *rec
			out.Error = taskworkspace.FailureReason("worktree_in_use", "release", req.OperationID, "", rec.Plan.RootPath,
				fmt.Errorf("agent %s still holds workspace %s", owner, rec.Plan.RootPath))
			h.wsMu.Unlock()
			return json.Marshal(out)
		}
		rec.Launch = nil
		var kept []string
		for _, u := range rec.Uses {
			if u != req.UseID {
				kept = append(kept, u)
			}
		}
		rec.Uses = kept
		out := *rec
		h.wsMu.Unlock()
		h.releaseMu.Lock()
		h.releasedUses = append(h.releasedUses, req.UseID)
		h.releaseMu.Unlock()
		return json.Marshal(out)
	}
	return h.workspaceStartHub.DeviceCall(ctx, p)
}

// Regression for #46158:
//   - Reworking/retrying a task on its existing managed worktree after the prior
//     Codex implementer stopped must cleanly release the stopped launch lease
//     and start the fresh agent on the same worktree.
//   - If the prior agent is genuinely still holding the workspace, release MUST
//     strictly refuse with task_workspace_worktree_in_use naming the agent,
//     operation ID, and workspace path.
//   - If a different active task holds the same worktree, admission MUST stay
//     blocked with task_workspace_worktree_in_use naming the occupying task.
func TestManagedWorkspaceReworkReleaseAndSafetyBoundaries(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const (
		homeDir      = "/home/me"
		repoRoot     = homeDir + "/code/app"
		priorSession = "01a2bbe9-30c8-7b41-b420-f5206d8896b7"
		todoID       = "todo_ea038e7951b00201"
		opID         = "op_7b22f5c8ab779294bcbc7daf"
		oldUseID     = "launch_impl_stage_0"
		planID       = "plan_rework_46158"
	)

	source := workspacenaming.Source{
		Manager:    "assistant",
		TodoID:     todoID,
		MachineID:  "box",
		Title:      "Rework task on managed worktree",
		PlannedAt:  time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC),
		Timezone:   "UTC",
		Rules:      workspacenaming.Defaults(),
		Layout:     repositorywire.LayoutRoot,
		TaskBranch: "fix/46158-rework",
		Repositories: repositorywire.PreparationSnapshot{
			SchemaVersion: 1,
			Manager:       "assistant",
			TodoID:        todoID,
			Repositories: []repositorywire.PreparationRepository{{
				RepoID:         "local",
				DirectoryAlias: "app",
				RequestedRef:   repositorywire.RequestedRef{Kind: "branch", Value: "main"},
				Local:          &repositorywire.LocalCheckout{CommonDir: repoRoot + "/.git", Commit: strings.Repeat("a", 40)},
			}},
		},
	}
	preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: homeDir})
	if preview.Plan == nil {
		t.Fatalf("resolve naming plan: %+v", preview)
	}
	plan := *preview.Plan
	worktreePath := plan.RootPath

	now := time.Now().UTC()
	failedAt := now.Add(-30 * time.Second)
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: todoID, Title: "Rework task on managed worktree", Origin: "conv1", ItemType: db.ItemTypeTask,
		PlanID: planID, CreatedAt: now.Add(-2 * time.Minute), UpdatedAt: failedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveWorkspaceNamingPlan(ctx, todoID, opID, 0, plan); err != nil {
		t.Fatal(err)
	}
	beganRec, err := store.BeginTaskWorkspace(ctx, todoID, opID, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	readyRec := taskworkspace.Record{
		SchemaVersion: 1, WorkspaceID: beganRec.WorkspaceID, OperationID: opID, NodeOperationID: opID,
		Plan: plan, InputDigest: taskworkspace.InputKey(plan), State: "ready",
		Uses:   []string{oldUseID},
		Launch: &taskworkspace.Launch{UseID: oldUseID, SessionID: priorSession, TaskDispatch: true},
		Repositories: []taskworkspace.Instance{{
			RepoID: "local", Input: plan.Source.Repositories.Repositories[0], Origin: repositorywire.WorkspaceOriginManaged,
			RelativePath: ".", Path: worktreePath, CommonDir: repoRoot + "/.git",
			TaskBranch: "fix/46158-rework", ResolvedRef: "refs/heads/main", ResolvedCommit: strings.Repeat("a", 40), State: "ready",
		}},
	}
	savedRec, err := store.SaveTaskWorkspaceResult(ctx, todoID, opID, beganRec.Revision, readyRec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MutateTaskWorkspace(ctx, todoID, opID, savedRec.Revision, "acquire", oldUseID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.FailTodo(ctx, todoID, "rework retry trigger", failedAt); err != nil {
		t.Fatal(err)
	}
	planTasks, err := json.Marshal([]map[string]any{{
		"title":     "Rework task on managed worktree",
		"goal":      "Apply review changes on existing worktree",
		"role":      "worker",
		"machine":   "box",
		"cwd":       worktreePath,
		"prompt":    "Apply rework changes",
		"done_when": []string{"Tests pass"},
		"todo_id":   todoID,
		"workspace": map[string]any{"new": map[string]any{"branch": "fix/46158-rework"}},
		"workspace_resolved": map[string]any{
			"machine":      "box",
			"path":         worktreePath,
			"branch":       "fix/46158-rework",
			"operation_id": opID,
		},
		"error": "rework retry trigger",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: planID, Conversation: "conv1", State: "started", Tasks: planTasks, CreatedAt: failedAt, UpdatedAt: failedAt,
	}); err != nil {
		t.Fatal(err)
	}

	hub := &reworkWorkspaceHub{
		workspaceStartHub: newWorkspaceStartHub(homeDir, repoRoot),
		releaseLive:       true,
		observedOwner:     priorSession,
	}
	physicalCopy := readyRec
	hub.physical[opID] = &physicalCopy

	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s.Close()

	// 1. Negative boundary: while the prior agent is genuinely still live/holding the
	// worktree, retry MUST fail closed with task_workspace_worktree_in_use naming
	// the agent, operation ID, and workspace path.
	code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/retry", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("POST retry (live prior agent) = %d: %s", code, body)
	}
	var liveErr string
	waitWorkspaceCond(t, "retry refused while prior agent still holds worktree", func() bool {
		td, gerr := database.GetTodo(ctx, todoID)
		if gerr == nil && td.DoneAt != nil && strings.Contains(td.StartError, "task_workspace_worktree_in_use") {
			liveErr = td.StartError
			return true
		}
		return false
	})
	for _, want := range []string{"task_workspace_worktree_in_use", priorSession, opID, worktreePath} {
		if !strings.Contains(liveErr, want) {
			t.Fatalf("live-holder StartError = %q, missing %q", liveErr, want)
		}
	}

	// 2. Positive boundary: once the prior Codex agent has stopped and node release
	// succeeds, retry cleanly releases the stopped launch lease and starts the fresh
	// rework agent on the original worktree.
	hub.releaseMu.Lock()
	hub.releaseLive = false
	hub.releaseMu.Unlock()

	code, body = resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/retry", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("POST retry (stopped prior agent) = %d: %s", code, body)
	}
	waitWorkspaceCond(t, "rework agent started on original worktree after releasing stopped launch", func() bool {
		_, startErr, _, agents, ok := findTodoByTitle(t, s, "Rework task on managed worktree")
		if ok && startErr != "" && !strings.Contains(startErr, "rework retry trigger") {
			t.Fatalf("rework retry failed after prior agent stopped: %s", startErr)
		}
		return ok && len(agents) == 1
	})
	hub.releaseMu.Lock()
	releasedUses := append([]string(nil), hub.releasedUses...)
	hub.releaseMu.Unlock()
	if len(releasedUses) == 0 || releasedUses[len(releasedUses)-1] != oldUseID {
		t.Fatalf("expected stopped use %q to be released, got %v", oldUseID, releasedUses)
	}

	// 3. Negative boundary: a DIFFERENT task occupying the same worktree MUST still
	// strictly block admission with task_workspace_worktree_in_use.
	const otherTodoID = "todo_other_holder"
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: otherTodoID, Title: "Other active task holding worktree", Origin: "conv1", ItemType: db.ItemTypeTask,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkTodoAgentWithSource(ctx, otherTodoID, "box", "sess-other-live", "Other worker", worktreePath, "codex", "", "manual", "", now); err != nil {
		t.Fatal(err)
	}
	hub.resumeFakeHub.mu.Lock()
	hub.resumeFakeHub.sessions["box"] = append(hub.resumeFakeHub.sessions["box"], proto.Session{
		SessionID: "sess-other-live", MachineID: "box", Agent: "codex", Cwd: worktreePath, Status: proto.StatusWorking, UpdatedAt: now,
	})
	hub.resumeFakeHub.mu.Unlock()

	if _, err := database.FailTodo(ctx, todoID, "conflict check trigger", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	code, body = resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/retry", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("POST retry (other task holder) = %d: %s", code, body)
	}
	var otherErr string
	waitWorkspaceCond(t, "retry blocked when another task holds worktree", func() bool {
		td, gerr := database.GetTodo(ctx, todoID)
		if gerr == nil && td.DoneAt != nil && strings.Contains(td.StartError, otherTodoID) {
			otherErr = td.StartError
			return true
		}
		return false
	})
	for _, want := range []string{"task_workspace_worktree_in_use", otherTodoID, "Other active task holding worktree", worktreePath} {
		if !strings.Contains(otherErr, want) {
			t.Fatalf("other-task conflict StartError = %q, missing %q", otherErr, want)
		}
	}
}
