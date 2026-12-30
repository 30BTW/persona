package assistant

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const startFailureToken = "sk-synthetic-4406-000111222333444555666777888999"

func newProcess(start agentexec.ProcessStart) *Process {
	return NewProcess(start, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
}

// quietStdin takes what is written and never answers; closed says how often it was closed.
type quietStdin struct{ closed int }

func (s *quietStdin) Write(b []byte) (int, error) { return len(b), nil }
func (s *quietStdin) Close() error                { s.closed++; return nil }

func discardLogger() *log.Logger { return log.New(io.Discard, "", 0) }

func TestStartFailureRedactsSecretsAndKeepsTheConversationID(t *testing.T) {
	const id = "a4406000-0000-4000-8000-000000000016"
	for _, conversation := range []string{id, ""} {
		p := newProcess(agentexec.ProcessStart{ID: agentexec.SessionID(conversation), Launcher: "mycc", Born: time.Now()})
		p.keepStderr([]string{"ANTHROPIC_AUTH_TOKEN=" + startFailureToken, "session " + conversation + " gone"})
		close(p.exitCh)
		msg := p.StartFailure().Error()
		if strings.Contains(msg, startFailureToken) || !strings.Contains(msg, "•••") {
			t.Fatalf("start failure leaks the secret: %q", msg)
		}
		if !strings.Contains(msg, "session "+conversation+" gone") || strings.Contains(msg, "\x00") {
			t.Fatalf("the conversation id was taken for a secret: %q", msg)
		}
	}
}

func TestAnAssistantThatDoesNotStartSaysWhy(t *testing.T) {
	const id = "0c000000-0000-4000-8000-000000000021"
	said := func(born time.Time, lines string) string {
		var buf bytes.Buffer
		newProcess(agentexec.ProcessStart{ID: id, Launcher: "claude", Born: born}).WatchStderr(log.New(&buf, "", 0), io.NopCloser(strings.NewReader(lines)))
		return buf.String()
	}
	if out := said(time.Now(), "Welcome\nopen terminal failed: not a terminal\n"); !strings.Contains(out, "assistant 0c000000: claude exited") || !strings.Contains(out, "Welcome | open terminal failed: not a terminal") {
		t.Fatalf("log: %q", out)
	}
	if out := said(time.Now().Add(-time.Hour), "bye\nAPI Error: overloaded\n"); out != "assistant 0c000000: API Error: overloaded\n" {
		t.Fatalf("log: %q", out)
	}
	if out := said(time.Now(), ""); out != "" {
		t.Fatalf("log: %q", out)
	}
}

// A local launcher that does not answer initialize is stopped as any process of the node's: marked stopped, so its
// runner ends the child and its launch slot is free again.
func TestAwaitLocalLauncherHandshakeFailureStopsTheProcess(t *testing.T) {
	in := &quietStdin{}
	p := newProcess(agentexec.ProcessStart{ID: "abc12345", Agent: "claude", Launcher: "localcc", Stdin: in})
	err := p.AwaitLocalLauncher(context.Background(), 20*time.Millisecond, 10*time.Millisecond, false, discardLogger())
	var refused *rpc.Error
	if !errors.As(err, &refused) || refused.Code != assistantwire.CodeAssistantStartFailed {
		t.Fatalf("an unanswering launcher: %v", err)
	}
	if !p.Stopped() || in.closed != 1 {
		t.Fatalf("stopped %v, input closed %d times", p.Stopped(), in.closed)
	}
}

func TestAwaitLocalLauncherSuccessLeavesTheProcess(t *testing.T) {
	in := &answeringStdin{}
	p := newProcess(agentexec.ProcessStart{ID: "abc12345", Agent: "claude", Launcher: "localcc", Stdin: in})
	in.p = p
	if err := p.AwaitLocalLauncher(context.Background(), time.Second, 10*time.Millisecond, false, discardLogger()); err != nil || p.Stopped() || in.closed != 0 {
		t.Fatalf("an answering launcher: %v, stopped %v", err, p.Stopped())
	}
}

type answeringStdin struct {
	quietStdin
	p *Process
}

func (s *answeringStdin) Write(b []byte) (int, error) {
	go s.p.ControlResponse(agentexec.ControlResponse{RequestID: "persona-1", Subtype: "success"})
	return len(b), nil
}

// An external adapter that does not answer has its process group ended at once; it is not marked stopped, so its exit
// is still reported as its own.
func TestConfirmExternalInitializeTimeoutEndsTheGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a process group")
	}
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = osproc.GroupAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := newProcess(agentexec.ProcessStart{ID: "abc12345", Agent: "claude", Launcher: proto.ExternalLauncherName("adapter", "target"), Cmd: cmd, Stdin: &quietStdin{}})
	go func() { _ = cmd.Wait(); close(p.exitCh) }()
	err := p.ConfirmExternalInitialize(context.Background(), 20*time.Millisecond, 10*time.Second, func(error) error { return nil }, discardLogger())
	var refused *rpc.Error
	if !errors.As(err, &refused) || refused.Code != "adapter_timeout" {
		t.Fatalf("an unanswering adapter: %v", err)
	}
	if p.Alive() || p.Stopped() {
		t.Fatalf("alive %v, stopped %v: want its group ended and no stop of the node's", p.Alive(), p.Stopped())
	}
}

func TestAssistantStderrWaitHelper(t *testing.T) {
	switch os.Getenv("PERSONA_TEST_STDERR_WAIT_HELPER") {
	case "1":
		fmt.Fprint(os.Stderr, "launcher setup failed\n\x1b[31mERROR\x1b[0m: last startup diagnostic")
		os.Exit(1)
	case "long":
		fmt.Fprintln(os.Stderr, strings.Repeat("x", 128*1024))
		os.Exit(0)
	}
}

func stderrWaitProcess() *Process {
	p := newProcess(agentexec.ProcessStart{ID: "stderr-test-session", Launcher: "test-launcher", Born: time.Now()})
	p.stderrDone = make(chan struct{})
	return p
}

func TestAssistantStderrSurvivesWait(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestAssistantStderrWaitHelper$")
	home := t.TempDir()
	cmd.Env = []string{"PERSONA_TEST_STDERR_WAIT_HELPER=1", "GOMAXPROCS=1", "HOME=" + home, "TMPDIR=" + home}
	stderr, closeWriter, err := StderrPipe(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	closeWriter()
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 1 { // before anything reads the pipe
		t.Fatalf("helper exit: %v", err)
	}
	p := stderrWaitProcess()
	close(p.exitCh)
	go p.WatchStderr(log.New(io.Discard, "", 0), stderr)
	select {
	case <-p.stderrDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stderr reader did not finish after the process exited")
	}
	msg := p.StartFailure().Error()
	if !strings.Contains(msg, "launcher setup failed | ERROR: last startup diagnostic") || strings.Contains(msg, "\x1b") {
		t.Fatalf("startup diagnostic was lost after Wait: %q", msg)
	}
	if _, err := stderr.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("stderr reader did not close its pipe: %v", err)
	}
}

func TestAssistantStderrLongLineDoesNotBlockWait(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestAssistantStderrWaitHelper$")
	home := t.TempDir()
	cmd.Env = []string{"PERSONA_TEST_STDERR_WAIT_HELPER=long", "GOMAXPROCS=1", "HOME=" + home, "TMPDIR=" + home}
	stderr, closeWriter, err := StderrPipe(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	closeWriter()
	p := stderrWaitProcess()
	go p.WatchStderr(log.New(io.Discard, "", 0), stderr)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("long stderr line blocked or broke the process: %v", err)
	}
	select {
	case <-p.stderrDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stderr reader did not drain the long line")
	}
}
