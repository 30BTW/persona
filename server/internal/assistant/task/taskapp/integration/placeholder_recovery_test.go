package integration_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPatrolJudgesReceiptOnceAcrossPlaceholderRestarts(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	f := setupReviewTurn(t, reviewTurnJudgments[0].reply)
	f.worker.Agent, f.worker.Launcher = "claude", "claude"
	f.putUnjudgedTurn(t)
	at := f.worker.UpdatedAt
	items := []proto.Item{
		{ID: "ask", Role: "user", Kind: proto.KindText, Text: "Finish the task", TS: at.Add(-2 * time.Second)},
		{ID: "reply", Role: "assistant", Kind: proto.KindText, Text: unjudgedReviewTurnAnswer, TS: at.Add(-time.Second)},
		{ID: unjudgedReviewTurnKey, Role: "system", Kind: "turn_duration", TS: at, TurnDuration: &proto.TurnDuration{Source: "claude", DurationMS: 1000}},
		{ID: "placeholder", Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true, TS: at.Add(time.Second)},
	}
	f.hub.setItems(f.worker.SessionID, items...)
	f.recover(t, "done", "pending_review")

	// A second manager sees another revision of the same completed turn.
	f.worker.Status, f.worker.State, f.worker.Rev = proto.StatusDone, proto.StateUnread, 22
	f.hub.setSessions("box", f.worker)
	reads := f.hub.itemReads.Load()
	s := rr5Restart(t, f.hub, f.database, true)
	seen := runLoopFor(t, s, 8*time.Second, func() bool { return f.hub.itemReads.Load() > reads })
	s.Close()
	if calls := f.hub.judgeCalls.Load(); !seen || calls != 1 {
		t.Fatalf("after second restart: read=%t, judge calls=%d, want true and 1", seen, calls)
	}
}
