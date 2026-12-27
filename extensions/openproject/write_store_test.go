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
)

func TestCommitDoneWriteFailureRollsBackToPending(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Make the data directory itself a regular file after the pending write,
	// so the atomic done write fails with ENOTDIR. This is deterministic even
	// when tests run as root (unlike a read-only directory chmod).
	fn := func() (string, error) {
		if err := os.Remove(store.path); err != nil {
			return "", err
		}
		if err := os.Remove(dir); err != nil {
			return "", err
		}
		if err := os.WriteFile(dir, []byte("not-a-directory"), 0o600); err != nil {
			return "", err
		}
		return "created", nil
	}
	_, err = store.commit(t.Context(), "rollback-1", "key", fn)
	if err == nil || !strings.Contains(err.Error(), "may have completed") {
		t.Fatalf("expected may-have-completed error, got %v", err)
	}
	store.mu.Lock()
	r, ok := store.entries["rollback-1"]
	store.mu.Unlock()
	if !ok || r.Status != "pending" {
		t.Fatalf("memory did not roll back to pending: %+v ok=%v", r, ok)
	}

	// A retry must not send the external write again; it reports unknown outcome.
	calls := 0
	_, err = store.commit(t.Context(), "rollback-1", "key", func() (string, error) {
		calls++
		return "created", nil
	})
	if err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("retry after failed done write returned %v", err)
	}
	if calls != 0 {
		t.Fatalf("external write ran %d times after rollback", calls)
	}
}

func TestCommitCanceledWhileQueuedLeavesNoReceipt(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock() // emulate a leader holding the write lock
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() {
		_, e := store.commit(ctx, "queued", "key", func() (string, error) {
			t.Error("fn must not run for a canceled queued call")
			return "", nil
		})
		done <- e
	}()
	store.mu.Unlock()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled queued commit returned %v, want context.Canceled", err)
	}
	store.mu.Lock()
	_, present := store.entries["queued"]
	store.mu.Unlock()
	if present {
		t.Fatal("canceled queued commit left a receipt")
	}
}

func TestCommitConcurrentSameIDExecutesOnceAndReplays(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var execs atomic.Int32
	leader := make(chan string, 1)
	go func() {
		text, e := store.commit(t.Context(), "dup", "key", func() (string, error) {
			execs.Add(1)
			close(started)
			<-release
			return "Created #1", nil
		})
		if e != nil {
			leader <- "ERR:" + e.Error()
			return
		}
		leader <- text
	}()
	<-started

	var wg sync.WaitGroup
	results := make(chan string, 4)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text, e := store.commit(t.Context(), "dup", "key", func() (string, error) {
				execs.Add(1)
				return "must not run", nil
			})
			if e != nil {
				results <- "ERR:" + e.Error()
				return
			}
			results <- text
		}()
	}
	close(release)
	wg.Wait()

	if got := <-leader; got != "Created #1" {
		t.Fatalf("leader result = %q", got)
	}
	for range 3 {
		if got := <-results; got != "Created #1" {
			t.Fatalf("waiter result = %q, want cached text", got)
		}
	}
	if execs.Load() != 1 {
		t.Fatalf("external fn executed %d times, want 1", execs.Load())
	}
}

func TestOpenWriteStoreRejectsSymlinkAndNonRegularFile(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "receipts.json")
	if err := os.WriteFile(outside, []byte(`{"x":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("accepted a symlinked receipt file")
	}

	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "write-receipts.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir2); err == nil {
		t.Fatal("accepted a directory in place of the receipt file")
	}
}

func TestValidRequestID(t *testing.T) {
	valid := []string{"req-1", "ui-create:abc123", strings.Repeat("a", maxRequestIDBytes), "id with spaces"}
	for _, id := range valid {
		if err := validRequestID(id); err != nil {
			t.Errorf("valid id %q rejected: %v", id, err)
		}
	}
	invalid := []string{"", "   ", strings.Repeat("a", maxRequestIDBytes+1), "bad\nid", "bad\u202Eid", "bad\x00id"}
	for _, id := range invalid {
		if err := validRequestID(id); err == nil {
			t.Errorf("invalid id %q accepted", id)
		}
	}
}

func TestWriteRejectsOversizedReceiptFile(t *testing.T) {
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.entries["big"] = writeReceipt{Key: strings.Repeat("x", maxReceiptFile+1), Status: "done"}
	if err := store.write(); err == nil {
		t.Fatal("oversized receipt file was written")
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(store.path), ".*.tmp"))
	if len(matches) != 0 {
		t.Fatalf("temp files left behind: %v", matches)
	}
}

type receiptModel struct {
	key    string
	status string
	text   string
}

// TestWriteStoreSeededStateProperty drives the receipt state machine with a
// fixed set of seeds and bounded steps, checking memory and disk against an
// oracle after every step. The category permutation guarantees every
// transition is exercised; the anti-vacuity counters fail the test if a
// transition was never reached.
func TestWriteStoreSeededStateProperty(t *testing.T) {
	const (
		numSeeds     = 12
		stepsPerSeed = 160
	)
	counters := map[string]int{}

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d open: %v", seed, err)
		}
		var failNext bool
		store.writeFn = func(path string, data []byte) error {
			if failNext {
				failNext = false
				return errors.New("injected disk failure")
			}
			return os.WriteFile(path, data, 0o600)
		}

		oracle := map[string]receiptModel{}
		permutation := rng.Perm(8)

		verify := func(step int) {
			t.Helper()
			store.mu.Lock()
			if len(store.entries) > maxReceipts {
				store.mu.Unlock()
				t.Fatalf("seed %d step %d: too many entries", seed, step)
			}
			if len(store.entries) != len(oracle) {
				store.mu.Unlock()
				t.Fatalf("seed %d step %d: mem %d != oracle %d", seed, step, len(store.entries), len(oracle))
			}
			for id, want := range oracle {
				got, ok := store.entries[id]
				if !ok || got.Key != want.key || got.Status != want.status || got.Text != want.text {
					store.mu.Unlock()
					t.Fatalf("seed %d step %d id %q mem=%+v oracle=%+v", seed, step, id, got, want)
				}
			}
			store.mu.Unlock()

			data, rerr := os.ReadFile(store.path)
			if errors.Is(rerr, os.ErrNotExist) {
				if len(oracle) != 0 {
					t.Fatalf("seed %d step %d: disk missing with oracle entries", seed, step)
				}
				return
			}
			if rerr != nil {
				t.Fatalf("seed %d step %d read disk: %v", seed, step, rerr)
			}
			var disk map[string]writeReceipt
			if err := json.Unmarshal(data, &disk); err != nil {
				t.Fatalf("seed %d step %d corrupt disk: %v", seed, step, err)
			}
			if len(disk) != len(oracle) {
				t.Fatalf("seed %d step %d disk %d != oracle %d", seed, step, len(disk), len(oracle))
			}
			for id, want := range oracle {
				got, ok := disk[id]
				if !ok || got.Key != want.key || got.Status != want.status || got.Text != want.text {
					t.Fatalf("seed %d step %d id %q disk=%+v oracle=%+v", seed, step, id, got, want)
				}
			}
		}

		for step := range stepsPerSeed {
			category := permutation[step%8]
			switch category {
			case 0: // success on a stable id; later calls replay done
				id := "stable"
				ran := false
				text, e := store.commit(t.Context(), id, "k", func() (string, error) {
					ran = true
					return "created", nil
				})
				if _, exists := oracle[id]; exists {
					if ran || e != nil || text != oracle[id].text {
						t.Fatalf("seed %d step %d replay: ran=%v err=%v text=%q", seed, step, ran, e, text)
					}
					counters["done_replay"]++
				} else {
					if !ran || e != nil || text != "created" {
						t.Fatalf("seed %d step %d fresh success: ran=%v err=%v text=%q", seed, step, ran, e, text)
					}
					oracle[id] = receiptModel{key: "k", status: "done", text: "created"}
					counters["success"]++
				}
			case 1: // remote error leaves pending (unknown outcome)
				id := "unknown"
				ran := false
				_, e := store.commit(t.Context(), id, "k", func() (string, error) {
					ran = true
					return "", errUnavailable
				})
				if _, exists := oracle[id]; exists {
					if ran || e == nil || !strings.Contains(e.Error(), "inspect") {
						t.Fatalf("seed %d step %d pending retry: ran=%v err=%v", seed, step, ran, e)
					}
					counters["unknown_retry"]++
				} else {
					if !ran || e == nil || !strings.Contains(e.Error(), "unknown") {
						t.Fatalf("seed %d step %d fresh unknown err: ran=%v err=%v", seed, step, ran, e)
					}
					oracle[id] = receiptModel{key: "k", status: "pending"}
					counters["unknown_outcome"]++
				}
			case 2: // pending write failure: no receipt, fn never runs
				id := fmt.Sprintf("pend-fail-%d-%d", seed, step)
				failNext = true
				ran := false
				_, e := store.commit(t.Context(), id, "k", func() (string, error) {
					ran = true
					return "x", nil
				})
				if e == nil || ran {
					t.Fatalf("seed %d step %d pending disk fail: err=%v ran=%v", seed, step, e, ran)
				}
				counters["pending_disk_fail"]++
			case 3: // done write failure: roll back to pending
				id := fmt.Sprintf("done-fail-%d-%d", seed, step)
				_, e := store.commit(t.Context(), id, "k", func() (string, error) {
					failNext = true
					return "created", nil
				})
				if e == nil || !strings.Contains(e.Error(), "may have completed") {
					t.Fatalf("seed %d step %d done disk fail err=%v", seed, step, e)
				}
				oracle[id] = receiptModel{key: "k", status: "pending"}
				counters["done_disk_fail"]++
			case 4: // pre-canceled context: no receipt
				id := fmt.Sprintf("cancel-%d-%d", seed, step)
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				ran := false
				_, e := store.commit(ctx, id, "k", func() (string, error) {
					ran = true
					return "x", nil
				})
				if !errors.Is(e, context.Canceled) || ran {
					t.Fatalf("seed %d step %d pre-cancel: err=%v ran=%v", seed, step, e, ran)
				}
				counters["pre_canceled"]++
			case 5: // invalid request id
				bad := []string{"", " ", "bad\nid", "bad\u202E", strings.Repeat("x", 129)}[rng.IntN(5)]
				ran := false
				_, e := store.commit(t.Context(), bad, "k", func() (string, error) {
					ran = true
					return "x", nil
				})
				if e == nil || ran {
					t.Fatalf("seed %d step %d invalid id %q accepted", seed, step, bad)
				}
				counters["invalid_id"]++
			case 6: // key mismatch on the stable id
				if _, ok := oracle["stable"]; !ok {
					if _, e := store.commit(t.Context(), "stable", "k", func() (string, error) {
						return "created", nil
					}); e != nil {
						t.Fatalf("seed %d step %d create anchor: %v", seed, step, e)
					}
					oracle["stable"] = receiptModel{key: "k", status: "done", text: "created"}
				}
				ran := false
				_, e := store.commit(t.Context(), "stable", "different", func() (string, error) {
					ran = true
					return "x", nil
				})
				if e == nil || !strings.Contains(e.Error(), "different") || ran {
					t.Fatalf("seed %d step %d mismatch: err=%v ran=%v", seed, step, e, ran)
				}
				counters["key_mismatch"]++
			case 7: // restart reloads exactly the persisted state
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d reload: %v", seed, step, err)
				}
				reloaded.writeFn = store.writeFn
				store = reloaded
				counters["restart"]++
			}
			verify(step)
		}
	}

	for _, name := range []string{
		"success", "done_replay", "unknown_outcome", "unknown_retry",
		"pending_disk_fail", "done_disk_fail", "pre_canceled",
		"invalid_id", "key_mismatch", "restart",
	} {
		if counters[name] == 0 {
			t.Fatalf("anti-vacuity failure: transition %q was never exercised", name)
		}
	}
}

func TestWriteStoreCapacityRejectsOverflow(t *testing.T) {
	for seed := uint64(1); seed <= 2; seed++ {
		store, err := openWriteStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for i := range maxReceipts {
			id := fmt.Sprintf("cap-%d-%03d", seed, i)
			if _, err := store.commit(t.Context(), id, "k", func() (string, error) { return "ok", nil }); err != nil {
				t.Fatalf("fill %d: %v", i, err)
			}
		}
		ran := false
		if _, err := store.commit(t.Context(), "overflow", "k", func() (string, error) {
			ran = true
			return "ok", nil
		}); err == nil || !strings.Contains(err.Error(), "full") {
			t.Fatalf("seed %d overflow err=%v", seed, err)
		}
		if ran {
			t.Fatal("overflow executed fn")
		}
	}
}
