package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice/choicetest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type roleBoundaryStore struct {
	*reviewStore
	mu        sync.Mutex
	plans     map[string]db.TaskPlanRow
	planSaved func() // called once a new plan is saved, so before anything of it starts
}

func newRoleBoundaryStore(mem *platformtest.MemStore) *roleBoundaryStore {
	return &roleBoundaryStore{reviewStore: newReviewStore(mem), plans: map[string]db.TaskPlanRow{}}
}

func (s *roleBoundaryStore) CreateTaskPlan(_ context.Context, p db.TaskPlanRow) error {
	s.mu.Lock()
	s.plans[p.ID] = p
	s.mu.Unlock()
	if s.planSaved != nil {
		s.planSaved()
	}
	return nil
}

func (s *roleBoundaryStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok {
		return nil, db.ErrTaskPlanNotFound
	}
	cp := p
	return &cp, nil
}

func (s *roleBoundaryStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, id := range ids {
		if p, ok := s.plans[id]; ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *roleBoundaryStore) TaskPlans(_ context.Context, conv string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if conv == "" || p.Conversation == conv {
			out = append(out, p)
		}
	}
	return out, nil
}

// recordedStage is whether a pipeline has sessionID as the Agent of a stage and hands nothing over right now.
func (s *roleBoundaryStore) recordedStage(t *testing.T, sessionID string) bool {
	t.Helper()
	s.reviewStore.mu.Lock()
	defer s.reviewStore.mu.Unlock()
	for _, raw := range s.pipeRows {
		var p assistantwire.RolePipeline
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		if p.Delivery == nil && slices.ContainsFunc(p.StageSessions, func(ss assistantwire.RolePipelineStageSession) bool { return string(ss.SessionID) == sessionID }) {
			return true
		}
	}
	return false
}

// TaskPlansQueued lists every plan: the queue sweep skips those that wait for nothing.
func (s *roleBoundaryStore) TaskPlansQueued(ctx context.Context, _ time.Time) ([]db.TaskPlanRow, error) {
	return s.TaskPlans(ctx, "")
}

func (s *roleBoundaryStore) UpdateTaskPlan(_ context.Context, id, expect, state string, tasks json.RawMessage, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.plans[id]
	if !ok || (expect != "" && p.State != expect) {
		return false, nil
	}
	p.State = state
	if len(tasks) > 0 {
		p.Tasks = append(json.RawMessage(nil), tasks...)
	}
	p.UpdatedAt = now
	s.plans[id] = p
	return true, nil
}

func (s *roleBoundaryStore) StartedTaskPlansForTodo(_ context.Context, todoID string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if p.State == "started" && strings.Contains(string(p.Tasks), todoID) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *roleBoundaryStore) StartedTaskPlansForTodos(ctx context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []db.TaskPlanRow
	for _, p := range s.plans {
		if p.State != "started" {
			continue
		}
		for _, id := range ids {
			if strings.Contains(string(p.Tasks), id) {
				out = append(out, p)
				break
			}
		}
	}
	return out, nil
}

func (s *roleBoundaryStore) Feed(context.Context, string, time.Time, int) ([]db.FeedRow, error) {
	return nil, nil
}

func (s *roleBoundaryStore) MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}

type roleBoundaryHub struct {
	roleTestHub
	mu              sync.Mutex
	boundaryCapable bool
	dispatchEnabled bool
	codexLauncher   bool // the computers list a Codex launcher too
	startReceipts   bool // the node keeps start receipts, so a start it misses waits in the queue
	boxOffline      bool
	starts          []map[string]any
	startCh         chan struct{}
	startGate       chan struct{} // while set, a start waits until it closes
	nextSeq         int
}

// holdStarts keeps new Agents from starting until the returned func is called.
func (h *roleBoundaryHub) holdStarts() (release func()) {
	gate := make(chan struct{})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.startGate = gate
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.startGate = nil
		close(gate)
	}
}

func (h *roleBoundaryHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.roleTestHub.Hello(ctx)
	h.mu.Lock()
	if h.dispatchEnabled {
		on := true
		hello.Agents.Dispatch.Enabled = &on
	}
	h.mu.Unlock()
	return hello, err
}

func (h *roleBoundaryHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceDevicesList:
		h.mu.Lock()
		capOn, boxOn, receipts := h.boundaryCapable, !h.boxOffline, h.startReceipts
		h.mu.Unlock()
		return json.Marshal(map[string]any{"devices": []assistantwire.Device{
			{ID: "server", Name: "Server", Kind: "local", Home: "/home/server", Online: true, Reachable: true, ClaudeVersion: "2.1.0", BoundaryConstraints: capOn},
			{ID: "box", Name: "Box", Kind: "ssh", Home: "/home/box", Online: boxOn, Reachable: boxOn, StartIdempotency: receipts, ClaudeVersion: "2.1.0", BoundaryConstraints: capOn},
		}})
	case assistantwire.DeviceLaunchersList:
		launchers := []proto.Launcher{
			{Name: "claude", Model: "claude-sonnet-4-6"},
			{Name: "isoline-claude", Model: "claude-opus-4-6"},
		}
		if h.codexLauncher {
			launchers = append(launchers, proto.Launcher{Name: "codex", Agent: "codex"})
		}
		return json.Marshal(map[string]any{"launchers": launchers})
	case "workspace.resolve":
		return json.Marshal(proto.Workspace{ID: "/code/app", Cwd: "/code/app", Available: true})
	case "worktree.status":
		return json.Marshal(proto.WorktreeStatus{Path: "/code/app", Branch: "main"})
	case assistantwire.DeviceWorktreePrepare:
		return json.Marshal(proto.WorktreePrepare{Path: "/code/app/.worktrees", WorkspaceReceipts: true})
	case assistantwire.DeviceWorktreeCreate:
		return json.Marshal(proto.WorktreeCreateResult{Path: "/code/app/wt-dev"})
	case assistantwire.DeviceSessionsList:
		h.roleTestHub.mu.Lock()
		var sessions []proto.Session
		for _, sess := range h.roleTestHub.sessions {
			if p.Device == "" || sess.MachineID == p.Device {
				sessions = append(sessions, sess)
			}
		}
		h.roleTestHub.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": sessions})
	case assistantwire.DeviceSessionGet:
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(p.Params, &in)
		h.roleTestHub.mu.Lock()
		defer h.roleTestHub.mu.Unlock()
		for _, sess := range h.roleTestHub.sessions {
			if (p.Device == "" || sess.MachineID == p.Device) && sess.SessionID == in.SessionID {
				return json.Marshal(map[string]any{"ok": true, "session": sess})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistantwire.DeviceSessionStart:
		var params map[string]any
		_ = json.Unmarshal(p.Params, &params)
		launcher, _ := params["launcher"].(string)
		if launcher == "" {
			launcher = "claude"
		}
		h.mu.Lock()
		gate := h.startGate
		h.mu.Unlock()
		if gate != nil {
			<-gate
		}
		h.mu.Lock()
		h.nextSeq++
		sid := fmt.Sprintf("rp-sess-%d", h.nextSeq)
		h.starts = append(h.starts, params)
		ch := h.startCh
		h.mu.Unlock()
		sess := proto.Session{
			SessionID: sid, MachineID: p.Device, Cwd: "/code/app", Launcher: launcher, Agent: "claude", Status: proto.StatusWorking,
		}
		if launcher == "codex" {
			sess.Agent = launcher
		}
		h.roleTestHub.mu.Lock()
		h.roleTestHub.sessions = append(h.roleTestHub.sessions, sess)
		h.roleTestHub.mu.Unlock()
		if ch != nil {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		return json.Marshal(map[string]any{"session": sess})
	}
	return h.roleTestHub.DeviceCall(ctx, p)
}

func (h *roleBoundaryHub) startCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.starts)
}

func (h *roleBoundaryHub) startAt(i int) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.starts[i]
}

var rpPlanIDRe = regexp.MustCompile(`plan_[0-9a-f]+`)

func (h *roleBoundaryHub) waitStarts(t *testing.T, want int) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for h.startCount() < want {
		select {
		case <-h.startCh:
		case <-timer.C:
			t.Fatalf("timed out waiting for %d role_pipeline worker start(s), got %d", want, h.startCount())
		}
	}
}

// linksSession is whether a to-do of the list has sessionID among its Agents. The pipeline in the same answer can name the
// session a moment earlier, when nobody receives its reports yet.
func linksSession(t *testing.T, list []byte, sessionID string) bool {
	t.Helper()
	var body struct {
		Todos []struct {
			Agents []struct {
				SessionID string `json:"session_id"`
			} `json:"agents"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(list, &body); err != nil {
		t.Fatal(err)
	}
	for _, todo := range body.Todos {
		for _, agent := range todo.Agents {
			if agent.SessionID == sessionID {
				return true
			}
		}
	}
	return false
}

func waitLinkedSession(t *testing.T, svc *assistant.Service, hub *roleBoundaryHub, wantSession string) {
	t.Helper()
	bch := hub.watchBroadcasts()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		req.Header.Set(assistantwire.RoleHeader, "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		if w.Code == http.StatusOK && linksSession(t, w.Body.Bytes(), wantSession) {
			return
		}
		select {
		case <-bch:
		case <-timer.C:
			t.Fatalf("timed out waiting for todo to link %s; last /api/v1/todos=%s", wantSession, w.Body.String())
		}
	}
}

func TestRolePipelineWorkerInheritsBoundaryConstraints(t *testing.T) {
	ctx := context.Background()
	hub := &roleBoundaryHub{boundaryCapable: true, startCh: make(chan struct{}, 8)}
	hub.setSessions([]proto.Session{
		{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	})
	mem := &platformtest.MemStore{}
	on := true
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", Features: choicetest.Trial("collaboration_roles", on), Prompt: standardPrompt(),
	}); err != nil {
		t.Fatal(err)
	}
	roles := map[string]assistantwire.ModelTier{
		"codeinsight": {Launcher: "claude", DisplayName: "Code Insight"},
		"dev":         {Launcher: "isoline-claude", DisplayName: "Developer"},
		"review":      {Launcher: "claude", DisplayName: "Reviewer"},
	}
	if err := mem.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
		t.Fatal(err)
	}
	st := newRoleBoundaryStore(mem)
	svc := assistant.New(assistant.Options{
		Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return st },
		Logf: func(string, ...any) {}, Modules: kernel.Builtin(), ID: "assistant",
	})
	put := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"collaboration_roles":true}`))
	put.Header.Set(assistantwire.ManagerHeader, "assistant")
	put.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, put)
	if w.Code != http.StatusOK {
		t.Fatalf("enable collaboration roles: %d %s", w.Code, w.Body.String())
	}

	args, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title": "Pipeline boundary task", "readonly": false, "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none", "permission": "bypassPermissions",
		"why": "box has the repo", "user_requested": true,
		"prompt":    "Audit and patch docs only.",
		"goal":      "Docs-only patch",
		"done_when": []string{"Docs patched"},
		"boundary_constraints": map[string]any{
			"no_git_push_merge": true,
			"no_outward_send":   true,
			"writable_roots":    []string{"/code/app/docs"},
			"denied_tools":      []string{"task_spawn"},
		},
		"role_pipeline": map[string]any{
			"enabled": true,
			"stages": []map[string]any{
				{"role": "@codeinsight", "prompt": "Investigate docs.", "readonly": true},
				{"role": "@dev", "prompt": "Update docs."},
				{"role": "@review", "prompt": "Review docs.", "readonly": true},
			},
		},
	}}})
	res := svc.Tool(ctx, assistant.ToolCall{
		Name: "task_plan", MachineID: "server", SessionID: "conv1", Arguments: args,
	})
	if res.IsError {
		t.Fatalf("task_plan with role_pipeline + boundary_constraints failed: %s", toolResultText(res))
	}
	planID := rpPlanIDRe.FindString(toolResultText(res))
	if planID == "" {
		t.Fatalf("missing plan id in output: %s", toolResultText(res))
	}

	// Start the plan if it waits on owner Start confirmation.
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
	startReq.Header.Set(assistantwire.ManagerHeader, "assistant")
	startReq.Header.Set(assistantwire.RoleHeader, "full")
	sw := httptest.NewRecorder()
	svc.ServeHTTP(sw, startReq)

	hub.waitStarts(t, 1)
	waitLinkedSession(t, svc, hub, "rp-sess-1")

	// Stage 0 (read-only) worker MUST receive boundary_constraints in session.start.
	stage0Params := hub.startAt(0)
	rawBC, err := json.Marshal(stage0Params[proto.ParamBoundaryConstraints])
	if err != nil {
		t.Fatal(err)
	}
	var gotBC proto.BoundaryConstraints
	if err := json.Unmarshal(rawBC, &gotBC); err != nil || !gotBC.NoGitPushMerge || !gotBC.NoOutwardSend || len(gotBC.WritableRoots) != 1 || gotBC.WritableRoots[0] != "/code/app/docs" {
		t.Fatalf("stage 0 role_pipeline worker missing boundary_constraints: %s (%v)", rawBC, err)
	}

	// Advance Stage 0 -> Stage 1 (writable @dev) via worker report_to_supervisor and verify Stage 1 also inherits boundary_constraints.
	reportArgs, _ := json.Marshal(map[string]any{
		"kind":         "done",
		"text":         "Investigation complete.",
		"artifact_ref": "findings.md",
		"findings":     []string{},
	})
	mcpReq, _ := json.Marshal(map[string]any{
		"session_id": "rp-sess-1",
		"name":       "report_to_supervisor",
		"args":       json.RawMessage(reportArgs),
		"assistant":  false,
	})
	rawOut, handled, err := svc.NodeRequest(ctx, "box", "mcp.call", mcpReq)
	if err != nil || !handled {
		t.Fatalf("stage 0 report_to_supervisor NodeRequest failed: handled=%t err=%v", handled, err)
	}
	repRes, ok := rawOut.(proto.ToolResult)
	if !ok || repRes.IsError {
		t.Fatalf("stage 0 report_to_supervisor failed: %#v", rawOut)
	}
	hub.waitStarts(t, 2)
	waitLinkedSession(t, svc, hub, "rp-sess-2")
	stage1Params := hub.startAt(1)
	rawBC1, err := json.Marshal(stage1Params[proto.ParamBoundaryConstraints])
	if err != nil {
		t.Fatal(err)
	}
	var gotBC1 proto.BoundaryConstraints
	if err := json.Unmarshal(rawBC1, &gotBC1); err != nil || !gotBC1.NoGitPushMerge || !gotBC1.NoOutwardSend || len(gotBC1.WritableRoots) != 1 || gotBC1.WritableRoots[0] != "/code/app/docs" {
		t.Fatalf("stage 1 role_pipeline worker missing boundary_constraints: %s (%v)", rawBC1, err)
	}

	// Advance Stage 1 -> Stage 2 (read-only @review, where confirmed == nil in resolveRoleWorker/startRoleWorker)
	// and verify Stage 2 also inherits boundary_constraints from the task brief/plan.
	head := strings.Repeat("a", 40)
	report1Args, _ := json.Marshal(map[string]any{
		"kind":     "done",
		"text":     "Docs patched.",
		"head":     head,
		"findings": []string{},
	})
	mcpReq1, _ := json.Marshal(map[string]any{
		"session_id": "rp-sess-2",
		"name":       "report_to_supervisor",
		"args":       json.RawMessage(report1Args),
		"assistant":  false,
	})
	rawOut1, handled1, err := svc.NodeRequest(ctx, "box", "mcp.call", mcpReq1)
	if err != nil || !handled1 {
		t.Fatalf("stage 1 report_to_supervisor NodeRequest failed: handled=%t err=%v", handled1, err)
	}
	repRes1, ok := rawOut1.(proto.ToolResult)
	if !ok || repRes1.IsError {
		t.Fatalf("stage 1 report_to_supervisor failed: %#v", rawOut1)
	}
	hub.waitStarts(t, 3)
	stage2Params := hub.startAt(2)
	rawBC2, err := json.Marshal(stage2Params[proto.ParamBoundaryConstraints])
	if err != nil {
		t.Fatal(err)
	}
	var gotBC2 proto.BoundaryConstraints
	if err := json.Unmarshal(rawBC2, &gotBC2); err != nil || !gotBC2.NoGitPushMerge || !gotBC2.NoOutwardSend || len(gotBC2.WritableRoots) != 1 || gotBC2.WritableRoots[0] != "/code/app/docs" {
		t.Fatalf("stage 2 read-only role_pipeline worker missing boundary_constraints: %s (%v)", rawBC2, err)
	}
}
