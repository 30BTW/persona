package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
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
// to a simple oracle after every reload. Every modeled transition is exercised
// and guarded by an explicit anti-vacuity gate.
func TestWriteStoreStateMachineProperty(t *testing.T) {
	const numSeeds = 12

	var (
		succeeded       int
		replayed        int
		mismatched      int
		pendingRetried  int
		fnFailed        int
		persistRolled   int
		panicked        int
		diskReloads     int
		historyRejected int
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
				if gotMem.Key != want.key || gotMem.Status != want.status || gotMem.Text != want.text ||
					gotDisk.Key != want.key || gotDisk.Status != want.status || gotDisk.Text != want.text {
					t.Fatalf("seed %d step %d id %s diverged mem=%+v disk=%+v want=%+v", seed, step, id, gotMem, gotDisk, want)
				}
			}
			store = reloaded
		}

		// failDoneWrite injects a failure on the second write (the done receipt);
		// the first write persists the pending receipt for real.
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

		// 3. Same id, different key rejected.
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
			t.Fatalf("seed %d panic not contained", seed)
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

	for name, count := range map[string]int{
		"succeeded":       succeeded,
		"replayed":        replayed,
		"mismatched":      mismatched,
		"pendingRetried":  pendingRetried,
		"fnFailed":        fnFailed,
		"persistRolled":   persistRolled,
		"panicked":        panicked,
		"diskReloads":     diskReloads,
		"historyRejected": historyRejected,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: transition %q never exercised", name)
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

type commitResult struct {
	text string
	err  error
}

// TestSingleFlightWaitersCancelConflictAndWake synchronizes on channels only:
// unrelated ids run independently, same-id callers merge, a waiting caller can
// abandon its context without stopping the leader, a different key conflicts
// immediately, and a panic wakes every waiter.
func TestSingleFlightWaitersCancelConflictAndWake(t *testing.T) {
	var (
		unrelatedRan     int
		mismatchRejected int
		waiterCanceled   int
		leaderSurvived   int
		waiterShared     int
		panicWoke        int
		lockReleased     int
	)

	store := newWriteStore("")
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	fn := func() (string, error) {
		calls.Add(1)
		close(started)
		<-release
		return "shared", nil
	}
	leader := make(chan commitResult, 1)
	go func() {
		txt, err := store.commitContext(context.Background(), "id1", "k", fn)
		leader <- commitResult{txt, err}
	}()
	<-started

	// An unrelated id is not blocked by the leader's network write.
	if txt, err := store.commitContext(context.Background(), "id2", "k", func() (string, error) { return "other", nil }); err != nil || txt != "other" {
		t.Fatalf("unrelated id blocked: %q %v", txt, err)
	}
	unrelatedRan = 1

	// Same id, different key conflicts immediately without joining the flight.
	if _, err := store.commitContext(context.Background(), "id1", "different", fn); err == nil {
		t.Fatal("in-flight id accepted a different key")
	}
	mismatchRejected = 1

	waiterReady := make(chan struct{}, 1)
	store.onWait = func(string) { waiterReady <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	canceled := make(chan commitResult, 1)
	go func() {
		txt, err := store.commitContext(ctx, "id1", "k", fn)
		canceled <- commitResult{txt, err}
	}()
	<-waiterReady
	cancel()
	if res := <-canceled; !errors.Is(res.err, context.Canceled) {
		t.Fatalf("waiter err=%v, want context.Canceled", res.err)
	}
	waiterCanceled = 1

	select {
	case res := <-leader:
		t.Fatalf("leader returned before release: %+v", res)
	default:
	}
	leaderSurvived = 1

	shared := make(chan commitResult, 1)
	go func() {
		txt, err := store.commitContext(context.Background(), "id1", "k", fn)
		shared <- commitResult{txt, err}
	}()
	<-waiterReady
	close(release)

	if res := <-leader; res.err != nil || res.text != "shared" {
		t.Fatalf("leader result: %+v", res)
	}
	if res := <-shared; res.err != nil || res.text != "shared" {
		t.Fatalf("waiter result: %+v", res)
	}
	waiterShared = 1
	if calls.Load() != 1 {
		t.Fatalf("external write calls=%d, want 1", calls.Load())
	}
	if txt, err := store.commitContext(context.Background(), "id1", "k", fn); err != nil || txt != "shared" {
		t.Fatalf("done replay failed: %q %v", txt, err)
	}

	// A panic wakes a joined waiter and releases the flight.
	pstore := newWriteStore("")
	pstarted := make(chan struct{})
	prelease := make(chan struct{})
	panicFn := func() (string, error) {
		close(pstarted)
		<-prelease
		panic("seeded panic")
	}
	pleader := make(chan commitResult, 1)
	go func() {
		txt, err := pstore.commitContext(context.Background(), "p1", "k", panicFn)
		pleader <- commitResult{txt, err}
	}()
	<-pstarted
	pready := make(chan struct{}, 1)
	pstore.onWait = func(string) { pready <- struct{}{} }
	pwaiter := make(chan commitResult, 1)
	go func() {
		txt, err := pstore.commitContext(context.Background(), "p1", "k", panicFn)
		pwaiter <- commitResult{txt, err}
	}()
	<-pready
	close(prelease)
	for _, ch := range []chan commitResult{pleader, pwaiter} {
		res := <-ch
		if res.err == nil || !strings.Contains(res.err.Error(), "unknown") {
			t.Fatalf("panic waiter result err=%v", res.err)
		}
	}
	panicWoke = 1
	if _, err := pstore.commitContext(context.Background(), "p2", "k", func() (string, error) { return "ok", nil }); err != nil {
		t.Fatalf("flight not released after panic: %v", err)
	}
	lockReleased = 1

	for name, count := range map[string]int{
		"unrelatedRan":     unrelatedRan,
		"mismatchRejected": mismatchRejected,
		"waiterCanceled":   waiterCanceled,
		"leaderSurvived":   leaderSurvived,
		"waiterShared":     waiterShared,
		"panicWoke":        panicWoke,
		"lockReleased":     lockReleased,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: %s was never exercised", name)
		}
	}
}
