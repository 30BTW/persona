//go:build !node_shard || node_assistant

package node

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// What a process holds that is no turn, and that stopping it would lose (#7315, assistant_round.go workingLocked,
// stopSettled, roundSettled): a message Claude Code has said nothing of yet, a line the reader has not got to, and the
// messages a queue edit cancelled and has yet to write again.

// holdTestProc is queueTestProc's process as one that can be stopped, its turn running, quiet for long enough to
// settle once it stops working.
func holdTestProc(t *testing.T, texts ...string) (*Node, *nodeassistant.Process, *fakeClaudeIn) {
	t.Helper()
	n, p, f := queueTestProcAs(t, func(s *procNow) { s.Cmd, s.Born, s.InitSeen = &exec.Cmd{}, time.Now().Add(-time.Minute), true }, texts...)
	return n, p, f
}

// quietNow returns once p has printed nothing for a settle.
func quietNow(t *testing.T, p *nodeassistant.Process) {
	t.Helper()
	waitFor(t, "the process to be quiet for a settle", func() bool { return p.Quiet() >= settleFor() })
}

// stoppedNow is whether the node stops p, the conversation's process, at one look now (stopSettled with a context
// already ended: no wait for it to settle).
func stoppedNow(n *Node, p *nodeassistant.Process) bool {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return n.stopSettled(ctx, p)
}

func writeText(t *testing.T, p *nodeassistant.Process, text string) string {
	t.Helper()
	if err := p.WriteInput(agentexec.ProcessInput{Text: text, Content: contentOf([]map[string]any{{"type": "text", "text": text}})}); err != nil {
		t.Fatal(err)
	}
	lines := nowOf(p).Stdin.(*fakeClaudeIn).userLines()
	return lines[len(lines)-1].id
}

// Claude Code says it queued a message within a millisecond of its write (measured on 2.1.322), which the reader may
// get before the writer goes on: the message is remembered before it is written, so that line is not dropped and the
// message shows queued. One whose write failed is not remembered.
func TestALifecycleLineBeforeTheWriteReturnsIsKept(t *testing.T) {
	_, p, f := holdTestProc(t)
	f.queueAtOnce = true
	writeText(t, p, "fast")
	if got := queuedNow(p); !slices.Equal(got, []string{"fast"}) {
		t.Fatalf("queued %q, want the message Claude Code queued as it was written", got)
	}
	f.failUsers = errors.New("broken pipe")
	if err := p.WriteInput(agentexec.ProcessInput{Text: "lost", Content: contentOf([]map[string]any{{"type": "text", "text": "lost"}})}); err == nil {
		t.Fatal("the failed write went through")
	}
	if left := len(p.HeldInputs()); left != 1 {
		t.Fatalf("%d messages remembered, want only the one written", left)
	}
}

// A message written to a Claude Code that says what became of each one is held until it says so: its lines may wait
// in the pipe behind a turn's result, or Claude Code may not have read it yet, and a process stopped then never runs
// it. A started line starts a turn also for a message the node no longer knows. A Claude Code that never said anything
// of its messages holds only what it queued.
func TestAMessageClaudeCodeHasNotSpokenOfHoldsTheProcess(t *testing.T) {
	shortSettle(t, 200*time.Millisecond)
	t.Run("held until its lifecycle comes", func(t *testing.T) {
		n, p, _ := holdTestProc(t, "the round") // its lifecycle lines say what became of every message
		round := string(p.HeldInputs()[0].ID)
		feedAssistant(n, p, fmt.Sprintf(lifecycleShape, round, "started"))
		id := writeText(t, p, "the owner's question") // on its way in as the round's turn ends
		feedAssistant(n, p, turnResult)
		quietNow(t, p)
		if stoppedNow(n, p) {
			t.Fatal("stopped with a message Claude Code had said nothing of")
		}
		feedAssistant(n, p, fmt.Sprintf(lifecycleShape, id, "queued"))
		quietNow(t, p)
		if stoppedNow(n, p) {
			t.Fatal("stopped with a message queued")
		}
		feedAssistant(n, p, fmt.Sprintf(lifecycleShape, id, "started"), turnResult, fmt.Sprintf(lifecycleShape, id, "completed"))
		quietNow(t, p)
		if !stoppedNow(n, p) {
			t.Fatal("not stopped once its message's turn ended")
		}
	})
	t.Run("a started line of a message it no longer knows", func(t *testing.T) {
		n, p, _ := holdTestProc(t)
		feedAssistant(n, p, turnResult, fmt.Sprintf(lifecycleShape, "written-long-ago", "started"))
		if working, _ := workingNow(n, p); !working {
			t.Fatal("the turn Claude Code started is not under way")
		}
	})
	t.Run("a Claude Code without lifecycle lines", func(t *testing.T) {
		n, p, _ := holdTestProc(t)
		writeText(t, p, "the owner's question")
		feedAssistant(n, p, turnResult)
		quietNow(t, p)
		if !stoppedNow(n, p) {
			t.Fatal("a Claude Code that never says what became of its messages is held by one")
		}
	})
}

// While the reader is on a line (a turn's result, whose transcript refresh and pushes can take a while), the lines
// behind it wait in the pipe, a turn's init among them: the process is not quiet, however long that line took, until
// the reader is back at the pipe.
func TestALineNotReadYetKeepsTheProcess(t *testing.T) {
	n, p, _ := holdTestProc(t)
	n.deltaMu.Lock() // the result's live-text clear waits: the reader stays on that line
	read := make(chan struct{})
	go func() {
		defer close(read)
		feedAssistant(n, p, turnResult)
	}()
	waitFor(t, "the result to end the turn", func() bool {
		return !p.Turning()
	})
	ended := time.Now()
	waitFor(t, "the reader to be on that line for longer than a settle", func() bool { return time.Since(ended) > settleFor() })
	stopped := stoppedNow(n, p)
	n.deltaMu.Unlock()
	<-read
	if stopped {
		t.Fatal("stopped while a line behind the result was not read yet")
	}
	if stoppedNow(n, p) { // the quiet counts from when the reader was done with the line
		t.Fatal("stopped as the reader got back to the pipe, before the line behind the result")
	}
	feedAssistant(n, p, turnInitLine) // the turn Claude Code started on its own, read now
	if working, _ := workingNow(n, p); !working {
		t.Fatal("the turn Claude Code started is not under way")
	}
	n.mu.Lock()
	current := n.processes.Session(queueTestID) == p
	n.mu.Unlock()
	if !current {
		t.Fatal("the process was let go")
	}
}

// A round's process marked to retire is not let go in the middle of a queue edit: once the last cancel went through,
// nothing is queued and it may look settled, but the edit has yet to write the cancelled messages again, and they
// would go into a process let go. The edit holds the conversation (assistantLife) as retiring takes it.
func TestARetiringRoundProcessWaitsForAQueueEdit(t *testing.T) {
	n, p, f := holdTestProc(t, "a", "b")
	held := p.HeldInputs()
	ids := []string{string(held[0].ID), string(held[1].ID)}
	p.RetireOnceSettled() // a message joined it while it worked, and the look is on its way
	n.settleSoon(p)
	feedAssistant(n, p, turnResult) // the turn they waited behind ended; both still queued
	paused, resume := make(chan struct{}), make(chan struct{})
	f.onControl = func(request map[string]any) {
		if request["message_uuid"] == ids[1] {
			// The second cancel went through (its own line removed b), its answer not back yet: nothing is queued,
			// and the process printed nothing for a settle.
			p.CommandLifecycle(ids[1], "cancelled")
			quietNow(t, p)
			close(paused)
			<-resume
		}
	}
	edited := make(chan error, 1)
	go func() {
		_, err := n.assistantEditQueue(context.Background(), queueTestID, []int{1, 0}, nil)
		edited <- err
	}()
	<-paused
	looked := make(chan struct{}) // the retiring look comes now
	if unlock, free := n.assistantExec().Life().TryTake(queueTestID); free {
		unlock()
		n.roundSettled(p)
		close(looked)
	} else {
		go func() {
			defer close(looked)
			n.roundSettled(p)
		}()
		waitFor(t, "the look to find the process settled", func() bool { // it waits for the lock now
			return goroutineAt("", "node.(*Node).letRetiredGo(")
		})
	}
	close(resume)
	if err := <-edited; err != nil {
		t.Fatal(err)
	}
	<-looked
	n.mu.Lock()
	current := n.processes.Session(queueTestID) == p
	n.mu.Unlock()
	if !current {
		t.Fatal("the round's process was let go in the middle of the queue edit")
	}
	again := f.userLines()[2:]
	if len(again) != 2 || again[0].text != "b" || again[1].text != "a" {
		t.Fatalf("written again %+v, want b then a", again)
	}
}

type closeProbeStdin struct {
	onClose func()
}

func (s *closeProbeStdin) Write(p []byte) (int, error) { return len(p), nil }
func (s *closeProbeStdin) Close() error {
	if s.onClose != nil {
		s.onClose()
	}
	return nil
}

// stopSettled must release p.mu before calling p.stop() (avoiding self-deadlock when p.stop() invokes p.inShellInit()
// on an unstarted Claude process), refuse to stop processes with pending controls, active recoveries, or in-flight
// hooks, and clear Codex akeys + cached task observations via takeAssistantLocked.
func TestStopSettledReleasesLockGuardsActiveAndCleansCodexKey(t *testing.T) {
	t.Run("p.mu unlocked before p.stop and inShellInit", func(t *testing.T) {
		n := assistantNode(t)
		const sid = "55555555-5555-4555-8555-555555555555"
		muHeldDuringStop := false
		inShellInitCalled := false
		var p *nodeassistant.Process
		in := &closeProbeStdin{onClose: func() {
			looked := make(chan bool, 1)
			go func() { looked <- p.InShellInit() }() // takes p.mu
			select {
			case inShellInitCalled = <-looked:
			case <-time.After(5 * time.Second):
				muHeldDuringStop = true
			}
		}}
		p = testProc(agentexec.ProcessStart{ID: sid, Agent: "claude", Cmd: &exec.Cmd{}, Stdin: in, Born: time.Now().Add(-time.Minute)},
			func(p *nodeassistant.Process) { p.WatchedOn(nil, nil, false) }) // unstarted: inShellInit() acquires p.mu
		quietNow(t, p)
		n.mu.Lock()
		n.processes.Register(sid, "", p)
		n.mu.Unlock()

		if !stoppedNow(n, p) {
			t.Fatal("settled process was not stopped")
		}
		if muHeldDuringStop {
			t.Fatal("p.mu was still held when p.stop() ran (self-deadlocks p.inShellInit)")
		}
		if !inShellInitCalled {
			t.Fatal("expected p.inShellInit() to observe unstarted shell state without deadlocking")
		}
	})

	for _, tc := range []struct {
		name string
		set  func(n *Node, p *nodeassistant.Process) func()
	}{
		{name: "pending control", set: func(_ *Node, p *nodeassistant.Process) func() {
			return pendingControl(t, p)
		}},
		{name: "active recovery", set: func(n *Node, p *nodeassistant.Process) func() {
			n.mu.Lock()
			n.recoveryReg().Replace(map[string]*assistantTurnRecovery{p.ID(): {proc: p}})
			n.mu.Unlock()
			return func() {}
		}},
		{name: "active hook flight", set: func(n *Node, p *nodeassistant.Process) func() {
			return n.hookFlights.enter(p.ID())
		}},
	} {
		t.Run("keeps process with "+tc.name, func(t *testing.T) {
			n := assistantNode(t)
			const sid = "66666666-6666-4666-8666-666666666666"
			closed := false
			p := testProc(agentexec.ProcessStart{ID: sid, Agent: "claude", Cmd: &exec.Cmd{}, Stdin: &closeProbeStdin{onClose: func() { closed = true }}, Born: time.Now().Add(-time.Minute)})
			quietNow(t, p)
			n.mu.Lock()
			n.processes.Register(sid, "", p)
			n.mu.Unlock()
			cleanup := tc.set(n, p)
			defer cleanup()

			if stoppedNow(n, p) {
				t.Fatalf("stopSettled stopped process during %s", tc.name)
			}
			if closed {
				t.Fatalf("stdin closed during %s", tc.name)
			}
			n.mu.Lock()
			kept := n.processes.Session(sid) == p
			n.mu.Unlock()
			if !kept {
				t.Fatalf("process removed from the process directory during %s", tc.name)
			}
		})
	}

	t.Run("clears Codex akeys and invalidates observed tasks", func(t *testing.T) {
		n := assistantNode(t)

		const sid = "77777777-7777-4777-8777-777777777777"
		p := testProcAt(agentexec.ProcessStart{ID: sid, Agent: "codex", Cmd: &exec.Cmd{}, Stdin: &closeProbeStdin{}, Born: time.Now().Add(-time.Minute)}, agentexec.ProcessRun{TasksObserved: true}, modelExecution{})
		nodeassistant.NewCodexConn(p, agentexec.CodexLink{Key: "codex-settled-key"}, nil, nil, nil)
		quietNow(t, p)
		n.mu.Lock()
		n.processes.Register(sid, "", p)
		n.processes.Register("", "codex-settled-key", p)
		n.mu.Unlock()

		if !stoppedNow(n, p) {
			t.Fatal("settled Codex process was not stopped")
		}
		n.mu.Lock()
		procLeft := n.processes.Session(sid)
		keyLeft := n.processes.Provisional("codex-settled-key")
		n.mu.Unlock()
		if procLeft != nil || keyLeft != nil {
			t.Fatalf("stale entries left after stopSettled: proc=%v key=%v", procLeft != nil, keyLeft != nil)
		}
		observed := nowOf(p).TasksObserved
		if observed {
			t.Fatal("tasksObserved was not invalidated on settled Codex stop")
		}
	})
}
