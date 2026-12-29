// Package devicelist shares hub inventory reads through an event-invalidated cache with singleflight coalescing.
//
//persona:layer application
package devicelist

import (
	"context"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	// safetyTTL bounds how long an event-invalidated entry stays valid as a backstop
	// if an invalidation signal is ever delayed or absent.
	safetyTTL = 5 * time.Minute
	// legacyTTL preserves the prior 3-second opt-in display cache window (#22242) when
	// connected to an older hub without device-change invalidation events.
	legacyTTL   = 3 * time.Second
	readTimeout = 10 * time.Second
)

// Cache owns the last successful inventory, keeps it valid until invalidated (bounded by a
// safety TTL), and coalesces concurrent cache misses via singleflight.
// A nil or zero cache always reads from the source.
type Cache[T any] struct {
	now func() time.Time

	mu        sync.Mutex
	at        time.Time
	reply     T
	gen       uint64
	started   uint64
	stored    uint64
	ttl       time.Duration
	optInOnly bool
	group     singleflight.Group
}

// New creates an empty event-invalidated cache using the supplied clock.
func New[T any](now func() time.Time) *Cache[T] {
	return &Cache[T]{now: now, ttl: safetyTTL}
}

// NewWithTTL creates an empty cache with a custom TTL (for caches without full event invalidation).
func NewWithTTL[T any](now func() time.Time, ttl time.Duration) *Cache[T] {
	return &Cache[T]{now: now, ttl: ttl}
}

type cachedDevicesKey struct{}

// WithCachedDevices marks a read-only view as eligible for cached inventory even when
// degraded to legacy opt-in mode on an older hub (#22242).
func WithCachedDevices(ctx context.Context) context.Context {
	return context.WithValue(ctx, cachedDevicesKey{}, true)
}

// LiveContext forces a live source read bypassing the cached snapshot and reports
// whether WithCachedDevices was previously set on ctx.
func LiveContext(ctx context.Context) (context.Context, bool) {
	wasCached := ctx.Value(cachedDevicesKey{}) == true
	return context.WithValue(ctx, cachedDevicesKey{}, false), wasCached
}

// Live returns a context whose inventory read bypasses the cached snapshot.
func Live(ctx context.Context) context.Context {
	live, _ := LiveContext(ctx)
	return live
}

// SetEventDriven selects between full event-invalidated caching across steady-state reads
// (on == true, default) and legacy 3-second opt-in caching (on == false) for rolling
// upgrades against older hubs that do not emit fleet.devices_changed.
func (c *Cache[T]) SetEventDriven(on bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if on {
		c.optInOnly = false
		c.ttl = safetyTTL
	} else {
		c.optInOnly = true
		c.ttl = legacyTTL
	}
	c.mu.Unlock()
}

// Invalidate discards the inventory and advances the generation so in-flight reads from
// earlier generations cannot repopulate the cache.
func (c *Cache[T]) Invalidate() {
	if c == nil {
		return
	}
	var zero T
	c.mu.Lock()
	c.reply, c.stored = zero, 0
	c.gen++
	c.mu.Unlock()
}

func (c *Cache[T]) isLiveRead(ctx context.Context) bool {
	mode, hasMode := ctx.Value(cachedDevicesKey{}).(bool)
	if hasMode && !mode {
		return true
	}
	if c != nil {
		c.mu.Lock()
		optIn := c.optInOnly
		c.mu.Unlock()
		if optIn && !(hasMode && mode) {
			return true
		}
	}
	return false
}

// Read returns the cached inventory when valid, coalesces concurrent cache misses via
// generation-keyed singleflight, and performs a live source read when ctx came from LiveContext.
// Live reads also refill the cache if no invalidation occurred while the fetch was in flight.
func (c *Cache[T]) Read(ctx context.Context, fetch func(context.Context) (T, error)) (T, error) {
	reply, err, _ := c.read(ctx, fetch)
	return reply, err
}

// read also reports whether the reply came from a stored snapshot.
func (c *Cache[T]) read(ctx context.Context, fetch func(context.Context) (T, error)) (T, error, bool) {
	if c == nil || c.now == nil {
		reply, err := fetch(ctx)
		return reply, err, false
	}
	var zero T
	mode, hasMode := ctx.Value(cachedDevicesKey{}).(bool)
	forceLive := hasMode && !mode

	c.mu.Lock()
	gen := c.gen
	useCache := !forceLive && (!c.optInOnly || (hasMode && mode))
	if !useCache {
		c.mu.Unlock()
		reply, err := c.refresh(ctx, gen, fetch)
		return reply, err, false
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return zero, err, false
	}
	window := c.ttl
	if window <= 0 {
		window = safetyTTL
	}
	if c.stored != 0 && c.now().Sub(c.at) < window {
		reply := c.reply
		c.mu.Unlock()
		return reply, nil, true
	}

	// Join the flight before a concurrent refresh can store its reply and finish.
	type result struct{ reply T }
	ch := c.group.DoChan(strconv.FormatUint(gen, 10), func() (any, error) {
		// A caller leaving must not cancel the other callers' read (#22242).
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readTimeout)
		defer cancel()
		reply, err := c.refresh(fetchCtx, gen, fetch)
		return result{reply}, err
	})
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return zero, ctx.Err(), false
	case res := <-ch:
		if res.Err != nil {
			return zero, res.Err, false
		}
		return res.Val.(result).reply, nil, false
	}
}

func (c *Cache[T]) refresh(ctx context.Context, gen uint64, fetch func(context.Context) (T, error)) (T, error) {
	c.mu.Lock()
	c.started++
	seq := c.started
	c.mu.Unlock()

	reply, err := fetch(ctx)
	if err != nil {
		return reply, err
	}
	c.mu.Lock()
	// An older read must not undo an invalidation or replace a newer reply (#22242).
	if c.gen == gen && c.stored < seq {
		c.reply, c.at, c.stored = reply, c.now(), seq
	}
	c.mu.Unlock()
	return reply, nil
}
