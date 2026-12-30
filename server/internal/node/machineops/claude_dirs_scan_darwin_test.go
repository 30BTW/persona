//go:build darwin

package machineops

import (
	"os"
	"os/exec"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
)

// TestClaudeScanArgvFixture is the long-lived child process the scan tests spawn (os.Args[0] is this test binary).
func TestClaudeScanArgvFixture(t *testing.T) {
	if os.Args[0] == "/no/such/dir/claude" {
		_, _ = os.Stdin.Read(make([]byte, 1))
	}
}

func startClaudeScanFixture(t *testing.T) int {
	t.Helper()
	cmd := &exec.Cmd{
		Path: os.Args[0],
		Args: append([]string{"/no/such/dir/claude", "-test.run=^TestClaudeScanArgvFixture$"},
			"fixture", "--mcp-config", "/tmp/energy-probe-mcp.json", "--resume"),
		Env: []string{"CLAUDE_CONFIG_DIR=/tmp/energy-probe/claude", "ANTHROPIC_BASE_URL=http://127.0.0.1:9", "ANTHROPIC_MODEL=probe"},
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// The in-process macOS walk and the ps -E fallback describe the same Claude process, including its environment.
func TestClaudeProcessScanWalkMatchesPS(t *testing.T) {
	pid := startClaudeScanFixture(t)
	scanned, _ := scanClaudeProcessesCheckedMode(true)
	fromPS, _ := scanClaudeProcessesPS()
	want := claude.ProcEnv{
		ConfigDir: "/tmp/energy-probe/claude",
		BaseURL:   "http://127.0.0.1:9",
		Model:     "probe",
		Cmd:       true,
		MCPConfig: "/tmp/energy-probe-mcp.json",
	}
	if scanned[pid] != want || fromPS[pid] != want {
		t.Fatalf("claude: walk %+v, ps %+v, want %+v", scanned[pid], fromPS[pid], want)
	}
}
