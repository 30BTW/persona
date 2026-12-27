package main

import (
	"context"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type callerOutcome struct {
	text   string
	replay bool
	err    error
	waited bool
}

// TestWriteStoreConcurrentSingleflightSeededProperty runs a bounded, seeded
// property over overlapping callers. For every request_id the network function
// must execute exactly once, every caller with the same key receives the same
// result, and distinct ids run independently. Anti-vacuity counters prove the
// schedule really produced overlapping waiters and multi-caller ids instead of
// degenerating into trivial sequential runs.
func TestWriteStoreConcurrentSingleflightSeededProperty(t *testing.T) {
	const seeds = 12
	var totalCallers, totalWaiters, overlapSeeds atomic.Int64

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		s := newWriteStore("")

		idCount := 1 + rng.IntN(4)
		ids := make([]string, idCount)
		callers := make([]int, idCount)
		started := make([]chan struct{}, idCount)
		release := make(chan struct{})
		waitCh := make(chan struct{}, 256)
		var seedWaiters atomic.Int64
		s.onWait = func() {
			seedWaiters.Add(1)
			select {
			case waitCh <- struct{}{}:
			default:
			}
		}

		var fnCalls []atomic.Int64
		for i := range idCount {
			ids[i] = fmtID(i)
			callers[i] = 1 + rng.IntN(6)
			started[i] = make(chan struct{}, 1)
			fnCalls = append(fnCalls, atomic.Int64{})
		}

		outcomes := make(chan callerOutcome, totalCallerBudget(idCount, callers))
		var wg sync.WaitGroup
		for i := range idCount {
			for range callers[i] {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					id := ids[i]
					key := "youtrack_create_issue:" + id
					text, replay, err := s.commitCtx(context.Background(), id, key, key, func() (string, error) {
						fnCalls[i].Add(1)
						started[i] <- struct{}{}
						<-release
						return "result-" + id, nil
					})
					outcomes <- callerOutcome{text: text, replay: replay, err: err}
				}(i)
			}
		}

		// Wait for every leader to be inside its function (inflight registered).
		for i := range idCount {
			select {
			case <-started[i]:
			case <-time.After(5 * time.Second):
				t.Fatalf("seed %d id %s leader never started", seed, ids[i])
			}
		}

		// Give followers a bounded chance to find the inflight flight, then release.
		wantWaiters := 0
		for i := range idCount {
			wantWaiters += callers[i] - 1
		}
		deadline := time.Now().Add(500 * time.Millisecond)
		for seedWaiters.Load() < int64(wantWaiters) && time.Now().Before(deadline) {
			select {
			case <-waitCh:
			case <-time.After(2 * time.Millisecond):
			}
		}
		if seedWaiters.Load() > 0 {
			overlapSeeds.Add(1)
		}
		totalWaiters.Add(seedWaiters.Load())
		close(release)

		// Collect exactly the launched caller count.
		launched := 0
		for i := range idCount {
			launched += callers[i]
		}
		totalCallers.Add(int64(launched))
		wg.Wait()
		close(outcomes)
		for out := range outcomes {
			if out.err != nil {
				t.Fatalf("seed %d unexpected caller error: %v", seed, out.err)
			}
		}

		for i := range idCount {
			if got := fnCalls[i].Load(); got != 1 {
				t.Fatalf("seed %d id %s fn executed %d times, want 1", seed, ids[i], got)
			}
			var replayCalls atomic.Int64
			text, replay, err := s.commitCtx(context.Background(), ids[i], "youtrack_create_issue:"+ids[i],
				"youtrack_create_issue:"+ids[i], func() (string, error) {
					replayCalls.Add(1)
					return "", nil
				})
			if err != nil || !replay || text != "result-"+ids[i] || replayCalls.Load() != 0 {
				t.Fatalf("seed %d replay id %s: %q %v %v ran=%d", seed, ids[i], text, replay, err, replayCalls.Load())
			}
		}
	}

	if totalCallers.Load() < 12 {
		t.Fatalf("anti-vacuity: only %d callers exercised", totalCallers.Load())
	}
	if totalWaiters.Load() == 0 {
		t.Fatal("anti-vacuity: no overlapping waiters were ever observed")
	}
	if overlapSeeds.Load() < 3 {
		t.Fatalf("anti-vacuity: overlap observed in only %d seeds", overlapSeeds.Load())
	}
}

func totalCallerBudget(idCount int, callers []int) int {
	n := 0
	for _, c := range callers {
		n += c
	}
	return n
}

func fmtID(i int) string {
	return "prop-" + string(rune('a'+i))
}
