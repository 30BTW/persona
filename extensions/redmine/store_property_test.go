package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWriteStoreSingleflightConcurrencySemantics(t *testing.T) {
	t.Run("overlapping duplicate shares leader result, mismatch fails fast, unrelated runs concurrently", func(t *testing.T) {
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
			text, replayed, err := store.commitCtx(t.Context(), "dup-1", "redmine_create_issue:k-a", "redmine_create_issue:k-a", func() (string, error) {
				calls.Add(1)
				close(started)
				<-release
				return "Created Redmine issue #43: Task", nil
			})
			leaderCh <- res{text: text, replayed: replayed, err: err}
		}()

		<-started
		for range 2 {
			go func() {
				text, replayed, err := store.commitCtx(t.Context(), "dup-1", "redmine_create_issue:k-a", "redmine_create_issue:k-a", func() (string, error) {
					calls.Add(1)
					return "should not run", nil
				})
				waiterCh <- res{text: text, replayed: replayed, err: err}
			}()
		}

		<-waiterJoined
		<-waiterJoined

		// Parameter mismatch on same in-flight request_id fails immediately while leader is blocked.
		if _, _, err := store.commitCtx(t.Context(), "dup-1", "redmine_create_issue:k-b", "redmine_create_issue:k-b", func() (string, error) {
			calls.Add(1)
			return "bad", nil
		}); !errors.Is(err, errReceiptMismatch) {
			t.Fatalf("in-flight mismatch = %v, want errReceiptMismatch", err)
		}

		// Independent request_id must execute and finish without blocking on dup-1.
		otherText, otherReplayed, otherErr := store.commitCtx(t.Context(), "independent-2", "redmine_create_issue:k-other", "redmine_create_issue:k-other", func() (string, error) {
			return "Created Redmine issue #44: Other", nil
		})
		if otherErr != nil || otherReplayed || otherText != "Created Redmine issue #44: Other" {
			t.Fatalf("independent request = (%q, %v, %v)", otherText, otherReplayed, otherErr)
		}

		close(release)
		lr := <-leaderCh
		if lr.err != nil || lr.replayed || lr.text != "Created Redmine issue #43: Task" {
			t.Fatalf("leader result = %+v", lr)
		}
		for range 2 {
			wr := <-waiterCh
			if wr.err != nil || !wr.replayed || wr.text != "Created Redmine issue #43: Task" {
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
			_, _, err := store.commitCtx(t.Context(), "wait-cancel", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
				close(started)
				<-release
				return "Created Redmine issue #45: OK", nil
			})
			leaderErr <- err
		}()

		<-started
		wctx, wcancel := context.WithCancel(t.Context())
		waiterErr := make(chan error, 1)
		go func() {
			_, _, err := store.commitCtx(wctx, "wait-cancel", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
				return "should not run", nil
			})
			waiterErr <- err
		}()

		<-waiterJoined
		wcancel()
		if err := <-waiterErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter = %v, want context.Canceled", err)
		}

		close(release)
		if err := <-leaderErr; err != nil {
			t.Fatalf("leader failed after waiter canceled: %v", err)
		}

		text, replayed, err := store.commitCtx(t.Context(), "wait-cancel", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
			return "should not run", nil
		})
		if err != nil || !replayed || text != "Created Redmine issue #45: OK" {
			t.Fatalf("post-cancel replay = (%q, %v, %v)", text, replayed, err)
		}
	})

	t.Run("leader context cancellation unblocks leader while isolated goroutine finishes cleanly for waiters", func(t *testing.T) {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		started := make(chan struct{})
		release := make(chan struct{})
		waiterJoined := make(chan struct{}, 1)
		store.onWait = func() { waiterJoined <- struct{}{} }

		lctx, lcancel := context.WithCancel(t.Context())
		leaderErr := make(chan error, 1)
		go func() {
			_, _, err := store.commitCtx(lctx, "leader-cancel", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
				close(started)
				<-release
				return "Created Redmine issue #46: Finished", nil
			})
			leaderErr <- err
		}()

		<-started
		type wres struct {
			text     string
			replayed bool
			err      error
		}
		waiterCh := make(chan wres, 1)
		go func() {
			txt, rep, err := store.commitCtx(t.Context(), "leader-cancel", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
				return "should not run", nil
			})
			waiterCh <- wres{text: txt, replayed: rep, err: err}
		}()

		<-waiterJoined
		lcancel()
		if err := <-leaderErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled leader = %v, want context.Canceled", err)
		}

		close(release)
		wr := <-waiterCh
		if wr.err != nil || !wr.replayed || wr.text != "Created Redmine issue #46: Finished" {
			t.Fatalf("waiter after leader cancel = %+v", wr)
		}

		store.mu.Lock()
		inflightLen := len(store.inflight)
		store.mu.Unlock()
		if inflightLen != 0 {
			t.Fatalf("leaked inflight entries: %d", inflightLen)
		}
	})

	t.Run("leader panic is recovered cleanly in isolated goroutine and wakes leader and waiter with unknown outcome", func(t *testing.T) {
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
			_, _, err := store.commitCtx(t.Context(), "panic-1", "redmine_create_issue:kp", "redmine_create_issue:kp", func() (string, error) {
				close(started)
				<-release
				panic("simulated write panic")
			})
			leaderErr <- err
		}()

		<-started
		waiterErr := make(chan error, 1)
		go func() {
			_, _, err := store.commitCtx(t.Context(), "panic-1", "redmine_create_issue:kp", "redmine_create_issue:kp", func() (string, error) {
				return "should not run", nil
			})
			waiterErr <- err
		}()

		<-waiterJoined
		close(release)

		if err := <-leaderErr; !errors.Is(err, errUnknownOutcome) {
			t.Fatalf("leader after panic = %v, want errUnknownOutcome", err)
		}
		if err := <-waiterErr; !errors.Is(err, errUnknownOutcome) {
			t.Fatalf("waiter after panic = %v, want errUnknownOutcome", err)
		}
		if _, _, err := store.commitCtx(t.Context(), "panic-1", "redmine_create_issue:kp", "redmine_create_issue:kp", func() (string, error) {
			return "should not run", nil
		}); !errors.Is(err, errUnknownOutcome) {
			t.Fatalf("retry after panic = %v, want errUnknownOutcome", err)
		}
		store.mu.Lock()
		inflightLen := len(store.inflight)
		store.mu.Unlock()
		if inflightLen != 0 {
			t.Fatalf("leaked inflight entries after panic: %d", inflightLen)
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
		if _, _, err := store.commitCtx(cctx, "pre-cancel", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
			ran = true
			return "ok", nil
		}); !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled commit = %v, want context.Canceled", err)
		}
		if ran {
			t.Fatal("pre-canceled commit executed fn")
		}
		text, replayed, err := store.commitCtx(t.Context(), "pre-cancel", "redmine_create_issue:k1", "redmine_create_issue:k1", func() (string, error) {
			return "Created Redmine issue #47: Live", nil
		})
		if err != nil || replayed || text != "Created Redmine issue #47: Live" {
			t.Fatalf("live commit after pre-cancel = (%q, %v, %v)", text, replayed, err)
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
		numSeeds     = 16
		stepsPerSeed = 110
		idPoolSize   = 24
		maxPoolKeys  = 3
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
		totalWritePanics          int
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
		panicNextWrite := false
		realWrite := func(path string, data []byte) error {
			if panicNextWrite {
				panicNextWrite = false
				panic("injected write panic")
			}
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
				t.Fatalf("seed %d step %d: mem entries=%d != oracle=%d", seed, step, len(store.entries), len(oracle))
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
				t.Fatalf("seed %d step %d: unmarshal disk: %v", seed, step, err)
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
			roll := rng.IntN(100)
			switch {
			case roll < 6:
				// Restart from disk.
				reopened, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d: reopen: %v", seed, step, err)
				}
				reopened.writeFn = realWrite
				store = reopened
				totalRestarts++
				verifyInvariants(step)
				continue

			case roll < 11:
				// Invalid request ID must fail without mutating state.
				badID := []string{"", "   ", strings.Repeat("x", maxRequestIDBytes+1), "bad\x00id", "bad\u202eid"}[rng.IntN(5)]
				if _, _, err := store.commitCtx(t.Context(), badID, "redmine_create_issue:k", "redmine_create_issue:k", func() (string, error) {
					t.Fatalf("seed %d step %d: fn ran for invalid ID", seed, step)
					return "", nil
				}); err == nil {
					t.Fatalf("seed %d step %d: accepted invalid ID %q", seed, step, badID)
				}
				totalInvalidIDs++
				verifyInvariants(step)
				continue
			}

			id := fmt.Sprintf("req-%02d", rng.IntN(idPoolSize))
			key := fmt.Sprintf("redmine_create_issue:payload-%d", rng.IntN(maxPoolKeys))
			digest := receiptKeyDigest(key)

			if _, exists := oracle[id]; !exists && roll < 17 {
				// Pre-canceled context must fail fast without consuming slot.
				cctx, cancel := context.WithCancel(t.Context())
				cancel()
				if _, _, err := store.commitCtx(cctx, id, key, key, func() (string, error) {
					t.Fatalf("seed %d step %d: fn ran on pre-canceled ctx", seed, step)
					return "", nil
				}); !errors.Is(err, context.Canceled) {
					t.Fatalf("seed %d step %d: pre-canceled err=%v", seed, step, err)
				}
				totalPreCanceled++
				verifyInvariants(step)
				continue
			}

			existing, hasExisting := oracle[id]
			if hasExisting {
				_, replayed, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					t.Fatalf("seed %d step %d: fn re-executed for existing receipt %q (%+v)", seed, step, id, existing)
					return "", nil
				})
				if existing.key != digest {
					if !errors.Is(err, errReceiptMismatch) {
						t.Fatalf("seed %d step %d: mismatch err=%v", seed, step, err)
					}
					totalKeyMismatches++
				} else if existing.status == "done" {
					if err != nil || !replayed {
						t.Fatalf("seed %d step %d: done replay got (%v, %v)", seed, step, replayed, err)
					}
					totalDoneReplays++
				} else {
					if !errors.Is(err, errUnknownOutcome) {
						t.Fatalf("seed %d step %d: pending retry got %v", seed, step, err)
					}
					totalUnknownOutcomes++
				}
				verifyInvariants(step)
				continue
			}

			outcome := rng.IntN(100)
			switch {
			case outcome < 12:
				// First write fails before fn runs -> rolled back cleanly.
				failNextWrite = true
				_, _, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					t.Fatalf("seed %d step %d: fn ran after pending write failure", seed, step)
					return "", nil
				})
				if err == nil {
					t.Fatalf("seed %d step %d: expected pending write failure", seed, step)
				}
				totalPendingDiskFails++

			case outcome < 26:
				// Pre-write failure cleans up pending receipt.
				_, _, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					return "", asPreWriteErr(errNotFound)
				})
				if !errors.Is(err, errNotFound) {
					t.Fatalf("seed %d step %d: preWrite err=%v", seed, step, err)
				}
				totalPreWriteCleanups++

			case outcome < 34:
				// Pre-write failure where cleanup write fails -> pending stays on disk & memory.
				_, _, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					failNextWrite = true
					return "", asPreWriteErr(errNotFound)
				})
				if !errors.Is(err, errNotFound) {
					t.Fatalf("seed %d step %d: preWrite cleanup-fail err=%v", seed, step, err)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				totalPreWriteDiskFailKeep++

			case outcome < 46:
				// Post-write remote failure -> stays pending.
				_, _, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					execCount[id]++
					return "", errUnavailable
				})
				if err == nil || !strings.Contains(err.Error(), "unknown") {
					t.Fatalf("seed %d step %d: remote fail err=%v", seed, step, err)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				totalUnknownOutcomes++

			case outcome < 54:
				// Panic inside fn -> recovered cleanly, stays pending.
				_, _, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					execCount[id]++
					panic("model fn panic")
				})
				if !errors.Is(err, errUnknownOutcome) {
					t.Fatalf("seed %d step %d: panic err=%v", seed, step, err)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				totalPanics++

			case outcome < 62:
				// Panic inside final writeFn -> recovered cleanly, rolled back to pending.
				_, _, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					execCount[id]++
					panicNextWrite = true
					return fmt.Sprintf("Created Redmine issue #%d: PanicWrite", step+1), nil
				})
				if !errors.Is(err, errUnknownOutcome) {
					t.Fatalf("seed %d step %d: write panic err=%v", seed, step, err)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				totalWritePanics++

			case outcome < 72:
				// Final done disk write fails -> rolled back to pending.
				_, _, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					execCount[id]++
					failNextWrite = true
					return fmt.Sprintf("Created Redmine issue #%d: Rollback", step+1), nil
				})
				if err == nil || !strings.Contains(err.Error(), "may have completed") {
					t.Fatalf("seed %d step %d: done disk fail err=%v", seed, step, err)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				totalDoneDiskFails++

			default:
				// Successful commit.
				wantText := fmt.Sprintf("Created Redmine issue #%d: Seed %d", step+1, seed)
				gotText, replayed, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					execCount[id]++
					return wantText, nil
				})
				if err != nil || replayed || gotText != wantText {
					t.Fatalf("seed %d step %d: success=(%q,%v,%v)", seed, step, gotText, replayed, err)
				}
				oracle[id] = modelReceipt{key: digest, status: "done", text: wantText}
				totalSuccesses++
			}

			if execCount[id] > 1 {
				t.Fatalf("seed %d step %d: id %q executed %d times (>1)", seed, step, id, execCount[id])
			}
			verifyInvariants(step)
		}
	}

	// Dedicated capacity saturation check (256 receipts -> 257th rejected, existing replay still works).
	capDir := t.TempDir()
	capStore, err := openWriteStore(capDir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxReceipts {
		id := fmt.Sprintf("cap-%03d", i)
		key := fmt.Sprintf("redmine_create_issue:cap-%d", i)
		if _, _, err := capStore.commitCtx(t.Context(), id, key, key, func() (string, error) {
			return "Created Redmine issue #1: Cap", nil
		}); err != nil {
			t.Fatalf("capacity fill %d failed: %v", i, err)
		}
	}
	if _, _, err := capStore.commitCtx(t.Context(), "cap-overflow", "redmine_create_issue:over", "redmine_create_issue:over", func() (string, error) {
		t.Fatal("fn ran past capacity limit")
		return "", nil
	}); !errors.Is(err, errReceiptsFull) {
		t.Fatalf("overflow commit = %v, want errReceiptsFull", err)
	}
	totalCapacityRejections++
	if txt, rep, err := capStore.commitCtx(t.Context(), "cap-000", "redmine_create_issue:cap-0", "redmine_create_issue:cap-0", func() (string, error) {
		t.Fatal("existing done receipt re-ran at capacity")
		return "", nil
	}); err != nil || !rep || txt != "Created Redmine issue #1: Cap" {
		t.Fatalf("existing replay at capacity = (%q, %v, %v)", txt, rep, err)
	}

	// Anti-vacuity gate: every modeled state transition must have been exercised.
	checks := map[string]int{
		"successes":           totalSuccesses,
		"done_replays":        totalDoneReplays,
		"key_mismatches":      totalKeyMismatches,
		"pre_write_cleanups":  totalPreWriteCleanups,
		"pre_write_disk_keep": totalPreWriteDiskFailKeep,
		"unknown_outcomes":    totalUnknownOutcomes,
		"pending_disk_fails":  totalPendingDiskFails,
		"done_disk_fails":     totalDoneDiskFails,
		"fn_panics":           totalPanics,
		"write_panics":        totalWritePanics,
		"restarts":            totalRestarts,
		"pre_canceled":        totalPreCanceled,
		"invalid_ids":         totalInvalidIDs,
		"capacity_rejections": totalCapacityRejections,
	}
	for name, count := range checks {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: transition %q had 0 hits", name)
		}
	}
}

func TestWriteStoreConcurrentSingleflightProperty(t *testing.T) {
	const numSeeds = 10

	var (
		totalWaiterCoalesced atomic.Int64
		totalMismatches      atomic.Int64
		totalWaiterCancels   atomic.Int64
		totalLeaderPanics    atomic.Int64
		totalRollbacks       atomic.Int64
		totalIndependentDone atomic.Int64
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed+1000, seed*0x517cc1b727220a95))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: openWriteStore: %v", seed, err)
		}

		var failDoneWrite atomic.Bool
		store.writeFn = func(path string, data []byte) error {
			if failDoneWrite.CompareAndSwap(true, false) {
				return errors.New("injected concurrent done write fail")
			}
			return os.WriteFile(path, data, 0o600)
		}

		for wave := range 6 {
			id := fmt.Sprintf("sf-%d-%d", seed, wave)
			key := fmt.Sprintf("redmine_create_issue:wave-%d-%d", seed, wave)
			altKey := fmt.Sprintf("redmine_create_issue:alt-%d-%d", seed, wave)
			mode := (int(seed) + wave) % 4 // 0=ok, 1=panic, 2=rollback, 3=prewrite-err

			started := make(chan struct{})
			release := make(chan struct{})
			waiterReady := make(chan struct{}, 4)
			store.mu.Lock()
			store.onWait = func() { waiterReady <- struct{}{} }
			store.mu.Unlock()

			var execs atomic.Int32
			var wg sync.WaitGroup

			// Leader goroutine.
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, _ = store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					execs.Add(1)
					close(started)
					<-release
					switch mode {
					case 1:
						panic("seeded concurrent panic")
					case 2:
						failDoneWrite.Store(true)
						return "Created Redmine issue #99: Rollback", nil
					case 3:
						return "", asPreWriteErr(errNotFound)
					default:
						return fmt.Sprintf("Created Redmine issue #%d: Wave", wave+1), nil
					}
				})
			}()

			<-started

			// Waiter 1: same key, stays until completion.
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, rep, err := store.commitCtx(t.Context(), id, key, key, func() (string, error) {
					execs.Add(1)
					return "should not run", nil
				})
				if mode == 0 && err == nil && rep {
					totalWaiterCoalesced.Add(1)
				}
				if mode == 1 && errors.Is(err, errUnknownOutcome) {
					totalLeaderPanics.Add(1)
				}
				if mode == 2 && err != nil && strings.Contains(err.Error(), "may have completed") {
					totalRollbacks.Add(1)
				}
			}()

			// Waiter 2: same key, cancels deterministically once joined.
			wctx, wcancel := context.WithCancel(t.Context())
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, err := store.commitCtx(wctx, id, key, key, func() (string, error) {
					execs.Add(1)
					return "should not run", nil
				})
				if errors.Is(err, context.Canceled) {
					totalWaiterCancels.Add(1)
				}
			}()

			// Wait deterministically for both waiters to join before proceeding.
			<-waiterReady
			<-waiterReady
			wcancel()

			// Mismatched key on same request_id must fail fast while leader is still blocked.
			if _, _, err := store.commitCtx(t.Context(), id, altKey, altKey, func() (string, error) {
				execs.Add(1)
				return "bad", nil
			}); !errors.Is(err, errReceiptMismatch) {
				t.Fatalf("seed %d wave %d: mismatch=%v", seed, wave, err)
			}
			totalMismatches.Add(1)

			// Independent request_id must complete while leader is still blocked.
			indID := fmt.Sprintf("ind-%d-%d-%d", seed, wave, rng.IntN(1000))
			indKey := "redmine_create_issue:" + indID
			if txt, rep, err := store.commitCtx(t.Context(), indID, indKey, indKey, func() (string, error) {
				return "Created Redmine issue #77: Ind", nil
			}); err != nil || rep || txt != "Created Redmine issue #77: Ind" {
				t.Fatalf("seed %d wave %d: independent=(%q,%v,%v)", seed, wave, txt, rep, err)
			}
			totalIndependentDone.Add(1)

			close(release)
			wg.Wait()

			if execs.Load() != 1 {
				t.Fatalf("seed %d wave %d: execs=%d, want 1", seed, wave, execs.Load())
			}
		}

		// After all waves, inflight must be empty and reloaded disk state must equal memory.
		store.mu.Lock()
		if len(store.inflight) != 0 {
			store.mu.Unlock()
			t.Fatalf("seed %d: leaked inflight=%d", seed, len(store.inflight))
		}
		memCount := len(store.entries)
		store.mu.Unlock()

		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: reopen failed: %v", seed, err)
		}
		if len(reloaded.entries) != memCount {
			t.Fatalf("seed %d: disk entries=%d != mem entries=%d", seed, len(reloaded.entries), memCount)
		}
	}

	if totalWaiterCoalesced.Load() == 0 || totalMismatches.Load() == 0 || totalWaiterCancels.Load() == 0 ||
		totalLeaderPanics.Load() == 0 || totalRollbacks.Load() == 0 || totalIndependentDone.Load() == 0 {
		t.Fatalf("anti-vacuity failure: coalesced=%d mismatch=%d cancel=%d panic=%d rollback=%d ind=%d",
			totalWaiterCoalesced.Load(), totalMismatches.Load(), totalWaiterCancels.Load(),
			totalLeaderPanics.Load(), totalRollbacks.Load(), totalIndependentDone.Load())
	}
}

func TestCollectIssuesBoundedProperty(t *testing.T) {
	var (
		totalNormal        int
		totalCapped        int
		totalEmptyStop     int
		totalFilteredItems int
	)

	for seed := uint64(1); seed <= 12; seed++ {
		rng := rand.New(rand.NewPCG(seed+5000, seed*0x94d049bb133111eb))
		scenario := seed % 4 // 0=normal, 1=oversized cap, 2=empty batch with huge total, 3=duplicates+invalids

		normalTotal := 60 + rng.IntN(80)
		bigTotal := 400 + rng.IntN(300)
		var fetches atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fetches.Add(1)
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			w.Header().Set("Content-Type", "application/json")
			switch scenario {
			case 0:
				var items []issue
				for i := 0; i < 50 && offset+i < normalTotal; i++ {
					id := int64(offset + i + 1)
					items = append(items, issue{ID: id, Subject: fmt.Sprintf("Task %d", id), Project: namedResource{ID: 7, Name: "Reading"}})
				}
				_ = json.NewEncoder(w).Encode(issuePage{Issues: items, TotalCount: normalTotal, Limit: 50, Offset: offset})
			case 1:
				items := make([]issue, 50)
				for i := range items {
					id := int64(offset + i + 1)
					items[i] = issue{ID: id, Subject: fmt.Sprintf("Big %d", id), Project: namedResource{ID: 7, Name: "Reading"}}
				}
				_ = json.NewEncoder(w).Encode(issuePage{Issues: items, TotalCount: bigTotal, Limit: 50, Offset: offset})
			case 2:
				_ = json.NewEncoder(w).Encode(issuePage{Issues: nil, TotalCount: 5000, Limit: 50, Offset: offset})
			case 3:
				// Heavy overlap + invalid items (ID=0, blank subject).
				items := make([]issue, 50)
				for i := range items {
					switch i % 5 {
					case 0:
						items[i] = issue{ID: 0, Subject: "bad id"}
					case 1:
						items[i] = issue{ID: int64(offset + i + 1), Subject: "   \u202e "}
					case 2:
						items[i] = issue{ID: 1, Subject: "dup 1", Project: namedResource{ID: 7, Name: "Reading"}}
					default:
						id := int64(offset + i + 1)
						items[i] = issue{ID: id, Subject: fmt.Sprintf("Valid %d", id), Project: namedResource{ID: 7, Name: "Reading"}}
					}
				}
				_ = json.NewEncoder(w).Encode(issuePage{Issues: items, TotalCount: 2000, Limit: 50, Offset: offset})
			}
		}))

		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		reqOffset := []int{50, 200, maxViewOffset, maxViewOffset}[scenario]
		items, more, capped, _, err := a.collectIssues(t.Context(), reqOffset)
		if err != nil {
			srv.Close()
			t.Fatalf("seed %d: collectIssues: %v", seed, err)
		}
		if len(items) > maxViewRecords {
			srv.Close()
			t.Fatalf("seed %d: len(items)=%d > %d", seed, len(items), maxViewRecords)
		}
		if fetches.Load() > maxCollectPages {
			srv.Close()
			t.Fatalf("seed %d: fetches=%d > %d", seed, fetches.Load(), maxCollectPages)
		}
		if more && capped {
			srv.Close()
			t.Fatalf("seed %d: both more and capped were true", seed)
		}
		seen := map[int64]bool{}
		for _, it := range items {
			if it.ID <= 0 || sanitizeInline(it.Subject) == "" || seen[it.ID] {
				srv.Close()
				t.Fatalf("seed %d: invalid or duplicate item %+v", seed, it)
			}
			seen[it.ID] = true
		}

		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Offset: reqOffset})
		srv.Close()
		if err != nil || wire.CheckView(v) != nil {
			t.Fatalf("seed %d: rendered view failed CheckView: %v", seed, err)
		}

		switch scenario {
		case 0:
			totalNormal++
		case 1:
			if !capped {
				t.Fatalf("seed %d: expected capped=true on oversized list", seed)
			}
			totalCapped++
		case 2:
			if fetches.Load() != 2 { // 1 for collectIssues + 1 for a.page
				t.Fatalf("seed %d: empty batch did not stop on first fetch (fetches=%d)", seed, fetches.Load())
			}
			totalEmptyStop++
		case 3:
			if len(items) == 0 {
				t.Fatalf("seed %d: valid items lost during filtering", seed)
			}
			totalFilteredItems++
		}
	}

	if totalNormal == 0 || totalCapped == 0 || totalEmptyStop == 0 || totalFilteredItems == 0 {
		t.Fatalf("anti-vacuity failure: normal=%d capped=%d empty=%d filtered=%d",
			totalNormal, totalCapped, totalEmptyStop, totalFilteredItems)
	}
}
