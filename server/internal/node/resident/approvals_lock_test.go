package resident

import (
	"bytes"
	"runtime"
	"sync"
	"testing"
	"time"
)

// waitForGoroutineStack polls all goroutine stacks until one contains want or
// the acquire goroutine finishes. It makes the lock-coupling assertion
// deterministic instead of relying on a sleep to schedule Acquire.
func waitForGoroutineStack(t *testing.T, want string, done <-chan struct{}) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	buf := make([]byte, 1<<20)
	for time.Now().Before(deadline) {
		n := runtime.Stack(buf, true)
		if bytes.Contains(buf[:n], []byte(want)) {
			return
		}
		select {
		case <-done:
			t.Fatalf("Acquire finished before it blocked in %s", want)
		default:
		}
		time.Sleep(time.Millisecond) // sleep-ok: bounded 1 ms stack-poll backoff while waiting for Acquire to block in recall
	}
	t.Fatalf("timed out waiting for a goroutine blocked in %s", want)
}

// TestAcquireDoesNotHoldLedgerLockAcrossOccurrenceRecall is the W6-5 lock
// regression (ARK non-blocking P2 from PR #35074). Acquire used to call
// occ.recall while holding l.mu. A concurrent remember could hold occ.mu
// inside flushLocked's blocking private-file fsync, so Acquire parked while
// holding the ledger lock and every other ledger operation stalled behind it.
// The recall now runs before l.mu is taken.
func TestAcquireDoesNotHoldLedgerLockAcrossOccurrenceRecall(t *testing.T) {
	ledger := NewPermLedgerWithOccurrences(t.TempDir() + "/perm-occurrences.json")
	if ledger.occ == nil {
		t.Fatal("expected an occurrence store")
	}

	// Hold the occurrence lock exactly as a remember flush does while it is
	// blocked in the file write.
	ledger.occ.mu.Lock()
	occReleased := false
	releaseOcc := func() {
		if !occReleased {
			ledger.occ.mu.Unlock()
			occReleased = true
		}
	}
	defer releaseOcc()

	result := make(chan struct {
		entry       *Perm
		startAsk    bool
		alreadyDone bool
	}, 1)
	acquireDone := make(chan struct{})
	go func() {
		entry, startAsk, alreadyDone := ledger.Acquire(
			NewPermRequest("session-lock", 9001, "req-lock", "toolu-lock", "Bash", "agent", "key-lock"),
			time.Now(),
		)
		result <- struct {
			entry       *Perm
			startAsk    bool
			alreadyDone bool
		}{entry, startAsk, alreadyDone}
		close(acquireDone)
	}()

	// The Acquire goroutine must reach recall and park on occ.mu. Under the
	// old code it did so while holding l.mu.
	waitForGoroutineStack(t, "permOccurrenceStore).recall", acquireDone)

	// The ledger mutex must be free even though Acquire is parked on the
	// occurrence store. TryLock is a direct, timing-independent assertion.
	if !ledger.mu.TryLock() {
		t.Fatal("ledger mutex held while Acquire waits for the occurrence-store lock; " +
			"recall is still nested inside the ledger critical section")
	}
	ledger.mu.Unlock()

	// An l.mu-only read must also answer immediately.
	lookupDone := make(chan *Perm, 1)
	go func() { lookupDone <- ledger.Lookup(NewPermID("session-lock", 9001, "req-lock")) }()
	select {
	case <-lookupDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Lookup blocked on the ledger mutex while Acquire waited for occ.mu")
	}

	// Release the simulated flush and let Acquire complete normally.
	releaseOcc()
	select {
	case got := <-result:
		if !got.startAsk || got.entry == nil {
			t.Fatalf("Acquire after recall release: startAsk=%v entry=%v", got.startAsk, got.entry)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Acquire did not complete after the occurrence lock was released")
	}
}

// TestAcquireConcurrentWithOccurrenceFlush hammers the ledger and the
// occurrence store together under -race, ensuring the lock reordering keeps
// the check-and-insert critical section correct and deadlock-free.
func TestAcquireConcurrentWithOccurrenceFlush(t *testing.T) {
	ledger := NewPermLedgerWithOccurrences(t.TempDir() + "/perm-occurrences.json")
	now := time.Now()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				req := NewPermRequest("session-stress", 4242, "req-stress", "toolu", "Bash", "agent", "key")
				entry, startAsk, _ := ledger.Acquire(req, now.Add(time.Duration(i)*time.Millisecond))
				if entry == nil {
					t.Errorf("nil entry")
					return
				}
				if startAsk {
					// Mimic the post-unlock persistence path.
					ledger.occ.remember(NewPermID("session-stress", 4242, "req-stress").occurrenceKey(), entry.CreatedAt())
				}
				_ = ledger.Lookup(NewPermID("session-stress", 4242, "req-stress"))
			}
		}(g)
	}
	wg.Wait()
}
