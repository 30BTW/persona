package imessage

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/wire"
)

type resolverCoverage struct {
	coalesced     int
	partialCancel int
	lastAbort     int
	cachedHit     int
	disallowed    int
	allNamesClean int
}

func waitNameLoadWaiters(t *testing.T, r *machineNameResolver, want int) {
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
			t.Fatalf("timed out waiting for %d name load waiters (got %d)", want, got)
		case <-tick.C:
		}
	}
}

// TestMachineNameResolverRapidSingleflight generates waiter counts and display names and asserts one hub call
// per load, caller-cancellation isolation, last-waiter abort, caching and the machines.read permission gate.
func TestMachineNameResolverRapidSingleflight(t *testing.T) {
	var cov resolverCoverage

	rapid.Check(t, func(rt *rapid.T) {
		base := rapid.StringMatching("[A-Za-z0-9]{2,16}").Draw(rt, "name-base")
		name := base
		if rapid.Bool().Draw(rt, "with-space") {
			name = "  " + base + "\n\t"
		}
		n := rapid.IntRange(2, 6).Draw(rt, "waiters")

		// Coalesced concurrent loads share one call and receive the sanitized name.
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32
		var canceled atomic.Bool
		r := newMachineNameResolver("mac-1", true, context.Background(),
			func(ctx context.Context, method string, _ any, out any) error {
				calls.Add(1)
				if calls.Load() == 1 {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
						canceled.Store(true)
						return ctx.Err()
					}
				}
				*out.(*wire.MachinesStatusResult) = wire.MachinesStatusResult{MachineID: "mac-1", Name: name}
				return nil
			})

		results := make(chan string, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results <- r.Resolve(context.Background(), "mac-1")
			}()
		}
		<-started
		waitNameLoadWaiters(t, r, n)
		close(release)
		wg.Wait()
		close(results)
		wantName := sanitizeDisplayName(name)
		for got := range results {
			if got != wantName {
				rt.Fatalf("resolved name = %q, want %q", got, wantName)
			}
		}
		if calls.Load() != 1 || canceled.Load() {
			rt.Fatalf("calls=%d canceled=%v, want one uncanceled call", calls.Load(), canceled.Load())
		}
		if got := r.Cached(); got != wantName {
			rt.Fatalf("Cached() = %q, want %q", got, wantName)
		}
		cov.coalesced++
		cov.allNamesClean++

		// A later call is served from the cache without another hub call.
		if got := r.Resolve(context.Background(), "mac-1"); got != wantName {
			rt.Fatalf("cached resolve = %q, want %q", got, wantName)
		}
		if calls.Load() != 1 {
			rt.Fatalf("cache miss: calls=%d, want 1", calls.Load())
		}
		cov.cachedHit++

		// One canceled peer leaves the shared load alive for a surviving peer.
		started2 := make(chan struct{})
		release2 := make(chan struct{})
		var calls2 atomic.Int32
		var underlyingCanceled atomic.Bool
		r2 := newMachineNameResolver("mac-1", true, context.Background(),
			func(ctx context.Context, method string, _ any, out any) error {
				calls2.Add(1)
				if calls2.Load() == 1 {
					close(started2)
					select {
					case <-release2:
					case <-ctx.Done():
						underlyingCanceled.Store(true)
						return ctx.Err()
					}
				}
				*out.(*wire.MachinesStatusResult) = wire.MachinesStatusResult{MachineID: "mac-1", Name: name}
				return nil
			})
		survive := make(chan string, 1)
		go func() { survive <- r2.Resolve(context.Background(), "mac-1") }()
		<-started2
		ctxDrop, cancelDrop := context.WithCancel(context.Background())
		dropped := make(chan string, 1)
		go func() { dropped <- r2.Resolve(ctxDrop, "mac-1") }()
		waitNameLoadWaiters(t, r2, 2)
		cancelDrop()
		if got := <-dropped; got != "mac-1" {
			rt.Fatalf("canceled peer returned %q, want machine id fallback", got)
		}
		if underlyingCanceled.Load() {
			rt.Fatal("partial waiter cancellation aborted the shared load")
		}
		close(release2)
		if got := <-survive; got != wantName {
			rt.Fatalf("surviving peer name = %q, want %q", got, wantName)
		}
		if calls2.Load() != 1 {
			rt.Fatalf("partial cancel caused %d calls, want 1", calls2.Load())
		}
		cov.partialCancel++

		// Canceling the last waiter aborts the underlying load and clears the in-flight entry.
		started3 := make(chan struct{})
		aborted := make(chan struct{})
		var calls3 atomic.Int32
		r3 := newMachineNameResolver("mac-1", true, context.Background(),
			func(ctx context.Context, _ string, _ any, _ any) error {
				calls3.Add(1)
				close(started3)
				<-ctx.Done()
				close(aborted)
				return ctx.Err()
			})
		ctx1, cancel1 := context.WithCancel(context.Background())
		ctx2, cancel2 := context.WithCancel(context.Background())
		done1 := make(chan string, 1)
		done2 := make(chan string, 1)
		go func() { done1 <- r3.Resolve(ctx1, "mac-1") }()
		<-started3
		go func() { done2 <- r3.Resolve(ctx2, "mac-1") }()
		waitNameLoadWaiters(t, r3, 2)
		cancel1()
		<-done1
		cancel2()
		<-done2
		select {
		case <-aborted:
		case <-time.After(5 * time.Second):
			rt.Fatal("last waiter cancellation did not abort the load")
		}
		r3.mu.Lock()
		loading := r3.loading
		r3.mu.Unlock()
		if loading != nil {
			rt.Fatalf("loading entry retained after abort: %+v", loading)
		}
		cov.lastAbort++

		// Without machines.read the resolver never calls the hub.
		var disallowedCalls atomic.Int32
		r4 := newMachineNameResolver("mac-1", false, context.Background(),
			func(context.Context, string, any, any) error {
				disallowedCalls.Add(1)
				return nil
			})
		if got := r4.Resolve(context.Background(), "mac-1"); got != "mac-1" {
			rt.Fatalf("disallowed resolve = %q, want machine id", got)
		}
		if disallowedCalls.Load() != 0 {
			rt.Fatalf("disallowed resolver made %d hub calls", disallowedCalls.Load())
		}
		cov.disallowed++
	})

	if cov.coalesced < 10 || cov.partialCancel < 10 || cov.lastAbort < 10 ||
		cov.cachedHit < 10 || cov.disallowed < 10 || cov.allNamesClean < 10 {
		t.Fatalf("anti-vacuity resolver coverage: %+v", cov)
	}
}
