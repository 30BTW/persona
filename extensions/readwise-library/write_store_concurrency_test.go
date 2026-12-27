package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// TestWriteStoreStateMachineProperty exercises the two-phase receipt protocol
// with seeded inputs and channel synchronization. Every scenario is counted so
// a future refactor cannot make the property vacuously pass.
func TestWriteStoreStateMachineProperty(t *testing.T) {
	const (
		seeds     = 5
		stepsSeed = 40
	)

	var (
		distinctOverlaps atomic.Int64
		singleflights    atomic.Int64
		waiterReuses     atomic.Int64
		waiterCancels    atomic.Int64
		mismatches       atomic.Int64
		leaderErrors     atomic.Int64
		leaderPanics     atomic.Int64
		doneReplays      atomic.Int64
	)

	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(20261227 + seed*997))
		store, err := openWriteStore(filepath.Join(t.TempDir(), fmt.Sprintf("seed-%d", seed)))
		if err != nil {
			t.Fatalf("seed %d: open store: %v", seed, err)
		}

		for step := 0; step < stepsSeed; step++ {
			id := fmt.Sprintf("r-%d-%d-%d", seed, step, rng.Intn(1_000_000))
			key := "key-" + id
			scenario := step % 5

			switch scenario {
			case 0:
				started := make(chan struct{})
				release := make(chan struct{})
				leaderDone := make(chan error, 1)
				go func() {
					_, _, err := store.commitContext(context.Background(), id, key, func() (string, error) {
						close(started)
						<-release
						return "leader", nil
					})
					leaderDone <- err
				}()
				<-started

				text, executed, err := store.commitContext(context.Background(), id+"-b", key+"-b", func() (string, error) {
					return "follower", nil
				})
				close(release)
				if err != nil || !executed || text != "follower" {
					t.Fatalf("seed %d step %d: distinct write = %q exec=%v err=%v", seed, step, text, executed, err)
				}
				if err := <-leaderDone; err != nil {
					t.Fatalf("seed %d step %d: leader: %v", seed, step, err)
				}
				distinctOverlaps.Add(1)

			case 1:
				started := make(chan struct{})
				release := make(chan struct{})
				joined := make(chan struct{}, 2)
				store.mu.Lock()
				store.onInflightWait = func(waitID string) {
					if waitID == id {
						joined <- struct{}{}
					}
				}
				store.mu.Unlock()

				var calls atomic.Int32
				leaderDone := make(chan error, 1)
				go func() {
					_, _, err := store.commitContext(context.Background(), id, key, func() (string, error) {
						calls.Add(1)
						close(started)
						<-release
						return "result", nil
					})
					leaderDone <- err
				}()
				<-started

				if _, _, err := store.commitContext(context.Background(), id, "other-key", func() (string, error) {
					t.Error("mismatched request_id ran the external write")
					return "", nil
				}); err == nil {
					t.Fatalf("seed %d step %d: mismatched key was accepted", seed, step)
				}
				mismatches.Add(1)

				cancelCtx, cancel := context.WithCancel(context.Background())
				canceledDone := make(chan error, 1)
				go func() {
					_, _, err := store.commitContext(cancelCtx, id, key, func() (string, error) {
						return "", nil
					})
					canceledDone <- err
				}()
				reusedText := make(chan string, 1)
				reusedErr := make(chan error, 1)
				go func() {
					text, _, err := store.commitContext(context.Background(), id, key, func() (string, error) {
						return "", nil
					})
					reusedText <- text
					reusedErr <- err
				}()
				<-joined
				<-joined
				cancel()
				if err := <-canceledDone; !errors.Is(err, context.Canceled) {
					t.Fatalf("seed %d step %d: canceled waiter = %v", seed, step, err)
				}
				waiterCancels.Add(1)

				close(release)
				if err := <-leaderDone; err != nil {
					t.Fatalf("seed %d step %d: leader: %v", seed, step, err)
				}
				if text := <-reusedText; text != "result" {
					t.Fatalf("seed %d step %d: waiter text = %q", seed, step, text)
				}
				if err := <-reusedErr; err != nil {
					t.Fatalf("seed %d step %d: waiter: %v", seed, step, err)
				}
				if calls.Load() != 1 {
					t.Fatalf("seed %d step %d: external calls = %d, want 1", seed, step, calls.Load())
				}
				waiterReuses.Add(1)
				singleflights.Add(1)

				text, _, err := store.commitContext(context.Background(), id, key, func() (string, error) {
					t.Error("done receipt replayed the external write")
					return "", nil
				})
				if err != nil || text != "result" {
					t.Fatalf("seed %d step %d: done replay = %q %v", seed, step, text, err)
				}
				doneReplays.Add(1)

				store.mu.Lock()
				store.onInflightWait = nil
				store.mu.Unlock()

			case 2:
				started := make(chan struct{})
				release := make(chan struct{})
				joined := make(chan struct{}, 1)
				store.mu.Lock()
				store.onInflightWait = func(waitID string) {
					if waitID == id {
						joined <- struct{}{}
					}
				}
				store.mu.Unlock()

				var calls atomic.Int32
				leaderDone := make(chan error, 1)
				go func() {
					_, _, err := store.commitContext(context.Background(), id, key, func() (string, error) {
						calls.Add(1)
						close(started)
						<-release
						return "", errors.New("synthetic upstream failure")
					})
					leaderDone <- err
				}()
				<-started
				waiterErr := make(chan error, 1)
				go func() {
					_, _, err := store.commitContext(context.Background(), id, key, func() (string, error) {
						return "", nil
					})
					waiterErr <- err
				}()
				<-joined
				close(release)
				if err := <-leaderDone; err == nil {
					t.Fatal("leader error was swallowed")
				}
				if err := <-waiterErr; err == nil {
					t.Fatal("waiter did not receive leader error")
				}
				leaderErrors.Add(1)

				_, _, err := store.commitContext(context.Background(), id, key, func() (string, error) {
					calls.Add(1)
					return "must not run", nil
				})
				if err == nil {
					t.Fatal("pending receipt was retried after leader error")
				}
				if calls.Load() != 1 {
					t.Fatalf("external calls after failure = %d, want 1", calls.Load())
				}
				store.mu.Lock()
				store.onInflightWait = nil
				store.mu.Unlock()

			case 3:
				started := make(chan struct{})
				release := make(chan struct{})
				joined := make(chan struct{}, 1)
				store.mu.Lock()
				store.onInflightWait = func(waitID string) {
					if waitID == id {
						joined <- struct{}{}
					}
				}
				store.mu.Unlock()

				leaderDone := make(chan error, 1)
				go func() {
					_, _, err := store.commitContext(context.Background(), id, key, func() (string, error) {
						close(started)
						<-release
						panic("synthetic panic")
					})
					leaderDone <- err
				}()
				<-started
				waiterErr := make(chan error, 1)
				go func() {
					_, _, err := store.commitContext(context.Background(), id, key, func() (string, error) {
						return "", nil
					})
					waiterErr <- err
				}()
				<-joined
				close(release)
				if err := <-leaderDone; err == nil {
					t.Fatal("panic was not returned to leader")
				}
				if err := <-waiterErr; err == nil {
					t.Fatal("panic was not returned to waiter")
				}
				leaderPanics.Add(1)

				_, _, err := store.commitContext(context.Background(), id, key, func() (string, error) {
					t.Error("panic receipt retried the external write")
					return "", nil
				})
				if err == nil {
					t.Fatal("panic left a retryable done receipt")
				}
				store.mu.Lock()
				store.onInflightWait = nil
				store.mu.Unlock()

			case 4:
				text, executed, err := store.commitContext(context.Background(), id, key, func() (string, error) {
					return "seeded", nil
				})
				if err != nil || !executed || text != "seeded" {
					t.Fatalf("seed %d step %d: commit = %q %v %v", seed, step, text, executed, err)
				}
				store.mu.Lock()
				got := store.entries[id]
				store.mu.Unlock()
				if got.Status != "done" || got.Text != "seeded" {
					t.Fatalf("seed %d step %d: receipt = %+v", seed, step, got)
				}
			}
		}

		reloaded, err := openWriteStore(filepath.Dir(store.path))
		if err != nil {
			t.Fatalf("seed %d: reload: %v", seed, err)
		}
		if len(reloaded.entries) != len(store.entries) {
			t.Fatalf("seed %d: persisted receipts %d, want %d", seed, len(reloaded.entries), len(store.entries))
		}
	}

	for _, gate := range []struct {
		name  string
		count *atomic.Int64
	}{
		{"distinct overlaps", &distinctOverlaps},
		{"singleflights", &singleflights},
		{"waiter reuses", &waiterReuses},
		{"waiter cancels", &waiterCancels},
		{"mismatches", &mismatches},
		{"leader errors", &leaderErrors},
		{"leader panics", &leaderPanics},
		{"done replays", &doneReplays},
	} {
		if gate.count.Load() == 0 {
			t.Fatalf("anti-vacuity gate: %s scenario was never exercised", gate.name)
		}
	}
}

func TestRunWriteIsolatesPanicOutsideLock(t *testing.T) {
	res := runWrite(func() (string, error) { panic("synthetic panic") })
	if !res.panicked || res.err == nil {
		t.Fatalf("panic not captured: %+v", res)
	}
	ok := runWrite(func() (string, error) { return "text", nil })
	if ok.panicked || ok.err != nil || ok.text != "text" {
		t.Fatalf("normal write result changed: %+v", ok)
	}
}
