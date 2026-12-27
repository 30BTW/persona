package main

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	propertySeeds = 12
	propertySteps = 40
	propertyIDs   = 10
)

type receiptOracle struct {
	status string
	key    string
	text   string
}

// TestWriteStoreStateMachineProperty drives the two-phase receipt store through
// bounded, seeded sequences of successes, failures, panics, replays, mismatches
// and concurrent same-id callers. After every step the in-memory map must equal
// a fresh reload from disk, and the external write must run at most once per
// id for a given key. Transition counters are an anti-vacuity gate: a run that
// never exercised a branch fails instead of passing vacuously.
func TestWriteStoreStateMachineProperty(t *testing.T) {
	parent, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	seen := map[string]int{}
	note := func(name string) { seen[name]++ }

	for seed := range propertySeeds {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d open: %v", seed, err)
		}
		oracle := map[string]receiptOracle{}
		calls := map[string]*atomic.Int32{}
		for i := range propertyIDs {
			calls[fmt.Sprintf("s%d-req-%d", seed, i)] = &atomic.Int32{}
		}

		verify := func(step int) {
			t.Helper()
			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatalf("seed %d step %d reload: %v", seed, step, err)
			}
			store.mu.Lock()
			mem := make(map[string]writeReceipt, len(store.entries))
			for id, r := range store.entries {
				mem[id] = r
			}
			store.mu.Unlock()
			if len(reloaded.entries) != len(oracle) || len(mem) != len(oracle) {
				t.Fatalf("seed %d step %d counts disk=%d mem=%d oracle=%d",
					seed, step, len(reloaded.entries), len(mem), len(oracle))
			}
			for id, want := range oracle {
				disk, ok := reloaded.entries[id]
				if !ok {
					t.Fatalf("seed %d step %d: %s missing on disk", seed, step, id)
				}
				gotMem := mem[id]
				wantDigest := receiptKeyDigest(want.key)
				for where, got := range map[string]writeReceipt{"disk": disk, "mem": gotMem} {
					if got.Status != want.status || got.Key != wantDigest || got.Text != want.text {
						t.Fatalf("seed %d step %d %s receipt=%+v want status=%s key=%s text=%q",
							seed, step, where, got, want.status, wantDigest, want.text)
					}
				}
			}
		}

		rng := rand.New(rand.NewSource(int64(seed*7919 + 101)))
		for step := range propertySteps {
			id := fmt.Sprintf("s%d-req-%d", seed, rng.Intn(propertyIDs))
			key := []string{"k-a", "k-b"}[rng.Intn(2)]
			callCount := calls[id]
			_, exists := oracle[id]

			switch {
			case exists && oracle[id].key != key:
				_, _, err := store.commitCtx(parent, id, key, func(context.Context) (string, error) {
					t.Fatalf("seed %d step %d: mismatched key executed a write", seed, step)
					return "", nil
				})
				if err == nil {
					t.Fatalf("seed %d step %d: mismatch accepted", seed, step)
				}
				note("mismatch")

			case exists && oracle[id].status == "done":
				text, replayed, err := store.commitCtx(parent, id, key, func(context.Context) (string, error) {
					t.Fatalf("seed %d step %d: done replay executed a write", seed, step)
					return "", nil
				})
				if err != nil || !replayed || text != oracle[id].text {
					t.Fatalf("seed %d step %d: replay text=%q replayed=%v err=%v", seed, step, text, replayed, err)
				}
				if callCount.Load() != 1 {
					t.Fatalf("seed %d step %d: replay ran fn %d times", seed, step, callCount.Load())
				}
				note("replay_done")

			case exists && oracle[id].status == "pending":
				_, _, err := store.commitCtx(parent, id, key, func(context.Context) (string, error) {
					t.Fatalf("seed %d step %d: pending retry executed a write", seed, step)
					return "", nil
				})
				if err == nil {
					t.Fatalf("seed %d step %d: pending retry succeeded", seed, step)
				}
				note("replay_pending")

			default:
				outcome := rng.Intn(3)
				fn := func(context.Context) (string, error) {
					callCount.Add(1)
					switch outcome {
					case 0:
						return "ok-" + id, nil
					case 1:
						return "", fmt.Errorf("synthetic network failure")
					default:
						panic("synthetic panic")
					}
				}
				text, replayed, err := store.commitCtx(parent, id, key, fn)
				if replayed {
					t.Fatalf("seed %d step %d: first write reported replayed=true", seed, step)
				}
				switch outcome {
				case 0:
					if err != nil || text != "ok-"+id {
						t.Fatalf("seed %d step %d success text=%q err=%v", seed, step, text, err)
					}
					oracle[id] = receiptOracle{status: "done", key: key, text: text}
					note("new_success")
				case 1:
					if err == nil {
						t.Fatalf("seed %d step %d: failure accepted", seed, step)
					}
					oracle[id] = receiptOracle{status: "pending", key: key}
					note("new_error")
				default:
					if err == nil {
						t.Fatalf("seed %d step %d: panic not contained", seed, step)
					}
					oracle[id] = receiptOracle{status: "pending", key: key}
					note("new_panic")
				}
				if callCount.Load() != 1 {
					t.Fatalf("seed %d step %d: fn calls=%d want 1", seed, step, callCount.Load())
				}
			}
			verify(step)
		}

		// Guarantee every branch per seed regardless of random draws.
		forceOutcomes := []struct {
			id      string
			outcome int
		}{
			{fmt.Sprintf("s%d-ok", seed), 0},
			{fmt.Sprintf("s%d-err", seed), 1},
			{fmt.Sprintf("s%d-panic", seed), 2},
		}
		for _, fo := range forceOutcomes {
			var calls atomic.Int32
			text, replayed, err := store.commitCtx(parent, fo.id, "force-key", func(context.Context) (string, error) {
				calls.Add(1)
				switch fo.outcome {
				case 0:
					return "forced", nil
				case 1:
					return "", fmt.Errorf("forced failure")
				default:
					panic("forced panic")
				}
			})
			switch fo.outcome {
			case 0:
				if err != nil || replayed || text != "forced" {
					t.Fatalf("seed %d force success: %q replayed=%v err=%v", seed, text, replayed, err)
				}
				oracle[fo.id] = receiptOracle{status: "done", key: "force-key", text: "forced"}
				note("new_success")
				if text, replay, err := store.commitCtx(parent, fo.id, "force-key", func(context.Context) (string, error) {
					t.Fatal("done replay ran fn")
					return "", nil
				}); err != nil || !replay || text != "forced" {
					t.Fatalf("done replay: text=%q replay=%v err=%v", text, replay, err)
				}
				note("replay_done")
			case 1:
				if err == nil {
					t.Fatal("force error accepted")
				}
				oracle[fo.id] = receiptOracle{status: "pending", key: "force-key"}
				note("new_error")
				if _, _, err := store.commitCtx(parent, fo.id, "force-key", func(context.Context) (string, error) {
					t.Fatal("pending retry ran fn")
					return "", nil
				}); err == nil {
					t.Fatal("pending retry should fail")
				}
				note("replay_pending")
			default:
				if err == nil {
					t.Fatal("force panic not contained")
				}
				oracle[fo.id] = receiptOracle{status: "pending", key: "force-key"}
				note("new_panic")
			}
			if _, _, err := store.commitCtx(parent, fo.id, "other-key", func(context.Context) (string, error) {
				t.Fatal("mismatch ran fn")
				return "", nil
			}); err == nil {
				t.Fatal("forced mismatch accepted")
			}
			note("mismatch")
		}
		verify(propertySteps + 1)

		// Concurrent same-id callers coalesce onto one external write. Waiters
		// park before the leader is released, and the onWait hook fires for them.
		concID := fmt.Sprintf("s%d-conc", seed)
		var concCalls atomic.Int32
		waited := make(chan struct{}, 8)
		store.onWait = func() {
			select {
			case waited <- struct{}{}:
			default:
			}
		}
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				text, _, err := store.commitCtx(parent, concID, "k-conc", func(ctx context.Context) (string, error) {
					concCalls.Add(1)
					select {
					case entered <- struct{}{}:
					default:
					}
					select {
					case <-release:
						return "conc-result", nil
					case <-ctx.Done():
						return "", ctx.Err()
					}
				})
				if err != nil {
					t.Errorf("seed %d concurrent commit: %v", seed, err)
				} else if text != "conc-result" {
					t.Errorf("seed %d concurrent text=%q", seed, text)
				}
			}()
		}
		select {
		case <-entered:
		case <-parent.Done():
			close(release)
			t.Fatalf("seed %d leader never entered", seed)
		}
		select {
		case <-waited:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatalf("seed %d no waiter parked before release", seed)
		}
		close(release)
		wg.Wait()
		store.onWait = nil
		if concCalls.Load() != 1 {
			t.Fatalf("seed %d concurrent writes=%d want 1", seed, concCalls.Load())
		}
		oracle[concID] = receiptOracle{status: "done", key: "k-conc", text: "conc-result"}
		verify(propertySteps + 2)
		note("concurrent_singleflight")
	}

	required := []string{
		"new_success", "new_error", "new_panic", "replay_done", "replay_pending",
		"mismatch", "concurrent_singleflight",
	}
	for _, name := range required {
		if seen[name] == 0 {
			t.Fatalf("anti-vacuity failure: transition %q was never exercised", name)
		}
	}
	if propertySeeds*propertySteps < 300 {
		t.Fatal("anti-vacuity failure: property produced too few steps")
	}
}
