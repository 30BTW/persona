package imessage

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestReaderNamesSingleflightProperty exercises the concurrent reference-counted singleflight
// contacts loader across bounded seeded schedules with strict invariants and anti-vacuity gates:
// coalescing, partial peer cancellation, full waiter cancellation, expired-refresh preservation,
// non-cancel fallback, and panic recovery without deadlocking waiters.
func TestReaderNamesSingleflightProperty(t *testing.T) {
	seeds := []uint64{17, 43, 89, 193}

	type coverage struct {
		coalescedPeers         atomic.Int64
		partialCancelPreserved atomic.Int64
		fullCancelAbortedLoad  atomic.Int64
		expiredCancelKeptCache atomic.Int64
		panicRecovered         atomic.Int64
		freshCacheHits         atomic.Int64
		nonCancelErrorFellBack atomic.Int64
	}
	var cov coverage

	makeBook := func(name string) *contacts {
		c := &contacts{byNumber: map[string]string{}, bySeven: map[string]string{}, byEmail: map[string]string{}}
		c.addNumber("+15550101", name)
		return c
	}

	waitForWaiters := func(t *testing.T, r *Reader, want int) {
		t.Helper()
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			r.mu.Lock()
			got := 0
			if r.loading != nil {
				got = r.loading.waiters
			}
			r.mu.Unlock()
			if got >= want {
				return
			}
			select {
			case <-deadline.C:
				t.Fatalf("timed out waiting for %d waiters (got %d)", want, got)
			case <-tick.C:
			}
		}
	}

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))

		for step := 0; step < 30; step++ {
			scenario := rng.IntN(6)
			switch scenario {
			case 0:
				// Coalesce N concurrent peers into one singleflight load, then verify fresh cache hit.
				peers := 2 + rng.IntN(4)
				started := make(chan struct{})
				release := make(chan struct{})
				var loadCalls atomic.Int32
				r := &Reader{
					Home: messagesHome,
					loadContactsHook: func(ctx context.Context, _, _ string) (*contacts, error) {
						if loadCalls.Add(1) == 1 {
							close(started)
						}
						select {
						case <-release:
							return makeBook("PeerBook"), nil
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					},
				}

				var wg sync.WaitGroup
				errs := make([]error, peers)
				res := make([]*contacts, peers)
				for i := range peers {
					wg.Add(1)
					go func(idx int) {
						defer wg.Done()
						res[idx], errs[idx] = r.names(context.Background())
					}(i)
				}
				<-started
				waitForWaiters(t, r, peers)
				close(release)
				wg.Wait()

				if got := loadCalls.Load(); got != 1 {
					t.Fatalf("seed=%d step=%d: coalesced loadCalls = %d, want 1", seed, step, got)
				}
				for i := range peers {
					if errs[i] != nil || res[i] == nil || res[i].name("+15550101") != "PeerBook" {
						t.Fatalf("seed=%d step=%d peer=%d: res=%v err=%v", seed, step, i, res[i], errs[i])
					}
				}
				cov.coalescedPeers.Add(int64(peers - 1))

				// Subsequent fresh hit must not invoke hook again.
				c2, err := r.names(context.Background())
				if err != nil || c2 == nil || c2.name("+15550101") != "PeerBook" || loadCalls.Load() != 1 {
					t.Fatalf("seed=%d step=%d: fresh cache hit failed (calls=%d err=%v)", seed, step, loadCalls.Load(), err)
				}
				cov.freshCacheHits.Add(1)

			case 1:
				// Partial cancel: one peer cancels while another remains; underlying load must NOT be canceled.
				started := make(chan struct{})
				release := make(chan struct{})
				var underlyingCanceled atomic.Bool
				r := &Reader{
					Home: messagesHome,
					loadContactsHook: func(ctx context.Context, _, _ string) (*contacts, error) {
						close(started)
						select {
						case <-release:
							return makeBook("Survived"), nil
						case <-ctx.Done():
							underlyingCanceled.Store(true)
							return nil, ctx.Err()
						}
					},
				}
				resKeep := make(chan *contacts, 1)
				errKeep := make(chan error, 1)
				go func() {
					c, err := r.names(context.Background())
					resKeep <- c
					errKeep <- err
				}()
				<-started

				ctxDrop, cancelDrop := context.WithCancel(context.Background())
				errDrop := make(chan error, 1)
				go func() {
					_, err := r.names(ctxDrop)
					errDrop <- err
				}()
				waitForWaiters(t, r, 2)

				cancelDrop()
				if err := <-errDrop; !errors.Is(err, context.Canceled) {
					close(release)
					t.Fatalf("seed=%d step=%d: dropped peer err = %v, want context.Canceled", seed, step, err)
				}
				close(release)
				if err := <-errKeep; err != nil {
					t.Fatalf("seed=%d step=%d: surviving peer err = %v", seed, step, err)
				}
				if got := <-resKeep; got == nil || got.name("+15550101") != "Survived" {
					t.Fatalf("seed=%d step=%d: surviving peer contacts = %+v", seed, step, got)
				}
				if underlyingCanceled.Load() {
					t.Fatalf("seed=%d step=%d: partial cancel aborted underlying load", seed, step)
				}
				cov.partialCancelPreserved.Add(1)

			case 2:
				// Full cancel: every waiter cancels; underlying loadCtx MUST cancel and r.loading MUST clear.
				started := make(chan struct{})
				aborted := make(chan struct{})
				r := &Reader{
					Home: messagesHome,
					loadContactsHook: func(ctx context.Context, _, _ string) (*contacts, error) {
						close(started)
						<-ctx.Done()
						close(aborted)
						return nil, ctx.Err()
					},
				}
				ctx1, cancel1 := context.WithCancel(context.Background())
				ctx2, cancel2 := context.WithCancel(context.Background())
				err1 := make(chan error, 1)
				err2 := make(chan error, 1)
				go func() { _, err := r.names(ctx1); err1 <- err }()
				<-started
				go func() { _, err := r.names(ctx2); err2 <- err }()
				waitForWaiters(t, r, 2)

				cancel1()
				if err := <-err1; !errors.Is(err, context.Canceled) {
					cancel2()
					t.Fatalf("seed=%d step=%d: peer1 err = %v", seed, step, err)
				}
				cancel2()
				if err := <-err2; !errors.Is(err, context.Canceled) {
					t.Fatalf("seed=%d step=%d: peer2 err = %v", seed, step, err)
				}
				select {
				case <-aborted:
				case <-time.After(2 * time.Second):
					t.Fatalf("seed=%d step=%d: underlying loadCtx was not canceled after last waiter exited", seed, step)
				}
				r.mu.Lock()
				if r.contacts != nil || r.loading != nil {
					r.mu.Unlock()
					t.Fatalf("seed=%d step=%d: cold full cancel left contacts=%v loading=%v", seed, step, r.contacts, r.loading)
				}
				r.mu.Unlock()
				cov.fullCancelAbortedLoad.Add(1)

			case 3:
				// Expired cache refresh canceled must preserve existing cached contacts.
				started := make(chan struct{})
				aborted := make(chan struct{})
				r := &Reader{
					Home:     messagesHome,
					contacts: makeBook("Existing"),
					loaded:   time.Now().Add(-10 * time.Minute),
					loadContactsHook: func(ctx context.Context, _, _ string) (*contacts, error) {
						close(started)
						<-ctx.Done()
						close(aborted)
						return nil, ctx.Err()
					},
				}
				ctx, cancel := context.WithCancel(context.Background())
				errCh := make(chan error, 1)
				go func() { _, err := r.names(ctx); errCh <- err }()
				<-started
				cancel()
				if err := <-errCh; !errors.Is(err, context.Canceled) {
					t.Fatalf("seed=%d step=%d: expired cancel err = %v", seed, step, err)
				}
				select {
				case <-aborted:
				case <-time.After(2 * time.Second):
					t.Fatalf("seed=%d step=%d: expired canceled load did not abort", seed, step)
				}
				r.mu.Lock()
				kept := r.contacts
				r.mu.Unlock()
				if kept == nil || kept.name("+15550101") != "Existing" {
					t.Fatalf("seed=%d step=%d: expired canceled refresh wiped cache: %+v", seed, step, kept)
				}
				cov.expiredCancelKeptCache.Add(1)

			case 4:
				// Panic inside load must be recovered, wake all waiters without deadlock, and allow later recovery.
				started := make(chan struct{})
				release := make(chan struct{})
				var attempt atomic.Int32
				r := &Reader{
					Home: messagesHome,
					loadContactsHook: func(ctx context.Context, _, _ string) (*contacts, error) {
						if attempt.Add(1) == 1 {
							close(started)
							<-release
							panic("synthetic contacts boom")
						}
						return makeBook("RecoveredAfterPanic"), nil
					},
				}
				var wg sync.WaitGroup
				errs := make([]error, 2)
				wg.Add(2)
				go func() { defer wg.Done(); _, errs[0] = r.names(context.Background()) }()
				<-started
				go func() { defer wg.Done(); _, errs[1] = r.names(context.Background()) }()
				waitForWaiters(t, r, 2)
				close(release)
				wg.Wait()

				for i, err := range errs {
					if err == nil {
						t.Fatalf("seed=%d step=%d peer=%d: panic returned nil err", seed, step, i)
					}
				}
				c, err := r.names(context.Background())
				if err != nil || c == nil || c.name("+15550101") != "RecoveredAfterPanic" {
					t.Fatalf("seed=%d step=%d: recovery after panic failed: c=%+v err=%v", seed, step, c, err)
				}
				cov.panicRecovered.Add(1)

			case 5:
				// Non-cancellation error falls back to empty contacts and caches cleanly without leaving r.loading.
				r := &Reader{
					Home: messagesHome,
					loadContactsHook: func(context.Context, string, string) (*contacts, error) {
						return nil, errors.New("missing address book")
					},
				}
				c, err := r.names(context.Background())
				if err != nil || c == nil || c.name("+15550101") != "" {
					t.Fatalf("seed=%d step=%d: non-cancel fallback = %+v, %v", seed, step, c, err)
				}
				r.mu.Lock()
				if r.loading != nil {
					r.mu.Unlock()
					t.Fatalf("seed=%d step=%d: r.loading not cleared after fallback", seed, step)
				}
				r.mu.Unlock()
				cov.nonCancelErrorFellBack.Add(1)
			}
		}
	}

	// Anti-vacuity gates: assert every singleflight state transition class was exercised.
	checks := []struct {
		name string
		got  int64
		min  int64
	}{
		{"coalescedPeers", cov.coalescedPeers.Load(), 15},
		{"partialCancelPreserved", cov.partialCancelPreserved.Load(), 10},
		{"fullCancelAbortedLoad", cov.fullCancelAbortedLoad.Load(), 10},
		{"expiredCancelKeptCache", cov.expiredCancelKeptCache.Load(), 5},
		{"panicRecovered", cov.panicRecovered.Load(), 5},
		{"freshCacheHits", cov.freshCacheHits.Load(), 10},
		{"nonCancelErrorFellBack", cov.nonCancelErrorFellBack.Load(), 5},
	}
	for _, chk := range checks {
		if chk.got < chk.min {
			t.Fatalf("anti-vacuity failure: %s = %d, want >= %d", chk.name, chk.got, chk.min)
		}
	}
}
