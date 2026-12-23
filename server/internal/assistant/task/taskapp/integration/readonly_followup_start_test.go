package integration_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/capability/capabilityadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type followupTestDevices struct {
	*legacyFindingsDevices
}

func (d *followupTestDevices) Session(id, sid string) (proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return proto.Session{}, false
	}
	for _, s := range list {
		if s.SessionID == sid {
			return s, true
		}
	}
	return proto.Session{}, false
}

func (d *followupTestDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return nil, false
	}
	out := make([]proto.Session, 0, len(list))
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}

func TestReadonlyClaudeReportChannelAndFollowUpStartFailureProjection(t *testing.T) {
	t.Run("readonly_capability_allows_report_to_supervisor_and_keeps_writes_denied", func(t *testing.T) {
		reportRule := capabilityadapt.Rule("readonly", "permission", "report_to_supervisor", true, false)
		if reportRule.Verdict != "allow" {
			t.Fatalf("readonly report_to_supervisor rule = %+v, want allow", reportRule)
		}
		searchRule := capabilityadapt.Rule("readonly", "permission", "persona_tools_search", true, false)
		if searchRule.Verdict != "allow" {
			t.Fatalf("readonly persona_tools_search rule = %+v, want allow", searchRule)
		}
		writeRule := capabilityadapt.Rule("readonly", "permission", "Write", false, false)
		if writeRule.Verdict != "deny" || writeRule.Reason != "readonly_write" {
			t.Fatalf("readonly Write rule = %+v, want deny/readonly_write", writeRule)
		}
	})

	t.Run("readonly_claude_report_unblocks_task_review_acceptance", func(t *testing.T) {
		fx, store := newLegacyFindingsFixture(t)
		ctx, now := t.Context(), time.Now().UTC().Truncate(time.Second)

		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: "todo_ro_claude", Title: "Read-only Claude review", Origin: "conv1",
			ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: "todo_ro_claude", Supervisor: "conv1", Reviews: json.RawMessage(`[]`), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LinkTodoAgentWithSource(ctx, "todo_ro_claude", "box", "claude-ro-1", "Claude review", "/repo", "claude", "", "plan", "plan-1", now); err != nil {
			t.Fatal(err)
		}
		if err := store.PutSetting(ctx, db.TodoStagesKey, map[string]any{"todo_ro_claude": map[string]bool{"readonly": true}}); err != nil {
			t.Fatal(err)
		}
		fx.hub.mu.Lock()
		fx.hub.sessions["box"] = []proto.Session{{
			SessionID:      "claude-ro-1",
			MachineID:      "box",
			Title:          "Claude review",
			State:          proto.StateUnread,
			Status:         proto.StatusIdle,
			Agent:          "claude",
			PermissionMode: proto.ModePlan,
			StateSince:     now,
			UpdatedAt:      now,
			LastText:       "Read-only review complete with zero defects.",
		}}
		fx.hub.mu.Unlock()

		// Before report_to_supervisor(kind=done, findings=[]), acceptance fails with findings_required.
		refused := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_ro_claude",
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Verified review report",
		})
		if !refused.IsError || len(refused.Content) == 0 || !strings.Contains(refused.Content[0].Text, "findings_required") {
			t.Fatalf("expected findings_required before report, got: %+v", refused)
		}

		// Once the read-only Claude worker calls report_to_supervisor(kind=done, findings=[]), acceptance closes the task.
		rep := callAgentTool(t, fx.s, "box", "claude-ro-1", "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"Read-only review complete.","findings":[]}`))
		if rep.IsError {
			t.Fatalf("report_to_supervisor failed: %+v", rep)
		}
		accepted := fx.tool("conv1", "task_review", map[string]any{
			"todo_id": "todo_ro_claude",
			"verdict": "accepted",
			"outcome": "done",
			"note":    "Verified review report",
		})
		if accepted.IsError {
			t.Fatalf("task_review after report_to_supervisor failed: %+v", accepted)
		}
		row, err := store.GetTodo(ctx, "todo_ro_claude")
		if err != nil || row.DoneAt == nil {
			t.Fatalf("expected accepted read-only task to close, got row=%+v err=%v", row, err)
		}
	})

	t.Run("follow_up_start_failed_after_completed_round1_preserves_visibility_in_task_get_and_lists", func(t *testing.T) {
		fx, store := newLegacyFindingsFixture(t)
		fx.s = assistant.New(assistant.Options{
			Hub:     fx.hub,
			Devices: &followupTestDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub}},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		round1At := now.Add(-20 * time.Minute)
		retryFailedAt := now.Add(-2 * time.Minute)

		// Create task whose Round 1 worker ran and finished, then Round 2 follow-up retry failed to start
		// (setting DoneAt = &retryFailedAt and StartError, matching db.FailTodo) with a coded plan assignment.
		if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
			ID:           "plan-r2",
			Conversation: "conv1",
			State:        "started",
			Tasks: json.RawMessage(`[{
				"todo_id":"todo_followup_fail",
				"machine":"box",
				"error":"readonly_unsupported: fallback launcher does not support read-only starts",
				"error_code":"readonly_unsupported",
				"error_args":{"launcher":"work"},
				"retry_with":["claude","codex"]
			}]`),
			CreatedAt: retryFailedAt,
			UpdatedAt: retryFailedAt,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: "todo_followup_fail", Title: "Read-only review with follow-up retry", Origin: "conv1",
			PlanID: "plan-r2", ItemType: db.ItemTypeTask, CreatedAt: round1At.Add(-5 * time.Minute), UpdatedAt: retryFailedAt,
			DoneAt: &retryFailedAt, StartError: "readonly_unsupported: fallback launcher does not support read-only starts",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: "todo_followup_fail", Supervisor: "conv1", State: "working", Reviews: json.RawMessage(`[]`), UpdatedAt: round1At,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LinkTodoAgentWithSource(ctx, "todo_followup_fail", "box", "worker-r1", "Round 1 review", "/repo", "claude", "", "plan", "plan-1", round1At); err != nil {
			t.Fatal(err)
		}

		fx.hub.mu.Lock()
		fx.hub.sessions["box"] = []proto.Session{{
			SessionID:      "worker-r1",
			MachineID:      "box",
			Title:          "Round 1 review",
			State:          proto.StateUnread,
			Status:         proto.StatusIdle,
			Agent:          "claude",
			PermissionMode: proto.ModePlan,
			StateSince:     round1At,
			UpdatedAt:      round1At,
			LastText:       "Round 1 delivered full review report.",
			Work: &proto.WorkState{
				TurnAt:   round1At,
				Closeout: &proto.Closeout{Status: proto.CloseoutDone},
			},
		}}
		fx.hub.mu.Unlock()

		// 1. task_get preserves Round 1 completion visibility, omits done_at and failed_start_superseded,
		// and keeps follow-up start_error/start_failure diagnostics.
		getRes := fx.s.Tool(ctx, assistant.ToolCall{
			Name:      "task_get",
			MachineID: "server",
			SessionID: "conv1",
			Arguments: json.RawMessage(`{"id":"todo_followup_fail","view":"full"}`),
		})
		if getRes.IsError || len(getRes.Content) == 0 {
			t.Fatalf("task_get failed: %+v", getRes)
		}
		rawGet := getRes.Content[0].Text
		if strings.Contains(rawGet, `"failed_start_superseded"`) {
			t.Fatalf("task_get unexpectedly included failed_start_superseded: %s", rawGet)
		}
		type startFailureWire struct {
			Code    string            `json:"code"`
			Args    map[string]string `json:"args"`
			Machine string            `json:"machine"`
			Retry   bool              `json:"retry"`
		}
		var gotTask struct {
			Task struct {
				Phase        assistantwire.CoreTaskPhase `json:"phase"`
				DoneAt       string                      `json:"done_at"`
				CancelledAt  string                      `json:"cancelled_at"`
				Idle         *assistantwire.CoreTaskIdle `json:"idle"`
				StartError   string                      `json:"start_error"`
				StartFailure *startFailureWire           `json:"start_failure"`
				RetryWith    []string                    `json:"retry_with"`
			} `json:"task"`
		}
		if err := json.Unmarshal([]byte(rawGet), &gotTask); err != nil {
			t.Fatalf("decode task_get: %v (%s)", err, rawGet)
		}
		if gotTask.Task.DoneAt != "" || gotTask.Task.CancelledAt != "" {
			t.Fatalf("task_get leaked closed timestamps on open follow-up failure: done_at=%q cancelled_at=%q (%s)", gotTask.Task.DoneAt, gotTask.Task.CancelledAt, rawGet)
		}
		if gotTask.Task.Phase != assistantwire.CoreTaskPhaseIdle || gotTask.Task.Idle == nil ||
			gotTask.Task.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished {
			t.Fatalf("task_get phase=%q idle=%+v, want idle/finished (not start_failed)", gotTask.Task.Phase, gotTask.Task.Idle)
		}
		if !strings.Contains(gotTask.Task.StartError, "readonly_unsupported") ||
			gotTask.Task.StartFailure == nil ||
			gotTask.Task.StartFailure.Code != "readonly_unsupported" ||
			gotTask.Task.StartFailure.Machine != "box" ||
			gotTask.Task.StartFailure.Args["launcher"] != "work" ||
			!slices.Equal(gotTask.Task.RetryWith, []string{"claude", "codex"}) {
			t.Fatalf("task_get lost follow-up retry error details: start_error=%q start_failure=%+v retry_with=%v", gotTask.Task.StartError, gotTask.Task.StartFailure, gotTask.Task.RetryWith)
		}

		// 1b. Batch task_get(ids=[...]) also omits done_at and keeps phase=idle.
		batchRes := fx.s.Tool(ctx, assistant.ToolCall{
			Name:      "task_get",
			MachineID: "server",
			SessionID: "conv1",
			Arguments: json.RawMessage(`{"ids":["todo_followup_fail"]}`),
		})
		if batchRes.IsError || len(batchRes.Content) == 0 {
			t.Fatalf("batch task_get failed: %+v", batchRes)
		}
		if strings.Contains(batchRes.Content[0].Text, `"done_at"`) {
			t.Fatalf("batch task_get leaked done_at on open follow-up failure: %s", batchRes.Content[0].Text)
		}
		var batchPayload struct {
			Tasks []struct {
				ID    string                      `json:"id"`
				Phase assistantwire.CoreTaskPhase `json:"phase"`
			} `json:"tasks"`
		}
		if err := json.Unmarshal([]byte(batchRes.Content[0].Text), &batchPayload); err != nil {
			t.Fatalf("decode batch task_get: %v (%s)", err, batchRes.Content[0].Text)
		}
		if len(batchPayload.Tasks) != 1 || batchPayload.Tasks[0].ID != "todo_followup_fail" || batchPayload.Tasks[0].Phase != assistantwire.CoreTaskPhaseIdle {
			t.Fatalf("batch task_get tasks = %+v, want single todo_followup_fail with phase=idle", batchPayload.Tasks)
		}

		assertActiveTaskListOpenFinished := func(stage string) {
			t.Helper()
			listRes := fx.s.Tool(ctx, assistant.ToolCall{
				Name:      "task_list",
				MachineID: "server",
				SessionID: "conv1",
				Arguments: json.RawMessage(`{"filter":"active"}`),
			})
			if listRes.IsError || len(listRes.Content) == 0 {
				t.Fatalf("%s task_list failed: %+v", stage, listRes)
			}
			var rawList struct {
				Tasks []map[string]any `json:"tasks"`
			}
			if err := json.Unmarshal([]byte(listRes.Content[0].Text), &rawList); err != nil {
				t.Fatalf("%s decode raw task_list: %v (%s)", stage, err, listRes.Content[0].Text)
			}
			var rawFound map[string]any
			for _, item := range rawList.Tasks {
				if item["id"] == "todo_followup_fail" {
					rawFound = item
					break
				}
			}
			if rawFound == nil {
				t.Fatalf("%s raw task_list missing todo_followup_fail: %s", stage, listRes.Content[0].Text)
			}
			for _, forbidden := range []string{"done_at", "cancelled_at", "failed_start_superseded", "start_error"} {
				if _, present := rawFound[forbidden]; present {
					t.Fatalf("%s task_list wire row unexpectedly contains %q: %+v", stage, forbidden, rawFound)
				}
			}
			var listPayload struct {
				Tasks []assistantwire.TaskSummary `json:"tasks"`
			}
			if err := json.Unmarshal([]byte(listRes.Content[0].Text), &listPayload); err != nil {
				t.Fatalf("%s decode task_list: %v (%s)", stage, err, listRes.Content[0].Text)
			}
			var found *assistantwire.TaskSummary
			for i := range listPayload.Tasks {
				if listPayload.Tasks[i].ID == "todo_followup_fail" {
					found = &listPayload.Tasks[i]
					break
				}
			}
			if found == nil {
				t.Fatalf("%s task_list missing todo_followup_fail: %+v", stage, listPayload.Tasks)
			}
			if found.Phase != assistantwire.CoreTaskPhaseIdle || found.Idle == nil || found.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished ||
				!found.DoneAt.IsZero() || found.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
				t.Fatalf("%s task_list summary = %+v, want open idle/finished without done_at or failed_start_superseded", stage, found)
			}
		}

		// 2. task_list preserves Round 1 completion visibility and omits done_at, failed_start_superseded,
		// and start_error so Core TaskSummary clients (Web taskSummaryToTodo / isClosedForHistory / todoStatus)
		// keep the task open instead of classifying it as closed/done or failed.
		assertActiveTaskListOpenFinished("round 2")

		// 3. Per-round follow-up failure alert update: a subsequent Round 3 retry failing with a different
		// error updates task_get's start_error, structured start_failure code/fields, and retry_with
		// while task_list still preserves Round 1 completion without done_at.
		round3FailAt := now.Add(-1 * time.Minute)
		if _, err := store.LinkTodoAgentWithSource(ctx, "todo_followup_fail", "box", "worker-r2-failed", "Round 2 retry", "/repo", "codex", "readonly_unsupported: fallback launcher does not support read-only starts", "", "plan-r2", retryFailedAt); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateTaskPlan(ctx, db.TaskPlanRow{
			ID:           "plan-r3",
			Conversation: "conv1",
			State:        "started",
			Tasks: json.RawMessage(`[{
				"todo_id":"todo_followup_fail",
				"machine":"box",
				"error":"launcher_missing: codex is unavailable on box",
				"error_code":"launcher_missing",
				"error_args":{"launcher":"codex"},
				"retry_with":["claude"]
			}]`),
			CreatedAt: round3FailAt,
			UpdatedAt: round3FailAt,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateTodo(ctx, db.TodoRow{
			ID: "todo_followup_fail", Title: "Read-only review with follow-up retry", Origin: "conv1",
			PlanID: "plan-r3", ItemType: db.ItemTypeTask, CreatedAt: round1At.Add(-5 * time.Minute), UpdatedAt: round3FailAt,
			DoneAt: &round3FailAt, StartError: "launcher_missing: codex is unavailable on box",
		}); err != nil {
			t.Fatal(err)
		}
		// Force a fresh service read of the updated round 3 failure state.
		fx.s = assistant.New(assistant.Options{
			Hub:     fx.hub,
			Devices: &followupTestDevices{legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub}},
			Store:   func() assistant.Store { return store },
			Logf:    func(string, ...any) {},
		})
		getR3 := fx.s.Tool(ctx, assistant.ToolCall{
			Name:      "task_get",
			MachineID: "server",
			SessionID: "conv1",
			Arguments: json.RawMessage(`{"id":"todo_followup_fail","view":"full"}`),
		})
		if getR3.IsError || len(getR3.Content) == 0 {
			t.Fatalf("round 3 task_get failed: %+v", getR3)
		}
		var gotR3 struct {
			Task struct {
				Phase        assistantwire.CoreTaskPhase `json:"phase"`
				DoneAt       string                      `json:"done_at"`
				Idle         *assistantwire.CoreTaskIdle `json:"idle"`
				StartError   string                      `json:"start_error"`
				StartFailure *startFailureWire           `json:"start_failure"`
				RetryWith    []string                    `json:"retry_with"`
			} `json:"task"`
		}
		if err := json.Unmarshal([]byte(getR3.Content[0].Text), &gotR3); err != nil {
			t.Fatalf("decode round 3 task_get: %v", err)
		}
		if gotR3.Task.Phase != assistantwire.CoreTaskPhaseIdle || gotR3.Task.Idle == nil ||
			gotR3.Task.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished || gotR3.Task.DoneAt != "" {
			t.Fatalf("round 3 task_get overwrote headline or leaked done_at: %+v", gotR3.Task)
		}
		if !strings.Contains(gotR3.Task.StartError, "launcher_missing") ||
			gotR3.Task.StartFailure == nil ||
			gotR3.Task.StartFailure.Code != proto.CodeLauncherMissing ||
			gotR3.Task.StartFailure.Machine != "box" ||
			gotR3.Task.StartFailure.Args["launcher"] != "codex" ||
			gotR3.Task.StartFailure.Retry ||
			!slices.Equal(gotR3.Task.RetryWith, []string{"claude"}) {
			t.Fatalf("round 3 task_get did not surface latest per-round failure/retry_with: start_error=%q start_failure=%+v retry_with=%v", gotR3.Task.StartError, gotR3.Task.StartFailure, gotR3.Task.RetryWith)
		}
		assertActiveTaskListOpenFinished("round 3")

		// 4. GET /api/v1/todos projects Round 1 finished view instead of failed_start while retaining
		// the stored start_error for detail/retry diagnostics (legacy Web/Apple status precedence over
		// start_error is a separate client-side contract boundary).
		code, body := resumeHTTPJSON(t, fx.s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
		}
		var todosPayload struct {
			Todos []struct {
				ID         string                    `json:"id"`
				StartError string                    `json:"start_error"`
				View       assistantwire.TodoSummary `json:"view"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(body, &todosPayload); err != nil {
			t.Fatalf("decode /api/v1/todos: %v (%s)", err, body)
		}
		var sawTodo bool
		for _, item := range todosPayload.Todos {
			if item.ID != "todo_followup_fail" {
				continue
			}
			sawTodo = true
			if item.View.Phase != assistantwire.TodoPhaseReady || item.View.Reason != assistantwire.TodoReasonFinishedUnseen {
				t.Fatalf("/api/v1/todos view = %+v, want ready/finished_unseen", item.View)
			}
			if !strings.Contains(item.StartError, "launcher_missing") {
				t.Fatalf("/api/v1/todos lost start_error: %q", item.StartError)
			}
		}
		if !sawTodo {
			t.Fatalf("/api/v1/todos missing todo_followup_fail: %s", body)
		}
	})
}
