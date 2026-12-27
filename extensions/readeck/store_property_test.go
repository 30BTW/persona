package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

type propertyEntry struct {
	key    string
	status string
	text   string
}

// TestWriteStoreStateMachineProperty drives the two-phase receipt state machine
// across deterministic seeded sequences and asserts memory and disk stay equal
// to a simple oracle after every reload. Each modeled transition is exercised
// and guarded by an explicit anti-vacuity gate.
func TestWriteStoreStateMachineProperty(t *testing.T) {
	const numSeeds = 12

	var (
		succeeded          int
		replayed           int
		mismatched         int
		pendingRetried     int
		fnFailed           int
		persistRolled      int
		panicked           int
		diskReloads        int
		historyRejected    int
		coalesced          int
		waiterCanceled     int
		concurrentConflict int
		panicWokeWaiter    int
	)

	for seed := range numSeeds {
		rng := rand.New(rand.NewPCG(uint64(seed+101), uint64(seed*31+7)))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d open: %v", seed, err)
		}
		oracle := map[string]propertyEntry{}
		pool := make([]string, 0, 24)
		for i := range 24 {
			pool = append(pool, fmt.Sprintf("s%d-req-%d", seed, i))
		}

		checkDisk := func(step int) {
			t.Helper()
			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatalf("seed %d step %d reload: %v", seed, step, err)
			}
			diskReloads++
			if len(reloaded.entries) != len(oracle) || len(store.entries) != len(oracle) {
				t.Fatalf("seed %d step %d: len mem=%d disk=%d oracle=%d", seed, step, len(store.entries), len(reloaded.entries), len(oracle))
			}
			for id, want := range oracle {
				gotMem, okMem := store.entries[id]
				gotDisk, okDisk := reloaded.entries[id]
				if !okMem || !okDisk {
					t.Fatalf("seed %d step %d id %s missing mem=%v disk=%v", seed, step, id, okMem, okDisk)
				}
				wantDigest := receiptKeyDigest(want.key)
				if gotMem.Key != wantDigest || gotMem.Status != want.status || gotMem.Text != want.text ||
					gotDisk.Key != wantDigest || gotDisk.Status != want.status || gotDisk.Text != want.text {
					t.Fatalf("seed %d step %d id %s diverged mem=%+v disk=%+v want=%+v", seed, step, id, gotMem, gotDisk, want)
				}
			}
			store = reloaded
		}

		// failDoneWrite injects a failure on the second write of the current
		// commit (the done receipt); the first write is the pending receipt.
		failDoneWrite := func() {
			writes := 0
			store.writeFn = func(_ string, data []byte) error {
				writes++
				if writes == 2 {
					return errors.New("injected persist failure")
				}
				return os.WriteFile(filepath.Join(dir, "write-receipts.json"), data, 0o600)
			}
		}

		// Guaranteed coverage walk for every transition.
		// 1. Fresh success.
		id := pool[0]
		wantText := fmt.Sprintf("ok-%d", rng.IntN(100000))
		got, err := store.commit(id, "k0", func() (string, error) { return wantText, nil })
		if err != nil || got != wantText {
			t.Fatalf("seed %d fresh success: %q %v", seed, got, err)
		}
		oracle[id] = propertyEntry{"k0", "done", wantText}
		succeeded++

		// 2. Done replay returns cached text without executing.
		calls := 0
		got, err = store.commit(id, "k0", func() (string, error) { calls++; return "x", nil })
		if err != nil || got != wantText || calls != 0 {
			t.Fatalf("seed %d done replay: %q %v calls=%d", seed, got, err, calls)
		}
		replayed++

		// 3. Same id, different key is rejected.
		if _, err = store.commit(id, "k-other", func() (string, error) { t.Fatal("mismatch ran fn"); return "", nil }); err == nil {
			t.Fatalf("seed %d mismatch accepted", seed)
		}
		mismatched++

		// 4. Remote failure leaves a pending receipt.
		id = pool[1]
		if _, err = store.commit(id, "k0", func() (string, error) { return "", errors.New("remote boom") }); err == nil {
			t.Fatalf("seed %d fn failure accepted", seed)
		}
		oracle[id] = propertyEntry{"k0", "pending", ""}
		fnFailed++

		// 5. Pending retry fails closed without executing.
		calls = 0
		if _, err = store.commit(id, "k0", func() (string, error) { calls++; return "", nil }); err == nil || calls != 0 {
			t.Fatalf("seed %d pending retry: err=%v calls=%d", seed, err, calls)
		}
		pendingRetried++

		// 6. Done-write failure rolls memory back to pending and matches disk.
		id = pool[2]
		failDoneWrite()
		if _, err = store.commit(id, "k0", func() (string, error) { return "saved", nil }); err == nil {
			t.Fatalf("seed %d expected persist failure", seed)
		}
		store.writeFn = nil
		if got := store.entries[id].Status; got != "pending" {
			t.Fatalf("seed %d rollback status = %q", seed, got)
		}
		oracle[id] = propertyEntry{"k0", "pending", ""}
		persistRolled++
		checkDisk(6)

		// 7. Panic is contained and leaves pending; lock is released.
		id = pool[3]
		if _, err = store.commit(id, "k0", func() (string, error) { panic("seeded boom") }); err == nil {
			t.Fatalf("seed %d panic was not contained", seed)
		}
		if got := store.entries[id].Status; got != "pending" {
			t.Fatalf("seed %d panic status = %q", seed, got)
		}
		oracle[id] = propertyEntry{"k0", "pending", ""}
		panicked++
		if _, err = store.commit(pool[4], "k0", func() (string, error) { return "after-panic", nil }); err != nil {
			t.Fatalf("seed %d lock not released after panic: %v", seed, err)
		}
		oracle[pool[4]] = propertyEntry{"k0", "done", "after-panic"}

		// Seeded random walk over existing and fresh ids.
		for step := range 40 {
			id = pool[rng.IntN(len(pool))]
			key := fmt.Sprintf("k%d", rng.IntN(3))
			existing, has := oracle[id]
			switch {
			case has && existing.key != key:
				if _, err := store.commit(id, key, func() (string, error) { return "", nil }); err == nil {
					t.Fatalf("seed %d step %d mismatch accepted", seed, step)
				}
				mismatched++
			case has && existing.status == "done":
				calls = 0
				got, err := store.commit(id, key, func() (string, error) { calls++; return "x", nil })
				if err != nil || got != existing.text || calls != 0 {
					t.Fatalf("seed %d step %d replay mismatch: %q %v calls=%d", seed, step, got, err, calls)
				}
				replayed++
			case has:
				if _, err := store.commit(id, key, func() (string, error) { return "", nil }); err == nil {
					t.Fatalf("seed %d step %d pending retry succeeded", seed, step)
				}
				pendingRetried++
			default:
				switch rng.IntN(3) {
				case 0:
					txt := fmt.Sprintf("rand-%d-%d", seed, step)
					if got, err := store.commit(id, key, func() (string, error) { return txt, nil }); err != nil || got != txt {
						t.Fatalf("seed %d step %d success: %q %v", seed, step, got, err)
					}
					oracle[id] = propertyEntry{key, "done", txt}
					succeeded++
				case 1:
					if _, err := store.commit(id, key, func() (string, error) { return "", errors.New("boom") }); err == nil {
						t.Fatalf("seed %d step %d fn failure accepted", seed, step)
					}
					oracle[id] = propertyEntry{key, "pending", ""}
					fnFailed++
				default:
					failDoneWrite()
					if _, err := store.commit(id, key, func() (string, error) { return "x", nil }); err == nil {
						t.Fatalf("seed %d step %d rollback accepted", seed, step)
					}
					store.writeFn = nil
					oracle[id] = propertyEntry{key, "pending", ""}
					persistRolled++
				}
			}
			if step%10 == 9 {
				checkDisk(step)
			}
		}
		checkDisk(99)
	}

	// Capacity gate on a dedicated in-memory store.
	full := newWriteStore("")
	for i := range maxReceiptEntries {
		if _, err := full.commit(fmt.Sprintf("full-%d", i), "k", func() (string, error) { return "ok", nil }); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	if _, err := full.commit("overflow", "k", func() (string, error) { return "x", nil }); err == nil {
		t.Fatal("history overflow accepted")
	}
	historyRejected++

	// Concurrent singleflight / cancellation / conflict / panic-wake coverage.
	conc := newWriteStore("")
	entered := make(chan struct{})
	release := make(chan struct{})
	var concCalls atomic.Int32
	concFn := func() (string, error) {
		concCalls.Add(1)
		close(entered)
		<-release
		return "shared", nil
	}
	go func() { _, _ = conc.commitCtx(context.Background(), "cc", "k", concFn) }()
	<-entered

	joined := make(chan struct{})
	conc.onWait = func() { close(joined) }
	wctx, cancel := context.WithCancel(context.Background())
	wErr := make(chan error, 1)
	go func() { _, err := conc.commitCtx(wctx, "cc", "k", concFn); wErr <- err }()
	<-joined
	cancel()
	if err := <-wErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("property waiter cancel err = %v", err)
	}
	waiterCanceled++

	if _, err := conc.commitCtx(context.Background(), "cc", "other", concFn); !errors.Is(err, errReceiptMismatch) {
		t.Fatalf("property concurrent mismatch = %v", err)
	}
	concurrentConflict++

	joined2 := make(chan struct{})
	conc.onWait = func() { close(joined2) }
	w2Err := make(chan error, 1)
	w2Text := make(chan string, 1)
	go func() {
		txt, err := conc.commitCtx(context.Background(), "cc", "k", concFn)
		w2Text <- txt
		w2Err <- err
	}()
	<-joined2
	close(release)
	if err := <-w2Err; err != nil || <-w2Text != "shared" {
		t.Fatalf("property coalesced waiter: err=%v", err)
	}
	if concCalls.Load() != 1 {
		t.Fatalf("property singleflight calls = %d", concCalls.Load())
	}
	coalesced++

	// Panic leader wakes a joined waiter and clears inflight.
	pEntered := make(chan struct{})
	pRelease := make(chan struct{})
	pJoined := make(chan struct{})
	conc.onWait = func() { close(pJoined) }
	go func() {
		_, _ = conc.commitCtx(context.Background(), "cp", "k", func() (string, error) {
			close(pEntered)
			<-pRelease
			panic("seeded")
		})
	}()
	<-pEntered
	pErr := make(chan error, 1)
	go func() {
		_, err := conc.commitCtx(context.Background(), "cp", "k", func() (string, error) { return "x", nil })
		pErr <- err
	}()
	<-pJoined
	close(pRelease)
	if err := <-pErr; err == nil {
		t.Fatal("property panic waiter was not woken")
	}
	conc.mu.Lock()
	pending := conc.entries["cp"].Status
	inflight := len(conc.inflight)
	conc.mu.Unlock()
	if pending != "pending" || inflight != 0 {
		t.Fatalf("property panic state pending=%q inflight=%d", pending, inflight)
	}
	panicWokeWaiter++

	for name, count := range map[string]int{
		"succeeded":          succeeded,
		"replayed":           replayed,
		"mismatched":         mismatched,
		"pendingRetried":     pendingRetried,
		"fnFailed":           fnFailed,
		"persistRolled":      persistRolled,
		"panicked":           panicked,
		"diskReloads":        diskReloads,
		"historyRejected":    historyRejected,
		"coalesced":          coalesced,
		"waiterCanceled":     waiterCanceled,
		"concurrentConflict": concurrentConflict,
		"panicWokeWaiter":    panicWokeWaiter,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: transition %q was never exercised", name)
		}
	}
}

// TestWriteStoreSameRequestIDRunsOnce proves concurrent callers sharing an id
// execute the external write exactly once and all receive the same result.
func TestWriteStoreSameRequestIDRunsOnce(t *testing.T) {
	store := newWriteStore("")
	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	fn := func() (string, error) {
		calls.Add(1)
		close(entered)
		<-release
		return "once", nil
	}

	const n = 8
	var wg sync.WaitGroup
	texts := make(chan string, n)
	errs := make(chan error, n)
	wg.Add(n)
	for i := range n {
		go func() {
			defer wg.Done()
			txt, err := store.commit("coal-1", "k1", fn)
			texts <- txt
			errs <- err
		}()
		if i == 0 {
			<-entered
		}
	}
	close(release)
	wg.Wait()
	close(texts)
	close(errs)
	for txt := range texts {
		if txt != "once" {
			t.Fatalf("unexpected text %q", txt)
		}
	}
	for err := range errs {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("fn executed %d times, want 1", calls.Load())
	}

	if _, err := store.commit("coal-1", "k1", func() (string, error) {
		t.Fatal("done receipt must replay without executing")
		return "", nil
	}); err != nil {
		t.Fatalf("replay: %v", err)
	}
}
