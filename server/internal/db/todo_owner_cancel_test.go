package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func waitGroupBoundedDB(t *testing.T, wg *sync.WaitGroup, timeout time.Duration, label string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Fatalf("%s timed out after %v", label, timeout)
	}
}

func TestMonotonicTodoRecoveryTimestamp(t *testing.T) {
	base := time.Date(2026, 12, 28, 6, 0, 0, 123456789, time.UTC)
	reopened := base.Add(15 * time.Second)
	cur := TodoRow{
		ID:         "todo_mono",
		CreatedAt:  base,
		UpdatedAt:  base.Add(10 * time.Second),
		ReopenedAt: &reopened,
	}
	activeDec := TodoDecisionRow{
		ID:        "dec_active",
		TodoID:    cur.ID,
		CreatedAt: base.Add(20 * time.Second),
	}
	supersededDec := TodoDecisionRow{
		ID:           "dec_sup",
		TodoID:       cur.ID,
		SupersededBy: "dec_rev",
		CreatedAt:    base.Add(25 * time.Second),
	}
	decisions := []TodoDecisionRow{activeDec, supersededDec}

	t.Run("clock_rollback_advances_past_cur_and_all_decisions", func(t *testing.T) {
		rolledBack := base.Add(-time.Hour)
		got := MonotonicTodoRecoveryTimestamp(rolledBack, cur, decisions, activeDec)
		want := supersededDec.CreatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
		if !got.Equal(want) {
			t.Fatalf("got=%v want=%v", got, want)
		}
		if !got.After(cur.UpdatedAt.Truncate(time.Microsecond)) || !got.After(activeDec.CreatedAt.Truncate(time.Microsecond)) || !got.After(supersededDec.CreatedAt.Truncate(time.Microsecond)) {
			t.Fatalf("stamp %v failed monotonic bounds", got)
		}
	})

	t.Run("equal_to_highest_floor_advances_by_one_microsecond", func(t *testing.T) {
		same := supersededDec.CreatedAt.UTC().Truncate(time.Microsecond)
		got := MonotonicTodoRecoveryTimestamp(same, cur, decisions, activeDec)
		if !got.Equal(same.Add(time.Microsecond)) {
			t.Fatalf("got=%v want=%v", got, same.Add(time.Microsecond))
		}
	})

	t.Run("verified_later_than_slice_dominates", func(t *testing.T) {
		verified := TodoDecisionRow{ID: "dec_v", TodoID: cur.ID, CreatedAt: base.Add(40 * time.Second)}
		got := MonotonicTodoRecoveryTimestamp(base.Add(5*time.Second), cur, decisions, verified)
		want := verified.CreatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
		if !got.Equal(want) {
			t.Fatalf("got=%v want=%v", got, want)
		}
	})

	t.Run("forward_candidate_preserved_and_truncated_to_microsecond", func(t *testing.T) {
		forward := base.Add(time.Minute)
		got := MonotonicTodoRecoveryTimestamp(forward, cur, decisions, activeDec)
		want := forward.UTC().Truncate(time.Microsecond)
		if !got.Equal(want) {
			t.Fatalf("got=%v want=%v", got, want)
		}
	})

	t.Run("zero_candidate_samples_live_clock_and_respects_future_floor", func(t *testing.T) {
		future := time.Now().UTC().Truncate(time.Microsecond).Add(2 * time.Hour)
		futureRow := cur
		futureRow.UpdatedAt = future
		got := MonotonicTodoRecoveryTimestamp(time.Time{}, futureRow, nil, TodoDecisionRow{})
		if !got.Equal(future.Add(time.Microsecond)) {
			t.Fatalf("zero candidate with future floor: got=%v want=%v", got, future.Add(time.Microsecond))
		}
		pastRow := TodoRow{ID: "todo_past", CreatedAt: base, UpdatedAt: base}
		live := MonotonicTodoRecoveryTimestamp(time.Time{}, pastRow, nil, TodoDecisionRow{})
		if live.IsZero() || !live.After(base) {
			t.Fatalf("zero candidate with past floor: got=%v", live)
		}
	})
}

func TestCheckOwnerCancelTargetState(t *testing.T) {
	now := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		cur     TodoRow
		lc      string
		wantErr error
	}{
		{name: "open_task", cur: TodoRow{ID: "t1"}, lc: "open", wantErr: nil},
		{name: "someday_task", cur: TodoRow{ID: "t1"}, lc: "someday", wantErr: nil},
		{name: "failed_start_open", cur: TodoRow{ID: "t1", DoneAt: &now, StartError: "launch failed"}, lc: "open", wantErr: nil},
		{name: "cancelled_backfill", cur: TodoRow{ID: "t1", DoneAt: &now, DoneBy: DoneByCancelled}, lc: "cancelled", wantErr: nil},
		{name: "reviewed_with_leftover_start_error", cur: TodoRow{ID: "t1", DoneAt: &now, DoneBy: DoneByReview, StartError: "stale"}, lc: "closed", wantErr: ErrTodoStateConflict},
		{name: "auto_with_leftover_start_error", cur: TodoRow{ID: "t1", DoneAt: &now, DoneBy: DoneByAuto, StartError: "stale"}, lc: "delivered", wantErr: ErrTodoStateConflict},
		{name: "reported_with_leftover_start_error", cur: TodoRow{ID: "t1", DoneAt: &now, DoneBy: DoneByReported, StartError: "stale"}, lc: "closed", wantErr: ErrTodoStateConflict},
		{name: "open_concern", cur: TodoRow{ID: "c1", Kind: KindConcern}, lc: "open", wantErr: ErrConcernUnreported},
		{name: "closed_concern", cur: TodoRow{ID: "c1", Kind: KindConcern, DoneAt: &now, DoneBy: DoneByReported}, lc: "closed", wantErr: ErrTodoStateConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkOwnerCancelTargetState(&tc.cur, todoStateEdit{record: TodoStateRecord{Lifecycle: tc.lc}})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s: got %v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}
}

func seedRecoverCancelPGFixture(t *testing.T, d *DB, ctx context.Context, parentID, childID string, child TodoRow, base time.Time) {
	t.Helper()
	if err := d.CreateTodo(ctx, TodoRow{ID: parentID, Title: "Parent " + parentID, CreatedAt: base, UpdatedAt: base}); err != nil {
		t.Fatal(err)
	}
	invRaw, err := json.Marshal(map[string]any{
		"version": 1, "confirmed": 1,
		"items": []map[string]any{{
			"id":          "f1",
			"summary":     "Finding 1",
			"next":        "Child work",
			"source":      "audit#1",
			"reported_at": base,
			"disposition": map[string]any{"id": "f1", "follow_up_todo_id": childID},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.PutTodoSupervision(ctx, TodoSupervisionRow{
		TodoID: parentID, Supervisor: "owner", State: "pending_review",
		DoneWhen: []string{}, Reviews: json.RawMessage(`[]`), InvestigationFindings: invRaw, UpdatedAt: base,
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTodo(ctx, child); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverTodoCancellationClockRollbackCompletedStatesAndLockOrder(t *testing.T) {
	t.Run("clock_rollback_advances_done_at_and_updated_at_past_locked_decisions", func(t *testing.T) {
		d, ctx := open(t), t.Context()
		base := time.Now().UTC().Truncate(time.Microsecond)
		const parentID = "todo_rec_clk_parent"
		const childID = "todo_rec_clk_child"
		child := TodoRow{
			ID: childID, Title: "Child clock test", PartOf: parentID,
			CreatedAt: base, UpdatedAt: base.Add(10 * time.Second),
		}
		seedRecoverCancelPGFixture(t, d, ctx, parentID, childID, child, base)

		intentAt := base.Add(20 * time.Second)
		intent := TodoDecisionRow{
			ID:            "dec_rec_intent",
			TodoID:        childID,
			Question:      "owner_cancel_intent",
			Choice:        "cancel_follow_up",
			Source:        DecisionManual,
			SourceMessage: "owner-cancel-intent:dec_rec_intent:scope:" + strings.Repeat("a", 64),
			CreatedAt:     intentAt,
		}
		if ok, err := d.InsertTodoDecision(ctx, intent); err != nil || !ok {
			t.Fatalf("seed intent: ok=%v err=%v", ok, err)
		}
		// Add a superseded decision with an even later timestamp to confirm all locked rows bound the recovery clock.
		olderDec := TodoDecisionRow{
			ID: "dec_rec_old_note", TodoID: childID, Question: "Note", Choice: "Old",
			Source: DecisionManual, CreatedAt: base.Add(25 * time.Second),
		}
		if ok, err := d.InsertTodoDecision(ctx, olderDec); err != nil || !ok {
			t.Fatalf("seed older note: ok=%v err=%v", ok, err)
		}
		revoker := TodoDecisionRow{
			ID: "dec_rec_sup_note", TodoID: childID, Question: "Revoke", Choice: "Superseded",
			Source: DecisionManual, SupersedesID: olderDec.ID, CreatedAt: base.Add(30 * time.Second),
		}
		if ok, err := d.InsertTodoDecision(ctx, revoker); err != nil || !ok {
			t.Fatalf("seed revoker: ok=%v err=%v", ok, err)
		}

		before, err := d.GetTodo(ctx, childID)
		if err != nil {
			t.Fatal(err)
		}
		ver := before.StateRevision
		rolledBackAt := base.Add(-time.Hour)
		row, updatedSources, err := d.RecoverTodoCancellation(ctx, childID, "Owner cancelled", &ver, rolledBackAt, false,
			func(cur TodoRow, _ *TodoSupervisionRow, decisions []TodoDecisionRow, _ json.RawMessage, sources []TodoSupervisionRow) (TodoDecisionRow, map[string][]int, error) {
				if len(sources) != 1 || sources[0].TodoID != parentID {
					return TodoDecisionRow{}, nil, fmt.Errorf("unexpected sources: %+v", sources)
				}
				for _, dec := range decisions {
					if dec.ID == intent.ID {
						return dec, map[string][]int{parentID: {0}}, nil
					}
				}
				return TodoDecisionRow{}, nil, ErrTodoStateConflict
			})
		if err != nil {
			t.Fatalf("RecoverTodoCancellation with clock rollback: %v", err)
		}
		wantStamp := revoker.CreatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
		if row.DoneAt == nil || row.DoneBy != DoneByCancelled {
			t.Fatalf("expected cancelled row, got %+v", row)
		}
		if !row.DoneAt.UTC().Equal(wantStamp) || !row.UpdatedAt.UTC().Equal(wantStamp) {
			t.Fatalf("stamp mismatch: done_at=%v updated_at=%v want=%v", row.DoneAt, row.UpdatedAt, wantStamp)
		}
		if !row.DoneAt.After(intent.CreatedAt) || !row.UpdatedAt.After(before.UpdatedAt) {
			t.Fatalf("clock regressed: done_at=%v updated_at=%v intent=%v before=%v", row.DoneAt, row.UpdatedAt, intent.CreatedAt, before.UpdatedAt)
		}
		if row.StateRevision != before.StateRevision+1 {
			t.Fatalf("state_revision=%d want %d", row.StateRevision, before.StateRevision+1)
		}
		if len(updatedSources) != 1 || !updatedSources[0].UpdatedAt.After(base) {
			t.Fatalf("parent supervision not updated monotonically: %+v", updatedSources)
		}
		persisted, err := d.GetTodo(ctx, childID)
		if err != nil {
			t.Fatal(err)
		}
		if persisted.DoneAt == nil || !persisted.DoneAt.UTC().Equal(wantStamp) || !persisted.UpdatedAt.UTC().Equal(wantStamp) {
			t.Fatalf("persisted row mismatch: %+v want=%v", persisted, wantStamp)
		}
	})

	t.Run("completed_with_leftover_start_error_rejected_and_failed_start_allowed", func(t *testing.T) {
		d, ctx := open(t), t.Context()
		base := time.Now().UTC().Truncate(time.Microsecond)
		doneAt := base.Add(time.Second)

		for _, doneBy := range []string{DoneByReview, DoneByAuto, DoneByReported} {
			parentID := "todo_rec_done_p_" + doneBy
			childID := "todo_rec_done_c_" + doneBy
			child := TodoRow{
				ID: childID, Title: "Done child", PartOf: parentID,
				DoneAt: &doneAt, DoneBy: doneBy, StartError: "stale launch error",
				CreatedAt: base, UpdatedAt: doneAt,
			}
			seedRecoverCancelPGFixture(t, d, ctx, parentID, childID, child, base)
			_, _, err := d.RecoverTodoCancellation(ctx, childID, "Try cancel", nil, time.Time{}, false,
				func(cur TodoRow, _ *TodoSupervisionRow, _ []TodoDecisionRow, _ json.RawMessage, _ []TodoSupervisionRow) (TodoDecisionRow, map[string][]int, error) {
					return TodoDecisionRow{ID: "dec_x", TodoID: cur.ID, CreatedAt: doneAt.Add(time.Second)}, map[string][]int{parentID: {0}}, nil
				})
			if !errors.Is(err, ErrTodoStateConflict) {
				t.Fatalf("done_by=%q with start_error: got %v, want ErrTodoStateConflict", doneBy, err)
			}
		}

		// Genuine failed start (DoneBy == "" && StartError != "") remains eligible and cancels with zero-time in-lock stamp.
		const fsParent = "todo_rec_fs_parent"
		const fsChild = "todo_rec_fs_child"
		seedRecoverCancelPGFixture(t, d, ctx, fsParent, fsChild, TodoRow{
			ID: fsChild, Title: "Failed start child", PartOf: fsParent,
			DoneAt: &doneAt, DoneBy: "", StartError: "launch failed",
			CreatedAt: base, UpdatedAt: doneAt,
		}, base)
		fsDec := TodoDecisionRow{
			ID: "dec_fs_ok", TodoID: fsChild, Question: "owner_cancel_intent", Choice: "cancel_follow_up",
			Source: DecisionManual, SourceMessage: "owner-cancel-intent:dec_fs_ok:scope:" + strings.Repeat("b", 64),
			CreatedAt: doneAt.Add(2 * time.Second),
		}
		if ok, err := d.InsertTodoDecision(ctx, fsDec); err != nil || !ok {
			t.Fatalf("seed fs decision: ok=%v err=%v", ok, err)
		}
		row, updatedSources, err := d.RecoverTodoCancellation(ctx, fsChild, "Cancel failed start", nil, time.Time{}, false,
			func(cur TodoRow, _ *TodoSupervisionRow, decisions []TodoDecisionRow, _ json.RawMessage, _ []TodoSupervisionRow) (TodoDecisionRow, map[string][]int, error) {
				for _, dec := range decisions {
					if dec.ID == fsDec.ID {
						return dec, map[string][]int{fsParent: {0}}, nil
					}
				}
				return TodoDecisionRow{}, nil, ErrTodoStateConflict
			})
		if err != nil {
			t.Fatalf("failed-start RecoverTodoCancellation failed: %v", err)
		}
		if row.DoneAt == nil || row.DoneBy != DoneByCancelled || !row.DoneAt.After(fsDec.CreatedAt) || len(updatedSources) != 1 {
			t.Fatalf("unexpected failed-start recovery result: row=%+v sources=%+v", row, updatedSources)
		}
	})

	t.Run("concurrent_recover_supersede_and_issue_no_deadlock", func(t *testing.T) {
		d := open(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		base := time.Now().UTC().Truncate(time.Microsecond)
		const parentID = "todo_rec_race_parent"
		const childID = "todo_rec_race_child"
		seedRecoverCancelPGFixture(t, d, ctx, parentID, childID, TodoRow{
			ID: childID, Title: "Concurrent lock order", PartOf: parentID,
			CreatedAt: base, UpdatedAt: base,
		}, base)
		for i, did := range []string{"dec_r1", "dec_r2"} {
			if ok, err := d.InsertTodoDecision(ctx, TodoDecisionRow{
				ID: did, TodoID: childID, Question: "Q", Choice: "C",
				Source: DecisionManual, CreatedAt: base.Add(time.Duration(i+1) * time.Second),
			}); err != nil || !ok {
				t.Fatalf("seed %s: ok=%v err=%v", did, ok, err)
			}
		}
		cancelDec := TodoDecisionRow{
			ID: "dec_r_cancel", TodoID: childID, Question: "owner_cancel_intent", Choice: "cancel_follow_up",
			Source: DecisionManual, SourceMessage: "owner-cancel-intent:dec_r_cancel:scope:" + strings.Repeat("c", 64),
			CreatedAt: base.Add(5 * time.Second),
		}
		if ok, err := d.InsertTodoDecision(ctx, cancelDec); err != nil || !ok {
			t.Fatalf("seed cancelDec: ok=%v err=%v", ok, err)
		}

		const workers = 9
		start := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, workers*3)
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				for round := range 3 {
					switch idx % 3 {
					case 0:
						sup := "dec_r1"
						if round%2 == 1 {
							sup = ""
						}
						if _, _, err := d.SetTodoDecisionSupersedes(ctx, childID, "dec_r2", sup, base.Add(time.Duration(10+round)*time.Second)); err != nil {
							errCh <- fmt.Errorf("supersede worker %d round %d: %w", idx, round, err)
							return
						}
					case 1:
						id := fmt.Sprintf("dec_r_intent_%d_%d", idx, round)
						_, _, err := d.IssueOwnerCancelIntent(ctx, childID, nil, func(cur TodoRow, decisions []TodoDecisionRow, sources []TodoSupervisionRow) (TodoDecisionRow, bool, error) {
							if len(sources) != 1 {
								return TodoDecisionRow{}, false, ErrTodoSupervisionChanged
							}
							at := MonotonicTodoRecoveryTimestamp(time.Time{}, cur, decisions, TodoDecisionRow{})
							return TodoDecisionRow{
								ID: id, TodoID: childID, Question: "owner_cancel_intent", Choice: "cancel_follow_up",
								Source: DecisionManual, SourceMessage: "owner-cancel-intent:" + id + ":scope:" + strings.Repeat("c", 64),
								CreatedAt: at,
							}, true, nil
						})
						if err != nil {
							errCh <- fmt.Errorf("issue worker %d round %d: %w", idx, round, err)
							return
						}
					case 2:
						_, _, err := d.RecoverTodoCancellation(ctx, childID, "Race cancel", nil, base.Add(-time.Minute), false,
							func(cur TodoRow, _ *TodoSupervisionRow, decisions []TodoDecisionRow, _ json.RawMessage, sources []TodoSupervisionRow) (TodoDecisionRow, map[string][]int, error) {
								if len(sources) != 1 || sources[0].TodoID != parentID {
									return TodoDecisionRow{}, nil, ErrTodoSupervisionChanged
								}
								for _, dec := range decisions {
									if dec.ID == cancelDec.ID {
										return dec, map[string][]int{parentID: {0}}, nil
									}
								}
								return TodoDecisionRow{}, nil, ErrTodoStateConflict
							})
						if err != nil {
							errCh <- fmt.Errorf("recover worker %d round %d: %w", idx, round, err)
							return
						}
					}
				}
			}(i)
		}
		close(start)
		waitGroupBoundedDB(t, &wg, 10*time.Second, "concurrent recover/supersede/issue")
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
		finalRow, err := d.GetTodo(ctx, childID)
		if err != nil {
			t.Fatal(err)
		}
		if finalRow.DoneAt == nil || finalRow.DoneBy != DoneByCancelled || !finalRow.DoneAt.After(cancelDec.CreatedAt) {
			t.Fatalf("unexpected final row after concurrent recovery: %+v", finalRow)
		}
	})
}
