package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type directionStore struct {
	*evidenceStore
	planRows []db.TaskPlanRow
}

func (s *directionStore) CreateTodo(_ context.Context, row db.TodoRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.todoRows = append(s.todoRows, row)
	return nil
}

func (s *directionStore) EditTodo(_ context.Context, id string, edit db.TodoEdit, now time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.todoRows {
		if s.todoRows[i].ID == id {
			if edit.DirectionID != nil {
				s.todoRows[i].DirectionID = *edit.DirectionID
			}
			if edit.DueAt != nil {
				s.todoRows[i].DueAt = edit.DueAt
			}
			s.todoRows[i].UpdatedAt = now
			cp := s.todoRows[i]
			return &cp, nil
		}
	}
	return nil, db.ErrTodoNotFound
}

func (s *directionStore) FailTodo(_ context.Context, id, reason string, now time.Time, _ ...*db.TodoRun) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.todoRows {
		if s.todoRows[i].ID == id {
			s.todoRows[i].StartError = reason
			s.todoRows[i].UpdatedAt = now
			cp := s.todoRows[i]
			return &cp, nil
		}
	}
	return nil, db.ErrTodoNotFound
}

func (s *directionStore) LinkTodoAgentWithSource(_ context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, now time.Time, _ ...*db.TodoRun) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentRows = append(s.agentRows, db.TodoAgentRow{
		TodoID: todoID, MachineID: machineID, SessionID: sessionID, Title: title,
		Cwd: cwd, Agent: agent, StartError: startError, Source: source, Via: via, LinkedAt: now,
	})
	return nil, nil
}

func (s *directionStore) CreateTaskPlan(_ context.Context, row db.TaskPlanRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.planRows = append(s.planRows, row)
	return nil
}

func (s *directionStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.planRows {
		if s.planRows[i].ID == id {
			cp := s.planRows[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *directionStore) TaskPlans(_ context.Context, _ string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TaskPlanRow, len(s.planRows))
	copy(out, s.planRows)
	return out, nil
}

func (s *directionStore) AppendFeed(context.Context, db.FeedRow) error {
	return nil
}

func (s *directionStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		for _, row := range s.planRows {
			if row.ID == id {
				out = append(out, row)
			}
		}
	}
	return out, nil
}

func (s *directionStore) UpdateTaskPlan(_ context.Context, id, fromState, toState string, tasks json.RawMessage, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.planRows {
		if s.planRows[i].ID == id && (fromState == "" || s.planRows[i].State == fromState) {
			s.planRows[i].State = toState
			if len(tasks) > 0 {
				s.planRows[i].Tasks = tasks
			}
			s.planRows[i].UpdatedAt = now
			return true, nil
		}
	}
	return false, nil
}

func (s *directionStore) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}

func (s *directionStore) FeedItem(context.Context, string) (*db.FeedRow, error) {
	return nil, nil
}

func (s *directionStore) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}

func (s *directionStore) FeedByRef(context.Context, string, []string, int) ([]db.FeedRow, error) {
	return nil, nil
}

func (s *directionStore) lastPlan() (db.TaskPlanRow, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.planRows) == 0 {
		return db.TaskPlanRow{}, false
	}
	return s.planRows[len(s.planRows)-1], true
}

func (s *directionStore) todoByID(id string) (db.TodoRow, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.todoRows {
		if row.ID == id {
			return row, true
		}
	}
	return db.TodoRow{}, false
}

func (s *directionStore) todoCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.todoRows)
}

func newDirectionDispatchFixture(t *testing.T, rolesOn bool) (*assistant.Service, *directionStore) {
	t.Helper()
	ctx := t.Context()
	boolPtr := func(b bool) *bool { return &b }
	node := grouptest.Inventory("server", "conv1", "dir-lead")
	f := newEvidenceFixture(t, nil, "")
	st := &directionStore{evidenceStore: f.store}
	cfg := assistant.Settings{
		MachineID:          "server",
		Main:               "conv1",
		Leaders:            []string{"dir-lead"},
		CollaborationRoles: boolPtr(rolesOn),
	}
	cfg.Tools.UseSurface("", assistantwire.ToolSurfaceUpdate{Mode: assistantwire.ToolSurfaceCompact, ExpectedMode: assistantwire.ToolSurfaceLegacy})
	if err := st.PutSetting(ctx, "assistant", cfg); err != nil {
		t.Fatal(err)
	}
	svc := assistant.New(assistant.Options{
		Hub:     node,
		Devices: node.Fleet(),
		Store:   func() assistant.Store { return st },
		Modules: kernel.Builtin(),
		Logf:    func(string, ...any) {},
	})
	return svc, st
}

func callDirectionMCP(t *testing.T, svc *assistant.Service, sessionID, name string, args json.RawMessage) proto.ToolResult {
	t.Helper()
	params, _ := json.Marshal(map[string]any{
		"session_id": sessionID,
		"name":       name,
		"args":       args,
		"assistant":  true,
	})
	out, handled, err := svc.NodeRequest(t.Context(), "server", "mcp.call", params)
	if err != nil || !handled {
		t.Fatalf("mcp.call(%s) failed: handled=%v err=%v", name, handled, err)
	}
	return out.(proto.ToolResult)
}

func TestTaskCreateDirectionID(t *testing.T) {
	svc, st := newDirectionDispatchFixture(t, false)

	t.Run("valid_trimmed_direction", func(t *testing.T) {
		before := st.todoCount()
		res := callDirectionMCP(t, svc, "conv1", "task_create",
			json.RawMessage(`{"title":"Organize release notes","notes":"Draft summary","direction_id":" dir-lead "}`))
		if res.IsError {
			t.Fatalf("task_create failed: %s", resultText(res))
		}
		var reply assistantwire.TaskWriteReply
		if err := json.Unmarshal([]byte(resultText(res)), &reply); err != nil || reply.Task.ID == "" {
			t.Fatalf("decode task_create reply %q: %v", resultText(res), err)
		}
		row, ok := st.todoByID(reply.Task.ID.String())
		if !ok || st.todoCount() != before+1 {
			t.Fatalf("created todo %s missing from store", reply.Task.ID)
		}
		if row.DirectionID != "dir-lead" || !row.DirectionStored || row.Origin != "conv1" || row.ItemType != db.ItemTypeTask {
			t.Fatalf("stored row mismatch: direction=%q stored=%v origin=%q item_type=%q",
				row.DirectionID, row.DirectionStored, row.Origin, row.ItemType)
		}
		getRes := callDirectionMCP(t, svc, "conv1", "task_get",
			json.RawMessage(`{"id":"`+reply.Task.ID.String()+`","view":"full"}`))
		if getRes.IsError {
			t.Fatalf("task_get failed: %s", resultText(getRes))
		}
		var detail struct {
			Task struct {
				EffectiveDirectionID string `json:"effective_direction_id"`
				Origin               string `json:"origin"`
			} `json:"task"`
		}
		if err := json.Unmarshal([]byte(resultText(getRes)), &detail); err != nil {
			t.Fatalf("decode task_get reply %q: %v", resultText(getRes), err)
		}
		if detail.Task.EffectiveDirectionID != "dir-lead" || detail.Task.Origin != "conv1" {
			t.Fatalf("task_get detail = %+v, want effective_direction_id=dir-lead origin=conv1", detail.Task)
		}
	})

	t.Run("invalid_direction_rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name, dir string
		}{
			{"unknown", "dir-missing"},
			{"main_is_not_direction", "conv1"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := st.todoCount()
				res := callDirectionMCP(t, svc, "conv1", "task_create",
					json.RawMessage(`{"title":"Should fail","direction_id":"`+tc.dir+`"}`))
				if !res.IsError || !strings.Contains(resultText(res), "is not a current direction") {
					t.Fatalf("expected invalid direction error, got %+v", res)
				}
				if st.todoCount() != before {
					t.Fatalf("invalid task_create persisted a todo row")
				}
			})
		}
	})

	t.Run("omitted_and_blank_preserve_default", func(t *testing.T) {
		for _, tc := range []struct {
			name, session, args, wantDir string
		}{
			{"main_omitted", "conv1", `{"title":"Main plain task"}`, ""},
			{"main_blank", "conv1", `{"title":"Main blank direction","direction_id":"   "}`, ""},
			{"leader_omitted", "dir-lead", `{"title":"Leader plain task"}`, "dir-lead"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				res := callDirectionMCP(t, svc, tc.session, "task_create", json.RawMessage(tc.args))
				if res.IsError {
					t.Fatalf("task_create failed: %s", resultText(res))
				}
				var reply assistantwire.TaskWriteReply
				if err := json.Unmarshal([]byte(resultText(res)), &reply); err != nil || reply.Task.ID == "" {
					t.Fatalf("decode task_create reply %q: %v", resultText(res), err)
				}
				row, ok := st.todoByID(reply.Task.ID.String())
				if !ok {
					t.Fatalf("created todo %s missing", reply.Task.ID)
				}
				if row.DirectionID != tc.wantDir || row.Origin != tc.session {
					t.Fatalf("got direction=%q origin=%q, want direction=%q origin=%q",
						row.DirectionID, row.Origin, tc.wantDir, tc.session)
				}
			})
		}
	})
}

func TestTaskDispatchDirectionIDSurfaceAndRouting(t *testing.T) {
	toolProps := func(t *testing.T, svc *assistant.Service, toolName string) map[string]json.RawMessage {
		t.Helper()
		raw, _ := json.Marshal(assistantwire.MCPToolsQuery{
			SessionID:            "conv1",
			Assistant:            true,
			WithSOTASurface:      true,
			WithSOTASurfaceScene: true,
		})
		out, ok, err := svc.NodeRequest(t.Context(), "server", "mcp.tools", raw)
		if err != nil || !ok {
			t.Fatalf("mcp.tools failed: ok=%v err=%v", ok, err)
		}
		for _, tool := range out.(map[string]any)["tools"].([]proto.Tool) {
			if tool.Name != toolName {
				continue
			}
			var schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
			return schema.Properties
		}
		t.Fatalf("%s missing from compact catalog", toolName)
		return nil
	}

	t.Run("schemas_expose_direction_id", func(t *testing.T) {
		for _, rolesOn := range []bool{false, true} {
			svc, _ := newDirectionDispatchFixture(t, rolesOn)
			for _, toolName := range []string{"task_dispatch", "task_create"} {
				props := toolProps(t, svc, toolName)
				if string(props["direction_id"]) != `{"type":"string"}` {
					t.Fatalf("rolesOn=%v %s direction_id schema = %s, want {\"type\":\"string\"}",
						rolesOn, toolName, string(props["direction_id"]))
				}
			}
		}
	})

	t.Run("valid_direction_reaches_task_plan_and_persists", func(t *testing.T) {
		svc, st := newDirectionDispatchFixture(t, false)
		res := callDirectionMCP(t, svc, "conv1", "task_dispatch", json.RawMessage(`{
			"title": "Audit API logs",
			"prompt": "Inspect the recent read-only logs.",
			"goal": "Summarize recent API errors for the owner.",
			"readonly": true,
			"user_requested": false,
			"direction_id": " dir-lead "
		}`))
		if res.IsError {
			t.Fatalf("task_dispatch with valid direction_id failed: %s", resultText(res))
		}
		row, ok := st.lastPlan()
		if !ok {
			t.Fatalf("expected persisted task plan in store (reply=%s)", resultText(res))
		}
		var tasks []struct {
			Title       string `json:"title"`
			TodoID      string `json:"todo_id"`
			DirectionID string `json:"direction_id"`
			Supervisor  string `json:"supervisor"`
		}
		if err := json.Unmarshal(row.Tasks, &tasks); err != nil || len(tasks) != 1 {
			t.Fatalf("decode persisted plan tasks %s: %v", row.Tasks, err)
		}
		if tasks[0].DirectionID != "dir-lead" || tasks[0].Supervisor != "" || row.Conversation != "conv1" {
			t.Fatalf("plan task = %+v conv=%q, want direction_id=dir-lead supervisor='' conv=conv1", tasks[0], row.Conversation)
		}
		todoRow, found := st.todoByID(tasks[0].TodoID)
		if !found || todoRow.DirectionID != "dir-lead" || todoRow.Origin != "conv1" {
			t.Fatalf("created todo %q: found=%v direction=%q origin=%q", tasks[0].TodoID, found, todoRow.DirectionID, todoRow.Origin)
		}
		st.mu.Lock()
		var gotSupervisor string
		for _, sup := range st.supRows {
			if sup.TodoID == tasks[0].TodoID {
				gotSupervisor = sup.Supervisor
			}
		}
		st.mu.Unlock()
		if gotSupervisor != "conv1" {
			t.Fatalf("supervision supervisor = %q, want conv1 (direction_id must not alter supervisor)", gotSupervisor)
		}
	})

	t.Run("omitted_direction_leaves_plan_unclassified", func(t *testing.T) {
		svc, st := newDirectionDispatchFixture(t, false)
		res := callDirectionMCP(t, svc, "conv1", "task_dispatch", json.RawMessage(`{
			"title": "Audit unclassified logs",
			"prompt": "Inspect the recent read-only logs.",
			"goal": "Summarize recent API errors for the owner.",
			"readonly": true,
			"user_requested": false
		}`))
		if res.IsError {
			t.Fatalf("task_dispatch without direction_id failed: %s", resultText(res))
		}
		row, ok := st.lastPlan()
		if !ok {
			t.Fatalf("expected persisted task plan in store (reply=%s)", resultText(res))
		}
		var tasks []struct {
			DirectionID string `json:"direction_id"`
		}
		if err := json.Unmarshal(row.Tasks, &tasks); err != nil || len(tasks) != 1 {
			t.Fatalf("decode persisted plan tasks %s: %v", row.Tasks, err)
		}
		if tasks[0].DirectionID != "" {
			t.Fatalf("omitted direction_id got %q, want empty", tasks[0].DirectionID)
		}
	})

	t.Run("invalid_direction_rejected_by_task_plan", func(t *testing.T) {
		svc, _ := newDirectionDispatchFixture(t, false)
		for _, tc := range []struct {
			name, dir string
		}{
			{"unknown", "dir-missing"},
			{"main_not_direction", "conv1"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				res := callDirectionMCP(t, svc, "conv1", "task_dispatch", json.RawMessage(`{
					"title": "Audit API logs",
					"prompt": "Inspect logs.",
					"readonly": true,
					"user_requested": false,
					"direction_id": "`+tc.dir+`"
				}`))
				if !res.IsError || !strings.Contains(resultText(res), "is not a current direction") {
					t.Fatalf("expected task_plan direction validation error, got %+v", res)
				}
			})
		}
	})

	t.Run("malformed_direction_rejected_before_task_plan", func(t *testing.T) {
		svc, _ := newDirectionDispatchFixture(t, false)
		for _, rawDir := range []string{`null`, `42`, `"dir\u0000"`} {
			res := callDirectionMCP(t, svc, "conv1", "task_dispatch", json.RawMessage(`{
				"title": "Audit API logs",
				"prompt": "Inspect logs.",
				"readonly": true,
				"user_requested": false,
				"direction_id": `+rawDir+`
			}`))
			if !res.IsError || !strings.Contains(resultText(res), "direction_id must be") {
				t.Fatalf("rawDir=%s: expected compact validation error, got %+v", rawDir, res)
			}
		}
	})
}
