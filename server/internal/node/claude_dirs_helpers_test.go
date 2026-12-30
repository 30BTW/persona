package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

type fakeClaudeSource struct {
	mu     sync.Mutex
	normal func() (map[int]claude.ProcEnv, bool)
	fresh  func() (map[int]claude.ProcEnv, bool)
	env    func(pid int) (string, error)
}

func (f *fakeClaudeSource) Scan(fresh bool) (map[int]claude.ProcEnv, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fresh && f.fresh != nil {
		return f.fresh()
	}
	if f.normal != nil {
		return f.normal()
	}
	return map[int]claude.ProcEnv{}, true
}
func (f *fakeClaudeSource) Environ(pid int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.env != nil {
		return f.env(pid)
	}
	return "", os.ErrNotExist
}

type testDirSinks struct {
	claudeDirHost
	mu     sync.Mutex
	report func([]string)
}

func (s *testDirSinks) ReportClaudeDirs(dirs []string) {
	s.mu.Lock()
	fn := s.report
	s.mu.Unlock()
	if fn != nil {
		fn(dirs)
	} else {
		s.claudeDirHost.ReportClaudeDirs(dirs)
	}
}

type dirHarness struct {
	src   *fakeClaudeSource
	sinks *testDirSinks
}

var testDirHarnesses sync.Map

func testHarness(n *Node) *dirHarness { return testHarnessWith(n, nil) }

// testHarnessWith installs the owner atomically with its process source already configured, so a background host
// inventory scan cannot observe an owner whose fake source is still empty.
func testHarnessWith(n *Node, setup func(*fakeClaudeSource)) *dirHarness {
	if v, ok := testDirHarnesses.Load(n); ok {
		h := v.(*dirHarness)
		if setup != nil {
			setup(h.src)
		}
		return h
	}
	src := &fakeClaudeSource{}
	if setup != nil {
		setup(src)
	}
	sinks := &testDirSinks{claudeDirHost: claudeDirHost{n: n}}
	d := machineops.NewClaudeDirs(sinks.claudeDirHost, sinks.claudeDirHost, sinks.claudeDirHost, sinks, src)
	n.claudeDirs = d
	h := &dirHarness{src: src, sinks: sinks}
	testDirHarnesses.Store(n, h)
	return h
}
func newTestClaudeDirs(n *Node) *machineops.ClaudeDirs {
	testHarness(n)
	return n.claudeDirs
}
func testSetScan(n *Node, scan func() map[int]claude.ProcEnv) {
	testHarnessWith(n, func(s *fakeClaudeSource) {
		s.normal = func() (map[int]claude.ProcEnv, bool) { return scan(), true }
	})
}
func testSetScanChecked(n *Node, scan func() (map[int]claude.ProcEnv, bool)) {
	testHarnessWith(n, func(s *fakeClaudeSource) { s.normal = scan })
}
func testSetScanFresh(n *Node, scan func() (map[int]claude.ProcEnv, bool)) {
	testHarnessWith(n, func(s *fakeClaudeSource) { s.fresh = scan })
}
func testProcEnv(n *Node, fn func(int) (string, error)) {
	testHarnessWith(n, func(s *fakeClaudeSource) { s.env = fn })
}
func testReport(n *Node, fn func([]string))      { testHarness(n).sinks.report = fn }
func testSetBlocked(n *Node, dirs []string)      { testHarness(n); n.claudeDirs.SetBlockedClaude(dirs) }
func testSetBlockedAgent(n *Node, dirs []string) { testHarness(n); n.claudeDirs.SetBlockedAgent(dirs) }
func testSetKnown(n *Node, dirs []string, explicit ...*[]string) {
	testHarness(n)
	var ex *[]string
	if len(explicit) > 0 {
		ex = explicit[0]
	}
	n.claudeDirs.SetKnown(dirs, ex)
}
func pidDirs(dirs []string) map[int]string {
	out := map[int]string{}
	for i, d := range dirs {
		out[i+1] = d
	}
	return out
}
func testConfigDirs(n *Node, dirs map[int]string) {
	testHarnessWith(n, func(s *fakeClaudeSource) {
		s.normal = func() (map[int]claude.ProcEnv, bool) {
			out := make(map[int]claude.ProcEnv, len(dirs))
			for pid, dir := range dirs {
				out[pid] = claude.ProcEnv{ConfigDir: dir}
			}
			return out, true
		}
	})
}
func testSeedFound(n *Node, dirs []string) { testConfigDirs(n, pidDirs(dirs)); n.claudeDirs.Refresh() }
func testSeedByPID(n *Node, byPID map[int]string) {
	testConfigDirs(n, byPID)
	n.claudeDirs.Refresh()
}
func testSeedBySession(n *Node, bySession map[string]claude.ProcEnv) {
	src := testHarness(n).src
	envs := map[int]claude.ProcEnv{}
	i := 1
	for id, env := range bySession {
		pid := i
		i++
		envs[pid] = env
		dir := env.ConfigDir
		if dir == "" {
			dir = filepath.Join(n.home, ".claude")
		}
		sessDir := filepath.Join(dir, "sessions")
		if err := os.MkdirAll(sessDir, 0o755); err == nil {
			_ = os.WriteFile(filepath.Join(sessDir, strconv.Itoa(pid)+".json"), []byte(`{"pid":`+strconv.Itoa(pid)+`,"sessionId":"`+id+`"}`), 0o600)
		}
	}
	src.normal = func() (map[int]claude.ProcEnv, bool) { return envs, true }
	n.claudeDirs.RefreshForce()
}
func setFatalClaudeScan(n *Node, t testing.TB) {
	t.Helper()
	testSetScan(n, func() map[int]claude.ProcEnv {
		t.Fatal("scoped node scanned the user's Claude processes")
		return nil
	})
}
