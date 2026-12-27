package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit"
)

var errPropertyDisk = errors.New("seeded persistence failure")

type propertyReceipt struct {
	key    string
	status string
	text   string
}

type propertyStats struct {
	success, replay, mismatch, firstWriteFailure, finalWriteFailure int
	writeError, writePanic, restart, preCancelled                   int
}

func attachPropertyWriter(s *writeStore, writes, failOn *int) {
	s.writeFn = func(path string, data []byte) error {
		(*writes)++
		if *failOn > 0 && *writes == *failOn {
			return errPropertyDisk
		}
		return pluginkit.WriteFileAtomic(path, data, 0o600)
	}
}

func checkPropertyModel(t *testing.T, dir string, s *writeStore, model map[string]propertyReceipt, seed int64, step int) {
	t.Helper()
	if len(s.inflight) != 0 {
		t.Fatalf("seed %d step %d: leaked %d in-flight writes", seed, step, len(s.inflight))
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("seed %d step %d: reopen: %v", seed, step, err)
	}
	if len(s.entries) != len(model) || len(reloaded.entries) != len(model) {
		t.Fatalf("seed %d step %d: memory=%d disk=%d model=%d", seed, step, len(s.entries), len(reloaded.entries), len(model))
	}
	for id, want := range model {
		memory := s.entries[id]
		disk := reloaded.entries[id]
		if memory.Key != want.key || memory.Status != want.status || memory.Text != want.text ||
			disk.Key != want.key || disk.Status != want.status || disk.Text != want.text {
			t.Fatalf("seed %d step %d id %s: memory=%+v disk=%+v want=%+v", seed, step, id, memory, disk, want)
		}
	}
}

// TestWriteStoreSeededStateMachine checks the receipt state machine against a
// small model. Every seed exercises every transition; random IDs, keys and
// operation interleavings vary within fixed bounds. No permissions or sleeps
// are used to induce failures.
func TestWriteStoreSeededStateMachine(t *testing.T) {
	const (
		seeds       = 12
		stepsPerRun = 45
		operations  = 9
	)
	var stats propertyStats
	for seed := int64(0); seed < seeds; seed++ {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed)+1))
			dir := t.TempDir()
			s, err := openWriteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			writes, failOn := 0, 0
			attachPropertyWriter(s, &writes, &failOn)
			model := map[string]propertyReceipt{}
			var ids []string

			for step := 0; step < stepsPerRun; step++ {
				freshID := fmt.Sprintf("fresh-%d-%d-%d", seed, step, rng.Uint64())
				key := fmt.Sprintf("action-%d-%d-%d", seed, step, rng.Uint64())
				text := fmt.Sprintf("result-%d-%d", seed, step)
				op := step % operations
				if step >= operations {
					op = rng.IntN(operations)
				}

				switch op {
				case 0: // successful write
					got, err := s.commitContext(t.Context(), freshID, key, func() (string, error) {
						return text, nil
					})
					if err != nil || got != text {
						t.Fatalf("seed %d step %d: success=(%q, %v)", seed, step, got, err)
					}
					model[freshID] = propertyReceipt{key: key, status: "done", text: text}
					ids = append(ids, freshID)
					stats.success++

				case 1: // replay a done or pending receipt without executing again
					if len(ids) == 0 {
						continue
					}
					id := ids[rng.IntN(len(ids))]
					want := model[id]
					called := false
					got, err := s.commitContext(t.Context(), id, want.key, func() (string, error) {
						called = true
						return "duplicate", nil
					})
					if called {
						t.Fatalf("seed %d step %d: replay executed a duplicate", seed, step)
					}
					if want.status == "done" && (err != nil || got != want.text) {
						t.Fatalf("seed %d step %d: done replay=(%q, %v)", seed, step, got, err)
					}
					if want.status == "pending" && !errors.Is(err, errUnknownOutcome) {
						t.Fatalf("seed %d step %d: pending replay=%v", seed, step, err)
					}
					stats.replay++

				case 2: // an in-store request ID cannot change parameters
					if len(ids) == 0 {
						continue
					}
					id := ids[rng.IntN(len(ids))]
					called := false
					_, err := s.commitContext(t.Context(), id, model[id].key+"-different", func() (string, error) {
						called = true
						return "", nil
					})
					if !errors.Is(err, errReceiptMismatch) || called {
						t.Fatalf("seed %d step %d: mismatch=(%v, called=%v)", seed, step, err, called)
					}
					stats.mismatch++

				case 3: // failure while reserving must leave no receipt and no remote call
					writes, failOn = 0, 1
					called := false
					_, err := s.commitContext(t.Context(), freshID, key, func() (string, error) {
						called = true
						return "", nil
					})
					if !errors.Is(err, errPropertyDisk) || called {
						t.Fatalf("seed %d step %d: reserve failure=(%v, called=%v)", seed, step, err, called)
					}
					failOn = 0
					stats.firstWriteFailure++

				case 4: // failure while finalizing must restore pending everywhere
					writes, failOn = 0, 2
					_, err := s.commitContext(t.Context(), freshID, key, func() (string, error) {
						return text, nil
					})
					if !errors.Is(err, errPropertyDisk) {
						t.Fatalf("seed %d step %d: final failure=%v", seed, step, err)
					}
					model[freshID] = propertyReceipt{key: key, status: "pending"}
					ids = append(ids, freshID)
					failOn = 0
					stats.finalWriteFailure++

				case 5: // an uncertain remote error remains pending
					_, err := s.commitContext(t.Context(), freshID, key, func() (string, error) {
						return "", errUnavailable
					})
					if !errors.Is(err, errUnavailable) {
						t.Fatalf("seed %d step %d: remote error=%v", seed, step, err)
					}
					model[freshID] = propertyReceipt{key: key, status: "pending"}
					ids = append(ids, freshID)
					stats.writeError++

				case 6: // a panic is recovered and remains an unknown outcome
					_, err := s.commitContext(t.Context(), freshID, key, func() (string, error) {
						panic("seeded write panic")
					})
					if !errors.Is(err, errInflightAborted) {
						t.Fatalf("seed %d step %d: panic=%v", seed, step, err)
					}
					model[freshID] = propertyReceipt{key: key, status: "pending"}
					ids = append(ids, freshID)
					stats.writePanic++

				case 7: // restart from the durable bytes
					writes, failOn = 0, 0
					s, err = openWriteStore(filepath.Dir(s.path))
					if err != nil {
						t.Fatalf("seed %d step %d: restart: %v", seed, step, err)
					}
					attachPropertyWriter(s, &writes, &failOn)
					stats.restart++

				case 8: // pre-cancellation cannot reserve a new request
					ctx, cancel := context.WithCancel(t.Context())
					cancel()
					called := false
					_, err := s.commitContext(ctx, freshID, key, func() (string, error) {
						called = true
						return "", nil
					})
					if !errors.Is(err, context.Canceled) || called {
						t.Fatalf("seed %d step %d: pre-cancel=(%v, called=%v)", seed, step, err, called)
					}
					stats.preCancelled++
				}
				checkPropertyModel(t, dir, s, model, seed, step)
			}
		})
	}

	// Anti-vacuity gates: a changed distribution cannot silently skip a transition.
	if stats.success == 0 || stats.replay == 0 || stats.mismatch == 0 || stats.firstWriteFailure == 0 ||
		stats.finalWriteFailure == 0 || stats.writeError == 0 || stats.writePanic == 0 || stats.restart == 0 || stats.preCancelled == 0 {
		t.Fatalf("anti-vacuity failure: %+v", stats)
	}
	t.Logf("seeded transition coverage: %+v", stats)
}
