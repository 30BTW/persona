package assistant

import (
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/osproc"
)

// A line longer than the reader takes stops the app-server, which would block on its next write for good.
func TestCodexOverlongLineStopsTheProcess(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no sleep")
	}
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = osproc.GroupAttr() // stop ends its process group, as a start has it
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	inR, inW := io.Pipe()
	defer inW.Close()
	go func() { _, _ = io.Copy(io.Discard, inR) }()
	p := newProcess(agentexec.ProcessStart{Agent: "codex", Launcher: "cx_test", Cmd: cmd, Stdin: inW})
	p.WatchedOn(nil, nil, false)
	go func() { _ = cmd.Wait(); p.Ended(); p.ExitHandled() }()
	NewCodexConn(p, agentexec.CodexLink{Key: "proc-test"}, nil)
	done := make(chan struct{})
	go func() {
		p.readCodex(nil, strings.NewReader("{"+strings.Repeat("a", 256*1024)+"}\n"), 128*1024)
		close(done)
	}()
	select {
	case <-p.Exited():
	case <-time.After(10 * time.Second):
		t.Fatal("the app-server that printed an overlong line is still running")
	}
	<-done
}
