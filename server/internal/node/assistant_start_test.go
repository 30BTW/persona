//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// A launcher that exits before reading the message (its node socket gone: "no persona node") lost it: the send says
// so with what it printed, instead of answering ok and leaving the message at "Delivering" for good.
func TestAssistantSendFailsWhenTheLauncherDoesNotStart(t *testing.T) {
	fakeClaudeHome(t, "printf '\\033[31mERROR\\033[0m: gitstatus failed\\n\\n' >&2\necho 'personad launch opus: no persona node: dial unix node.sock: connect: connection refused' >&2\nexit 1\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	_, err := n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"})
	if err == nil {
		t.Fatal("a launcher that did not start answered ok")
	}
	if msg := err.Error(); !strings.Contains(msg, "没有启动起来") || !strings.Contains(msg, "no persona node") || strings.Contains(msg, "\x1b") {
		t.Fatalf("error: %q", msg)
	}
	n.mu.Lock()
	left := n.processes.Count()
	n.mu.Unlock()
	w63Check(t, left == 0, "the dead process is still kept")
}

// One that starts answers as before, as soon as its first line comes out.
func TestAssistantSendReturnsOnceTheProcessStarted(t *testing.T) {
	fakeClaudeHome(t, `case " $* " in *" auth status "*) echo '{"loggedIn":true}'; exit 0 ;; esac
read line
echo '{"type":"system","subtype":"init"}'
sleep 30
`)
	n := codexTestNode(t)
	withFakeHub(t, n)
	start := time.Now()
	id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"})
	mustErr(t, err)
	if time.Since(start) >= nodeassistant.StartWait {
		t.Fatalf("waited the whole start wait (%v) for a process that started", time.Since(start))
	}
	n.stopAssistant(id)
}

// A conversation freezes its opening instructions at creation: updating prepared instructions or CLAUDE.md
// never restarts the open process until context compaction completes, after which it adopts the current version.
func TestAssistantSendKeepsFrozenInstructionsUntilCompaction(t *testing.T) {
	fakeClaudeHome(t, "echo '{\"type\":\"system\",\"subtype\":\"init\"}'\nwhile read line; do echo '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"ok\"}'; done\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	cwd := t.TempDir()
	mustErr(t, nodeassistant.WriteAssistantInstructionFiles(cwd, "stacked_bar", "stacked_bar"))
	ctx := context.Background()
	id, err := n.admitAssistant(ctx, assistantMessage{cwd: cwd, launcher: "claude", text: "hello"})
	mustErr(t, err)
	defer func() { n.stopAssistant(id) }()
	f := &cliFixture{n: n}
	first := f.proc(id)
	waitFor(t, "the turn to end", func() bool { return f.turnOver(id) })
	mustErr(t, nodeassistant.WriteAssistantInstructionFiles(cwd, "ring", "ring"))
	_, err = n.admitAssistant(ctx, assistantMessage{id: id, text: "before compaction"})
	mustErr(t, err)
	w63Check(t, f.proc(id) == first && nowOf(first).Model.FixedInstructions == "stacked_bar", "restarted or altered frozen instructions before compaction")
	waitFor(t, "the turn to end", func() bool { return f.turnOver(id) })
	n.contextCompacted(id)
	_, err = n.admitAssistant(ctx, assistantMessage{id: id, text: "after compaction"})
	mustErr(t, err)
	p := f.proc(id)
	w63Check(t, p != first && p != nil && nowOf(p).Model.FixedInstructions == "ring", "did not adopt updated instructions after compaction")
}

// closingProxy is a cache proxy that says when its process's cleanup closes it.
type closingProxy struct {
	nodeassistant.WarmProxy
	closed func()
}

func (p closingProxy) CloseListener() { p.closed() }
func (closingProxy) Tripped() bool    { return false }

// A process that exited while another took its conversation leaves the tables and the new answer alone; the last one clears its own.
func TestReplacedProcessLeavesItsSuccessorAlone(t *testing.T) {
	n, p, q := assistantNode(t), startedLike(fakeAssistantProc("conv", 1, "", false, false), func(v *procNow) { v.Cmd, v.Partial = &exec.Cmd{}, "old answer" }), startedLike(fakeAssistantProc("conv", 2, "", false, false), func(v *procNow) { v.Stdin, v.Partial = &stdinBuf{}, "new answer" })
	k := residentOf(n)
	p.WatchedOn(nil, closingProxy{closed: func() { // p's cleanup is still running
		n.publishSession(q)
		n.flushPartial(q)
	}}, false)
	q.WatchedOn(nil, nil, false)
	p.WaitedFor()
	n.AssistantExited(p, nil)
	n.flushPartial(p)
	n.publishSession(p)
	shown := n.execution().Output().Delta("conv")
	w63Check(t, shown == "new answer" && n.processes.Session("conv") == q && k.holder("conv") == q, "the exited process took over: "+shown)
	p.Stop() // nothing of it runs
	p.CompactionAsked("", time.Now())
	n.exitErrors = map[string]assistantExitError{"conv": {text: "a later failure"}}
	mustErr(t, n.compactAssistantProc(context.Background(), q, time.Now()))
	n.readAssistant(p, strings.NewReader(`{"type":"result","subtype":"success"}`))
	st, _ := recordtest.Get(n.state, "conv")
	w63Check(t, st.Compaction.Running() && n.exitErrors["conv"].text != "", "the replaced process's late result ended its successor's compaction or cleared its error")
	q.WaitedFor()
	n.AssistantExited(q, nil)
	w63Check(t, n.execution().Output().Delta("conv") == "" && k.holder("conv") == nil, "the last process left something behind")
}

// A send that failed stops the process it was bound to, never the one another start put in its place meanwhile.
func TestAFailedSendLeavesTheReplacementAlone(t *testing.T) {
	n := assistantNode(t)
	start := agentexec.ProcessStart{ID: "conv", Agent: "claude", Stdin: &stdinBuf{}, Cmd: &exec.Cmd{}}
	p, q := testProc(start), testProc(start)
	n.publishSession(p)
	n.publishSession(q)
	n.stopAssistantOf(p)
	if n.processes.Session("conv") != q || q.Stopped() || p.Stopped() {
		t.Fatalf("the failed send reached the replacement: kept %v, stopped %v", n.processes.Session("conv") == q, q.Stopped())
	}
	if n.stopAssistantOf(q); n.processes.Has("conv") || !q.Stopped() {
		t.Fatal("a failed send left its own process running")
	}
}
