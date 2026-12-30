package assistant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/resident/listpush"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/testkit/runnerexit"
)

func captureRunnerLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func TestRunnerExitDiagnostics(t *testing.T) {
	buf := captureRunnerLog(t)
	runner := &Runner{meta: runnerproto.Metadata{ChildPID: 42}}
	trace := &runner.trace
	trace.Begin("private-input")
	streams := sessionexec.NewRunnerStreams(0)
	streams.CloseWrite()
	if err := trace.Hand("fixture", 42, false, 7, streams, []byte("private-body")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("delivery error = %v", err)
	}
	if trace.Exit("fixture", 42, -1, "signal: killed") == nil {
		t.Fatal("missing child failure")
	}
	trace.Exit("fixture", 42, 1, "private-path")
	trace.ControlError("/private-path", 42, errors.New("private-credential"))
	var stopped atomic.Bool
	if !BeginStop(&stopped, "fixture", nil, false, runner) || BeginStop(&stopped, "fixture", nil, true, runner) {
		t.Fatal("duplicate stop won")
	}
	got := buf.String()
	for _, want := range []string{`conv="fixture" proc=42 trace=` + proto.SendTraceID("private-input"), "reason=stream_delivery_failed stderr=false seq=7 error=closed_pipe", "reason=child_exit exit_code=-1 signal=SIGKILL", "exit_code=1 signal=none", "reason=stop"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "private-") || strings.Count(got, "reason=stop") != 1 {
		t.Fatalf("unsafe or duplicate diagnostic: %s", got)
	}
}

// attachExitFixture is a runner with its child, read by a Runner whose cleanup waits until the test ends: the hub has
// received the child failure by then.
func attachExitFixture(t *testing.T, command ...string) *Runner {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix child")
	}
	dir := testhome.ShortTempDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	const id = "fixture"
	hostDone := make(chan error, 1)
	go func() { hostDone <- noderunner.Run(ctx, noderunner.NewOptions(dir, id, "test", command)) }()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	var client *noderunner.Client
	var meta runnerproto.Metadata
	for client == nil {
		select {
		case err := <-hostDone:
			t.Fatalf("runner ended before attach: %v", err)
		case <-ctx.Done():
			t.Fatal("runner attach timed out")
		case <-tick.C:
			client, meta, _ = noderunner.Attach(ctx, dir, id, 0)
		}
	}
	t.Cleanup(func() { _ = client.Close() })
	meta.PID = 0 // this process is the runner: there is no process of its own to wait for
	s, release := NewRunner(id, "test", nil), make(chan struct{})
	s.OnRetire(func() { <-release })
	s.Attach(client, meta, 0)
	t.Cleanup(func() {
		close(release)
		select {
		case <-s.done:
		case <-ctx.Done():
			t.Error("event reader did not retire")
		}
		select {
		case <-hostDone:
		case <-ctx.Done():
			t.Error("runner did not retire")
		}
	})
	return s
}

// Whoever hands a runner over can only look up how far its input got: an input numbered from 1 again would be one the
// runner takes for a replay and drops.
func TestInputsWrittenOnlyReadsTheSequence(t *testing.T) {
	s := attachExitFixture(t, "/bin/cat")
	var written func(sessionhost.ConvID) uint64 = InputsWritten // nothing more of the sequences leaves the package
	lines := bufio.NewReader(s.Stdout())
	for i, text := range []string{"one\n", "two\n", "three\n"} {
		if _, err := s.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
		if got, err := lines.ReadString('\n'); err != nil || got != text {
			t.Fatalf("the CLI got %q, %v; want %q", got, err, text)
		}
		if got := written(sessionhost.ConvID(s.Conv())); got != uint64(i+1) {
			t.Fatalf("input %d is numbered %d", i+1, got)
		}
	}
	if err := s.Signal(true); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerActiveExitReachesHub(t *testing.T) {
	buf := captureRunnerLog(t)
	s := attachExitFixture(t, "/bin/cat")
	id := s.Conv()
	var sent listpush.SentList
	var hub bytes.Buffer
	peer := rpc.New("hub", &hub)
	active := []proto.Session{{SessionID: id, Assistant: true, Status: proto.StatusWorking}}
	sent.Send(peer, active, false, false, false, nil, 0)
	hub.Reset()
	if err := s.Signal(true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.childDone:
	case <-time.After(3 * time.Second):
		t.Fatal("child exit waited for cleanup")
	}
	ended := s.Wait()
	if ended == nil {
		t.Fatal("missing child failure")
	}
	failure, kind := ExitFailure(nil, nil, ended, func(text string) string { return text })
	sent.SendExit(peer, func() []proto.Session { return active }, id, failure, kind)
	for _, want := range []string{"sessions.changed", id, "exited unexpectedly"} {
		if !strings.Contains(hub.String(), want) {
			t.Fatalf("missing %q in %s", want, hub.String())
		}
	}
	if !strings.Contains(buf.String(), "reason=signal_request signal=kill error=none") || !strings.Contains(buf.String(), "reason=child_exit") {
		t.Fatalf("missing termination diagnostics: %s", buf.String())
	}
}

func TestRunnerExitWaitsForFinalResult(t *testing.T) {
	s := attachExitFixture(t, "/bin/sh", "-c", `read input && echo '{"type":"result","subtype":"success"}'`)
	s.trace.Begin("turn")
	stdout := s.Stdout()
	defer stdout.Close()
	if _, err := s.Write([]byte("start\n")); err != nil {
		t.Fatal(err)
	}
	read := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 256)
		n, _ := stdout.Read(buf)
		read <- buf[:n]
	}()
	// The exit event sets retiring before the result settles and childDone closes; the real child and control
	// pipe expose no channel for that instant.
	for deadline := time.Now().Add(3 * time.Second); !s.retiring.Load(); time.Sleep(time.Millisecond) { // sleep-ok: bounded poll on a real runner pipe; exits as soon as retiring is set
		if time.Now().After(deadline) {
			t.Fatal("exit skipped pending result settlement")
		}
	}
	select {
	case <-s.childDone:
		t.Fatal("child failure released while the result was pending")
	default:
	}
	var result struct{ Type, Subtype string }
	if err := json.Unmarshal(<-read, &result); err != nil || result.Type != "result" || result.Subtype != "success" {
		t.Fatalf("invalid final result: %+v, %v", result, err)
	}
	s.trace.Clear()
	// Returning for the next line acknowledges the result to RunnerStreams.
	if _, err := stdout.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("expected EOF after final result, got %v", err)
	}
	<-s.childDone
	if err := s.Wait(); err != nil || s.AppliedCursor() == 0 {
		t.Fatalf("exit before result: cursor=%d error=%v", s.AppliedCursor(), err)
	}
	if got := s.trace.fields("fixture", 42); !strings.HasSuffix(got, "trace=none") {
		t.Fatalf("idle stop inherited the completed trace: %s", got)
	}
}

// What the control connection says after the child ended does not replace how it ended.
func TestRunnerLateProtocolErrorKeepsTheExit(t *testing.T) {
	child := NewRunner("", "", nil)
	close(child.childDone)
	runnerexit.CheckLateProtocolError(t, func() { child.failed(errors.New("runner protocol failed")) }, child.Wait)
}
