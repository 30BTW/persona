package stoploss

import (
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTryHydrateThrottleRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		st := &flakyStopLossStore{
			failSnap: true,
			snap:     proto.StopLossSnapshot{Revision: 1},
		}
		ctrl := NewController(st, WithClock(func() time.Time { return now }))

		var (
			lastAttempt time.Time
			hasAttempt  bool
			wantCalls   int
			hydrated    bool
		)

		steps := rapid.IntRange(1, 40).Draw(rt, "steps")
		for range steps {
			// Exercise backward jumps, exact boundaries, zero deltas, and forward jumps.
			deltaKind := rapid.IntRange(0, 4).Draw(rt, "deltaKind")
			var minInterval time.Duration
			switch rapid.IntRange(0, 3).Draw(rt, "intervalKind") {
			case 0:
				minInterval = -time.Second
			case 1:
				minInterval = 0
			case 2:
				minInterval = time.Duration(rapid.Int64Range(1, 10_000).Draw(rt, "intervalNs"))
			case 3:
				minInterval = time.Duration(rapid.Int64Range(1, 30).Draw(rt, "intervalSec")) * time.Second
			}

			switch deltaKind {
			case 0: // backward jump
				now = now.Add(-time.Duration(rapid.Int64Range(1, int64(time.Minute)).Draw(rt, "backNs")))
			case 1: // exact same timestamp
			case 2: // exact minInterval - 1ns boundary (when minInterval > 0)
				if hasAttempt && minInterval > 0 {
					now = lastAttempt.Add(minInterval - 1)
				}
			case 3: // exact minInterval boundary (when minInterval > 0)
				if hasAttempt && minInterval > 0 {
					now = lastAttempt.Add(minInterval)
				}
			case 4: // forward jump
				now = now.Add(time.Duration(rapid.Int64Range(1, int64(time.Minute)).Draw(rt, "fwdNs")))
			}

			storeDown := rapid.Bool().Draw(rt, "storeDown")
			st.mu.Lock()
			st.failSnap = storeDown
			st.mu.Unlock()

			got := ctrl.TryHydrate(t.Context(), minInterval)
			if hydrated {
				if !got || st.snapCalls != wantCalls {
					rt.Fatalf("hydrated TryHydrate = %v calls=%d, want true calls=%d", got, st.snapCalls, wantCalls)
				}
				continue
			}

			throttled := minInterval > 0 && hasAttempt && !now.Before(lastAttempt) && now.Sub(lastAttempt) < minInterval
			if throttled {
				if got || st.snapCalls != wantCalls {
					rt.Fatalf("throttled TryHydrate(delta=%v, minInterval=%v) = %v calls=%d, want false calls=%d",
						now.Sub(lastAttempt), minInterval, got, st.snapCalls, wantCalls)
				}
				continue
			}

			wantCalls++
			lastAttempt = now
			hasAttempt = true
			if storeDown {
				if got || st.snapCalls != wantCalls || ctrl.IsHydrated() {
					rt.Fatalf("failed TryHydrate = %v hydrated=%v calls=%d, want false/false/%d",
						got, ctrl.IsHydrated(), st.snapCalls, wantCalls)
				}
			} else {
				hydrated = true
				if !got || st.snapCalls != wantCalls || !ctrl.IsHydrated() {
					rt.Fatalf("succeeded TryHydrate = %v hydrated=%v calls=%d, want true/true/%d",
						got, ctrl.IsHydrated(), st.snapCalls, wantCalls)
				}
			}
		}
	})
}
