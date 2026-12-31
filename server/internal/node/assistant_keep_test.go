//go:build !node_shard || node_assistant

package node

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// keptProc starts cat as a conversation's process: what is written to it comes back as its output.
func keptProc(t *testing.T, n *Node, id, agent string, started ...func(*procNow)) *nodeassistant.Process {
	t.Helper()
	cmd := exec.Command("cat")
	cmd.SysProcAttr = osproc.GroupAttr()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := procNow{ProcessStart: agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: agent, Cmd: cmd, Stdin: stdin, Born: time.Now()}}.proc(started...)
	exitWatched(p)
	n.seat().Connects(p) // before anyone reads it, as a start does: bound later, it could come back from the connection that took it over
	p.Lives()
	if agent != "codex" { // its connection comes later (NewCodexConn), and nothing these cases ask of it is printed
		go n.readAssistant(p, stdout)
	}
	go func() { _ = cmd.Wait(); p.Ended(); p.ExitHandled() }()
	t.Cleanup(func() { p.Stop() })
	n.processes.Register(id, "", p)
	return p
}

// A resident node's connection ends (hub restarted): its conversations go on and the Node serving the next connection takes them over, so their later output belongs to it.
func TestResidentNodeKeepsConversations(t *testing.T) {
	const id, codexID = "11111111-2222-3333-4444-000000000011", "11111111-2222-3333-4444-000000000012"
	a, b := assistantNode(t), assistantNode(t)
	k := residentOf(a, b)
	p := keptProc(t, a, id, "claude")
	cx := keptProc(t, a, codexID, "codex")
	a.seat().Connects(cx)
	nodeassistant.NewCodexConn(cx, agentexec.CodexLink{Key: "codex-key"}, nil)
	a.processes.Register("", "codex-key", cx)
	time.AfterFunc(50*time.Millisecond, a.execution().Held().Take(id)) // a message held for a rewind is on its way
	a.handOverAssistants()
	_, sent := a.execution().Held().TryTake(id)
	w63Check(t, sent, "handover raced a held message")
	w63Check(t, a.processes.Count() == 0, "ended connection retained conversations")
	w63Check(t, cx.Alive() && p.Alive(), "handover stopped a conversation")
	recordtest.Put(b.state, id, recordtest.Row{Launcher: "claude", Cwd: "/home/u/.persona/assistant"})
	adopted := b.takeOverAssistants()
	w63Check(t, len(adopted) == 2 && b.processes.Session(id) == p && b.processes.Session(codexID) == cx && p.Adopted(), "adoption or runner marker missing")
	w63Check(t, b.processes.Provisional("codex-key") == cx && a.processes.Count() == 0 && ownerOf(cx, a) == b, "Codex identity did not move")
	if _, err := nowOf(p).Stdin.Write([]byte(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"description":"watch the deploy"}]}` + "\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if st, _ := recordtest.Get(b.state, id); len(st.Tasks) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the conversation's output did not reach the Node that took it over")
		}
		time.Sleep(10 * time.Millisecond)
	}
	w63Check(t, AssistantsBusy(), "background work must count as busy")
	b.dir = t.TempDir()
	recordtest.Put(b.state, codexID, recordtest.Row{Launcher: "codex"})
	cx.HoldTurn()
	b.handOverAssistants()
	k.end() // the resident node itself ends
	select {
	case <-p.Exited():
	case <-time.After(5 * time.Second):
		t.Fatal("the end left the process running")
	}
	w63Check(t, !AssistantsBusy(), "an exited conversation is still counted")
	w63Check(t, b.StopCause(id) == proto.StopUnknown && b.StopCause(codexID) == proto.StopRestart, "only a busy turn was interrupted")
	c := assistantNode(t)
	c.dir = b.dir
	recordtest.Put(c.state, codexID, recordtest.Row{Launcher: "codex"})
	hub := map[string]recordtest.Row{}
	tasksHub(t, c, hub)
	nodeassistant.ReplayRestarts(c.dir, c.state.ReplayRestart, c.logf)
	w63Check(t, c.StopCause(codexID) == proto.StopRestart && hub[codexID].StopCause == proto.StopRestart, "lost restart after disconnected shutdown")
	c.state.AcceptInput(codexID, hub[codexID].StopCauseAt, false, "")
	nodeassistant.ReplayRestarts(c.dir, c.state.ReplayRestart, c.logf)
	w63Check(t, c.StopCause(codexID) == proto.StopUnknown, "replayed a consumed restart")
}

// A relay waits for a restarting resident node (socket refused) once it is back, even while the stale socket is removed and the new one not yet listening; with no resident node at all it does not wait.
func TestRelayWaitsForARestartingResidentNode(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "attach") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "node-attach.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // exec'ing: the socket stays, nobody answers
	go func() {
		time.Sleep(600 * time.Millisecond)
		_ = os.Remove(path)
		// As Attach does between removing the stale socket and listening, but long enough for a dial to land in it.
		time.Sleep(500 * time.Millisecond)
		ln, err := net.Listen("unix", path)
		if err != nil {
			return
		}
		defer ln.Close()
		if c, err := ln.Accept(); err == nil {
			c.Close()
		}
	}()
	c, err := dialResident(context.Background(), path, 5*time.Second)
	if err != nil {
		t.Fatalf("did not wait for the restarting node: %v", err)
	}
	c.Close()
	start := time.Now()
	if _, err := dialResident(context.Background(), filepath.Join(dir, "none.sock"), 5*time.Second); err == nil || time.Since(start) > time.Second {
		t.Fatalf("no resident node: %v after %s", err, time.Since(start))
	}
}

// w63Check is a one-line boolean assertion, keeping the recovery-lifecycle regressions dense under the root line ratchet.
func w63Check(t *testing.T, ok bool, msg string) {
	t.Helper()
	if !ok {
		t.Fatal(msg)
	}
}

// followed: conversation id's chain ends with p, and is there until then.
func followed(k *residentShare, id string, p *nodeassistant.Process) bool {
	had := k.recoveries.Of(id) != nil
	k.recoveries.DropOf(id, p)
	return had && k.recoveries.Of(id) == nil
}

// A same-id restart detaches the old process but keeps the recovery chain (same pointer, so its cancel/handover and
// fallback-hold state survives) for the successor to rebind; a normal terminal retire still clears the exact chain (#33387 P1).
func TestW63RestartDetachKeepsRecoveryChain(t *testing.T) {
	n, k := assistantNode(t), newResidentShare()
	k.joins(n)
	id := "w63-restart"
	p := testProc(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude"})
	n.processes.Register(id, "", p)
	n.seat().Keep(p)
	r := n.retried(p, "fallback-model")
	w63Check(t, n.detachAssistantForRestart(p, nil, true), "restart detach refused the active process")
	w63Check(t, k.recoveries.Of(id) == r && k.holder(id) != p, "detach lost the chain or kept the authority")
	q := testProc(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude"})
	n.noteAssistantRecoveryProcess(withAssistantRecovery(context.Background(), r, true), q)
	w63Check(t, k.recoveries.Switched(id, r) && followed(k, id, q), "rebind did not move the retained chain to the successor")
	p2 := testProc(agentexec.ProcessStart{ID: "w63-stop", Agent: "claude"})
	n.processes.Register(p2.ID(), "", p2)
	n.seat().Keep(p2)
	n.retried(p2)
	n.seat().Forget(p2, false)
	w63Check(t, k.recoveries.Of(p2.ID()) == nil && k.holder(p2.ID()) == nil, "terminal retire did not clear the chain")
}

func TestShutdownKeepsExplicitStops(t *testing.T) {
	n := assistantNode(t)
	for _, cause := range []proto.StopCause{proto.StopUser, proto.StopExit, proto.StopIdle, proto.StopTaskCompleted} {
		id := cause.String()
		recordtest.Put(n.state, id, recordtest.Row{StopCause: cause})
		n.publishSession(testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(id)}, agentexec.ProcessRun{Busy: true}, modelExecution{}))
		n.stopAllAssistants()
		w63Check(t, n.StopCause(id) == cause, "shutdown replaced "+id)
	}
}

// fakeAssistantProc is a conversation's process-table entry for pid without a
// real process: dead closes exited (exit handled), reaped marks only that Wait
// returned (its group is being swept).
func fakeAssistantProc(id string, pid int, start string, dead, reaped bool) *nodeassistant.Process {
	p := testProc(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Cmd: &exec.Cmd{Process: &os.Process{Pid: pid}}, PIDStart: start})
	if dead {
		alreadyEnded(p)
	}
	if reaped {
		p.WaitedFor()
	}
	return p
}

// A restart receipt is for the process that ran as it was written, whose start it keeps in microseconds. It marks that one
// alone, again after a lost write, and leaves any other record as it is.
func TestRestartReceiptAgainstCurrentRecord(t *testing.T) {
	started := time.Now().Add(-time.Minute).Truncate(time.Microsecond).Add(789)
	previous, at := int64(5), time.Now().UnixNano()
	for _, tc := range []struct {
		name     string
		started  time.Time
		cause    proto.StopCause
		revision int64
		applies  bool
	}{
		{"the same process, read back in microseconds", started.Truncate(time.Microsecond), proto.StopUnknown, previous, true},
		{"stopped by the user", started, proto.StopUser, previous, false},
		{"quit by the user", started, proto.StopExit, previous, false},
		{"new input", started, proto.StopUnknown, previous + 1, false},
		{"another process", started.Add(time.Microsecond), proto.StopUnknown, previous, false},
		{"marked already", started, proto.StopRestart, at, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, s := t.TempDir(), newRecords()
			mustNoErr(t, nodeassistant.QueueRestart(dir, "session", started, previous, at))
			for range 2 { // the second time the first write was lost
				recordtest.Set(s, "session", recordtest.Row{Launcher: "codex", StartedAt: tc.started, StopCause: tc.cause, StopCauseAt: tc.revision})
				nodeassistant.ReplayRestarts(dir, s.ReplayRestart, t.Errorf)
				st, _ := recordtest.Get(s, "session")
				if marked := st.StopCause == proto.StopRestart && st.StopCauseAt == at; tc.applies && !marked ||
					!tc.applies && (st.StopCause != tc.cause || st.StopCauseAt != tc.revision) {
					t.Fatalf("stopped by %q at %d", st.StopCause, st.StopCauseAt)
				}
			}
		})
	}
}
