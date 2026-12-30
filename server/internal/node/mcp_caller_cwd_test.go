package node

import (
	"os"
	"os/exec"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

func TestMCPCallerCwdFromProcessRecord(t *testing.T) {
	n, _ := testNode(t)
	n.processes.Register("health", "", testProc(agentexec.ProcessStart{ID: "health", Cwd: "/home/u/.persona/health", Cmd: &exec.Cmd{Process: &os.Process{Pid: 100}}}))
	n.processes.Register("nested", "", testProc(agentexec.ProcessStart{ID: "nested", Cwd: "/home/u/project", Cmd: &exec.Cmd{Process: &os.Process{Pid: 200}}}))
	n.processes.Register("unstarted", "", testProc(agentexec.ProcessStart{ID: "unstarted", Cwd: "/home/u/.persona/health"}))
	n.processes.Register("exited", "", testProc(agentexec.ProcessStart{ID: "exited", Cwd: "/home/u/.persona/health", Cmd: &exec.Cmd{Process: &os.Process{Pid: 400}}}, alreadyEnded))

	n.processes.Register("", "proc-key", testProc(agentexec.ProcessStart{Cwd: "/home/u/.persona/health", Cmd: &exec.Cmd{Process: &os.Process{Pid: 500}}}, func(p *nodeassistant.Process) {
		nodeassistant.NewCodexConn(p, agentexec.CodexLink{Key: "proc-key"}, nil, nil, nil)
	}))
	n.processes.KeepSpare(testProc(agentexec.ProcessStart{ID: "spare", Cwd: "/home/u/.persona/assistant", Cmd: &exec.Cmd{Process: &os.Process{Pid: 600}}}))
	for _, tc := range []struct {
		name, session, want string
		pids                []int
	}{
		{"own process", "health", "/home/u/.persona/health", []int{100}},
		{"descendant", "health", "/home/u/.persona/health", []int{300, 100}},
		{"nearest process", "nested", "/home/u/project", []int{300, 200, 100}},
		{"cannot claim parent", "health", "", []int{300, 200, 100}},
		{"unknown process", "health", "", []int{999}},
		{"unstarted", "unstarted", "", []int{999}},
		{"missing session", "", "", []int{100}},
		{"exited process", "exited", "", []int{400}},
		{"startup key", "proc-key", "/home/u/.persona/health", []int{501, 500}},
		{"warm spare", "spare", "/home/u/.persona/assistant", []int{601, 600}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := n.mcpCallerCwdIn(tc.pids, tc.session); got != tc.want {
				t.Fatalf("cwd = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMCPCallRelayPreservesDiscoveryAttribution(t *testing.T) {
	n, hub := runtimeNode(t)
	ask := mcpRelay(t, n, hub)
	for _, via := range []assistantwire.MCPCallVia{"", assistantwire.MCPCallViaFold, assistantwire.MCPCallViaDiscovered, "unknown"} {
		req := mcpCall(true, "chat")
		req["via"] = via
		req["client_schema_hash"] = "example-digest"
		req["client_schema_compact"] = true
		req["client_schema_sota"] = true
		got := ask(req)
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
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process lookup")
	}
	original := paneEnvOfPID
	t.Cleanup(func() { paneEnvOfPID = original })
	paneEnvOfPID = func(int) map[string]string { return nil }
	n, hub := runtimeNode(t)
	ask := mcpRelay(t, n, hub)
	const worker = "11111111-1111-4111-8111-111111111111"
	call := mcpCall(false, "")
	call["name"], call["via"] = "extx_find", assistantwire.MCPCallViaFold
	call["read_scope_session_id"] = worker
	if got := ask(call); got["read_scope_session_id"] != nil {
		t.Fatalf("unverified caller supplied a read scope session: %v", got)
	}

	writeFile(t, n.claudeDirsOwner().SessionFile(os.Getpid()), `{"sessionId":"`+worker+`"}`)
	if got := ask(mcpTools(false, "")); got["session_id"] != worker {
		t.Fatalf("worker not identified in discovery: %v", got)
	}
	if got := ask(call); got["read_scope_session_id"] != worker || got["session_id"] != "" || got["assistant"] != false {
		t.Fatalf("folded call did not attest the same worker without changing its role: %v", got)
	}
}

// Use the real socket bridge: input, arguments and top-level fields must never
// supply caller evidence, even when a request names a known conversation.
func TestMCPCallerCwdRelayIgnoresRequestClaims(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process lookup")
	}
	n, hub := runtimeNode(t)
	ask := mcpRelay(t, n, hub)
	const cwd = "/home/u/.persona/health"
	for _, owned := range []bool{false, true} {
		if owned {
			n.mu.Lock()
			n.processes.Register("health", "", testProc(agentexec.ProcessStart{ID: "health", Cwd: cwd, Cmd: &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}}))
			n.mu.Unlock()
		}
		for _, req := range []map[string]any{mcpTools(true, "health"), mcpCall(true, "health")} {
			req["caller_cwd"], req["cwd"] = "/forged", "/forged"
			req["input"] = map[string]any{"caller_cwd": "/forged", "session": "health", "revision": "cursor"}
			req["args"] = map[string]any{"caller_cwd": "/forged"}
			got := ask(req)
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
