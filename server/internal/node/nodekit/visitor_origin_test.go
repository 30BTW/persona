package nodekit

import (
	"os"
	"os/exec"
	"slices"
	"testing"
)

func TestVisitorProcessesOf(t *testing.T) {
	v := VisitorProcesses{}
	v.Add(10, "terminal", true)
	v.Add(20, "web", false)
	v.Add(20, "web-2", false)
	for _, c := range []struct {
		line    []int
		session string
		unsure  []string
	}{
		{nil, "", nil},
		{[]int{3, 4}, "", nil},
		{[]int{3, 10, 4}, "terminal", nil},
		{[]int{3, 20, 4}, "", []string{"web", "web-2"}},
		{[]int{3, 20, 10}, "terminal", nil}, // pi-web started from the visitor's own Pi
	} {
		if session, unsure := v.Of(c.line); session != c.session || !slices.Equal(unsure, c.unsure) {
			t.Errorf("%v: %q %q, want %q %q", c.line, session, unsure, c.session, c.unsure)
		}
	}
}

func TestAVisitorsSessionStaysWhereItsCommandsRunFrom(t *testing.T) {
	kept := visitorProcess(os.Getpid(), true)
	inside, elsewhere := VisitorProcesses{}, VisitorProcesses{}
	inside.Keep(kept, "s", []int{os.Getppid(), os.Getpid()})
	inside.Add(os.Getppid(), "s", true)
	if got := inside.Where("s", kept); got != kept {
		t.Errorf("listed by its own command: %q, want %q", got, kept)
	}
	elsewhere.Keep(kept, "s", []int{os.Getppid()})
	elsewhere.Add(os.Getppid(), "s", false)
	if got, want := elsewhere.Where("s", kept), visitorProcess(os.Getppid(), false); got != want {
		t.Errorf("moved to another process: %q, want %q", got, want)
	}
}

func TestVisitorProcessEndsWithItsProcess(t *testing.T) {
	if pid, alone := VisitorProcessRunning(visitorProcess(os.Getpid(), true)); pid != os.Getpid() || !alone {
		t.Fatalf("this process: %d %v", pid, alone)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := visitorProcess(cmd.Process.Pid, false)
	_ = cmd.Wait()
	for _, p := range []string{p, "", "nonsense", visitorProcess(0, true), "1 true linux:1"} {
		if pid, _ := VisitorProcessRunning(p); pid != 0 {
			t.Errorf("%q runs as %d", p, pid)
		}
	}
}
