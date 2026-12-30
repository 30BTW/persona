package turns

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/quiet"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/proto"
)

// A snapshot taken before Inbox I/O is not permission to rewrite or queue a newer turn's signal.
func TestCompletionReplayRejectsStaleLedger(t *testing.T) {
	for _, change := range []string{"machine", "session", "native turn", "judgment", "told", "missing", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			old := TaskTurn{Machine: "box", Session: "session", Key: "turn-a", Seen: time.Now().UTC(),
				Signal: &TurnSignal{Kind: supervisequeue.SigUnjudged, Key: "signal-a", Machine: "box", Detail: "Needs review"}}
			current := old
			sig := *old.Signal
			current.Signal = &sig
			switch change {
			case "machine":
				current.Machine = "other-box"
			case "session":
				current.Session = "other-session"
			case "native turn":
				current.Key = "turn-b"
			case "judgment":
				current.Signal.Key = "signal-b"
			case "told":
				now := time.Now().UTC()
				current.Signal.Told = &now
			}
			st, doc := newMemStore(), TaskTurnsDoc{}
			if change != "missing" {
				doc.Turns = map[string]TaskTurn{"task": current}
			}
			seedTurns(t, st, doc)
			b := newTestLedger(st)
			stored, _, _ := b.Lookup(t.Context(), "task")
			n := 0
			b.Replay("task", old, nil, func(TurnSignal, string, string, []UnlinkedPane) { n++ })
			got, exists, _ := b.Lookup(t.Context(), "task")
			if change == "missing" {
				if exists {
					t.Fatal("replay created a ledger entry")
				}
			} else if !reflect.DeepEqual(got, stored) {
				t.Fatalf("replay changed the ledger: got=%+v want=%+v", got, stored)
			}
			want := 0
			if change == "unchanged" {
				want = 1
			}
			if n != want {
				t.Fatalf("queued %d signals, want %d", n, want)
			}
		})
	}
}

// The expiry mechanics live in task/quiet's TestLookupExpiryDropsOldEntries. The ledger's first load restores the
// fresh verdict and skips the one past its keep.
func TestQuietTurnsExpire(t *testing.T) {
	st, book := newMemStore(), &quiet.Book{}
	seedTurns(t, st, TaskTurnsDoc{Since: time.Now().UTC(), Turns: map[string]TaskTurn{
		"todo_old": {Machine: "mac", Session: "a", State: Interrupted, Silent: proto.TurnErrorNoOutput, At: time.Now().Add(-quiet.QuietMarkKeep - time.Hour)},
		"todo_new": {Machine: "mac", Session: "b", State: Interrupted, Silent: proto.TurnErrorNoOutput, At: time.Now()},
	}})
	b := New(func() roundbind.RoundStore { return st }, &roundbind.Judging{}, &roundbind.RecoverGate{}, book, nil, t.Logf, nil, nil, nil)
	if _, ok, _ := b.Lookup(t.Context(), "todo_new"); !ok {
		t.Fatal("first load did not read the ledger")
	}
	got := book.ForMachine("mac")
	if len(got) != 1 || got["b"].Kind() == "" {
		t.Fatalf("restored %+v, want b only", got)
	}
}

func TestInboxNoOutputRetryBudgetSurvivesLedgerReload(t *testing.T) {
	ctx, st := t.Context(), newMemStore()
	b := newTestLedger(st)
	if dup, err := b.RecordInboxEvent(ctx, TaskInboxEvent{ID: "review-1", Todo: "todo", Machine: "box", Session: "s1", Prompt: "Please fix it."}); dup || err != nil {
		t.Fatalf("record: duplicate=%v, %v", dup, err)
	}
	if _, _, retry, failed, err := b.EndInboxTurn(ctx, "todo", "box", "s1", "Please fix it.", "empty-1", true); err != nil || len(retry) != 1 || len(failed) != 0 {
		t.Fatalf("the first empty turn: retry=%v failed=%v %v", retry, failed, err)
	}
	// Force the next completion to read its provenance and attempt from the store.
	b = newTestLedger(st)
	if _, _, retry, failed, err := b.EndInboxTurn(ctx, "todo", "box", "s1", "Please fix it.", "empty-2", true); err != nil || len(retry) != 0 || len(failed) != 1 {
		t.Fatalf("reload forgot the retry budget: retry=%v failed=%v %v", retry, failed, err)
	}
}

func TestNativeLoopNoopSignalRequiresBothThresholds(t *testing.T) {
	ctx, b := t.Context(), newTestLedger(newMemStore())
	row := proto.Session{MachineID: "box", SessionID: "s1"}
	linked := func(machine, session string) bool { return machine == "box" && session == "s1" }
	at := time.Now().UTC()
	round := func(i int, fire, end time.Time, state, evidence string) (TaskTurn, bool) {
		items := []proto.Item{{ID: fmt.Sprintf("fire-%d", i), Kind: proto.KindText, Role: "user", NativeLoopID: "job-1", TS: fire}}
		return b.Take(ctx, "todo", nil, row, items, TurnClose{Key: fmt.Sprintf("loop-%d", i), At: end}, true, fire, state, "", evidence, nil)
	}
	for i, offset := range []time.Duration{0, 30, 60, 90, 179, 179, 180, 210} {
		fire := at.Add(offset*time.Minute + time.Duration(i)*2*time.Millisecond)
		end := fire.Add(time.Millisecond)
		row.Rev++
		turn, again := round(i, fire, end, LoopNoop, "same evidence")
		if again || turn.LoopNoop == nil || turn.LoopNoop.Count != i+1 {
			t.Fatalf("round %d was miscounted: %+v", i+1, turn.LoopNoop)
		}
		if replay, again := round(i, fire, end, LoopNoop, "same evidence"); !again || replay.LoopNoop.Count != i+1 {
			t.Fatalf("round %d replay was counted: %+v", i+1, replay.LoopNoop)
		}
		if ok := LoopNoopStreakActive(true, turn, nil, linked); ok != (i >= 6) {
			t.Fatalf("wrong threshold at round %d and %v: %v", i+1, end.Sub(at), ok)
		}
	}
	fire := at.Add(4 * time.Hour)
	row.Rev++
	if turn, _ := round(8, fire, fire.Add(time.Second), Done, ""); LoopNoopStreakActive(true, turn, nil, linked) {
		t.Fatalf("progress did not retire the streak: %+v", turn.LoopNoop)
	}
}

func TestPlaceholderStreakLifecycleCleanupAndConcurrency(t *testing.T) {
	// Verify close, reopen and pruning clear persisted placeholder state and failure counters safely under concurrency.
	ctx, b := context.Background(), newTestLedger(newMemStore())
	at := time.Now().UTC()
	row := proto.Session{MachineID: "box", SessionID: "s1"}
	commit := func(id, key string) {
		b.CommitPlaceholder(ctx, id, row, nil, TurnClose{Key: key, At: at}, at, &PlaceholderStreak{Since: at, Count: 1, Resumes: 1}, nil)
	}
	commit("todo", "ph-life-1")
	if e, _, _ := b.Lookup(ctx, "todo"); e.State != Placeholder || e.Placeholder == nil {
		t.Fatalf("expected placeholder entry on ledger: %+v", e)
	}

	// Reopen invalidates streak without leaving stale placeholder state.
	b.ClearPlaceholder(ctx, "todo", false)
	if e, _, _ := b.Lookup(ctx, "todo"); e.State != Before || e.Placeholder != nil {
		t.Fatalf("reopen clear left placeholder state: %+v", e)
	}

	// Close removes the placeholder ledger entry completely (and pruning removes closed tasks too).
	commit("todo", "ph-life-2")
	b.ClearPlaceholder(ctx, "todo", true)
	if e, ok, _ := b.Lookup(ctx, "todo"); ok {
		t.Fatalf("closing todo left placeholder entry on ledger: %+v", e)
	}

	// Concurrent state updates and cleanup must remain race-free.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			id := fmt.Sprintf("todo-race-%d", i%3)
			commit(id, fmt.Sprintf("k-%d", i))
			b.ClearPlaceholder(ctx, id, i%2 == 0)
			ids, _ := b.PruneCandidates(ctx)
			b.PruneClosed(ctx, time.Now(), ids, map[[2]string]bool{})
		})
	}
	wg.Wait()
}
