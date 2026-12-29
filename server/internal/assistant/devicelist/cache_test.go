package devicelist_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
)

func TestDevicesListEventInvalidatedCache(t *testing.T) {
	now := time.Now()
	c := devicelist.New[string](func() time.Time { return now })
	ctx := t.Context()
	value := "first"
	reads := 0
	fetch := func(context.Context) (string, error) {
		reads++
		return value, nil
	}
	require := func(readCtx context.Context, want string, calls int) {
		t.Helper()
		got, err := c.Read(readCtx, fetch)
		if err != nil || got != want || reads != calls {
			t.Fatalf("read = %q, %v after %d calls; want %q after %d calls", got, err, reads, want, calls)
		}
	}
	// Plain context hits the event-invalidated cache well past the old 3-second window.
	require(ctx, "first", 1)
	value = "second"
	now = now.Add(4*time.Minute + 59*time.Second)
	require(ctx, "first", 1)
	require(devicelist.WithCachedDevices(ctx), "first", 1)

	// Explicit invalidation forces a fresh fetch immediately.
	c.Invalidate()
	require(ctx, "second", 2)

	// Safety TTL backstop refreshes if an invalidation was ever delayed or dropped.
	value = "third"
	now = now.Add(5 * time.Minute)
	require(ctx, "third", 3)
}

func TestDevicesListCacheSharesFlightAndIsolatesCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := devicelist.New[string](time.Now)
		plain := t.Context()
		cached := devicelist.WithCachedDevices(plain)
		live, _ := devicelist.LiveContext(plain)
		ctx, cancel := context.WithCancel(plain)
		defer cancel()
		gate := make(chan struct{})
		var reads atomic.Int32
		fetch := func(ctx context.Context) (string, error) {
			reads.Add(1)
			select {
			case <-gate:
				return "shared", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		first := make(chan error, 1)
		go func() {
			_, err := c.Read(ctx, fetch)
			first <- err
		}()
		synctest.Wait()
		const callers = 8
		results := make(chan string, callers+1)
		read := func(readCtx context.Context) {
			reply, err := c.Read(readCtx, fetch)
			if err != nil {
				t.Errorf("read failed: %v", err)
			}
			results <- reply
		}
		for i := range callers {
			if i%2 == 0 {
				go read(plain)
			} else {
				go read(cached)
			}
		}
		synctest.Wait()
		if got := reads.Load(); got != 1 {
			t.Errorf("concurrent steady-state reads = %d; want 1", got)
		}
		go read(live)
		synctest.Wait()
		if got := reads.Load(); got != 2 {
			t.Errorf("explicit LiveContext read must start its own call; got %d reads, want 2", got)
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-first:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("canceled caller got %v", err)
			}
		default:
			t.Error("canceled caller is still waiting for the source")
		}
		close(gate)
		for range callers + 1 {
			if got := <-results; got != "shared" {
				t.Errorf("waiting caller got %q", got)
			}
		}
		if got := reads.Load(); got != 2 {
			t.Errorf("reads after release = %d; want 2", got)
		}
	})
}

func TestDevicesListCacheLiveReadsRefill(t *testing.T) {
	c := devicelist.New[string](time.Now)
	ctx := t.Context()
	cached := devicelist.WithCachedDevices(ctx)
	live, optedIn := devicelist.LiveContext(cached)
	if !optedIn {
		t.Fatal("LiveContext did not report WithCachedDevices")
	}
	var reads int
	value := "first"
	fetch := func(context.Context) (string, error) {
		reads++
		return value, nil
	}
	for _, step := range []struct {
		ctx   context.Context
		value string
		want  string
	}{
		{ctx, "first", "first"},
		{cached, "second", "first"},
		{ctx, "second", "first"},
		{live, "latest", "latest"},
		{ctx, "unused", "latest"},
		{cached, "unused", "latest"},
	} {
		value = step.value
		if got, err := c.Read(step.ctx, fetch); err != nil || got != step.want {
			t.Fatalf("read = %q, %v; want %q", got, err, step.want)
		}
	}
	if reads != 2 {
		t.Fatalf("source reads = %d; want 2", reads)
	}
}

func TestDevicesListCacheFlightAfterInvalidate(t *testing.T) {
	t.Run("stale finishes after newer generation", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := devicelist.New[bool](time.Now)
			gate := make(chan struct{})
			var reads atomic.Int32
			fetch := func(context.Context) (bool, error) {
				if reads.Add(1) == 1 {
					<-gate
					return true, nil
				}
				return false, nil
			}
			ctx := t.Context()
			first := make(chan struct{})
			go func() {
				defer close(first)
				_, _ = c.Read(ctx, fetch)
			}()
			synctest.Wait()
			c.Invalidate()
			second := make(chan bool, 1)
			go func() {
				online, _ := c.Read(ctx, fetch)
				second <- online
			}()
			synctest.Wait()
			if got := reads.Load(); got != 2 {
				t.Errorf("reads after invalidation = %d; want a separate flight", got)
			}
			close(gate)
			<-first
			if online := <-second; online {
				t.Error("second caller got the older result")
			}
			if online, err := c.Read(ctx, fetch); online || err != nil || reads.Load() != 2 {
				t.Fatalf("late reply evicted the newer result: online = %v, error = %v after %d reads", online, err, reads.Load())
			}
		})
	})

	t.Run("stale finishes before next read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := devicelist.New[string](time.Now)
			gate := make(chan struct{})
			var reads atomic.Int32
			fetch := func(context.Context) (string, error) {
				if reads.Add(1) == 1 {
					<-gate
					return "stale", nil
				}
				return "fresh", nil
			}
			first := make(chan struct{})
			go func() {
				defer close(first)
				_, _ = c.Read(t.Context(), fetch)
			}()
			synctest.Wait()
			c.Invalidate()
			close(gate)
			<-first
			if got, err := c.Read(t.Context(), fetch); err != nil || got != "fresh" || reads.Load() != 2 {
				t.Fatalf("read after fenced stale flight = %q, %v after %d reads; want fresh after 2", got, err, reads.Load())
			}
		})
	})
}

func TestDevicesListCacheErrorsDoNotPoison(t *testing.T) {
	c := devicelist.New[string](time.Now)
	fail := errors.New("hub unreachable")
	reads := 0
	fetch := func(context.Context) (string, error) {
		reads++
		if reads == 1 {
			return "", fail
		}
		return "recovered", nil
	}
	if _, err := c.Read(t.Context(), fetch); !errors.Is(err, fail) {
		t.Fatalf("first error = %v, want %v", err, fail)
	}
	if got, err := c.Read(t.Context(), fetch); err != nil || got != "recovered" || reads != 2 {
		t.Fatalf("second read = %q, %v after %d reads; want recovered after 2", got, err, reads)
	}
}

func TestDevicesListCacheLegacyModeAndCustomTTL(t *testing.T) {
	now := time.Now()
	c := devicelist.New[string](func() time.Time { return now })
	c.SetEventDriven(false)
	plain := t.Context()
	cached := devicelist.WithCachedDevices(plain)
	value := "first"
	reads := 0
	fetch := func(context.Context) (string, error) {
		reads++
		return value, nil
	}
	if got, err := c.Read(cached, fetch); err != nil || got != "first" || reads != 1 {
		t.Fatalf("warm cached = %q, %v (%d)", got, err, reads)
	}
	value = "second"
	now = now.Add(3*time.Second - time.Millisecond)
	if got, err := c.Read(cached, fetch); err != nil || got != "first" || reads != 1 {
		t.Fatalf("within legacy 3s = %q, %v (%d)", got, err, reads)
	}
	// Plain context reads live in legacy mode and refills the cache.
	if got, err := c.Read(plain, fetch); err != nil || got != "second" || reads != 2 {
		t.Fatalf("legacy plain = %q, %v (%d)", got, err, reads)
	}
	value = "third"
	now = now.Add(3 * time.Second)
	if got, err := c.Read(cached, fetch); err != nil || got != "third" || reads != 3 {
		t.Fatalf("after legacy 3s = %q, %v (%d)", got, err, reads)
	}

	custom := devicelist.NewWithTTL[string](func() time.Time { return now }, 2*time.Second)
	customReads := 0
	cFetch := func(context.Context) (string, error) {
		customReads++
		return "v", nil
	}
	_, _ = custom.Read(plain, cFetch)
	now = now.Add(2 * time.Second)
	_, _ = custom.Read(plain, cFetch)
	if customReads != 2 {
		t.Fatalf("custom TTL reads = %d, want 2", customReads)
	}
}
