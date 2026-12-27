package main

import (
	"context"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
)

// lifecycleStats observes every generation worker without timing sleeps.
type lifecycleStats struct {
	mu        sync.Mutex
	starts    int64
	exits     int64
	active    int
	maxActive int
}

func (s *lifecycleStats) worker() func(context.Context, <-chan struct{}) {
	return func(ctx context.Context, stop <-chan struct{}) {
		s.mu.Lock()
		s.starts++
		s.active++
		if s.active > s.maxActive {
			s.maxActive = s.active
		}
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.exits++
			s.active--
			s.mu.Unlock()
		}()
		select {
		case <-stop:
		case <-ctx.Done():
		}
	}
}

func (s *lifecycleStats) snapshot() (starts, exits, maxActive int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.starts, s.exits, int64(s.maxActive)
}

// TestLoopGenerationLifecycleProperty drives the start/stop/wake state
// machine concurrently across bounded seeds. The oracle is the generation
// contract: a replacement starts only after the old generation's workers have
// exited, so workers from two generations never overlap and every started
// worker exits once stop is requested.
func TestLoopGenerationLifecycleProperty(t *testing.T) {
	const (
		seeds       = 16
		steps       = 200
		controllers = 4
	)

	var (
		totalGenerations   int64
		totalJoinWaits     int64
		totalWakes         int64
		totalConcurrentOps int64
		seedsWithRestart   int64
		maxObserved        int64
	)

	for seed := uint64(1); seed <= seeds; seed++ {
		ctx, cancel := context.WithCancel(context.Background())
		svc := newService(Options{})
		svc.runContext = ctx
		svc.runtimeQualified = true
		stats := &lifecycleStats{}
		svc.reminderWorker = stats.worker()
		svc.tellWorker = stats.worker()

		// Deterministic guarantee: start, join, restart, join. This exercises
		// replacement even if the randomized phase never picks an operation.
		svc.startLoops(ctx)
		if gen := svc.loops; gen == nil {
			t.Fatalf("seed %d: first start did not create a generation", seed)
		}
		if !svc.stopLoopsAndWait(ctx) {
			t.Fatalf("seed %d: first generation did not stop", seed)
		}
		svc.startLoops(ctx)
		if !svc.stopLoopsAndWait(ctx) {
			t.Fatalf("seed %d: second generation did not stop", seed)
		}
		atomic.AddInt64(&seedsWithRestart, 1)
		atomic.AddInt64(&totalJoinWaits, 2)

		// Concurrent randomized churn over the same state machine.
		var wg sync.WaitGroup
		for c := 0; c < controllers; c++ {
			wg.Add(1)
			go func(seed uint64, controller int) {
				defer wg.Done()
				local := rand.New(rand.NewPCG(seed*1000+uint64(controller), seed^0x51ed270b))
				for i := 0; i < steps; i++ {
					switch local.IntN(4) {
					case 0:
						svc.startLoops(ctx)
					case 1:
						svc.haltLoops()
					case 2:
						svc.wakeTellLoop()
						atomic.AddInt64(&totalWakes, 1)
					case 3:
						if svc.stopLoopsAndWait(ctx) {
							atomic.AddInt64(&totalJoinWaits, 1)
						}
					}
					atomic.AddInt64(&totalConcurrentOps, 1)
				}
			}(seed, c)
		}
		wg.Wait()

		if !svc.stopLoopsAndWait(ctx) {
			t.Fatalf("seed %d: final join failed", seed)
		}
		atomic.AddInt64(&totalJoinWaits, 1)
		cancel()

		starts, exits, maxActive := stats.snapshot()
		if starts != exits {
			t.Fatalf("seed %d: worker starts=%d exits=%d", seed, starts, exits)
		}
		if starts == 0 {
			t.Fatalf("seed %d: no workers ran", seed)
		}
		if maxActive > 2 {
			t.Fatalf("seed %d: %d workers overlapped across generations", seed, maxActive)
		}
		atomic.AddInt64(&totalGenerations, starts/2)
		if maxActive > atomic.LoadInt64(&maxObserved) {
			atomic.StoreInt64(&maxObserved, maxActive)
		}
	}

	// Anti-vacuity gate: every transition class must have been exercised, and
	// at least one generation replacement must occur in every seed.
	checks := map[string]int64{
		"generations":        totalGenerations,
		"join_waits":         totalJoinWaits,
		"wakes":              totalWakes,
		"concurrent_ops":     totalConcurrentOps,
		"seeds_with_restart": seedsWithRestart,
	}
	for name, count := range checks {
		if count == 0 {
			t.Fatalf("anti-vacuity: %s was never exercised", name)
		}
	}
	if totalGenerations < int64(seeds) {
		t.Fatalf("expected at least %d generations, got %d", seeds, totalGenerations)
	}
	if maxObserved == 0 {
		t.Fatal("anti-vacuity: no concurrent workers observed")
	}
}

// TestLoopGenerationStopIdempotentAndNilSafe pins the small lifecycle
// primitives the state machine relies on.
func TestLoopGenerationStopIdempotentAndNilSafe(t *testing.T) {
	g := newLoopGeneration()
	g.requestStop()
	g.requestStop()
	select {
	case <-g.stop:
	default:
		t.Fatal("stop channel not closed")
	}
	if g.stopped() {
		t.Fatal("done must not close until workers finish")
	}
	if newService(Options{}).haltLoops() != nil {
		t.Fatal("halt with no generation should return nil")
	}
	var nilGen *loopGeneration
	if nilGen.stopped() != true {
		t.Fatal("nil generation reports not stopped")
	}
	if nilGen.wait(context.Background()) != true {
		t.Fatal("nil generation wait should succeed")
	}
}
