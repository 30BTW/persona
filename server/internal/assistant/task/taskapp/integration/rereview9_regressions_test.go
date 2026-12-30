package integration_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// N9-2: when an interrupted row (agy cancelled tool or Claude stopped between tool and answer)
// ends AFTER the leader and is therefore the newest/representative row of a multi-agent task,
// the sweep must still emit its interrupted receipt exactly once (matching the told path) rather
// than holding forever on taskTurnAwaitingAnswer. When the parent itself has a current-round
// normal end, that end represents the round and is judged instead of the interrupted helper.
func TestRR9CancelledToolNewestRowSweep(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	for _, tc := range []struct {
		name             string
		agent            string
		tool             string
		earlierParentEnd bool
	}{
		{name: "current_parent_end/agy cancelled tool is newest row", agent: "agy", tool: "run_command"},
		{name: "current_parent_end/claude stopped between tool and answer is newest row", agent: "claude", tool: "Bash"},
		{name: "earlier_parent_end/agy cancelled tool is newest row", agent: "agy", tool: "run_command", earlierParentEnd: true},
		{name: "earlier_parent_end/claude stopped between tool and answer is newest row", agent: "claude", tool: "Bash", earlierParentEnd: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			ctx := t.Context()
			runDoneCheck(t, s, todoID)
			waitSettleUntil(t, "round 1 pending_review", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.State == "pending_review"
			})
			peer := "01a29905-rr9-newest"
			conn1 := time.Now().UTC().Add(-2 * time.Minute)
			rr5LinkPeer(t, s, todoID, "box", peer, "Helper "+tc.agent, "box/"+parentID, tc.agent, "")
			parentIdle := rr5Codex(parentID, "box", "Codex parent", proto.StatusIdle, proto.StateIdle, conn1, 70)
			qW := rr6Agy(peer, "box", "Helper "+tc.agent, proto.StatusWorking, proto.StateWorking, conn1, 5)
			qW.Agent = tc.agent
			var parentWorking proto.Session
			if tc.earlierParentEnd {
				// Only the helper starts round 2; the parent keeps its round-1 transcript text and end key.
				hub.setSessions("box", parentIdle, qW)
			} else {
				parentWorking = rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, conn1, 70)
				hub.setSessions("box", parentWorking, qW)
			}
			if tc.earlierParentEnd {
				rr5NodeSessions(s, "box", parentIdle, qW)
			} else {
				rr5NodeSessions(s, "box", parentWorking, qW)
			}
			waitSettleUntil(t, "round 2 resumed", 3*time.Second, func() bool {
				return readStaleTodo(t, s, todoID).Supervision.ResumedAt != nil
			})
			s.Close()
			rr5BackdateLedger(t, database)
			done0, interrupted0 := rr4CountReceipts(t, database, todoID)
			judge0 := hub.judgeCalls.Load()
			checkIncrements := func(phase string) {
				t.Helper()
				done, interrupted := rr4CountReceipts(t, database, todoID)
				judged := hub.judgeCalls.Load() - judge0
				if tc.earlierParentEnd {
					if judged != 0 || done-done0 != 0 || interrupted-interrupted0 != 1 {
						t.Fatalf("%s: earlier parent end: judged=%d done=%d interrupted=%d, want 0/0/1", phase, judged, done-done0, interrupted-interrupted0)
					}
					return
				}
				if judged != 1 || done-done0 != 1 || interrupted-interrupted0 != 0 {
					t.Fatalf("%s: current parent end: judged=%d done=%d interrupted=%d, want 1/1/0", phase, judged, done-done0, interrupted-interrupted0)
				}
			}

			now := time.Now().UTC()
			qAt := now.Add(10 * time.Second) // newer than parent so helper is the representative row
			hub.setItems(peer,
				proto.Item{ID: "s0#0", Role: "user", Kind: proto.KindText, Text: "Run suite", TS: qAt.Add(-9 * time.Second)},
				proto.Item{ID: "s1#0", Role: "assistant", Kind: proto.KindText, Text: "Running it", TS: qAt.Add(-8 * time.Second)},
				proto.Item{ID: "s1#1", Role: "assistant", Kind: proto.KindToolUse, Text: tc.tool, TS: qAt.Add(-8 * time.Second)},
				proto.Item{ID: "s2#1", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: qAt.Add(-7 * time.Second)},
			)
			qD := rr6Agy(peer, "box", "Helper "+tc.agent, proto.StatusDone, proto.StateIdle, qAt, 6)
			qD.Agent = tc.agent
			var parentRow proto.Session
			if tc.earlierParentEnd {
				parentRow = parentIdle
			} else {
				pAt := now.Add(2 * time.Second)
				hub.setItems(parentID, closedCodexItems(pAt, "rr9c-parent-end", "Parent finished.")...)
				parentRow = rr5Codex(parentID, "box", "Codex parent", proto.StatusDone, proto.StateUnread, pAt, 71)
			}
			hub.setSessions("box", parentRow, qD)
			hub.setConnectedAt("box", time.Now().UTC())
			s2 := rr5Restart(t, hub, database, true)
			rr5NodeSessions(s2, "box", parentRow, qD)

			runCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				s2.Run(runCtx)
			}()
			if tc.earlierParentEnd {
				waitSettleUntil(t, "the helper's interrupted row settled once", 6*time.Second, func() bool {
					_, interrupted := rr4CountReceipts(t, database, todoID)
					return interrupted-interrupted0 == 1
				})
			} else {
				waitSettleUntil(t, "the parent's current end was judged once", 6*time.Second, func() bool {
					done, interrupted := rr4CountReceipts(t, database, todoID)
					cur := readStaleTodo(t, s2, todoID).Supervision
					return hub.judgeCalls.Load()-judge0 == 1 &&
						done-done0 == 1 && interrupted-interrupted0 == 0 &&
						cur != nil && cur.State == "pending_review" && cur.ResumedAt == nil
				})
			}
			cancel()
			<-done
			runSupervisionSweeps(t, s2, hub.settleIntegrationHub, 3)
			checkIncrements("after sweeps")
			if tc.earlierParentEnd {
				if err := acceptTask(t, s2, todoID); err == nil {
					t.Fatal("acceptance succeeded on the helper's interrupted round with the parent's old end")
				} else if !strings.Contains(err.Error(), "run this round again, or ask the owner to decide") {
					t.Fatalf("the refusal must give the actionable next step: %v", err)
				}
				cur := readStaleTodo(t, s2, todoID)
				if cur.DoneAt != nil || cur.Supervision == nil || cur.Supervision.ResumedAt == nil {
					t.Fatalf("the refused review closed the task or dropped round 2: %+v", cur)
				}
			}
			s2.Close()
			s3 := rr5Restart(t, hub, database, true)
			rr5NodeSessions(s3, "box", parentRow, qD)
			runSupervisionSweeps(t, s3, hub.settleIntegrationHub, 3)
			checkIncrements("after restart")
			if tc.earlierParentEnd {
				if err := acceptTask(t, s3, todoID); err == nil {
					t.Fatal("acceptance succeeded after restart on the still-interrupted round")
				}
			}
			s3.Close()
		})
	}
}
