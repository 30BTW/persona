package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const unjudgedReviewTurnKey = "unjudged-before-review"
const unjudgedReviewTurnAnswer = "The fix is complete and the tests pass."
const reviewTurnLedgerKey = "assistant.task_turns"

var reviewTurnJudgments = []struct{ verdict, reply string }{
	{"done", `{"verdict":"done","reason":"all criteria verified"}`},
	{"not_done", `{"verdict":"not_done","reason":"one criterion is still unmet"}`},
}

type reviewTurnFixture struct {
	hub      *rrHub
	database *db.DB
	todoID   string
	worker   proto.Session
	baseline reviewRoundStart
}

func setupReviewTurn(t *testing.T, judgeReply string) reviewTurnFixture {
	t.Helper()
	database := openIsolatedManagerDB(t)
	if err := database.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server", "main": "main0001", "done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newRRHub(t, judgeReply)
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	const workerID = "01a27900-review-worker"
	now := time.Now().UTC()
	worker := rr5Codex(workerID, "box", "Codex worker", proto.StatusIdle, proto.StateIdle, now, 10)
	worker.StartedByPersona = true // task dispatch to this desktop session already belongs to Persona (#36086)
	hub.setSessions("box", worker)
	hub.setItems(workerID, closedCodexItems(now, "turn-1", "Round 1 done.")...)
	s := rr5Restart(t, hub, database, true)
	if out, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": workerID, "text": "Fix the bug",
		"task": map[string]any{"title": "Fix bug", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send: %v (%s)", err, out)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	var list struct{ Todos []staleTodoDetail }
	if code != http.StatusOK || json.Unmarshal(body, &list) != nil || len(list.Todos) != 1 {
		t.Fatalf("expected one to-do after agent_send, got HTTP %d: %s", code, body)
	}
	todoID := list.Todos[0].ID
	roundStored(t, database, todoID, time.Time{}, workerID)
	s.Close()
	rr5BackdateLedger(t, database)
	endAt := time.Now().UTC()
	worker.Status, worker.State, worker.UpdatedAt, worker.Rev = proto.StatusWorking, proto.StateWorking, endAt, 20
	// The transcript closed while the manager was down. Inventory still advertises the previous working state.
	hub.setSessions("box", worker)
	hub.setItems(workerID, closedCodexItems(endAt, unjudgedReviewTurnKey, unjudgedReviewTurnAnswer)...)
	return reviewTurnFixture{hub, database, todoID, worker, readReviewRoundStart(t, database, todoID, workerID)}
}

type reviewRoundStart struct {
	Session string    `json:"session"`
	End     string    `json:"end"`
	At      time.Time `json:"at"`
}

func readReviewRoundStart(t *testing.T, database *db.DB, todoID, workerID string) reviewRoundStart {
	t.Helper()
	var rounds map[string]struct {
		Links []reviewRoundStart `json:"links"`
	}
	if _, err := database.Setting(t.Context(), roundbind.RoundBasesKey, &rounds); err != nil {
		t.Fatal(err)
	}
	for _, start := range rounds[todoID].Links {
		if start.Session == workerID {
			return start
		}
	}
	return reviewRoundStart{}
}

func (f reviewTurnFixture) supervision(t *testing.T) db.TodoSupervisionRow {
	t.Helper()
	rows, err := f.database.ListTodoSupervision(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.TodoID == f.todoID {
			return row
		}
	}
	t.Fatalf("no supervision row for %s", f.todoID)
	return db.TodoSupervisionRow{}
}

func (f reviewTurnFixture) putReviews(t *testing.T, state string, reviews ...assistant.TaskReview) {
	t.Helper()
	row := f.supervision(t)
	var err error
	row.Reviews, err = json.Marshal(reviews)
	if err != nil {
		t.Fatal(err)
	}
	row.State, row.UpdatedAt = state, reviews[len(reviews)-1].At
	if err := f.database.PutTodoSupervision(t.Context(), row); err != nil {
		t.Fatal(err)
	}
}

func (f reviewTurnFixture) reviews(t *testing.T) []assistant.TaskReview {
	t.Helper()
	var reviews []assistant.TaskReview
	if err := json.Unmarshal(f.supervision(t).Reviews, &reviews); err != nil {
		t.Fatal(err)
	}
	return reviews
}

func (f reviewTurnFixture) checkReview(t *testing.T, by, verdict string, count int, opensRound bool) assistant.TaskReview {
	t.Helper()
	reviews := f.reviews(t)
	if len(reviews) != count {
		t.Fatalf("want %d reviews, got %+v", count, reviews)
	}
	review := reviews[count-1]
	if review.By != by || review.Verdict != verdict || !review.At.After(f.worker.UpdatedAt) {
		t.Fatalf("want latest %q review by %q after the turn ended at %v, got %+v", verdict, by, f.worker.UpdatedAt, review)
	}
	got := readReviewRoundStart(t, f.database, f.todoID, f.worker.SessionID)
	if opensRound {
		if got.End != unjudgedReviewTurnKey || got.At.Before(review.At) {
			t.Fatalf("explicit review did not record the earlier turn as its round start: %+v", got)
		}
	} else if got.End != f.baseline.End || !got.At.Equal(f.baseline.At) || got.End == unjudgedReviewTurnKey {
		t.Fatalf("automatic review changed the round start from %+v to %+v", f.baseline, got)
	}
	return review
}

func (f reviewTurnFixture) updateLedger(t *testing.T, update func(map[string]any)) {
	t.Helper()
	var ledger map[string]any
	if _, err := f.database.Setting(t.Context(), reviewTurnLedgerKey, &ledger); err != nil {
		t.Fatal(err)
	}
	update(ledger)
	if err := f.database.PutSetting(t.Context(), reviewTurnLedgerKey, ledger); err != nil {
		t.Fatal(err)
	}
}

func (f reviewTurnFixture) putUnjudgedTurn(t *testing.T) {
	t.Helper()
	// The previous manager saved the completed turn's receipt and stopped before judging it.
	f.updateLedger(t, func(ledger map[string]any) {
		ledger["turns"] = map[string]any{f.todoID: map[string]any{
			"machine": f.worker.MachineID, "session": f.worker.SessionID, "key": unjudgedReviewTurnKey,
			"state": "done", "rev": f.worker.Rev, "seen": f.worker.UpdatedAt, "work": f.worker.UpdatedAt,
			"at": time.Now().UTC(), "receipt": true, "recovered_end_at": f.worker.UpdatedAt,
		}}
	})
}

func (f reviewTurnFixture) recover(t *testing.T, wantVerdict, wantSupervision string) {
	t.Helper()
	f.worker.Status, f.worker.State, f.worker.Rev = proto.StatusDone, proto.StateUnread, 21
	f.hub.setSessions("box", f.worker)
	var agentTurnWake atomic.Bool
	logf := safeTestLogf(t)
	s := rr5RestartWithLog(t, f.hub, f.database, true, func(format string, args ...any) {
		if format == "task %s: agent turn while the owner decides: supervisor told" && len(args) == 1 && args[0] == f.todoID {
			agentTurnWake.Store(true)
		}
		logf(format, args...)
	})
	type turn struct {
		Key, State     string
		RecoveredEndAt time.Time `json:"recovered_end_at"`
		Judged         *struct {
			Err, Skip string
			At        time.Time
			Check     struct{ Verdict string }
		}
	}
	wantState := "done"
	if wantVerdict == "" {
		wantState = "before"
	}
	var recovered turn
	ok := runLoopFor(t, s, 8*time.Second, func() bool {
		var ledger struct{ Turns map[string]turn }
		if _, err := f.database.Setting(t.Context(), reviewTurnLedgerKey, &ledger); err != nil {
			t.Fatal(err)
		}
		recovered = ledger.Turns[f.todoID]
		return recovered.Key == unjudgedReviewTurnKey && (recovered.State == "before" || recovered.Judged != nil &&
			(recovered.Judged.Err != "" || recovered.Judged.Skip != "" || f.supervision(t).State == wantSupervision))
	})
	s.Close()
	if state := f.supervision(t).State; state != wantSupervision {
		t.Fatalf("supervision after recovery = %q, want %q (turn %+v)", state, wantSupervision, recovered)
	}
	if !ok || recovered.State != wantState {
		t.Fatalf("patrol recorded turn %+v, want %q for %q", recovered, wantState, unjudgedReviewTurnKey)
	}
	if wantState == "before" {
		if calls := f.hub.judgeCalls.Load(); calls != 0 || recovered.Judged != nil {
			t.Fatalf("patrol judged a turn before the explicit review: calls=%d, entry=%+v", calls, recovered)
		}
		return
	}
	if calls := f.hub.judgeCalls.Load(); calls != 1 || recovered.Judged == nil || recovered.Judged.Err != "" || recovered.Judged.Skip != "" || recovered.Judged.Check.Verdict != wantVerdict ||
		!strings.Contains(lastJudgeBody(f.hub), unjudgedReviewTurnAnswer) {
		t.Fatalf("patrol did not judge the recovered answer as %q: calls=%d, judgment=%+v", wantVerdict, calls, recovered.Judged)
	}
	if !recovered.RecoveredEndAt.Equal(f.worker.UpdatedAt) {
		t.Fatalf("recovered turn ended at %v, want transcript end %v", recovered.RecoveredEndAt, f.worker.UpdatedAt)
	}
	if wantSupervision == "needs_user" && agentTurnWake.Load() {
		t.Fatal("the pre-review turn woke the supervisor while the owner decides")
	}
	if start := readReviewRoundStart(t, f.database, f.todoID, f.worker.SessionID); start.End == unjudgedReviewTurnKey && start.At.Before(recovered.Judged.At) {
		t.Fatalf("recovered turn became a round start before judgment: start=%+v judgment=%v", start, recovered.Judged.At)
	}
}

func TestPatrolRecoversTurnsAfterAutomaticReviews(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	for _, judge := range reviewTurnJudgments {
		t.Run(judge.verdict, func(t *testing.T) {
			for _, tc := range []struct{ by, verdict string }{
				{"closeout", "parked"}, {"system", "timed_out"}, {"todo_wait", "parked"},
			} {
				t.Run(tc.by, func(t *testing.T) {
					f := setupReviewTurn(t, judge.reply)
					// Restore the durable review as a restarted manager reads it. A todo_wait writer requires no links,
					// so that case represents a historical wait on the now-linked task.
					review := assistant.TaskReview{At: f.worker.UpdatedAt.Add(time.Microsecond), By: tc.by, Verdict: tc.verdict}
					if tc.verdict == "parked" {
						review.Until = review.At.Add(time.Hour)
						review.WaitingOn, review.Reason = "external_event", "Waiting for upstream deploy"
					}
					f.putReviews(t, tc.verdict, review)
					f.checkReview(t, tc.by, tc.verdict, 1, false)
					want := tc.verdict
					if judge.verdict == "done" {
						want = "pending_review"
					} else if tc.by == "todo_wait" {
						want = "" // A linked agent ends an undispatched to-do wait during reconciliation.
					}
					f.recover(t, judge.verdict, want)
					if want == "parked" {
						reviews := f.reviews(t)
						if got := reviews[len(reviews)-1]; !got.Until.Equal(review.Until) || !got.ParkEndedAt.IsZero() {
							t.Fatalf("recovery changed the active park: %+v", got)
						}
					}
				})
			}

			t.Run("outward promise", func(t *testing.T) {
				f := setupReviewTurn(t, judge.reply)
				due := f.worker.UpdatedAt.Add(-48 * time.Hour)
				if err := f.database.PutSetting(t.Context(), "assistant.outbound_commitments", []map[string]any{{
					"reply":   map[string]any{"id": "reply-1", "todo_id": f.todoID, "url": "https://example.com/update", "text": "I will send the update."},
					"promise": true, "sent_at": due.Add(-time.Hour), "due_at": due,
				}}); err != nil {
					t.Fatal(err)
				}
				s := rr5Restart(t, f.hub, f.database, true)
				if !runLoopFor(t, s, 8*time.Second, func() bool { return f.supervision(t).State == "needs_user" }) {
					t.Fatal("patrol did not escalate the overdue commitment")
				}
				s.Close()
				f.checkReview(t, "", "needs_user", 1, false)
				f.recover(t, judge.verdict, "needs_user")
			})
		})
	}
}

func TestPatrolPreservesPendingTimeoutAndLaterCloseDeclines(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	judge := reviewTurnJudgments[1]
	for _, tc := range []struct {
		name   string
		offset time.Duration
		keep   bool
	}{
		{name: "decline before end", offset: -time.Microsecond},
		{name: "decline at end", keep: true},
		{name: "decline after end", offset: time.Microsecond, keep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupReviewTurn(t, judge.reply)
			row := f.supervision(t)
			row.State, row.UpdatedAt = "timeout_closing", f.worker.UpdatedAt.Add(time.Microsecond)
			row.Reviews = json.RawMessage(`[]`)
			if err := f.database.PutTodoSupervision(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			declinedAt := f.worker.UpdatedAt.Add(tc.offset)
			f.updateLedger(t, func(ledger map[string]any) {
				ledger["close_declines"] = map[string]time.Time{f.todoID: declinedAt}
			})

			f.recover(t, judge.verdict, "timeout_closing")

			var ledger struct {
				CloseDeclines map[string]time.Time `json:"close_declines"`
			}
			if _, err := f.database.Setting(t.Context(), reviewTurnLedgerKey, &ledger); err != nil {
				t.Fatal(err)
			}
			got, kept := ledger.CloseDeclines[f.todoID]
			if kept != tc.keep || kept && !got.Equal(declinedAt) {
				t.Fatalf("close decline recorded at %v: got %v (kept %t), want kept %t", declinedAt, got, kept, tc.keep)
			}
		})
	}
}

func TestPatrolJudgesTurnAfterItsOwnerWaitWasSaved(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	const reason = "The owner must approve the scope."
	f := setupReviewTurn(t, `{"verdict":"needs_user","reason":"`+reason+`"}`)
	f.putUnjudgedTurn(t)
	row := f.supervision(t)
	wait := assistant.OwnerWait{Work: f.worker.UpdatedAt, At: f.worker.UpdatedAt.Add(time.Microsecond), Reason: reason}
	raw, err := json.Marshal(wait)
	if err != nil {
		t.Fatal(err)
	}
	row.Waits, row.UpdatedAt = raw, wait.At
	if err := f.database.PutTodoSupervision(t.Context(), row); err != nil {
		t.Fatal(err)
	}

	f.recover(t, "needs_user", row.State)
}

func TestRecoveredOwnerWaitKeepsAutomaticHold(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	const reason = "The owner must approve the scope."
	for _, tc := range []struct{ by, state string }{{"closeout", "parked"}, {"system", "timed_out"}} {
		t.Run(tc.by, func(t *testing.T) {
			f := setupReviewTurn(t, `{"verdict":"needs_user","reason":"`+reason+`"}`)
			review := assistant.TaskReview{At: f.worker.UpdatedAt.Add(time.Microsecond), By: tc.by, Verdict: tc.state}
			if tc.state == "parked" {
				review.Until = review.At.Add(time.Hour)
				review.WaitingOn, review.Reason = "external_event", "Waiting for upstream deploy"
			}
			f.putReviews(t, tc.state, review)
			f.recover(t, "needs_user", tc.state)
			var wait assistant.OwnerWait
			if err := json.Unmarshal(f.supervision(t).Waits, &wait); err != nil || wait.Reason != reason {
				t.Fatalf("owner wait was not recorded: %+v, %v", wait, err)
			}
		})
	}
}

func TestSupervisorParkStillSupersedesAnEarlierTurn(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	t.Run("unseen turn", func(t *testing.T) { checkSupervisorParkSupersedesTurn(t, false) })
	t.Run("recovered turn with unfinished judgment", func(t *testing.T) { checkSupervisorParkSupersedesTurn(t, true) })
}

func checkSupervisorParkSupersedesTurn(t *testing.T, recovered bool) {
	t.Helper()
	f := setupReviewTurn(t, reviewTurnJudgments[0].reply)
	if recovered {
		f.putUnjudgedTurn(t)
	}
	stopped := f.worker
	stopped.Status, stopped.State = proto.StatusDone, proto.StateUnread
	f.hub.setSessions("box", stopped)
	s := rr5Restart(t, f.hub, f.database, true)
	if out, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
		"todo_id": f.todoID, "verdict": "parked", "until": "2h", "reason": "Waiting for upstream deploy", "waiting_on": "external_event",
		"note": "outward-promise: wait for the upstream deploy",
		"evidence": map[string]any{"kind": "external_event", "target": "Upstream deploy", "wake": "Deploy reaches green",
			"next_actor": "external", "url": "https://status.example.com/deploy/1"},
	}); err != nil {
		t.Fatalf("task_review parked: %v (%s)", err, out)
	}
	s.Close()
	f.checkReview(t, "", "parked", 1, true)
	f.recover(t, "", "parked")
}

func TestScheduledProgressEscalationKeepsUnjudgedTurn(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	for _, judge := range reviewTurnJudgments {
		t.Run(judge.verdict, func(t *testing.T) {
			f := setupReviewTurn(t, judge.reply)
			// The task already has an owner verification from before the missed turn.
			f.putReviews(t, "user_check", assistant.TaskReview{
				At: f.worker.UpdatedAt.Add(-time.Microsecond), Verdict: "accepted", UserCheck: true,
			})
			f.replayProgressCheck(t, false)
			f.checkReview(t, roundbind.ReviewByScheduleCheck, "needs_user", 2, false)
			row, err := f.database.GetTodo(t.Context(), f.todoID)
			if err != nil {
				t.Fatal(err)
			}
			if row.ReopenedAt != nil {
				t.Fatalf("scheduled check reopened owner verification at %v", row.ReopenedAt)
			}
			f.recover(t, judge.verdict, "needs_user")
		})
	}
}

func TestScheduledProgressReplayBackfillsLegacyReview(t *testing.T) {
	t.Cleanup(assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond))
	judge := reviewTurnJudgments[0]
	f := setupReviewTurn(t, judge.reply)
	original := f.replayProgressCheck(t, true)
	review := f.checkReview(t, roundbind.ReviewByScheduleCheck, "needs_user", 1, false)
	if !review.At.Equal(original.At) || review.Note != original.Note {
		t.Fatalf("replay replaced the original review: got %+v, want %+v", review, original)
	}
	f.recover(t, judge.verdict, "needs_user")
}

func (f *reviewTurnFixture) replayProgressCheck(t *testing.T, legacy bool) assistant.TaskReview {
	t.Helper()
	// Simulate a missing round start so even a Mark without a new round timestamp would capture the unjudged end.
	f.baseline = reviewRoundStart{}
	runAt := f.worker.UpdatedAt.Add(-time.Minute)
	task := schedule.Task{ID: "progress-check", Title: "Progress check", Prompt: "Check progress", TodoID: f.todoID,
		Repeat: schedule.RepeatInterval, EveryMinutes: 60, Enabled: true, At: runAt.Add(time.Hour), LastRun: runAt}
	run := schedule.ScheduleRun{ID: "progress-check-run", RefID: task.ID, Kind: task.Kind(), At: runAt, Due: runAt,
		Status: schedule.RunOK, MachineID: "server", SessionID: "check-session"}
	var original assistant.TaskReview
	if legacy {
		run.Phase = assistantwire.ScheduleSucceeded
		original = assistant.TaskReview{At: f.worker.UpdatedAt.Add(time.Microsecond), Verdict: "needs_user",
			Note: "No change since the previous check.\n" + run.ID}
		f.putReviews(t, "needs_user", original)
	}
	assessment := schedule.ScheduleTodoAssessment{TodoID: f.todoID, State: "no_progress", NoProgress: 2, Reason: "No change since the previous check."}
	// The assessment was saved before escalation. The scheduled-run watcher replays it on startup.
	task.TodoProgress = &schedule.ScheduleTodoProgress{Run: run.ID, At: runAt, Assessment: assessment, NoProgress: 2,
		Since: runAt.Add(-24 * time.Hour), Snapshot: schedule.ScheduleTodoSnapshot{At: runAt}, EscalationRun: run.ID}
	wait := schedule.NewScheduledDispatchWait(task, run.Due, run.At, run.At)
	wait.Claim = "interrupted-check"
	wait.Dispatch.SetWatching(run, "Server", run.ID, false, "", 0)
	if err := f.database.PutSettings(t.Context(), map[string]any{
		schedule.TasksKey: []schedule.Task{task}, schedule.RunsKey: []schedule.ScheduleRun{run},
		schedule.DelayedWaitsKey: schedule.DelayedWaitDoc{Revision: 1, Waits: []schedule.DelayedWait{wait}},
		roundbind.RoundBasesKey:  map[string]reviewRoundStart{},
	}); err != nil {
		t.Fatal(err)
	}
	checkEnd := f.worker.UpdatedAt
	check := rr5Codex(run.SessionID, "server", task.Title, proto.StatusDone, proto.StateIdle, checkEnd, 10)
	main := proto.Session{MachineID: "server", SessionID: "main0001", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle}
	f.hub.setSessions("server", main, check)
	items := closedCodexItems(checkEnd, "progress-check-end", "The check observed no change.")
	items[0].Text = task.Prompt
	items[0].Source = &proto.MessageSource{Kind: proto.SourcePatrol, ScheduleRunID: run.ID}
	f.hub.setItems(check.SessionID, items...)

	s := rr5Restart(t, f.hub, f.database, true)
	if !runLoopFor(t, s, 12*time.Second, func() bool {
		var tasks []schedule.Task
		if _, err := f.database.Setting(t.Context(), schedule.TasksKey, &tasks); err != nil {
			t.Fatal(err)
		}
		for _, saved := range tasks {
			if saved.ID == task.ID && saved.TodoProgress != nil {
				return saved.TodoProgress.Escalated
			}
		}
		return false
	}) {
		t.Fatalf("scheduled progress check did not escalate: %+v", f.supervision(t))
	}
	s.Close()
	return original
}
