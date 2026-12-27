package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

type receiptModel struct {
	key    string
	status string
	text   string
}

type storeResult struct {
	text   string
	reused bool
	err    error
}

// TestWriteStoreStateMachineSeededProperty exercises the two-phase receipt
// state machine over bounded seeded schedules. Every modeled transition has
// an explicit anti-vacuity counter so a refactor cannot silently stop covering
// a branch.
func TestWriteStoreStateMachineSeededProperty(t *testing.T) {
	const seeds = 5
	const sequentialOps = 60

	var coverage struct {
		successReplay        int
		pendingBlocked       int
		mismatchRejected     int
		distinctWrites       int
		singleflight         int
		waiterCanceled       int
		mismatchInFlight     int
		panicAborted         int
		doneWriteRollback    int
		pendingWriteRollback int
		reloadDone           int
		reloadPending        int
		capacityRejected     int
	}

	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(20261227 + seed*997))
		dir := t.TempDir()
		s, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: open store: %v", seed, err)
		}
		model := map[string]receiptModel{}
		calls := map[string]int{}

		for step := 0; step < sequentialOps; step++ {
			id := fmt.Sprintf("seq-%d-%d", seed, step)
			key := fmt.Sprintf("key-%d-%d", step, rng.Intn(1000))
			text := fmt.Sprintf("result-%d-%s", step, "任务")
			switch rng.Intn(5) {
			case 0, 1:
				calls[id] = 0
				got, reused, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					calls[id]++
					return text, nil
				})
				if err != nil || reused || got != text {
					t.Fatalf("seed %d step %d: first write = %q reused=%v err=%v", seed, step, got, reused, err)
				}
				got, reused, err = s.commitContext(context.Background(), id, key, func() (string, error) {
					calls[id]++
					return "must-not-run", nil
				})
				if err != nil || !reused || got != text || calls[id] != 1 {
					t.Fatalf("seed %d step %d: replay = %q reused=%v calls=%d err=%v", seed, step, got, reused, calls[id], err)
				}
				model[id] = receiptModel{key: key, status: "done", text: text}
				coverage.successReplay++
			case 2:
				calls[id] = 0
				_, _, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					calls[id]++
					return "", errors.New("seeded upstream failure")
				})
				if err == nil {
					t.Fatalf("seed %d step %d: expected unknown-outcome error", seed, step)
				}
				_, reused, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					calls[id]++
					return "must-not-run", nil
				})
				if err == nil || !reused || calls[id] != 1 {
					t.Fatalf("seed %d step %d: pending replay reused=%v calls=%d err=%v", seed, step, reused, calls[id], err)
				}
				model[id] = receiptModel{key: key, status: "pending"}
				coverage.pendingBlocked++
			case 3:
				calls[id] = 0
				_, _, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					calls[id]++
					return text, nil
				})
				if err != nil {
					t.Fatalf("seed %d step %d: write failed: %v", seed, step, err)
				}
				_, _, err = s.commitContext(context.Background(), id, key+"-different", func() (string, error) {
					calls[id]++
					return "must-not-run", nil
				})
				if err == nil || calls[id] != 1 {
					t.Fatalf("seed %d step %d: mismatch err=%v calls=%d", seed, step, err, calls[id])
				}
				model[id] = receiptModel{key: key, status: "done", text: text}
				coverage.mismatchRejected++
			default:
				calls[id] = 0
				got, reused, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					calls[id]++
					return text, nil
				})
				if err != nil || reused || got != text || calls[id] != 1 {
					t.Fatalf("seed %d step %d: distinct write = %q reused=%v calls=%d err=%v", seed, step, got, reused, calls[id], err)
				}
				model[id] = receiptModel{key: key, status: "done", text: text}
				coverage.distinctWrites++
			}
		}

		// Concurrent matching duplicates share one leader execution.
		{
			id := fmt.Sprintf("singleflight-%d", seed)
			key := "same-key"
			wantErr := rng.Intn(2) == 0
			started := make(chan struct{})
			release := make(chan struct{})
			joined := make(chan struct{}, 2)
			executions := 0
			leader := make(chan storeResult, 1)
			matcher := make(chan storeResult, 1)
			canceler := make(chan storeResult, 1)

			s.mu.Lock()
			s.onInflightWait = func(waitID string) {
				if waitID == id {
					joined <- struct{}{}
				}
			}
			s.mu.Unlock()

			go func() {
				txt, reused, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					executions++
					close(started)
					<-release
					if wantErr {
						return "", errors.New("seeded leader failure")
					}
					return "leader-result", nil
				})
				leader <- storeResult{txt, reused, err}
			}()
			<-started

			_, _, mismatchErr := s.commitContext(context.Background(), id, "different-key", func() (string, error) {
				executions++
				return "must-not-run", nil
			})
			if mismatchErr == nil {
				t.Fatalf("seed %d: in-flight mismatch was accepted", seed)
			}
			coverage.mismatchInFlight++

			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				txt, reused, err := s.commitContext(ctx, id, key, func() (string, error) {
					executions++
					return "must-not-run", nil
				})
				canceler <- storeResult{txt, reused, err}
			}()
			go func() {
				txt, reused, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					executions++
					return "must-not-run", nil
				})
				matcher <- storeResult{txt, reused, err}
			}()
			<-joined
			<-joined
			cancel()
			canceled := <-canceler
			if !errors.Is(canceled.err, context.Canceled) {
				t.Fatalf("seed %d: canceled waiter error = %v", seed, canceled.err)
			}
			coverage.waiterCanceled++

			close(release)
			leaderResult := <-leader
			matchResult := <-matcher
			if executions != 1 {
				t.Fatalf("seed %d: external writes = %d, want 1", seed, executions)
			}
			if leaderResult.reused || !matchResult.reused {
				t.Fatalf("seed %d: reused flags leader=%v waiter=%v", seed, leaderResult.reused, matchResult.reused)
			}
			if (leaderResult.err == nil) != (matchResult.err == nil) || leaderResult.text != matchResult.text {
				t.Fatalf("seed %d: waiter diverged leader=(%q,%v) waiter=(%q,%v)", seed, leaderResult.text, leaderResult.err, matchResult.text, matchResult.err)
			}
			s.mu.Lock()
			s.onInflightWait = nil
			_, inflight := s.inflight[id]
			record := s.entries[id]
			s.mu.Unlock()
			if inflight {
				t.Fatalf("seed %d: inflight record remained after completion", seed)
			}
			if wantErr {
				if record.Status != "pending" {
					t.Fatalf("seed %d: failed leader status = %q", seed, record.Status)
				}
			} else if record.Status != "done" || record.Text != "leader-result" {
				t.Fatalf("seed %d: success record = %+v", seed, record)
			}
			coverage.singleflight++
		}

		// Leader panic releases waiters and leaves a conservative pending receipt.
		{
			id := fmt.Sprintf("panic-%d", seed)
			key := "panic-key"
			started := make(chan struct{})
			release := make(chan struct{})
			joined := make(chan struct{}, 1)
			executions := 0
			leader := make(chan storeResult, 1)
			waiter := make(chan storeResult, 1)

			s.mu.Lock()
			s.onInflightWait = func(waitID string) {
				if waitID == id {
					joined <- struct{}{}
				}
			}
			s.mu.Unlock()
			go func() {
				txt, reused, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					executions++
					close(started)
					<-release
					panic("seeded panic")
				})
				leader <- storeResult{txt, reused, err}
			}()
			<-started
			go func() {
				txt, reused, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					executions++
					return "must-not-run", nil
				})
				waiter <- storeResult{txt, reused, err}
			}()
			<-joined
			close(release)
			leaderResult := <-leader
			waiterResult := <-waiter
			if leaderResult.err == nil || waiterResult.err == nil || executions != 1 {
				t.Fatalf("seed %d: panic results leader=%v waiter=%v calls=%d", seed, leaderResult.err, waiterResult.err, executions)
			}
			_, _, err := s.commitContext(context.Background(), id, key, func() (string, error) {
				executions++
				return "must-not-run", nil
			})
			if err == nil || executions != 1 {
				t.Fatalf("seed %d: panic receipt retried: err=%v calls=%d", seed, err, executions)
			}
			coverage.panicAborted++
		}

		// Reload durable receipts and replay done while blocking pending.
		doneID := fmt.Sprintf("reload-done-%d", seed)
		pendingID := fmt.Sprintf("reload-pending-%d", seed)
		if _, _, err := s.commitContext(context.Background(), doneID, "done-key", func() (string, error) {
			return "durable-text", nil
		}); err != nil {
			t.Fatalf("seed %d: done receipt: %v", seed, err)
		}
		if _, _, err := s.commitContext(context.Background(), pendingID, "pending-key", func() (string, error) {
			return "", errors.New("durable failure")
		}); err == nil {
			t.Fatalf("seed %d: pending receipt accepted", seed)
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: reload: %v", seed, err)
		}
		reloadedCalls := 0
		text, reused, err := reloaded.commitContext(context.Background(), doneID, "done-key", func() (string, error) {
			reloadedCalls++
			return "must-not-run", nil
		})
		if err != nil || !reused || text != "durable-text" || reloadedCalls != 0 {
			t.Fatalf("seed %d: reloaded done = %q reused=%v calls=%d err=%v", seed, text, reused, reloadedCalls, err)
		}
		coverage.reloadDone++
		_, reused, err = reloaded.commitContext(context.Background(), pendingID, "pending-key", func() (string, error) {
			reloadedCalls++
			return "must-not-run", nil
		})
		if err == nil || !reused || reloadedCalls != 0 {
			t.Fatalf("seed %d: reloaded pending reused=%v calls=%d err=%v", seed, reused, reloadedCalls, err)
		}
		coverage.reloadPending++
	}

	// Persistence failure rollback uses a regular file as the parent path.
	{
		dir := t.TempDir()
		s, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		blocker := filepath.Join(dir, "parent-is-file")
		if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		calls := 0
		_, _, err = s.commitContext(context.Background(), "done-write-fail", "key", func() (string, error) {
			calls++
			s.path = filepath.Join(blocker, "receipts.json")
			return "created", nil
		})
		if err == nil {
			t.Fatal("done write failure was not reported")
		}
		s.mu.Lock()
		status := s.entries["done-write-fail"].Status
		s.mu.Unlock()
		if status != "pending" {
			t.Fatalf("status after rollback = %q", status)
		}
		_, _, err = s.commitContext(context.Background(), "done-write-fail", "key", func() (string, error) {
			calls++
			return "retry", nil
		})
		if err == nil || calls != 1 {
			t.Fatalf("rollback retry err=%v calls=%d", err, calls)
		}
		data, err := os.ReadFile(filepath.Join(dir, "write-receipts.json"))
		if err != nil {
			t.Fatal(err)
		}
		var persisted map[string]writeReceipt
		if err := json.Unmarshal(data, &persisted); err != nil || persisted["done-write-fail"].Status != "pending" {
			t.Fatalf("disk receipt was not pending: %s err=%v", data, err)
		}
		coverage.doneWriteRollback++
	}
	{
		dir := t.TempDir()
		blocker := filepath.Join(dir, "blocker")
		if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		s := newWriteStore(filepath.Join(blocker, "receipts.json"))
		calls := 0
		_, _, err := s.commitContext(context.Background(), "pending-write-fail", "key", func() (string, error) {
			calls++
			return "ok", nil
		})
		if err == nil || calls != 0 {
			t.Fatalf("pending write failure err=%v calls=%d", err, calls)
		}
		s.mu.Lock()
		_, exists := s.entries["pending-write-fail"]
		s.mu.Unlock()
		if exists {
			t.Fatal("pending write failure left an in-memory receipt")
		}
		coverage.pendingWriteRollback++
	}
	{
		s := newWriteStore("")
		for i := range 256 {
			_, _, err := s.commitContext(context.Background(), fmt.Sprintf("full-%d", i), "key", func() (string, error) {
				return "ok", nil
			})
			if err != nil {
				t.Fatalf("capacity fill %d: %v", i, err)
			}
		}
		_, _, err := s.commitContext(context.Background(), "one-too-many", "key", func() (string, error) {
			return "ok", nil
		})
		if err == nil {
			t.Fatal("receipt history capacity was not enforced")
		}
		coverage.capacityRejected++
	}

	antiVacuity := map[string]int{
		"successReplay":        coverage.successReplay,
		"pendingBlocked":       coverage.pendingBlocked,
		"mismatchRejected":     coverage.mismatchRejected,
		"distinctWrites":       coverage.distinctWrites,
		"singleflight":         coverage.singleflight,
		"waiterCanceled":       coverage.waiterCanceled,
		"mismatchInFlight":     coverage.mismatchInFlight,
		"panicAborted":         coverage.panicAborted,
		"doneWriteRollback":    coverage.doneWriteRollback,
		"pendingWriteRollback": coverage.pendingWriteRollback,
		"reloadDone":           coverage.reloadDone,
		"reloadPending":        coverage.reloadPending,
		"capacityRejected":     coverage.capacityRejected,
	}
	for name, count := range antiVacuity {
		if count == 0 {
			t.Fatalf("anti-vacuity gate: transition %q was never exercised", name)
		}
	}
}
