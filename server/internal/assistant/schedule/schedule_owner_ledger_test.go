package schedule

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/turnresume"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The original delivery is superseded by the owner's reply. Only the reply's
// ledger row can establish whether that continuation actually finished.
func TestOwnerAnswerLedgerPostgres(t *testing.T) {
	st := scheduleStore(t)
	kernelWriter(t, st)
	for _, mode := range []string{
		"done", "done with checkpoint", "idle", "idle with checkpoint", "overtaken",
		"cancelled", "wrong delivery", "missing action", "commit last",
	} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			at := time.Now().UTC().Add(-time.Minute)
			r, _ := priorRunFixture(at)
			r.SessionID = "chat-" + mode
			r.Status, r.Error, r.WaitingAtExit = RunOK, "", true
			r.StateClaim = runStateClaim{Bound: true, Base: 1, Saved: 2}
			r.OwnerAnswer = ownerAnswerReceipt{Card: "card", Asked: at.Add(time.Second), Delivery: ownerDelivery}
			task := Task{ID: r.RefID, LastPhase: r.Phase, LastRun: at, LastSessionID: r.SessionID, Repeat: RepeatInterval, StateNote: &TaskStateNote{Revision: 2}}
			if err := st.PutSettings(ctx, map[string]any{TasksKey: []Task{task}, RunsKey: []ScheduleRun{r}}); err != nil {
				t.Fatal(err)
			}
			if err := st.AdoptConversation(ctx, r.MachineID, r.SessionID, "segment-"+mode, "agy|runtime:antigravity", "history"); err != nil {
				t.Fatal(err)
			}
			initial := transcript.SystemTurnClientIDPrefix + "sched-first"
			answer := transcript.SystemTurnClientIDPrefix + ownerDelivery
			for _, input := range []string{initial, answer} {
				if err := st.RecordSystemTurnInput(ctx, r.MachineID, r.SessionID, input, 1, nil, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			first, err := st.TurnExecutionForReply(ctx, r.MachineID, r.SessionID, initial)
			if err != nil || first == nil || first.State != db.TurnCancelled || first.Reason != db.TurnClaimNewInput {
				t.Fatalf("handoff missing: %v", err)
			}
			sess := proto.Session{MachineID: r.MachineID, SessionID: r.SessionID, Assistant: true, Agent: "antigravity", Status: proto.StatusIdle, State: proto.StateIdle}
			_, host, base := newTransientHarness(t, r.RefID, ctx, sess)
			base.SetStore(st)
			load := func() *Component {
				c := NewWithFeatures(host, nil, nil, host.PushRoutine, fakeWaits{}.wired(), WithTestPorts())
				if err := c.ScheduleReadable(ctx); err != nil {
					t.Fatal(err)
				}
				return c
			}
			c := load()
			items := answerItems(at.Add(2 * time.Second))[:4:4]
			for i := range items {
				items[i].TS = time.Now().UTC().Truncate(time.Microsecond)
			}
			if mode == "wrong delivery" {
				items[0].ClientMsgID = "relay-other"
			}
			if mode == "missing action" {
				items = append(items[:1:1], items[3:]...)
			}
			host.setItems(items...)
			// Receipt observation can run before ledger settlement.
			c.ReconcileRun(ctx, r.MachineID, r.SessionID)
			if _, runs := scheduleState(c); runs[0].Phase != assistantwire.ScheduleUnconfirmed {
				t.Fatal("premature success")
			}
			want := assistantwire.ScheduleSucceeded
			state := db.TurnDone
			if mode == "cancelled" {
				state = db.TurnCancelled
				want = assistantwire.ScheduleUnconfirmed
			}
			if mode == "wrong delivery" || mode == "missing action" {
				want = assistantwire.ScheduleUnconfirmed
			}
			if mode != "commit last" {
				if ok, err := st.FinishTurnExecution(ctx, r.MachineID, r.SessionID, answer, "", state, "fixture"); err != nil || !ok {
					t.Fatalf("finish %t %v", ok, err)
				}
			}
			if mode == "done" || mode == "done with checkpoint" || mode == "cancelled" {
				sess.Status = proto.StatusDone
			}
			if mode != "done" && mode != "idle" {
				items = append(items, proto.Item{ID: "compact", Seq: 8, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactNotice, TS: time.Now().UTC()},
					proto.Item{ID: "checkpoint", Seq: 9, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice, TS: time.Now().UTC()})
			}
			if mode == "overtaken" {
				items = append(items, proto.Item{ID: "unrelated", Seq: 10, Role: "user", Kind: proto.KindText, Text: "New request", TS: time.Now().UTC()})
			}
			base.SetSessions(r.MachineID, sess)
			host.setItems(items...)
			c = load()
			read := func() (ScheduleRun, int64) {
				var rows []ScheduleRun
				rev, ok, err := st.SettingWithRevision(ctx, RunsKey, &rows)
				if err != nil || !ok || len(rows) != 1 {
					t.Fatalf("read run: %v", err)
				}
				return rows[0], rev
			}
			_, before := read()
			if mode == "commit last" {
				// The first observation ran before the ledger changed. Only
				// the actual commit callback can reconcile this occurrence.
				h := turnresume.NewHost(host,
					turnresume.WithHistorySession(host.Session),
					turnresume.WithReadOnlyPhysical(func(_ context.Context, machine, method string, args any) (json.RawMessage, error) {
						if method != assistantwire.DeviceSessionItems {
							t.Fatalf("unexpected call: %s", method)
						}
						return json.Marshal(map[string]any{"items": items})
					}))
				observer := turnresume.New(h, turnresume.WithSystemTurnDone(c.ReconcileAnswer))
				observer.SettleLedger(ctx, r.MachineID, sess)
				if got, rev := read(); got.Phase != want || rev != before+1 {
					t.Fatalf("commit observation: %s, writes=%d", got.Phase, rev-before)
				}
			}
			var group sync.WaitGroup
			group.Go(func() { c.ReconcileMachineRuns(ctx, r.MachineID) })
			group.Go(func() { c.ReconcileRun(ctx, r.MachineID, r.SessionID) })
			group.Wait()
			got, after := read()
			load().ReconcileMachineRuns(ctx, r.MachineID)
			replay, final := read()
			t.Logf("phase=%s waiting=%t writes=%d duplicate writes=%d", got.Phase, got.WaitingAtExit, after-before, final-after)
			if got.Phase != want || got.WaitingAtExit != (want == assistantwire.ScheduleUnconfirmed) || got.CompletedAt.IsZero() != (want == assistantwire.ScheduleUnconfirmed) {
				t.Errorf("unexpected result, wanted %s", want)
			}
			var stored []Task
			if ok, err := st.Setting(ctx, TasksKey, &stored); err != nil || !ok || len(stored) != 1 || stored[0].LastPhase != want || stored[0].StateNote.Rev() != 2 {
				t.Fatal("changed saved progress or did not settle the matching summary")
			}
			if got.ID != r.ID || got.ConclusionRelayed || got.StateClaim.Saved != 2 || after != final || !got.CompletedAt.Equal(replay.CompletedAt) || len(host.sendTimes) != 0 || len(host.pushes) != 0 {
				t.Error("receipt changed identity, replayed or inferred delivery")
			}
			if (want == assistantwire.ScheduleSucceeded && after-before != 1) || (want == assistantwire.ScheduleUnconfirmed && after != before) {
				t.Error("wrong terminal write count")
			}
		})
	}
}
