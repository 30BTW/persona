package roundread

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestCollectBoundedConcurrencyPreservesOrderAndPartialSkips(t *testing.T) {
	const maxConc = 4
	items := []int{0, 1, 2, 3, 4, 5, 6}

	var inFlight atomic.Int64
	var maxSeen atomic.Int64
	var othersDone atomic.Int64
	fourActive := make(chan struct{})
	var fourOnce sync.Once
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once

	got := Collect(t.Context(), items, maxConc, func(ctx context.Context, item int) (int, bool) {
		cur := inFlight.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		if cur == maxConc {
			fourOnce.Do(func() { close(fourActive) })
		}
		if item == 0 {
			// Force item 0 to complete after all other items finish; output must still place it first.
			select {
			case <-releaseFirst:
			case <-time.After(2 * time.Second):
				t.Errorf("timed out waiting for other items to finish before item 0")
				return 0, false
			case <-ctx.Done():
				return 0, false
			}
		} else {
			select {
			case <-fourActive:
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
				return 0, false
			}
			defer func() {
				if othersDone.Add(1) == int64(len(items)-1) {
					releaseOnce.Do(func() { close(releaseFirst) })
				}
			}()
		}
		if item == 2 || item == 5 {
			return 0, false
		}
		return item * 10, true
	})

	if peak := maxSeen.Load(); peak < 2 || peak > maxConc {
		t.Fatalf("peak concurrency = %d, want in [2, %d]", peak, maxConc)
	}
	want := []int{0, 10, 30, 40, 60}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCollectContextCancellationStopsDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var started atomic.Int64

	got := Collect(ctx, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, 4, func(ctx context.Context, _ int) (int, bool) {
		if started.Add(1) == 1 {
			cancel()
		}
		<-ctx.Done()
		return 0, false
	})
	if len(got) != 0 {
		t.Fatalf("expected empty result on cancellation, got %v", got)
	}
	if n := started.Load(); n > 4 {
		t.Fatalf("dispatched %d calls after cancel, want <= 4", n)
	}
}

func TestCollectSingleAndEmpty(t *testing.T) {
	if got := Collect(t.Context(), []int(nil), 4, func(context.Context, int) (int, bool) {
		t.Fatal("unexpected call on empty slice")
		return 0, false
	}); len(got) != 0 {
		t.Fatalf("empty got %v", got)
	}
	got := Collect(t.Context(), []int{7}, 4, func(_ context.Context, v int) (int, bool) {
		return v + 1, true
	})
	if !slices.Equal(got, []int{8}) {
		t.Fatalf("single got %v, want [8]", got)
	}
}

func TestCollectForwardsWorkerPanic(t *testing.T) {
	defer func() {
		r := recover()
		if r != "worker-boom" {
			t.Fatalf("recovered panic = %v, want %q", r, "worker-boom")
		}
	}()
	_ = Collect(t.Context(), []int{0, 1, 2, 3, 4, 5}, 4, func(_ context.Context, item int) (int, bool) {
		if item == 2 {
			panic("worker-boom")
		}
		return item, true
	})
	t.Fatal("expected Collect to re-panic on caller goroutine")
}

type collectPanicWitness struct{ idx int }

func TestCollectBoundedProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 16).Draw(rt, "n")
		maxConc := rapid.IntRange(-2, 12).Draw(rt, "maxConc")
		items := make([]int, n)
		skips := make([]bool, n)
		for i := range n {
			items[i] = i
			skips[i] = rapid.Bool().Draw(rt, "skip")
		}
		effConc := 1
		if n > 1 && maxConc > 1 {
			effConc = min(n, maxConc)
		}

		mode := rapid.IntRange(0, 2).Draw(rt, "mode")
		if n == 0 {
			mode = 0
		}

		var inFlight, peakInFlight atomic.Int64
		trackEnter := func() {
			cur := inFlight.Add(1)
			for {
				prev := peakInFlight.Load()
				if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
		}

		switch mode {
		case 0: // Normal execution with deterministic out-of-order completion barrier (no sleeps).
			slowIdx := -1
			if effConc >= 2 && n >= 2 {
				slowIdx = rapid.IntRange(0, n-1).Draw(rt, "slowIdx")
			}
			releaseSlow := make(chan struct{})
			var releaseOnce sync.Once

			got := Collect(context.Background(), items, maxConc, func(_ context.Context, idx int) (int, bool) {
				trackEnter()
				defer inFlight.Add(-1)
				if idx == slowIdx {
					select {
					case <-releaseSlow:
					case <-time.After(2 * time.Second):
						rt.Fatalf("deadlock waiting for slowIdx=%d (n=%d maxConc=%d)", slowIdx, n, maxConc)
					}
				} else if slowIdx >= 0 {
					defer releaseOnce.Do(func() { close(releaseSlow) })
				}
				if skips[idx] {
					return 0, false
				}
				return idx*10 + 1, true
			})

			if peak := peakInFlight.Load(); peak > int64(effConc) {
				rt.Fatalf("peak concurrency = %d > effConc %d (n=%d maxConc=%d)", peak, effConc, n, maxConc)
			}
			var want []int
			for i := range n {
				if !skips[i] {
					want = append(want, i*10+1)
				}
			}
			if !slices.Equal(got, want) {
				rt.Fatalf("got %v, want %v (n=%d maxConc=%d slowIdx=%d)", got, want, n, maxConc, slowIdx)
			}

		case 1: // Context cancellation mid-run propagates to workers and preserves slot order of partial output.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cancelOn := rapid.IntRange(1, n).Draw(rt, "cancelOn")
			var started atomic.Int64

			got := Collect(ctx, items, maxConc, func(c context.Context, idx int) (int, bool) {
				trackEnter()
				defer inFlight.Add(-1)
				if int(started.Add(1)) == cancelOn {
					cancel()
					return 0, false
				}
				if c.Err() != nil || skips[idx] {
					return 0, false
				}
				return idx, true
			})

			if peak := peakInFlight.Load(); peak > int64(effConc) {
				rt.Fatalf("cancel peak concurrency = %d > effConc %d", peak, effConc)
			}
			for i := 1; i < len(got); i++ {
				if got[i] <= got[i-1] {
					rt.Fatalf("canceled partial output out of order: %v", got)
				}
			}
			for _, idx := range got {
				if skips[idx] {
					rt.Fatalf("skipped item %d leaked into canceled output %v", idx, got)
				}
			}

		case 2: // Worker panic is forwarded once to caller goroutine.
			panicIdx := rapid.IntRange(0, n-1).Draw(rt, "panicIdx")
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_ = Collect(context.Background(), items, maxConc, func(_ context.Context, idx int) (int, bool) {
					trackEnter()
					defer inFlight.Add(-1)
					if idx == panicIdx {
						panic(collectPanicWitness{idx: panicIdx})
					}
					return idx, !skips[idx]
				})
			}()
			if recovered != (collectPanicWitness{idx: panicIdx}) {
				rt.Fatalf("recovered = %#v, want collectPanicWitness{idx:%d}", recovered, panicIdx)
			}
			if peak := peakInFlight.Load(); peak > int64(effConc) {
				rt.Fatalf("panic peak concurrency = %d > effConc %d", peak, effConc)
			}
		}
	})
}

func TestCollectBoundedRegressionWitness(t *testing.T) {
	got := Collect(t.Context(), []int{1, 2, 3, 4}, 0, func(_ context.Context, v int) (int, bool) {
		return v * 2, v%2 == 1
	})
	if !slices.Equal(got, []int{2, 6}) {
		t.Fatalf("maxConcurrency=0 got %v, want [2 6]", got)
	}
	var rec any
	func() {
		defer func() { rec = recover() }()
		_ = Collect(t.Context(), []int{0, 1}, 8, func(_ context.Context, v int) (int, bool) {
			if v == 1 {
				panic("last-slot-panic")
			}
			return v, true
		})
	}()
	if rec != "last-slot-panic" {
		t.Fatalf("last-slot panic recovered = %v, want %q", rec, "last-slot-panic")
	}
}
