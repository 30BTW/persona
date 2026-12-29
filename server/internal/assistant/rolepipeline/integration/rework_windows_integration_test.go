package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

type windowsReworkHub struct {
	roleTestHub
	mu            sync.Mutex
	starts        []map[string]any
	startCh       chan struct{}
	worktreeCalls int
	nextSeq       int
	implCwd       string
	reviewCwd     string
}

func (h *windowsReworkHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": []assistantwire.Device{
			{ID: "server", Name: "Server", Kind: "local", Home: "/home/server", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
			{ID: "windows-local", Name: "Windows Local", Kind: "local", Home: `E:\AI_Data\PersonaHome`, Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		}})
	case assistantwire.DeviceLaunchersList:
		return json.Marshal(map[string]any{"launchers": []proto.Launcher{
			{Name: "codex", Agent: "codex"},
		}})
	case "workspace.resolve":
		return json.Marshal(proto.Workspace{ID: h.implCwd, Cwd: h.implCwd, Available: true})
	case "worktree.status":
		return json.Marshal(proto.WorktreeStatus{Path: h.implCwd, Branch: "fix/46158"})
	case assistantwire.DeviceWorktreePrepare:
		h.mu.Lock()
		h.worktreeCalls++
		h.mu.Unlock()
		return json.Marshal(proto.WorktreePrepare{Path: `E:\AI_Data\PersonaHome\workspace`, WorkspaceReceipts: true})
	case assistantwire.DeviceWorktreeCreate:
		h.mu.Lock()
		h.worktreeCalls++
		h.mu.Unlock()
		return json.Marshal(proto.WorktreeCreateResult{Path: h.implCwd})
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
		h.mu.Lock()
		h.nextSeq++
		seq := h.nextSeq
		sid := fmt.Sprintf("01a2bbe9-30c8-7b41-b420-f5206d8896b%d", seq)
		h.starts = append(h.starts, params)
		ch := h.startCh
		h.mu.Unlock()
		cwd, _ := params["cwd"].(string)
		if seq == 2 {
			// Stage 1 (@review) reports a Windows path spelling variant (verbatim prefix, lowercase, trailing slash).
			cwd = h.reviewCwd
		}
		sess := proto.Session{
			SessionID: sid, MachineID: p.Device, Cwd: cwd, Launcher: "codex", Agent: "codex",
			Status: proto.StatusWorking, PermissionMode: fmt.Sprint(params["permission_mode"]),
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

func (h *windowsReworkHub) waitStarts(t *testing.T, want int) {
	t.Helper()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	for {
		h.mu.Lock()
		n := len(h.starts)
		h.mu.Unlock()
		if n >= want {
			return
		}
		select {
		case <-h.startCh:
		case <-deadline.C:
			h.mu.Lock()
			starts := append([]map[string]any(nil), h.starts...)
			h.mu.Unlock()
			t.Fatalf("timed out waiting for %d starts, got %d (%+v)", want, len(starts), starts)
		}
	}
}

func (h *windowsReworkHub) startAt(i int) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.starts[i]
}

// Regression for #46158: in a multi-role Codex pipeline (implement -> review ->
// verdict: changes -> rework) on Windows, when Stage 1 reports a Windows path
// spelling variant (verbatim prefix / case / trailing separator) of Stage 0's
// task worktree, automatic rework must reuse the existing worktree (0 extra
// worktree.create calls) and start the rework implementer cleanly.
func TestRolePipelineWindowsVerdictChangesReworkReusesWorktree(t *testing.T) {
	const (
		implCwd   = `E:\AI_Data\PersonaHome\workspace\task-todo_ea038e7951b00201`
		reviewCwd = `\\?\e:\ai_data\personahome\workspace\task-todo_ea038e7951b00201\`
	)
	ctx := t.Context()
	hub := &windowsReworkHub{
		startCh:   make(chan struct{}, 16),
		implCwd:   implCwd,
		reviewCwd: reviewCwd,
	}
	hub.setSessions([]proto.Session{{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
		Cwd: "/home/server/.persona/assistant", PermissionMode: dispatchcap.TierFullAccess,
	}})

	mem := &platformtest.MemStore{}
	on, off := true, false
	if err := mem.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "conv1", CollaborationRoles: &on, PromptDirect: &off,
		PermissionTier: dispatchcap.TierFullAccess, DefaultPermissionMode: dispatchcap.TierFullAccess,
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1,
		Profiles: []assistantwire.ModelProfile{{
			ID:   "win-codex",
			Name: "Windows Codex",
			Tiers: map[string]assistantwire.ModelTier{
				"dev":    {Launcher: "codex", DisplayName: "Developer"},
				"review": {Launcher: "codex", DisplayName: "Reviewer", Readonly: true},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "win-codex"}); err != nil {
		t.Fatal(err)
	}
	st := newRoleBoundaryStore(mem)
	svc := assistant.New(assistant.Options{
		Hub: hub, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return st },
		Logf: t.Logf, Modules: kernel.Builtin(), ID: "assistant",
	})
	defer svc.Close()

	// 1. Plan and start the 2-stage Windows Codex pipeline (@dev -> @review).
	planArgs, _ := json.Marshal(map[string]any{"tasks": []map[string]any{{
		"title":          "Windows Codex rework task",
		"readonly":       false,
		"role":           "worker",
		"machine":        "windows-local",
		"cwd":            implCwd,
		"workspace":      "none",
		"why":            "windows-local has the worktree",
		"user_requested": true,
		"prompt":         "Implement and review on Windows.",
		"done_when":      []string{"Review passes"},
		"role_pipeline": map[string]any{
			"enabled": true,
			"stages": []map[string]any{
				{"role": "@dev", "prompt": "Implement the fix.", "worktree": true},
				{"role": "@review", "prompt": "Review the fix.", "readonly": true},
			},
		},
	}}})
	planRes := svc.Tool(ctx, assistant.ToolCall{
		Name: "task_plan", MachineID: "server", SessionID: "conv1", Arguments: planArgs,
	})
	if planRes.IsError {
		t.Fatalf("task_plan failed: %s", toolResultText(planRes))
	}
	planID := rpPlanIDRe.FindString(toolResultText(planRes))
	if planID == "" {
		t.Fatalf("missing plan id in output: %s", toolResultText(planRes))
	}
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
	startReq.Header.Set(assistantwire.ManagerHeader, "assistant")
	startReq.Header.Set(assistantwire.RoleHeader, "full")
	sw := httptest.NewRecorder()
	svc.ServeHTTP(sw, startReq)

	// Stage 0 (@dev) starts in implCwd.
	waitLinked := func(sessionID string) {
		t.Helper()
		bch := hub.watchBroadcasts()
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		for {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
			req.Header.Set(assistantwire.ManagerHeader, "assistant")
			w := httptest.NewRecorder()
			svc.ServeHTTP(w, req)
			if w.Code == http.StatusOK && strings.Contains(w.Body.String(), sessionID) {
				return
			}
			select {
			case <-bch:
			case <-timer.C:
				t.Fatalf("timed out waiting for session %s to link to todo", sessionID)
			}
		}
	}
	hub.waitStarts(t, 1)
	const stage0Session = "01a2bbe9-30c8-7b41-b420-f5206d8896b1"
	const stage1Session = "01a2bbe9-30c8-7b41-b420-f5206d8896b2"
	waitLinked(stage0Session)
	report := func(sessionID string, body map[string]any) {
		t.Helper()
		rawArgs, _ := json.Marshal(body)
		mcpReq, _ := json.Marshal(map[string]any{
			"session_id": sessionID, "name": "report_to_supervisor",
			"args": json.RawMessage(rawArgs), "assistant": false,
		})
		rawOut, handled, err := svc.NodeRequest(ctx, "windows-local", "mcp.call", mcpReq)
		if err != nil || !handled {
			t.Fatalf("report_to_supervisor(%s) failed: handled=%t err=%v", sessionID, handled, err)
		}
		if repRes, ok := rawOut.(proto.ToolResult); !ok || repRes.IsError {
			t.Fatalf("report_to_supervisor(%s) error: %#v", sessionID, rawOut)
		}
	}

	// Mark Stage 0 completed and stopped (offline), handing off to Stage 1 (@review).
	head := strings.Repeat("b", 40)
	report(stage0Session, map[string]any{
		"kind": "done", "text": "Implementation complete.", "head": head, "findings": []string{},
	})
	hub.waitStarts(t, 2)
	waitLinked(stage1Session)
	hub.roleTestHub.mu.Lock()
	for i := range hub.roleTestHub.sessions {
		if hub.roleTestHub.sessions[i].SessionID == stage0Session {
			hub.roleTestHub.sessions[i].Status = proto.StatusOffline
			hub.roleTestHub.sessions[i].SourceKind = "codex_history"
		}
	}
	hub.roleTestHub.mu.Unlock()

	hub.mu.Lock()
	wtBeforeRework := hub.worktreeCalls
	hub.mu.Unlock()

	// Stage 1 (@review) reports verdict: changes -> automatic rework back to Stage 0 (@dev).
	report(stage1Session, map[string]any{
		"kind": "done", "text": "Rework requested.", "head": head,
		"verdict":  "changes",
		"evidence": []string{"Release must clear stopped short-stage Codex launches."},
	})
	hub.waitStarts(t, 3)

	hub.mu.Lock()
	wtAfterRework := hub.worktreeCalls
	hub.mu.Unlock()
	if wtAfterRework != wtBeforeRework {
		t.Fatalf("rework created nested worktree (%d -> %d calls) instead of reusing Windows checkout", wtBeforeRework, wtAfterRework)
	}
	reworkStart := hub.startAt(2)
	gotCwd, _ := reworkStart["cwd"].(string)
	if !strings.EqualFold(strings.TrimSuffix(strings.TrimPrefix(gotCwd, `\\?\`), `\`), implCwd) {
		t.Fatalf("rework start cwd = %q, want equivalent of %q", gotCwd, implCwd)
	}
	if reworkStart["enforce_readonly"] == true || reworkStart["readonly"] == true {
		t.Fatalf("rework start unexpectedly read-only: %+v", reworkStart)
	}
}
