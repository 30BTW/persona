//go:build !windows && (!node_shard || node_session)

package node

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
	"github.com/nwverse/persona/server/internal/sessionhost/handover/handovertest"
)

const codexHandoverTestThread = "01a10000-0000-7000-8000-000000000340"

var (
	codexHandoverWires   = handovertest.CodexHandoverWires
	codexHandoverAnswers = handovertest.CodexHandoverAnswers
)

func TestFakeCodexHandoverAppServer(t *testing.T) {
	handovertest.FakeCodexHandoverAppServer(exitNodeTest)
}

// A runner-hosted Codex conversation, end to end with real processes: node A starts it through the real
// spawnAssistantAppServer in a runner, opens a turn, and the app-server asks an approval A leaves unanswered. A hands
// the runner over (the runner's applied cursor, then the adapter state); node B, a node of its own on the same data
// directory, attaches to the runner by its listed entry and restores the conversation. B asks the same approval again
// under the same interaction id, its answer reaches the app-server exactly once, the turn the app-server completes then
// ends on B, and B's own requests are numbered above every id A used.
func TestCodexRunnerConsecutiveHandover(t *testing.T) {
	resetRunnerHandover(t)
	codexRunnerAcrossNodes(t, 2)
}

// The second switch has only the periodic record to go by.
func TestCodexKeptRunnerKeepsItsRecord(t *testing.T) {
	resetRunnerHandover(t)
	codexRunnerAcrossNodes(t, -1)
}

func TestCodexRunnerHandoverAcrossNodes(t *testing.T) {
	codexRunnerAcrossNodes(t, 0)
}

func codexRunnerAcrossNodes(t *testing.T, extra int) {
	fakeCodexHome(t, codexHandoverTestThread)
	wire := handovertest.InstallCodex(t, codexHandoverTestThread, shellQuote, false)
	dir := shortTempDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	logs := &syncBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("node log:\n%s\napp-server read:\n%s", logs.String(), readFileOrEmpty(filepath.Join(wire, "in.jsonl")))
		}
	})

	a := codexTestNode(t)
	a.dir = dir
	a.logger = log.New(logs, "A ", 0)
	fhA := withFakeHub(t, a)
	fhA.setCatalog("launch", nil)
	held := make(chan struct{})
	t.Cleanup(func() { close(held) })
	fhA.mu.Lock()
	fhA.answer = func(proto.Interaction) proto.Resolution { <-held; return proto.Resolution{} } // A never answers
	fhA.mu.Unlock()
	t.Cleanup(func() { a.gates().Close() })

	execution := modelExecution{StartupContext: ctx, Strict: true}
	execution.Source.Role, execution.Source.Routine = "routine", "job"
	p, err := a.spawnAssistantAppServer("codex", "", t.TempDir(), "codex", false, false, "readonly", execution)
	if err != nil {
		t.Fatal(err)
	}
	if func() any { _, _, ex := p.Stands(); return ex.StartupContext }() != nil {
		t.Fatal("resident app-server process model retained StartupContext")
	}
	if p.RunnerProc() == nil || p.RunnerProc().Runtime() != runnerRuntimeCodex {
		t.Fatalf("not runner-hosted: %+v", p.RunnerProc())
	}
	c := p.Codex()
	key := c.StartedWith().Key
	t.Cleanup(func() { _, _ = noderunner.Reclaim(context.Background(), dir, key) }) // whatever is left of the runner
	if p.ID() != codexHandoverTestThread || p.RunnerProc().Conv() != key {
		t.Fatalf("session %q in runner %q, want %q in %q", p.ID(), p.RunnerProc().Conv(), codexHandoverTestThread, key)
	}
	if err := c.Call(ctx, "turn/start", map[string]any{"threadId": codexHandoverTestThread, "input": []any{}}, nil); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 20*time.Second, "A asked the approval", func() bool {
		l := codexLedgerOf(c)
		return len(fhA.interactions()) == 1 && l != nil && len(l.pending()) == 1
	})
	askedA := fhA.interactions()[0]
	_, turnA, _ := c.Turns()
	if turnA != "turn-1" {
		t.Fatalf("A's turn = %q, want turn-1", turnA)
	}

	// A's hot exit: the runner's reader stops at its applied cursor, then the adapter hands the protocol state over.
	cursor, ok := p.RunnerProc().HandOff(runnerHandoverWithin)
	if !ok {
		t.Fatal("the runner was not handed over")
	}
	blob, err := codexRunner{agent: runnerRuntimeCodex}.handOff(dir, p, cursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.processes.Forget(p.ID(), "", a.processes.Session(p.ID()))
	a.processes.Forget(key, "", a.processes.Session(key))
	a.mu.Unlock()
	p.Gone() // nothing of A speaks for it any more, as runnerExitHost.List leaves it
	var h codexHandover
	if err := json.Unmarshal(blob, &h); err != nil {
		t.Fatal(err)
	}
	if h.ThreadID != codexHandoverTestThread || h.TurnID != "turn-1" || !h.Proc.Busy || len(h.Asks) != 1 || string(h.Asks[0].ID) != `"ask-1"` {
		t.Fatalf("adapter state = %+v", h)
	}
	handovertest.CheckCodexBefore(t, wire, h.NextID)
	// B: the next node process, with only the data directory in common.
	b := codexTestNode(t)
	b.dir = dir
	b.logger = log.New(logs, "B ", 0)
	fhB := withFakeHub(t, b)
	t.Cleanup(func() { b.gates().Close() })
	listed, err := runnerSessionHost{dataDir: dir}.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry := handovertest.Listed(t, listed, key, runnerRuntimeCodex)
	entry.AdapterBlob, entry.OutSeq, entry.InSeq = blob, cursor, nodeassistant.InputsWritten(entry.Conv)
	if extra > 0 {
		entry = replayResident.Codex(t, dir, entry, extra)
	} else if extra < 0 {
		entry = replayResident.CodexRecord(t, dir, p.ID(), entry)
	}
	if got := runnerEntrySession(entry); got != codexHandoverTestThread {
		t.Fatalf("runnerEntrySession = %q, want the session %q", got, codexHandoverTestThread)
	}
	stream, err := runnerSessionHost{dataDir: dir}.Attach(ctx, entry.Ref(), entry.Cursor())
	if err != nil {
		t.Fatal(err)
	}
	rs, _ := stream.(*runnerHostStream)
	q, err := codexRunner{agent: runnerRuntimeCodex}.restore(ctx, b, entry, rs)
	if err != nil {
		_ = stream.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		q.Stop()
		select {
		case <-q.Exited():
		case <-time.After(15 * time.Second):
		}
	})
	if extra > 0 && !registeredAssistant(q) {
		t.Fatal("restored reader exposed before registration")
	}
	if got := recordOf(q, 0, nil).ParentTextAt; got.IsZero() || !got.Equal(h.Proc.ParentTextAt) {
		t.Fatalf("adopted parent text time %v, handed over %v", got, h.Proc.ParentTextAt)
	}
	if q.StartedWith().CodexRoutine != "job" || !q.NeedsRestartFor("workspace") || q.NeedsRestartFor("readonly") {
		t.Fatal("lost read-only routine scope during Codex handover")
	}
	if q.StartupCatalog() != "launch" || q.ID() != codexHandoverTestThread || q.Codex().StartedWith().Key != key || q.RunnerProc().Conv() != key {
		t.Fatalf("restored session %q key %q runner %q", q.ID(), q.Codex().StartedWith().Key, q.RunnerProc().Conv())
	}

	// The approval A left goes to the phone again under the same interaction, and B's answer reaches the app-server once.
	waitWithin(t, 20*time.Second, "B answered the approval", func() bool { return codexHandoverAnswers(wire, `"ask-1"`) >= 1 })
	asked := fhB.interactions()
	if len(asked) != 1 || asked[0].ID != askedA.ID || asked[0].SessionID != codexHandoverTestThread {
		t.Fatalf("B asked %+v, want the interaction %q A asked", asked, askedA.ID)
	}
	waitWithin(t, 20*time.Second, "the turn completed on B", func() bool {
		_, turn, ended := q.Codex().Turns()
		return ended == "turn-1" && turn == ""
	})
	if l := codexLedgerOf(q.Codex()); l == nil || len(l.pending()) != 0 {
		t.Fatal("the answered approval is still pending on B")
	}
	handovertest.CheckCodexAnswers(t, wire, h.NextID, func() error { return q.Codex().Call(ctx, "persona/test/ping", map[string]any{}, nil) })
}

// A visitor conversation keeps its limits across a real runner handover: the
// serialized adapter state is written to the generation store, read back from
// disk by the taking-over node, and every command, file-change and permission
// request is declined without ever reaching a phone card.
func TestCodexVisitorLimitsSurviveHandover(t *testing.T) {
	fakeCodexHome(t, codexHandoverTestThread)
	wire := handovertest.InstallCodex(t, codexHandoverTestThread, shellQuote, true)
	dir := shortTempDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	logs := &syncBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("node log:\n%s\napp-server read:\n%s", logs.String(), readFileOrEmpty(filepath.Join(wire, "in.jsonl")))
		}
	})

	a := codexTestNode(t)
	a.dir = dir
	a.logger = log.New(logs, "A ", 0)
	fhA := withFakeHub(t, a)
	fhA.setCatalog("launch", nil)
	t.Cleanup(func() { a.gates().Close() })

	execution := modelExecution{StartupContext: sessionassistant.WithNewID(ctx, codexHandoverTestThread), Strict: true, Visitor: true}
	execution.Source.Role, execution.Source.Routine = "routine", "job"
	p, err := a.spawnAssistantAppServer("codex", "", t.TempDir(), "codex", false, false, "", execution)
	if err != nil {
		t.Fatal(err)
	}
	if !p.StartedWith().Visitor {
		t.Fatal("visitor session was not marked on spawn")
	}
	if p.RunnerProc() == nil || p.RunnerProc().Runtime() != runnerRuntimeCodex {
		t.Fatalf("not runner-hosted: %+v", p.RunnerProc())
	}
	c := p.Codex()
	key := c.StartedWith().Key
	t.Cleanup(func() { _, _ = noderunner.Reclaim(context.Background(), dir, key) })
	if err := c.Call(ctx, "turn/start", map[string]any{"threadId": codexHandoverTestThread, "input": []any{}}, nil); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 20*time.Second, "visitor thread started", func() bool {
		thread, _, _ := c.Turns()
		return thread == codexHandoverTestThread
	})

	// Real handover persistence: the adapter blob goes into a generation
	// snapshot under the data directory and is read back from disk.
	cursor, ok := p.RunnerProc().HandOff(runnerHandoverWithin)
	if !ok {
		t.Fatal("the runner was not handed over")
	}
	blob, err := codexRunner{agent: runnerRuntimeCodex}.handOff(dir, p, cursor, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := handover.NewStore(runnerHandoverStoreDir(dir))
	snap, err := store.Write(sessionhost.Snapshot{
		Generation: 1, FromInstance: "v1", CreatedAt: time.Now(),
		Entries: []sessionhost.Hosted{{
			Conv: sessionhost.ConvID(key), Runtime: runnerRuntimeCodex, HostImpl: sessionhost.ImplNodeRunner,
			OutSeq: cursor, InSeq: nodeassistant.InputsWritten(sessionhost.ConvID(key)), Phase: sessionhost.PhaseRunning,
			AdapterBlob: blob,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Commit(snap.Generation); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Current()
	if err != nil {
		t.Fatal(err)
	}
	entry := loaded.Entries[0]

	a.mu.Lock()
	a.processes.Forget(p.ID(), "", a.processes.Session(p.ID()))
	a.processes.Forget(key, "", a.processes.Session(key))
	a.mu.Unlock()
	p.Gone()

	b := codexTestNode(t)
	b.dir = dir
	b.logger = log.New(logs, "B ", 0)
	fhB := withFakeHub(t, b)
	fhB.setCatalog("launch", nil)
	t.Cleanup(func() { b.gates().Close() })

	listed, err := runnerSessionHost{dataDir: dir}.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var listedEntry *sessionhost.Hosted
	for i := range listed {
		if string(listed[i].Conv) == key {
			listedEntry = &listed[i]
		}
	}
	if listedEntry == nil {
		t.Fatalf("runner of %s not listed: %+v", key, listed)
	}
	// The generation snapshot's adapter blob is what production adoption restores.
	entry.HostPID, entry.HostStart = listedEntry.HostPID, listedEntry.HostStart
	entry.ChildPID, entry.ChildStart = listedEntry.ChildPID, listedEntry.ChildStart
	entry.OutSeq, entry.InSeq = listedEntry.OutSeq, listedEntry.InSeq
	stream, err := runnerSessionHost{dataDir: dir}.Attach(ctx, entry.Ref(), entry.Cursor())
	if err != nil {
		t.Fatal(err)
	}
	if !b.restoreRunner(ctx, runnerSessionHost{dataDir: dir}, entry, stream) {
		t.Fatal("restoreRunner failed")
	}
	q, err := b.assistantQueueProc(codexHandoverTestThread)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		q.Stop()
		select {
		case <-q.Exited():
		case <-time.After(15 * time.Second):
		}
	})
	// Trigger the three request kinds on B. Every one must be declined before
	// the node creates a phone interaction.
	if err := q.Codex().Call(ctx, "persona/test/visitor-asks", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 20*time.Second, "visitor chain finished", func() bool {
		_, _, ended := q.Codex().Turns()
		return ended == "turn-1"
	})
	if asked := fhB.interactions(); len(asked) != 0 {
		t.Fatalf("visitor requests reached the phone: %+v", asked)
	}
	handovertest.CheckVisitorAnswers(t, wire)
}

func readFileOrEmpty(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}
