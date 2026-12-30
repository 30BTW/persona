//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Only a real wait blocks scheduled work. A manager card on a finished relay
// used to skip every round until the card expired (#22136).

// managerCardRun is a scheduled task's own conversation after a quiet round and a supervision relay's turn.
type managerCardRun struct {
	s       *Service
	f       *fakeHub
	d       *fleetDevs
	task    schedule.Task
	stopped proto.Session // the relay turn's stop
}

const relayStatement = "Independent acceptance did not pass. The report went to the owner of the work, who decides whether it is redone."

func newManagerCardRun(t *testing.T) *managerCardRun {
	t.Helper()
	s, f, d := scheduledReplyFleet(t, nil)
	x := newQuietFixture(t, s, f, nil)
	machine, _ := s.fleetMachineByID("server", false)
	sid := x.task.RunSessionID
	f.known[sid] = true // its transcript is there for resume_only
	x.done.Cwd = machine.AssistantCwd()
	working := x.done
	working.Status = proto.StatusWorking
	d.setSessions("server", []proto.Session{working})

	// The scheduled round ends as nothing to report.
	if err := x.callQuiet(t, "Nothing new."); err != nil {
		t.Fatal(err)
	}
	x.end(x.done, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietReply("Nothing new."))
	d.setSessions("server", []proto.Session{x.done})
	run := schedule.ScheduleRun{Kind: "routine", RefID: x.task.ID, Title: x.task.Title, At: time.Now(), Status: schedule.RunOK, MachineID: "server", SessionID: sid}
	run.ID = s.schedule().RecordRun(run)
	call, ok := s.schedule().QuietRunTurn(t.Context(), "server", x.done)
	if !ok {
		t.Fatal("quiet receipt missing")
	}
	s.schedule().RecordQuietRun(run, call, "server", x.done)
	s.schedule().EndRound("server", sid, x.task.ID) // its watcher saw the turn end
	if got := runByID(t, s, run.ID); !got.Quiet || got.Status != schedule.RunOK {
		t.Fatalf("the round did not end quietly: %+v", got)
	}

	// Five minutes later a supervision relay comes into the same conversation, and its turn runs to the end on a
	// statement that names someone else's decision.
	relayAt := x.done.UpdatedAt.Add(5 * time.Minute)
	relay := proto.Item{ID: "u2", Role: "user", Kind: proto.KindText, Text: "The review of the handed-off work came back.",
		Source: &proto.MessageSource{Kind: proto.SourceSupervision}, TS: relayAt}
	stopped := x.done
	stopped.LastText, stopped.Rev, stopped.UpdatedAt = relayStatement, x.done.Rev+2, relayAt.Add(time.Minute)
	f.setItems(relay, quietReply(relayStatement))
	f.setSessions("server", stopped)
	d.setSessions("server", []proto.Session{stopped})
	return &managerCardRun{s: s, f: f, d: d, task: x.task, stopped: stopped}
}

// openWorkCard opens the manager's work card about the relay turn's stop as the live hub's fallback did (kind
// question, tool persona_triage, a day to live, its turn's work entry) and publishes it.
func (r *managerCardRun) openWorkCard(t *testing.T) string {
	t.Helper()
	if !r.s.loadWork(t.Context()) {
		t.Fatal("work not loaded")
	}
	w := r.workState()
	id := r.s.openCard("server", r.stopped, w)
	w.InteractionID = wireids.InteractionID(id)
	r.s.work.mu.Lock()
	r.s.work.entries[[2]string{"server", r.stopped.SessionID}] = &db.SessionWork{MachineID: "server", SessionID: r.stopped.SessionID,
		TurnAt: r.stopped.UpdatedAt, UpdatedAt: w.At, InteractionID: id, Work: w}
	r.s.work.mu.Unlock()
	r.publish(t, id)
	return id
}

// Publish either a review notice or a nonblocking ask through the manager snapshot.
func (r *managerCardRun) openManagerCard(t *testing.T, tool string) string {
	t.Helper()
	if tool == "ask_user" {
		if _, err := r.s.toolAskUser(t.Context(), "server", r.task.RunSessionID, []byte(askLaterArgs)); err != nil {
			t.Fatal(err)
		}
		id := r.s.pendingQuestions()[0].ID
		r.publish(t, id)
		return id
	}
	if tool == workCardTool {
		return r.openWorkCard(t)
	}
	ix := workCard("server", r.stopped, r.workState(), tool+"_card")
	ix.ToolName = tool
	r.s.work.mu.Lock()
	r.s.work.init()
	r.s.work.cards[ix.ID] = ix
	r.s.work.mu.Unlock()
	r.publish(t, ix.ID)
	return ix.ID
}

func (r *managerCardRun) workState() proto.WorkState {
	return proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "conversation_reply", TurnAt: r.stopped.UpdatedAt,
		At: time.Now().UTC(), Line: "Waiting for your reply in the conversation", Questions: []proto.Question{{Question: relayStatement}}}
}

// publish sends the snapshot and waits for card id among the fleet's pending cards (askOnPhone registers it) with its
// announcement done, then for what the session lists started (#25290). The announcement routes the card to the main
// conversation, and that route and the lists publish snapshots that would replace one the test takes after this.
func (r *managerCardRun) publish(t *testing.T, id string) {
	t.Helper()
	r.s.publish(t.Context())
	waitFor(t, "the manager's card among the pending cards", func() bool { return cardAwaited(r.s, id) })
	settleOriginsBackfill(t, r.s)
}

// show has the node list the conversation as row.
func (r *managerCardRun) show(row proto.Session) {
	r.f.setSessions("server", row)
	r.d.setSessions("server", []proto.Session{row})
}

func TestScheduledRoundGoesInPastManagerCardOnRelayTurn(t *testing.T) {
	r := newManagerCardRun(t)
	sid := r.stopped.SessionID
	card := r.openWorkCard(t)
	row := listed(t, r.s, "server", sid)
	if row.State != proto.StateNeedsYou || row.PendingInteractions != 1 {
		t.Fatalf("reproduction: the manager's card leaves the stopped conversation needs_you with one card: %+v", row)
	}

	sends := r.f.sent()
	next, err := runNow(t, r.s, r.task.ID)
	if err != nil {
		t.Fatalf("the next round was skipped for the manager's card on a stopped conversation: %v", err)
	}
	if next.SessionID != sid || r.f.sent() != sends+1 {
		t.Fatalf("the next round did not go into its conversation: %+v, sends %d → %d", next, sends, r.f.sent())
	}
	if p := r.f.lastSend(t); p["session_id"] != sid {
		t.Fatalf("sent elsewhere: %v", p)
	}

	// Its turn starting takes the manager's card down, as any new turn does (workStartedObserved).
	working := r.stopped
	working.Status, working.Rev, working.UpdatedAt = proto.StatusWorking, r.stopped.Rev+1, time.Now()
	r.show(working)
	r.s.TurnStarted(t.Context(), SessionRef{MachineID: "server", SessionID: sid})
	if len(r.s.workCards()) != 0 {
		t.Fatalf("the round's turn did not take the manager's card down: %+v", r.s.workCards())
	}
	waitFor(t, "the withdrawn card to leave the pending cards", func() bool { _, up := r.s.pendingIx(card); return !up })
	t.Logf("before: state=%s pending=%d; next round went into %s; card %s withdrawn", row.State, row.PendingInteractions, next.SessionID, card)
}

// What the busy skip is for still holds beside the manager's card: a conversation still on a turn, stopped on a
// terminal dialog, or waiting on a question it asked itself is skipped, and nothing is typed into it.
func TestScheduledRoundStillSkipsAConversationThatWaits(t *testing.T) {
	cases := []struct {
		name string
		wait func(ctx context.Context, t *testing.T, r *managerCardRun)
	}{
		{"still on a turn", func(_ context.Context, _ *testing.T, r *managerCardRun) {
			row := r.stopped
			row.Status = proto.StatusWorking
			r.show(row)
		}},
		{"a terminal dialog", func(_ context.Context, _ *testing.T, r *managerCardRun) {
			row := r.stopped
			row.Status = proto.StatusBlocked
			r.show(row)
		}},
		{"its own question", func(ctx context.Context, t *testing.T, r *managerCardRun) { r.waitingQuestion(t, ctx) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newManagerCardRun(t)
			r.openWorkCard(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.wait(ctx, t, r)
			sends := r.f.sent()
			if _, err := runNow(t, r.s, r.task.ID); !errors.Is(err, schedule.ErrTaskBusy) {
				t.Fatalf("err = %v, want the round skipped as busy", err)
			}
			if r.f.sent() != sends {
				t.Fatal("something was typed into a conversation that waits")
			}
		})
	}
}

// A nonblocking card may mask queued owner input but must not unblock it.
func TestSessionBusyLeavesOutOnlyManagerCards(t *testing.T) {
	for _, tool := range []string{workCardTool, toolLoopCardTool, sessionReviewTool, "ask_user"} {
		t.Run(tool, func(t *testing.T) {
			r := newManagerCardRun(t)
			sid := r.stopped.SessionID
			r.openManagerCard(t, tool)
			if row := listed(t, r.s, "server", sid); row.State != proto.StateNeedsYou || row.PendingInteractions != 1 {
				t.Fatalf("the card leaves the conversation needs_you with one card: %+v", row)
			}
			if r.s.schedule().SessionBusy(t.Context(), "server", sid) {
				t.Fatal("busy for the manager's card alone")
			}
			// The owner's message waits for its receipt; the snapshot carries the cards on as they are.
			r.s.fleetTakeSnapshot(Snapshot{Sessions: []SessionView{{MachineID: "server", SessionID: sid,
				Undelivered: []proto.UndeliveredMessage{{ID: "m1", Text: "Redo it.", At: time.Now(), State: proto.UndeliveredWaiting, Reason: proto.UndeliveredAwaitingReceipt}}}},
				Interactions: append(r.s.workCards(), r.s.pendingQuestions()...)})
			if row := listed(t, r.s, "server", sid); row.State != proto.StateNeedsYou || row.PendingInteractions != 1 {
				t.Fatalf("still needs_you with the card: %+v", row)
			}
			if !r.s.schedule().SessionBusy(t.Context(), "server", sid) {
				t.Fatal("not busy while the owner's message has not gone in")
			}
		})
	}
}

// Neither reviews nor async asks should close a running turn's state draft.
func TestTurnWatchGoesOnPastManagerCards(t *testing.T) {
	r := newManagerCardRun(t)
	r.s.schedule().SetTurnPoll(10 * time.Millisecond)
	sid := r.stopped.SessionID
	r.openManagerCard(t, sessionReviewTool)
	card := r.openManagerCard(t, "ask_user")
	working := r.stopped
	working.Status, working.Rev, working.UpdatedAt = proto.StatusWorking, r.stopped.Rev+1, time.Now()
	r.show(working)
	type watched struct{ ended, ran bool }
	out := make(chan watched, 1)
	go func() {
		ended, ran := r.s.schedule().WaitTurnEnd(t.Context(), "server", sid)
		out <- watched{ended, ran}
	}()
	select {
	case w := <-out:
		t.Fatalf("the watch ended while the round's turn ran beside the manager's card: %+v", w)
	case <-time.After(200 * time.Millisecond):
	}
	done := working
	done.Status, done.Rev, done.UpdatedAt = proto.StatusDone, working.Rev+1, working.UpdatedAt.Add(time.Minute)
	r.show(done)
	select {
	case w := <-out:
		if !w.ended || !w.ran {
			t.Fatalf("the round's turn ended: %+v", w)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the watch did not see the round's turn end")
	}

	if _, up := r.s.pendingIx(card); !up || r.s.schedule().SessionBusy(t.Context(), "server", sid) {
		t.Fatal("the question must outlive the turn without blocking the next")
	}
	// Control: the conversation's own question while its turn runs ends the watch (waiting on the user).
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.waitingQuestion(t, ctx)
	working.Rev, working.UpdatedAt = done.Rev+1, done.UpdatedAt.Add(time.Minute)
	r.show(working)
	wctx, wcancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer wcancel()
	if ended, _ := r.s.schedule().WaitTurnEnd(wctx, "server", sid); !ended {
		t.Fatal("the conversation's own question did not end the watch")
	}
}

func (r *managerCardRun) waitingQuestion(t *testing.T, ctx context.Context) {
	ended := make(chan struct{})
	ix := proto.Interaction{ID: "own-question", MachineID: "server", SessionID: r.stopped.SessionID, Kind: proto.IxQuestion,
		ToolName: "AskUserQuestion", Questions: []proto.Question{{Question: "Redo the work now?"}}, ExpiresAt: time.Now().Add(time.Minute)}
	go func() {
		defer close(ended)
		_, _ = r.s.waitInteraction(ctx, ix)
	}()
	t.Cleanup(func() { <-ended })
	waitFor(t, "the conversation's own question", func() bool { _, ok := r.s.pendingIx(ix.ID); return ok })
	r.s.publish(t.Context())
}
