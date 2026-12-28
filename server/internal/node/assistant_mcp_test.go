//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func writeFakeMCPBin(t *testing.T, dir, name, helpOut string) string {
	t.Helper()
	return fakeexe.Write(t, filepath.Join(dir, name), "#!/bin/sh\necho "+shellQuote(helpOut)+"\n") // <name>.exe on Windows (#32726)
}

// exampleMCP is an extension's MCP server as the hub hands it over (mcp_servers).
func exampleMCP() proto.AssistantMCPServer {
	return proto.AssistantMCPServer{Plugin: "example", ID: "example", Command: "example-agent", Env: "PERSONA_EXAMPLE_AGENT",
		Args: []string{"mcp-server", "--control"}, Requires: []string{"mcp-server", "--control"},
		Allow: []string{"hub_agents", "agent_sessions"}, Deny: []string{"approval_decide", "herdr_prompt"}}
}

func TestPreparedCustomMCPUsesPrivateLaunchConfig(t *testing.T) {
	n, _ := testNode(t)
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	assistantMCPTestCache(t)
	bin := writeFakeMCPBin(t, t.TempDir(), "example-agent", "Usage: example-agent mcp-server --control")
	t.Setenv("PERSONA_EXAMPLE_AGENT", bin)
	n.setPolicy(proto.AssistantLark{MCPServers: []proto.AssistantMCPServer{exampleMCP()}}, time.Now().Add(time.Hour))
	const dir = ".persona/assistant"
	mounts := assistantwire.AssistantMCPMounts{Revision: "fixture", Servers: []assistantwire.MCPServerMount{
		{Name: "custom-stdio", Command: "example-mcp", Env: map[string]string{"API_TOKEN": "fixture-value"}},
		{Name: "custom-http", URL: "https://example.com/mcp?key=fixture-value"},
		{Name: "custom-plain", Command: "example-mcp"},
		{Name: "example", Command: "must-not-use-extension-name"},
	}, ExtensionPins: []assistantwire.ExtensionMCPPin{{ExtensionID: "example", Name: "example", Mode: assistantwire.CapabilityFolded}}}
	out, err := n.handle(t.Context(), "assistant.prepare", mustJSON(map[string]any{"dir": dir, "mcp_mounts": mounts}))
	if err != nil {
		t.Fatal(err)
	}
	cwd := out.(map[string]any)["cwd"].(string)
	installed := n.preparedMCPMounts(cwd)
	flags, private := n.claudeAssistantMCPFlags("fixture", cwd, "", false, installed, false)
	if !private {
		t.Fatal("credential-bearing MCP flags must use a private config")
	}
	flags, cleanup, err := nodeassistant.PrivateAssistantMCPFlags(flags)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	if strings.Contains(strings.Join(flags, " "), "fixture-value") {
		t.Fatal("a credential reached the command line")
	}
	file := mcpFlag(t, flags, "--mcp-config")
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Servers map[string]struct {
			Env map[string]string
			URL string
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(content, &cfg); err != nil || len(cfg.Servers) != 4 || cfg.Servers["custom-stdio"].Env["API_TOKEN"] != "fixture-value" ||
		cfg.Servers["custom-http"].URL != mounts.Servers[1].URL || strings.Contains(string(content), `"env":null`) {
		t.Fatal("the prepared launch did not combine the built-in and custom registrations or withheld the wrong servers")
	}
	cleanup()
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("the launch config was not cleaned up")
	}
	for _, restrictions := range []struct {
		toolSet string
		inbox   bool
	}{{toolSet: "supervise"}, {inbox: true}} {
		flags, private := n.claudeAssistantMCPFlags("fixture", cwd, restrictions.toolSet, restrictions.inbox, installed, false)
		if private || strings.Contains(strings.Join(flags, " "), "custom-stdio") {
			t.Fatal("a restricted conversation received custom mounts")
		}
	}
	prepareAssistantForTest(t, n, dir, nil, nil)
	if n.preparedMCPMounts(cwd).Revision != "" {
		t.Fatal("a later prepare without mounts retained old credentials")
	}
}

func TestClaudeAssistantMCPAndToolsWiring(t *testing.T) {
	n, _ := testNode(t)
	bin := writeFakeMCPBin(t, t.TempDir(), "example-agent", "Usage: example-agent mcp-server --control")
	t.Setenv("PERSONA_EXAMPLE_AGENT", bin)
	n.setPolicy(proto.AssistantLark{MCPServers: []proto.AssistantMCPServer{exampleMCP()}}, time.Now().Add(time.Hour))

	servers := func(mcpJSON string) map[string]map[string]any {
		var cfg struct {
			MCPServers map[string]map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(mcpJSON), &cfg); err != nil {
			t.Fatalf("unmarshal mcp config: %v", err)
		}
		return cfg.MCPServers
	}
	flags := n.claudeAssistantMCPAndTools("sess-123", "")
	got := servers(mcpFlag(t, flags, "--mcp-config"))
	if _, ok := got["persona"]; !ok {
		t.Fatal("missing persona mcp server")
	}
	if got["example"]["command"] != bin {
		t.Fatalf("example server = %v, want %q", got["example"], bin)
	}
	allowedIdx := slices.Index(flags, "--allowedTools")
	if allowedIdx < 0 || !slices.Contains(strings.Split(flags[allowedIdx+1], ","), "mcp__example__hub_agents") {
		t.Fatalf("--allowedTools: %v", flags)
	}
	disallowedIdx := slices.Index(flags, "--disallowedTools")
	if disallowedIdx < 0 || disallowedIdx+1 >= len(flags) {
		t.Fatalf("missing --disallowedTools in flags: %v", flags)
	}
	if !slices.Contains(strings.Split(flags[disallowedIdx+1], ","), "mcp__example__approval_decide") {
		t.Fatalf("--disallowedTools %v does not contain mcp__example__approval_decide", flags[disallowedIdx+1])
	}

	if _, ok := got[compat.MCPServer]; ok {
		t.Fatal("unexpected alias", got)
	}

	// Turned off on this machine: no server and no --disallowedTools.
	t.Setenv("PERSONA_EXAMPLE_AGENT", "")
	flagsOff := n.claudeAssistantMCPAndTools("sess-123", "")
	if _, ok := servers(mcpFlag(t, flagsOff, "--mcp-config"))["example"]; ok {
		t.Fatal("example server should not be present when turned off")
	}
	if slices.Contains(flagsOff, "--disallowedTools") {
		t.Fatalf("unexpected --disallowedTools when turned off: %v", flagsOff)
	}
}
