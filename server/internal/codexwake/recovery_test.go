package codexwake

import (
	"context"
	"errors"
	"testing"
	"time"
)

type memoryStore struct {
	rows   map[string]State
	fences map[string]string
}

func (s *memoryStore) GetCodexWakeFence(_ context.Context, machine, session string) (string, time.Time, error) {
	return s.fences[machine+"\x00"+session], time.Time{}, nil
}

func (s *memoryStore) SetCodexWakeFence(_ context.Context, machine, session, generation string, _ time.Time) error {
	if s.fences == nil {
		s.fences = map[string]string{}
	}
	s.fences[machine+"\x00"+session] = generation
	return nil
}

func (s *memoryStore) GetCodexWakeRecovery(_ context.Context, machine, session string) (State, bool, error) {
	row, ok := s.rows[machine+"\x00"+session]
	return row, ok, nil
}

func (s *memoryStore) PutCodexWakeRecovery(_ context.Context, row State) error {
	if s.rows == nil {
		s.rows = map[string]State{}
	}
	s.rows[string(row.MachineID)+"\x00"+string(row.SessionID)] = row
	return nil
}

func (s *memoryStore) DueCodexWakeRecoveries(_ context.Context, now time.Time, _ int) ([]State, error) {
	var out []State
	for _, row := range s.rows {
		if !row.Done && row.Attempts > 0 && !row.NextAttemptAt.After(now) {
			out = append(out, row)
		}
	}
	return out, nil
}

func TestRecoverContinuesAttemptBudgetAcrossRestart(t *testing.T) {
	ctx := context.Background()
	store := &memoryStore{}
	k := Key{Machine: "box", Session: "s1"}
	generation := "wake:park-1"
	ctx, cancel := context.WithCancel(ctx)
	var first Book
	calls := 0
	_, err := first.Recover(ctx, store, k, generation, time.Hour, func(context.Context, int) error {
		calls++
		cancel()
		return errors.New("dialog open")
	})
	cancel()
	if err == nil || calls != 1 {
		t.Fatalf("first process calls=%d err=%v", calls, err)
	}
	ctx = context.Background()
	row, _, _ := store.GetCodexWakeRecovery(ctx, string(k.Machine), string(k.Session))
	row.NextAttemptAt = time.Now().Add(-time.Second)
	_ = store.PutCodexWakeRecovery(ctx, row)
	var restarted Book
	result, err := restarted.Recover(ctx, store, k, generation, time.Millisecond, func(context.Context, int) error {
		calls++
		return nil
	})
	if err != nil || calls != 2 || result.State.Attempts != 2 || !result.State.Done {
		t.Fatalf("restart result=%+v calls=%d err=%v", result, calls, err)
	}
	var third Book
	_, err = third.Recover(ctx, store, k, generation, time.Millisecond, func(context.Context, int) error {
		t.Fatal("successful episode ran again")
		return nil
	})
	if err != nil {
		t.Fatalf("completed success returned error: %v", err)
	}
}

// A wake that is about to be delivered reads the live goal again even after this episode's resume succeeded: the goal
// can have been paused again since (#33849). A terminal failure still answers from its record.
func TestRecoverLiveRunsAFinishedEpisodeAgain(t *testing.T) {
	ctx := context.Background()
	store := &memoryStore{}
	k := Key{Machine: "box", Session: "s1"}
	calls := 0
	ok := func(context.Context, int) error { calls++; return nil }
	for i, live := range []bool{false, false, true, true} {
		result, err := new(Book).RecoverLive(ctx, store, k, "wake:park-1", time.Millisecond, live, ok)
		if err != nil || !result.State.Done || result.State.Attempts != 1 || result.Alert {
			t.Fatalf("pass %d: result=%+v err=%v", i, result, err)
		}
	}
	if calls != 3 {
		t.Fatalf("calls=%d, want the first run and one per live wake", calls)
	}
	failing := Key{Machine: "box", Session: "s2"}
	fail := func(context.Context, int) error { calls++; return errors.New("dialog open") }
	if _, err := new(Book).RecoverLive(ctx, store, failing, "wake:park-2", time.Millisecond, true, fail); err == nil || calls != 6 {
		t.Fatalf("failing episode calls=%d err=%v, want three attempts", calls, err)
	}
	if _, err := new(Book).RecoverLive(ctx, store, failing, "wake:park-2", time.Millisecond, true, fail); err == nil || calls != 6 {
		t.Fatalf("a live wake reran a terminal failure: calls=%d err=%v", calls, err)
	}
}

func TestKnownDurableEpisodeOnlyWhileUnresolvedOrFailed(t *testing.T) {
	ctx := context.Background()
	store := &memoryStore{}
	k := Key{Machine: "box", Session: "s1"}
	var b Book
	known, err := b.Known(ctx, store, k)
	if err != nil || known {
		t.Fatalf("empty history known=%t err=%v", known, err)
	}
	row := State{MachineID: k.Machine, SessionID: k.Session, Generation: "wake:1", Attempts: 1, Done: true, Alerted: true}
	if err := store.PutCodexWakeRecovery(ctx, row); err != nil {
		t.Fatal(err)
	}
	known, err = b.Known(ctx, store, k)
	if err != nil || known {
		t.Fatalf("successful history known=%t err=%v", known, err)
	}
	row.LastError = "dialog"
	if err := store.PutCodexWakeRecovery(ctx, row); err != nil {
		t.Fatal(err)
	}
	known, err = b.Known(ctx, store, k)
	if err != nil || !known {
		t.Fatalf("terminal failure known=%t err=%v", known, err)
	}
}

func TestRecoverTerminalFailureSurvivesRestartAndOnlyNewExplicitWakeGetsBudget(t *testing.T) {
	ctx := context.Background()
	store := &memoryStore{}
	k := Key{Machine: "box", Session: "s1"}
	generation := "wake:park-1"
	calls := 0
	for process := 0; process < 3; process++ {
		if process > 0 {
			row, _, _ := store.GetCodexWakeRecovery(ctx, string(k.Machine), string(k.Session))
			row.NextAttemptAt = time.Now().Add(-time.Second)
			_ = store.PutCodexWakeRecovery(ctx, row)
		}
		processCtx, cancel := context.WithCancel(ctx)
		var b Book
		result, err := b.Recover(processCtx, store, k, generation, time.Hour, func(context.Context, int) error {
			calls++
			if calls < 3 {
				cancel()
			}
			return errors.New("permission dialog")
		})
		cancel()
		if err == nil {
			t.Fatalf("process %d unexpectedly succeeded", process)
		}
		if process < 2 && result.State.Done {
			t.Fatalf("process %d ended before three attempts", process)
		}
		if process == 2 && (!result.Alert || result.State.Attempts != 3) {
			t.Fatalf("terminal result=%+v", result)
		}
	}
	if calls != 3 {
		t.Fatalf("calls=%d, want 3 across restarts", calls)
	}
	var b Book
	if _, err := b.Recover(ctx, store, k, generation, time.Millisecond, func(context.Context, int) error {
		t.Fatal("terminal episode retried")
		return nil
	}); err == nil {
		t.Fatal("terminal failure was forgotten")
	}
	next, err := b.RetryGeneration(ctx, store, k)
	if err != nil || next != generation+":retry2" {
		t.Fatalf("next generation=%q err=%v", next, err)
	}
}
