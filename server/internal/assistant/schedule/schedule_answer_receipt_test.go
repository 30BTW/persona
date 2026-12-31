package schedule

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const ownerDelivery = "relay-00112233445566778899aabb"

func answerItems(at time.Time) []proto.Item {
	src := &proto.MessageSource{Kind: proto.SourceNotice, OwnerSubscribed: true}
	return []proto.Item{
		{ID: "answer", Seq: 4, Role: "user", Kind: proto.KindText, Text: prompts.RelayMessageText("Continue", src, ownerDelivery), TS: at},
		{ID: "call", Seq: 5, Role: "assistant", Kind: proto.KindToolUse, ToolName: "write_record", ToolUseID: "write", TS: at.Add(time.Second)},
		{ID: "result", Seq: 6, Role: "user", Kind: proto.KindToolResult, ToolUseID: "write", Text: `{"id":"row-1","version":1}`, TS: at.Add(2 * time.Second)},
		{ID: "final", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "The record is saved.", TS: at.Add(3 * time.Second)},
		{ID: "end", Seq: 8, Role: "system", Kind: TurnDurationKind, TurnDuration: &proto.TurnDuration{UserItemID: "answer"}, TS: at.Add(4 * time.Second)},
	}
}

// Exercise the actual watcher, late state write, observation on turn end and
// reconstruction from the durable task and run documents.
func TestScheduledOwnerAnswerReceipt(t *testing.T) {
	for _, path := range []string{"wait", "nonblocking", "restart", "fast answer", "late state", "logical conversation", "unchanged"} {
		t.Run(path, func(t *testing.T) {
			lateBubble(t, func(t *testing.T, ctx context.Context) {
				r := newLateRun(t, ctx, time.Now().UTC())
				r.start()
				r.c.noteRunRound("mac", lateChat, r.task.ID, "", r.run.ID, r.run.At)
				advance(time.Minute)
				ix := proto.Interaction{ID: "card", Kind: proto.IxQuestion, ToolName: "ask_user", DecisionClass: proto.DecisionOutward,
					Resumable: true, MachineID: "mac", SessionID: lateChat, CreatedAt: time.Now().UTC()}
				if path == "logical conversation" {
					wrapped := r.prompt
					wrapped.ClientMsgID = proto.SegmentOnceIDPrefix + "sched-other"
					r.host.setItems(wrapped)
					r.c.TrackScheduledQuestion(ctx, ix)
					if r.record().OwnerAnswer.Card != "" {
						t.Fatal("another dispatch claimed the card")
					}
					wrapped.ClientMsgID = proto.SegmentOnceIDPrefix + scheduledrun.DispatchOnceID(r.task.ID, r.run.Due, r.run.Of)
					wrapped.Source = TaskMessageSource(r.task)
					r.prompt = wrapped
					r.host.setItems(wrapped)
					if id, _ := r.c.QuestionCheckRun(ctx, "mac", lateChat); id != "" {
						t.Fatal("receipt binding changed report authorization")
					}
				}
				r.c.TrackScheduledQuestion(ctx, ix)
				r.c.TrackScheduledQuestion(ctx, ix)
				if path == "late state" {
					// A missing draft must still need a late save. A normally closed
					// draft with nothing staged is covered separately.
					r.c.takeTaskStateDraft(r.key)
				} else if path != "unchanged" {
					if _, err := r.set(lateChat, "cursor-1"); err != nil {
						t.Fatal(err)
					}
				}
				first := []proto.Item{r.prompt,
					{ID: "question", Seq: 2, Kind: proto.KindText, Role: "assistant", Text: "Continue?", TS: time.Now()},
					{ID: "stop", Seq: 3, Kind: TurnDurationKind, Role: "system", TurnDuration: &proto.TurnDuration{UserItemID: r.prompt.ID}, TS: time.Now()}}
				r.host.setItems(first...)
				done := func(s *proto.Session) {
					s.Status, s.State, s.PendingInteractions = proto.StatusDone, proto.StateIdle, 0
				}
				r.setSession(done)
				if path == "fast answer" {
					r.c.TrackScheduledAnswer(ctx, ix, ownerDelivery)
					r.host.setItems(answerItems(time.Now())...)
				} else if path != "nonblocking" {
					r.setSession(func(s *proto.Session) {
						s.Status, s.State, s.PendingInteractions = proto.StatusBlocked, proto.StateNeedsYou, 1
					})
				}
				advance(5 * time.Minute)
				if _, live := r.c.LiveRound("mac", lateChat, time.Now()); live || r.drafts() != 0 {
					t.Fatal("the card kept the live round or draft")
				}
				if path != "fast answer" {
					r.setSession(done)
					r.c.ReconcileRun(ctx, "mac", lateChat)
					r.c.ReconcileMachineRuns(ctx, "mac")
					got := r.record()
					if !got.WaitingAtExit || got.Phase != assistantwire.ScheduleUnconfirmed || got.OwnerAnswer.Card != ix.ID || got.OwnerAnswer.Ambiguous {
						t.Fatalf("question alone: wait=%v phase=%s binding=%+v", got.WaitingAtExit, got.Phase, got.OwnerAnswer)
					}
					advance(35 * time.Minute)
					restart := func() {
						r.c = NewWithFeatures(r.host, nil, nil, r.host.PushRoutine, fakeWaits{}.wired(), WithTestPorts())
					}
					if path == "restart" || path == "unchanged" {
						restart()
					}
					stale := ix
					stale.CreatedAt = stale.CreatedAt.Add(-time.Second)
					r.c.TrackScheduledAnswer(ctx, stale, "other")
					r.c.TrackScheduledAnswer(ctx, ix, ownerDelivery)
					r.c.TrackScheduledAnswer(ctx, ix, "replacement")
					turn := answerItems(time.Now().Add(-time.Minute))
					if path == "logical conversation" {
						turn[0].ClientMsgID = proto.SegmentOnceIDPrefix + ownerDelivery
						turn[0].Injected = &proto.Injected{Kind: proto.InjectedSystem, State: "ask_answered"}
					}
					r.host.setItems(append(first, turn...)...)
					if path == "late state" {
						r.c.ReconcileRun(ctx, "mac", lateChat)
						if r.record().Phase != assistantwire.ScheduleUnconfirmed {
							t.Fatal("missing state claim accepted")
						}
						r.mustSaveLate("cursor-1")
					}
					if path == "restart" {
						r.base.SetSessions("mac")
						r.c.ReconcileMachineRuns(ctx, "mac")
						if r.record().Phase != assistantwire.ScheduleUnconfirmed {
							t.Fatal("unreadable session accepted")
						}
						restart()
						r.setSession(done)
						r.c.ReconcileMachineRuns(ctx, "mac")
					} else {
						r.c.ReconcileRun(ctx, "mac", lateChat)
					}
				}
				wantSaved, wantRevision := uint64(2), uint64(2)
				if path == "unchanged" {
					wantSaved, wantRevision = 0, 1
				}
				got := r.record()
				if got.Phase != assistantwire.ScheduleSucceeded || got.WaitingAtExit || got.ConclusionRelayed || got.OwnerAnswer.Delivery != ownerDelivery || got.CompletedAt.IsZero() || got.StateClaim.Saved != wantSaved {
					t.Fatalf("settlement: phase=%s wait=%v relayed=%v saved=%d binding=%+v", got.Phase, got.WaitingAtExit, got.ConclusionRelayed, got.StateClaim.Saved, got.OwnerAnswer)
				}
				n := len(r.base.Events())
				r.c.ReconcileRun(ctx, "mac", lateChat)
				r.c.ReconcileMachineRuns(ctx, "mac")
				if len(r.base.Events()) != n || len(r.host.sendTimes) != 0 || len(r.host.pushList()) != 0 || r.stored().Revision != wantRevision {
					t.Fatal("duplicate receipt replayed a side effect")
				}
				var saved []ScheduleRun
				if ok, err := r.host.Store().Setting(ctx, RunsKey, &saved); err != nil || !ok || len(saved) != 1 || saved[0].ID != r.run.ID || saved[0].Phase != got.Phase {
					t.Fatal("original run was not settled in the store")
				}
				raw, err := json.Marshal(historyResponse(saved))
				if err != nil || strings.Contains(string(raw), "owner_answer") || strings.Contains(string(raw), ownerDelivery) || strings.Contains(string(raw), "closed_empty") {
					t.Fatal("private receipt exposed in run history")
				}
			})
		})
	}
}

func TestScheduledOwnerAnswerEvidence(t *testing.T) {
	for _, tc := range []string{
		"direct", "direct envelope", "wrong direct", "wrong source", "wrong embedded ID", "protected paste",
		"uncommitted late write", "unbound close", "no action after close",
		"current", "native prior", "reply only runtime", "wrong end", "wrong relay", "owner paste",
		"later question", "other session", "refusal", "denied", "interrupted", "read only", "orphan result",
		"exit only", "empty command", "negative receipt", "structured error", "no tool", "duplicate result", "missing credentials", "missing receipt", "stale", "offline",
		"deleted task", "newer task", "cancelled", "ambiguous", "waiting", "duplicate input", "old input",
		"model error", "partial", "fallback", "withdrawn", "closed card", "different segment", "mismatched logical relay",
	} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			at := time.Now().UTC().Add(-time.Hour)
			run, first := priorRunFixture(at)
			run.WaitingAtExit = true
			run.Status, run.Error = RunOK, ""
			run.StateClaim = runStateClaim{Bound: true, Saved: 1}
			run.OwnerAnswer = ownerAnswerReceipt{Card: "question", Asked: at.Add(time.Minute), Delivery: ownerDelivery}
			items := answerItems(at.Add(10 * time.Minute))
			sess := proto.Session{SessionID: run.SessionID, Assistant: true, Status: proto.StatusDone, State: proto.StateIdle}
			task := Task{ID: run.RefID, LastPhase: run.Phase, LastRun: at, Repeat: RepeatInterval, StateNote: &TaskStateNote{Revision: 1}}
			want := assistantwire.ScheduleUnconfirmed
			switch tc {
			case "direct", "direct envelope", "wrong direct", "wrong source", "wrong embedded ID", "protected paste":
				items[0].ClientMsgID = ownerDelivery
				items[0].Source = &proto.MessageSource{Kind: proto.SourceNotice, OwnerSubscribed: true}
				switch tc {
				case "direct":
					want = assistantwire.ScheduleSucceeded
				case "direct envelope":
					items[0].Source = nil
					want = assistantwire.ScheduleSucceeded
				case "wrong direct":
					items[0].ClientMsgID = "relay-other"
				case "wrong source":
					items[0].Source.Kind = proto.SourceSupervision
				case "wrong embedded ID":
					items[0].Text = prompts.RelayMessageText("Continue", items[0].Source, "relay-other")
				case "protected paste":
					items[0].Text = prompts.ProtectUserMessage(items[0].Text)
				}
			case "uncommitted late write":
				run.StateClaim = runStateClaim{Bound: true, ClosedEmpty: true}
				items[1].ToolName = "schedule_state_set"
			case "unbound close":
				run.StateClaim = runStateClaim{ClosedEmpty: true}
			case "no action after close":
				run.StateClaim = runStateClaim{Bound: true, ClosedEmpty: true}
				items = append(items[:1], items[3:]...)
			case "current":
				want = assistantwire.ScheduleSucceeded
			case "native prior", "newer task":
				items = append(items, first[3:]...)
				sess.Status, sess.State = proto.StatusWorking, proto.StateWorking
				want = assistantwire.ScheduleSucceeded
				if tc == "newer task" {
					task.LastRun, task.LastPhase = at.Add(30*time.Minute), assistantwire.ScheduleRunning
				}
			case "reply only runtime":
				items = items[:4]
				sess.Agent = "antigravity"
				items[0].ClientMsgID = proto.SegmentOnceIDPrefix + ownerDelivery
				want = assistantwire.ScheduleSucceeded
			case "wrong end":
				items[4].TurnDuration.UserItemID = "somewhere-else"
			case "wrong relay":
				run.OwnerAnswer.Delivery = "different"
			case "withdrawn":
				items[0].Withdrawn = true
			case "closed card":
				items[0].Text = prompts.RelayMessageText("Closed", &proto.MessageSource{Kind: proto.SourceNotice}, ownerDelivery)
			case "different segment":
				items[2].ID = "segment:another:result"
			case "mismatched logical relay":
				items[0].ClientMsgID = proto.SegmentOnceIDPrefix + "relay-another"
			case "owner paste":
				items[0].ClientMsgID = "from-client"
			case "later question":
				items[1].ToolName = "mcp__persona__ask_user"
			case "other session":
				run.SessionID = "another"
			case "refusal":
				items[3].ModelRefusal = &proto.ModelRefusal{Subtype: "refusal"}
			case "denied":
				items[2].Outcome = &proto.ToolOutcome{Status: proto.OutcomeDenied}
			case "interrupted":
				sess.Status = proto.StatusInterrupted
			case "read only":
				items[1].ToolName = "Read"
			case "orphan result":
				items[2].ToolUseID = "other"
			case "exit only":
				items[1].ToolName = "Bash"
				items[2].Text = ""
				items[2].Outcome = &proto.ToolOutcome{Status: proto.OutcomeOK, ExitCode: new(int)}
			case "empty command":
				items[1].ToolName = "exec_command"
				items[2].Text = "Chunk ID: abc\nWall time: 1 seconds\nProcess exited with code 0\nOutput:\n"
			case "negative receipt":
				items[2].Text = `{"success":false}`
			case "structured error":
				items[2].Text = `{"error":{"code":"credentials_missing"}}`
			case "no tool":
				items = append(items[:1], items[3:]...)
			case "duplicate result":
				items = append(items[:3:3], items[2:]...)
			case "missing credentials":
				items[2].IsError = true
				items[2].Text = "Sign in first."
			case "missing receipt":
				run.OwnerAnswer.Delivery = ""
			case "stale":
				run.At = at.Add(-doneKeep)
			case "offline":
				sess.Status = proto.StatusOffline
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "ambiguous":
				run.OwnerAnswer.Ambiguous = true
			case "waiting":
				sess.State = proto.StateNeedsYou
			case "duplicate input":
				items = append(items, items...)
			case "old input":
				items[0].TS = at
			case "model error":
				sess.TurnError = "model_not_found"
				want = assistantwire.ScheduleFailed
			}
			c, h, b := newTransientHarness(t, "job", ctx, sess)
			c.sched.Runs = []ScheduleRun{run}
			if tc != "deleted task" {
				c.sched.Tasks = []Task{task}
			}
			if tc == "partial" || tc == "fallback" {
				c.host = &answerHistoryHost{h, tc}
			}
			h.setItems(items...)
			var wg sync.WaitGroup
			for range 2 {
				wg.Go(func() { c.ReconcileRun(ctx, "mac", "chat-1") })
			}
			wg.Wait()
			if got := c.sched.Runs[0]; got.Phase != want || got.ConclusionRelayed || got.ID != run.ID {
				t.Fatalf("phase=%s want %s, relayed=%t", got.Phase, want, got.ConclusionRelayed)
			}
			if tc == "newer task" && c.sched.Tasks[0].LastPhase != task.LastPhase {
				t.Fatal("overwrote the new run")
			}
			if len(h.sendTimes) > 0 || len(h.pushes) > 0 || len(b.Events()) > 1 {
				t.Fatal("replayed a side effect")
			}
		})
	}
}

type answerHistoryHost struct {
	*transientTestHost
	marker string
}

func (h *answerHistoryHost) Call(ctx context.Context, machine, method string, params, out any) error {
	if method == assistantwire.DeviceSessionItems && params.(map[string]any)["turns"] == TaskStateTurns {
		raw, _ := json.Marshal(map[string]any{"items": h.items, h.marker: true})
		return json.Unmarshal(raw, out)
	}
	return h.transientTestHost.Call(ctx, machine, method, params, out)
}
