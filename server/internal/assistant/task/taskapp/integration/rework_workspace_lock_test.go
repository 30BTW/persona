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
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// reworkOp records one workspace operation the node received, in order.
type reworkOp struct {
	Method string
	OpID   string
	UseID  string
	At     time.Time
}

type reworkWorkspaceHub struct {
	*workspaceStartHub
	releaseMu     sync.Mutex
	releaseLive   bool
	releaseCalls  int
	releasedUses  []string
	observedOwner string
	opsMu         sync.Mutex
	ops           []reworkOp
}

func (h *reworkWorkspaceHub) recordOp(method, opID, useID string) {
	h.opsMu.Lock()
	defer h.opsMu.Unlock()
	h.ops = append(h.ops, reworkOp{Method: method, OpID: opID, UseID: useID, At: time.Now().UTC()})
}

func (h *reworkWorkspaceHub) operations() []reworkOp {
	h.opsMu.Lock()
	defer h.opsMu.Unlock()
	return append([]reworkOp(nil), h.ops...)
}

func (h *reworkWorkspaceHub) starts() int {
	h.wsMu.Lock()
	defer h.wsMu.Unlock()
	return len(h.backendStarts)
}

func (h *reworkWorkspaceHub) setReleaseLive(live bool) {
	h.releaseMu.Lock()
	h.releaseLive = live
	h.releaseMu.Unlock()
}

func (h *reworkWorkspaceHub) releaseCount() int {
	h.releaseMu.Lock()
	defer h.releaseMu.Unlock()
	return h.releaseCalls
}

func (h *reworkWorkspaceHub) releasedUsesList() []string {
	h.releaseMu.Lock()
	defer h.releaseMu.Unlock()
	return append([]string(nil), h.releasedUses...)
}

func (h *reworkWorkspaceHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case taskworkspace.MethodPrefix + "inspect", taskworkspace.MethodPrefix + "acquire", taskworkspace.MethodPrefix + "release":
		var req taskworkspace.Request
		_ = json.Unmarshal(p.Params, &req)
		h.recordOp(strings.TrimPrefix(p.Method, taskworkspace.MethodPrefix), req.OperationID, req.UseID)
		if p.Method == taskworkspace.MethodPrefix+"release" {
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
	case assistant.DeviceSessionStart, devicewire.MethodStartBackendSession:
		h.recordOp("start", "", "")
	}
	return h.workspaceStartHub.DeviceCall(ctx, p)
}

// reworkEnv is the shared database, naming plan, workspace record and service for one rework subtest.
type reworkEnv struct {
	t            *testing.T
	ctx          context.Context
	database     *db.DB
	store        *repositorystore.Store
	s            *assistant.Service
	hub          *reworkWorkspaceHub
	todoID       string
	planID       string
	opID         string
	oldUseID     string
	worktreePath string
	priorSession string
	otherTodoID  string
	otherSession string
}

const (
	reworkHomeDir   = "/home/me"
	reworkRepoRoot  = reworkHomeDir + "/code/app"
	reworkTodoID    = "todo_ea038e7951b00201"
	reworkOpID      = "op_7b22f5c8ab779294bcbc7daf"
	reworkOldUseID  = "launch_impl_stage_0"
	reworkPlanID    = "plan_rework_46158"
	reworkSession   = "01a2bbe9-30c8-7b41-b420-f5206d8896b7"
	reworkOtherID   = "todo_other_holder"
	reworkOtherSess = "sess-other-live"
)

func newReworkEnv(t *testing.T, otherActiveTask bool) *reworkEnv {
	t.Helper()
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}

	repoSnapshot, err := repositorywire.LocalSnapshot("assistant", reworkTodoID, repositorywire.PreparationRepository{
		RepoID:         "local",
		DirectoryAlias: "app",
		RequestedRef:   repositorywire.RequestedRef{Kind: "branch", Value: "main"},
		Local:          &repositorywire.LocalCheckout{CommonDir: reworkRepoRoot + "/.git", Commit: strings.Repeat("a", 40)},
	})
	if err != nil {
		t.Fatalf("repository snapshot: %v", err)
	}
	source := workspacenaming.Source{
		Manager:      "assistant",
		TodoID:       reworkTodoID,
		MachineID:    "box",
		Title:        "Rework task on managed worktree",
		PlannedAt:    time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC),
		Timezone:     "UTC",
		Rules:        workspacenaming.Defaults(),
		Layout:       repositorywire.LayoutRoot,
		TaskBranch:   "fix/46158-rework",
		Repositories: repoSnapshot,
	}
	preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: reworkHomeDir})
	if preview.Plan == nil {
		t.Fatalf("resolve naming plan: %+v", preview)
	}
	plan := *preview.Plan
	worktreePath := plan.RootPath

	now := time.Now().UTC()
	failedAt := now.Add(-30 * time.Second)
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: reworkTodoID, Title: "Rework task on managed worktree", Origin: "conv1", ItemType: db.ItemTypeTask,
		PlanID: reworkPlanID, CreatedAt: now.Add(-2 * time.Minute), UpdatedAt: failedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveWorkspaceNamingPlan(ctx, reworkTodoID, reworkOpID, 0, plan); err != nil {
		t.Fatal(err)
	}
	beganRec, err := store.BeginTaskWorkspace(ctx, reworkTodoID, reworkOpID, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	readyRec := taskworkspace.Record{
		SchemaVersion: 1, WorkspaceID: beganRec.WorkspaceID, OperationID: reworkOpID, NodeOperationID: reworkOpID,
		Plan: plan, InputDigest: taskworkspace.InputKey(plan), State: "ready",
		Uses:   []string{reworkOldUseID},
		Launch: &taskworkspace.Launch{UseID: reworkOldUseID, SessionID: reworkSession, TaskDispatch: true},
		Repositories: []taskworkspace.Instance{{
			RepoID: "local", Input: plan.Source.Repositories.Repositories[0], Origin: repositorywire.WorkspaceOriginManaged,
			RelativePath: ".", Path: worktreePath, CommonDir: reworkRepoRoot + "/.git",
			TaskBranch: "fix/46158-rework", ResolvedRef: "refs/heads/main", ResolvedCommit: strings.Repeat("a", 40), State: "ready",
		}},
	}
	savedRec, err := store.SaveTaskWorkspaceResult(ctx, reworkTodoID, reworkOpID, beganRec.Revision, readyRec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MutateTaskWorkspace(ctx, reworkTodoID, reworkOpID, savedRec.Revision, "acquire", reworkOldUseID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.FailTodo(ctx, reworkTodoID, "rework retry trigger", failedAt); err != nil {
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
		"todo_id":   reworkTodoID,
		"workspace": map[string]any{"new": map[string]any{"branch": "fix/46158-rework"}},
		"workspace_resolved": map[string]any{
			"machine":      "box",
			"path":         worktreePath,
			"branch":       "fix/46158-rework",
			"operation_id": reworkOpID,
		},
		"error": "rework retry trigger",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: reworkPlanID, Conversation: "conv1", State: "started", Tasks: planTasks, CreatedAt: failedAt, UpdatedAt: failedAt,
	}); err != nil {
		t.Fatal(err)
	}

	hub := &reworkWorkspaceHub{
		workspaceStartHub: newWorkspaceStartHub(reworkHomeDir, reworkRepoRoot),
		releaseLive:       true,
		observedOwner:     reworkSession,
	}
	physicalCopy := readyRec
	hub.physical[reworkOpID] = &physicalCopy

	env := &reworkEnv{
		t: t, ctx: ctx, database: database, store: store, hub: hub,
		todoID: reworkTodoID, planID: reworkPlanID, opID: reworkOpID, oldUseID: reworkOldUseID,
		worktreePath: worktreePath, priorSession: reworkSession,
		otherTodoID: reworkOtherID, otherSession: reworkOtherSess,
	}

	if otherActiveTask {
		// The other task and its live session must exist before the service loads its state.
		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: reworkOtherID, Title: "Other active task holding worktree", Origin: "conv1", ItemType: db.ItemTypeTask,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LinkTodoAgentWithSource(ctx, reworkOtherID, "box", reworkOtherSess, "Other worker", worktreePath, "codex", "", "manual", "", now); err != nil {
			t.Fatal(err)
		}
		hub.resumeFakeHub.mu.Lock()
		hub.resumeFakeHub.sessions["box"] = append(hub.resumeFakeHub.sessions["box"], proto.Session{
			SessionID: reworkOtherSess, MachineID: "box", Agent: "codex", Cwd: worktreePath,
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
		})
		hub.resumeFakeHub.mu.Unlock()
	}

	env.s = newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	t.Cleanup(env.s.Close)
	return env
}

func (e *reworkEnv) retry() (int, string) {
	code, body := resumeHTTPJSON(e.t, e.s, http.MethodPost, "/api/v1/todos/"+e.todoID+"/retry", map[string]any{})
	return code, string(body)
}

func (e *reworkEnv) waitFor(desc string, cond func() bool) {
	e.t.Helper()
	waitWorkspaceCond(e.t, desc, cond)
}

func (e *reworkEnv) todoAgents() int {
	_, _, _, agents, ok := findTodoByTitle(e.t, e.s, "Rework task on managed worktree")
	if !ok {
		return 0
	}
	return len(agents)
}

func (e *reworkEnv) startError() string {
	_, startErr, _, _, ok := findTodoByTitle(e.t, e.s, "Rework task on managed worktree")
	if !ok {
		return "todo missing"
	}
	return startErr
}

// TestManagedWorkspaceReworkReleaseAndSafetyBoundaries: independent workspace states and the continuous-click path.
func TestManagedWorkspaceReworkReleaseAndSafetyBoundaries(t *testing.T) {
	t.Run("live_prior_refuses_release_and_starts_nothing", func(t *testing.T) {
		e := newReworkEnv(t, false)
		code, body := e.retry()
		if code != http.StatusOK {
			t.Fatalf("POST retry = %d: %s", code, body)
		}
		e.waitFor("live prior agent refused release", func() bool {
			td, err := e.database.GetTodo(e.ctx, e.todoID)
			return err == nil && td.DoneAt != nil && strings.Contains(td.StartError, "task_workspace_worktree_in_use")
		})
		errText := e.startError()
		for _, want := range []string{"task_workspace_worktree_in_use", e.priorSession, e.opID, e.worktreePath} {
			if !strings.Contains(errText, want) {
				t.Fatalf("live-holder StartError %q missing %q", errText, want)
			}
		}
		if calls := e.hub.releaseCount(); calls != 1 {
			t.Fatalf("release calls = %d, want exactly one", calls)
		}
		if starts := e.hub.starts(); starts != 0 {
			t.Fatalf("live holder allowed %d agent starts", starts)
		}
		e.hub.wsMu.Lock()
		rec := e.hub.physical[e.opID]
		launch := rec.Launch
		uses := append([]string(nil), rec.Uses...)
		e.hub.wsMu.Unlock()
		if launch == nil || launch.SessionID != e.priorSession {
			t.Fatalf("the original launch record changed: %+v", launch)
		}
		if len(uses) != 1 || uses[0] != e.oldUseID {
			t.Fatalf("the original use %q was not preserved, got %v", e.oldUseID, uses)
		}
	})

	t.Run("stopped_prior_releases_once_and_starts_one_agent", func(t *testing.T) {
		e := newReworkEnv(t, false)
		e.hub.setReleaseLive(false)
		startsBefore := e.hub.starts()
		code, body := e.retry()
		if code != http.StatusOK {
			t.Fatalf("POST retry = %d: %s", code, body)
		}
		e.waitFor("stopped prior released and a new agent started", func() bool {
			return e.hub.releaseCount() == 1 &&
				len(e.hub.releasedUsesList()) == 1 &&
				e.hub.releasedUsesList()[0] == e.oldUseID &&
				e.hub.starts() > startsBefore
		})
		// The async start finishes and clears the first attempt's error.
		e.waitFor("the retry task is linked with its error cleared", func() bool {
			return e.todoAgents() == 1 && e.startError() == ""
		})
		ops := e.hub.operations()
		var methods []string
		var sawOldRelease, sawAcquire, sawStart bool
		for _, op := range ops {
			methods = append(methods, op.Method)
			if op.Method == "release" && op.UseID == e.oldUseID {
				sawOldRelease = true
			}
			if op.Method == "acquire" {
				sawAcquire = true
			}
			if op.Method == "start" {
				sawStart = true
			}
		}
		if !sawOldRelease || !sawAcquire || !sawStart {
			t.Fatalf("operation sequence %v must include release(old use), acquire and start", methods)
		}
		if starts := e.hub.starts() - startsBefore; starts != 1 {
			t.Fatalf("new agent starts = %d, want exactly one", starts)
		}
		if got := e.hub.releasedUsesList(); len(got) != 1 || got[0] != e.oldUseID {
			t.Fatalf("released uses = %v, want exactly [%s]", got, e.oldUseID)
		}
	})

	t.Run("other_active_task_blocks_without_releasing_its_use", func(t *testing.T) {
		e := newReworkEnv(t, true)
		code, body := e.retry()
		if code != http.StatusOK {
			t.Fatalf("POST retry = %d: %s", code, body)
		}
		e.waitFor("other active task blocks admission", func() bool {
			td, err := e.database.GetTodo(e.ctx, e.todoID)
			return err == nil && td.DoneAt != nil && strings.Contains(td.StartError, e.otherTodoID)
		})
		errText := e.startError()
		for _, want := range []string{"task_workspace_worktree_in_use", e.otherTodoID, "Other active task holding worktree", e.worktreePath} {
			if !strings.Contains(errText, want) {
				t.Fatalf("other-task StartError %q missing %q", errText, want)
			}
		}
		if starts := e.hub.starts(); starts != 0 {
			t.Fatalf("other occupant allowed %d starts", starts)
		}
		if got := e.hub.releasedUsesList(); len(got) != 0 {
			t.Fatalf("another task's use was released: %v", got)
		}
	})

	t.Run("continuous_click_records_both_attempts", func(t *testing.T) {
		e := newReworkEnv(t, false)
		code, firstBody := e.retry()
		if code != http.StatusOK {
			t.Fatalf("first POST = %d: %s", code, firstBody)
		}
		e.waitFor("first click failure persisted", func() bool {
			td, err := e.database.GetTodo(e.ctx, e.todoID)
			return err == nil && strings.Contains(td.StartError, "worktree_in_use")
		})
		first, err := e.database.GetTodo(e.ctx, e.todoID)
		if err != nil {
			t.Fatal(err)
		}
		firstVersion := first.UpdatedAt

		e.hub.setReleaseLive(false)
		startsBefore := e.hub.starts()
		type click struct {
			code int
			body string
		}
		var clicks []click
		if !pollUntil(10*time.Second, func() bool {
			c, b := e.retry()
			clicks = append(clicks, click{c, b})
			return e.hub.releaseCount() >= 2 && e.hub.starts() > startsBefore
		}) {
			e.t.Fatalf("no second release/start after continuous clicks: ops=%+v clicks=%d",
				e.hub.operations(), len(clicks))
		}
		e.waitFor("second click cleared the stale error and linked one agent", func() bool {
			return e.todoAgents() == 1 && e.startError() == ""
		})
		second, err := e.database.GetTodo(e.ctx, e.todoID)
		if err != nil {
			t.Fatal(err)
		}
		if !second.UpdatedAt.After(firstVersion) {
			t.Fatalf("task version did not advance after the second attempt: %s vs %s", firstVersion, second.UpdatedAt)
		}
		released := e.hub.releasedUsesList()
		if len(released) != 1 || released[0] != e.oldUseID {
			t.Fatalf("expected one release of %s across both attempts, got %v", e.oldUseID, released)
		}
		ops := e.hub.operations()
		if len(ops) == 0 || ops[0].Method != "inspect" {
			t.Fatalf("expected inspect first, got %+v", ops)
		}
		if len(clicks) == 0 {
			t.Fatal("no second-click response recorded")
		}
	})
}
