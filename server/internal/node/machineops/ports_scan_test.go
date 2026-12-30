package machineops

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/local/portscan"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestListenerCacheListsOnSweepsAndNewProcesses(t *testing.T) {
	procs := map[int]portscan.Proc{
		10: portscan.NewProc(1, "ttys001", "zsh"),
		11: portscan.NewProc(10, "ttys001", "node"),
	}
	pids := func() []int { return slices.Sorted(maps.Keys(procs)) }
	var listed int
	open := []portscan.Listener{portscan.NewListener(11, 5173, "::1", "node")}
	list := func(pids []int) ([]portscan.Listener, error) {
		listed++
		var out []portscan.Listener
		for _, l := range open {
			if slices.Contains(pids, l.PID()) {
				out = append(out, l)
			}
		}
		return out, nil
	}
	var c listenerCache
	t0 := time.Unix(1_800_000_000, 0)
	step := func(name string, at time.Duration, kicked bool, wantListed int, wantPorts ...int) {
		t.Helper()
		ls, err := c.listeners(pids(), procs, kicked, t0.Add(at), list)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var ports []int
		for _, l := range ls {
			ports = append(ports, l.Port())
		}
		slices.Sort(ports)
		if listed != wantListed || !slices.Equal(ports, wantPorts) {
			t.Fatalf("%s: listed %d times, ports %v; want %d, %v", name, listed, ports, wantListed, wantPorts)
		}
	}
	s := time.Second
	step("first sweep", 0, false, 1, 5173)
	step("kick while the processes are new", 4*s, true, 2, 5173)
	step("kick, nothing new for portQuiet, the listing portSweep old", portscan.PortQuiet, true, 3, 5173)
	step("kick, nothing new", portscan.PortQuiet+4*s, true, 3, 5173)
	step("sweep", portscan.PortQuiet+5*s, false, 4, 5173)
	step("kick after the sweep", portscan.PortQuiet+9*s, true, 4, 5173)

	// A dev server starts: listed on the kicks after it appears, also once it listens a few seconds later.
	procs[12] = portscan.NewProc(10, "ttys001", "next-server")
	step("kick, a new process", 50*s, true, 5, 5173)
	open = append(open, portscan.NewListener(12, 3000, "127.0.0.1", "next-server"))
	step("kick, the new process listens", 54*s, true, 6, 3000, 5173)
	step("kick, quiet again", 50*s+portscan.PortQuiet, true, 7, 3000, 5173) // the listing is 26 s old
	step("kick, quiet, the listing new", 84*s, true, 7, 3000, 5173)

	// An old process opens a port: the kicks reuse the listing until it is portSweep old.
	open = append(open, portscan.NewListener(10, 8080, "0.0.0.0", "zsh"))
	step("kick, an old process listens", 88*s, true, 7, 3000, 5173)
	step("kick, the listing portSweep old", 80*s+portscan.PortSweep, true, 8, 3000, 5173, 8080)

	// A process that exits takes its listeners out of the reused listing without a new one.
	delete(procs, 12)
	step("kick, a process exited", 99*s, true, 8, 5173, 8080)

	// A pid seen again as another process is new.
	procs[11] = portscan.NewProc(10, "ttys001", "python3")
	step("kick, a reused pid", 103*s, true, 9, 5173, 8080)

	// A failed listing is not reused: the next kick lists again, though the good one before it is new.
	step("sweep", 140*s, false, 10, 5173, 8080)
	fail := errors.New("lsof: exit status 2")
	if _, err := c.listeners(pids(), procs, false, t0.Add(145*s), func([]int) ([]portscan.Listener, error) {
		return nil, fail
	}); err != fail {
		t.Fatalf("failed listing: %v", err)
	}
	step("kick after a failure", 146*s, true, 11, 5173, 8080)
}

func TestListenerCacheListsEveryPortSweepUnderKicks(t *testing.T) {
	procs := map[int]portscan.Proc{10: portscan.NewProc(1, "ttys001", "zsh")}
	var at []time.Duration
	var c listenerCache
	t0 := time.Unix(1_800_000_000, 0)
	end := 10 * time.Minute
	for now := time.Duration(0); now <= end; now += portscan.PortKickGap {
		if _, err := c.listeners([]int{10}, procs, now > 0, t0.Add(now), func([]int) ([]portscan.Listener, error) {
			at = append(at, now)
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i, next := range append(at[1:], end) {
		if gap := next - at[i]; gap >= portscan.PortSweep+portscan.PortKickGap {
			t.Fatalf("a listing at %v, the next at %v: %v apart", at[i], next, gap)
		}
	}
	if kicks := int(end/portscan.PortKickGap) + 1; len(at) > kicks/3 {
		t.Fatalf("listed %d times in %d kicked scans", len(at), kicks)
	}
}

func TestProbePanesKeepsEveryPanesProbes(t *testing.T) {
	var hits [2]atomic.Int32
	var ports [2]int
	for i := range hits {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits[i].Add(1)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "<title>pane %d</title>", i)
		}))
		t.Cleanup(srv.Close)
		ports[i] = portOf(t, srv.URL)
	}
	s := &PortScanner{}
	found := map[string][]portscan.Listener{
		"w1:p1": {portscan.NewListener(101, ports[0], "127.0.0.1", "")},
		"w1:p2": {portscan.NewListener(102, ports[1], "127.0.0.1", "")},
	}
	ctx := context.Background()
	for range 2 {
		got := s.probePanes(ctx, found)
		if len(got["w1:p1"]) != 1 || len(got["w1:p2"]) != 1 {
			t.Fatalf("ports = %+v", got)
		}
	}
	if a, b := hits[0].Load(), hits[1].Load(); a != 1 || b != 1 {
		t.Fatalf("two scans asked the servers %d and %d times, want once each", a, b)
	}

	// The second pane's server gone: its result goes, the first pane's stays.
	delete(found, "w1:p2")
	s.probePanes(ctx, found)
	s.mu.Lock()
	_, kept := s.probes["101:"+strconv.Itoa(ports[0])]
	_, stale := s.probes["102:"+strconv.Itoa(ports[1])]
	s.mu.Unlock()
	if !kept || stale {
		t.Fatalf("after the second pane went: first kept %v, second kept %v", kept, stale)
	}
	// No listener found anywhere: nothing is kept.
	s.probePanes(ctx, nil)
	s.mu.Lock()
	left := len(s.probes)
	s.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d results kept with no listener left", left)
	}
	if hits[0].Load() != 1 {
		t.Fatalf("the first server was asked %d times", hits[0].Load())
	}
}

func portOf(t *testing.T, u string) int {
	t.Helper()
	i := strings.LastIndexByte(u, ':')
	p, err := strconv.Atoi(u[i+1:])
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// fakePortSources is a node whose panes all have the same foreground processes; asked counts the reads of them.
type fakePortSources struct {
	panes []string
	pids  []int
	asked int
}

func (f *fakePortSources) set(pids ...int)       { f.pids = pids }
func (f *fakePortSources) LivePaneIDs() []string { return f.panes }
func (f *fakePortSources) PaneProcesses(context.Context, string) ([]int, error) {
	f.asked++
	return f.pids, nil
}
func (f *fakePortSources) PanesForPID(int) []string          { return nil }
func (f *fakePortSources) ProcessArgv(int) ([]string, error) { return nil, nil }
func (f *fakePortSources) IsShellCommand(cmd string) bool {
	return cmd == "sh" || cmd == "dash" || cmd == "bash"
}

// startProc runs name args until the test ends (or it is stopped); its pid.
func startProc(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

// Only a kicked scan reuses the last listing, and not the one after a recheck, however many scans end before listing.
func TestRecheckListsTheSocketsAgain(t *testing.T) {
	s := &PortScanner{}
	if !s.mayReuseListing(true) || s.mayReuseListing(false) {
		t.Fatal("only a kicked scan may reuse the listing")
	}
	s.Recheck()
	s.Scan(context.Background(), &fakePortSources{}, t.Logf, true) // no agents: it ends before listing anything
	if s.mayReuseListing(true) {
		t.Fatal("the scan after a recheck reused the listing")
	}
	if !s.mayReuseListing(true) {
		t.Fatal("the recheck outlived its scan")
	}
}

// A pane's foreground processes are asked for once while its first process stays the same (#5515).
func TestScanPortsAsksForAPanesProcessesOnce(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("ports are scanned on Linux and macOS")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<title>Kept</title>")
	}))
	defer srv.Close()
	port := portOf(t, srv.URL)
	lead := startProc(t, "sleep", "300") // the agent: not a shell, alive for the test
	src := &fakePortSources{panes: []string{"w1:p1"}}
	src.set(lead.Process.Pid, os.Getpid())
	s := &PortScanner{}
	ctx := context.Background()
	hasPort := func() bool {
		return slices.ContainsFunc(s.PanePorts("w1:p1"), func(p proto.Port) bool { return p.Port == port })
	}
	for range 5 {
		s.Scan(ctx, src, t.Logf, false)
		if !hasPort() {
			t.Fatalf("port %d not found in %+v", port, s.PanePorts("w1:p1"))
		}
	}
	if got := src.asked; got != 1 {
		t.Fatalf("5 scans asked the host %d times, want 1", got)
	}

	// The agent exits (a new one starts in the pane): asked again, and then kept again.
	_ = lead.Process.Kill()
	_ = lead.Wait()
	next := startProc(t, "sleep", "300")
	src.set(next.Process.Pid, os.Getpid())
	s.Scan(ctx, src, t.Logf, false)
	s.Scan(ctx, src, t.Logf, false)
	if got := src.asked; got != 2 {
		t.Fatalf("after the first process changed: %d asks, want 2", got)
	}
	if !hasPort() {
		t.Fatal("the server is no longer found after the new first process")
	}

	// A shell first is not kept: claude starting under it would be taken for one of the pane's servers.
	sh := startProc(t, "sh", "-c", "sleep 300; :")
	src.set(sh.Process.Pid, os.Getpid())
	s.roots = nil
	s.Scan(ctx, src, t.Logf, false)
	s.Scan(ctx, src, t.Logf, false)
	if got := src.asked; got != 4 {
		t.Fatalf("with a shell first: %d asks, want 4 (asked on every scan)", got)
	}

	// A pane no longer live is forgotten.
	src.panes = nil
	s.Scan(ctx, src, t.Logf, false)
	if len(s.roots) != 0 {
		t.Fatalf("roots kept for a gone pane: %d", len(s.roots))
	}
}

// A pane's other foreground processes are reused only while each is unchanged.
func TestScanPortsDropsAChangedCachedProcess(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("ports are scanned on Linux and macOS")
	}
	lead := startProc(t, "sleep", "300")
	other := startProc(t, "sleep", "300")
	src := &fakePortSources{panes: []string{"w1:p1"}}
	src.set(lead.Process.Pid, other.Process.Pid, os.Getpid())
	s := &PortScanner{}
	ctx := context.Background()
	s.Scan(ctx, src, t.Logf, false)
	if got := s.roots["w1:p1"].PIDs(); len(got) != 3 {
		t.Fatalf("kept %v, want all 3 pids", got)
	}

	// The second exits: dropped.
	_ = other.Process.Kill()
	_ = other.Wait()
	s.Scan(ctx, src, t.Logf, false)
	if got, want := s.roots["w1:p1"].PIDs(), []int{lead.Process.Pid, os.Getpid()}; !slices.Equal(got, want) {
		t.Fatalf("after the second exited: kept %v, want %v", got, want)
	}

	// The test process's pid stood for another process when it was cached (a reused pid): dropped.
	selfProc := s.procs[os.Getpid()]
	staleProcs := map[int]portscan.Proc{
		lead.Process.Pid: s.procs[lead.Process.Pid],
		os.Getpid():      portscan.NewProc(selfProc.PPID(), selfProc.TTY(), "not-"+selfProc.Cmd()),
	}
	s.roots["w1:p1"] = portscan.NewPaneRoots([]int{lead.Process.Pid, os.Getpid()}, staleProcs)
	s.Scan(ctx, src, t.Logf, false)
	if got, want := s.roots["w1:p1"].PIDs(), []int{lead.Process.Pid}; !slices.Equal(got, want) {
		t.Fatalf("after a reused pid: kept %v, want %v", got, want)
	}
	if got := src.asked; got != 1 {
		t.Fatalf("the host was asked %d times, want 1 (the first process never changed)", got)
	}
}
