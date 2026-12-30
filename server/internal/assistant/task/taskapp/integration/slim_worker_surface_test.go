package integration_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func discoverAgentTools(t *testing.T, svc *assistant.Service, machine, session string) assistantwire.MCPToolsReply {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"assistant": false, "session_id": session})
	if err != nil {
		t.Fatal(err)
	}
	res, handled, err := svc.NodeRequest(t.Context(), machine, assistantwire.NodeMCPTools, raw)
	if err != nil || !handled {
		t.Fatalf("NodeRequest(mcp.tools) for %s/%s: handled=%v err=%v", machine, session, handled, err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var reply assistantwire.MCPToolsReply
	if err := json.Unmarshal(b, &reply); err != nil {
		t.Fatalf("decode mcp.tools reply: %v (%s)", err, b)
	}
	return reply
}

// TestSupervisedWorkerDefaultToolFoldingAndPeerComm verifies that Persona-dispatched supervised task workers
// fold non-core tools down to the 3 universal SceneAgent tools even when global assistant.tool_folding is false,
// keep load_all_tools=true as a reversible opt-out, keep unsupervised agent sessions unchanged under legacy
// tool_folding=false, and promote agent_communication direct only when the session has an active communication scope.
func TestSupervisedWorkerDefaultToolFoldingAndPeerComm(t *testing.T) {
	ctx := t.Context()
	base := newSettleIntegrationHub(t, `{"phase":"done","line":"ok"}`)
	base.hello.Locale = "en"
	st := newCloseoutWorkStore()
	hub := &closeoutSnapshotHub{settleIntegrationHub: base, workDone: st.workCh}

	// Explicitly store tool_folding=false to simulate an installation without manual tool_folding opt-in.
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "owner",
		"tool_folding": false,
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Add(-time.Minute)
	const todo1, todo2 = "todo_worker_fold_1", "todo_worker_fold_2"
	for _, row := range []struct {
		id, sid string
	}{
		{todo1, "worker-1"},
		{todo2, "worker-2"},
	} {
		if err := st.CreateTodo(ctx, db.TodoRow{
			ID: row.id, Title: "Supervised worker " + row.sid, Origin: "owner", ItemType: db.ItemTypeTask,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.LinkTodoAgentWithSource(ctx, row.id, "box", row.sid, "Worker", "/code/app", "claude", "", "manual", "", now); err != nil {
			t.Fatal(err)
		}
		if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: row.id, Supervisor: "owner", SupervisorSource: "manual", State: "",
			Reviews: json.RawMessage(`[]`), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	hub.setSessions("box",
		proto.Session{SessionID: "worker-1", MachineID: "box", Agent: "claude", Cwd: "/code/app", Status: proto.StatusWorking},
		proto.Session{SessionID: "worker-2", MachineID: "box", Agent: "claude", Cwd: "/code/app", Status: proto.StatusWorking},
		proto.Session{SessionID: "manual-1", MachineID: "box", Agent: "claude", Cwd: "/code/app", Status: proto.StatusIdle},
	)

	devs := &settleIntegrationDevices{Devices: devices.New(devices.Options{}), hub: hub.settleIntegrationHub}
	svc := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
	t.Cleanup(svc.Close)

	// 1. Supervised worker folds by default even when assistant.tool_folding is false.
	w1 := discoverAgentTools(t, svc, "box", "worker-1")
	if !w1.Folding {
		t.Fatal("supervised worker must engage folding even when assistant.tool_folding=false")
	}
	var direct, folded []string
	for _, tool := range w1.Tools {
		if tool.DeferLoading {
			folded = append(folded, tool.Name)
		} else {
			direct = append(direct, tool.Name)
		}
	}
	slices.Sort(direct)
	wantDirect := []string{"report_to_supervisor", "todo_decision_add", "todo_decisions"}
	if !slices.Equal(direct, wantDirect) {
		t.Fatalf("supervised worker direct tools = %v, want %v", direct, wantDirect)
	}
	for _, wantFolded := range []string{"todo_bind_thread", "todo_visual", "todo_repositories_get", "todo_repository_links_add", "task_spawn"} {
		if !slices.Contains(folded, wantFolded) {
			t.Errorf("expected %s to remain permitted and folded, got folded=%v", wantFolded, folded)
		}
	}

	// 2. Unsupervised manual agent session keeps legacy behavior under explicit tool_folding=false.
	manual := discoverAgentTools(t, svc, "box", "manual-1")
	if manual.Folding {
		t.Fatal("unsupervised session should not engage folding when assistant.tool_folding=false")
	}
	for _, tool := range manual.Tools {
		if tool.DeferLoading {
			t.Errorf("unsupervised session under tool_folding=false unexpectedly deferred %s", tool.Name)
		}
	}

	// 3. With assistant.agent_communication enabled globally, worker-2 (no grant) keeps agent_communication folded,
	// while worker-1 (active confirmed delegation grant) promotes agent_communication direct.
	if err := st.PutSetting(ctx, "assistant.agent_communication", true); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.standing_authorizations", map[string]any{
		"revision": 1,
		"authorizations": []map[string]any{{
			"id":         "sa_comm_worker1",
			"actions":    []string{"send"},
			"conditions": []string{},
			"quote":      "Allow this Agent to discuss task status with the recipient.",
			"source":     "owner conversation",
			"reversible": true,
			"granted_at": now.Format(time.RFC3339),
			"messages": map[string]any{
				"channel":  "larkcli",
				"identity": "user",
				"scenario": "assistant_message",
				"target":   "agent_communication",
				"delegation": map[string]any{
					"machine_id": "box",
					"session_id": "worker-1",
					"todo_id":    todo1,
					"recipients": []string{"oc_example_dm"},
					"topic":      "Task status update",
					"expires_at": time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339),
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	w1Comm := discoverAgentTools(t, svc, "box", "worker-1")
	w2Comm := discoverAgentTools(t, svc, "box", "worker-2")
	findDefer := func(reply assistantwire.MCPToolsReply, name string) (found, deferred bool) {
		for _, tool := range reply.Tools {
			if tool.Name == name {
				return true, tool.DeferLoading
			}
		}
		return false, false
	}
	if found, deferred := findDefer(w1Comm, "agent_communication"); !found || deferred {
		t.Fatalf("worker-1 with active communication grant: found=%v deferred=%v, want found=true deferred=false", found, deferred)
	}
	if found, deferred := findDefer(w2Comm, "agent_communication"); !found || !deferred {
		t.Fatalf("worker-2 without active communication grant: found=%v deferred=%v, want found=true deferred=true", found, deferred)
	}

	// 4. assistant.load_all_tools=true remains a clean opt-out keeping all permitted tools direct.
	if err := svc.UpdateToolSettings(ctx, func(v *toolscope.Settings) error {
		v.LoadAll(true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w1All := discoverAgentTools(t, svc, "box", "worker-1")
	if w1All.Folding {
		t.Fatal("load_all_tools=true must disable folding for supervised workers")
	}
	for _, tool := range w1All.Tools {
		if tool.DeferLoading {
			t.Errorf("load_all_tools=true deferred %s", tool.Name)
		}
	}
}

// TestSlimTaskHandoffPlacementConditionalClauses verifies end-to-end through task_plan that routine writable MCP
// leaf workers omit both task_spawn and the 4-tool repository-link paragraph, while coordinating work and explicit
// repository-management tasks render their respective clauses.
func TestSlimTaskHandoffPlacementConditionalClauses(t *testing.T) {
	dispatch := func(t *testing.T, workMode, prompt string) string {
		t.Helper()
		s, h := newReadonlyFollowupService(t)
		hub := &noReportChannelHub{
			readonlyFollowupHub: h,
			launchers:           []proto.Launcher{{Name: "claude", Agent: "claude"}},
			nodeExec:            "/opt/persona/personad",
		}
		s.Close()
		store := newDispositionTestStore()
		if err := store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "conv1"}); err != nil {
			t.Fatal(err)
		}
		devs := &noReportChannelDevices{
			legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: hub.readonlyFollowupHub},
			hub:                   hub,
		}
		svc := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return store }, Logf: safeTestLogf(t)})
		t.Cleanup(svc.Close)
		requireCleanupHTTP(t, svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]any{
			"prompt_worker_slim": true,
		})
		taskPayload := map[string]any{
			"title": "Slim handoff test", "readonly": false, "role": "worker", "machine": "box", "cwd": "/code/app",
			"workspace": "none", "permission": "bypassPermissions", "why": "Run on box",
			"user_requested": true, "prompt": prompt, "work_mode": workMode,
			"done_when": []string{"Report the result."},
		}
		if out, err := runToolJSON(t, svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{taskPayload}}); err != nil {
			t.Fatalf("task_plan: %s (%v)", out, err)
		}
		waitWorkspaceCond(t, "dispatched agent", func() bool { return h.cleanupStarts() == 1 })
		h.wsMu.Lock()
		startReq := h.backendStarts[0]
		h.wsMu.Unlock()
		rendered, _ := startReq["prompt"].(string)
		if instr, _ := startReq["task_instructions"].(string); instr != "" {
			rendered += "\n\n" + instr
		}
		return rendered
	}

	leaf := dispatch(t, "execute", "Fix the parser bug and run unit tests.")
	for _, omitted := range []string{"task_spawn", "todo_repositories_get", "todo_repository_links_add"} {
		if strings.Contains(leaf, omitted) {
			t.Errorf("routine leaf MCP execute worker should omit %q:\n%s", omitted, leaf)
		}
	}
	if !strings.Contains(leaf, "report_to_supervisor") || !strings.Contains(leaf, "delivery_pr") {
		t.Errorf("routine leaf MCP execute worker lost core reporting/delivery_pr:\n%s", leaf)
	}

	coord := dispatch(t, "coordinate", "Coordinate independent backend and frontend checks.")
	if !strings.Contains(coord, "task_spawn") {
		t.Errorf("coordinate worker should receive task_spawn guidance:\n%s", coord)
	}
	if strings.Contains(coord, "todo_repositories_get") {
		t.Errorf("coordinate worker without repo bindings should still omit repo-link clause:\n%s", coord)
	}

	repoMgmt := dispatch(t, "execute", "Register the verified PR links with todo_repository_links_add.")
	if !strings.Contains(repoMgmt, "todo_repositories_get") || !strings.Contains(repoMgmt, "todo_repository_links_add") {
		t.Errorf("repository-management worker should receive 4-tool repo-link guidance:\n%s", repoMgmt)
	}
}

// TestSlimTaskHandoffAgentStartInheritsCommittedTodoWorkMode verifies that direct agent_start bound to an
// existing todo_id loads that todo's committed brief WorkMode (matching tasks_placement.go), so coordinating
// to-dos keep task_spawn delegation guidance while execute to-dos keep omitting it.
func TestSlimTaskHandoffAgentStartInheritsCommittedTodoWorkMode(t *testing.T) {
	for _, tc := range []struct {
		name          string
		workMode      string
		wantTaskSpawn bool
	}{
		{name: "coordinate_keeps_task_spawn", workMode: "coordinate", wantTaskSpawn: true},
		{name: "execute_omits_task_spawn", workMode: "execute", wantTaskSpawn: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h := newReadonlyFollowupService(t)
			hub := &noReportChannelHub{
				readonlyFollowupHub: h,
				launchers:           []proto.Launcher{{Name: "claude", Agent: "claude"}},
				nodeExec:            "/opt/persona/personad",
			}
			s.Close()
			store := newDispositionTestStore()
			if err := store.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "conv1"}); err != nil {
				t.Fatal(err)
			}
			devs := &noReportChannelDevices{
				legacyFindingsDevices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: hub.readonlyFollowupHub},
				hub:                   hub,
			}
			svc := newService(assistant.Options{Hub: hub, Devices: devs, Store: func() assistant.Store { return store }, Logf: safeTestLogf(t)})
			t.Cleanup(svc.Close)
			requireCleanupHTTP(t, svc, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]any{
				"prompt_worker_slim": true,
			})

			// Create a real to-do with a committed brief of tc.workMode through task_plan.
			taskPayload := map[string]any{
				"title": "Committed brief target", "readonly": false, "role": "worker", "machine": "box", "cwd": "/code/app",
				"workspace": "none", "permission": "bypassPermissions", "why": "Run on box",
				"user_requested": true, "prompt": "Initial assignment.", "work_mode": tc.workMode,
				"done_when": []string{"Report the result."},
			}
			if out, err := runToolJSON(t, svc, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{taskPayload}}); err != nil {
				t.Fatalf("task_plan: %s (%v)", out, err)
			}
			waitWorkspaceCond(t, "initial planned agent", func() bool { return h.cleanupStarts() == 1 })
			todos, err := store.ListTodos(t.Context())
			if err != nil || len(todos) != 1 {
				t.Fatalf("ListTodos = %+v, err=%v (want 1)", todos, err)
			}
			todoID := todos[0].ID

			// Start an additional worker bound to that existing todo_id via direct agent_start.
			if out, err := runToolJSON(t, svc, "conv1", "agent_start", map[string]any{
				"todo_id":    todoID,
				"machine":    "box",
				"cwd":        "/code/app",
				"launcher":   "claude",
				"permission": "bypassPermissions",
				"prompt":     "Inspect the rollout status and summarize next actions.",
			}); err != nil {
				t.Fatalf("agent_start(todo_id=%s): %s (%v)", todoID, out, err)
			}
			waitWorkspaceCond(t, "direct agent_start worker", func() bool { return h.cleanupStarts() == 2 })
			h.wsMu.Lock()
			startReq := h.backendStarts[1]
			h.wsMu.Unlock()
			rendered, _ := startReq["prompt"].(string)
			if instr, _ := startReq["task_instructions"].(string); instr != "" {
				rendered += "\n\n" + instr
			}
			if got := strings.Contains(rendered, "task_spawn"); got != tc.wantTaskSpawn {
				t.Fatalf("agent_start(%s todo) task_spawn=%v, want %v:\n%s", tc.workMode, got, tc.wantTaskSpawn, rendered)
			}
		})
	}
}
