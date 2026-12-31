package localext_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/localext"
)

func TestMCPCallerCwdFromProcessRecord(t *testing.T) {
	var processes nodeassistant.Owner
	proc := func(id, cwd string, pid int) *nodeassistant.Process {
		start := agentexec.ProcessStart{ID: agentexec.SessionID(id), Cwd: cwd}
		if pid != 0 {
			start.Cmd = &exec.Cmd{Process: &os.Process{Pid: pid}}
		}
		return nodeassistant.NewProcess(start, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	}
	processes.Register("health", "", proc("health", "/home/u/.persona/health", 100))
	processes.Register("nested", "", proc("nested", "/home/u/project", 200))
	processes.Register("unstarted", "", proc("unstarted", "/home/u/.persona/health", 0))
	exited := proc("exited", "/home/u/.persona/health", 400)
	exited.WatchedOn(nil, nil, false)
	exited.Started()
	exited.Ended()
	exited.ExitHandled()
	processes.Register("exited", "", exited)
	codex := proc("", "/home/u/.persona/health", 500)
	nodeassistant.NewCodexConn(codex, agentexec.CodexLink{Key: "proc-key"}, nil)
	processes.Register("", "proc-key", codex)
	processes.KeepSpare(proc("spare", "/home/u/.persona/assistant", 600))

	roots := localext.NewCallerRoots()
	for _, p := range processes.PIDRoots() {
		roots.AddProcess(p)
	}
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
			if got := roots.Resolve(tc.pids, tc.session, func(key string) string { return key }); got != tc.want {
				t.Fatalf("cwd = %q, want %q", got, tc.want)
			}
		})
	}
}
