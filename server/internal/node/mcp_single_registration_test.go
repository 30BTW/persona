package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"

	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) claudeAssistantMCPAndTools(id, cwd string) []string {
	flags, _ := n.claudeAssistantMCPFlags(id, cwd, "", n.assistantOrigin(id) == originInbox, n.preparedMCPMounts(cwd), false)
	return flags
}

// mcpServersConfig is the subset of mcp.json the namespace assertions read.
type mcpServersConfig struct {
	Servers map[string]map[string]any `json:"mcpServers"`
}

func readMCPServers(t *testing.T, path string) map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var cfg mcpServersConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse %s: %v\n%s", path, err, raw)
	}
	return cfg.Servers
}

func TestGeneratedFilesMCPNamespacePolicy(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "personad")
	dir := filepath.Join(t.TempDir(), "node")
	files, err := generatedFiles(bin, dir)
	if err != nil {
		t.Fatal(err)
	}
	var mcpFile *generatedFile
	for i := range files {
		if files[i].Group == "mcp.json" {
			mcpFile = &files[i]
			break
		}
	}
	if mcpFile == nil {
		t.Fatal("generatedFiles produced no mcp.json")
	}
	var cfg mcpServersConfig
	if err := json.Unmarshal(mcpFile.Content, &cfg); err != nil {
		t.Fatalf("parse mcp.json: %v", err)
	}
	servers := cfg.Servers
	if len(servers) != 1 {
		t.Fatalf("server count = %d, want %d: %s", len(servers), 1, mcpFile.Content)
	}
	persona, ok := servers["persona"]
	if !ok {
		t.Fatalf("missing canonical persona server: %s", mcpFile.Content)
	}
	if persona["command"] != bin {
		t.Errorf("persona command = %v, want %q", persona["command"], bin)
	}
	args, _ := persona["args"].([]any)
	if len(args) != 1 || args[0] != "mcp" {
		t.Errorf("persona args = %v, want [mcp]", persona["args"])
	}
	env, _ := persona["env"].(map[string]any)
	if env["PERSONA_HOME"] != dir {
		t.Errorf("PERSONA_HOME = %v, want %q", env["PERSONA_HOME"], dir)
	}
	if _, ok := env[compat.FoldAliasEnv]; ok {
		t.Fatal("built-in MCP registration marked as alias")
	}
}

func TestAgentAllowedToolsMatchRegistration(t *testing.T) {
	n, home := testNode(t)
	n.dir = filepath.Join(home, "mcp-only")
	n.bin = filepath.Join(home, "personad")
	if err := n.writeAgentMCPConfig(); err != nil {
		t.Fatal(err)
	}
	servers := readMCPServers(t, n.agentMCPConfig())
	if len(servers) != 1 || servers["persona"] == nil {
		t.Fatal(servers)
	}
	got := strings.Split(n.agentAllowedTools(false), ",")
	if len(got) != len(assistantwire.AgentOwnTools) {
		t.Fatal(got)
	}
	for _, tool := range assistantwire.AgentOwnTools {
		if !slices.Contains(got, "mcp__persona__"+tool) || slices.Contains(got, "mcp__"+compat.MCPServer+"__"+tool) {
			t.Fatal(tool, got)
		}
	}
	for _, rel := range []string{"claude-settings.json", "assistant-settings.json", "claude-hooks", "agent-plugin"} {
		if _, err := os.Stat(filepath.Join(n.dir, rel)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s: %v", rel, err)
		}
	}
}

// TestSingleNamespaceKeepsOffLauncherDetection proves the OffLauncher identity check is independent of the
// namespace policy: it matches the shared file's PATH (Node.agentMCPConfig), which never changes. A claude started
// with that path stays on its launcher even when the file registers only persona; a bare resume without the path is
// still off the launcher.
func TestSingleNamespaceKeepsOffLauncherDetection(t *testing.T) {
	n, _, home, cwd, _ := switchNode(t, proto.StatusIdle, nil)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "work", Cwd: cwd})

	if err := n.writeAgentMCPConfig(); err != nil {
		t.Fatal(err)
	}
	if servers := readMCPServers(t, n.agentMCPConfig()); len(servers) != 1 || servers["persona"] == nil {
		t.Fatalf("setup: expected single persona mcp.json, got %v", servers)
	}

	scannedClaude(t, n, home, 4242, sidA, claude.ProcEnv{Cmd: true, MCPConfig: n.agentMCPConfig()})
	if n.offLauncher(sidA) {
		t.Fatal("a claude carrying Persona's shared mcp.json path must be on its launcher with the single namespace")
	}

	// Replace the scan with the same pid seen on a bare resume (the helper overwrites that pid's session record).
	scannedClaude(t, n, home, 4242, sidA, claude.ProcEnv{Cmd: true})
	if !n.offLauncher(sidA) {
		t.Fatal("a bare claude resume without Persona's --mcp-config must still be detected off its launcher")
	}
}

func TestAgentStartBoundaryUsesSingleNamespace(t *testing.T) {
	oldVersionOf := claudeVersionOf
	claudeVersionOf = func(context.Context) string { return "" } // unknown Claude version: no plugin dir
	t.Cleanup(func() { claudeVersionOf = oldVersionOf })

	n, f, home := herdrNode(t)

	cwd := mkdir(t, filepath.Join(home, "proj"))
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj"}}})
	startHerdr(f, "w1:p2", proto.StatusIdle)
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	f.screenSteps("w1:p2", isKeys(), screenFixture(t, "claude-2.1.312-empty-162.txt"))

	if _, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": cwd, "async": true}); err != nil {
		t.Fatal(err)
	}
	waitCalls(t, f, "pane.send_input", 1)
	starts := typedStarts(f, "w1:p2")
	if len(starts) == 0 {
		t.Fatal("the start typed no command into the herdr pane")
	}
	cmd := strings.Join(starts, "\n")
	if !strings.Contains(cmd, "--strict-mcp-config") {
		t.Errorf("async start bypassed MCP isolation:\n%s", cmd)
	}
	for _, tool := range assistantwire.AgentOwnTools {
		if !strings.Contains(cmd, "mcp__persona__"+tool) {
			t.Errorf("start command missing canonical rule mcp__persona__%s:\n%s", tool, cmd)
		}
		if strings.Contains(cmd, "mcp__"+compat.MCPServer+"__") {
			t.Errorf("start command must not carry legacy namespace rules:\n%s", cmd)
		}
	}
	servers := readMCPServers(t, filepath.Join(n.dir, "mcp.json"))
	if len(servers) != 1 || servers["persona"] == nil || servers[compat.MCPServer] != nil {
		t.Fatalf("start boundary mcp.json = %v, want exactly persona", servers)
	}
}

// Startup, reconnect and restart all use the same file. An old cache may
// still exist on disk. No handshake should rewrite the local registration.
func TestMCPRegistrationAcrossReconnect(t *testing.T) {
	n, home := testNode(t)
	n.dir = filepath.Join(home, ".persona")
	n.bin = filepath.Join(home, "personad")
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(n.dir, "hub-capabilities.json")
	if err := os.WriteFile(cache, []byte(`{"persona_contracts":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := n.writeClaudeConfig(); err != nil {
			t.Fatal(err)
		}
		before, err := os.Stat(n.agentMCPConfig())
		if err != nil {
			t.Fatal(err)
		}
		for _, features := range [][]string{{nodeproto.PersonaContracts}, {}, nil} {
			if _, err := nodeCall(t, n, "node.configure", map[string]any{"machine_id": "computer-test", "hub_features": features}); err != nil {
				t.Fatal(err)
			}
			servers := readMCPServers(t, n.agentMCPConfig())
			if len(servers) != 1 || servers["persona"] == nil {
				t.Fatal(features, servers)
			}
			after, err := os.Stat(n.agentMCPConfig())
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("handshake rewrote MCP config", err)
			}
		}
	}
	if got, err := os.ReadFile(cache); err != nil || string(got) != `{"persona_contracts":false}` {
		t.Fatal("modified retired cache", err)
	}
}

func TestHerdrResumeCommandUsesSingleMCPRegistration(t *testing.T) {
	n, home := testNode(t)
	n.dir = filepath.Join(home, ".persona")
	n.bin = filepath.Join(home, "personad")

	argv, ok := n.claudeResumeArgv(claudeLaunch{Launcher: "claude"}, sidA)
	if !ok {
		t.Fatal("claudeResumeArgv refused the resume command")
	}
	cmd := strings.Join(argv, " ")

	servers := readMCPServers(t, n.agentMCPConfig())
	if len(servers) != 1 || servers["persona"] == nil || servers[compat.MCPServer] != nil {
		t.Fatalf("the resume builder must narrow the shared mcp.json to persona, got %v", servers)
	}
	for _, tool := range assistantwire.AgentOwnTools {
		if !strings.Contains(cmd, "mcp__persona__"+tool) {
			t.Errorf("resume command missing canonical rule mcp__persona__%s:\n%s", tool, cmd)
		}
		if strings.Contains(cmd, "mcp__"+compat.MCPServer+"__") {
			t.Errorf("resume command must not carry legacy namespace rules:\n%s", cmd)
		}
	}
}
