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

func TestOwnPi(t *testing.T) {
	for _, c := range []struct {
		agent, runtime string
		want           bool
	}{
		{"pi", "pi-4242", true}, {"pi", "pi", true}, {"", "pi", true},
		{"pi", "pi-web", false}, {"pi", "pi-files", false}, {"", "pi-web", false}, {"", "pi-4242", false}, {"claude", "pi", false}, {"", "kiro", false}, {"", "", false},
	} {
		if got := OwnPi(c.agent, c.runtime); got != c.want {
			t.Errorf("agent %q of runtime %q: %v", c.agent, c.runtime, got)
		}
	}
}
