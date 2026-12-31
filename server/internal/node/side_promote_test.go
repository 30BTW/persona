package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/osproc"
)

func TestSidePromotionPreservesConversation(t *testing.T) {
	n, dir, parent := forkFixture(t)
	id, err := n.fork(t.Context(), parent, "")
	if err != nil {
		t.Fatal(err)
	}
	n.markSide(id, parent)
	path := filepath.Join(dir, id+".jsonl")
	before, _ := os.ReadFile(path)
	if _, err := request(t, n, "session.side_promote", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	st, _ := recordtest.Get(n.state, id)
	if st.SideOf != "" || !st.SidePromoted {
		t.Fatalf("not promoted: %+v", st)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("promotion changed the transcript")
	}
	if _, err := n.promoteSide(t.Context(), id, false); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	if _, err := n.promoteSide(t.Context(), parent, false); rpcCode(err) != "side_unsupported" {
		t.Fatalf("ordinary session accepted: %v", err)
	}
	if links := n.state.SideLinks(); links[id] != "" {
		t.Fatalf("still linked: %v", links)
	}
}

func TestAsidePromotionRefusesRunningRuntimeTurn(t *testing.T) {
	n, _ := runtimeNode(t)
	rt := dialRuntime(t, n, map[string]any{"runtime": "agy", "agent": "agy", "launcher": "agy", "caps": map[string]any{"assistant": true}})
	id := "agy-" + agyTestID
	_ = rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": id, "assistant": true, "source_kind": "runtime", "agent": "agy", "launcher": "agy", "status": "idle", "cwd": "/work"}}})
	waitFor(t, "the side listed", func() bool {
		_, ok := n.sideParent(context.Background(), id)
		return ok
	})
	recordtest.Put(n.state, id, recordtest.Row{Cwd: "/work", Launcher: "agy", Origin: originAside, OriginKnown: true, RuntimeAssistant: true, SideOf: "main"})
	// The companion still holds the turn on its connection while its last list said idle.
	n.runtimes.mu.Lock()
	n.runtimes.agyWork = map[string]*agy.WorkTurn{agyTestID: {InFlight: 1}}
	n.runtimes.mu.Unlock()
	if _, err := n.promoteSide(context.Background(), id, true); rpcCode(err) != "conversation_busy" {
		t.Fatalf("a running Antigravity turn was promoted: %v", err)
	}
	n.runtimes.mu.Lock()
	n.runtimes.agyWork = nil
	n.runtimes.mu.Unlock()
	if _, err := n.promoteSide(context.Background(), id, true); err != nil {
		t.Fatalf("an idle side was refused: %v", err)
	}
}

func TestAsidePromotionRefusesBusyAndWrongKind(t *testing.T) {
	n, _, parent := forkFixture(t)
	id, err := n.fork(t.Context(), parent, "")
	if err != nil {
		t.Fatal(err)
	}
	n.markSide(id, parent)
	recordtest.Edit(n.state, id, func(st *recordtest.Row) bool {
		st.Origin, st.OriginKnown, st.RuntimeAssistant = originAside, true, true
		return true
	})
	if _, err := n.promoteSide(t.Context(), id, false); rpcCode(err) != "side_unsupported" {
		t.Fatalf("Agent route accepted an Assistant side: %v", err)
	}
	n.processes.Register(id, "", testProcAt(agentexec.ProcessStart{ID: agentexec.SessionID(id)}, agentexec.ProcessRun{Busy: true}, modelExecution{}))
	if _, err := n.promoteSide(t.Context(), id, true); rpcCode(err) != "conversation_busy" {
		t.Fatalf("busy promotion: %v", err)
	}
	n.processes.Forget(id, "", n.processes.Session(id))
	st, _ := recordtest.Get(n.state, id)
	if st.Origin != originAside || st.SideOf != parent {
		t.Fatalf("refusal changed origin/link: %+v", st)
	}
	if _, err := n.promoteSide(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	st, _ = recordtest.Get(n.state, id)
	if st.Origin != "user" || st.SideOf != "" || st.IsMain {
		t.Fatalf("ordinary chat state: %+v", st)
	}
}

// TestPromoteSideCommitOrder: an assistant side is stopped before its promotion row is written, the write and list
// notification happen once, and a repeated promotion writes nothing.
func TestPromoteSideCommitOrder(t *testing.T) {
	n, _, parent := forkFixture(t)

	id, err := n.fork(t.Context(), parent, "")
	mustNoErr(t, err)
	n.markSide(id, parent)
	recordtest.Edit(n.state, id, func(st *recordtest.Row) bool {
		st.Origin, st.OriginKnown, st.RuntimeAssistant = originAside, true, true
		return true
	})
	cmd := exec.Command("sleep", "60") // it exits on the signal, and its exit is handled once the promotion waits for that
	cmd.SysProcAttr = osproc.GroupAttr()
	mustNoErr(t, cmd.Start())
	p := testProc(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Cmd: cmd})
	exitWatched(p)
	n.processes.Register(id, "", p)

	writes, exitedBeforeWrite := 0, false
	var exited atomic.Bool
	var notifications atomic.Int64
	recordtest.OnSave(n.state, func(string, recordtest.Row) {
		writes++
		exitedBeforeWrite = exited.Load()
	})
	n.peer = cursorACPTestPeerPair(t, func(context.Context, string, json.RawMessage) (any, error) { return nil, nil },
		func(method string, _ json.RawMessage) {
			if method == "sessions.changed" || method == "sessions.patch" || method == "sessions.list" {
				notifications.Add(1)
			}
		})

	promoted := make(chan error, 1)
	go func() { _, err := n.promoteSide(t.Context(), id, true); promoted <- err }()
	_ = cmd.Wait()
	waitFor(t, "the promotion to wait for the exit, or to be over", func() bool {
		return len(promoted) == 1 || goroutineAt("select", "assistant.awaitExits(")
	})
	exited.Store(true)
	exits(p)
	mustNoErr(t, <-promoted)
	if writes != 1 {
		t.Fatalf("promotion writes = %d, want 1", writes)
	}
	if !exitedBeforeWrite {
		t.Fatal("promotion row was written before the assistant process exited")
	}
	waitFor(t, "one list notification", func() bool { return notifications.Load() == 1 })
	st, _ := recordtest.Get(n.state, id)
	if st.SideOf != "" || !st.SidePromoted || st.Origin != "user" {
		t.Fatalf("promoted row wrong: %+v", st)
	}

	writes = 0
	_, err = n.promoteSide(t.Context(), id, true)
	mustNoErr(t, err)
	if writes != 0 {
		t.Fatalf("retry wrote %d times", writes)
	}
}
