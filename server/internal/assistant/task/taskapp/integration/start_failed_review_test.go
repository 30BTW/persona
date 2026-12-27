package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// Regression for #44936: an open initial start_failed task (DoneAt != nil, StartError != "", no prior
// agent round) must allow task_review(verdict="parked") (including covered_by_todo_id) and
// task_review(verdict="needs_user"), clearing its stale start_failed state so stuck escalation stops
// and the task card reflects waiting/needs_you rather than a red failed-start banner.
// Meanwhile rework on a never-started task and parked/needs_user on closed-for-good tasks remain rejected.
func TestInitialStartFailedReviewParkedAndNeedsUser(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":      "server",
		"main":            "conv1",
		"tasks_kernel":    true,
		"covered_by_task": true,
	}); err != nil {
		t.Fatal(err)
	}

	hub := newResumeFakeHub()
	hub.devices = []assistant.Device{
		{ID: "server", Name: "Server", Home: "/home/server", Online: true, Reachable: true},
		{ID: "box", Name: "Box", Home: "/home/me", Online: true, Reachable: true},
	}
	hub.setSessions("server", proto.Session{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant",
	})

	seedInitialFailed := func(id, title, origin, supervisor string) time.Time {
		t.Helper()
		failAt := now.Add(-10 * time.Minute)
		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: id, Title: title, Origin: origin, ItemType: db.ItemTypeTask,
			CreatedAt: failAt.Add(-time.Minute), UpdatedAt: failAt.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: id, Supervisor: supervisor, DoneWhen: []string{"Work delivered"},
			State: "", Reviews: json.RawMessage(`[]`), UpdatedAt: failAt.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.FailTodo(ctx, id, "task_workspace_worktree_in_use: Workspace /home/me/workspace/task-a on Box is occupied.", failAt); err != nil {
			t.Fatal(err)
		}
		return failAt
	}

	// Seed an active carrier task for covered_by_todo_id.
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: "todo_carrier", Title: "Carrier task on shared branch", Origin: "conv1", ItemType: db.ItemTypeTask,
		CreatedAt: now.Add(-15 * time.Minute), UpdatedAt: now.Add(-15 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkTodoAgentWithSource(ctx, "todo_carrier", "box", "sess-carrier", "Carrier worker", "/home/me/workspace/task-a", "codex", "", "manual", "", now.Add(-14*time.Minute)); err != nil {
		t.Fatal(err)
	}
	hub.setSessions("box",
		proto.Session{SessionID: "sess-carrier", MachineID: "box", Agent: "codex", Cwd: "/home/me/workspace/task-a", Status: proto.StatusWorking, UpdatedAt: now},
		proto.Session{SessionID: "sess-leader", MachineID: "box", Agent: "codex", Cwd: "/home/me/code/app", Status: proto.StatusIdle, UpdatedAt: now},
	)

	// Seed parent task for task_leader review subtest.
	if err := store.CreateTodo(ctx, db.TodoRow{
		ID: "todo_lead_parent", Title: "Leader parent", Origin: "conv1", ItemType: db.ItemTypeTask,
		CreatedAt: now.Add(-20 * time.Minute), UpdatedAt: now.Add(-20 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_lead_parent", Supervisor: "conv1", DoneWhen: []string{"Parent done"},
		State: "", Reviews: json.RawMessage(`[]`), UpdatedAt: now.Add(-20 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkTodoAgentWithSource(ctx, "todo_lead_parent", "box", "sess-leader", "Leader", "/home/me/code/app", "codex", "", "leader", "plan-lead", now.Add(-19*time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Seed failed-start and closed tasks.
	failCoveredAt := seedInitialFailed("todo_fail_covered", "Initial failed task covered by carrier", "conv1", "conv1")
	seedInitialFailed("todo_fail_parked", "Initial failed task parked on external event", "conv1", "conv1")
	seedInitialFailed("todo_fail_needs_user", "Initial failed task needing owner choice", "conv1", "conv1")
	seedInitialFailed("todo_fail_rework", "Initial failed task refusing rework", "conv1", "conv1")
	seedInitialFailed("todo_fail_leader", "Initial failed worker supervised by leader", "box/sess-leader", "box/sess-leader")

	// Seed a started task plan holding failed-start entries for todo_fail_covered, todo_fail_needs_user,
	// and todo_fail_rework so we can verify planPresentation clears stale failure fields once triaged.
	planTasksRaw, err := json.Marshal([]map[string]any{
		{
			"todo_id": "todo_fail_covered", "title": "Initial failed task covered by carrier",
			"machine": "box", "cwd": "/home/me/workspace/task-a",
			"error": "task_workspace_worktree_in_use: occupied", "error_code": "worktree_in_use",
			"error_args": map[string]string{"launcher": "codex"}, "retry_with": []string{"claude"},
			"workspace_error": map[string]any{"code": "worktree_in_use", "stage": "admission", "path": "/home/me/workspace/task-a"},
			"start":           map[string]any{"state": "failed", "attempt": 1},
		},
		{
			"todo_id": "todo_fail_needs_user", "title": "Initial failed task needing owner choice",
			"machine": "box", "cwd": "/home/me/workspace/task-b",
			"error": "task_workspace_worktree_in_use: occupied", "error_code": "worktree_in_use",
			"error_args": map[string]string{"launcher": "codex"}, "retry_with": []string{"claude"},
			"workspace_error": map[string]any{"code": "worktree_in_use", "stage": "admission", "path": "/home/me/workspace/task-b"},
			"start":           map[string]any{"state": "failed", "attempt": 1},
		},
		{
			"todo_id": "todo_fail_rework", "title": "Initial failed task refusing rework",
			"machine": "box", "cwd": "/home/me/workspace/task-c",
			"error": "task_workspace_worktree_in_use: occupied", "error_code": "worktree_in_use",
			"start": map[string]any{"state": "failed", "attempt": 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: "plan_failed_cards", Conversation: "conv1", State: "started",
		Tasks: planTasksRaw, CreatedAt: failCoveredAt, UpdatedAt: failCoveredAt,
	}); err != nil {
		t.Fatal(err)
	}

	// Seed follow-up start_failed tasks already at the rework cap so rework escalates to needs_user inside change(v).
	seedFollowUpAtCap := func(id, title, origin, supervisor, workerSess string) {
		t.Helper()
		round1At := now.Add(-30 * time.Minute)
		failAt := now.Add(-5 * time.Minute)
		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: id, Title: title, Origin: origin, ItemType: db.ItemTypeTask,
			CreatedAt: round1At.Add(-time.Minute), UpdatedAt: round1At.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: id, Supervisor: supervisor, DoneWhen: []string{"Work delivered"},
			State: "pending_review", Round: 3, Reviews: json.RawMessage(`[]`), UpdatedAt: round1At,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LinkTodoAgentWithSource(ctx, id, "box", workerSess, "Round 1 worker", "/home/me/code/app", "codex", "", "plan", "plan-r1", round1At); err != nil {
			t.Fatal(err)
		}
		if _, err := database.FailTodo(ctx, id, "readonly_unsupported: follow-up launch failed", failAt); err != nil {
			t.Fatal(err)
		}
	}
	seedFollowUpAtCap("todo_followup_cap_conv", "Follow-up failed at rework cap (conv)", "conv1", "conv1", "sess-fcap-conv")
	seedFollowUpAtCap("todo_followup_cap_leader", "Follow-up failed at rework cap (leader)", "box/sess-leader", "box/sess-leader", "sess-fcap-leader")
	hub.mu.Lock()
	hub.sessions["box"] = append(hub.sessions["box"],
		proto.Session{SessionID: "sess-fcap-conv", MachineID: "box", Agent: "codex", Cwd: "/home/me/code/app", Status: proto.StatusIdle, UpdatedAt: now},
		proto.Session{SessionID: "sess-fcap-leader", MachineID: "box", Agent: "codex", Cwd: "/home/me/code/app", Status: proto.StatusIdle, UpdatedAt: now},
	)
	hub.mu.Unlock()

	// Seed a stuck_watch incident for todo_fail_covered that would otherwise escalate after 30 minutes.
	staleWokeAt := failCoveredAt.Add(-35 * time.Minute)
	if err := store.PutSetting(ctx, "assistant.stuck_watch", map[string]any{
		"incidents": map[string]any{
			"todo_fail_covered": map[string]any{
				"key":        "failed@" + failCoveredAt.UTC().Format(time.RFC3339Nano) + "@" + failCoveredAt.UTC().Format(time.RFC3339Nano),
				"cause":      "failed",
				"supervisor": "conv1",
				"detail":     "start failed",
				"woke_at":    staleWokeAt,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Seed genuinely closed and cancelled tasks to confirm closedForGood() remains rejected.
	closedAt := now.Add(-5 * time.Minute)
	for _, row := range []db.TodoRow{
		{ID: "todo_closed_done", Title: "Accepted task", Origin: "conv1", ItemType: db.ItemTypeTask, CreatedAt: closedAt.Add(-time.Minute), UpdatedAt: closedAt, DoneAt: &closedAt, DoneBy: db.DoneByReview, DoneReason: "accepted"},
		{ID: "todo_closed_cancel", Title: "Cancelled task", Origin: "conv1", ItemType: db.ItemTypeTask, CreatedAt: closedAt.Add(-time.Minute), UpdatedAt: closedAt, DoneAt: &closedAt, DoneBy: db.DoneByCancelled, DoneReason: "cancelled"},
	} {
		if err := store.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: row.ID, Supervisor: "conv1", DoneWhen: []string{"Done"}, State: "accepted", Reviews: json.RawMessage(`[]`), UpdatedAt: closedAt,
		}); err != nil {
			t.Fatal(err)
		}
	}

	fleet := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: &settleIntegrationHub{resumeFakeHub: hub}}
	s := newService(assistant.Options{
		Hub:     hub,
		Devices: fleet,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s.Close()

	readDBState := func(id string) (lifecycle, execState, startErr, coveredBy, supState string, hasDoneAt bool) {
		t.Helper()
		var doneAt *time.Time
		if err := database.QueryRow(ctx, `SELECT COALESCE(t.lifecycle,''), COALESCE(t.execution_state,''), t.start_error, COALESCE(t.covered_by,''), COALESCE(s.state,''), t.done_at
			FROM todos t LEFT JOIN todo_supervision s ON s.todo_id = t.id WHERE t.id = $1`, id).
			Scan(&lifecycle, &execState, &startErr, &coveredBy, &supState, &doneAt); err != nil {
			t.Fatalf("query db state for %s: %v", id, err)
		}
		return lifecycle, execState, startErr, coveredBy, supState, doneAt != nil
	}

	readTaskDetail := func(id string) struct {
		Task struct {
			Phase        assistantwire.CoreTaskPhase `json:"phase"`
			DoneAt       string                      `json:"done_at"`
			Idle         *assistantwire.CoreTaskIdle `json:"idle"`
			StartError   string                      `json:"start_error"`
			StartFailure map[string]any              `json:"start_failure"`
			Wait         map[string]any              `json:"wait"`
			Ask          map[string]any              `json:"ask"`
		} `json:"task"`
	} {
		t.Helper()
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/tasks/"+id, nil)
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/tasks/%s = %d: %s", id, code, body)
		}
		var out struct {
			Task struct {
				Phase        assistantwire.CoreTaskPhase `json:"phase"`
				DoneAt       string                      `json:"done_at"`
				Idle         *assistantwire.CoreTaskIdle `json:"idle"`
				StartError   string                      `json:"start_error"`
				StartFailure map[string]any              `json:"start_failure"`
				Wait         map[string]any              `json:"wait"`
				Ask          map[string]any              `json:"ask"`
			} `json:"task"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode task detail %s: %v (%s)", id, err, body)
		}
		return out
	}

	t.Run("parked_with_covered_by_clears_start_failed_and_stops_stuck_escalation", func(t *testing.T) {
		before := readTaskDetail("todo_fail_covered")
		if before.Task.Phase != assistantwire.CoreTaskPhaseIdle || before.Task.Idle == nil || before.Task.Idle.Reason != assistantwire.CoreTaskIdleReasonStartFailed || before.Task.StartError == "" {
			t.Fatalf("precondition failed: detail = %+v", before.Task)
		}

		out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id":            "todo_fail_covered",
			"verdict":            "parked",
			"covered_by_todo_id": "todo_carrier",
			"reason":             "Carrier task already holds the worktree and carries the fix.",
		})
		if err != nil {
			t.Fatalf("task_review(parked, covered_by) failed: %v (%s)", err, out)
		}

		lifecycle, execState, startErr, coveredBy, supState, hasDoneAt := readDBState("todo_fail_covered")
		if lifecycle != "open" || execState != "waiting_external" || startErr != "" || hasDoneAt || coveredBy != "todo_carrier" || supState != "parked" {
			t.Fatalf("db state = lifecycle=%q exec=%q startErr=%q doneAt=%v coveredBy=%q sup=%q, want open/waiting_external/empty/false/todo_carrier/parked",
				lifecycle, execState, startErr, hasDoneAt, coveredBy, supState)
		}

		after := readTaskDetail("todo_fail_covered")
		if after.Task.Phase != assistantwire.CoreTaskPhaseWaiting || after.Task.Idle != nil || after.Task.DoneAt != "" || after.Task.StartError != "" || after.Task.StartFailure != nil {
			t.Fatalf("task detail after parked+covered_by = %+v, want waiting with cleared start_failed/start_error", after.Task)
		}

		// Verify GET /api/v1/todos reflects waiting and covered_by without stale start_error or done_at.
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
		}
		var todosResp struct {
			Todos []struct {
				ID         string                    `json:"id"`
				StartError string                    `json:"start_error"`
				DoneAt     *time.Time                `json:"done_at"`
				CoveredBy  string                    `json:"covered_by"`
				View       assistantwire.TodoSummary `json:"view"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(body, &todosResp); err != nil {
			t.Fatalf("decode /api/v1/todos: %v", err)
		}
		found := false
		for _, td := range todosResp.Todos {
			if td.ID != "todo_fail_covered" {
				continue
			}
			found = true
			if td.View.Phase != assistantwire.TodoPhaseWaiting || td.StartError != "" || td.DoneAt != nil || td.CoveredBy != "todo_carrier" {
				t.Fatalf("/api/v1/todos row = %+v, want waiting/no start_error/no done_at/covered_by=todo_carrier", td)
			}
		}
		if !found {
			t.Fatalf("todo_fail_covered missing from /api/v1/todos")
		}

		// Verify stuck_watch runs cleanly after a service restart, prunes the stale failed-start
		// incident from assistant.stuck_watch, and emits no stuck / stuck_escalated messages.
		sRestart := newService(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return store },
			Modules: []modapi.Module{},
			Logf:    safeTestLogf(t),
		})
		defer sRestart.Close()
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); sRestart.Run(runCtx) }()
		waitUntil(t, "stuck_watch sweep prunes parked failed-start incident", func() bool {
			var doc struct {
				Incidents map[string]json.RawMessage `json:"incidents"`
			}
			ok, err := store.Setting(ctx, "assistant.stuck_watch", &doc)
			return err == nil && ok && doc.Incidents["todo_fail_covered"] == nil
		})
		cancel()
		<-done

		hub.mu.Lock()
		defer hub.mu.Unlock()
		for _, m := range hub.sends {
			text, _ := m["text"].(string)
			if strings.Contains(text, "todo_fail_covered") && (strings.Contains(text, "signal=stuck") || strings.Contains(text, "stuck_escalated")) {
				t.Fatalf("unexpected stuck escalation after parking initial start_failed task: %s", text)
			}
		}
	})

	t.Run("parked_external_event_without_covered_by_clears_start_failed", func(t *testing.T) {
		out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id":    "todo_fail_parked",
			"verdict":    "parked",
			"reason":     "Waiting for the shared worktree lock to clear after upstream build.",
			"waiting_on": "external_event",
			"until":      now.Add(12 * time.Hour).Format(time.RFC3339),
			"evidence": map[string]any{
				"kind":       "external_event",
				"target":     "upstream-build-42",
				"url":        "https://example.com/builds/42",
				"wake":       "Check whether the build finished",
				"next_actor": "external",
			},
		})
		if err != nil {
			t.Fatalf("task_review(parked) failed: %v (%s)", err, out)
		}
		lifecycle, execState, startErr, _, supState, hasDoneAt := readDBState("todo_fail_parked")
		if lifecycle != "open" || execState != "waiting_external" || startErr != "" || hasDoneAt || supState != "parked" {
			t.Fatalf("db state = lifecycle=%q exec=%q startErr=%q doneAt=%v sup=%q", lifecycle, execState, startErr, hasDoneAt, supState)
		}
		after := readTaskDetail("todo_fail_parked")
		if after.Task.Phase != assistantwire.CoreTaskPhaseWaiting || after.Task.StartError != "" || after.Task.StartFailure != nil {
			t.Fatalf("task detail after ordinary park = %+v", after.Task)
		}
	})

	t.Run("needs_user_clears_start_failed_and_raises_decision_card", func(t *testing.T) {
		out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id":         "todo_fail_needs_user",
			"verdict":         "needs_user",
			"why_owner":       "priority",
			"prior_decision":  "none",
			"new_context":     "Another task already holds this worktree on the same branch after the initial launch failed.",
			"headline":        "Choose how to handle the colliding branch",
			"reason":          "Another task already holds this worktree on the same branch.",
			"recommend":       "Cancel duplicate",
			"cost_of_waiting": "The duplicate task stays idle until decided.",
			"options": []map[string]any{
				{"label": "Cancel duplicate", "leads_to": "Cancel this task and let the active task finish."},
				{"label": "Use a new branch", "leads_to": "Re-plan this task in a fresh worktree."},
			},
		})
		if err != nil {
			t.Fatalf("task_review(needs_user) failed: %v (%s)", err, out)
		}
		lifecycle, execState, startErr, _, supState, hasDoneAt := readDBState("todo_fail_needs_user")
		if lifecycle != "open" || execState != "waiting_owner" || startErr != "" || hasDoneAt || supState != "needs_user" {
			t.Fatalf("db state = lifecycle=%q exec=%q startErr=%q doneAt=%v sup=%q", lifecycle, execState, startErr, hasDoneAt, supState)
		}
		after := readTaskDetail("todo_fail_needs_user")
		if after.Task.Phase != assistantwire.CoreTaskPhaseNeedsYou || after.Task.Idle != nil || after.Task.DoneAt != "" || after.Task.StartError != "" || after.Task.StartFailure != nil || after.Task.Ask == nil {
			t.Fatalf("task detail after needs_user = %+v, want needs_you with ask and cleared start_failed", after.Task)
		}
	})

	t.Run("rework_on_initial_start_failed_remains_rejected", func(t *testing.T) {
		out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": "todo_fail_rework",
			"verdict": "rework",
			"note":    "Fix the remaining issue",
		})
		if err == nil || !strings.Contains(out, "is done already") {
			t.Fatalf("expected rework on initial start_failed to fail with 'is done already', got err=%v out=%q", err, out)
		}
		_, execState, startErr, _, _, hasDoneAt := readDBState("todo_fail_rework")
		if execState != "start_failed" || startErr == "" || !hasDoneAt {
			t.Fatalf("rework refusal mutated state: exec=%q startErr=%q doneAt=%v", execState, startErr, hasDoneAt)
		}
	})

	t.Run("closed_for_good_tasks_still_reject_parked_and_needs_user", func(t *testing.T) {
		for _, id := range []string{"todo_closed_done", "todo_closed_cancel"} {
			if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
				"todo_id":            id,
				"verdict":            "parked",
				"covered_by_todo_id": "todo_carrier",
				"reason":             "Should fail on closed task",
			}); err == nil || !strings.Contains(out, "is done already") {
				t.Fatalf("%s parked expected 'is done already', got err=%v out=%q", id, err, out)
			}
			if out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
				"todo_id":         id,
				"verdict":         "needs_user",
				"why_owner":       "priority",
				"prior_decision":  "none",
				"new_context":     "Checking that closed tasks still reject needs_user.",
				"headline":        "Pick one",
				"reason":          "Should fail on closed task",
				"recommend":       "Option A",
				"cost_of_waiting": "None",
				"options": []map[string]any{
					{"label": "Option A", "leads_to": "Do A"},
					{"label": "Option B", "leads_to": "Do B"},
				},
			}); err == nil || !strings.Contains(out, "is done already") {
				t.Fatalf("%s needs_user expected 'is done already', got err=%v out=%q", id, err, out)
			}
		}
	})

	t.Run("task_leader_allows_needs_user_and_rejects_rework_on_initial_start_failed", func(t *testing.T) {
		reworkRes := callAgentTool(t, s, "box", "sess-leader", "task_review", json.RawMessage(`{
			"todo_id":"todo_fail_leader",
			"verdict":"rework",
			"note":"Cannot rework a worker that never started"
		}`))
		if !reworkRes.IsError || !strings.Contains(toolResultText(reworkRes), "is done already") {
			t.Fatalf("leader rework expected 'is done already', got %+v", reworkRes)
		}
		needsUserRes := callAgentTool(t, s, "box", "sess-leader", "task_review", json.RawMessage(`{
			"todo_id":"todo_fail_leader",
			"verdict":"needs_user",
			"headline":"Escalate failed worker start",
			"reason":"Worker could not claim the colliding branch worktree.",
			"recommend":"Cancel worker"
		}`))
		if needsUserRes.IsError {
			t.Fatalf("leader needs_user on initial start_failed failed: %s", toolResultText(needsUserRes))
		}
		lifecycle, execState, startErr, _, supState, hasDoneAt := readDBState("todo_fail_leader")
		if lifecycle != "open" || execState != "waiting_owner" || startErr != "" || hasDoneAt || supState != "needs_user" {
			t.Fatalf("leader needs_user db state = lifecycle=%q exec=%q startErr=%q doneAt=%v sup=%q", lifecycle, execState, startErr, hasDoneAt, supState)
		}
	})

	t.Run("plan_presentation_clears_start_failure_fields_after_parked_and_needs_user", func(t *testing.T) {
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/task-plans/plan_failed_cards", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/task-plans/plan_failed_cards = %d: %s", code, body)
		}
		var resp struct {
			Plan struct {
				Tasks []struct {
					TodoID         string         `json:"todo_id"`
					Error          string         `json:"error"`
					ErrorCode      string         `json:"error_code"`
					ErrorArgs      map[string]any `json:"error_args"`
					WorkspaceError map[string]any `json:"workspace_error"`
					RetryWith      []string       `json:"retry_with"`
					Start          map[string]any `json:"start"`
				} `json:"tasks"`
			} `json:"plan"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("decode task plan: %v (%s)", err, body)
		}
		seen := map[string]bool{}
		for _, pt := range resp.Plan.Tasks {
			seen[pt.TodoID] = true
			switch pt.TodoID {
			case "todo_fail_covered", "todo_fail_needs_user":
				if pt.Error != "" || pt.ErrorCode != "" || len(pt.ErrorArgs) != 0 || pt.WorkspaceError != nil || len(pt.RetryWith) != 0 || pt.Start != nil {
					t.Fatalf("planPresentation left stale failure fields on triaged %s: %+v", pt.TodoID, pt)
				}
			case "todo_fail_rework":
				if pt.Error == "" || pt.ErrorCode == "" || pt.Start == nil {
					t.Fatalf("planPresentation dropped failure fields on still-failed %s: %+v", pt.TodoID, pt)
				}
			}
		}
		if len(seen) != 3 {
			t.Fatalf("expected 3 tasks in plan_failed_cards, got %v", seen)
		}
	})

	t.Run("rework_cap_escalation_to_needs_user_clears_followup_start_failed", func(t *testing.T) {
		out, err := runToolJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id":         "todo_followup_cap_conv",
			"verdict":         "rework",
			"note":            "Still missing verification details",
			"why_owner":       "priority",
			"prior_decision":  "none",
			"new_context":     "Rework cap reached after follow-up launch failure.",
			"headline":        "Decide whether to continue or drop",
			"reason":          "Reached rework limit after follow-up start failure.",
			"recommend":       "Drop remaining item",
			"cost_of_waiting": "Task stays paused until decided.",
			"options": []map[string]any{
				{"label": "Drop remaining item", "leads_to": "Close with current result."},
				{"label": "Keep trying", "leads_to": "Start a new round manually."},
			},
		})
		if err != nil {
			t.Fatalf("conv rework-cap escalation failed: %v (%s)", err, out)
		}
		lifecycle, execState, startErr, _, supState, hasDoneAt := readDBState("todo_followup_cap_conv")
		if lifecycle != "open" || execState != "waiting_owner" || startErr != "" || hasDoneAt || supState != "needs_user" {
			t.Fatalf("conv rework-cap escalation db state = lifecycle=%q exec=%q startErr=%q doneAt=%v sup=%q, want open/waiting_owner/empty/false/needs_user",
				lifecycle, execState, startErr, hasDoneAt, supState)
		}
	})

	t.Run("leader_rework_cap_escalation_to_needs_user_clears_followup_start_failed", func(t *testing.T) {
		res := callAgentTool(t, s, "box", "sess-leader", "task_review", json.RawMessage(`{
			"todo_id":"todo_followup_cap_leader",
			"verdict":"rework",
			"note":"Worker still short after cap"
		}`))
		if res.IsError {
			t.Fatalf("leader rework-cap escalation failed: %s", toolResultText(res))
		}
		lifecycle, execState, startErr, _, supState, hasDoneAt := readDBState("todo_followup_cap_leader")
		if lifecycle != "open" || execState != "waiting_owner" || startErr != "" || hasDoneAt || supState != "needs_user" {
			t.Fatalf("leader rework-cap escalation db state = lifecycle=%q exec=%q startErr=%q doneAt=%v sup=%q, want open/waiting_owner/empty/false/needs_user",
				lifecycle, execState, startErr, hasDoneAt, supState)
		}
	})
}
