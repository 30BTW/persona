package node

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// #21579: an owner send that restarts the Claude process mid-compaction stops the compacting process, but the
// session record stays compaction=running because the replacement process carries no compaction flags. sweepCompactions
// must end that orphaned record (defense in depth; the send path itself keeps a compaction alive, see
// TestAssistantSendKeepsCompactingProcessForRestart). A live process that still owns the compaction is left alone,
// and a newer compaction with a different StartedAt is never ended by the older sweep observation.
func TestSweepCompactionsEndsOrphanedRecordFromReplacedProcess(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	oldStart := time.Now().Add(-2 * time.Minute).UTC()

	// The record says a compaction is running; the registered process is the replacement: alive, but with none of
	// the compaction flags (the restarted process never ran /compact).
	recordtest.Put(n.state, id, recordtest.Row{Compaction: &proto.Compaction{State: proto.CompactionRunning, StartedAt: oldStart}})
	replacement := testProc(agentexec.ProcessStart{ID: id, Agent: "claude"})
	n.processes.Register(id, "", replacement)

	n.sweepCompactions()

	st, _ := recordtest.Get(n.state, id)
	if st.Compaction == nil || st.Compaction.State != proto.CompactionFailed {
		t.Fatalf("orphaned running record = %+v, want CompactionFailed", st.Compaction)
	}
	if st.Compaction.FinishedAt == nil || st.Compaction.Error == "" {
		t.Fatalf("orphaned compaction ended without a reason: %+v", st.Compaction)
	}

	// A live process that still owns the compaction keeps the record running.
	const id2 = "22222222-3333-4444-5555-666666666666"
	liveStart := time.Now().Add(-5 * time.Second).UTC()
	recordtest.Put(n.state, id2, recordtest.Row{Compaction: &proto.Compaction{State: proto.CompactionRunning, StartedAt: liveStart}})
	owning := testProc(agentexec.ProcessStart{ID: id2, Agent: "claude"}, func(p *nodeassistant.Process) { p.CompactionAsked("", liveStart) })
	n.processes.Register(id2, "", owning)
	n.sweepCompactions()
	st2, _ := recordtest.Get(n.state, id2)
	if st2.Compaction == nil || st2.Compaction.State != proto.CompactionRunning {
		t.Fatalf("owned compaction = %+v, want still running", st2.Compaction)
	}

	// A sweep observation of an old generation must not end a newer compaction that replaced the record.
	const id3 = "33333333-4444-5555-6666-777777777777"
	newStart := time.Now().UTC()
	recordtest.Put(n.state, id3, recordtest.Row{Compaction: &proto.Compaction{State: proto.CompactionRunning, StartedAt: newStart}})
	// The current process owns the NEW compaction even though a stale sweep snapshot remembered the old one.
	newOwner := testProc(agentexec.ProcessStart{ID: id3, Agent: "claude"}, func(p *nodeassistant.Process) { p.CompactionAsked("", newStart) })
	n.processes.Register(id3, "", newOwner)
	n.sweepCompactions()
	st3, _ := recordtest.Get(n.state, id3)
	if st3.Compaction == nil || !st3.Compaction.StartedAt.Equal(newStart) || st3.Compaction.State != proto.CompactionRunning {
		t.Fatalf("newer compaction disturbed: %+v", st3.Compaction)
	}

	// Completion race (#21590 ARK P2): the owning process's result reader clears the compaction flags under p.mu
	// and only afterwards calls compactionEnded to move the record out of Running. A sweep landing in that gap
	// must NOT fail the compaction: the live process is the same generation that owns the record's StartedAt.
	const id4 = "44444444-5555-6666-7777-888888888888"
	finishStart := time.Now().Add(-30 * time.Second).UTC()
	recordtest.Put(n.state, id4, recordtest.Row{Compaction: &proto.Compaction{State: proto.CompactionRunning, StartedAt: finishStart}})
	finishing := testProc(agentexec.ProcessStart{ID: id4, Agent: "claude"}, func(p *nodeassistant.Process) {
		p.CompactionAsked("", finishStart)
		p.ResultRead(agentexec.TurnResult{}, nil, nil) // the result reader cleared the flags already
	})
	n.processes.Register(id4, "", finishing)
	n.sweepCompactions()
	st4, _ := recordtest.Get(n.state, id4)
	if st4.Compaction == nil || st4.Compaction.State != proto.CompactionRunning {
		t.Fatalf("completion-window compaction was falsely failed: %+v", st4.Compaction)
	}
}

// TestCompactionTerminalCommit keeps the store-level identity and lock guarantees in the root:
// a revoked guest writes nothing and two concurrent endings produce exactly one terminal write and
// notification. The nil/missing and non-running pure rules are covered in sessionexec/record.
func TestCompactionTerminalCommit(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	running := func() *proto.Compaction {
		return &proto.Compaction{State: proto.CompactionRunning, StartedAt: started}
	}

	t.Run("revoked guest writes nothing", func(t *testing.T) {
		n, w, _ := dedupeNode(t)
		recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Cwd: t.TempDir()})
		n.state.RevokeGuest(id, "meeting", "")
		writes := countingPersist(n)
		before := len(w.changed())
		n.compactionEnded(id, "failure")
		if writes.Load() != 0 {
			t.Fatalf("persist calls = %d, want 0", writes.Load())
		}
		if got := len(w.changed()) - before; got != 0 {
			t.Fatalf("notifications = %d, want 0", got)
		}
	})

	t.Run("two concurrent endings", func(t *testing.T) {
		n, w, _ := dedupeNode(t)
		recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", Compaction: running()})
		writes := countingPersist(n)

		before := len(w.changed())
		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, failure := range []string{"", "concurrent failure"} {
			wg.Add(1)
			go func(failure string) {
				defer wg.Done()
				<-start
				n.compactionEnded(id, failure)
			}(failure)
		}
		close(start)
		wg.Wait()

		if got := writes.Load(); got != 1 {
			t.Fatalf("concurrent terminal writes = %d, want exactly 1", got)
		}
		if got := len(w.changed()) - before; got != 1 {
			t.Fatalf("concurrent notifications = %d, want exactly 1", got)
		}
		st, ok := recordtest.Get(n.state, id)
		if !ok || st.Compaction == nil {
			t.Fatalf("missing compaction: %+v", st)
		}
		c := st.Compaction
		if c.State != proto.CompactionDone && c.State != proto.CompactionFailed {
			t.Fatalf("record not terminal: %+v", c)
		}
		if !c.StartedAt.Equal(started) || c.FinishedAt == nil || !c.FinishedAt.After(started) {
			t.Fatalf("start/finish not preserved: %+v", c)
		}
		if c.State == proto.CompactionFailed && c.Error != "concurrent failure" {
			t.Fatalf("unexpected error: %+v", c)
		}
	})
}

// countingPersist replaces the persist callback with an atomic call counter.
func countingPersist(n *Node) *atomic.Int32 {
	var writes atomic.Int32
	recordtest.OnSave(n.state, func(string, recordtest.Row) { writes.Add(1) })
	return &writes
}
