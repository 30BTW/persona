//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

func TestCodexCompletedTurnDoesNotReviveAfterStartResponse(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	p, c, f := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: testThread}, func(s *procNow) { s.ID = testThread })
	n.processes.Register(testThread, "", p)
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: p.StartedWith().Cwd, OriginKnown: true})
	// A real turn finished before Persona observed either its start response or started notification.
	p.ReleaseTurn()
	n.codexNotified(c, "turn/completed", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-1","status":"completed"}}`))
	waitFor(t, "turn completion notified the session list", func() bool {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		return len(fh.pushed[testThread]) > 0
	})

	// Its duplicate started notification cannot make that same completed turn active again.
	n.codexNotified(c, "turn/started", json.RawMessage(`{"threadId":"`+testThread+`","turn":{"id":"turn-1","status":"inProgress"}}`))
	busy := nowOf(p).Busy
	if busy || c.Turn() != "" {
		t.Fatalf("late started revived a completed turn: busy=%v turn=%q", busy, c.Turn())
	}
	// The next turn ends before the answer to its start.
	f.mu.Lock()
	f.results["turn/start"] = map[string]any{"turn": map[string]any{"id": "turn-2"}}
	f.mu.Unlock()
	f.beforeAnswer(func(m agentexec.CodexMessage) {
		if m.Method == "turn/start" {
			_ = f.push(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-2", "status": "completed"}}})
		}
	})
	if err := askCodex(context.Background(), n, c, "", "next", nil); err != nil {
		t.Fatal(err)
	}
	if got := len(f.sent("turn/steer")); got != 0 {
		t.Fatalf("a completed turn received %d steers", got)
	}
	if got := len(f.sent("turn/start")); got != 1 {
		t.Fatalf("next message starts = %d, want 1", got)
	}
	if c.Turn() != "" {
		t.Fatalf("start response restored completed turn %q", c.Turn())
	}
	busy = nowOf(p).Busy
	if busy {
		t.Fatal("start response left the completed turn busy")
	}
}
