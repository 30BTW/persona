package schedule

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

type answerLedgerStore struct {
	*casTestStore
	row *db.TurnExecution
	err error
}

func (st *answerLedgerStore) TurnExecutionForReply(_ context.Context, machine, sid, input string) (*db.TurnExecution, error) {
	if input != transcript.SystemTurnClientIDPrefix+ownerDelivery || machine != "mac" || sid != "chat-1" {
		return nil, errors.New("unrelated lookup")
	}
	return st.row, st.err
}

// Exercise event order independently of the current session's last status.
// Only the committed relay and its own complete evidence may close the run.
func TestRapidOwnerAnswerLedger(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		at := time.Now().UTC().Add(-time.Hour)
		run, other := priorRunFixture(at)
		run.Status, run.Error, run.WaitingAtExit = RunOK, "", true
		run.StateClaim = runStateClaim{Bound: true, Saved: 1}
		run.OwnerAnswer = ownerAnswerReceipt{Card: "card", Asked: at.Add(time.Minute), Delivery: ownerDelivery}
		task := Task{ID: run.RefID, LastRun: at, LastPhase: run.Phase, Repeat: RepeatInterval, StateNote: &TaskStateNote{Revision: 1}}
		st := &answerLedgerStore{casTestStore: newCASTestStore()}
		if err := st.PutSettings(ctx, map[string]any{TasksKey: []Task{task}, RunsKey: []ScheduleRun{run}}); err != nil {
			rt.Fatal(err)
		}
		_, host, base := newTransientHarness(t, task.ID, ctx)
		base.SetStore(st)
		restart := func() *Component {
			c := NewWithFeatures(host, nil, nil, host.PushRoutine, fakeWaits{}.wired(), WithTestPorts())
			c.LoadSchedule(ctx)
			return c
		}
		c := restart()
		finish := at.Add(10 * time.Minute)
		execution := db.TurnExecution{Machine: run.MachineID, Session: run.SessionID, SegmentMachine: run.MachineID, SegmentSession: run.SessionID,
			SegmentID: "answer-segment", ClientMsgID: transcript.SystemTurnClientIDPrefix + ownerDelivery, CreatedAt: at.Add(2 * time.Minute), State: db.TurnPending}
		state := rapid.SampledFrom([]string{db.TurnDone, db.TurnDone, db.TurnCancelled, db.TurnNeedsManual}).Draw(rt, "terminal")
		scoped := rapid.Bool().Draw(rt, "logical segment")
		timeline := rapid.SliceOfN(rapid.SampledFrom([]string{
			"commit", "unrelated", "reconnect", "duplicate", "observe", "restart", "stale segment", "wrong conversation", "wrong input",
			"busy", "offline", "stopped", "ambiguous", "tool failed", "compacting", "missing result", "unavailable", "superseded", "pending",
		}), 5, 25).Draw(rt, "timeline")
		// Force an observation on either side of the commit, plus a second
		// observation after another manager reconstructed the schedule.
		prefix := []string{"pending", "unrelated"}
		if rapid.Bool().Draw(rt, "commit with incomplete history") {
			prefix = append(prefix, "early commit", "missing result", "wrong input", "wrong conversation", "stale segment",
				"compacting", "stopped", "busy", "offline", "unavailable", "ambiguous", "tool failed", "unrelated")
		}
		timeline = append(prefix, timeline...)
		timeline = append(timeline, "commit", "unrelated", "observe", "restart", "reconnect", "duplicate")
		committed, settled := false, false
		var completed time.Time
		for _, step := range timeline {
			if step == "restart" {
				c = restart()
				continue
			}
			if step == "commit" || step == "early commit" {
				committed = true
				execution.State, execution.FinishedAt = state, &finish
			}
			sess := proto.Session{MachineID: run.MachineID, SessionID: run.SessionID, Status: proto.StatusIdle, State: proto.StateIdle, Agent: "antigravity", Assistant: true}
			row := execution
			st.row, st.err = &row, nil
			items := answerItems(at.Add(3 * time.Minute))[:4:4]
			items[0].ClientMsgID = proto.SegmentOnceIDPrefix + ownerDelivery
			if step == "missing result" || step == "early commit" {
				items = append(items[:2:2], items[3:]...)
			}
			if step == "tool failed" {
				items[2].IsError = true
			}
			if rapid.Bool().Draw(rt, "checkpoint") {
				items = append(items, proto.Item{ID: "compact", Role: "system", Kind: proto.KindNotice, Text: transcript.CompactNotice, TS: finish}, proto.Item{ID: "cp", Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice, TS: finish})
			}
			if scoped {
				for i := range items {
					items[i].ID = proto.SegmentItemID("answer-segment", items[i].ID)
				}
			}
			switch step {
			case "pending":
				sess.Status = proto.StatusDone
				row.State = db.TurnPending
			case "stale segment":
				row.SegmentID, row.SegmentSession = "old", "old"
			case "wrong conversation":
				row.Session = "another"
			case "wrong input":
				row.ClientMsgID += "other"
			case "ambiguous":
				items = append(items, items...)
			case "busy":
				sess.Status = proto.StatusWorking
			case "offline":
				sess.Status = proto.StatusOffline
			case "stopped":
				sess.Capabilities = &proto.SessionCapabilities{StopCause: proto.StopUser}
			case "unavailable":
				st.err = errors.New("unavailable")
				sess.Status = proto.StatusDone
			case "compacting":
				sess.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: finish}
			case "unrelated":
				items = other[3:]
			case "superseded":
				items = append(items, other[3:]...)
				sess.Status = proto.StatusWorking
			}
			host.setItems(items...)
			base.SetSessions(run.MachineID, sess)
			before := st.Puts()
			switch step {
			case "commit", "duplicate", "early commit":
				c.ReconcileAnswer(ctx, run.MachineID, run.SessionID, ownerDelivery)
			case "reconnect":
				c.ReconcileMachineRuns(ctx, run.MachineID)
			default:
				c.ReconcileRun(ctx, run.MachineID, run.SessionID)
			}
			valid := step == "observe" || step == "superseded" || step == "reconnect" || step == "commit" || step == "duplicate"
			changed := !settled && committed && state == db.TurnDone && valid
			settled = settled || changed
			var runs []ScheduleRun
			if found, err := st.Setting(ctx, RunsKey, &runs); err != nil || !found || len(runs) != 1 {
				rt.Fatal("lost run")
			}
			got := runs[0]
			want := assistantwire.ScheduleUnconfirmed
			if settled {
				want = assistantwire.ScheduleSucceeded
			}
			if got.Phase != want || got.WaitingAtExit == settled || got.CompletedAt.IsZero() == settled || got.ID != run.ID || got.ConclusionRelayed ||
				(st.Puts() != before) != changed || !completed.IsZero() && !completed.Equal(got.CompletedAt) || len(host.sendTimes) != 0 || len(host.pushes) != 0 {
				rt.Fatalf("after %s with ledger %s: phase=%s waiting=%v writes=%d, want %s changed=%v", step, state, got.Phase, got.WaitingAtExit, st.Puts()-before, want, changed)
			}
			completed = got.CompletedAt
		}
	})
}
