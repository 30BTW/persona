package relaypriority

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestWakeBookConcurrentSafety(t *testing.T) {
	var book WakeBook
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	target := [2]string{"mac", "asst-1"}

	var wg sync.WaitGroup
	var succeededMu sync.Mutex
	succeeded := 0
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			now := t0.Add(time.Duration(idx%4) * time.Second)
			ok, _ := book.Begin(target, "sender-1", now, 15*time.Second, 10*time.Minute, 6, 10)
			if ok {
				succeededMu.Lock()
				succeeded++
				succeededMu.Unlock()
				book.Finish(target, "sender-1", now, false)
			}
			_ = book.IsInFlight(target)
			_ = book.IsCoalesced(target, now, 15*time.Second)
			_, _ = book.CheckRate(target, "sender-1", now, 10*time.Minute, 6, 10)
		}(i)
	}
	wg.Wait()
	if succeeded != 1 {
		t.Fatalf("coalescing allowed %d concurrent wakes within window, want 1", succeeded)
	}
}

func TestCountDirectionTurns(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	sent := map[[2]string][]time.Time{
		{"a", "b"}: {t0.Add(time.Minute), t0.Add(3 * time.Minute)},
		{"b", "a"}: {t0.Add(2 * time.Minute), t0.Add(4 * time.Minute)},
	}
	if got := CountDirectionTurns("a", "b", t0.Add(5*time.Minute), time.Hour, nil, sent); got != 4 {
		t.Fatalf("CountDirectionTurns = %d, want 4", got)
	}
	// Owner speaking at t0+3m30s resets earlier turns.
	rounds := map[string]time.Time{"b": t0.Add(3*time.Minute + 30*time.Second)}
	if got := CountDirectionTurns("a", "b", t0.Add(5*time.Minute), time.Hour, rounds, sent); got != 1 {
		t.Fatalf("CountDirectionTurns after owner spoke = %d, want 1", got)
	}
}

func TestResolveLaunchPermissionModeAndListParams(t *testing.T) {
	sentinel := errors.New("invalid")
	if got, err := ResolveLaunchPermissionMode("plan", false, "", "s1", "", sentinel); err != nil || got != "plan" {
		t.Fatalf("plan mode = (%q, %v), want (plan, nil)", got, err)
	}
	if _, err := ResolveLaunchPermissionMode("bypassPermissions", true, "s1", "s1", "prompting", sentinel); !errors.Is(err, sentinel) {
		t.Fatalf("prompting requesting bypass = %v, want invalid", err)
	}
	if got, err := ResolveLaunchPermissionMode("bypassPermissions", true, "s1", "s1", "bypass", sentinel); err != nil || got != "bypassPermissions" {
		t.Fatalf("bypass requesting bypass = (%q, %v), want (bypassPermissions, nil)", got, err)
	}
	if limit, state, err := ParseA2AListParams(0, "", "TASK_STATE_WORKING", sentinel); err != nil || limit != 50 || state != "working" {
		t.Fatalf("ParseA2AListParams = (%d, %q, %v), want (50, working, nil)", limit, state, err)
	}
	if _, _, err := ParseA2AListParams(101, "", "", sentinel); !errors.Is(err, sentinel) {
		t.Fatalf("ParseA2AListParams(101) = %v, want invalid", err)
	}
}
