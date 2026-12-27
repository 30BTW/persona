package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWriteStoreSingleflightConcurrencySemantics(t *testing.T) {
	t.Run("overlapping duplicate shares leader result and executes once", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		started := make(chan struct{})
		release := make(chan struct{})
		waiterJoined := make(chan struct{}, 2)
		store.onWait = func() { waiterJoined <- struct{}{} }

		var calls atomic.Int32
		type res struct {
			text     string
			replayed bool
			err      error
		}
		leaderCh := make(chan res, 1)
		waiterCh := make(chan res, 2)

		go func() {
			text, replayed, err := store.commitCtx(t.Context(), "dup-1", "key-a", "key-a", func() (string, error) {
				calls.Add(1)
				close(started)
				<-release
				return "Created Plane work item #42: Task", nil
			})
			leaderCh <- res{text: text, replayed: replayed, err: err}
		}()

		<-started
		for range 2 {
			go func() {
				text, replayed, err := store.commitCtx(t.Context(), "dup-1", "key-a", "key-a", func() (string, error) {
					calls.Add(1)
					return "should not run", nil
				})
				waiterCh <- res{text: text, replayed: replayed, err: err}
			}()
		}

		// Deterministically wait until both waiters are blocked on the leader's flight.
		<-waiterJoined
		<-waiterJoined

		// Parameter mismatch with the same in-flight request_id must fail immediately while leader is still blocked.
		if _, _, err := store.commitCtx(t.Context(), "dup-1", "key-b", "key-b", func() (string, error) {
			calls.Add(1)
			return "bad", nil
		}); err == nil || !strings.Contains(err.Error(), "different") {
			t.Fatalf("in-flight parameter mismatch returned %v", err)
		}

		// Independent request_id must execute and finish while dup-1 is still in flight.
		otherText, otherReplayed, otherErr := store.commitCtx(t.Context(), "independent-2", "key-other", "key-other", func() (string, error) {
			return "Updated Plane work item item-99", nil
		})
		if otherErr != nil || otherReplayed || otherText != "Updated Plane work item item-99" {
			t.Fatalf("independent request blocked or failed: (%q, %v, %v)", otherText, otherReplayed, otherErr)
		}

		close(release)
		lr := <-leaderCh
		if lr.err != nil || lr.replayed || lr.text != "Created Plane work item #42: Task" {
			t.Fatalf("leader result = %+v", lr)
		}
		for range 2 {
			wr := <-waiterCh
			if wr.err != nil || !wr.replayed || wr.text != "Created Plane work item #42: Task" {
				t.Fatalf("waiter result = %+v", wr)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("fn executed %d times, want 1", calls.Load())
		}
	})

	t.Run("waiter honors context cancellation without disrupting leader", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		started := make(chan struct{})
		release := make(chan struct{})
		waiterJoined := make(chan struct{}, 1)
		store.onWait = func() { waiterJoined <- struct{}{} }

		leaderErr := make(chan error, 1)
		go func() {
			_, _, err := store.commitCtx(t.Context(), "wait-cancel", "key-1", "key-1", func() (string, error) {
				close(started)
				<-release
				return "Updated Plane work item item-7", nil
			})
			leaderErr <- err
		}()

		<-started
		wctx, wcancel := context.WithCancel(t.Context())
		waiterErr := make(chan error, 1)
		go func() {
			_, _, err := store.commitCtx(wctx, "wait-cancel", "key-1", "key-1", func() (string, error) {
				return "should not run", nil
			})
			waiterErr <- err
		}()

		<-waiterJoined
		wcancel()
		if err := <-waiterErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter returned %v, want context.Canceled", err)
		}

		close(release)
		if err := <-leaderErr; err != nil {
			t.Fatalf("leader failed after waiter canceled: %v", err)
		}

		text, replayed, err := store.commitCtx(t.Context(), "wait-cancel", "key-1", "key-1", func() (string, error) {
			return "should not run", nil
		})
		if err != nil || !replayed || text != "Updated Plane work item item-7" {
			t.Fatalf("post-cancel replay = (%q, %v, %v)", text, replayed, err)
		}
	})

	t.Run("leader panic wakes waiters cleanly with unknown outcome", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		started := make(chan struct{})
		release := make(chan struct{})
		waiterJoined := make(chan struct{}, 1)
		store.onWait = func() { waiterJoined <- struct{}{} }

		leaderPanicked := make(chan any, 1)
		go func() {
			defer func() { leaderPanicked <- recover() }()
			_, _, _ = store.commitCtx(t.Context(), "panic-1", "key-p", "key-p", func() (string, error) {
				close(started)
				<-release
				panic("simulated write panic")
			})
		}()

		<-started
		waiterErr := make(chan error, 1)
		go func() {
			_, _, err := store.commitCtx(t.Context(), "panic-1", "key-p", "key-p", func() (string, error) {
				return "should not run", nil
			})
			waiterErr <- err
		}()

		<-waiterJoined
		close(release)

		if rec := <-leaderPanicked; rec == nil {
			t.Fatal("leader panic was swallowed")
		}
		if err := <-waiterErr; err == nil || !strings.Contains(err.Error(), "inspect") {
			t.Fatalf("waiter after leader panic returned %v, want unknown-outcome error", err)
		}
		if _, _, err := store.commitCtx(t.Context(), "panic-1", "key-p", "key-p", func() (string, error) {
			return "should not run", nil
		}); err == nil || !strings.Contains(err.Error(), "inspect") {
			t.Fatalf("retry after leader panic returned %v, want unknown-outcome error", err)
		}
	})

	t.Run("pre-canceled context fails fast without consuming a receipt slot", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		ran := false
		if _, _, err := store.commitCtx(cctx, "pre-cancel", "key-1", "key-1", func() (string, error) {
			ran = true
			return "ok", nil
		}); !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled commit returned %v, want context.Canceled", err)
		}
		if ran {
			t.Fatal("pre-canceled commit executed fn")
		}
		text, replayed, err := store.commitCtx(t.Context(), "pre-cancel", "key-1", "key-1", func() (string, error) {
			return "Updated Plane work item item-1", nil
		})
		if err != nil || replayed || text != "Updated Plane work item item-1" {
			t.Fatalf("live commit after pre-cancel returned (%q, %v, %v)", text, replayed, err)
		}
	})
}

type modelReceipt struct {
	key    string
	status string
	text   string
}

func TestWriteStoreSequentialModelProperty(t *testing.T) {
	const (
		numSeeds      = 16
		stepsPerSeed  = 110
		idPoolSize    = 24
		maxPoolKeys   = 3
		capacitySeeds = 2
	)

	var (
		totalSuccesses            int
		totalDoneReplays          int
		totalKeyMismatches        int
		totalPreWriteCleanups     int
		totalPreWriteDiskFailKeep int
		totalUnknownOutcomes      int
		totalPendingDiskFails     int
		totalDoneDiskFails        int
		totalPanics               int
		totalRestarts             int
		totalPreCanceled          int
		totalInvalidIDs           int
		totalCapacityRejections   int
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: openWriteStore: %v", seed, err)
		}

		failNextWrite := false
		realWrite := func(path string, data []byte) error {
			if failNextWrite {
				failNextWrite = false
				return errors.New("injected disk error")
			}
			return os.WriteFile(path, data, 0o600)
		}
		store.writeFn = realWrite

		oracle := map[string]modelReceipt{}
		execCount := map[string]int{}

		verifyInvariants := func(step int) {
			t.Helper()
			store.mu.Lock()
			if len(store.entries) > maxReceipts {
				store.mu.Unlock()
				t.Fatalf("seed %d step %d: entries=%d exceeds maxReceipts=%d", seed, step, len(store.entries), maxReceipts)
			}
			if len(store.inflight) != 0 {
				store.mu.Unlock()
				t.Fatalf("seed %d step %d: leaked inflight=%d", seed, step, len(store.inflight))
			}
			if len(store.entries) != len(oracle) {
				store.mu.Unlock()
				t.Fatalf("seed %d step %d: memory entries=%d != oracle=%d", seed, step, len(store.entries), len(oracle))
			}
			for id, want := range oracle {
				got, ok := store.entries[id]
				if !ok || got.Key != want.key || got.Status != want.status || got.Text != want.text {
					store.mu.Unlock()
					t.Fatalf("seed %d step %d id %q: mem=%+v != oracle=%+v", seed, step, id, got, want)
				}
			}
			store.mu.Unlock()

			diskData, rerr := os.ReadFile(filepath.Join(dir, "write-receipts.json"))
			if errors.Is(rerr, os.ErrNotExist) {
				if len(oracle) != 0 {
					t.Fatalf("seed %d step %d: disk missing but oracle has %d entries", seed, step, len(oracle))
				}
				return
			}
			if rerr != nil {
				t.Fatalf("seed %d step %d: read disk: %v", seed, step, rerr)
			}
			var diskEntries map[string]writeReceipt
			if err := json.Unmarshal(diskData, &diskEntries); err != nil {
				t.Fatalf("seed %d step %d: corrupt disk JSON: %v", seed, step, err)
			}
			if len(diskEntries) != len(oracle) {
				t.Fatalf("seed %d step %d: disk entries=%d != oracle=%d", seed, step, len(diskEntries), len(oracle))
			}
			for id, want := range oracle {
				got, ok := diskEntries[id]
				if !ok || got.Key != want.key || got.Status != want.status || got.Text != want.text {
					t.Fatalf("seed %d step %d id %q: disk=%+v != oracle=%+v", seed, step, id, got, want)
				}
			}
		}

		for step := range stepsPerSeed {
			op := rng.IntN(100)
			if op < 5 {
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d: restart openWriteStore failed: %v", seed, step, err)
				}
				reloaded.writeFn = realWrite
				store = reloaded
				totalRestarts++
				verifyInvariants(step)
				continue
			}
			if op < 10 {
				badIDs := []string{"", "   ", "bad\nid", "bad\u202eid", strings.Repeat("x", 129)}
				badID := badIDs[rng.IntN(len(badIDs))]
				if _, _, err := store.commitCtx(t.Context(), badID, "k0", "k0", func() (string, error) {
					t.Fatalf("invalid id %q executed fn", badID)
					return "", nil
				}); err == nil {
					t.Fatalf("seed %d step %d: invalid id %q succeeded", seed, step, badID)
				}
				totalInvalidIDs++
				verifyInvariants(step)
				continue
			}

			id := fmt.Sprintf("req-%02d", rng.IntN(idPoolSize))
			rawKey := fmt.Sprintf("key-%d", rng.IntN(maxPoolKeys))
			digest := receiptKeyDigest(rawKey)
			existing, exists := oracle[id]

			if op < 16 {
				cctx, cancel := context.WithCancel(t.Context())
				cancel()
				_, replayed, err := store.commitCtx(cctx, id, rawKey, rawKey, func() (string, error) {
					t.Fatalf("pre-canceled commit executed fn for %q", id)
					return "", nil
				})
				switch {
				case exists && existing.key != digest:
					if err == nil {
						t.Fatalf("seed %d step %d: mismatch accepted", seed, step)
					}
					totalKeyMismatches++
				case exists && existing.status == "done":
					if err != nil || !replayed {
						t.Fatalf("seed %d step %d: done replay under canceled ctx = (%v, %v)", seed, step, replayed, err)
					}
					totalDoneReplays++
				case exists && existing.status == "pending":
					if err == nil {
						t.Fatalf("seed %d step %d: pending accepted", seed, step)
					}
				default:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("seed %d step %d: pre-canceled got %v, want context.Canceled", seed, step, err)
					}
					totalPreCanceled++
				}
				verifyInvariants(step)
				continue
			}

			mode := rng.IntN(7)
			if !exists && mode == 3 {
				failNextWrite = true
			}

			var fnRan bool
			var panicked bool
			var text string
			var replayed bool
			var callErr error
			func() {
				defer func() {
					if r := recover(); r != nil {
						panicked = true
					}
				}()
				text, replayed, callErr = store.commitCtx(t.Context(), id, rawKey, rawKey, func() (string, error) {
					fnRan = true
					execCount[id]++
					switch mode {
					case 0, 1:
						return fmt.Sprintf("ok-%s-%s", id, rawKey), nil
					case 2:
						failNextWrite = true
						return fmt.Sprintf("ok-%s-%s", id, rawKey), nil
					case 4:
						if rng.IntN(2) == 0 {
							failNextWrite = true
						}
						return "", asPreWriteErr(errNotConfigured)
					case 5:
						return "", errUnavailable
					case 6:
						panic("injected fn panic")
					default:
						return fmt.Sprintf("ok-%s-%s", id, rawKey), nil
					}
				})
			}()

			if exists {
				if fnRan {
					t.Fatalf("seed %d step %d: existing id %q (%+v) re-executed fn!", seed, step, id, existing)
				}
				if existing.key != digest {
					if callErr == nil {
						t.Fatalf("seed %d step %d: key mismatch accepted for %q", seed, step, id)
					}
					totalKeyMismatches++
				} else if existing.status == "done" {
					if callErr != nil || !replayed || text != existing.text {
						t.Fatalf("seed %d step %d: done replay mismatch got (%q,%v,%v) want %q", seed, step, text, replayed, callErr, existing.text)
					}
					totalDoneReplays++
				} else {
					if callErr == nil || !strings.Contains(callErr.Error(), "inspect") {
						t.Fatalf("seed %d step %d: pending retry got %v, want inspect error", seed, step, callErr)
					}
				}
				verifyInvariants(step)
				continue
			}

			if mode == 3 {
				if fnRan || callErr == nil {
					t.Fatalf("seed %d step %d: pending disk fail ran fn=%v err=%v", seed, step, fnRan, callErr)
				}
				totalPendingDiskFails++
				verifyInvariants(step)
				continue
			}

			if !fnRan {
				t.Fatalf("seed %d step %d: fresh id %q did not execute fn (err=%v)", seed, step, id, callErr)
			}
			switch mode {
			case 0, 1:
				wantText := fmt.Sprintf("ok-%s-%s", id, rawKey)
				if callErr != nil || replayed || text != wantText {
					t.Fatalf("seed %d step %d: success got (%q,%v,%v)", seed, step, text, replayed, callErr)
				}
				oracle[id] = modelReceipt{key: digest, status: "done", text: wantText}
				totalSuccesses++
			case 2:
				if callErr == nil || !strings.Contains(callErr.Error(), "inspect") {
					t.Fatalf("seed %d step %d: done disk fail got %v", seed, step, callErr)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				totalDoneDiskFails++
			case 4:
				if !errors.Is(callErr, errNotConfigured) {
					t.Fatalf("seed %d step %d: pre-write err got %v, want errNotConfigured", seed, step, callErr)
				}
				if failNextWrite {
					t.Fatalf("seed %d step %d: failNextWrite was not consumed", seed, step)
				}
				store.mu.Lock()
				_, stillPending := store.entries[id]
				store.mu.Unlock()
				if stillPending {
					oracle[id] = modelReceipt{key: digest, status: "pending"}
					totalPreWriteDiskFailKeep++
				} else {
					totalPreWriteCleanups++
				}
			case 5:
				if callErr == nil || !strings.Contains(callErr.Error(), "inspect") {
					t.Fatalf("seed %d step %d: unknown err got %v", seed, step, callErr)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				totalUnknownOutcomes++
			case 6:
				if !panicked {
					t.Fatalf("seed %d step %d: expected panic", seed, step)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				totalPanics++
			}
			verifyInvariants(step)
		}
	}

	for seed := uint64(1); seed <= capacitySeeds; seed++ {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		for i := range maxReceipts {
			id := fmt.Sprintf("cap-%d-%03d", seed, i)
			if _, _, err := store.commitCtx(t.Context(), id, "k", "k", func() (string, error) { return "ok", nil }); err != nil {
				t.Fatalf("cap fill %d failed: %v", i, err)
			}
		}
		ran := false
		if _, _, err := store.commitCtx(t.Context(), "cap-overflow", "k", "k", func() (string, error) {
			ran = true
			return "ok", nil
		}); err == nil || !strings.Contains(err.Error(), "full") {
			t.Fatalf("expected capacity rejection, got %v", err)
		}
		if ran {
			t.Fatal("overflow commit executed fn")
		}
		totalCapacityRejections++
	}

	// Anti-vacuity assertions.
	checks := []struct {
		name  string
		count int
	}{
		{"successes", totalSuccesses},
		{"done_replays", totalDoneReplays},
		{"key_mismatches", totalKeyMismatches},
		{"prewrite_cleanups", totalPreWriteCleanups},
		{"prewrite_disk_fail_rollbacks", totalPreWriteDiskFailKeep},
		{"unknown_outcomes", totalUnknownOutcomes},
		{"pending_disk_fails", totalPendingDiskFails},
		{"done_disk_fails", totalDoneDiskFails},
		{"panics", totalPanics},
		{"restarts", totalRestarts},
		{"pre_canceled", totalPreCanceled},
		{"invalid_ids", totalInvalidIDs},
		{"capacity_rejections", totalCapacityRejections},
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: transition %q was never exercised", c.name)
		}
	}
}

func TestWriteStoreConcurrentSingleflightProperty(t *testing.T) {
	const (
		numSeeds = 8
		rounds   = 12
	)

	var (
		overlappingWaiters   atomic.Int64
		waiterCanceled       atomic.Int64
		mismatchFastFails    atomic.Int64
		independentCompleted atomic.Int64
		panicWakeups         atomic.Int64
		doneFailWakeups      atomic.Int64
	)

	for seed := uint64(101); seed < 101+numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}

		var failDone atomic.Bool
		store.writeFn = func(path string, data []byte) error {
			if failDone.Swap(false) {
				return errors.New("injected concurrent done write fail")
			}
			return os.WriteFile(path, data, 0o600)
		}

		for round := range rounds {
			id := fmt.Sprintf("sf-%d-%d", seed, round)
			indID := fmt.Sprintf("ind-%d-%d", seed, round)
			key := fmt.Sprintf("k-%d", rng.IntN(4))
			outcome := round % 4 // 0: success, 1: unknown err, 2: panic, 3: done write fail

			started := make(chan struct{})
			release := make(chan struct{})
			waiterReady := make(chan struct{}, 4)

			store.mu.Lock()
			store.onWait = func() { waiterReady <- struct{}{} }
			store.mu.Unlock()

			var execs atomic.Int32
			var wg sync.WaitGroup

			leaderText := fmt.Sprintf("res-%s", id)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { _ = recover() }()
				_, _, _ = store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					execs.Add(1)
					close(started)
					<-release
					switch outcome {
					case 0:
						return leaderText, nil
					case 1:
						return "", errUnavailable
					case 2:
						panic("concurrent leader panic")
					default:
						failDone.Store(true)
						return leaderText, nil
					}
				})
			}()

			<-started

			type waitOutcome struct {
				text     string
				replayed bool
				err      error
			}
			waitCh := make(chan waitOutcome, 2)
			for range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					txt, rep, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
						execs.Add(1)
						return "duplicate-must-not-run", nil
					})
					waitCh <- waitOutcome{text: txt, replayed: rep, err: err}
				}()
			}

			cancelCtx, cancel := context.WithCancel(t.Context())
			cancelCh := make(chan error, 1)
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, err := store.commitCtx(cancelCtx, id, key, key, func() (string, error) {
					execs.Add(1)
					return "canceled-must-not-run", nil
				})
				cancelCh <- err
			}()

			for range 3 {
				<-waiterReady
			}
			overlappingWaiters.Add(3)

			cancel()
			if err := <-cancelCh; !errors.Is(err, context.Canceled) {
				t.Fatalf("seed %d round %d: canceled waiter got %v", seed, round, err)
			}
			waiterCanceled.Add(1)

			if _, _, err := store.commitCtx(t.Context(), id, key+"-other", key+"-other", func() (string, error) {
				execs.Add(1)
				return "bad", nil
			}); err == nil {
				t.Fatalf("seed %d round %d: mismatch succeeded", seed, round)
			}
			mismatchFastFails.Add(1)

			if txt, rep, err := store.commitCtx(t.Context(), indID, "ind-key", "ind-key", func() (string, error) {
				return "ind-ok", nil
			}); err != nil || rep || txt != "ind-ok" {
				t.Fatalf("seed %d round %d: independent request failed: (%q,%v,%v)", seed, round, txt, rep, err)
			}
			independentCompleted.Add(1)

			close(release)
			wg.Wait()

			if got := execs.Load(); got != 1 {
				t.Fatalf("seed %d round %d: fn executed %d times, want 1", seed, round, got)
			}
			for range 2 {
				wo := <-waitCh
				switch outcome {
				case 0:
					if wo.err != nil || !wo.replayed || wo.text != leaderText {
						t.Fatalf("seed %d round %d: waiter got %+v, want %q", seed, round, wo, leaderText)
					}
				case 1:
					if wo.err == nil || !strings.Contains(wo.err.Error(), "inspect") {
						t.Fatalf("seed %d round %d: waiter on unknown err got %+v", seed, round, wo)
					}
				case 2:
					if wo.err == nil || !strings.Contains(wo.err.Error(), "inspect") {
						t.Fatalf("seed %d round %d: waiter on panic got %+v", seed, round, wo)
					}
					panicWakeups.Add(1)
				case 3:
					if wo.err == nil || !strings.Contains(wo.err.Error(), "inspect") {
						t.Fatalf("seed %d round %d: waiter on done-persist fail got %+v", seed, round, wo)
					}
					doneFailWakeups.Add(1)
				}
			}

			store.mu.Lock()
			leaked := len(store.inflight)
			memCopy := make(map[string]writeReceipt, len(store.entries))
			for k, v := range store.entries {
				memCopy[k] = v
			}
			store.mu.Unlock()
			if leaked != 0 {
				t.Fatalf("seed %d round %d: leaked %d inflight entries", seed, round, leaked)
			}
			reloaded, rerr := openWriteStore(dir)
			if rerr != nil {
				t.Fatalf("seed %d round %d: reload failed: %v", seed, round, rerr)
			}
			if len(reloaded.entries) != len(memCopy) {
				t.Fatalf("seed %d round %d: disk entries=%d != mem=%d", seed, round, len(reloaded.entries), len(memCopy))
			}
			for k, mv := range memCopy {
				dv, ok := reloaded.entries[k]
				if !ok || dv.Key != mv.Key || dv.Status != mv.Status || dv.Text != mv.Text {
					t.Fatalf("seed %d round %d id %q: disk=%+v != mem=%+v", seed, round, k, dv, mv)
				}
			}
		}
	}

	if overlappingWaiters.Load() == 0 ||
		waiterCanceled.Load() == 0 ||
		mismatchFastFails.Load() == 0 ||
		independentCompleted.Load() == 0 ||
		panicWakeups.Load() == 0 ||
		doneFailWakeups.Load() == 0 {
		t.Fatalf("anti-vacuity failure: waiters=%d canceled=%d mismatch=%d independent=%d panic=%d doneFail=%d",
			overlappingWaiters.Load(), waiterCanceled.Load(), mismatchFastFails.Load(),
			independentCompleted.Load(), panicWakeups.Load(), doneFailWakeups.Load())
	}
}

func TestCollectPagesBoundedSeededProperty(t *testing.T) {
	const (
		numSeeds = 12
		trials   = 20
	)

	var (
		filteredSkips  int
		emptyStops     int
		cycleStops     int
		recordCapStops int
		pageCapStops   int
		multiPageLoads int
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x2545f4914f6cdd1d))
		for trial := range trials {
			profile := trial % 4
			numPages := 1 + rng.IntN(28)
			if profile == 1 || profile == 2 {
				numPages = maxCollectPages + 4 + rng.IntN(5)
			}
			pages := make([]page[workItem], numPages)
			nextID := 1
			for p := range numPages {
				var kind int
				switch profile {
				case 1:
					// High-density valid stream to exercise maxViewRecords cap.
					kind = 3
				case 2:
					// Filtered-heavy stream to exercise maxCollectPages cap.
					kind = 0
				default:
					kind = rng.IntN(5)
				}
				switch kind {
				case 0: // all filtered (invalid IDs or control-only names)
					pages[p].Results = []workItem{
						{ID: "..", Name: "bad-path"},
						{ID: fmt.Sprintf("blank-%d", p), Name: "\u202e\n  "},
					}
				case 1: // empty batch (must stop even if NextPageResults=true)
					pages[p].Results = nil
				case 2: // duplicates of earlier IDs
					if nextID > 1 {
						pages[p].Results = []workItem{{ID: "item-1", Name: "Dup 1", SequenceID: 1}}
					} else {
						pages[p].Results = []workItem{{ID: "item-1", Name: "Item 1", SequenceID: 1}}
						nextID = 2
					}
				default: // valid unique items
					count := 20 + rng.IntN(60)
					for range count {
						id := fmt.Sprintf("item-%d", nextID)
						pages[p].Results = append(pages[p].Results, workItem{ID: id, Name: "Task " + id, SequenceID: int64(nextID)})
						nextID++
					}
				}
				if p+1 < numPages {
					pages[p].NextPageResults = true
					if profile == 0 && rng.IntN(8) == 0 && p > 0 {
						// Inject cursor cycle back to page 1.
						pages[p].NextCursor = "50:1:0"
					} else {
						pages[p].NextCursor = fmt.Sprintf("50:%d:0", p+1)
					}
				}
			}

			cursorToIdx := map[string]int{"": 0}
			for p := 1; p < numPages; p++ {
				cursorToIdx[fmt.Sprintf("50:%d:0", p)] = p
			}

			st := pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Prop"}
			for click := range 10 {
				fetches := 0
				seen := map[string]bool{}
				hitEmpty := false
				hitCycle := false
				sawFiltered := false

				col, err := collectPages(st, func(cursor string) (page[workItem], error) {
					fetches++
					idx, ok := cursorToIdx[cursor]
					if !ok {
						return page[workItem]{}, fmt.Errorf("unknown cursor %q", cursor)
					}
					b := pages[idx]
					if len(b.Results) == 0 {
						hitEmpty = true
					}
					if b.NextCursor == "50:1:0" && idx > 0 {
						hitCycle = true
					}
					return b, nil
				}, func(item workItem) bool {
					if validID(item.ID) != nil || sanitizeInline(item.Name) == "" || seen[item.ID] {
						sawFiltered = true
						return false
					}
					seen[item.ID] = true
					return true
				})
				if err != nil {
					t.Fatalf("seed %d trial %d click %d: collectPages err: %v", seed, trial, click, err)
				}
				if fetches > maxCollectPages {
					t.Fatalf("seed %d trial %d click %d: fetches=%d > %d", seed, trial, click, fetches, maxCollectPages)
				}
				if len(col.Results) > maxViewRecords {
					t.Fatalf("seed %d trial %d click %d: results=%d > %d", seed, trial, click, len(col.Results), maxViewRecords)
				}
				if len(col.Results) >= maxViewRecords {
					if col.NextPageResults {
						t.Fatalf("seed %d trial %d click %d: offered More after hitting record cap", seed, trial, click)
					}
					recordCapStops++
				}
				if fetches >= maxCollectPages {
					if col.NextPageResults {
						t.Fatalf("seed %d trial %d click %d: offered More after hitting page cap", seed, trial, click)
					}
					pageCapStops++
				}
				if hitEmpty {
					if col.NextPageResults {
						t.Fatalf("seed %d trial %d click %d: offered More after empty server batch", seed, trial, click)
					}
					emptyStops++
				}
				if hitCycle {
					cycleStops++
				}
				if sawFiltered && len(col.Results) > 0 {
					filteredSkips++
				}

				// Returned History/Cursor must always produce a valid pageState accepted by readState.
				st.History, st.Cursor = col.History, col.Cursor
				if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(st)}}); err != nil {
					t.Fatalf("seed %d trial %d click %d: returned state failed readState: %v (st=%+v)", seed, trial, click, err, st)
				}
				if !col.NextPageResults || col.NextCursor == "" {
					break
				}
				multiPageLoads++
				st.History = append(st.History, st.Cursor)
				if len(st.History) > 10 {
					st.History = st.History[len(st.History)-10:]
				}
				st.Cursor = col.NextCursor
			}
		}
	}

	if filteredSkips == 0 || emptyStops == 0 || cycleStops == 0 || recordCapStops == 0 || pageCapStops == 0 || multiPageLoads == 0 {
		t.Fatalf("anti-vacuity failure: filteredSkips=%d emptyStops=%d cycleStops=%d recordCapStops=%d pageCapStops=%d multiPageLoads=%d",
			filteredSkips, emptyStops, cycleStops, recordCapStops, pageCapStops, multiPageLoads)
	}
}

func TestStateChoicesEditViewBoundedSeededProperty(t *testing.T) {
	seeds := []uint64{101, 202, 303, 404}
	locales := []string{"en", "ja", "zh-Hans"}
	priorities := []string{"urgent", "high", "medium", "low", "none"}

	inWindowPreserved := 0
	overCapPreserved := 0
	unrepresentableOmitted := 0
	zeroValidOmitted := 0

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x5a5a5a5a))
		for trial := range 40 {
			var states []workflowState
			var validRenderableIDs []string
			seenValid := map[string]bool{}

			if trial%10 == 0 {
				// Zero valid states profile.
				states = []workflowState{{ID: "..", Name: "Bad"}, {ID: "blank-only", Name: " \u202e\n "}}
			} else {
				n := rng.IntN(110)
				if trial%3 == 0 && n < 60 {
					n = 60 + rng.IntN(40)
				}
				for i := range n {
					switch rng.IntN(10) {
					case 0:
						states = append(states, workflowState{ID: "../bad", Name: "Bad"})
					case 1:
						states = append(states, workflowState{ID: fmt.Sprintf("blank-%d", i), Name: " \u202e\t\n "})
					case 2:
						if len(validRenderableIDs) > 0 {
							dup := validRenderableIDs[rng.IntN(len(validRenderableIDs))]
							states = append(states, workflowState{ID: dup, Name: "Dup " + dup})
							continue
						}
						fallthrough
					default:
						id := fmt.Sprintf("st-%03d", i)
						name := fmt.Sprintf("State %03d", i)
						if rng.IntN(8) == 0 {
							name = strings.Repeat("S", 140) + "\u202e\nInjected"
						}
						states = append(states, workflowState{ID: id, Name: name})
						if !seenValid[id] {
							seenValid[id] = true
							validRenderableIDs = append(validRenderableIDs, id)
						}
					}
				}
			}

			var selectedID string
			expectPresent := false
			switch trial % 5 {
			case 0:
				// Pick current state beyond first 50 when available.
				if len(validRenderableIDs) > maxStateChoices {
					selectedID = validRenderableIDs[maxStateChoices+rng.IntN(len(validRenderableIDs)-maxStateChoices)]
					expectPresent = true
				} else if len(validRenderableIDs) > 0 {
					selectedID = validRenderableIDs[rng.IntN(len(validRenderableIDs))]
					expectPresent = true
				}
			case 1:
				// Pick current state inside first 50 when available.
				if len(validRenderableIDs) > 0 {
					limit := min(len(validRenderableIDs), maxStateChoices)
					selectedID = validRenderableIDs[rng.IntN(limit)]
					expectPresent = true
				}
			case 2:
				selectedID = "state-archived-unlisted"
			case 3:
				selectedID = ""
			case 4:
				selectedID = "blank-only"
			}

			locale := locales[trial%len(locales)]
			priority := priorities[rng.IntN(len(priorities))]
			st := pageState{
				Mode:       "edit",
				ProjectID:  "project-1",
				WorkItemID: "item-1",
				Priority:   priority,
				StateID:    selectedID,
				DraftID:    fmt.Sprintf("draft-%d-%d", seed, trial),
			}
			v := editView(&ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, st, states)
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("seed %d trial %d: editView CheckView failed: %v", seed, trial, err)
			}
			if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}); err != nil {
				t.Fatalf("seed %d trial %d: editView state failed readState: %v", seed, trial, err)
			}

			stateField, hasField := findViewField(v, "state_id")
			if expectPresent {
				if !hasField {
					t.Fatalf("seed %d trial %d: expected state_id field for valid state %q", seed, trial, selectedID)
				}
				if len(stateField.Choices) == 0 || len(stateField.Choices) > maxStateChoices {
					t.Fatalf("seed %d trial %d: choices len=%d out of [1,%d]", seed, trial, len(stateField.Choices), maxStateChoices)
				}
				if stateField.Value != selectedID {
					t.Fatalf("seed %d trial %d: state_id value=%q, want %q", seed, trial, stateField.Value, selectedID)
				}
				seenChoices := map[string]bool{}
				found := false
				for _, ch := range stateField.Choices {
					if validID(ch.Value) != nil || seenChoices[ch.Value] || ch.Title == "" || len([]rune(ch.Title)) > 100 {
						t.Fatalf("seed %d trial %d: invalid choice %+v", seed, trial, ch)
					}
					seenChoices[ch.Value] = true
					if ch.Value == selectedID {
						found = true
					}
				}
				if !found {
					t.Fatalf("seed %d trial %d: selected state %q missing from choices", seed, trial, selectedID)
				}
				// Classify whether selectedID was within first 50 or beyond.
				idx := -1
				for i, id := range validRenderableIDs {
					if id == selectedID {
						idx = i
						break
					}
				}
				if idx >= maxStateChoices {
					overCapPreserved++
				} else {
					inWindowPreserved++
				}
			} else {
				if hasField {
					t.Fatalf("seed %d trial %d: unrepresentable state %q rendered state_id field with fallback %q", seed, trial, selectedID, stateField.Value)
				}
				if len(validRenderableIDs) == 0 {
					zeroValidOmitted++
				} else {
					unrepresentableOmitted++
				}
			}

			// Priority-only review view must always pass wire.CheckView too.
			revSt := st
			revSt.Mode = "review-edit"
			if !hasField {
				revSt.StateID = ""
			}
			rev := editView(&ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, revSt, states)
			if err := wire.CheckView(rev); err != nil {
				t.Fatalf("seed %d trial %d: review-edit CheckView failed: %v", seed, trial, err)
			}
		}
	}

	if inWindowPreserved == 0 || overCapPreserved == 0 || unrepresentableOmitted == 0 || zeroValidOmitted == 0 {
		t.Fatalf("anti-vacuity failure: inWindowPreserved=%d overCapPreserved=%d unrepresentableOmitted=%d zeroValidOmitted=%d",
			inWindowPreserved, overCapPreserved, unrepresentableOmitted, zeroValidOmitted)
	}
}
