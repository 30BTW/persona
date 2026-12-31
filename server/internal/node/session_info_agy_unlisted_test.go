//go:build !node_shard || node_session

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func writeAgyTestTranscript(t *testing.T, rootDir, conv, body string) string {
	t.Helper()
	path := filepath.Join(rootDir, "brain", conv, filepath.FromSlash(agyTranscriptPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir transcript dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	return path
}

func waitRuntimeCond(t *testing.T, what string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-tick.C:
			if cond() {
				return
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func waitRuntimeListed(t *testing.T, n *Node, rtID string) {
	t.Helper()
	waitRuntimeCond(t, "runtime "+rtID+" initial sessions list", func() bool {
		n.runtimes.mu.Lock()
		defer n.runtimes.mu.Unlock()
		for _, h := range n.runtimes.conns {
			if h.id() == rtID && h.listedSessions() {
				return true
			}
		}
		return false
	})
}

func dialTestAgyCompanion(t *testing.T, n *Node, agedOutID string) *fakeRuntime {
	t.Helper()
	agy := dialRuntime(t, n, map[string]any{
		"runtime": "agy",
		"name":    "Antigravity",
		"agent":   "agy",
		"version": "test",
		"caps":    map[string]any{"start": true, "send": true, "interrupt": true, "close": true},
	})
	agy.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.items" {
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(params, &p)
			if p.SessionID == agedOutID {
				return map[string]any{"items": []any{}, "to_seq": 1}, nil
			}
			return nil, &rpc.Error{Code: codeNotFound, Message: "Antigravity session not found"}
		}
		return map[string]any{"ok": true}, nil
	}
	return agy
}

func TestUnlistedAgySessionInfoEnrichesVerifiedOfflineHistory(t *testing.T) {
	n, _ := runtimeNode(t)
	home := n.home
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	prevProbe := agyPresenceLockProbe
	agyPresenceLockProbe = func(string) agyLockState { return agyLockMissing }
	t.Cleanup(func() { agyPresenceLockProbe = prevProbe })

	const (
		conv = "11111111-2222-4333-8444-555555555555"
		sid  = "agy-" + conv
	)
	transcriptPath := writeAgyTestTranscript(t, n.agyDataRoot(), conv, `{"step_index":0,"type":"USER_INPUT","created_at":"2026-12-10T09:00:00Z","content":"Investigate historical sync"}
{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-10T09:00:05Z","model":"gemini-3-pro","input_tokens":1200,"output_tokens":340,"content":"Done."}
`)
	recordtest.Put(n.state, sid, recordtest.Row{
		Launcher:       "agy",
		Cwd:            home,
		StartedAt:      time.Now().Add(-6 * 24 * time.Hour).UTC(),
		TaskID:         "task-1",
		WorkspaceID:    "ws-1",
		WorkspaceLabel: "main",
	})

	agy := dialTestAgyCompanion(t, n, sid)
	if err := agy.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
		t.Fatalf("notify runtime.sessions: %v", err)
	}
	waitRuntimeListed(t, n, "agy")

	raw, err := nodeCall(t, n, "session.info", map[string]any{"session_id": sid})
	if err != nil {
		t.Fatalf("session.info failed: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal session.info: %v", err)
	}
	if got["session_id"] != sid || got["agent"] != "agy" {
		t.Fatalf("unexpected identity: %v", got)
	}
	if got["transcript_path"] != transcriptPath {
		t.Fatalf("transcript_path = %v, want %q", got["transcript_path"], transcriptPath)
	}
	if got["history_unavailable"] != false {
		t.Fatalf("history_unavailable = %v, want false", got["history_unavailable"])
	}
	if last, _ := got["last_activity"].(string); last == "" {
		t.Fatalf("expected non-empty last_activity, got %v", got)
	}
	if got["title"] != "Investigate historical sync" {
		t.Fatalf("title = %v, want first prompt title", got["title"])
	}
	if got["model"] != "gemini-3-pro" || got["turns"] != float64(1) || got["context_tokens"] != float64(1200) || got["output_tokens"] != float64(340) {
		t.Fatalf("unexpected transcript usage fields: %v", got)
	}
	if _, hasUnknown := got["usage_unknown"]; hasUnknown {
		t.Fatalf("expected usage_unknown cleared when transcript has usage: %v", got)
	}
	if got["cwd"] != home || got["launcher"] != "agy" || got["task_id"] != "task-1" || got["task_workspace_id"] != "ws-1" || got["workspace_label"] != "main" {
		t.Fatalf("missing state metadata: %v", got)
	}
	// Node leaves offline status/capabilities synthesis to hub ResolveInfo.
	if _, hasStatus := got["status"]; hasStatus {
		t.Fatalf("node unlisted info should not set status: %v", got)
	}
	if _, hasCaps := got["capabilities"]; hasCaps {
		t.Fatalf("node unlisted info should not set capabilities: %v", got)
	}
}

func TestUnlistedAgySessionInfoPreservesLiveUnlistedBoundary(t *testing.T) {
	const (
		conv       = "22222222-3333-4444-8555-666666666666"
		sid        = "agy-" + conv
		symlinkID  = "33333333-4444-4555-8666-777777777777"
		symlinkSID = "agy-" + symlinkID
		sampleLog  = `{"step_index":0,"type":"USER_INPUT","created_at":"2026-12-10T09:00:00Z","content":"Run checks"}` + "\n" +
			`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-10T09:00:02Z","content":"Working"}` + "\n"
	)

	assertNotOfflineHistory := func(t *testing.T, n *Node, targetSID string) map[string]any {
		t.Helper()
		raw, err := nodeCall(t, n, "session.info", map[string]any{"session_id": targetSID})
		if err != nil {
			t.Fatalf("session.info(%s) failed: %v", targetSID, err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if _, hasPath := got["transcript_path"]; hasPath {
			t.Fatalf("live/unverified session %s unexpectedly set transcript_path: %v", targetSID, got)
		}
		if _, hasFlag := got["history_unavailable"]; hasFlag {
			t.Fatalf("live/unverified session %s unexpectedly set history_unavailable: %v", targetSID, got)
		}
		return got
	}

	t.Run("before initial runtime.sessions snapshot", func(t *testing.T) {
		n, _ := runtimeNode(t)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		prevProbe := agyPresenceLockProbe
		agyPresenceLockProbe = func(string) agyLockState { return agyLockMissing }
		t.Cleanup(func() { agyPresenceLockProbe = prevProbe })

		writeAgyTestTranscript(t, n.agyDataRoot(), conv, sampleLog)
		dialTestAgyCompanion(t, n, sid)
		assertNotOfflineHistory(t, n, sid)
	})

	t.Run("starting, awaiting first message, presence held, pane attributed, and listed", func(t *testing.T) {
		n, _ := runtimeNode(t)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		prevProbe := agyPresenceLockProbe
		probeState := agyLockMissing
		agyPresenceLockProbe = func(string) agyLockState { return probeState }
		t.Cleanup(func() { agyPresenceLockProbe = prevProbe })

		writeAgyTestTranscript(t, n.agyDataRoot(), conv, sampleLog)
		agy := dialTestAgyCompanion(t, n, sid)
		if err := agy.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
			t.Fatalf("notify runtime.sessions: %v", err)
		}
		waitRuntimeListed(t, n, "agy")

		// Active start window.
		doneStart := n.startsBegun.begin(sid, time.Minute)
		assertNotOfflineHistory(t, n, sid)
		doneStart()
		n.startsBegun.Seen(sid)

		// AwaitingFirstMessage in persisted state.
		recordtest.Put(n.state, sid, recordtest.Row{Launcher: "agy", AwaitingFirstMessage: true})
		assertNotOfflineHistory(t, n, sid)
		recordtest.Put(n.state, sid, recordtest.Row{Launcher: "agy", StartedAt: time.Now().Add(-24 * time.Hour).UTC()})

		// Presence lock held or unknown.
		probeState = agyLockHeld
		assertNotOfflineHistory(t, n, sid)
		probeState = agyLockUnknown
		assertNotOfflineHistory(t, n, sid)
		probeState = agyLockMissing

		// Attributed to a live terminal pane.
		seedLiveAgent(n, "agy-w1-p1", host.Agent{
			Agent: agyAgent, PaneID: "w1:p1", AgentStatus: proto.StatusWorking,
			AgentSession: &host.AgentSession{Source: panebind.PresenceSource, Agent: agyAgent, Kind: "id", Value: conv},
		})
		assertNotOfflineHistory(t, n, sid)

		// Once listed on the companion, session.info returns live row status (not offline history markers).
		if err := agy.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{"session_id": sid, "agent": "agy", "status": "working", "state": "working", "title": "Active run"}},
		}); err != nil {
			t.Fatalf("notify listed runtime.sessions: %v", err)
		}
		waitRuntimeCond(t, "listed runtime row "+sid, func() bool {
			_, _, ok := n.runtimes.rowOf(sid)
			return ok
		})
		got := assertNotOfflineHistory(t, n, sid)
		if got["status"] != proto.StatusWorking {
			t.Fatalf("listed session status = %v, want working", got["status"])
		}
	})

	t.Run("rejects symlink transcript", func(t *testing.T) {
		n, _ := runtimeNode(t)
		home := n.home
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		prevProbe := agyPresenceLockProbe
		agyPresenceLockProbe = func(string) agyLockState { return agyLockMissing }
		t.Cleanup(func() { agyPresenceLockProbe = prevProbe })

		outside := filepath.Join(home, "outside.jsonl")
		if err := os.WriteFile(outside, []byte(sampleLog), 0o600); err != nil {
			t.Fatalf("write outside: %v", err)
		}
		linkPath := filepath.Join(n.agyDataRoot(), "brain", symlinkID, filepath.FromSlash(agyTranscriptPath))
		if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
			t.Fatalf("mkdir symlink dir: %v", err)
		}
		if err := os.Symlink(outside, linkPath); err != nil {
			t.Fatalf("symlink: %v", err)
		}

		agy := dialTestAgyCompanion(t, n, symlinkSID)
		if err := agy.peer.Notify("runtime.sessions", map[string]any{"sessions": []any{}}); err != nil {
			t.Fatalf("notify runtime.sessions: %v", err)
		}
		waitRuntimeListed(t, n, "agy")
		assertNotOfflineHistory(t, n, symlinkSID)
	})
}

func TestUnlistedAgySubagentSessionInfo(t *testing.T) {
	n, _ := runtimeNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	prevProbe := agyPresenceLockProbe
	agyPresenceLockProbe = func(string) agyLockState { return agyLockMissing }
	t.Cleanup(func() { agyPresenceLockProbe = prevProbe })

	const (
		parentConv = "44444444-5555-4666-8777-888888888888"
		subConv    = "55555555-6666-4777-8888-999999999999"
		parentSID  = "agy-" + parentConv
		subSID     = parentSID + "@" + subConv
	)
	writeAgyTestTranscript(t, n.agyDataRoot(), parentConv,
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-10T09:00:00Z","content":"Run worker"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-10T09:00:01Z","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Helper"}}],"content":"Delegating"}`+"\n"+
			`{"step_index":2,"type":"GENERIC","created_at":"2026-12-10T09:00:02Z","content":"Subagent started: conversationId=`+subConv+`"}`+"\n")
	subPath := writeAgyTestTranscript(t, n.agyDataRoot(), subConv,
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-12-10T09:00:02Z","content":"Check logs"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-10T09:00:05Z","model":"gemini-3-flash","input_tokens":400,"output_tokens":120,"content":"Checked."}`+"\n")

	// Parent is unlisted and offline -> subagent session.info includes verified transcript_path and history_unavailable=false.
	raw, err := nodeCall(t, n, "session.info", map[string]any{"session_id": subSID})
	if err != nil {
		t.Fatalf("unlisted subagent session.info failed: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal subagent info: %v", err)
	}
	if got["session_id"] != subSID || got["is_subagent"] != true || got["parent_session_id"] != parentSID {
		t.Fatalf("unexpected subagent identity: %v", got)
	}
	if got["transcript_path"] != subPath || got["history_unavailable"] != false {
		t.Fatalf("expected verified transcript metadata for offline subagent, got %v", got)
	}
	if last, _ := got["last_activity"].(string); last == "" {
		t.Fatalf("expected last_activity on offline subagent, got %v", got)
	}
	if got["title"] != "Check logs" {
		t.Fatalf("subagent title = %v, want first prompt", got["title"])
	}

	// Once the parent is listed as live on the companion, subagent session.info does not mark offline history.
	agy := dialTestAgyCompanion(t, n, parentSID)
	if err := agy.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{"session_id": parentSID, "agent": "agy", "status": "working"}},
	}); err != nil {
		t.Fatalf("notify parent listed: %v", err)
	}
	waitRuntimeCond(t, "listed parent row "+parentSID, func() bool {
		_, _, ok := n.runtimes.rowOf(parentSID)
		return ok
	})
	rawLive, err := nodeCall(t, n, "session.info", map[string]any{"session_id": subSID})
	if err != nil {
		t.Fatalf("live parent subagent session.info failed: %v", err)
	}
	var gotLive map[string]any
	if err := json.Unmarshal(rawLive, &gotLive); err != nil {
		t.Fatalf("unmarshal live subagent info: %v", err)
	}
	if _, hasPath := gotLive["transcript_path"]; hasPath {
		t.Fatalf("subagent with live parent must not emit transcript_path: %v", gotLive)
	}
	if _, hasFlag := gotLive["history_unavailable"]; hasFlag {
		t.Fatalf("subagent with live parent must not emit history_unavailable: %v", gotLive)
	}
}
