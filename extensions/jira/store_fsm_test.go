package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestWriteStoreFSM_SeededProperty exercises the write-receipt state machine
// over deterministic seeded transition sequences against an oracle model,
// checking memory/disk equivalence, at-most-once execution, rollback on disk
// errors, panic recovery, legacy key compatibility, and restart durability.
func TestWriteStoreFSM_SeededProperty(t *testing.T) {
	type counts struct {
		successWrites       int
		replayedDone        int
		blockedPending      int
		paramConflicts      int
		preflightFails      int
		preReserveCancels   int
		phase1DiskRollbacks int
		remoteFails         int
		phase2DiskRollbacks int
		fnPanics            int
		legacyMatches       int
		restarts            int
	}
	var got counts

	const (
		numSeeds     = 10
		stepsPerSeed = 110
		idSpace      = 18
		keySpace     = 4
	)

	blockDisk := func(t *testing.T, path string) func() {
		t.Helper()
		backup := path + ".bak"
		hadFile := false
		if data, err := os.ReadFile(path); err == nil {
			hadFile = true
			if err := os.WriteFile(backup, data, 0o600); err != nil {
				t.Fatalf("backup receipt file: %v", err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatalf("remove receipt file: %v", err)
			}
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatalf("create blocker dir: %v", err)
		}
		return func() {
			if err := os.Remove(path); err != nil {
				t.Fatalf("remove blocker dir: %v", err)
			}
			if hadFile {
				if err := os.Rename(backup, path); err != nil {
					t.Fatalf("restore backup receipt file: %v", err)
				}
			}
		}
	}

	assertOracleAligned := func(t *testing.T, store *writeStore, dir string, oracle map[string]writeReceipt) {
		t.Helper()
		store.mu.Lock()
		if len(store.inflight) != 0 {
			store.mu.Unlock()
			t.Fatalf("quiescent store leaked %d inflight entries", len(store.inflight))
		}
		memCopy := make(map[string]writeReceipt, len(store.entries))
		for k, v := range store.entries {
			memCopy[k] = v
		}
		store.mu.Unlock()

		if len(memCopy) != len(oracle) {
			t.Fatalf("memory entry count = %d, oracle = %d", len(memCopy), len(oracle))
		}
		for id, want := range oracle {
			have, ok := memCopy[id]
			if !ok {
				t.Fatalf("memory missing id %q", id)
			}
			if have.Key != want.Key || have.Status != want.Status || have.Text != want.Text {
				t.Fatalf("memory mismatch for %q: got %+v, want %+v", id, have, want)
			}
		}

		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("openWriteStore failed: %v", err)
		}
		if len(reloaded.entries) != len(oracle) {
			t.Fatalf("disk entry count = %d, oracle = %d", len(reloaded.entries), len(oracle))
		}
		for id, want := range oracle {
			have, ok := reloaded.entries[id]
			if !ok {
				t.Fatalf("disk missing id %q", id)
			}
			if have.Key != want.Key || have.Status != want.Status || have.Text != want.Text {
				t.Fatalf("disk mismatch for %q: got %+v, want %+v", id, have, want)
			}
		}
	}

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*31+7))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}

		oracle := map[string]writeReceipt{}
		execCount := map[string]int{}
		legacyOf := map[string]string{}

		// Seed one legacy plaintext receipt on disk per seed to verify rolling-upgrade replay/conflict handling.
		legacyID := "legacy-0"
		legacyPlain := `{"action":"jira_comment","body":"hello","key":"ENG-1"}`
		legacyHash := hashReceiptKey([]byte(legacyPlain))
		legacyOf[legacyID] = legacyPlain
		legacyEntry := writeReceipt{Key: legacyPlain, Status: "done", StartedAt: time.Now().UTC(), Text: "Commented on Jira issue ENG-1"}
		rawLegacy, err := json.Marshal(map[string]writeReceipt{legacyID: legacyEntry})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), rawLegacy, 0o600); err != nil {
			t.Fatal(err)
		}
		store, err = openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		oracle[legacyID] = legacyEntry
		execCount[legacyID] = 1

		for step := range stepsPerSeed {
			// Periodically exercise full restart from disk.
			if step > 0 && step%25 == 0 {
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d restart: %v", seed, step, err)
				}
				store = reloaded
				got.restarts++
				assertOracleAligned(t, store, dir, oracle)
				continue
			}

			var id, key, legacy string
			if rng.IntN(10) == 0 {
				id = legacyID
				if rng.IntN(2) == 0 {
					key = legacyHash
					legacy = legacyPlain
				} else {
					key = hashReceiptKey([]byte("different-legacy-payload"))
					legacy = `{"action":"jira_comment","body":"different","key":"ENG-1"}`
				}
			} else {
				id = fmt.Sprintf("req-%d", rng.IntN(idSpace))
				keyNum := rng.IntN(keySpace)
				plain := fmt.Sprintf(`{"action":"jira_comment","body":"b-%d","key":"ENG-%d"}`, keyNum, keyNum)
				key = hashReceiptKey([]byte(plain))
				legacy = plain
			}

			op := rng.IntN(8)
			existing, hasExisting := oracle[id]

			switch {
			case hasExisting:
				// For an existing entry, verify offline replay/pending/conflict without running preflight or fn.
				preflightRan := false
				fnRan := false
				text, replayed, err := store.commitWithKeys(t.Context(), id, key, legacy, func() error {
					preflightRan = true
					return nil
				}, func() (string, error) {
					fnRan = true
					return "should-not-run", nil
				})
				if preflightRan || fnRan {
					t.Fatalf("seed %d step %d id=%s: existing entry ran preflight=%v fn=%v", seed, step, id, preflightRan, fnRan)
				}
				matches := existing.matches(key, legacy)
				if !matches {
					if err == nil {
						t.Fatalf("seed %d step %d id=%s: expected conflict error", seed, step, id)
					}
					got.paramConflicts++
				} else if existing.Status == "done" {
					if err != nil || !replayed || text != existing.Text {
						t.Fatalf("seed %d step %d id=%s: replay got (%q, %v, %v), want (%q, true, nil)", seed, step, id, text, replayed, err, existing.Text)
					}
					got.replayedDone++
					if id == legacyID {
						got.legacyMatches++
					}
				} else {
					if err == nil {
						t.Fatalf("seed %d step %d id=%s: pending entry unexpectedly succeeded", seed, step, id)
					}
					got.blockedPending++
				}

			case op == 0: // Preflight failure: no reservation, id stays unused.
				fnRan := false
				_, _, err := store.commitWithKeys(t.Context(), id, key, legacy, func() error {
					return errors.New("preflight rejected")
				}, func() (string, error) {
					fnRan = true
					return "nope", nil
				})
				if err == nil || fnRan {
					t.Fatalf("seed %d step %d: preflight failure got err=%v fnRan=%v", seed, step, err, fnRan)
				}
				got.preflightFails++

			case op == 1: // Context cancelled before reserve: no reservation, id stays unused.
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				fnRan := false
				_, _, err := store.commitWithKeys(ctx, id, key, legacy, nil, func() (string, error) {
					fnRan = true
					return "nope", nil
				})
				if !errors.Is(err, context.Canceled) || fnRan {
					t.Fatalf("seed %d step %d: pre-reserve cancel got err=%v fnRan=%v", seed, step, err, fnRan)
				}
				got.preReserveCancels++

			case op == 2: // Phase-1 reserve disk failure: memory rolls back, fn never runs.
				restore := blockDisk(t, store.path)
				fnRan := false
				_, _, err := store.commitWithKeys(t.Context(), id, key, legacy, nil, func() (string, error) {
					fnRan = true
					return "nope", nil
				})
				restore()
				if err == nil || fnRan {
					t.Fatalf("seed %d step %d: phase-1 disk fail got err=%v fnRan=%v", seed, step, err, fnRan)
				}
				got.phase1DiskRollbacks++

			case op == 3: // Remote fn failure: stays pending on disk and memory.
				_, _, err := store.commitWithKeys(t.Context(), id, key, legacy, nil, func() (string, error) {
					execCount[id]++
					return "", errors.New("remote timeout")
				})
				if err == nil {
					t.Fatalf("seed %d step %d: expected remote failure", seed, step)
				}
				oracle[id] = writeReceipt{Key: key, Status: "pending"}
				got.remoteFails++

			case op == 4: // Phase-2 complete disk failure: memory rolls back to pending matching disk.
				var restore func()
				_, _, err := store.commitWithKeys(t.Context(), id, key, legacy, nil, func() (string, error) {
					execCount[id]++
					restore = blockDisk(t, store.path)
					return fmt.Sprintf("ok-%d-%d", seed, step), nil
				})
				restore()
				if err == nil {
					t.Fatalf("seed %d step %d: expected phase-2 persist failure", seed, step)
				}
				oracle[id] = writeReceipt{Key: key, Status: "pending"}
				got.phase2DiskRollbacks++

			case op == 5: // Panic inside fn: inflight cleaned up, stays pending.
				panicked := false
				func() {
					defer func() {
						if r := recover(); r != nil {
							panicked = true
						}
					}()
					_, _, _ = store.commitWithKeys(t.Context(), id, key, legacy, nil, func() (string, error) {
						execCount[id]++
						panic("simulated handler panic")
					})
				}()
				if !panicked {
					t.Fatalf("seed %d step %d: expected panic to propagate", seed, step)
				}
				oracle[id] = writeReceipt{Key: key, Status: "pending"}
				got.fnPanics++

			default: // Successful write: pending -> done.
				wantText := fmt.Sprintf("Created Jira issue ENG-%d-%d", seed, step)
				text, replayed, err := store.commitWithKeys(t.Context(), id, key, legacy, func() error {
					return nil
				}, func() (string, error) {
					execCount[id]++
					return wantText, nil
				})
				if err != nil || replayed || text != wantText {
					t.Fatalf("seed %d step %d: success write got (%q, %v, %v), want (%q, false, nil)", seed, step, text, replayed, err, wantText)
				}
				oracle[id] = writeReceipt{Key: key, Status: "done", Text: wantText}
				got.successWrites++
			}

			// Enforce at-most-once execution invariant on every step.
			if execCount[id] > 1 {
				t.Fatalf("seed %d step %d: id %q executed %d times (violated at-most-once)", seed, step, id, execCount[id])
			}
			assertOracleAligned(t, store, dir, oracle)
		}
	}

	// Anti-vacuity gates: every transition class in the property suite must have exercised.
	checks := []struct {
		name  string
		count int
	}{
		{"successWrites", got.successWrites},
		{"replayedDone", got.replayedDone},
		{"blockedPending", got.blockedPending},
		{"paramConflicts", got.paramConflicts},
		{"preflightFails", got.preflightFails},
		{"preReserveCancels", got.preReserveCancels},
		{"phase1DiskRollbacks", got.phase1DiskRollbacks},
		{"remoteFails", got.remoteFails},
		{"phase2DiskRollbacks", got.phase2DiskRollbacks},
		{"fnPanics", got.fnPanics},
		{"legacyMatches", got.legacyMatches},
		{"restarts", got.restarts},
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Errorf("anti-vacuity failure: transition class %s executed 0 times", c.name)
		}
	}
}

// TestWriteStoreFSM_CapacityBoundary verifies the 256-entry cap blocks the
// 257th new request_id while still allowing replays of existing entries.
func TestWriteStoreFSM_CapacityBoundary(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxReceiptEntries {
		id := fmt.Sprintf("cap-%03d", i)
		key := hashReceiptKey([]byte(id))
		text, replayed, err := store.commitWithKeys(t.Context(), id, key, "", nil, func() (string, error) {
			return "ok-" + id, nil
		})
		if err != nil || replayed || text != "ok-"+id {
			t.Fatalf("entry %d failed: (%q, %v, %v)", i, text, replayed, err)
		}
	}
	// 257th distinct ID must fail closed before running fn or preflight.
	ran := false
	if _, _, err := store.commitWithKeys(t.Context(), "cap-overflow", hashReceiptKey([]byte("overflow")), "", func() error {
		ran = true
		return nil
	}, func() (string, error) {
		ran = true
		return "bad", nil
	}); err == nil || ran {
		t.Fatalf("257th entry: err=%v ran=%v, want error and ran=false", err, ran)
	}
	// Existing entry replay must STILL succeed at full capacity.
	text, replayed, err := store.commitWithKeys(t.Context(), "cap-000", hashReceiptKey([]byte("cap-000")), "", nil, func() (string, error) {
		t.Fatal("replay must not invoke fn")
		return "", nil
	})
	if err != nil || !replayed || text != "ok-cap-000" {
		t.Fatalf("replay at capacity got (%q, %v, %v), want (ok-cap-000, true, nil)", text, replayed, err)
	}
}

// TestWriteStoreFSM_ConcurrentSingleflight deterministically verifies every
// concurrency invariant of the two-phase singleflight protocol using channel barriers.
func TestWriteStoreFSM_ConcurrentSingleflight(t *testing.T) {
	t.Run("same request_id coalesces N concurrent callers to one execution", func(t *testing.T) {
		const callers = 16
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		var execs atomic.Int32

		type outcome struct {
			text     string
			replayed bool
			err      error
		}
		results := make([]outcome, callers)
		var wg sync.WaitGroup

		// Launch leader first and wait until it is actively inside fn().
		wg.Add(1)
		go func() {
			defer wg.Done()
			text, replayed, err := store.commitWithKeys(t.Context(), "sf-same", "key-A", "", nil, func() (string, error) {
				execs.Add(1)
				close(entered)
				<-release
				return "Created Jira issue ENG-777", nil
			})
			results[0] = outcome{text, replayed, err}
		}()
		<-entered

		// Launch N-1 followers while leader is in flight; verify they attach to inflight.
		followersStarted := make(chan struct{}, callers-1)
		for i := 1; i < callers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				followersStarted <- struct{}{}
				text, replayed, err := store.commitWithKeys(t.Context(), "sf-same", "key-A", "", func() error {
					return errors.New("follower must not run preflight while leader is in flight")
				}, func() (string, error) {
					execs.Add(1)
					return "duplicate", nil
				})
				results[idx] = outcome{text, replayed, err}
			}(i)
		}
		for range callers - 1 {
			<-followersStarted
		}

		// Also verify conflicting params with same ID fail IMMEDIATELY while leader is still blocked.
		if _, _, err := store.commitWithKeys(t.Context(), "sf-same", "key-DIFFERENT", "", nil, func() (string, error) {
			t.Fatal("conflicting follower must not invoke fn")
			return "", nil
		}); err == nil {
			close(release)
			wg.Wait()
			t.Fatal("in-flight conflicting parameters were accepted")
		}

		close(release)
		wg.Wait()

		if execs.Load() != 1 {
			t.Fatalf("fn executed %d times, want 1", execs.Load())
		}
		freshCount, replayCount := 0, 0
		for i, r := range results {
			if r.err != nil || r.text != "Created Jira issue ENG-777" {
				t.Fatalf("caller %d got (%q, %v, %v)", i, r.text, r.replayed, r.err)
			}
			if r.replayed {
				replayCount++
			} else {
				freshCount++
			}
		}
		if freshCount != 1 || replayCount != callers-1 {
			t.Fatalf("fresh=%d replay=%d, want 1 and %d", freshCount, replayCount, callers-1)
		}
	})

	t.Run("waiter ctx cancel unblocks only waiter without aborting leader", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		leaderDone := make(chan error, 1)

		go func() {
			text, replayed, err := store.commitWithKeys(t.Context(), "sf-cancel", "key-C", "", nil, func() (string, error) {
				close(entered)
				<-release
				return "Created Jira issue ENG-888", nil
			})
			if err == nil && (replayed || text != "Created Jira issue ENG-888") {
				err = fmt.Errorf("unexpected leader outcome: (%q, %v)", text, replayed)
			}
			leaderDone <- err
		}()
		<-entered

		waitCtx, cancelWait := context.WithCancel(t.Context())
		waitErrCh := make(chan error, 1)
		go func() {
			_, _, err := store.commitWithKeys(waitCtx, "sf-cancel", "key-C", "", nil, func() (string, error) {
				return "never", nil
			})
			waitErrCh <- err
		}()
		cancelWait()
		if err := <-waitErrCh; !errors.Is(err, context.Canceled) {
			close(release)
			<-leaderDone
			t.Fatalf("cancelled waiter got %v, want context.Canceled", err)
		}

		close(release)
		if err := <-leaderDone; err != nil {
			t.Fatalf("leader failed after waiter cancelled: %v", err)
		}
		// Subsequent caller replays leader's completed result.
		text, replayed, err := store.commitWithKeys(t.Context(), "sf-cancel", "key-C", "", nil, func() (string, error) {
			t.Fatal("completed receipt must not re-run fn")
			return "", nil
		})
		if err != nil || !replayed || text != "Created Jira issue ENG-888" {
			t.Fatalf("post-cancel replay got (%q, %v, %v)", text, replayed, err)
		}
	})

	t.Run("leader panic inside fn wakes all waiters and leaves pending cleanly", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		leaderPanicked := make(chan bool, 1)

		go func() {
			panicked := false
			defer func() {
				if recover() != nil {
					panicked = true
				}
				leaderPanicked <- panicked
			}()
			_, _, _ = store.commitWithKeys(t.Context(), "sf-panic", "key-P", "", nil, func() (string, error) {
				close(entered)
				<-release
				panic("boom")
			})
		}()
		<-entered

		const waiters = 4
		waiterErrs := make(chan error, waiters)
		for range waiters {
			go func() {
				_, _, err := store.commitWithKeys(t.Context(), "sf-panic", "key-P", "", nil, func() (string, error) {
					return "never", nil
				})
				waiterErrs <- err
			}()
		}

		close(release)
		if !<-leaderPanicked {
			t.Fatal("leader did not propagate panic")
		}
		for i := range waiters {
			if err := <-waiterErrs; err == nil {
				t.Fatalf("waiter %d got nil error after leader panic", i)
			}
		}

		store.mu.Lock()
		leaked := len(store.inflight)
		st := store.entries["sf-panic"].Status
		store.mu.Unlock()
		if leaked != 0 || st != "pending" {
			t.Fatalf("after panic: inflight=%d status=%q, want 0 and pending", leaked, st)
		}
	})

	t.Run("distinct request_ids execute concurrently across an N-way barrier", func(t *testing.T) {
		const workers = 8
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		entered := make(chan int, workers)
		release := make(chan struct{})
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				id := fmt.Sprintf("parallel-%d", idx)
				_, _, errs[idx] = store.commitWithKeys(ctx, id, "key-"+id, "", nil, func() (string, error) {
					entered <- idx
					select {
					case <-release:
						return "ok-" + id, nil
					case <-ctx.Done():
						return "", ctx.Err()
					}
				})
			}(i)
		}
		for i := range workers {
			select {
			case <-entered:
			case <-ctx.Done():
				close(release)
				wg.Wait()
				t.Fatalf("only %d/%d distinct writes entered concurrently before timeout", i, workers)
			}
		}
		close(release)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("parallel worker %d failed: %v", i, err)
			}
		}
	})

	t.Run("seeded concurrent chaos under race detector", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		const (
			ids     = 12
			workers = 48
		)
		var (
			execCounts [ids]atomic.Int32
			replays    atomic.Int32
			conflicts  atomic.Int32
			successes  atomic.Int32
		)
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func(workerID int) {
				defer wg.Done()
				rng := rand.New(rand.NewPCG(uint64(workerID+100), uint64(workerID*17+3)))
				for range 6 {
					idIdx := rng.IntN(ids)
					id := fmt.Sprintf("chaos-%d", idIdx)
					key := "canonical-key"
					if rng.IntN(5) == 0 {
						key = "conflicting-key"
					}
					text, replayed, err := store.commitWithKeys(t.Context(), id, key, "", nil, func() (string, error) {
						execCounts[idIdx].Add(1)
						return "done-" + id, nil
					})
					if err != nil {
						conflicts.Add(1)
						continue
					}
					if text != "done-"+id {
						t.Errorf("unexpected text %q for %s", text, id)
					}
					if replayed {
						replays.Add(1)
					} else {
						successes.Add(1)
					}
				}
			}(w)
		}
		wg.Wait()

		for i := range ids {
			if n := execCounts[i].Load(); n > 1 {
				t.Fatalf("id chaos-%d executed %d times, want <= 1", i, n)
			}
		}
		if successes.Load() == 0 || replays.Load() == 0 || conflicts.Load() == 0 {
			t.Fatalf("anti-vacuity failure in concurrent chaos: successes=%d replays=%d conflicts=%d",
				successes.Load(), replays.Load(), conflicts.Load())
		}
		store.mu.Lock()
		leaked := len(store.inflight)
		store.mu.Unlock()
		if leaked != 0 {
			t.Fatalf("leaked %d inflight entries", leaked)
		}
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("reloading store after concurrent chaos failed: %v", err)
		}
	})
}
