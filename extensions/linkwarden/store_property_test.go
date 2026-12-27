package main

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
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
// bounded seeded sequences of success, failure, panic, replay and mismatch. After
// every step the in-memory map must equal a fresh reload from disk. Transition
// counters are an anti-vacuity gate: a run that never exercises a branch fails.
func TestWriteStoreStateMachineProperty(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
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
				wantKey := receiptKeyDigest(want.key)
				if disk.Status != want.status || disk.Key != wantKey || disk.Text != want.text {
					t.Fatalf("seed %d step %d: disk %+v want status=%s key=%s text=%s", seed, step, disk, want.status, wantKey, want.text)
				}
				got := mem[id]
				if got.Status != want.status || got.Key != wantKey || got.Text != want.text {
					t.Fatalf("seed %d step %d: mem %+v want status=%s key=%s text=%s", seed, step, got, want.status, wantKey, want.text)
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
				_, err := store.commitCtx(ctx, id, key, func(context.Context) (string, error) {
					t.Fatalf("seed %d step %d: mismatched key executed a write", seed, step)
					return "", nil
				})
				if err == nil {
					t.Fatalf("seed %d step %d: mismatch accepted", seed, step)
				}
				note("mismatch")

			case exists && oracle[id].status == receiptStatusDone:
				text, err := store.commitCtx(ctx, id, key, func(context.Context) (string, error) {
					t.Fatalf("seed %d step %d: done replay executed a write", seed, step)
					return "", nil
				})
				if err != nil || text != oracle[id].text {
					t.Fatalf("seed %d step %d: replay text=%q err=%v want %q", seed, step, text, err, oracle[id].text)
				}
				if callCount.Load() != 1 {
					t.Fatalf("seed %d step %d: done replay ran fn %d times", seed, step, callCount.Load())
				}
				note("replay_done")

			case exists && oracle[id].status == receiptStatusPending:
				_, err := store.commitCtx(ctx, id, key, func(context.Context) (string, error) {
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
						return fmt.Sprintf("saved-%d", step), nil
					case 1:
						return "", fmt.Errorf("synthetic network failure")
					default:
						panic("synthetic panic")
					}
				}
				text, err := store.commitCtx(ctx, id, key, fn)
				switch outcome {
				case 0:
					if err != nil {
						t.Fatalf("seed %d step %d success: %v", seed, step, err)
					}
					oracle[id] = receiptOracle{status: receiptStatusDone, key: key, text: text}
					note("new_success")
				case 1:
					if err == nil {
						t.Fatalf("seed %d step %d failure accepted", seed, step)
					}
					oracle[id] = receiptOracle{status: receiptStatusPending, key: key}
					note("new_error")
				default:
					if err == nil {
						t.Fatalf("seed %d step %d panic not contained", seed, step)
					}
					oracle[id] = receiptOracle{status: receiptStatusPending, key: key}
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
				_, err := store.commitCtx(ctx, concID, "k-conc", func(c context.Context) (string, error) {
					concCalls.Add(1)
					select {
					case entered <- struct{}{}:
					default:
					}
					select {
					case <-release:
						return "conc-done", nil
					case <-c.Done():
						return "", c.Err()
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
		oracle[concID] = receiptOracle{status: receiptStatusDone, key: "k-conc", text: "conc-done"}
		verify(propertySteps)
		note("concurrent_singleflight")
	}

	required := []string{"new_success", "new_error", "new_panic", "replay_done", "replay_pending", "mismatch", "concurrent_singleflight"}
	for _, name := range required {
		if seen[name] == 0 {
			t.Fatalf("anti-vacuity failure: transition %q was never exercised", name)
		}
	}
	if propertySeeds*propertySteps < 300 {
		t.Fatal("anti-vacuity failure: property produced too few steps")
	}
}

// TestCommitCtxWaiterCancelDoesNotStopLeader proves cancelling a coalescing
// waiter returns its own error while the detached leader completes and durably
// records the result.
func TestCommitCtxWaiterCancelDoesNotStopLeader(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	leaderDone := make(chan string, 1)
	go func() {
		text, err := store.commitCtx(context.Background(), "cancel-id", "k", func(context.Context) (string, error) {
			entered <- struct{}{}
			<-release
			return "leader-result", nil
		})
		if err != nil {
			leaderDone <- "ERR:" + err.Error()
			return
		}
		leaderDone <- text
	}()
	<-entered

	waiterCtx, cancel := context.WithCancel(context.Background())
	waiterErr := make(chan error, 1)
	go func() {
		_, err := store.commitCtx(waiterCtx, "cancel-id", "k", func(context.Context) (string, error) {
			t.Error("waiter ran the write")
			return "", nil
		})
		waiterErr <- err
	}()
	// Give the waiter a moment to park; cancellation must then release it.
	cancel()
	select {
	case err := <-waiterErr:
		if err != context.Canceled {
			t.Fatalf("waiter error=%v want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled waiter did not return")
	}

	close(release)
	select {
	case text := <-leaderDone:
		if text != "leader-result" {
			t.Fatalf("leader result=%q", text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not finish after release")
	}

	// The leader's result is persisted and a later caller replays it without a write.
	replayed, err := store.commitCtx(context.Background(), "cancel-id", "k", func(context.Context) (string, error) {
		t.Fatal("replay executed the write")
		return "", nil
	})
	if err != nil || replayed != "leader-result" {
		t.Fatalf("replay=%q err=%v", replayed, err)
	}
	reloaded, err := openWriteStore(filepath.Dir(store.path))
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.entries["cancel-id"]; got.Status != receiptStatusDone || got.Text != "leader-result" {
		t.Fatalf("reloaded receipt=%+v", got)
	}
}

// TestCommitCtxDifferentIDsRunConcurrently proves the global lock is not held
// across the external write.
func TestCommitCtxDifferentIDsRunConcurrently(t *testing.T) {
	store := newWriteStore("")
	enteredA := make(chan struct{}, 1)
	releaseA := make(chan struct{})
	go func() {
		_, _ = store.commitCtx(context.Background(), "a", "k", func(context.Context) (string, error) {
			enteredA <- struct{}{}
			<-releaseA
			return "a", nil
		})
	}()
	<-enteredA

	bEntered := make(chan struct{}, 1)
	bDone := make(chan struct{}, 1)
	go func() {
		_, _ = store.commitCtx(context.Background(), "b", "k", func(context.Context) (string, error) {
			bEntered <- struct{}{}
			return "b", nil
		})
		close(bDone)
	}()
	select {
	case <-bEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("different request id blocked behind the in-flight write")
	}
	close(releaseA)
	<-bDone
}

// TestCommitCtxSameIDDifferentKeyConflictsImmediately verifies a concurrent
// caller with another key is rejected without waiting on the leader.
func TestCommitCtxSameIDDifferentKeyConflictsImmediately(t *testing.T) {
	store := newWriteStore("")
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	go func() {
		_, _ = store.commitCtx(context.Background(), "c", "k-a", func(context.Context) (string, error) {
			entered <- struct{}{}
			<-release
			return "a", nil
		})
	}()
	<-entered

	errCh := make(chan error, 1)
	go func() {
		_, err := store.commitCtx(context.Background(), "c", "k-b", func(context.Context) (string, error) {
			t.Error("conflicting key executed a write")
			return "", nil
		})
		errCh <- err
	}()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("different key accepted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("different-key caller blocked instead of conflicting")
	}
	close(release)
}

// TestCommitCtxPanicContainedAndPendingRemains reloads the store after a panic.
func TestCommitCtxPanicContainedAndPendingRemains(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.commitCtx(context.Background(), "panic-id", "k", func(context.Context) (string, error) {
		panic("boom")
	})
	if err == nil {
		t.Fatal("panic not converted to an error")
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := reloaded.entries["panic-id"]
	if got.Status != receiptStatusPending {
		t.Fatalf("status=%q want pending", got.Status)
	}
}

// TestCommitCtxDoneWriteFailureRollsBackPending injects a failure on the durable
// done write and proves memory and disk both remain pending.
func TestCommitCtxDoneWriteFailureRollsBackPending(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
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
	_, err = store.commitCtx(context.Background(), "rb", "k", func(context.Context) (string, error) {
		return "done-text", nil
	})
	if err == nil {
		t.Fatal("expected done-write failure")
	}
	store.mu.Lock()
	mem := store.entries["rb"]
	store.mu.Unlock()
	if mem.Status != receiptStatusPending {
		t.Fatalf("memory status=%q want pending", mem.Status)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if disk := reloaded.entries["rb"]; disk.Status != receiptStatusPending || disk.Text != "" {
		t.Fatalf("disk receipt=%+v want pending without text", disk)
	}
}

// TestCommitCtxPendingWriteFailureLeavesNoEntry proves a failure persisting the
// pending receipt removes the in-memory entry.
func TestCommitCtxPendingWriteFailureLeavesNoEntry(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.writeFn = func(string, []byte) error { return fmt.Errorf("no disk") }
	_, err = store.commitCtx(context.Background(), "p", "k", func(context.Context) (string, error) {
		return "x", nil
	})
	if err == nil {
		t.Fatal("expected persist failure")
	}
	store.mu.Lock()
	n := len(store.entries)
	store.mu.Unlock()
	if n != 0 {
		t.Fatalf("entries=%d want 0 after failed pending write", n)
	}
}

func TestWriteStorePathSafety(t *testing.T) {
	root := t.TempDir()

	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(root, "linkdir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(linkDir); err == nil {
		t.Fatal("accepted symlinked data directory")
	}

	dir := t.TempDir()
	target := filepath.Join(root, "receipts.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(dir, "write-receipts.json")
	if err := os.Symlink(target, linkFile); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("accepted symlinked receipt file")
	}

	// A directory at the receipt path is not a regular file.
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "write-receipts.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir2); err == nil {
		t.Fatal("accepted directory as receipt file")
	}

	// Oversized receipt file is rejected with a bounded read.
	dir3 := t.TempDir()
	big := make([]byte, maxReceiptBytes+1)
	for i := range big {
		big[i] = ' '
	}
	if err := os.WriteFile(filepath.Join(dir3, "write-receipts.json"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir3); err == nil {
		t.Fatal("accepted oversized receipt file")
	}
}

func TestDraftIDBoundLeavesPrefixRoom(t *testing.T) {
	if !validDraftID(stringsRepeat('a', maxDraftIDBytes)) {
		t.Fatal("maximum draft id rejected")
	}
	if validDraftID(stringsRepeat('a', maxDraftIDBytes+1)) {
		t.Fatal("draft id beyond ui-archive prefix room accepted")
	}
	composed := "ui-archive:" + stringsRepeat('a', maxDraftIDBytes)
	if !validRequestID(composed) {
		t.Fatalf("longest composed request id %d bytes rejected", len(composed))
	}
}

func stringsRepeat(b byte, n int) string {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return string(out)
}
