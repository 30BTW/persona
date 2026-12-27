package reader

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type contactsRapidCoverage struct {
	coalesced     int
	partialCancel int
	fullAbort     int
	fallback      int
	cacheHit      int
}

func rapidMakeBook(name string) *contacts {
	c := &contacts{byNumber: map[string]string{}, bySeven: map[string]string{}, byEmail: map[string]string{}}
	c.addNumber("+15550101", name)
	return c
}

func waitRapidWaiters(t *testing.T, r *Reader, want int) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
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

// TestNamesRapidSingleflight generates waiter counts and cancellation schedules and asserts coalescing,
// partial-cancellation isolation, last-waiter abort, error fallback and cache reuse.
func TestNamesRapidSingleflight(t *testing.T) {
	var cov contactsRapidCoverage

	rapid.Check(t, func(rt *rapid.T) {
		peers := rapid.IntRange(2, 6).Draw(rt, "peers")

		// All peers coalesce onto one load and share the result.
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32
		r := &Reader{
			home: t.TempDir(),
			loadContactsHook: func(ctx context.Context, _, _ string) (*contacts, error) {
				if calls.Add(1) == 1 {
					close(started)
					select {
					case <-release:
						return rapidMakeBook("RapidBook"), nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return rapidMakeBook("RapidBook"), nil
			},
		}
		var wg sync.WaitGroup
		errs := make([]error, peers)
		books := make([]*contacts, peers)
		for i := range peers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				books[idx], errs[idx] = r.names(context.Background())
			}(i)
		}
		<-started
		waitRapidWaiters(t, r, peers)
		close(release)
		wg.Wait()
		if calls.Load() != 1 {
			rt.Fatalf("coalesced calls = %d, want 1", calls.Load())
		}
		for i := range peers {
			if errs[i] != nil || books[i] == nil || books[i].name("+15550101") != "RapidBook" {
				rt.Fatalf("peer %d: book=%v err=%v", i, books[i], errs[i])
			}
		}
		cov.coalesced++

		cached, err := r.names(context.Background())
		if err != nil || cached == nil || calls.Load() != 1 {
			rt.Fatalf("cache hit failed: calls=%d err=%v", calls.Load(), err)
		}
		cov.cacheHit++

		// One canceled peer does not abort the load shared with a survivor.
		started2 := make(chan struct{})
		release2 := make(chan struct{})
		var calls2 atomic.Int32
		var underlyingCanceled atomic.Bool
		r2 := &Reader{
			home: t.TempDir(),
			loadContactsHook: func(ctx context.Context, _, _ string) (*contacts, error) {
				calls2.Add(1)
				close(started2)
				select {
				case <-release2:
					return rapidMakeBook("Survived"), nil
				case <-ctx.Done():
					underlyingCanceled.Store(true)
					return nil, ctx.Err()
				}
			},
		}
		survive := make(chan *contacts, 1)
		surviveErr := make(chan error, 1)
		go func() {
			c, e := r2.names(context.Background())
			survive <- c
			surviveErr <- e
		}()
		<-started2
		ctxDrop, cancelDrop := context.WithCancel(context.Background())
		dropErr := make(chan error, 1)
		go func() {
			_, e := r2.names(ctxDrop)
			dropErr <- e
		}()
		waitRapidWaiters(t, r2, 2)
		cancelDrop()
		if err := <-dropErr; !errors.Is(err, context.Canceled) {
			rt.Fatalf("dropped peer err = %v, want canceled", err)
		}
		if underlyingCanceled.Load() {
			rt.Fatal("partial cancellation aborted the underlying load")
		}
		close(release2)
		if err := <-surviveErr; err != nil {
			rt.Fatalf("survivor err = %v", err)
		}
		if got := <-survive; got == nil || got.name("+15550101") != "Survived" {
			rt.Fatalf("survivor book = %+v", got)
		}
		if calls2.Load() != 1 {
			rt.Fatalf("partial cancel calls = %d, want 1", calls2.Load())
		}
		cov.partialCancel++

		// Last waiter cancellation aborts the subprocess-backed load and clears the entry.
		started3 := make(chan struct{})
		aborted := make(chan struct{})
		r3 := &Reader{
			home: t.TempDir(),
			loadContactsHook: func(ctx context.Context, _, _ string) (*contacts, error) {
				close(started3)
				<-ctx.Done()
				close(aborted)
				return nil, ctx.Err()
			},
		}
		ctx1, cancel1 := context.WithCancel(context.Background())
		ctx2, cancel2 := context.WithCancel(context.Background())
		err1 := make(chan error, 1)
		err2 := make(chan error, 1)
		go func() { _, e := r3.names(ctx1); err1 <- e }()
		<-started3
		go func() { _, e := r3.names(ctx2); err2 <- e }()
		waitRapidWaiters(t, r3, 2)
		cancel1()
		<-err1
		cancel2()
		<-err2
		select {
		case <-aborted:
		case <-time.After(5 * time.Second):
			rt.Fatal("last waiter cancellation did not abort the contacts load")
		}
		r3.mu.Lock()
		loading := r3.loading
		r3.mu.Unlock()
		if loading != nil {
			rt.Fatalf("loading entry retained: %+v", loading)
		}
		cov.fullAbort++

		// A non-cancellation failure falls back to an empty book and clears the loader.
		r4 := &Reader{
			home: t.TempDir(),
			loadContactsHook: func(context.Context, string, string) (*contacts, error) {
				return nil, errors.New("missing address book")
			},
		}
		book, err := r4.names(context.Background())
		if err != nil || book == nil || book.name("+15550101") != "" {
			rt.Fatalf("fallback book=%+v err=%v", book, err)
		}
		r4.mu.Lock()
		loading4 := r4.loading
		r4.mu.Unlock()
		if loading4 != nil {
			rt.Fatalf("loader retained after fallback: %+v", loading4)
		}
		cov.fallback++
	})

	if cov.coalesced < 10 || cov.partialCancel < 10 || cov.fullAbort < 10 ||
		cov.fallback < 10 || cov.cacheHit < 10 {
		t.Fatalf("anti-vacuity contacts coverage: %+v", cov)
	}
}
