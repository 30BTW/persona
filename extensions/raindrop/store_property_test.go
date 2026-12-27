package main

import (
	"context"
	"fmt"
	"math/rand"
	"os"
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
	id     int64
}

// TestSaveStoreStateMachineProperty drives the two-phase receipt store through
// bounded, seeded sequences of successes, failures, panics, replays, mismatches
// and concurrent same-id callers. After every step the in-memory map must equal
// a fresh reload from disk and the external write must run at most once per id
// for a given key. The transition counters are an anti-vacuity gate: a run that
// never exercised a branch fails instead of passing vacuously.
func TestSaveStoreStateMachineProperty(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	seen := map[string]int{}
	note := func(name string) { seen[name]++ }

	for seed := range propertySeeds {
		dir := t.TempDir()
		store, err := openSaveStore(dir)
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
			reloaded, err := openSaveStore(dir)
			if err != nil {
				t.Fatalf("seed %d step %d reload: %v", seed, step, err)
			}
			if len(reloaded.entries) != len(oracle) {
				t.Fatalf("seed %d step %d: disk entries=%d oracle=%d", seed, step, len(reloaded.entries), len(oracle))
			}
			store.mu.Lock()
			mem := store.entries
			store.mu.Unlock()
			if len(mem) != len(oracle) {
				t.Fatalf("seed %d step %d: mem entries=%d oracle=%d", seed, step, len(mem), len(oracle))
			}
			for id, want := range oracle {
				disk, ok := reloaded.entries[id]
				if !ok {
					t.Fatalf("seed %d step %d: %s missing on disk", seed, step, id)
				}
				if disk.Status != want.status || disk.Key != want.key || disk.Item.ID != want.id {
					t.Fatalf("seed %d step %d: disk %+v want status=%s key=%s id=%d", seed, step, disk, want.status, want.key, want.id)
				}
				got := mem[id]
				if got.Status != want.status || got.Key != want.key || got.Item.ID != want.id {
					t.Fatalf("seed %d step %d: mem %+v want %+v", seed, step, got, want)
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
				_, err := store.commit(ctx, id, key, func(context.Context) (raindrop, error) {
					t.Fatalf("seed %d step %d: mismatched key executed a write", seed, step)
					return raindrop{}, nil
				})
				if err == nil {
					t.Fatalf("seed %d step %d: mismatch accepted", seed, step)
				}
				note("mismatch")

			case exists && oracle[id].status == "saved":
				item, err := store.commit(ctx, id, key, func(context.Context) (raindrop, error) {
					t.Fatalf("seed %d step %d: saved replay executed a write", seed, step)
					return raindrop{}, nil
				})
				if err != nil || item.ID != oracle[id].id {
					t.Fatalf("seed %d step %d: saved replay item=%+v err=%v", seed, step, item, err)
				}
				if callCount.Load() != 1 {
					t.Fatalf("seed %d step %d: saved replay ran fn %d times", seed, step, callCount.Load())
				}
				note("replay_saved")

			case exists && oracle[id].status == "pending":
				_, err := store.commit(ctx, id, key, func(context.Context) (raindrop, error) {
					t.Fatalf("seed %d step %d: pending retry executed a write", seed, step)
					return raindrop{}, nil
				})
				if err == nil {
					t.Fatalf("seed %d step %d: pending retry succeeded", seed, step)
				}
				note("replay_pending")

			default:
				outcome := rng.Intn(3)
				var wantID int64
				fn := func(context.Context) (raindrop, error) {
					callCount.Add(1)
					switch outcome {
					case 0:
						wantID = int64(1000 + seed*propertyIDs + rng.Intn(900))
						return raindrop{ID: wantID, Link: fmt.Sprintf("https://example.com/%d", wantID)}, nil
					case 1:
						return raindrop{}, fmt.Errorf("synthetic network failure")
					default:
						panic("synthetic panic")
					}
				}
				_, err := store.commit(ctx, id, key, fn)
				switch outcome {
				case 0:
					if err != nil {
						t.Fatalf("seed %d step %d success: %v", seed, step, err)
					}
					oracle[id] = receiptOracle{status: "saved", key: key, id: wantID}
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

		// Concurrent same-id callers coalesce onto one external write.
		concID := fmt.Sprintf("s%d-conc", seed)
		var concCalls atomic.Int32
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := store.commit(ctx, concID, "k-conc", func(c context.Context) (raindrop, error) {
					concCalls.Add(1)
					select {
					case entered <- struct{}{}:
					default:
					}
					select {
					case <-release:
						return raindrop{ID: int64(9000 + seed), Link: "https://example.com/conc"}, nil
					case <-c.Done():
						return raindrop{}, c.Err()
					}
				})
				if err != nil {
					t.Errorf("seed %d concurrent commit: %v", seed, err)
				}
			}()
		}
		select {
		case <-entered:
		case <-ctx.Done():
			close(release)
			t.Fatalf("seed %d: leader never entered", seed)
		}
		close(release)
		wg.Wait()
		if concCalls.Load() != 1 {
			t.Fatalf("seed %d: concurrent same-id writes=%d want 1", seed, concCalls.Load())
		}
		oracle[concID] = receiptOracle{status: "saved", key: "k-conc", id: int64(9000 + seed)}
		verify(propertySteps)
		note("concurrent_singleflight")
	}

	required := []string{"new_success", "new_error", "new_panic", "replay_saved", "replay_pending", "mismatch", "concurrent_singleflight"}
	for _, name := range required {
		if seen[name] == 0 {
			t.Fatalf("anti-vacuity failure: transition %q was never exercised", name)
		}
	}
	if propertySeeds*propertySteps < 300 {
		t.Fatal("anti-vacuity failure: property produced too few steps")
	}
}

// TestSaveStorePersistFailureRollbackAcrossReload injects a deterministic second
// write failure and proves memory and disk both stay pending.
func TestSaveStorePersistFailureRollbackAcrossReload(t *testing.T) {
	dir := t.TempDir()
	store, err := openSaveStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	store.writeFn = func(path string, data []byte) error {
		if writes.Add(1) == 2 {
			return fmt.Errorf("injected done-write failure")
		}
		return os.WriteFile(path, data, 0o600)
	}
	_, err = store.commit(context.Background(), "rollback", "k", func(context.Context) (raindrop, error) {
		return raindrop{ID: 3, Link: "https://example.com/rb"}, nil
	})
	if err == nil {
		t.Fatal("expected done-write failure")
	}
	store.mu.Lock()
	got := store.entries["rollback"]
	store.mu.Unlock()
	if got.Status != "pending" {
		t.Fatalf("memory status=%q want pending", got.Status)
	}
	reloaded, err := openSaveStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if disk := reloaded.entries["rollback"]; disk.Status != "pending" || disk.Item.ID != 0 {
		t.Fatalf("disk receipt=%+v want pending without item", disk)
	}
}
