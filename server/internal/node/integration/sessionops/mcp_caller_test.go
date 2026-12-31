package sessionops_test

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// mcpAsk sends one of an MCP server's requests to the node's own socket, from this test's process, and gives what the
// node relayed to the manager for it.
func (n *testNode) mcpAsk(req map[string]any) map[string]any {
	n.t.Helper()
	kind := req["kind"].(string)
	asked := func() []string {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.requested[kind]
	}
	before := len(asked())
	c, err := net.Dial("unix", filepath.Join(filepath.Dir(n.socket), "hook.sock"))
	if err != nil {
		n.t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(patience))
	if err := json.NewEncoder(c).Encode(req); err != nil {
		n.t.Fatal(err)
	}
	if _, err := bufio.NewReader(c).ReadBytes('\n'); err != nil {
		n.t.Fatal(err)
	}
	relayed := asked()[before:]
	if len(relayed) != 1 {
		n.t.Fatalf("%v: the manager was asked %d times", req, len(relayed))
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(relayed[0]), &got); err != nil {
		n.t.Fatal(err)
	}
	return got
}

func mcpTools(assistant bool, session string) map[string]any {
	return map[string]any{"kind": "mcp.tools", "assistant": assistant, "session_id": session}
}

func mcpCall(assistant bool, session string) map[string]any {
	return map[string]any{"kind": "mcp.call", "name": "kb_search", "args": map[string]any{}, "assistant": assistant, "session_id": session}
}

func TestMCPCallRelayPreservesDiscoveryAttribution(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	for _, via := range []assistantwire.MCPCallVia{"", assistantwire.MCPCallViaFold, assistantwire.MCPCallViaDiscovered, "unknown"} {
		req := mcpCall(true, "chat")
		req["via"] = via
		req["client_schema_hash"] = "example-digest"
		req["client_schema_compact"] = true
		req["client_schema_sota"] = true
		got := n.mcpAsk(req)
		if got["client_schema_hash"] != "example-digest" || got["client_schema_compact"] != true || got["client_schema_sota"] != true {
			t.Fatalf("missing schema metadata: %v", got)
		}
		if via.Valid() {
			if got["via"] != string(via) {
				t.Fatalf("mcp.call lost %s attribution: %v", via, got)
			}
		} else if _, exists := got["via"]; exists {
			t.Fatalf("unexpected attribution for %q: %v", via, got)
		}
	}
}

func TestMCPReadScopeSessionComesFromTheWorkerProcess(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	call := mcpCall(false, "")
	call["name"], call["via"] = "extx_find", assistantwire.MCPCallViaFold
	call["read_scope_session_id"] = outsideID
	if got := n.mcpAsk(call); got["read_scope_session_id"] != nil {
		t.Fatalf("unverified caller supplied a read scope session: %v", got)
	}

	runOwnerClaude(t, filepath.Dir(filepath.Dir(n.socket)), nil)
	if got := n.mcpAsk(mcpTools(false, "")); got["session_id"] != outsideID {
		t.Fatalf("worker not identified in discovery: %v", got)
	}
	if got := n.mcpAsk(call); got["read_scope_session_id"] != outsideID || got["session_id"] != "" || got["assistant"] != false {
		t.Fatalf("folded call did not attest the same worker without changing its role: %v", got)
	}
}

// Use the real socket bridge: input, arguments and top-level fields must never
// supply caller evidence, even when a request names a known conversation.
func TestMCPCallerCwdRelayIgnoresRequestClaims(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	const cwd = "/home/u/.persona/health"
	for _, owned := range []bool{false, true} {
		if owned {
			// The process is this test's own, so it leaves the node's tables before the node ends what it runs.
			p := nodeassistant.NewProcess(agentexec.ProcessStart{ID: "health", Cwd: cwd, Cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}},
				agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
			n.node.Assistants().Register("health", "", p)
			t.Cleanup(func() { n.node.Assistants().Forget("health", "", p) })
		}
		for _, req := range []map[string]any{mcpTools(true, "health"), mcpCall(true, "health")} {
			req["caller_cwd"], req["cwd"] = "/forged", "/forged"
			req["input"] = map[string]any{"caller_cwd": "/forged", "session": "health", "revision": "cursor"}
			req["args"] = map[string]any{"caller_cwd": "/forged"}
			got := n.mcpAsk(req)
			if owned {
				if got["caller_cwd"] != cwd {
					t.Fatalf("owned process directory missing: %v", got)
				}
			} else if _, ok := got["caller_cwd"]; ok {
				t.Fatalf("unverified process attested a directory: %v", got)
			}
			if req["kind"] == "mcp.tools" && got["revision"] != "cursor" {
				t.Fatalf("directory attestation broke the watch cursor: %v", got)
			}
		}
	}
}
