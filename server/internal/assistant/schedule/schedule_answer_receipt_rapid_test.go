package schedule

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// An answer needs a durable relay ID, a known draft outcome and a finished
// action on that input. Vary their order and repeat observations after settlement.
func TestRapidScheduledOwnerAnswer(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		at := time.Now().UTC().Add(-time.Hour)
		run, other := priorRunFixture(at)
		run.Status, run.Error, run.Phase = RunOK, "", assistantwire.ScheduleRunning
		run.StateClaim = runStateClaim{Bound: true}
		ix := proto.Interaction{ID: "card", CreatedAt: at.Add(time.Minute), MachineID: run.MachineID, SessionID: run.SessionID,
			Kind: proto.IxQuestion, ToolName: "ask_user", Resumable: true, DecisionClass: proto.DecisionOutward}
		task := Task{ID: run.RefID, Enabled: true, Repeat: RepeatInterval, EveryMinutes: 60, LastRun: at, LastPhase: run.Phase, LastSessionID: run.SessionID}
		_, host, base := newTransientHarness(t, task.ID, ctx, proto.Session{SessionID: run.SessionID, Assistant: true, Status: proto.StatusDone, State: proto.StateIdle})
		store := newCASTestStore()
		base.SetStore(store)
		if err := store.PutSettings(ctx, map[string]any{TasksKey: []Task{task}, RunsKey: []ScheduleRun{run}}); err != nil {
			rt.Fatal(err)
		}
		load := func() *Component {
			c := NewWithFeatures(host, nil, nil, host.PushRoutine, fakeWaits{}.wired(), WithTestPorts())
			c.LoadSchedule(ctx)
			return c
		}
		c := load()
		key := c.OpenTaskStateDraftFor(task.ID, run.ID)
		closeKey := key
		task.promptRunID = run.ID
		prompt := settlementPrompt(task, key, at)
		host.setItems(prompt)
		c.noteRunRound(run.MachineID, run.SessionID, task.ID, "", run.ID, at)
		c.TrackScheduledQuestion(ctx, ix)
		if rapid.Bool().Draw(rt, "reenter question") {
			c.TrackScheduledQuestion(ctx, ix)
		}
		run.Phase, run.WaitingAtExit = assistantwire.ScheduleUnconfirmed, true
		if _, err := c.UpdateRunResult(run, RunOK, "", true); err != nil {
			rt.Fatal(err)
		}
		c.EndRound(run.MachineID, run.SessionID, task.ID, run)
		draft := rapid.SampledFrom([]string{"clean", "clean", "lost", "restored", "failed close", "failed write", "foreign"}).Draw(rt, "draft")
		switch draft {
		case "lost":
			c.takeTaskStateDraft(key)
		case "restored":
			c = load()
			c.restoreTaskStateDraft(key, task.ID, run.ID, at.Add(2*time.Hour))
		case "foreign":
			closeKey = c.OpenTaskStateDraftFor(task.ID, "other")
		case "failed write":
			if _, err := c.ToolScheduleStateSet(ctx, run.MachineID, run.SessionID, stateSetArgs(key, "staged")); err != nil {
				rt.Fatal(err)
			}
		}

		// A second manager can bind the relay between the watcher's read
		// and its close. The clean close must then retry its single-row CAS
		// without losing the answer or ever manufacturing a revision.
		linked := rapid.Bool().Draw(rt, "answer before close")
		if linked {
			load().TrackScheduledAnswer(ctx, ix, ownerDelivery)
			if store.revs[RunsKey] == c.sched.runsRev {
				rt.Fatal("no competing write")
			}
		}
		if draft == "failed close" || draft == "failed write" {
			store.FailPuts(errors.New("unavailable"))
		}
		c.closeTaskStateDraft(closeKey, run, true)
		store.FailPuts(nil)
		c = load()
		client := rapid.SampledFrom([]string{"", ownerDelivery, proto.SegmentOnceIDPrefix + ownerDelivery}).Draw(rt, "transport")
		events := rapid.SliceOfN(rapid.SampledFrom([]string{
			"answer", "observe", "restart", "late save", "wrong ID", "unrelated", "overtaken", "missing result", "reconnect",
		}), 4, 18).Draw(rt, "events")
		// Each trace also checks a live or recovered finish and a duplicate
		// after a restart. The first observation must leave every gap open.
		events = append([]string{"missing result", "unrelated", "observe"}, events...)
		events = append(events, "answer", "unrelated", "observe", "late save", "reconnect", "restart", "observe")
		var saved uint64
		var completed time.Time
		ended := false
		for _, event := range events {
			before := store.Puts()
			wasDone := ended
			switch event {
			case "restart":
				c = load()
			case "answer":
				c.TrackScheduledAnswer(ctx, ix, ownerDelivery)
				linked = true
			case "late save":
				host.setItems(prompt)
				_, err := c.ToolScheduleStateSet(ctx, run.MachineID, run.SessionID, stateSetArgs(key, "new"))
				if (err == nil) == ended {
					rt.Fatalf("save after done=%t: %v", ended, err)
				}
				if !ended {
					saved++
				}
			default:
				items := answerItems(at.Add(10 * time.Minute))
				items[0].ClientMsgID = client
				switch event {
				case "wrong ID":
					items[0].ClientMsgID = ownerDelivery + "-other"
				case "unrelated":
					items = other[3:]
				case "missing result":
					items = append(items[:2:2], items[3:]...)
				case "overtaken":
					items = append(items, other[3:]...)
				}
				host.setItems(items...)
				if event == "reconnect" {
					c.ReconcileMachineRuns(ctx, run.MachineID)
				} else {
					c.ReconcileRun(ctx, run.MachineID, run.SessionID)
				}
				ownEnd := event == "observe" || event == "reconnect" || event == "overtaken"
				ended = ended || linked && ownEnd && (draft == "clean" || saved > 0)
			}
			var runs []ScheduleRun
			if ok, err := store.Setting(ctx, RunsKey, &runs); err != nil || !ok || len(runs) != 1 {
				rt.Fatalf("history after %s: %v", event, err)
			}
			got := runs[0]
			phase := assistantwire.ScheduleUnconfirmed
			if ended {
				phase = assistantwire.ScheduleSucceeded
			}
			if got.ID != run.ID || got.OwnerAnswer.Card != ix.ID || got.Phase != phase || got.WaitingAtExit == ended ||
				got.CompletedAt.IsZero() == ended || got.ConclusionRelayed || got.StateClaim.Saved != saved ||
				got.StateClaim.ClosedEmpty != (draft == "clean") || (got.OwnerAnswer.Delivery == ownerDelivery) != linked {
				rt.Fatalf("after %s: phase=%s claim=%+v relay=%q, want %s saved=%d linked=%v", event, got.Phase, got.StateClaim, got.OwnerAnswer.Delivery, phase, saved, linked)
			}
			if wasDone && (store.Puts() != before || !got.CompletedAt.Equal(completed)) || len(host.sendTimes) != 0 || len(host.pushes) != 0 {
				rt.Fatalf("replayed work or receipt after %s", event)
			}
			completed = got.CompletedAt
		}
	})
}
