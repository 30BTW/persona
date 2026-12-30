//go:build !node_shard || node_assistant

package node

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// A kept process whose Wait returns while adopt installs it is never left in the new Node's tables: its pid, given to another process, would name the conversation there for as long as the node runs.
func TestAdoptLeavesOutAProcessThatExitedAsItWasInstalled(t *testing.T) {
	for _, c := range []struct {
		name         string
		dead, reaped bool
		installed    bool
	}{
		{"running", false, false, true},
		{"waited for, group still being swept", false, true, false},
		{"exited", true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := assistantNode(t)
			p := fakeAssistantProc("conv-1", 4001, "", c.dead, c.reaped)
			nodeassistant.NewCodexConn(p, agentexec.CodexLink{Key: "codex-key"}, nil, nil, nil)
			n.mu.Lock()
			got := n.installAdoptedLocked("conv-1", p)
			n.mu.Unlock()
			if got != c.installed {
				t.Fatalf("installed %v, want %v", got, c.installed)
			}
			if ownerOf(p, nil) != n {
				t.Fatal("the owner is not the adopting Node: an exit after this would look in the old one's tables")
			}
			inTables := n.processes.Session("conv-1") == p || n.processes.Provisional("codex-key") == p
			if inTables != c.installed {
				t.Fatalf("in the new Node's tables: %v, want %v", inTables, c.installed)
			}
		})
	}
}

// adopt and the process exit race in every order, in every other round with the process's own publishing on that connection (a restore): once all finish the dead process is in neither Node's tables nor kept. Run with -race.
func TestAdoptRacingAnExitNeverOrphansTheProcess(t *testing.T) {
	const id, key = "conv-race", "codex-race"
	a, b := assistantNode(t), assistantNode(t)
	for i := range 400 {
		k := newAssistantKeeper()
		a.keeperState, b.keeperState = k, k
		p := fakeAssistantProc(id, 4100+i, "", false, false)
		exitWatched(p)
		nodeassistant.NewCodexConn(p, agentexec.CodexLink{Key: key}, nil, nil, nil)
		var wg sync.WaitGroup
		if i%2 == 1 { // a restore on b
			b.bindOwner(p)
			k.registerSession(p)
			wg.Go(func() { b.publishSession(p) })
		} else {
			a.bindOwner(p)
			a.processes.Register(id, key, p)
			a.handOverAssistants()
			if cur, ok := k.sessions.Get(id); !ok || cur != p {
				t.Fatal("the running process was not kept")
			}
		}
		wg.Go(func() { k.adopt(b) })
		wg.Go(func() { // what the exit does the moment Wait returns, and once the group is swept
			a.detachReaped(p, id, key, nil)
			exits(p)
			a.retireAuthority(true, p, false)
		})
		wg.Wait()
		if b.processes.Has(id) || b.processes.Provisional(key) != nil || a.processes.Has(id) || a.processes.Provisional(key) != nil || k.sessions.Has(id, p) {
			t.Fatalf("round %d: the exited process stayed in a table", i)
		}
	}
}

// localAssistantRoots names a conversation only by the pid of a process still running as it: not an exited one, not one whose Wait returned (pid free), not a pid the system gave another process.
func TestLocalAssistantRootsLeaveOutDeadAndReusedPIDs(t *testing.T) {
	n := assistantNode(t)
	stubStartMarks(t, map[int]string{101: "s101", 104: "someone-else", 106: "s106"})
	n.processes.Register("live", "", fakeAssistantProc("live", 101, "s101", false, false))
	n.processes.Register("exited", "", fakeAssistantProc("exited", 102, "s102", true, true))
	n.processes.Register("reaped", "", fakeAssistantProc("reaped", 103, "s103", false, true))
	n.processes.Register("reused", "", fakeAssistantProc("reused", 104, "s104", false, false))
	n.processes.Register("unmarked", "", fakeAssistantProc("unmarked", 105, "", false, false)) // the system tells no start here
	codex := fakeAssistantProc("", 107, "s107", true, true)
	nodeassistant.NewCodexConn(codex, agentexec.CodexLink{Key: "codex-dead"}, nil, nil, nil)
	n.processes.Register("", "codex-dead", codex)
	n.processes.KeepSpare(fakeAssistantProc("spare", 106, "s106", false, false))
	roots := n.localAssistantRoots()
	want := map[int]string{101: "live", 105: "unmarked", 106: "spare"}
	if len(roots) != len(want) {
		t.Fatalf("roots %v, want %v", roots, want)
	}
	for pid, id := range want {
		if roots[pid] != id {
			t.Fatalf("roots %v, want %v", roots, want)
		}
	}

	// An MCP server under the reused pid names the session it is in; the stale conversation does not take it over.
	parents := map[int]int{900: 104, 901: 101, 902: 103}
	parent := func(pid int) (int, error) { return parents[pid], nil }
	if id, _, ok := n.mcpAssistantOf(900, nil, parent, "the-callers-own"); ok {
		t.Fatalf("a reused pid's descendant attributed to %q", id)
	}
	if id, _, ok := n.mcpAssistantOf(902, nil, parent, "the-callers-own"); ok {
		t.Fatalf("a reaped process's pid attributed to %q", id)
	}
	if id, _, ok := n.mcpAssistantOf(901, nil, parent, "the-callers-own"); !ok || id != "live" {
		t.Fatalf("the running conversation's MCP server: %q %v", id, ok)
	}
}

// A process the sweep finds exited (an exit that went to another owner's tables) leaves at once, busy or not, with its Codex key; a stop takes the key with the process.
func TestSweepAssistantsDropsExitedProcessesAndTheirKeys(t *testing.T) {
	n := assistantNode(t)
	dead := fakeAssistantProc("conv-dead", 4201, "", true, true)
	dead.HoldTurn()
	nodeassistant.NewCodexConn(dead, agentexec.CodexLink{Key: "codex-dead"}, nil, nil, nil)
	n.processes.Register("conv-dead", "codex-dead", dead)
	n.sweepAssistants()
	n.mu.Lock()
	left, key := n.processes.Session("conv-dead"), n.processes.Provisional("codex-dead")
	n.mu.Unlock()
	if left != nil || key != nil {
		t.Fatalf("the exited process stayed: proc %v, key %v", left != nil, key != nil)
	}

	held := fakeAssistantProc("conv-held", 4202, "", true, true)
	nodeassistant.NewCodexConn(held, agentexec.CodexLink{Key: "codex-held"}, nil, nil, nil)
	n.processes.Register("conv-held", "codex-held", held)
	if n.takeAssistant("conv-held") != held || n.processes.Provisional("codex-held") != nil {
		t.Fatal("takeAssistant left the Codex key naming the conversation")
	}
}

// Helper process for TestRuntimeMCPCallFromAnotherWorkerIsRefused: a runtime assistant worker whose descendants (here itself) make MCP calls on the hook socket; it relays each stdin JSON line to the socket and prints the answer.
func TestRuntimeWorkerHelperProcess(t *testing.T) {
	sock := os.Getenv("PERSONA_TEST_WORKER_SOCK")
	if sock == "" {
		t.Skip("the helper of TestRuntimeMCPCallFromAnotherWorkerIsRefused")
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		c, err := net.Dial("unix", sock)
		if err != nil {
			exitNodeTest(2)
		}
		_, _ = c.Write(append(in.Bytes(), '\n'))
		line, _ := bufio.NewReader(c).ReadBytes('\n')
		_ = c.Close()
		_, _ = os.Stdout.Write(line)
	}
	exitNodeTest(0)
}

// Two assistant conversations of one runtime: a process under B's worker naming A's session is refused (its to-do would land in A's chat); naming its own goes to the hub as before.
func TestRuntimeMCPCallFromAnotherWorkerIsRefused(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here")
	}
	lineageWas := nodeLineage
	t.Cleanup(func() { nodeLineage = lineageWas })
	nodeLineage = func() []int { return nil } // this test's process is the runtime's (TestMCPAssistantFromARuntime)
	n, hub := runtimeNode(t)
	calls := assistantHub(hub)
	prepareAssistantForTest(t, n, ".persona/assistant", nil, nil)
	host := dialRuntime(t, n, assistantRuntimeHello())
	sessionA := startedAssistant(t, n, host)
	cwd := filepath.Join(n.home, ".persona", "assistant")
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": "session-b1", "cwd": cwd, "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	raw, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "dsh", "cwd": cwd, "text": "hello"})
	if err != nil || !strings.Contains(string(raw), "session-b1") {
		t.Fatalf("second conversation: %s %v", raw, err)
	}
	const sessionB = "session-b1"
	sockDir, err := os.MkdirTemp("/tmp", "mcpw") // unix socket paths are short on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go n.serveSock(t.Context(), c)
		}
	}()
	worker := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRuntimeWorkerHelperProcess$")
	worker.Env = append(os.Environ(), "PERSONA_TEST_WORKER_SOCK="+sock)
	stdin, err := worker.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := worker.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = worker.Wait() })
	if err := host.peer.Notify("runtime.assistant_pids", map[string]any{"pids": map[string]int{sessionB: worker.Process.Pid}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the worker report", func() bool { return len(n.runtimes.assistantWorkers()) == 1 })
	answers := bufio.NewReader(stdout)
	call := func(session string) map[string]any {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"kind": "mcp.call", "name": "todo_create", "args": map[string]any{"title": "x"},
			"assistant": true, "session_id": session})
		if _, err := stdin.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
		line, err := answers.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(line, &out); err != nil {
			t.Fatalf("answer %q: %v", line, err)
		}
		return out
	}
	hubCalls := func() int {
		calls.mu.Lock()
		defer calls.mu.Unlock()
		return len(calls.calls)
	}
	before := hubCalls()
	if r := call(sessionA); r["is_error"] != true || !strings.Contains(callText(r), "another assistant conversation") {
		t.Fatalf("conversation B's process acting as A: %v", r)
	}
	if hubCalls() != before {
		t.Fatal("the impersonating call reached the hub")
	}
	if r := call(sessionB); r["is_error"] == true {
		t.Fatalf("conversation B's own call: %v", r)
	}
	if hubCalls() != before+1 {
		t.Fatal("conversation B's own call did not reach the hub")
	}
	calls.mu.Lock()
	last := string(calls.calls[len(calls.calls)-1])
	calls.mu.Unlock()
	if !strings.Contains(last, `"session_id":"session-b1"`) {
		t.Fatalf("hub call %s", last)
	}
}
