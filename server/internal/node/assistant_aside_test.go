package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
	n.state.put(id, sessionState{Cwd: "/work", Launcher: "claude", Model: "opus", AppMode: proto.ModeDefault, AppModeExplicit: true, AppEffort: "high", IsMain: true, FollowsSetting: true,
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
	if st.Origin != originAside || !st.OriginKnown || st.SideOf != id || st.Cwd != "/work" || st.Model != "opus" || st.AppMode != proto.ModeDefault || !st.AppModeExplicit || st.AppEffort != "high" {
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

// Side chats have the same built-ins and configured MCP servers as ordinary assistant conversations.
func TestAssistantAsideClaudeTools(t *testing.T) {
	n, _ := testNode(t)
	n.state.put("side", sessionState{Origin: originAside, OriginKnown: true})
	side := n.claudeAssistantMCPAndToolsFor("side", t.TempDir(), false, "")
	ordinary := n.claudeAssistantMCPAndToolsFor("ordinary", t.TempDir(), false, "")
	if argAfter(side, "--tools") != argAfter(ordinary, "--tools") || slices.Contains(side, "--strict-mcp-config") {
		t.Fatalf("side flags %q ordinary flags %q", side, ordinary)
	}
	for _, tool := range []string{"Write", "Edit", "Agent", "SendMessage"} {
		if !slices.Contains(strings.Split(argAfter(side, "--tools"), ","), tool) {
			t.Errorf("missing %s", tool)
		}
	}
	var mcp struct {
		Servers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(argAfter(side, "--mcp-config")), &mcp); err != nil {
		t.Fatal(err)
	}
	for _, server := range mcp.Servers {
		if server.Env["PERSONA_TOOL_SET"] != "" {
			t.Fatal("side still narrows tools")
		}
	}
	if assistantOriginToolPolicy(originAside) != assistantOriginToolPolicy("") {
		t.Fatal("side uses another execution policy")
	}
}
