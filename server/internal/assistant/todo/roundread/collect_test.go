package roundread

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
