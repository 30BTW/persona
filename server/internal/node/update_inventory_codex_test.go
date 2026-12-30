package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestUpdateCodexInventoryRetainsEphemeralThreads(t *testing.T) {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "fixture", remoteRaw)
	f.mu.Lock()
	f.threads, f.ephemeral = []string{remoteRaw, remoteOther}, remoteOther
	f.mu.Unlock()
	out, err := c.observeUpdateThreads(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Threads) != 2 || len(out.Revision) != 64 || out.Generation != c.generation {
		t.Fatalf("incomplete source observation: %+v", out)
	}
	for _, row := range out.Threads {
		if row.Ephemeral && row.Status != proto.StatusWorking {
			t.Fatalf("ephemeral activity was hidden as idle: %+v", row)
		}
	}
	if f.count("thread/resume") != 0 {
		t.Fatal("read-only inventory resumed a thread")
	}
}

func TestUpdateCodexInventoryRefusesUnreadThreadInsteadOfCachedIdle(t *testing.T) {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "fixture", remoteRaw)
	f.mu.Lock()
	f.reject = "thread/read"
	f.mu.Unlock()
	if _, err := c.observeUpdateThreads(context.Background()); err == nil {
		t.Fatal("failed thread read was replaced by cached idle")
	}
	if err := c.refresh(); err != nil {
		t.Fatalf("ordinary display lost its existing cache behavior: %v", err)
	}
}

func TestUpdateCodexInventoryRefusesDuplicateAndCanceledRead(t *testing.T) {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "fixture", remoteRaw)
	f.mu.Lock()
	f.threads = []string{remoteRaw, remoteRaw}
	f.mu.Unlock()
	if _, err := c.observeUpdateThreads(context.Background()); err == nil {
		t.Fatal("duplicate loaded IDs were certified complete")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.observeUpdateThreads(ctx); err == nil {
		t.Fatal("canceled read produced evidence")
	}
}

func TestUpdateCodexInventoryRequiresFreshExplicitBackground(t *testing.T) {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "fixture", remoteRaw)
	for _, response := range []map[string]any{{}, {"data": nil}, {"data": "invalid"}, {"data": []any{nil}}} {
		f.mu.Lock()
		f.backgroundReply = response
		f.mu.Unlock()
		if _, err := c.observeUpdateThreads(context.Background()); err == nil {
			t.Fatalf("unknown background response became empty: %+v", response)
		}
	}
	f.mu.Lock()
	f.backgroundReply = map[string]any{"data": []any{map[string]any{"processId": "fixture-process", "command": "synthetic work"}}}
	f.mu.Unlock()
	out, err := c.observeUpdateThreads(context.Background())
	if err != nil || len(out.Threads) != 1 || out.Threads[0].BackgroundTerminals != 1 || out.Threads[0].BackgroundRevision == "" {
		t.Fatalf("idle parent lost its running background terminal: %+v %v", out, err)
	}
	f.mu.Lock()
	f.reject = "thread/backgroundTerminals/list"
	f.mu.Unlock()
	if _, err := c.observeUpdateThreads(context.Background()); err == nil {
		t.Fatal("failed fresh terminal read used a cached empty list")
	}
}

func TestUpdateOwnedCodexReadsFreshThreadsTerminalsAndPendingActivity(t *testing.T) {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "fixture", remoteRaw)
	p := testProc(agentexec.ProcessStart{Agent: "codex", Cmd: &exec.Cmd{Process: &os.Process{Pid: 123}}, Stdin: &frameSink{}})
	n.bindOwner(p)
	own := nodeassistant.NewCodexConn(p, agentexec.CodexLink{Thread: remoteRaw, Turn: "active-turn"}, nil, nil, nil)
	redirectFrames(p, func(frame []byte) error { // the fixture's app-server answers the process's requests too
		var call agentexec.CodexMessage
		if err := json.Unmarshal(frame, &call); err != nil {
			return err
		}
		var result json.RawMessage
		if err := c.wire.Call(t.Context(), call.Method, call.Params, &result); err != nil {
			return err
		}
		own.Receive(agentexec.CodexMessage{ID: call.ID, Result: agentexec.CodexPayload(result)})
		return nil
	})
	rows, _, err := n.observeUpdateAssistant(context.Background(), p)
	if err != nil || len(rows) != 1 || rows[0].Status != proto.StatusWorking {
		t.Fatalf("owned activity: %+v %v", rows, err)
	}
	n.codexNotified(own, "turn/completed", json.RawMessage(`{"turn":{"id":"active-turn","status":"completed"}}`))
	f.mu.Lock()
	f.backgroundReply = map[string]any{"data": []any{map[string]any{"processId": "fixture-process", "command": "synthetic"}}}
	f.mu.Unlock()
	rows, _, err = n.observeUpdateAssistant(context.Background(), p)
	if err != nil || rows[0].Background != 1 {
		t.Fatalf("owned background disappeared: %+v %v", rows, err)
	}
	if f.count("thread/resume") != 0 || f.count("turn/start") != 0 {
		t.Fatal("inventory mutated the thread")
	}
}

func TestUpdateCodexBackgroundReadsAllPages(t *testing.T) {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "fixture", remoteRaw)
	f.mu.Lock()
	f.backgroundPages = map[string]map[string]any{
		"":     {"data": []any{}, "nextCursor": "more"},
		"more": {"data": []any{map[string]any{"processId": "last-page-process"}}},
	}
	f.mu.Unlock()
	out, err := c.observeUpdateThreads(context.Background())
	if err != nil || len(out.Threads) != 1 || out.Threads[0].BackgroundTerminals != 1 {
		t.Fatalf("later-page work was omitted: %+v %v", out, err)
	}
	if f.count("thread/backgroundTerminals/list") != 2 {
		t.Fatal("complete pagination was not read")
	}
}

func TestUpdateCodexBackgroundRefusesIncompletePagination(t *testing.T) {
	for _, name := range []string{"missing-page", "cycle", "duplicate", "missing-identity"} {
		t.Run(name, func(t *testing.T) {
			n := remoteTestNode(t)
			f, c := connectRemoteFixture(t, n, t.TempDir(), "fixture", remoteRaw)
			f.mu.Lock()
			f.backgroundPages = map[string]map[string]any{
				"": {"data": []any{map[string]any{"processId": "one"}}, "nextCursor": "more"},
			}
			switch name {
			case "cycle":
				f.backgroundPages["more"] = map[string]any{"data": []any{}, "nextCursor": "more"}
			case "duplicate":
				f.backgroundPages["more"] = map[string]any{"data": []any{map[string]any{"processId": "one"}}}
			case "missing-identity":
				f.backgroundPages["more"] = map[string]any{"data": []any{map[string]any{"command": "synthetic"}}}
			}
			f.mu.Unlock()
			if _, err := c.observeUpdateThreads(context.Background()); err == nil {
				t.Fatal("incomplete terminal pages were certified complete")
			}
		})
	}
}
