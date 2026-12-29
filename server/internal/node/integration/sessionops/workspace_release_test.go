package sessionops_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func prepareManagedWorkspaceForSession(t *testing.T, n *testNode, wsID, opID, useID, sessionID string) (taskworkspace.Request, string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(filepath.Dir(n.codexHome))
	if err != nil {
		t.Fatal(err)
	}
	source := workspacenaming.Source{
		Manager:      "mgr_test",
		TodoID:       "todo_" + wsID,
		MachineID:    "box",
		Title:        "Rework task",
		PlannedAt:    time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC),
		Timezone:     "UTC",
		Rules:        workspacenaming.Defaults(),
		Layout:       repository.LayoutContainer,
		Repositories: repository.PreparationSnapshot{SchemaVersion: 1, Manager: "mgr_test", TodoID: "todo_" + wsID, Repositories: []repository.PreparationRepository{}},
	}
	preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: home, PersonaHome: filepath.Join(home, ".persona")})
	if preview.Plan == nil {
		t.Fatalf("resolve naming plan: %+v", preview)
	}
	plan := *preview.Plan
	root := plan.RootPath
	req := taskworkspace.Request{
		WorkspaceID:  wsID,
		OperationID:  opID,
		UseID:        useID,
		Plan:         plan,
		TaskDispatch: true,
	}
	callWS := func(verb string, r taskworkspace.Request) taskworkspace.Record {
		t.Helper()
		rep := n.call(taskworkspace.MethodPrefix+verb, r)
		if rep.result == "" {
			t.Fatalf("task.workspace.%s failed: %+v", verb, rep)
		}
		var out taskworkspace.Record
		if err := json.Unmarshal([]byte(rep.result), &out); err != nil {
			t.Fatalf("decode task.workspace.%s: %v (%s)", verb, err, rep.result)
		}
		return out
	}
	if ready := callWS("prepare", req); ready.State != "ready" || ready.Error != nil {
		t.Fatalf("prepare: state=%q err=%+v", ready.State, ready.Error)
	}
	if acq := callWS("acquire", req); acq.Error != nil {
		t.Fatalf("acquire: %+v", acq.Error)
	}
	receiptPath := filepath.Join(filepath.Dir(n.socket), "task-workspaces", taskworkspace.Hash(wsID), "receipt.json")
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["launch"] = taskworkspace.Launch{UseID: useID, SessionID: sessionID, TaskDispatch: true}
	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receiptPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	return req, root
}

func writeCodexRollout(t *testing.T, codexHome, id, cwd string, completed bool) string {
	t.Helper()
	now := time.Now().UTC().Add(-2 * time.Second).Format(time.RFC3339Nano)
	dir := filepath.Join(codexHome, "sessions", "2026", "12", "28")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-12-28T00-00-00-"+id+".jsonl")
	body := fmt.Sprintf(
		"{\"timestamp\":%q,\"type\":\"session_meta\",\"payload\":{\"id\":%q,\"timestamp\":%q,\"cwd\":%q,\"originator\":\"codex_cli_rs\",\"source\":\"cli\"}}\n"+
			"{\"timestamp\":%q,\"type\":\"event_msg\",\"payload\":{\"type\":\"task_started\"}}\n",
		now, id, now, cwd, now,
	)
	if completed {
		body += fmt.Sprintf("{\"timestamp\":%q,\"type\":\"event_msg\",\"payload\":{\"type\":\"task_complete\"}}\n", now)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeCompletedCodexRollout(t *testing.T, codexHome, id, cwd string) {
	t.Helper()
	writeCodexRollout(t, codexHome, id, cwd, true)
}

func callTaskWorkspace(t *testing.T, n *testNode, verb string, req taskworkspace.Request) taskworkspace.Record {
	t.Helper()
	rep := n.call(taskworkspace.MethodPrefix+verb, req)
	if rep.result == "" {
		t.Fatalf("task.workspace.%s failed: %+v", verb, rep)
	}
	var out taskworkspace.Record
	if err := json.Unmarshal([]byte(rep.result), &out); err != nil {
		t.Fatalf("decode task.workspace.%s: %v (%s)", verb, err, rep.result)
	}
	return out
}

// Regression for #46158: after a short Codex implementation stage completes and
// exits its terminal (leaving the shell pane open) within the initial start
// window, explicit release must clear the stopped launch lease so rework can
// reacquire the workspace, while a genuinely live agent stays strictly blocked.
func TestWorkspaceReleaseStoppedCodexShortStageAndLiveSafety(t *testing.T) {
	n := startNodeWith(t, nil, nil)
	h := n.listenTerminal()
	n.configure()

	req, root := prepareManagedWorkspaceForSession(t, n, "ws_rework_short", "op_rework_short", "launch_impl_1", thread)
	writeCompletedCodexRollout(t, n.codexHome, thread, root)

	// Start with Codex actively running in the terminal pane inside the initial start window.
	h.mu.Lock()
	h.agentCwd = root
	h.agentLeft = false
	h.mu.Unlock()
	n.restart(func(saved map[string]any) {
		saved[thread] = map[string]any{
			"pane":       pane,
			"launcher":   "codex",
			"cwd":        root,
			"started_at": time.Now().UTC().Format(time.RFC3339Nano),
		}
	})
	n.configure()

	// While Codex is live in the pane, release MUST refuse with worktree_in_use.
	if blocked := callTaskWorkspace(t, n, "release", req); blocked.Error == nil || blocked.Error.Code != "worktree_in_use" {
		t.Fatalf("live codex agent released workspace: %+v", blocked)
	}

	// Codex exits the pane (leaving the kept shell pane open) with no StopCause recorded
	// and StartedAt still well inside the 4m30s startWait window.
	h.mu.Lock()
	h.agentLeft = true
	h.mu.Unlock()
	n.untilRow("codex history offline after exit", thread, func(row proto.Session) bool {
		return row.SourceKind == "codex_history" && row.Status == proto.StatusOffline
	})

	released := callTaskWorkspace(t, n, "release", req)
	if released.Error != nil || released.Launch != nil || len(released.Uses) != 0 {
		t.Fatalf("stopped short-stage codex launch did not release: %+v", released)
	}

	// Rework can immediately acquire the same workspace with a fresh launch use.
	reworkReq := req
	reworkReq.UseID = "launch_rework_2"
	if acq := callTaskWorkspace(t, n, "acquire", reworkReq); acq.Error != nil {
		t.Fatalf("rework acquire after release failed: %+v", acq.Error)
	}
}

// Regression for #46158: when Codex uses a shared app-server daemon, stopping
// the terminal records StopCause while the daemon keeps the finished thread
// cached idle. Release must succeed once stopped and idle, yet still block when
// no StopCause was recorded or while an app-server turn is active.
func TestWorkspaceReleaseStoppedCodexSharedAppServerDaemon(t *testing.T) {
	n := startNodeWith(t, nil, nil)
	h := n.listenTerminal()
	srv := n.startAppServer("Codex Shared", "turn-1")
	n.configure(srv.as("srv-shared"))

	req, root := prepareManagedWorkspaceForSession(t, n, "ws_rework_daemon", "op_rework_daemon", "launch_impl_daemon", thread)
	writeCompletedCodexRollout(t, n.codexHome, thread, root)

	h.mu.Lock()
	h.agentCwd = root
	h.agentLeft = true
	h.mu.Unlock()

	// Case 1: Active turn on app-server even with StopCause saved MUST stay blocked.
	n.restart(func(saved map[string]any) {
		saved[thread] = map[string]any{
			"pane":          pane,
			"launcher":      "codex",
			"cwd":           root,
			"started_at":    time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano),
			"stop_cause":    string(proto.StopTaskCompleted),
			"stop_cause_at": time.Now().UnixNano(),
		}
	})
	n.configure(srv.as("srv-shared"))
	srv.joined()
	if blocked := callTaskWorkspace(t, n, "release", req); blocked.Error == nil || blocked.Error.Code != "worktree_in_use" {
		t.Fatalf("active app-server turn released workspace: %+v", blocked)
	}

	// Case 2: Turn finishes (thread cached idle on shared daemon), still no StopCause -> MUST stay blocked.
	srv.end("turn-1")
	n.restart(func(saved map[string]any) {
		saved[thread] = map[string]any{
			"pane":       pane,
			"launcher":   "codex",
			"cwd":        root,
			"started_at": time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano),
		}
	})
	n.configure(srv.as("srv-shared"))
	srv.joined()
	if blocked := callTaskWorkspace(t, n, "release", req); blocked.Error == nil || blocked.Error.Code != "worktree_in_use" {
		t.Fatalf("open idle app-server thread without StopCause released workspace: %+v", blocked)
	}

	// Case 3: Idle shared daemon with StopCause saved, but rollout has a fresh
	// unclosed open turn -> MUST stay blocked.
	rolloutPath := writeCodexRollout(t, n.codexHome, thread, root, false)
	n.restart(func(saved map[string]any) {
		saved[thread] = map[string]any{
			"pane":          pane,
			"launcher":      "codex",
			"cwd":           root,
			"started_at":    time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano),
			"stop_cause":    string(proto.StopTaskCompleted),
			"stop_cause_at": time.Now().UnixNano(),
		}
	})
	n.configure(srv.as("srv-shared"))
	srv.joined()
	if blocked := callTaskWorkspace(t, n, "release", req); blocked.Error == nil || blocked.Error.Code != "worktree_in_use" {
		t.Fatalf("idle shared daemon with fresh open turn released workspace: %+v", blocked)
	}

	// Case 4: Idle shared daemon with StopCause saved, but rollout file is absent
	// (src.path == "") -> MUST fail closed.
	if err := os.Remove(rolloutPath); err != nil {
		t.Fatal(err)
	}
	n.restart(func(saved map[string]any) {
		saved[thread] = map[string]any{
			"pane":          pane,
			"launcher":      "codex",
			"cwd":           root,
			"started_at":    time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano),
			"stop_cause":    string(proto.StopTaskCompleted),
			"stop_cause_at": time.Now().UnixNano(),
		}
	})
	n.configure(srv.as("srv-shared"))
	srv.joined()
	if blocked := callTaskWorkspace(t, n, "release", req); blocked.Error == nil || blocked.Error.Code != "worktree_in_use" {
		t.Fatalf("idle shared daemon with missing rollout path released workspace: %+v", blocked)
	}

	// Case 5: Completed rollout and idle shared daemon with StopCause saved, but
	// another configured server for the same CODEX_HOME is unreachable/unconnected
	// -> MUST fail closed.
	writeCompletedCodexRollout(t, n.codexHome, thread, root)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()
	unreachable := proto.CodexServer{ID: "srv-unreachable", Home: n.codexHome, Endpoint: "ws://" + closedAddr}
	n.restart(func(saved map[string]any) {
		saved[thread] = map[string]any{
			"pane":          pane,
			"launcher":      "codex",
			"cwd":           root,
			"started_at":    time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano),
			"stop_cause":    string(proto.StopTaskCompleted),
			"stop_cause_at": time.Now().UnixNano(),
		}
	})
	n.configure(srv.as("srv-shared"), unreachable)
	srv.joined()
	if blocked := callTaskWorkspace(t, n, "release", req); blocked.Error == nil || blocked.Error.Code != "worktree_in_use" {
		t.Fatalf("unconnected configured server for same CODEX_HOME released workspace: %+v", blocked)
	}

	// Case 6: Explicit stop recorded (StopTaskCompleted) with completed rollout,
	// all configured servers connected and idle -> MUST release.
	n.restart(func(saved map[string]any) {
		saved[thread] = map[string]any{
			"pane":          pane,
			"launcher":      "codex",
			"cwd":           root,
			"started_at":    time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano),
			"stop_cause":    string(proto.StopTaskCompleted),
			"stop_cause_at": time.Now().UnixNano(),
		}
	})
	n.configure(srv.as("srv-shared"))
	srv.joined()
	released := callTaskWorkspace(t, n, "release", req)
	if released.Error != nil || released.Launch != nil || len(released.Uses) != 0 {
		t.Fatalf("stopped codex session cached idle on shared app-server did not release: %+v", released)
	}

	reworkReq := req
	reworkReq.UseID = "launch_rework_daemon_2"
	if acq := callTaskWorkspace(t, n, "acquire", reworkReq); acq.Error != nil {
		t.Fatalf("rework acquire after shared-daemon release failed: %+v", acq.Error)
	}
}
