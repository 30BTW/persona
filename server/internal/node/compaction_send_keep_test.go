package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// #21579: a restart during compaction would orphan its running status.
func TestAssistantSendKeepsCompactingProcessForRestart(t *testing.T) {
	f, cwd := cliTestBash(t), t.TempDir()
	id, err := f.n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: "claude", text: "first hello"}, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)

	// Let the first turn's result settle, then make later user lines not answer immediately so the simulated
	// compaction stays in flight for the assertions.
	if err := os.WriteFile(filepath.Join(f.dir, "hold"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	p := f.proc(id)
	if p == nil {
		t.Fatal("no process for the conversation")
	}

	// Simulate an in-place main-chat compaction on the live process and its session record.
	startedAt := time.Now().UTC().Add(-time.Second)
	p.CompactionAsked("", startedAt)
	f.n.state.StartCompaction(id, "", startedAt)
	f.n.notifySessions()

	// A start-only permission mode change would force a fresh process on the next idle send.
	if _, err := f.n.admitAssistant(context.Background(), assistantMessage{id: id, text: "owner message while compacting", mode: proto.ModeBypass}, cliExec()); err != nil {
		t.Fatalf("send during compaction: %v", err)
	}

	if f.proc(id) != p || !p.Alive() {
		t.Fatal("compacting process was stopped or replaced")
	}

	// The owner message was delivered to the retained process's stdin.
	cliWait(t, "owner message written to the compacting process", func() bool {
		return strings.Contains(f.file("stdin.jsonl"), "owner message while compacting")
	})

	// Exactly one spawn argv record: the stale-instructions restart path did not start a replacement process.
	if argv := f.file("cli-argv"); strings.Count(argv, "--session-id") != 1 {
		t.Fatalf("expected exactly one claude spawn, argv records:\n%s", argv)
	}

	// The compaction record is still running and the retained process still owns it; the sweep must not orphan it.
	if c := f.session(t, id).Compaction; c == nil || c.State != proto.CompactionRunning {
		t.Fatalf("compaction record after send = %+v, want running", c)
	}
	f.n.sweepCompactions()
	if c := f.session(t, id).Compaction; c == nil || c.State != proto.CompactionRunning {
		t.Fatalf("sweep ended the compaction the live process still owns: %+v", c)
	}
}

// A changed catalog replaces an open conversation's process only after a compaction, and then only an idle one (#42159).
func TestMCPSchemaStaleResumesOnlyWhenIdle(t *testing.T) {
	f, cwd := cliTestBash(t), t.TempDir()
	send := func(id string) string {
		t.Helper()
		id, err := f.n.admitAssistant(t.Context(), assistantMessage{id: id, cwd: cwd, launcher: "claude", text: "hello"}, cliExec())
		if err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		return id
	}
	f.fh.setCatalog("first", nil)
	id := send("")
	p := f.proc(id)
	writeFakeClaudeTranscript(t, f.n, id)
	checkKept := func() {
		t.Helper()
		send(id)
		if f.proc(id) != p || !p.Alive() || p.StartupCatalog() != "first" {
			t.Fatal("active process replaced or marked current")
		}
	}
	checkKept()
	compacts := func(on bool) {
		if on {
			p.CompactionAsked("", time.Now())
		} else {
			p.CompactionNotSent()
		}
	}
	f.fh.setCatalog("second", nil)
	checkKept()
	f.n.contextCompacted(id)
	compacts(true)
	checkKept()
	compacts(false)
	// Work begins during the RPC, after the initial idle check.
	f.fh.setCatalog("second", func() { compacts(true) })
	checkKept()
	compacts(false)
	// A live hook is only visible to stopSettled's final check.
	leave := make(chan func(), 1)
	f.fh.setCatalog("second", func() { leave <- f.n.hookFlights.enter(id) })
	checkKept()
	select {
	case release := <-leave:
		release()
	default:
		t.Fatal("no probe during hook race")
	}
	send(id)
	resumed := f.proc(id)
	if resumed == p || resumed.StartupCatalog() != "second" {
		t.Fatal("idle process did not refresh")
	}
	send(id)
	if f.proc(id) != resumed || strings.Count(f.file("cli-argv"), "--resume "+id) != 1 {
		t.Fatal("expected exactly one resume")
	}
}

func TestWarmSpareRejectsStaleCatalog(t *testing.T) {
	f, cwd := cliTestBash(t), t.TempDir()
	f.fh.setCatalog("before", nil)
	if err := f.n.assistantWarm(cwd, "claude", cliExec()); err != nil {
		t.Fatal(err)
	}
	f.n.mu.Lock()
	spare := f.n.processes.Spare()
	f.n.mu.Unlock()
	if spare == nil || spare.StartupCatalog() != "before" {
		t.Fatal("missing warm snapshot")
	}
	f.fh.setCatalog("after", nil)
	id, err := f.n.admitAssistant(t.Context(), assistantMessage{cwd: cwd, launcher: "claude", text: "hello"}, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if id == spare.ID() || f.proc(id).StartupCatalog() != "after" || spare.StartupCatalog() != "before" {
		t.Fatal("stale spare was adopted or relabeled")
	}
}
