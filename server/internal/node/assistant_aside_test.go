package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// An assistant side chat of an idle Claude conversation is a copy of it under the manager's id, with the side's
// origin and link and none of the conversation's roles; the conversation's transcript is not touched.
func TestAssistantAsideForksIdle(t *testing.T) {
	n, dir, id := forkFixture(t)
	parentPath := filepath.Join(dir, id+".jsonl")
	before, _ := os.ReadFile(parentPath)
	n.state.put(id, sessionState{Cwd: "/work", Launcher: "claude", Model: "opus", IsMain: true, FollowsSetting: true,
		SupervisionInstructions: "supervise everything", Origin: "", OriginKnown: true})
	sideID := "22222222-3333-4444-8555-666666666666"
	newID, midTurn, err := n.forkWith(context.Background(), id, "", forkOptions{newID: sideID, title: "Who is blocked?", asideOf: id})
	if err != nil {
		t.Fatal(err)
	}
	if newID != sideID || midTurn {
		t.Fatalf("side %s, mid-turn %v", newID, midTurn)
	}
	if after, _ := os.ReadFile(parentPath); string(after) != string(before) {
		t.Fatal("the conversation's transcript changed")
	}
	if got := readUUIDs(t, filepath.Join(dir, sideID+".jsonl"), sideID); !slices.Contains(got, "a4") {
		t.Fatalf("the side's copy %v: want the whole conversation", got)
	}
	st, _ := n.state.get(sideID)
	if st.Origin != originAside || !st.OriginKnown || st.SideOf != id || st.Cwd != "/work" || st.Model != "opus" {
		t.Fatalf("the side's record %+v", st)
	}
	if st.IsMain || st.FollowsSetting || st.SupervisionInstructions != "" {
		t.Fatalf("the side took the conversation's roles: %+v", st)
	}
}

// A side chat opened while the conversation answers copies the turns already finished, bounded by the transcript's
// size when the copy began: a turn still being written (its prompt, a half-written line) is left out, the conversation's
// transcript is not touched, and the copy says it ends mid-turn. A Branch of the same conversation is still refused.
func TestAssistantAsideForksMidTurn(t *testing.T) {
	n, dir, id := forkFixture(t)
	parentPath := filepath.Join(dir, id+".jsonl")
	f, err := os.OpenFile(parentPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"assistant","uuid":"a5","sessionId":"` + id + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"t9","na`)
	_ = f.Close()
	before, _ := os.ReadFile(parentPath)
	n.state.put(id, sessionState{Cwd: "/work", Launcher: "claude"})
	n.procs[id] = &assistantProc{id: id, agent: "claude", busy: true, exited: make(chan struct{})}
	if _, err := n.fork(context.Background(), id, ""); err == nil {
		t.Fatal("a Branch of a running turn was made")
	}
	sideID := "33333333-3333-4444-8555-666666666666"
	newID, midTurn, err := n.forkWith(context.Background(), id, "", forkOptions{newID: sideID, asideOf: id})
	if err != nil {
		t.Fatal(err)
	}
	if !midTurn || newID != sideID {
		t.Fatalf("side %s mid-turn %v", newID, midTurn)
	}
	got := readUUIDs(t, filepath.Join(dir, sideID+".jsonl"), sideID)
	if slices.Contains(got, "u2") || slices.Contains(got, "a4") || slices.Contains(got, "a5") || !slices.Contains(got, "a3") {
		t.Fatalf("the side's copy %v: want the finished first turn only", got)
	}
	if after, _ := os.ReadFile(parentPath); string(after) != string(before) {
		t.Fatal("the conversation's transcript changed")
	}
}

// Who can have an assistant side chat, by the node's own record.
func TestAssistantAsideRefusal(t *testing.T) {
	n, _ := testNode(t)
	n.state.put("inbox", sessionState{Origin: originInbox, OriginKnown: true})
	n.state.put("side", sessionState{Origin: originAside, OriginKnown: true})
	for _, c := range []struct {
		s     proto.Session
		agent string
	}{
		{proto.Session{SessionID: "c1", Assistant: true}, "claude"},
		{proto.Session{SessionID: "c2", Assistant: true, Agent: "codex"}, "codex"},
		{proto.Session{SessionID: "c3", Assistant: true, Agent: agyAgent}, ""},
		{proto.Session{SessionID: "c4", Assistant: true, SourceKind: proto.SourceRuntime}, ""},
		{proto.Session{SessionID: "c5", Assistant: true, Agent: traexAgent}, ""},
		{proto.Session{SessionID: "c6", Assistant: true, Archived: true}, ""},
		{proto.Session{SessionID: "agent-1"}, ""},
		{proto.Session{SessionID: "inbox", Assistant: true}, ""},
		{proto.Session{SessionID: "side", Assistant: true}, ""},
	} {
		agent, reason := n.asideRefusal(c.s)
		if agent != c.agent || (reason == "") != (c.agent != "") {
			t.Errorf("%s: agent %q reason %q, want agent %q", c.s.SessionID, agent, reason, c.agent)
		}
	}
	if _, err := n.assistantAsideLinkRPC(context.Background(), assistantAsideLinkParams{SessionID: "inbox", SideOf: "c1"}); err == nil {
		t.Fatal("a conversation that is no side chat was linked as one")
	}
	if _, err := n.assistantAsideLinkRPC(context.Background(), assistantAsideLinkParams{SessionID: "side", SideOf: "c1"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := n.state.get("side"); st.SideOf != "c1" {
		t.Fatalf("link %+v", st)
	}
}

// A Claude side chat mounts only Persona's server (told the side's tool set) and gets the read-only built-ins and the
// shell; an ordinary conversation keeps its own. Its process key differs from an ordinary one's, so a process started
// for one is never reused for the other.
func TestAssistantAsideClaudeTools(t *testing.T) {
	n, _ := testNode(t)
	n.state.put("side", sessionState{Origin: originAside, OriginKnown: true})
	side := n.claudeAssistantMCPAndToolsFor("side", t.TempDir(), false, "")
	ordinary := n.claudeAssistantMCPAndToolsFor("ordinary", t.TempDir(), false, "")
	if argAfter(side, "--tools") != claudeShellBuiltins(runtime.GOOS, assistantAsideBuiltinTools) || !slices.Contains(side, "--strict-mcp-config") {
		t.Fatalf("side flags %q", side)
	}
	for _, tool := range []string{"Write", "Edit", "Agent", "SendMessage", "Monitor"} {
		if slices.Contains(strings.Split(argAfter(side, "--tools"), ","), tool) {
			t.Errorf("a side chat has %s", tool)
		}
	}
	shell := "Bash"
	if runtime.GOOS == "windows" {
		shell = "PowerShell"
	}
	if !slices.Contains(strings.Split(argAfter(side, "--tools"), ","), shell) {
		t.Error("a side chat lost the shell the owner keeps for read-only commands")
	}
	if argAfter(ordinary, "--tools") != claudeShellBuiltins(runtime.GOOS, assistantBuiltinTools) || slices.Contains(ordinary, "--strict-mcp-config") {
		t.Fatalf("ordinary flags %q", ordinary)
	}
	var mcp struct {
		Servers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(argAfter(side, "--mcp-config")), &mcp); err != nil || len(mcp.Servers) == 0 {
		t.Fatalf("side MCP servers: %v", err)
	}
	for name, s := range mcp.Servers {
		if s.Env["PERSONA_TOOL_SET"] != asideToolSet {
			t.Errorf("server %s: tool set %q", name, s.Env["PERSONA_TOOL_SET"])
		}
	}
	if assistantOriginToolPolicy(originAside) == assistantOriginToolPolicy("") {
		t.Fatal("a side chat's process key is an ordinary conversation's")
	}
}

// A Codex side chat's turn runs commands in a read-only sandbox with network access enabled (loopback reporting and
// read-only web reads while disk writes remain kernel-denied) and never asks for approval.
func TestAssistantAsideCodexSandbox(t *testing.T) {
	p := codexAsideSandboxPolicy()
	if p["type"] != "readOnly" || p["networkAccess"] != true || codexAsideApproval != "never" {
		t.Fatalf("side sandbox %v approval %q", p, codexAsideApproval)
	}
}
