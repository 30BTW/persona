//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// loopTurn starts a turn on a fake app-server's process running model, as the recorded loop did (#10278).
func loopTurn(t *testing.T, model string) (*Node, *nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer) {
	t.Helper()
	n := codexTestNode(t)
	p, c, f := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: testThread}, func(v *procNow) { v.ID = testThread; v.Model = modelExecution{Model: model} })
	n.processes.Register(testThread, "", p)
	send := assistantRecoverySend
	t.Cleanup(func() { assistantRecoverySend = send })
	assistantRecoverySend = func(context.Context, *Node, *nodeassistant.Process, string, string, modelExecution) error {
		t.Error("a stopped compaction loop entered model recovery")
		return nil
	}
	codexEvent(t, c, "turn/started", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1"}})
	return n, p, c, f
}

func codexEvent(t *testing.T, c *nodeassistant.CodexConn, method string, params map[string]any) {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	var owner *Node // the connection's own
	owner.codexNotified(c, method, b)
}

// compactThenRequest is one step of the turn: Codex compacts (the item, then its usage reset), then the next request
// reports how much it sent.
func compactThenRequest(t *testing.T, c *nodeassistant.CodexConn, input int64) {
	t.Helper()
	codexEvent(t, c, "item/completed", map[string]any{"threadId": testThread, "item": map[string]any{"type": "contextCompaction", "id": "cc"}})
	codexEvent(t, c, "thread/compacted", map[string]any{"threadId": testThread, "turnId": "turn-1"})
	for _, in := range []int64{0, input} {
		codexEvent(t, c, "thread/tokenUsage/updated", map[string]any{"threadId": testThread, "turnId": "turn-1",
			"tokenUsage": map[string]any{"last": map[string]any{"inputTokens": in}, "modelContextWindow": 124518}})
	}
}

func waitInterrupt(t *testing.T, f *fakeAppServer) {
	t.Helper()
	waitFor(t, "the loop's turn/interrupt", func() bool { return len(f.sent("turn/interrupt")) > 0 })
}

// The recorded loop: each request after a compaction was 166–173k tokens against a 124,518-token window. The second
// such compaction stops the turn, which ends as the user's to act on, with the reason in their language.
func TestCodexCompactionLoopStopsTheTurn(t *testing.T) {
	n, p, c, f := loopTurn(t, "small-131k")
	var logs syncBuffer
	n.logger = log.New(&logs, "", 0)
	compactThenRequest(t, c, 173247)
	compactThenRequest(t, c, 170533)
	waitInterrupt(t, f)
	if got := logs.String(); strings.Count(got, "stopping the turn") != 1 || !strings.Contains(got, "at 170533 of") {
		t.Fatalf("not stopped by the second compaction in a row that made no room, and by that one only: %q", got)
	}
	codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1", "status": "interrupted"}})
	want := i18n.T(i18n.Default, "node-codex-assistant.compaction_loop_stopped")
	if p.LastState().TurnErr.Text != want || string(p.LastState().TurnErr.Kind) != proto.TurnErrorUser || p.Turning() {
		t.Fatalf("turn error %q kind %q busy %v, want %q, %q and idle", p.LastState().TurnErr.Text, string(p.LastState().TurnErr.Kind), p.Turning(), want, proto.TurnErrorUser)
	}
}

// A compaction that makes room changes nothing, and one that fell short followed by one that worked starts the count
// again. The next turn counts afresh.
func TestCodexCompactionThatMakesRoomGoesOn(t *testing.T) {
	_, p, c, f := loopTurn(t, "small-131k")
	compactThenRequest(t, c, 30000)
	compactThenRequest(t, c, 120000) // 96% of the window: no room
	compactThenRequest(t, c, 40000)  // room again
	compactThenRequest(t, c, 118000) // 95%: one in a row only
	codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1", "status": "completed"}})
	codexEvent(t, c, "turn/started", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-2"}})
	compactThenRequest(t, c, 119000) // the new turn's first
	// The decision is made within each notification, and the turn's end shows it.
	codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-2", "status": "interrupted"}})
	if len(f.sent("turn/interrupt")) > 0 {
		t.Fatal("a turn whose compactions made room is stopped")
	}
	if p.LastState().TurnErr.Text != "" {
		t.Fatalf("turn error %q", p.LastState().TurnErr)
	}
}

// A request's usage with no compaction before it is not counted, however large: Codex compacts when it needs to.
func TestCodexLargeRequestWithoutCompactionIsNotALoop(t *testing.T) {
	_, p, c, f := loopTurn(t, "small-131k")
	for i := 0; i < 3; i++ {
		codexEvent(t, c, "thread/tokenUsage/updated", map[string]any{"threadId": testThread, "turnId": "turn-1",
			"tokenUsage": map[string]any{"last": map[string]any{"inputTokens": 123000}, "modelContextWindow": 124518}})
	}
	codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1", "status": "interrupted"}})
	if p.LastState().TurnErr.Text != "" || len(f.sent("turn/interrupt")) > 0 {
		t.Fatal("requests without a compaction were taken for a loop")
	}
}

// The loop on a model the recovery switched to: the switch is dropped, so the next message goes to the configured
// model instead of the same fallback (applyModelRecoveryReturn would keep it there).
func TestCodexCompactionLoopLeavesTheFallback(t *testing.T) {
	n, _, c, f := loopTurn(t, "small-131k")
	n.state.put(testThread, sessionState{Launcher: "cx_test", IsMain: true}) // a conversation the recovery keeps
	nodeassistant.W122RecordSwitch(w122ModelDeps{n}, testThread, "cx_test", "big-1m", "", "small-131k", proto.ModelRecoveryReasonRateLimit, nil, []string{"big-1m", "small-131k"}, modelswitch.Execution{}, false)
	if !assistantrecovery.Switched(n.modelRecovery(testThread)) {
		t.Fatal("no switch recorded")
	}
	compactThenRequest(t, c, 173247)
	compactThenRequest(t, c, 170533)
	waitInterrupt(t, f)
	codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1", "status": "interrupted"}})
	if r := n.modelRecovery(testThread); assistantrecovery.Switched(r) {
		t.Fatalf("the looping fallback is kept: %+v", r)
	}
}
