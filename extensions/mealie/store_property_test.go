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
	"testing"
)

type modelReceipt struct {
	key    string
	status string
	text   string
}

type writeOutcome struct {
	text     string
	replayed bool
	err      error
}

// TestWriteStoreBoundedStateProperty drives the receipt state machine with a
// fixed set of seeds. Every transition class must be exercised at least once;
// the anti-vacuity gate fails the run otherwise.
func TestWriteStoreBoundedStateProperty(t *testing.T) {
	const (
		seeds        = 24
		stepsPerSeed = 120
		idPool       = 24
		keyPool      = 3
	)

	var (
		successes        int
		doneReplays      int
		keyMismatches    int
		unknownOutcomes  int
		pendingDiskFails int
		doneDiskFails    int
		panics           int
		restarts         int
		invalidIDs       int
	)

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: open: %v", seed, err)
		}

		failNextWrite := false
		store.writeFn = func(path string, data []byte) error {
			if failNextWrite {
				failNextWrite = false
				return errors.New("injected disk failure")
			}
			return os.WriteFile(path, data, 0o600)
		}

		oracle := map[string]modelReceipt{}
		verify := func(step int) {
			t.Helper()
			store.mu.Lock()
			if len(store.inflight) != 0 {
				store.mu.Unlock()
				t.Fatalf("seed %d step %d: leaked inflight writes", seed, step)
			}
			if len(store.entries) != len(oracle) {
				store.mu.Unlock()
				t.Fatalf("seed %d step %d: memory entries=%d oracle=%d", seed, step, len(store.entries), len(oracle))
			}
			for id, want := range oracle {
				got, ok := store.entries[id]
				if !ok || got.Key != want.key || got.Status != want.status || got.Text != want.text {
					store.mu.Unlock()
					t.Fatalf("seed %d step %d id %q: got=%+v want=%+v", seed, step, id, got, want)
				}
			}
			store.mu.Unlock()

			data, err := os.ReadFile(filepath.Join(dir, "write-receipts.json"))
			if errors.Is(err, os.ErrNotExist) {
				if len(oracle) != 0 {
					t.Fatalf("seed %d step %d: receipt file missing", seed, step)
				}
				return
			}
			if err != nil {
				t.Fatalf("seed %d step %d: read disk: %v", seed, step, err)
			}
			var disk map[string]writeReceipt
			if err := json.Unmarshal(data, &disk); err != nil {
				t.Fatalf("seed %d step %d: invalid disk JSON: %v", seed, step, err)
			}
			if len(disk) != len(oracle) {
				t.Fatalf("seed %d step %d: disk entries=%d oracle=%d", seed, step, len(disk), len(oracle))
			}
			for id, want := range oracle {
				got, ok := disk[id]
				if !ok || got.Key != want.key || got.Status != want.status || got.Text != want.text {
					t.Fatalf("seed %d step %d disk id %q: got=%+v want=%+v", seed, step, id, got, want)
				}
			}
		}

		for step := range stepsPerSeed {
			op := rng.IntN(100)
			if op < 5 {
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d: restart: %v", seed, step, err)
				}
				reloaded.writeFn = store.writeFn
				store = reloaded
				restarts++
				verify(step)
				continue
			}
			if op < 10 {
				badID := []string{"", "   ", "bad\nid", "bad‮id", strings.Repeat("x", 129)}[rng.IntN(5)]
				if _, _, err := store.commitCtx(context.Background(), badID, "k", func() (string, error) {
					t.Fatal("invalid request id executed write")
					return "", nil
				}); err == nil {
					t.Fatalf("seed %d step %d: invalid id accepted", seed, step)
				}
				invalidIDs++
				verify(step)
				continue
			}

			id := fmt.Sprintf("req-%02d", rng.IntN(idPool))
			key := fmt.Sprintf("key-%d", rng.IntN(keyPool))
			digest := receiptKeyDigest(key)
			existing, exists := oracle[id]

			if exists {
				text, replayed, err := store.commitCtx(context.Background(), id, key, func() (string, error) {
					t.Fatalf("existing id %q executed write again", id)
					return "", nil
				})
				if existing.key != digest {
					if err == nil {
						t.Fatalf("seed %d step %d: mismatch accepted", seed, step)
					}
					keyMismatches++
				} else if existing.status == "done" {
					if err != nil || !replayed || text != existing.text {
						t.Fatalf("seed %d step %d: replay got (%q,%v,%v), want %q", seed, step, text, replayed, err, existing.text)
					}
					doneReplays++
				} else if err == nil || !strings.Contains(err.Error(), "inspect") {
					t.Fatalf("seed %d step %d: pending retry got %v", seed, step, err)
				}
				verify(step)
				continue
			}

			mode := rng.IntN(7)
			if mode == 3 {
				failNextWrite = true
			}
			var fnRan bool
			text, replayed, err := store.commitCtx(context.Background(), id, key, func() (string, error) {
				fnRan = true
				switch mode {
				case 2:
					failNextWrite = true
					return fmt.Sprintf("ok-%s-%s", id, key), nil
				case 4:
					return "", errToken
				case 5:
					return "", errUnavailable
				case 6:
					panic("injected panic")
				default:
					return fmt.Sprintf("ok-%s-%s", id, key), nil
				}
			})

			if mode == 3 {
				if fnRan || err == nil {
					t.Fatalf("seed %d step %d: pending write failure ran=%v err=%v", seed, step, fnRan, err)
				}
				pendingDiskFails++
				verify(step)
				continue
			}
			if !fnRan {
				t.Fatalf("seed %d step %d: fresh write did not run: %v", seed, step, err)
			}
			switch mode {
			case 0, 1:
				want := fmt.Sprintf("ok-%s-%s", id, key)
				if err != nil || replayed || text != want {
					t.Fatalf("seed %d step %d: success=(%q,%v,%v)", seed, step, text, replayed, err)
				}
				oracle[id] = modelReceipt{key: digest, status: "done", text: want}
				successes++
			case 2:
				if err == nil || !strings.Contains(err.Error(), "inspect") {
					t.Fatalf("seed %d step %d: final write failure=%v", seed, step, err)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				doneDiskFails++
			case 4, 5:
				if err == nil || !strings.Contains(err.Error(), "inspect") {
					t.Fatalf("seed %d step %d: unknown outcome=%v", seed, step, err)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				unknownOutcomes++
			case 6:
				if err == nil || !strings.Contains(err.Error(), "inspect") {
					t.Fatalf("seed %d step %d: panic=%v", seed, step, err)
				}
				oracle[id] = modelReceipt{key: digest, status: "pending"}
				panics++
			}
			verify(step)
		}
	}

	for name, count := range map[string]int{
		"successes":          successes,
		"done_replays":       doneReplays,
		"key_mismatches":     keyMismatches,
		"unknown_outcomes":   unknownOutcomes,
		"pending_disk_fails": pendingDiskFails,
		"done_disk_fails":    doneDiskFails,
		"panics":             panics,
		"restarts":           restarts,
		"invalid_ids":        invalidIDs,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: transition %s was never exercised", name)
		}
	}
}
