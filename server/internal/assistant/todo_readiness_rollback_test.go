//go:build !assistant_shard || assistant_todo

package assistant

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTodoLegacyPrerequisiteSurvivesLabsRollbackPostgres(t *testing.T) {
	ctx := t.Context()
	st := todoTestDB(t)
	s, _ := newQuietServiceTimed(t, st, heldSuperviseTimings())
	s.briefsOptional = true
	setTodosV2Enabled(t, s, false)
	root := createRequestAndPiece(t, s, "", "Rollout", "", "", nil)
	prereq := createRequestAndPiece(t, s, "", "Implementation", "", root.ID, nil)
	const waitPR = "https://github.com/example/app/pull/104"
	item := createRequestAndPiece(t, s, "conv1", "Publish", "", root.ID, []string{prereq.ID})
	setBlockersTodosV2Flag(t, s, true, false)
	if _, err := s.AddTodoBlocker(ctx, item.ID, todoBlockerKindPRMerged, waitPR, ""); err != nil {
		t.Fatal(err)
	}
	planArgs, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"todo_id": item.ID, "title": item.Title, "prompt": "Publish the build",
		"role": "worker", "readonly": true, "machine": "server", "cwd": "/work/app",
	}}})
	if _, err := s.toolTaskPlanFrom(ctx, "server", "conv1", planArgs); err != nil {
		t.Fatal(err)
	}
	plans, err := s.conversationPlans(ctx, "conv1")
	if err != nil || len(plans) != 1 {
		t.Fatalf("expected the saved plan, got %v, err=%v", plans, err)
	}
	plan := plans[0]
	if plan.State != planStarted {
		plan, err = s.startPlan(ownerStart(ctx), plan.ID, nil, false)
		if err != nil {
			t.Fatal(err)
		}
	}
	if task := plan.Tasks[0]; task.Error != "" || task.TodoID != item.ID || task.Queue == nil {
		t.Fatalf("expected the approved start to wait on the existing bindings, got %+v", task)
	}
	setBlockersTodosV2Flag(t, s, false, true)
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	restarted := newServiceOn(t, f, st)
	superviseTimed(t, restarted, heldSuperviseTimings())
	if restarted.settings(ctx).todosV2On() {
		t.Fatal("restarted manager did not load the saved Labs opt-out")
	}
	if err := restarted.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	persisted, err := restarted.loadPlan(ctx, plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	task := persisted.Tasks[0]
	if sum, err := restarted.reconcileTodoBlockersForPR(ctx, TodoPRStatus{URL: waitPR, State: "merged", CheckedAt: time.Now()}); err != nil || len(sum.ResolvedIDs) != 1 {
		t.Fatalf("approved PR wait did not reconcile with Labs off: %+v, err=%v", sum, err)
	}
	if err := restarted.checkTodoStartReadiness(ctx, task); err == nil || len(f.started()) != 0 {
		t.Fatal("clearing the PR wait released the still-open prerequisite")
	}
	const pr = "https://github.com/example/app/pull/103"
	restarted.setTaskStage(ctx, prereq.ID, "review", pr)
	if err := restarted.checkTodoStartReadiness(ctx, task); err == nil {
		t.Fatal("stage context released the persisted prerequisite with Labs off")
	}
	if err := restarted.applyPRStatus(ctx, todoNow(restarted, prereq.ID), TodoPRStatus{URL: pr, State: "merged", CheckedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.ReconcileTodoBlockers(ctx, prereq.ID); err != nil {
		t.Fatalf("expected the prerequisite to clear on observed merge with Labs off: %v", err)
	}
	waitForCondition(t, 3*time.Second, "approved start after both persisted waits clear", func() bool { return len(f.started()) == 1 })
	setBlockersTodosV2Flag(t, restarted, true, false)
	rows, err := st.ListTodoBlockersByTodo(ctx, item.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("persisted blocker rows after re-enabling Labs: %+v, %v", rows, err)
	}
	for _, row := range rows {
		if row.State != db.TodoBlockerStateSatisfied {
			t.Fatalf("unexpected persisted blocker after re-enabling Labs: %+v", row)
		}
	}
}
