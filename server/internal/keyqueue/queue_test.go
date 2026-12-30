package keyqueue

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidQueueTryTakeLifecycle is a sequential reference model of TryTake:
// the model records which drawn keys are currently held and every TryTake and
// release must agree with it.
func TestRapidQueueTryTakeLifecycle(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var q Queue
		keys := []string{"a", "b", "c"}
		held := map[string]func(){}

		for i := 0; i < rapid.IntRange(1, 120).Draw(t, "steps"); i++ {
			key := rapid.SampledFrom(keys).Draw(t, "key")
			switch rapid.IntRange(0, 2).Draw(t, "op") {
			case 0: // TryTake
				rel, ok := q.TryTake(key)
				if _, isHeld := held[key]; isHeld {
					if ok {
						t.Fatalf("TryTake(%s) succeeded while already held", key)
					}
					if rel != nil {
						t.Fatalf("TryTake(%s) returned a non-nil release while busy", key)
					}
				} else {
					if !ok || rel == nil {
						t.Fatalf("TryTake(%s) ok=%v releaseNil=%v on a free key", key, ok, rel == nil)
					}
					held[key] = rel
				}
			case 1: // release a held key, or probe a free one
				rel, isHeld := held[key]
				if isHeld {
					rel()
					delete(held, key)
				}
				rel2, ok := q.TryTake(key)
				if !ok || rel2 == nil {
					t.Fatalf("key %s not reacquirable after release", key)
				}
				rel2()
				if _, stillHeld := held[key]; stillHeld {
					t.Fatal("model and queue diverged on release")
				}
			default: // Take then release through the blocking API
				if _, isHeld := held[key]; isHeld {
					// The key is busy: a non-blocking TryTake must fail, and the
					// model keeps its existing holder.
					if rel, ok := q.TryTake(key); ok {
						rel()
						t.Fatalf("TryTake acquired held key %s", key)
					}
					continue
				}
				release := q.Take(key)
				if release == nil {
					t.Fatalf("Take(%s) returned nil release", key)
				}
				held[key] = release
				release()
				delete(held, key)
			}
		}
	})
}

// TestRapidQueueSameKeySerializesAndKeysAreIndependent runs a bounded
// concurrent workload and asserts per-key mutual exclusion plus cross-key
// parallel progress.
func TestRapidQueueSameKeySerializesAndKeysAreIndependent(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var q Queue
		const keys = 4
		perKey := rapid.IntRange(2, 10).Draw(t, "perKey")

		var wg sync.WaitGroup
		active := make([]int32, keys)
		maxActive := make([]int32, keys)
		firstEntered := make([]atomic.Bool, keys)
		var violations atomic.Int32
		start := make(chan struct{})
		entered := make(chan struct{}, keys)
		hold := make(chan struct{})

		for k := 0; k < keys; k++ {
			key := string(rune('a' + k))
			for i := 0; i < perKey; i++ {
				wg.Add(1)
				go func(k int, key string) {
					defer wg.Done()
					<-start
					release := q.Take(key)
					cur := atomic.AddInt32(&active[k], 1)
					for {
						old := atomic.LoadInt32(&maxActive[k])
						if cur <= old || atomic.CompareAndSwapInt32(&maxActive[k], old, cur) {
							break
						}
					}
					if cur > 1 {
						violations.Add(1)
					}
					if firstEntered[k].CompareAndSwap(false, true) {
						entered <- struct{}{}
						<-hold
					}
					atomic.AddInt32(&active[k], -1)
					release()
				}(k, key)
			}
		}
		close(start)

		// Wait until every key has an active occupant concurrently, proving
		// cross-key independence while same-key waiters remain blocked.
		deadline := time.After(10 * time.Second)
		for seen := 0; seen < keys; seen++ {
			select {
			case <-entered:
			case <-deadline:
				close(hold)
				t.Fatal("different keys did not make parallel progress")
			}
		}
		close(hold)

		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-deadline:
			t.Fatal("queue workload deadlocked")
		}
		if violations.Load() != 0 {
			t.Fatal("same-key operations overlapped")
		}
		for k := 0; k < keys; k++ {
			if atomic.LoadInt32(&maxActive[k]) != 1 {
				t.Fatalf("key %d max concurrency=%d want 1", k, maxActive[k])
			}
		}

		// Key isolation: holding one key must not block TryTake on another.
		holdA, ok := q.TryTake("isolation-a")
		if !ok {
			t.Fatal("TryTake isolation-a failed on a fresh queue")
		}
		holdB, ok := q.TryTake("isolation-b")
		if !ok {
			t.Fatal("TryTake isolation-b blocked on held isolation-a")
		}
		holdB()
		// The same key is busy while held and free after release.
		if _, ok := q.TryTake("isolation-a"); ok {
			t.Fatal("TryTake succeeded on the held key")
		}
		holdA()
		if rel, ok := q.TryTake("isolation-a"); !ok {
			t.Fatal("key not reacquirable after release")
		} else {
			rel()
		}
	})
}

// Wait lets go once what was queued when it was asked is done, whatever its key; an empty queue is done.
func TestQueueWaitsForWhatIsQueued(t *testing.T) {
	var q Queue
	q.Wait()
	one, two := q.Take("one"), q.Take("two")
	done := make(chan struct{})
	go func() { q.Wait(); close(done) }()
	one()
	select {
	case <-done:
		t.Fatal("it did not wait for two")
	case <-time.After(20 * time.Millisecond):
	}
	two()
	<-done
}

// TestRapidQueueReserveFIFOAndCancellation models Queue.Reserve across multiple keys
// under randomized head/middle/tail cancellations, defer-release vs manual-release callers,
// Pending checks, and Wait drain ordering.
func TestRapidQueueReserveFIFOAndCancellation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var q Queue
		keys := []string{"s1", "s2", "s3"}
		n := rapid.IntRange(2, 24).Draw(t, "ops")

		type slot struct {
			key         string
			seq         int
			cancel      bool
			preCancel   bool
			deferAlways bool
			wait        func(context.Context) error
			release     func()
			ctx         context.Context
			cancelFn    context.CancelFunc
			entered     atomic.Bool
			done        chan struct{}
		}

		nextSeq := map[string]int{}
		slots := make([]*slot, 0, n)
		// Synchronously reserve every slot first so the expected FIFO order is fixed.
		for i := 0; i < n; i++ {
			key := rapid.SampledFrom(keys).Draw(t, "key")
			seq := nextSeq[key]
			nextSeq[key] = seq + 1
			cancel := rapid.Bool().Draw(t, "cancel")
			preCancel := cancel && rapid.Bool().Draw(t, "preCancel")
			deferAlways := rapid.Bool().Draw(t, "deferAlways")
			ctx, cancelFn := context.WithCancel(context.Background())
			if preCancel {
				cancelFn()
			}
			wait, release := q.Reserve(key)
			if !q.Pending(key) {
				t.Fatalf("Pending(%s) = false immediately after Reserve", key)
			}
			slots = append(slots, &slot{
				key:         key,
				seq:         seq,
				cancel:      cancel,
				preCancel:   preCancel,
				deferAlways: deferAlways,
				wait:        wait,
				release:     release,
				ctx:         ctx,
				cancelFn:    cancelFn,
				done:        make(chan struct{}),
			})
		}

		var mu sync.Mutex
		active := map[string]int{}
		executedSeqs := map[string][]int{}
		wantSeqs := map[string][]int{}
		for _, s := range slots {
			if !s.cancel {
				wantSeqs[s.key] = append(wantSeqs[s.key], s.seq)
			}
		}

		// Launch each slot's waiter concurrently; non-cancelled slots must execute in exact
		// reservation order per key without overtaking cancelled middle slots.
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, s := range slots {
			wg.Add(1)
			go func(s *slot) {
				defer wg.Done()
				defer close(s.done)
				if s.deferAlways {
					defer s.release()
				}
				<-start
				if err := s.wait(s.ctx); err != nil {
					if !s.cancel {
						t.Errorf("non-cancelled slot %s#%d failed wait: %v", s.key, s.seq, err)
					}
					return
				}
				if !s.deferAlways {
					defer s.release()
				}
				if s.cancel {
					// Pre-cancelled slots must never enter; live-cancelled slots might finish wait
					// before cancelFn fires, so only fail if cancelFn fired before wait.
					if s.preCancel {
						t.Errorf("pre-cancelled slot %s#%d entered critical section", s.key, s.seq)
					}
				}
				s.entered.Store(true)
				mu.Lock()
				active[s.key]++
				if active[s.key] > 1 {
					t.Errorf("key %s concurrent active slots = %d", s.key, active[s.key])
				}
				executedSeqs[s.key] = append(executedSeqs[s.key], s.seq)
				mu.Unlock()

				// Yield once while holding the slot so successors/cancellations race against it.
				runtime.Gosched()

				mu.Lock()
				active[s.key]--
				mu.Unlock()
			}(s)
		}

		close(start)
		// Fire non-pre-cancelled cancellations after goroutines start.
		for _, s := range slots {
			if s.cancel && !s.preCancel {
				s.cancelFn()
			}
		}

		waitDone := make(chan struct{})
		go func() {
			wg.Wait()
			q.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(10 * time.Second):
			t.Fatal("Queue.Reserve workload or Queue.Wait deadlocked")
		}

		for _, key := range keys {
			if q.Pending(key) {
				t.Fatalf("Pending(%s) = true after Queue.Wait drained", key)
			}
			got := executedSeqs[key]
			// Verify strict FIFO order (monotonically increasing reservation seq) and that
			// every non-cancelled slot ran.
			if !slices.IsSorted(got) {
				t.Fatalf("key %s executed out of FIFO order: got=%v", key, got)
			}
			for _, want := range wantSeqs[key] {
				if !slices.Contains(got, want) {
					t.Fatalf("key %s skipped non-cancelled slot %d: got=%v want>=%v", key, want, got, wantSeqs[key])
				}
			}
			// Verify the queue is immediately reusable after drain.
			rel, ok := q.TryTake(key)
			if !ok {
				t.Fatalf("TryTake(%s) failed after drain", key)
			}
			rel()
			if q.Pending(key) {
				t.Fatalf("Pending(%s) = true after TryTake release", key)
			}
		}
	})
}
func TestCancellationPreservesOrder(t *testing.T) {
	var q Queue
	release := q.Take("s")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.Enter(ctx, "s"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, ok := q.TryTake("s"); ok {
		t.Fatal("cancelled operation released its predecessor")
	}
	release()
	q.Take("s")()
}
func TestSendsToOneSessionTakeTurns(t *testing.T) {
	var l Queue
	unlock := l.Take("s1")
	other := l.Take("s2") // another session does not wait
	other()
	got := make(chan struct{})
	go func() { defer l.Take("s1")(); close(got) }()
	select {
	case <-got:
		t.Fatal("a second send to the session did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	select {
	case <-got:
	case <-time.After(time.Second):
		t.Fatal("the second send never ran")
	}
}

func TestQueueSnapshotAndTryTakeIfUnchanged(t *testing.T) {
	var q Queue
	seq, busy := q.Snapshot("s1")
	if busy {
		t.Fatal("expected idle key")
	}

	// Succeeds when no writer touched the key since Snapshot.
	rel, ok := q.TryTakeIfUnchanged("s1", seq)
	if !ok || rel == nil {
		t.Fatal("expected TryTakeIfUnchanged to succeed on unchanged idle key")
	}
	if _, busyNow := q.Snapshot("s1"); !busyNow {
		t.Fatal("expected busy=true while slot held")
	}
	rel()

	// Fails when an intervening write ran and already finished between Snapshot and TryTakeIfUnchanged.
	seq2, busy2 := q.Snapshot("s1")
	if busy2 {
		t.Fatal("expected idle key after release")
	}
	wRel := q.Take("s1")
	wRel()
	if rel3, ok3 := q.TryTakeIfUnchanged("s1", seq2); ok3 || rel3 != nil {
		t.Fatal("TryTakeIfUnchanged must fail after an intervening write completed")
	}

	// Fails immediately when a writer is currently holding the key.
	seq3, _ := q.Snapshot("s1")
	held := q.Take("s1")
	defer held()
	if rel4, ok4 := q.TryTakeIfUnchanged("s1", seq3); ok4 || rel4 != nil {
		t.Fatal("TryTakeIfUnchanged must fail while key is held")
	}
}
