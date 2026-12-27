package relaypriority

import (
	"strconv"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// A successful wake keeps its coalesce marker for the coalesce window. Once
// that window has elapsed the marker can no longer block a wake, so bookkeeping
// must drop it; otherwise every woken target stays in the map for the process
// lifetime even though the rate and coalesce windows have long passed.
func TestWakeBookDropsExpiredCoalesceMarkers(t *testing.T) {
	var book WakeBook
	coalesce := 15 * time.Second
	window := 10 * time.Minute
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	first := [2]string{"box", "assistant-1"}
	ok, _ := book.Begin(first, "sender", t0, coalesce, window, 6, 10)
	if !ok {
		t.Fatal("first begin must proceed")
	}
	book.Finish(first, "sender", t0, false)

	second := [2]string{"box", "assistant-2"}
	late := t0.Add(time.Hour)
	ok, _ = book.Begin(second, "sender", late, coalesce, window, 6, 10)
	if !ok {
		t.Fatal("begin for a different target after the window must proceed")
	}
	if _, stale := book.lastWake[first]; stale {
		t.Fatal("expired coalesce marker for assistant-1 was retained")
	}
	if _, fresh := book.lastWake[second]; !fresh {
		t.Fatal("marker for the current wake must be retained")
	}
}

// TestWakeBookMarkerBound drives rounds of begin/finish with the clock jumping
// past the coalesce window between rounds. The marker table must never retain
// an expired entry and must stay bounded by the targets inside the window.
// Coverage counters make the property fail if the schedule never exercises
// coalescing, clock advancement, or the sweep.
func TestWakeBookMarkerBound(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		const targets = 5
		coalesce := 15 * time.Second
		window := 10 * time.Minute
		// Rate caps are high on purpose: this model covers coalesce markers,
		// while the rate-window math is covered by the wake wrapper tests.
		targetMax, senderMax := 1000, 1000
		base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

		var book WakeBook
		now := base
		rounds := rapid.IntRange(6, 12).Draw(rt, "rounds")
		attempts, coalesced, sweeps := 0, 0, 0
		seen := map[[2]string]bool{}

		for round := range rounds {
			target := [2]string{"box", "assistant-" + strconv.Itoa(round%targets)}
			seen[target] = true

			staleBefore := 0
			for _, at := range book.lastWake {
				if now.Sub(at) >= coalesce {
					staleBefore++
				}
			}

			ok, _ := book.Begin(target, "sender", now, coalesce, window, targetMax, senderMax)
			if staleBefore > 0 {
				sweeps++
			}
			if !ok {
				rt.Fatalf("round %d begin for %v must proceed after the clock jump", round, target)
			}
			attempts++

			// A second immediate begin for the same target is coalesced.
			if ok, reason := book.Begin(target, "sender", now.Add(time.Second), coalesce, window, targetMax, senderMax); ok || reason == "" {
				rt.Fatalf("round %d second begin must be coalesced, ok=%v reason=%q", round, ok, reason)
			}
			coalesced++

			book.Finish(target, "sender", now, false)

			for key, at := range book.lastWake {
				if now.Sub(at) >= coalesce {
					rt.Fatalf("marker for %v retained past coalesce window", key)
				}
			}

			// Advance past the window before the next round so its begin sweeps.
			now = now.Add(coalesce + time.Duration(rapid.IntRange(1, 60).Draw(rt, "extra-seconds"))*time.Second)
		}

		if attempts != rounds {
			rt.Fatalf("successful begins = %d, want %d", attempts, rounds)
		}
		if coalesced != rounds {
			rt.Fatalf("coalesced begins = %d, want %d", coalesced, rounds)
		}
		if len(seen) < 2 {
			rt.Fatalf("only %d distinct targets touched", len(seen))
		}
		if sweeps == 0 {
			rt.Fatal("no round reaped an expired marker; sweep path not covered")
		}
		if len(book.lastWake) > targets {
			rt.Fatalf("marker table grew to %d entries for %d targets", len(book.lastWake), targets)
		}
	})
}
