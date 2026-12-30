package turns

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

func TestSettleReceiptsMarksReceiptsWithoutSuppressingSiblingReport(t *testing.T) {
	ctx := context.Background()
	work := time.Unix(7000, 0).UTC()
	reportAt := work.Add(30 * time.Second)
	idleAt := work.Add(time.Minute)
	workKey := work.Format(time.RFC3339Nano)

	makeIdleBatch := func(todo string) Batch {
		r := NewReceipt(todo, "idle", workKey, "", "")
		scoped := supervisequeue.NewTurnScoped(todo, workKey, false, true, work, idleAt)
		return NewBatch([]Receipt{r}, []Said{NewSaid(r, "m", "s1", true, work, scoped)})
	}
	reportSaid := func(todo string) Said {
		repKey := reportAt.Format(time.RFC3339Nano)
		r := NewReceipt(todo, "report", repKey, "", "")
		scoped := supervisequeue.NewTurnScoped(todo, repKey, true, false, reportAt, reportAt)
		return NewSaid(r, "m", "s1", false, reportAt, scoped)
	}

	t.Run("settled_on_untouched_ledger", func(t *testing.T) {
		st := newMemStore()
		seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{
			"todo_defer": {
				Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
				Signal: &TurnSignal{Kind: "idle", Key: workKey, Machine: "m", Session: "s1"},
			},
		}})
		b := newTestLedger(st) // intentionally untouched (!b.loaded)

		b.SettleReceipts(ctx, makeIdleBatch("todo_defer"), Batch{})

		e, ok, _ := b.Lookup(ctx, "todo_defer")
		if !ok || e.Signal == nil || e.Signal.Told == nil || e.Signal.TakenBack {
			t.Fatalf("settled signal receipt = %+v, want Told != nil and TakenBack == false", e.Signal)
		}
		if _, suppressed := b.SignalNotice(ctx, reportSaid("todo_defer"), false); suppressed {
			t.Fatal("settled idle receipt must not suppress sibling sigReport from the same turn")
		}
		if raw := string(st.getRaw(Key)); strings.Contains(raw, `"turn_handled"`) {
			t.Fatalf("SettleReceipts unexpectedly wrote turn_handled: %s", raw)
		}
	})

	t.Run("taken_back_marks_taken_back_without_suppressing_sibling", func(t *testing.T) {
		st := newMemStore()
		seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{
			"todo_back": {
				Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
				Signal: &TurnSignal{Kind: "idle", Key: workKey, Machine: "m", Session: "s1"},
			},
		}})
		b := newTestLedger(st)

		b.SettleReceipts(ctx, Batch{}, makeIdleBatch("todo_back"))

		e, ok, _ := b.Lookup(ctx, "todo_back")
		if !ok || e.Signal == nil || e.Signal.Told == nil || !e.Signal.TakenBack {
			t.Fatalf("taken-back signal receipt = %+v, want Told != nil and TakenBack == true", e.Signal)
		}
		if _, suppressed := b.SignalNotice(ctx, reportSaid("todo_back"), false); suppressed {
			t.Fatal("taken-back idle must not suppress sibling sigReport from the same turn")
		}
		if raw := string(st.getRaw(Key)); strings.Contains(raw, `"turn_handled"`) {
			t.Fatalf("SettleReceipts unexpectedly wrote turn_handled: %s", raw)
		}
	})

	t.Run("atomic_settled_and_taken_back_in_single_save", func(t *testing.T) {
		st := newMemStore()
		seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{
			"todo_defer": {
				Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
				Signal: &TurnSignal{Kind: "idle", Key: workKey, Machine: "m", Session: "s1"},
			},
			"todo_back": {
				Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
				Signal: &TurnSignal{Kind: "idle", Key: workKey, Machine: "m", Session: "s1"},
			},
		}})
		b := newTestLedger(st)

		b.SettleReceipts(ctx, makeIdleBatch("todo_defer"), makeIdleBatch("todo_back"))

		if st.puts != 1 {
			t.Fatalf("SettleReceipts wrote %d times, want 1 atomic save", st.puts)
		}
		eDefer, _, _ := b.Lookup(ctx, "todo_defer")
		if eDefer.Signal == nil || eDefer.Signal.Told == nil || eDefer.Signal.TakenBack {
			t.Fatalf("todo_defer receipt = %+v, want Told != nil and TakenBack == false", eDefer.Signal)
		}
		eBack, _, _ := b.Lookup(ctx, "todo_back")
		if eBack.Signal == nil || eBack.Signal.Told == nil || !eBack.Signal.TakenBack {
			t.Fatalf("todo_back receipt = %+v, want Told != nil and TakenBack == true", eBack.Signal)
		}
		if _, suppressed := b.SignalNotice(ctx, reportSaid("todo_defer"), false); suppressed {
			t.Fatal("settled todo_defer suppressed sibling sigReport")
		}
		if _, suppressed := b.SignalNotice(ctx, reportSaid("todo_back"), false); suppressed {
			t.Fatal("taken-back todo_back suppressed sibling sigReport")
		}
	})

	t.Run("taken_back_does_not_downgrade_already_told_receipt", func(t *testing.T) {
		st := newMemStore()
		earlier := work.Add(2 * time.Minute)
		seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{
			"todo_told": {
				Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
				Signal: &TurnSignal{Kind: "idle", Key: workKey, Machine: "m", Session: "s1", Told: &earlier},
			},
		}})
		b := newTestLedger(st)

		b.SettleReceipts(ctx, Batch{}, makeIdleBatch("todo_told"))

		if st.puts != 0 {
			t.Fatalf("SettleReceipts wrote %d times for already-told signal, want 0", st.puts)
		}
		e, _, _ := b.Lookup(ctx, "todo_told")
		if e.Signal == nil || e.Signal.Told == nil || !e.Signal.Told.Equal(earlier) || e.Signal.TakenBack {
			t.Fatalf("already-told signal was altered: %+v", e.Signal)
		}
	})

	t.Run("empty_receipts_is_noop_without_loading_or_writing_turn_handled", func(t *testing.T) {
		st := newMemStore()
		b := newTestLedger(st)
		reportOnly := NewBatch(nil, []Said{reportSaid("todo_report_only")})

		b.SettleReceipts(ctx, reportOnly, Batch{})

		if st.settingReads != 0 || st.puts != 0 {
			t.Fatalf("empty-receipts SettleReceipts did reads=%d puts=%d, want 0, 0", st.settingReads, st.puts)
		}
		if _, suppressed := b.SignalNotice(ctx, reportSaid("todo_report_only"), false); suppressed {
			t.Fatal("empty-receipts SettleReceipts recorded TurnHandled")
		}
	})

	t.Run("save_failure_rolls_back_in_memory_receipts", func(t *testing.T) {
		st := &failPutStore{memStore: newMemStore()}
		seedTurns(t, st.memStore, TaskTurnsDoc{Turns: map[string]TaskTurn{
			"todo_fail": {
				Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
				Signal: &TurnSignal{Kind: "idle", Key: workKey, Machine: "m", Session: "s1"},
			},
		}})
		b := newTestLedger(st)
		st.fail.Store(true)

		b.SettleReceipts(ctx, makeIdleBatch("todo_fail"), Batch{})

		e, ok, _ := b.Lookup(ctx, "todo_fail")
		if !ok || e.Signal == nil || e.Signal.Told != nil || e.Signal.TakenBack {
			t.Fatalf("failed save left mutated in-memory receipt: %+v", e.Signal)
		}

		st.fail.Store(false)
		b.SettleReceipts(ctx, makeIdleBatch("todo_fail"), Batch{})
		e, _, _ = b.Lookup(ctx, "todo_fail")
		if e.Signal == nil || e.Signal.Told == nil || e.Signal.TakenBack {
			t.Fatalf("retry after store recovery = %+v, want Told != nil and TakenBack == false", e.Signal)
		}
		if _, suppressed := b.SignalNotice(ctx, reportSaid("todo_fail"), false); suppressed {
			t.Fatal("retried SettleReceipts suppressed sibling sigReport")
		}
	})

	t.Run("remember_told_still_records_turn_handled", func(t *testing.T) {
		st := newMemStore()
		seedTurns(t, st, TaskTurnsDoc{Turns: map[string]TaskTurn{
			"todo_sent": {
				Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
				Signal: &TurnSignal{Kind: "idle", Key: workKey, Machine: "m", Session: "s1"},
			},
		}})
		b := newTestLedger(st)

		b.RememberTold(ctx, makeIdleBatch("todo_sent"))

		e, ok, _ := b.Lookup(ctx, "todo_sent")
		if !ok || e.Signal == nil || e.Signal.Told == nil || e.Signal.TakenBack {
			t.Fatalf("RememberTold signal receipt = %+v, want Told != nil and TakenBack == false", e.Signal)
		}
		if _, suppressed := b.SignalNotice(ctx, reportSaid("todo_sent"), false); !suppressed {
			t.Fatal("delivered idle must still suppress a late duplicate sigReport from the same turn")
		}
	})
}

func TestSettleReceiptsAndRememberToldConcurrentRace(t *testing.T) {
	ctx := context.Background()
	work := time.Unix(8000, 0).UTC()
	reportAt := work.Add(30 * time.Second)
	idleAt := work.Add(time.Minute)
	workKey := work.Format(time.RFC3339Nano)
	repKey := reportAt.Format(time.RFC3339Nano)

	const pairs = 12
	turnsMap := make(map[string]TaskTurn, pairs*3)
	for i := range pairs {
		for _, prefix := range []string{"defer", "back", "told"} {
			id := fmt.Sprintf("todo_%s_%d", prefix, i)
			turnsMap[id] = TaskTurn{
				Machine: "m", Session: "s1", Key: "k1", State: Done, Work: work,
				Signal: &TurnSignal{Kind: "idle", Key: workKey, Machine: "m", Session: "s1"},
			}
		}
	}
	st := newMemStore()
	seedTurns(t, st, TaskTurnsDoc{Turns: turnsMap})
	b := newTestLedger(st)

	idleBatch := func(todo string) Batch {
		r := NewReceipt(todo, "idle", workKey, "", "")
		scoped := supervisequeue.NewTurnScoped(todo, workKey, false, true, work, idleAt)
		return NewBatch([]Receipt{r}, []Said{NewSaid(r, "m", "s1", true, work, scoped)})
	}
	reportOf := func(todo string) Said {
		r := NewReceipt(todo, "report", repKey, "", "")
		scoped := supervisequeue.NewTurnScoped(todo, repKey, true, false, reportAt, reportAt)
		return NewSaid(r, "m", "s1", false, reportAt, scoped)
	}

	var wg sync.WaitGroup
	for i := range pairs {
		deferID := fmt.Sprintf("todo_defer_%d", i)
		backID := fmt.Sprintf("todo_back_%d", i)
		toldID := fmt.Sprintf("todo_told_%d", i)
		wg.Add(4)
		go func() {
			defer wg.Done()
			b.SettleReceipts(ctx, idleBatch(deferID), idleBatch(backID))
		}()
		go func() {
			defer wg.Done()
			b.RememberTold(ctx, idleBatch(toldID))
		}()
		go func() {
			defer wg.Done()
			_, _ = b.SignalNotice(ctx, reportOf(deferID), false)
			_, _ = b.SignalNotice(ctx, reportOf(backID), false)
			_, _ = b.SignalNotice(ctx, reportOf(toldID), false)
		}()
		go func() {
			defer wg.Done()
			_, _, _ = b.Lookup(ctx, deferID)
			_, _, _ = b.Lookup(ctx, toldID)
		}()
	}
	wg.Wait()

	for i := range pairs {
		deferID := fmt.Sprintf("todo_defer_%d", i)
		backID := fmt.Sprintf("todo_back_%d", i)
		toldID := fmt.Sprintf("todo_told_%d", i)
		if e, ok, _ := b.Lookup(ctx, deferID); !ok || e.Signal == nil || e.Signal.Told == nil || e.Signal.TakenBack {
			t.Fatalf("%s receipt = %+v, want Told != nil and TakenBack == false", deferID, e.Signal)
		}
		if e, ok, _ := b.Lookup(ctx, backID); !ok || e.Signal == nil || e.Signal.Told == nil || !e.Signal.TakenBack {
			t.Fatalf("%s receipt = %+v, want Told != nil and TakenBack == true", backID, e.Signal)
		}
		if _, suppressed := b.SignalNotice(ctx, reportOf(deferID), false); suppressed {
			t.Fatalf("%s suppressed sibling report after SettleReceipts", deferID)
		}
		if _, suppressed := b.SignalNotice(ctx, reportOf(backID), false); suppressed {
			t.Fatalf("%s suppressed sibling report after SettleReceipts(takenBack)", backID)
		}
		if _, suppressed := b.SignalNotice(ctx, reportOf(toldID), false); !suppressed {
			t.Fatalf("%s did not suppress late sibling report after RememberTold", toldID)
		}
	}
}
