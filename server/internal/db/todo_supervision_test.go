package db

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestFinalPipelineReviewChecksRevisionWithoutRewritingReceipt(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const id = "pipeline-review"
	if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: "Review", Origin: "main", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	row, err := d.PutTodoRolePipeline(ctx, id, json.RawMessage(`{"state":"pending_review"}`), 0, now)
	if err != nil {
		t.Fatal(err)
	}
	guard := &TodoRolePipelineWrite{ExpectedRevision: row.Revision}
	ledger := TodoSupervisionRow{TodoID: id, Supervisor: "main", State: "pending_review", UpdatedAt: now,
		StateGuard: TodoSupervisionGuard{Pipeline: guard}}
	if err := d.PutTodoSupervision(ctx, ledger); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PutTodoRolePipeline(ctx, id, json.RawMessage(`{"state":"rework"}`), row.Revision, now.Add(time.Second)); err != nil {
		t.Fatalf("review rewrote the pipeline: %v", err)
	}
	ledger.UpdatedAt = now.Add(2 * time.Second)
	if err := d.PutTodoSupervision(ctx, ledger); !errors.Is(err, ErrTodoRolePipelineConflict) {
		t.Fatalf("late review after rework: %v", err)
	}
	rows, err := d.ListTodoSupervision(ctx)
	if err != nil || len(rows) != 1 || !rows[0].UpdatedAt.Equal(now) {
		t.Fatalf("stale ledger write escaped rollback: %+v, %v", rows, err)
	}
}

func TestReviewTodoCommitsLedgerAndClosureTogether(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		for _, ledger := range []bool{true, false} {
			name := "cancelled"
			if accepted {
				name = "accepted"
			}
			if ledger {
				name += "/supervised"
			} else {
				name += "/no ledger"
			}
			t.Run(name, func(t *testing.T) {
				d, ctx := open(t), context.Background()
				at := time.Now().UTC().Truncate(time.Microsecond)
				before := TodoRow{ID: "review", Title: "Check the change", Origin: "main", CreatedAt: at, UpdatedAt: at}
				if err := d.CreateTodo(ctx, before); err != nil {
					t.Fatal(err)
				}
				var next *TodoSupervisionRow
				if ledger {
					current := TodoSupervisionRow{
						TodoID: before.ID, Supervisor: "main", SupervisorSource: "explicit",
						State: "pending_review", UpdatedAt: at, CardlessToldAt: &at,
					}
					if err := d.PutTodoSupervision(ctx, current); err != nil {
						t.Fatal(err)
					}
					current.State, current.Reviews = "accepted", json.RawMessage(`[{"verdict":"accepted"}]`)
					if !accepted {
						current.State, current.Reviews = "cancelled", json.RawMessage(`[{"verdict":"cancelled"}]`)
					}
					current.CardlessToldAt = nil // a terminal review clears the pending round's hand-back receipt
					next = &current
				}
				ledgerBefore, err := d.ListTodoSupervision(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if ledger && (len(ledgerBefore) != 1 || ledgerBefore[0].SupervisorSource != "explicit" || ledgerBefore[0].CardlessToldAt == nil || !ledgerBefore[0].CardlessToldAt.Equal(at)) {
					t.Fatalf("pending review lost its supervisor source or hand-back receipt: %+v", ledgerBefore)
				}
				refused := errors.New("owner became active before commit")
				checked := false
				var notice *FeedRow
				if accepted {
					notice = &FeedRow{ID: "result", Conversation: before.Origin, At: at.Add(time.Second), Kind: "notice", Ref: before.ID,
						Body: json.RawMessage(`{"text":"The two samples match."}`)}
				}
				row, closed, err := d.ReviewTodo(ctx, before.ID, "Reviewed", accepted, at.Add(time.Second), next, notice, TodoReviewGuard{}, func() error {
					checked = true
					return refused
				})
				if !checked || !errors.Is(err, refused) || closed || row != nil {
					t.Fatalf("refused commit = %+v %v %v, checked=%v", row, closed, err, checked)
				}
				stored, err := d.GetTodo(ctx, before.ID)
				if err != nil || stored.DoneAt != nil || stored.DoneBy != "" {
					t.Fatalf("closure escaped rollback: %+v %v", stored, err)
				}
				ledgerAfter, err := d.ListTodoSupervision(ctx)
				if err != nil || !reflect.DeepEqual(ledgerBefore, ledgerAfter) {
					t.Fatalf("ledger escaped rollback: before=%+v after=%+v err=%v", ledgerBefore, ledgerAfter, err)
				}
				if accepted {
					if result, err := d.FeedItem(ctx, notice.ID); err != nil || result != nil {
						t.Fatalf("result notice escaped rollback: %+v, %v", result, err)
					}
				}
				row, closed, err = d.ReviewTodo(ctx, before.ID, "Reviewed", accepted, at.Add(2*time.Second), next, notice, TodoReviewGuard{}, func() error { return nil })
				want := DoneByCancelled
				if accepted {
					want = DoneByReview
				}
				if err != nil || !closed || row == nil || row.DoneAt == nil || row.DoneBy != want {
					t.Fatalf("successful commit = %+v %v %v", row, closed, err)
				}
				ledgerAfter, err = d.ListTodoSupervision(ctx)
				if err != nil || ledger && (len(ledgerAfter) != 1 || ledgerAfter[0].State != next.State ||
					ledgerAfter[0].SupervisorSource != next.SupervisorSource || ledgerAfter[0].CardlessToldAt != nil) ||
					!ledger && len(ledgerAfter) != 0 {
					t.Fatalf("successful commit lost the ledger: %+v %v", ledgerAfter, err)
				}
				if accepted {
					if result, err := d.FeedItem(ctx, notice.ID); err != nil || result == nil || result.Ref != before.ID {
						t.Fatalf("successful commit lost the result notice: %+v, %v", result, err)
					}
				}
			})
		}
	}
}

// A supervised task's ledger is written whole, read back, and goes with its todo.
func TestTodoSupervision(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := d.CreateTodo(ctx, TodoRow{ID: "t1", Title: "部署", CreatedAt: now, UpdatedAt: now, Origin: "main"}); err != nil {
		t.Fatal(err)
	}
	r := TodoSupervisionRow{TodoID: "t1", Supervisor: "main", DoneWhen: []string{"PR 合并", "线上验证"}, ExpectMinutes: 30, UpdatedAt: now}
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.SupervisorSource = "explicit"
	r.State, r.Round, r.Reviews = "rework", 1, json.RawMessage(`[{"verdict":"rework"}]`)
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	list, err := d.ListTodoSupervision(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	got := list[0]
	if got.SupervisorSource != "explicit" || got.Supervisor != "main" || len(got.DoneWhen) != 2 || got.DoneWhen[1] != "线上验证" || got.ExpectMinutes != 30 ||
		got.State != "rework" || got.Round != 1 || !json.Valid(got.Reviews) || !got.UpdatedAt.Equal(now) {
		t.Fatalf("row = %+v (%s)", got, got.Reviews)
	}
	if got.AutoReview != nil {
		t.Fatalf("no review ran, auto_review = %s", got.AutoReview)
	}
	r.AutoReview = json.RawMessage(`{"id":"rv_1","state":"running","session_id":"s9"}`)
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	if list, err = d.ListTodoSupervision(ctx); err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	var run struct{ ID, State, SessionID string }
	if err := json.Unmarshal(list[0].AutoReview, &run); err != nil || run.ID != "rv_1" || run.State != "running" {
		t.Fatalf("auto_review = %s (%v)", list[0].AutoReview, err)
	}
	r.AutoReview = nil // written without a run: NULL again
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.ListTodoSupervision(ctx); len(list) != 1 || list[0].AutoReview != nil {
		t.Fatalf("after a write without a run: %+v", list)
	}
	// The work stopped on the owner's decision (#1277): kept, then cleared.
	r.Waits = json.RawMessage(`{"work":"2026-11-11T08:00:00Z","at":"2026-11-11T09:00:00Z","reason":"等用户挑一版"}`)
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	var wait struct{ Reason string }
	if list, _ = d.ListTodoSupervision(ctx); len(list) != 1 || json.Unmarshal(list[0].Waits, &wait) != nil || wait.Reason != "等用户挑一版" {
		t.Fatalf("waits = %+v", list)
	}
	r.Waits = nil
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.ListTodoSupervision(ctx); len(list) != 1 || list[0].Waits != nil {
		t.Fatalf("after the wait cleared: %+v", list)
	}
	// When its review began: kept while it waits, NULL again once it is over.
	began := now.Add(-20 * time.Minute)
	r.State, r.PendingSince = "pending_review", &began
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.ListTodoSupervision(ctx); len(list) != 1 || list[0].PendingSince == nil || !list[0].PendingSince.Equal(began) {
		t.Fatalf("pending_since = %+v, want %v", list, began)
	}
	r.State, r.PendingSince = "rework", nil
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.ListTodoSupervision(ctx); len(list) != 1 || list[0].PendingSince != nil {
		t.Fatalf("after the review: %+v", list)
	}
	// When its agent worked again after judged or reviewed work (#10839): kept, NULL again once cleared.
	resumed := now.Add(-5 * time.Minute)
	r.ResumedAt = &resumed
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.ListTodoSupervision(ctx); len(list) != 1 || list[0].ResumedAt == nil || !list[0].ResumedAt.Equal(resumed) {
		t.Fatalf("resumed_at = %+v, want %v", list, resumed)
	}
	r.ResumedAt = nil
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.ListTodoSupervision(ctx); len(list) != 1 || list[0].ResumedAt != nil {
		t.Fatalf("after resumed_at cleared: %+v", list)
	}
	// An Agent-declared bounded quiet window (#33589): kept, then NULL again once it ends or is cleared.
	quietUntil := now.Add(40 * time.Minute)
	quietSince := now.Add(-10 * time.Minute)
	r.QuietUntil = &quietUntil
	r.QuietSince = &quietSince
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.ListTodoSupervision(ctx); len(list) != 1 || list[0].QuietUntil == nil || !list[0].QuietUntil.Equal(quietUntil) ||
		list[0].QuietSince == nil || !list[0].QuietSince.Equal(quietSince) {
		t.Fatalf("quiet window = %+v, want until %v since %v", list, quietUntil, quietSince)
	}
	r.QuietUntil = nil
	r.QuietSince = nil
	if err := d.PutTodoSupervision(ctx, r); err != nil {
		t.Fatal(err)
	}
	if list, _ = d.ListTodoSupervision(ctx); len(list) != 1 || list[0].QuietUntil != nil || list[0].QuietSince != nil {
		t.Fatalf("after quiet cleared: %+v", list)
	}
	if err := d.PutTodoSupervision(ctx, TodoSupervisionRow{TodoID: "nope", Supervisor: "main", UpdatedAt: now}); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("missing todo: %v", err)
	}
	row, ok, err := d.ReviewDoneTodo(ctx, "t1", "验收通过", true, now)
	if err != nil || !ok || row.DoneBy != DoneByReview || row.DoneReason != "验收通过" || row.DoneAt == nil {
		t.Fatalf("ReviewDoneTodo = %+v, %v, %v", row, ok, err)
	}
	if _, ok, err := d.ReviewDoneTodo(ctx, "t1", "again", true, now); err != nil || ok {
		t.Fatalf("done twice: %v, %v", ok, err)
	}
	if _, _, err := d.ReviewDoneTodo(ctx, "nope", "x", true, now); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := d.DeleteTodo(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if list, err := d.ListTodoSupervision(ctx); err != nil || len(list) != 0 {
		t.Fatalf("after delete: %+v, %v", list, err)
	}
}

func TestReviewDoneTodoCancellation(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := d.CreateTodo(ctx, TodoRow{ID: "cancelled", Title: "Cancelled task", CreatedAt: now, UpdatedAt: now, Origin: "main"}); err != nil {
		t.Fatal(err)
	}
	row, closed, err := d.ReviewDoneTodo(ctx, "cancelled", "No longer needed", false, now)
	if err != nil || !closed || row.DoneBy != DoneByCancelled || row.DoneReason != "No longer needed" || row.DoneAt == nil || !row.DoneAt.Equal(now) {
		t.Fatalf("cancel: row=%+v closed=%v err=%v", row, closed, err)
	}
	// A late accepted review cannot replace a cancellation without an explicit reopen.
	if _, closed, err := d.ReviewDoneTodo(ctx, "cancelled", "Accepted later", true, now.Add(time.Minute)); err != nil || closed {
		t.Fatalf("review after cancellation: closed=%v err=%v", closed, err)
	}
	stored, err := d.GetTodo(ctx, "cancelled")
	if err != nil || stored.DoneBy != DoneByCancelled || stored.DoneReason != "No longer needed" || stored.DoneAt == nil || !stored.DoneAt.Equal(now) {
		t.Fatalf("persisted cancellation: row=%+v err=%v", stored, err)
	}
	done := false
	reopenedAt := now.Add(2 * time.Minute)
	if _, err := d.UpdateTodo(ctx, "cancelled", nil, nil, &done, reopenedAt); err != nil {
		t.Fatal(err)
	}
	stored, err = d.GetTodo(ctx, "cancelled")
	if err != nil || stored.DoneAt != nil || stored.DoneBy != "" || stored.DoneReason != "" || stored.ReopenedAt == nil || !stored.ReopenedAt.Equal(reopenedAt) {
		t.Fatalf("persisted reopen: row=%+v err=%v", stored, err)
	}
	if row, closed, err := d.ReviewDoneTodo(ctx, "cancelled", "Accepted after more work", true, reopenedAt.Add(time.Minute)); err != nil || !closed || row.DoneBy != DoneByReview {
		t.Fatalf("accept reopened task: row=%+v closed=%v err=%v", row, closed, err)
	}
	if _, _, err := d.ReviewDoneTodo(ctx, "missing", "No longer needed", false, now); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("cancel missing task: %v", err)
	}
}

func TestReviewDoneTodoClosesAFailedStart(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, tc := range []struct {
		name     string
		id       string
		accepted bool
		doneBy   string
	}{
		{name: "cancelled", id: "failed_cancelled", accepted: false, doneBy: DoneByCancelled},
		{name: "accepted", id: "failed_accepted", accepted: true, doneBy: DoneByReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := d.CreateTodo(ctx, TodoRow{ID: tc.id, Title: "Supervised task", CreatedAt: now, UpdatedAt: now, Origin: "main"}); err != nil {
				t.Fatal(err)
			}
			failed, err := d.FailTodo(ctx, tc.id, "synthetic start failure", now)
			if err != nil || failed.StartError == "" || failed.DoneAt == nil || failed.DoneBy != "" {
				t.Fatalf("FailTodo = %+v, %v", failed, err)
			}
			// Without a review the genuine failed start stays visible as one.
			stored, err := d.GetTodo(ctx, tc.id)
			if err != nil || stored.StartError != "synthetic start failure" || stored.DoneBy != "" {
				t.Fatalf("unreviewed failed start = %+v, %v", stored, err)
			}
			closedAt := now.Add(time.Minute)
			row, closed, err := d.ReviewDoneTodo(ctx, tc.id, "reviewed after the start failed", tc.accepted, closedAt)
			if err != nil || !closed || row == nil {
				t.Fatalf("ReviewDoneTodo = %+v, closed=%v, err=%v", row, closed, err)
			}
			if row.StartError != "" || row.DoneBy != tc.doneBy || row.DoneAt == nil || !row.DoneAt.Equal(closedAt) {
				t.Fatalf("closed failed start = %+v", row)
			}
			stored, err = d.GetTodo(ctx, tc.id)
			if err != nil || stored.StartError != row.StartError || stored.DoneBy != row.DoneBy || stored.DoneAt == nil || !stored.DoneAt.Equal(*row.DoneAt) {
				t.Fatalf("stored failed start = %+v, returned = %+v, err=%v", stored, row, err)
			}
		})
	}
}

func TestReviewDoneTodoDoesNotReplaceAnOrdinaryClose(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := d.CreateTodo(ctx, TodoRow{ID: "ordinary_close", Title: "Ordinary task", CreatedAt: now, UpdatedAt: now, Origin: "main"}); err != nil {
		t.Fatal(err)
	}
	row, closed, err := d.ReviewDoneTodo(ctx, "ordinary_close", "accepted first", true, now)
	if err != nil || !closed || row.StartError != "" {
		t.Fatalf("first close = %+v, closed=%v, err=%v", row, closed, err)
	}
	for _, accepted := range []bool{false, true} {
		if _, closed, err := d.ReviewDoneTodo(ctx, "ordinary_close", "late review", accepted, now.Add(time.Minute)); err != nil || closed {
			t.Fatalf("late review accepted=%v: closed=%v, err=%v", accepted, closed, err)
		}
	}
	stored, err := d.GetTodo(ctx, "ordinary_close")
	if err != nil || stored.DoneBy != DoneByReview || stored.DoneReason != "accepted first" || stored.DoneAt == nil || !stored.DoneAt.Equal(now) {
		t.Fatalf("late reviews replaced the first close: %+v, %v", stored, err)
	}
}

func TestReviewTodoOwnerPassChecksAsk(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const id = "owner-pass"
	createTodoState(t, d, id, at)
	current := at.Add(time.Second)
	if err := d.PutSetting(ctx, "assistant.acceptance", map[string]any{
		id: map[string]time.Time{"asked_at": current, "accepted_at": current},
	}); err != nil {
		t.Fatal(err)
	}
	if _, closed, err := d.ReviewTodo(ctx, id, "Passed", true, at.Add(time.Minute), nil, nil, TodoReviewGuard{OwnerPassAt: &at}, nil); closed || !errors.Is(err, ErrTodoStateConflict) {
		t.Fatalf("stale Pass closed the task: closed=%v, err=%v", closed, err)
	}
	if _, closed, err := d.ReviewTodo(ctx, id, "Passed", true, at.Add(time.Minute), nil, nil, TodoReviewGuard{OwnerPassAt: &current}, nil); !closed || err != nil {
		t.Fatalf("current Pass = %v, %v", closed, err)
	}
	got := readTodoState(t, d, id)
	if got.State.Lifecycle != "closed" || got.State.CloseReason != "accepted" || !sameMoment(got.Legacy.SeenAt, got.Legacy.DoneAt) {
		t.Fatalf("Pass left an unacknowledged delivery: %+v", got)
	}
}

func TestReviewTodoOwnerPassCannotCloseAReopenedRound(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const id = "owner-pass-reopened"
	createTodoState(t, d, id, at)
	if err := d.PutSetting(ctx, "assistant.acceptance", map[string]any{
		id: map[string]time.Time{"asked_at": at, "accepted_at": at},
	}); err != nil {
		t.Fatal(err)
	}
	done := true
	if _, err := d.EditTodo(ctx, id, TodoEdit{Done: &done}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	done = false
	reopenedAt := at.Add(2 * time.Minute)
	if _, err := d.EditTodo(ctx, id, TodoEdit{Done: &done}, reopenedAt); err != nil {
		t.Fatal(err)
	}
	if _, closed, err := d.ReviewTodo(ctx, id, "Stale Pass", true, reopenedAt.Add(time.Minute), nil, nil,
		TodoReviewGuard{OwnerPassAt: &at}, nil); closed || !errors.Is(err, ErrTodoStateConflict) {
		t.Fatalf("a Pass from before close and reopen closed the new round: closed=%v err=%v", closed, err)
	}
	got, err := d.GetTodo(ctx, id)
	if err != nil || got.DoneAt != nil || got.ReopenedAt == nil || !got.ReopenedAt.Equal(reopenedAt) {
		t.Fatalf("the reopened round changed after stale Pass: %+v err=%v", got, err)
	}

	fresh := reopenedAt.Add(time.Second)
	if err := d.PutSetting(ctx, "assistant.acceptance", map[string]any{
		id: map[string]time.Time{"asked_at": fresh, "accepted_at": fresh},
	}); err != nil {
		t.Fatal(err)
	}
	if _, closed, err := d.ReviewTodo(ctx, id, "Fresh Pass", true, fresh.Add(time.Minute), nil, nil,
		TodoReviewGuard{OwnerPassAt: &fresh}, nil); !closed || err != nil {
		t.Fatalf("a Pass from the reopened round did not close it: closed=%v err=%v", closed, err)
	}
}

func TestReviewTodoOwnerPassComparesInstants(t *testing.T) {
	for _, tc := range []struct {
		name, asked, accepted string
		ok                    bool
	}{
		{"offset", "2026-12-02T01:17:00.1234+08:00", "2026-12-02T01:18:00+08:00", true},
		{"fraction", "2026-12-01T17:17:00.123400000Z", "2026-12-01T17:18:00Z", true},
		{"different nanosecond", "2026-12-01T17:17:00.123400001Z", "2026-12-01T17:18:00Z", false},
		{"not approved", "2026-12-01T17:17:00.1234Z", "0001-01-01T00:00:00Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := open(t)
			ctx := t.Context()
			at := time.Date(2026, 12, 1, 17, 17, 0, 123400000, time.UTC)
			const id = "owner-pass-instant"
			createTodoState(t, d, id, at)
			if err := d.PutSetting(ctx, "assistant.acceptance", map[string]any{id: map[string]string{"asked_at": tc.asked, "accepted_at": tc.accepted}}); err != nil {
				t.Fatal(err)
			}
			_, closed, err := d.ReviewTodo(ctx, id, "Passed", true, at.Add(time.Hour), nil, nil, TodoReviewGuard{OwnerPassAt: &at}, nil)
			if tc.ok && (err != nil || !closed) {
				t.Fatalf("same instant rejected: closed=%v err=%v", closed, err)
			}
			if !tc.ok && (closed || !errors.Is(err, ErrTodoStateConflict)) {
				t.Fatalf("invalid round accepted: closed=%v err=%v", closed, err)
			}
		})
	}
}

func TestSupervisionTriageBriefingBacklogSurvivesAnInterruptedSchedule(t *testing.T) {
	st := open(t)
	ctx := t.Context()
	at := time.Now().UTC()
	backlog := SupervisionTriageRow{
		ID: "backlog", TodoID: "todo_example", Recipient: "conv1", Signal: "stalled",
		Decision: "defer", Reason: "Can wait", At: at.Add(-48 * time.Hour),
	}
	recent := backlog
	recent.ID, recent.At = "recent", at.Add(-time.Minute)
	if _, err := st.SaveSupervisionTriage(ctx, []SupervisionTriageRow{backlog, recent}); err != nil {
		t.Fatal(err)
	}
	changed := backlog
	changed.Decision, changed.Reason = "wake", "New verdict for the same generation"
	if saved, err := st.SaveSupervisionTriage(ctx, []SupervisionTriageRow{changed}); err != nil || saved[backlog.ID] != "defer" {
		t.Fatalf("retry overwrote the original verdict: %+v, %v", saved, err)
	}
	before, err := st.DeferredSupervision(ctx, at.Add(-24*time.Hour), at)
	if err != nil || len(before) != 2 || before[0].ID != backlog.ID || before[0].Reason != backlog.Reason {
		t.Fatalf("briefing dropped the missed backlog: %+v, %v", before, err)
	}
	if err := st.SupervisionBriefed(ctx, []string{backlog.ID, recent.ID}, at); err != nil {
		t.Fatal(err)
	}
	after, err := st.DeferredSupervision(ctx, at.Add(-24*time.Hour), at)
	if err != nil || len(after) != 1 || after[0].ID != recent.ID {
		t.Fatalf("next briefing did not retain the recent entry: %+v, %v", after, err)
	}
	saved, err := st.SupervisionTriage(ctx, []string{backlog.ID})
	if err != nil || saved[backlog.ID] != "defer" {
		t.Fatalf("briefing cleared the audit verdict: %+v, %v", saved, err)
	}
}

func TestRetryTodoAndReopenPreserveAcceptedAndCancelled(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// Reopening via EditTodo preserves accepted/cancelled state so acceptanceStands stays intact until judged.
	for _, tc := range []struct {
		name     string
		state    string
		accepted bool
	}{
		{name: "reopen_preserves_accepted", state: "accepted", accepted: true},
		{name: "reopen_preserves_cancelled", state: "cancelled", accepted: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "reopen-keep-" + tc.state
			createTodoState(t, d, id, now)
			reviews := json.RawMessage(`[{"at":"2026-12-19T12:07:03Z","verdict":"` + tc.state + `","note":"done"}]`)
			ledger := TodoSupervisionRow{
				TodoID: id, Supervisor: "main", DoneWhen: []string{"verified"},
				State: tc.state, Round: 2, Reviews: reviews, UpdatedAt: now.Add(time.Minute),
			}
			if _, closed, err := d.ReviewTodo(ctx, id, "reviewed", tc.accepted, now.Add(time.Minute), &ledger, nil, TodoReviewGuard{}, nil); err != nil || !closed {
				t.Fatalf("ReviewTodo(%s): closed=%v err=%v", tc.state, closed, err)
			}
			done := false
			if _, err := d.EditTodo(ctx, id, TodoEdit{Done: &done}, now.Add(2*time.Minute)); err != nil {
				t.Fatalf("EditTodo reopen: %v", err)
			}
			rows, err := d.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got *TodoSupervisionRow
			for i := range rows {
				if rows[i].TodoID == id {
					got = &rows[i]
					break
				}
			}
			if got == nil || got.State != tc.state {
				t.Fatalf("EditTodo reopen dropped %s state: %+v", tc.state, got)
			}
		})
	}

	// RetryTodo on a start_failed todo matches plain reopen and in-memory setTodoRow:
	// standing accepted/cancelled stays intact, matching EditTodo(Done:false).
	for _, state := range []string{"accepted", "cancelled"} {
		t.Run("retry_start_failed_preserves_"+state, func(t *testing.T) {
			id := "retry-keep-" + state
			createTodoState(t, d, id, now)
			reviews := json.RawMessage(`[{"at":"2026-12-19T12:07:03Z","verdict":"` + state + `","note":"prior"}]`)
			ledger := TodoSupervisionRow{
				TodoID: id, Supervisor: "main", DoneWhen: []string{"verified"},
				State: state, Round: 2, Reviews: reviews, UpdatedAt: now.Add(time.Minute),
			}
			if err := d.PutTodoSupervision(ctx, ledger); err != nil {
				t.Fatalf("PutTodoSupervision: %v", err)
			}
			if _, err := d.FailTodo(ctx, id, "Launch failed", now.Add(90*time.Second)); err != nil {
				t.Fatalf("FailTodo: %v", err)
			}
			retried, run, err := d.RetryTodo(ctx, id, now.Add(2*time.Minute))
			if err != nil || retried == nil || run == nil {
				t.Fatalf("RetryTodo(%s): row=%+v run=%+v err=%v", state, retried, run, err)
			}
			rows, err := d.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got *TodoSupervisionRow
			for i := range rows {
				if rows[i].TodoID == id {
					got = &rows[i]
					break
				}
			}
			if got == nil || got.State != state || got.Round != 2 {
				t.Fatalf("RetryTodo(%s) dropped standing supervision state: %+v", state, got)
			}
		})
	}
}

func TestReviewTodoCheckTxRunsBeforeWritesAndRollsBackClosure(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const id = "review-checktx"
	createTodoState(t, d, id, at)
	createTodoState(t, d, "carrier-target", at)
	initial := TodoSupervisionRow{TodoID: id, Supervisor: "main", State: "pending_review", UpdatedAt: at,
		AutoReview: json.RawMessage(`{"id":"rv_a","state":"blocking","round":0}`)}
	if err := d.PutTodoSupervision(ctx, initial); err != nil {
		t.Fatal(err)
	}
	if inserted, err := d.InsertTodoDecision(ctx, TodoDecisionRow{ID: "dec_old", TodoID: id, Choice: "通过，结项", Source: DecisionCard, SourceMachine: "box", SourceSession: "conv1", CreatedAt: at}); err != nil || !inserted {
		t.Fatalf("insert dec_old: inserted=%v err=%v", inserted, err)
	}
	if inserted, err := d.InsertTodoDecision(ctx, TodoDecisionRow{ID: "dec_new", TodoID: id, Choice: "通过，结项", Source: DecisionCard, SourceMachine: "box", SourceSession: "conv1", SupersedesID: "dec_old", CreatedAt: at.Add(time.Microsecond)}); err != nil || !inserted {
		t.Fatalf("insert dec_new: inserted=%v err=%v", inserted, err)
	}
	next := initial
	next.State, next.Reviews, next.UpdatedAt = "accepted", json.RawMessage(`[{"verdict":"accepted"}]`), at.Add(time.Second)
	notice := func(noticeID string) *FeedRow {
		return &FeedRow{ID: noticeID, Conversation: "main", At: at.Add(2 * time.Second), Kind: "notice", Ref: id, Body: json.RawMessage(`{"text":"Reviewed"}`)}
	}
	observed := ""
	refused := errors.New("owner decision dec_old is no longer in effect")
	_, closed, err := d.ReviewTodo(ctx, id, "Reviewed", true, at.Add(2*time.Second), &next, notice("checktx-refused"), TodoReviewGuard{
		CoveredBy: "carrier-target",
		CheckTx: func(ctx context.Context, reads TodoReviewReads) error {
			row, ok, err := reads.TodoSupervisionForReview(ctx, id)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("missing ledger")
			}
			observed = row.State
			rows, err := reads.TodoDecisionsForReview(ctx, id)
			if err != nil {
				return err
			}
			for _, d := range rows {
				if d.ID == "dec_old" {
					return nil
				}
			}
			return refused
		},
	}, nil)
	if closed || !errors.Is(err, refused) || observed != "pending_review" {
		t.Fatalf("refused commit = closed:%v err:%v observed:%q", closed, err, observed)
	}
	stored, err := d.GetTodo(ctx, id)
	if err != nil || stored.DoneAt != nil || stored.DoneBy != "" || stored.CoveredBy != "" {
		t.Fatalf("rollback leaked task closure or covered_by: %+v %v", stored, err)
	}
	ledger, err := d.ListTodoSupervision(ctx)
	if err != nil || len(ledger) != 1 || ledger[0].State != "pending_review" || !ledger[0].UpdatedAt.Equal(at) {
		t.Fatalf("rollback leaked ledger write: %+v %v", ledger, err)
	}
	if result, err := d.FeedItem(ctx, "checktx-refused"); err != nil || result != nil {
		t.Fatalf("rollback leaked notice: %+v %v", result, err)
	}

	refusedReview := errors.New("the independent auto-review changed while accepting task")
	observedRound := -1
	_, closed, err = d.ReviewTodo(ctx, id, "Reviewed", true, at.Add(2*time.Second), &next, notice("checktx-review-refused"), TodoReviewGuard{
		CoveredBy: "carrier-target",
		CheckTx: func(ctx context.Context, reads TodoReviewReads) error {
			row, ok, err := reads.TodoSupervisionForReview(ctx, id)
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("missing ledger")
			}
			var ar struct {
				ID    string `json:"id"`
				Round int    `json:"round"`
			}
			if err := json.Unmarshal(row.AutoReview, &ar); err != nil {
				return err
			}
			observedRound = ar.Round
			if ar.ID != "rv_old" || ar.Round != 1 || row.Round != 1 {
				return refusedReview
			}
			return nil
		},
	}, nil)
	if closed || !errors.Is(err, refusedReview) || observedRound != 0 {
		t.Fatalf("refused review-change commit = closed:%v err:%v round:%d", closed, err, observedRound)
	}
	stored, err = d.GetTodo(ctx, id)
	if err != nil || stored.DoneAt != nil || stored.CoveredBy != "" {
		t.Fatalf("review-change refusal leaked task closure or covered_by: %+v %v", stored, err)
	}
	ledger, err = d.ListTodoSupervision(ctx)
	if err != nil || len(ledger) != 1 || ledger[0].State != "pending_review" || !ledger[0].UpdatedAt.Equal(at) {
		t.Fatalf("review-change refusal leaked ledger write: %+v %v", ledger, err)
	}
	if result, err := d.FeedItem(ctx, "checktx-review-refused"); err != nil || result != nil {
		t.Fatalf("review-change refusal leaked notice: %+v %v", result, err)
	}

	refusedGuard := errors.New("close guard refused after tentative writes")
	_, closed, err = d.ReviewTodo(ctx, id, "Reviewed", true, at.Add(2*time.Second), &next, notice("checktx-guard-refused"), TodoReviewGuard{CoveredBy: "carrier-target"}, func() error {
		return refusedGuard
	})
	if closed || !errors.Is(err, refusedGuard) {
		t.Fatalf("guard-refused commit = closed:%v err:%v", closed, err)
	}
	stored, err = d.GetTodo(ctx, id)
	if err != nil || stored.DoneAt != nil || stored.CoveredBy != "" {
		t.Fatalf("guard refusal leaked closure or covered_by: %+v %v", stored, err)
	}
	ledger, err = d.ListTodoSupervision(ctx)
	if err != nil || len(ledger) != 1 || ledger[0].State != "pending_review" || !ledger[0].UpdatedAt.Equal(at) {
		t.Fatalf("guard refusal leaked ledger write: %+v %v", ledger, err)
	}
	if result, err := d.FeedItem(ctx, "checktx-guard-refused"); err != nil || result != nil {
		t.Fatalf("guard refusal leaked notice: %+v %v", result, err)
	}

	successNotice := notice("checktx-success")
	row, closed, err := d.ReviewTodo(ctx, id, "Reviewed", true, at.Add(3*time.Second), &next, successNotice, TodoReviewGuard{
		CoveredBy: "carrier-target",
		CheckTx: func(ctx context.Context, reads TodoReviewReads) error {
			row, ok, err := reads.TodoSupervisionForReview(ctx, id)
			if err != nil {
				return err
			}
			if !ok || row.State != "pending_review" {
				return errors.New("CheckTx must observe the pre-write ledger")
			}
			return nil
		},
	}, nil)
	if err != nil || !closed || row == nil || row.DoneAt == nil || row.DoneBy != DoneByReview {
		t.Fatalf("successful commit = %+v closed:%v err:%v", row, closed, err)
	}
	stored, err = d.GetTodo(ctx, id)
	if err != nil || stored.DoneAt == nil || stored.CoveredBy != "carrier-target" {
		t.Fatalf("successful commit lost covered_by: %+v %v", stored, err)
	}
	ledger, err = d.ListTodoSupervision(ctx)
	if err != nil || len(ledger) != 1 || ledger[0].State != "accepted" {
		t.Fatalf("successful commit lost ledger: %+v %v", ledger, err)
	}
	if result, err := d.FeedItem(ctx, "checktx-success"); err != nil || result == nil || result.Ref != id {
		t.Fatalf("successful commit lost notice: %+v %v", result, err)
	}
}

func TestReviewTodoCheckTxRunsBeforeDeliveryWrites(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const id = "review-delivery-checktx"
	createTodoState(t, d, id, at)
	createTodoState(t, d, "delivery-carrier", at)
	initial := TodoSupervisionRow{TodoID: id, Supervisor: "main", State: "pending_review", UpdatedAt: at}
	if err := d.PutTodoSupervision(ctx, initial); err != nil {
		t.Fatal(err)
	}
	next := initial
	next.State, next.Reviews, next.UpdatedAt = "accepted", json.RawMessage(`[{"verdict":"accepted"}]`), at.Add(time.Second)
	notice := func(noticeID string) *FeedRow {
		return &FeedRow{ID: noticeID, Conversation: "main", At: at.Add(2 * time.Second), Kind: "notice", Ref: id, Body: json.RawMessage(`{"text":"Reviewed"}`)}
	}
	refused := errors.New("owner decision is no longer in effect")
	completionCalls := 0
	_, closed, err := d.ReviewTodo(ctx, id, "Reviewed", true, at.Add(2*time.Second), &next, notice("delivery-refused"), TodoReviewGuard{
		Stage:     &TodoReviewStage{},
		CoveredBy: "delivery-carrier",
		CheckCompletion: func(TaskBriefRow, json.RawMessage) error {
			completionCalls++
			return nil
		},
		CheckTx: func(context.Context, TodoReviewReads) error { return refused },
	}, nil)
	if closed || !errors.Is(err, refused) || completionCalls != 0 {
		t.Fatalf("CheckTx failure = closed:%v err:%v completionCalls:%d", closed, err, completionCalls)
	}
	stored, err := d.GetTodo(ctx, id)
	if err != nil || stored.DoneAt != nil || stored.DoneBy != "" || stored.CoveredBy != "" {
		t.Fatalf("CheckTx refusal leaked task closure or covered_by: %+v %v", stored, err)
	}
	ledger, err := d.ListTodoSupervision(ctx)
	if err != nil || len(ledger) != 1 || ledger[0].State != "pending_review" || !ledger[0].UpdatedAt.Equal(at) {
		t.Fatalf("CheckTx refusal leaked ledger write: %+v %v", ledger, err)
	}
	if result, err := d.FeedItem(ctx, "delivery-refused"); err != nil || result != nil {
		t.Fatalf("CheckTx refusal leaked notice: %+v %v", result, err)
	}
	var settingsCount int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM settings WHERE key IN ($1, 'assistant')`, TodoStagesKey).Scan(&settingsCount); err != nil || settingsCount != 0 {
		t.Fatalf("CheckTx ran after delivery writes created settings rows: count=%d err=%v", settingsCount, err)
	}

	completionCalls = 0
	row, closed, err := d.ReviewTodo(ctx, id, "Reviewed", true, at.Add(3*time.Second), &next, notice("delivery-success"), TodoReviewGuard{
		Stage:     &TodoReviewStage{},
		CoveredBy: "delivery-carrier",
		CheckCompletion: func(TaskBriefRow, json.RawMessage) error {
			completionCalls++
			return nil
		},
		CheckTx: func(ctx context.Context, reads TodoReviewReads) error {
			row, ok, err := reads.TodoSupervisionForReview(ctx, id)
			if err != nil {
				return err
			}
			if !ok || row.State != "pending_review" {
				return errors.New("CheckTx must observe the pre-write ledger")
			}
			return nil
		},
	}, nil)
	if err != nil || !closed || row == nil || row.DoneAt == nil || row.DoneBy != DoneByReview || completionCalls != 1 {
		t.Fatalf("delivery-guarded commit = %+v closed:%v err:%v completionCalls:%d", row, closed, err, completionCalls)
	}
	stored, err = d.GetTodo(ctx, id)
	if err != nil || stored.DoneAt == nil || stored.CoveredBy != "delivery-carrier" {
		t.Fatalf("delivery-guarded commit lost covered_by: %+v %v", stored, err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM settings WHERE key IN ($1, 'assistant')`, TodoStagesKey).Scan(&settingsCount); err != nil || settingsCount != 2 {
		t.Fatalf("delivery validation settings rows = %d err=%v, want 2", settingsCount, err)
	}
	ledger, err = d.ListTodoSupervision(ctx)
	if err != nil || len(ledger) != 1 || ledger[0].State != "accepted" {
		t.Fatalf("delivery-guarded commit lost ledger: %+v %v", ledger, err)
	}
	if result, err := d.FeedItem(ctx, "delivery-success"); err != nil || result == nil || result.Ref != id {
		t.Fatalf("delivery-guarded commit lost notice: %+v %v", result, err)
	}
}

func TestReviewTodoCoveredByTargetInvalidRollsBackWholeCommit(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const id = "cover-source"
	createTodoState(t, d, id, at)
	createTodoState(t, d, "cover-target", at)
	initial := TodoSupervisionRow{TodoID: id, Supervisor: "main", State: "pending_review", UpdatedAt: at}
	if err := d.PutTodoSupervision(ctx, initial); err != nil {
		t.Fatal(err)
	}
	next := initial
	next.State, next.Reviews, next.UpdatedAt = "accepted", json.RawMessage(`[{"verdict":"accepted"}]`), at.Add(time.Second)
	notice := func(noticeID string) *FeedRow {
		return &FeedRow{ID: noticeID, Conversation: "main", At: at.Add(2 * time.Second), Kind: "notice", Ref: id, Body: json.RawMessage(`{"text":"Reviewed"}`)}
	}
	assertRolledBack := func(t *testing.T, noticeID string) {
		t.Helper()
		stored, err := d.GetTodo(ctx, id)
		if err != nil || stored.DoneAt != nil || stored.DoneBy != "" || stored.CoveredBy != "" {
			t.Fatalf("failed covered_by leaked task closure or edge: %+v %v", stored, err)
		}
		ledger, err := d.ListTodoSupervision(ctx)
		if err != nil || len(ledger) != 1 || ledger[0].State != "pending_review" || !ledger[0].UpdatedAt.Equal(at) {
			t.Fatalf("failed covered_by leaked ledger write: %+v %v", ledger, err)
		}
		if result, err := d.FeedItem(ctx, noticeID); err != nil || result != nil {
			t.Fatalf("failed covered_by leaked notice: %+v %v", result, err)
		}
	}

	// A target closed before the commit is refused inside the transaction.
	done := true
	if _, err := d.EditTodo(ctx, "cover-target", TodoEdit{Done: &done}, at); err != nil {
		t.Fatal(err)
	}
	_, closed, err := d.ReviewTodo(ctx, id, "Reviewed", true, at.Add(2*time.Second), &next, notice("cover-closed-refused"), TodoReviewGuard{CoveredBy: "cover-target"}, nil)
	if closed || !errors.Is(err, ErrTodoCoveredByInvalid) {
		t.Fatalf("closed covered_by target = closed:%v err:%v", closed, err)
	}
	assertRolledBack(t, "cover-closed-refused")

	// A missing target is refused inside the transaction.
	_, closed, err = d.ReviewTodo(ctx, id, "Reviewed", true, at.Add(2*time.Second), &next, notice("cover-missing-refused"), TodoReviewGuard{CoveredBy: "never-created-carrier"}, nil)
	if closed || !errors.Is(err, ErrTodoCoveredByInvalid) {
		t.Fatalf("missing covered_by target = closed:%v err:%v", closed, err)
	}
	assertRolledBack(t, "cover-missing-refused")

	// Another transaction closes the target after the pre-check while this review waits on its row lock.
	createTodoState(t, d, "cover-target-live", at)
	holder, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `UPDATE todos SET done_at = $2, done_by = $3 WHERE id = $1`, "cover-target-live", at, DoneByReview); err != nil {
		_ = holder.Rollback(ctx)
		t.Fatal(err)
	}
	early := make(chan error, 1)
	go func() {
		_, _, err := d.ReviewTodo(ctx, id, "Reviewed", true, at.Add(2*time.Second), &next, notice("cover-race-refused"), TodoReviewGuard{CoveredBy: "cover-target-live"}, nil)
		early <- err
	}()
	waitForPGBackendLock(t, d, ctx, "%FROM todos WHERE id = $1 FOR UPDATE%", early)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-early; !errors.Is(err, ErrTodoCoveredByInvalid) {
		t.Fatalf("concurrently closed covered_by target = %v", err)
	}
	assertRolledBack(t, "cover-race-refused")

	// SetTodoCoveredBy validates the target in the same transaction as its edge write.
	createTodoState(t, d, "cover-edge-source", at)
	createTodoState(t, d, "cover-edge-target", at)
	if _, err := d.SetTodoCoveredBy(ctx, "cover-edge-source", "cover-edge-target", at); err != nil {
		t.Fatalf("SetTodoCoveredBy open target: %v", err)
	}
	if _, err := d.EditTodo(ctx, "cover-edge-target", TodoEdit{Done: &done}, at); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetTodoCoveredBy(ctx, "cover-edge-source", "cover-edge-target", at); !errors.Is(err, ErrTodoCoveredByInvalid) {
		t.Fatalf("SetTodoCoveredBy closed target = %v", err)
	}
	if _, err := d.SetTodoCoveredBy(ctx, "cover-edge-source", "cover-edge-missing", at); !errors.Is(err, ErrTodoCoveredByInvalid) {
		t.Fatalf("SetTodoCoveredBy missing target = %v", err)
	}
	stored, err := d.GetTodo(ctx, "cover-edge-source")
	if err != nil || stored.CoveredBy != "cover-edge-target" {
		t.Fatalf("failed SetTodoCoveredBy changed existing edge: %+v %v", stored, err)
	}
}

func TestPutTodoSupervisionClearStartFailureTransitionsExecutionAndClearsLegacyFields(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)

	for _, tc := range []struct {
		name      string
		clear     bool
		state     string
		review    string
		wantExec  string
		wantDone  bool
		wantError bool
	}{
		{
			name:     "clear_parked_covered_by",
			clear:    true,
			state:    "parked",
			review:   `[{"at":"2026-12-27T10:00:00Z","verdict":"parked","reason":"covered by carrier","waiting_on":"covered_by","evidence":{"kind":"covered_by","target":"carrier-1"}}]`,
			wantExec: "waiting_external",
		},
		{
			name:     "clear_needs_user",
			clear:    true,
			state:    "needs_user",
			review:   `[{"at":"2026-12-27T10:00:00Z","verdict":"needs_user","reason":"choose next step"}]`,
			wantExec: "waiting_owner",
		},
		{
			name:      "rework_preserves_start_failed_even_with_clear_timestamp",
			clear:     true,
			state:     "rework",
			review:    `[{"at":"2026-12-27T10:00:00Z","verdict":"rework","note":"try again"}]`,
			wantExec:  "start_failed",
			wantDone:  true,
			wantError: true,
		},
		{
			name:      "preserve_without_clear_timestamp",
			clear:     false,
			state:     "parked",
			review:    `[{"at":"2026-12-27T10:00:00Z","verdict":"parked","by":"todo_wait","reason":"paint shop","waiting_on":"external_event"}]`,
			wantExec:  "start_failed",
			wantDone:  true,
			wantError: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "clear-start-fail-" + tc.name
			createTodoState(t, d, id, at)
			failedRow, err := d.FailTodo(ctx, id, "task_workspace_worktree_in_use: busy", at.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			var clearAt *time.Time
			if tc.clear {
				clearAt = failedRow.DoneAt
			}
			ledger := TodoSupervisionRow{
				TodoID:     id,
				Supervisor: "main",
				State:      tc.state,
				Reviews:    json.RawMessage(tc.review),
				UpdatedAt:  at.Add(2 * time.Minute),
				StateGuard: TodoSupervisionGuard{ClearStartFailureAt: clearAt},
			}
			if err := d.PutTodoSupervision(ctx, ledger); err != nil {
				t.Fatalf("PutTodoSupervision: %v", err)
			}
			gotState := readTodoState(t, d, id)
			if gotState.State.Lifecycle != "open" || gotState.State.ExecutionState != tc.wantExec {
				t.Fatalf("state = (%s, %s), want (open, %s)", gotState.State.Lifecycle, gotState.State.ExecutionState, tc.wantExec)
			}
			row, err := d.GetTodo(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if (row.DoneAt != nil) != tc.wantDone || (row.StartError != "") != tc.wantError {
				t.Fatalf("todo row DoneAt=%v StartError=%q, want done=%v err=%v", row.DoneAt, row.StartError, tc.wantDone, tc.wantError)
			}
		})
	}

	t.Run("stale_clear_start_failure_at_rejected_after_newer_retry_failure", func(t *testing.T) {
		id := "clear-start-fail-stale-attempt"
		createTodoState(t, d, id, at)
		firstFail, err := d.FailTodo(ctx, id, "first launch failed", at.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := d.RetryTodo(ctx, id, at.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		secondFail, err := d.FailTodo(ctx, id, "second launch failed", at.Add(3*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		staleLedger := TodoSupervisionRow{
			TodoID:     id,
			Supervisor: "main",
			State:      "needs_user",
			Reviews:    json.RawMessage(`[{"at":"2026-12-27T10:05:00Z","verdict":"needs_user","reason":"stale escalation"}]`),
			UpdatedAt:  at.Add(4 * time.Minute),
			StateGuard: TodoSupervisionGuard{ClearStartFailureAt: firstFail.DoneAt},
		}
		if err := d.PutTodoSupervision(ctx, staleLedger); !errors.Is(err, ErrTodoStateConflict) {
			t.Fatalf("stale ClearStartFailureAt error = %v, want ErrTodoStateConflict", err)
		}
		gotState := readTodoState(t, d, id)
		if gotState.State.ExecutionState != "start_failed" {
			t.Fatalf("stale review cleared newer start_failed: state=%+v", gotState.State)
		}
		row, err := d.GetTodo(ctx, id)
		if err != nil || row.StartError != "second launch failed" || !sameMoment(row.DoneAt, secondFail.DoneAt) {
			t.Fatalf("newer failure row corrupted: row=%+v err=%v", row, err)
		}
	})
}
