package kb

import (
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

// NewCacheExpiryTimer schedules a sweep without extending the lifetime of
// the cache or its enclosing engine. The callback must not capture owner.
func NewCacheExpiryTimer[T any](owner *T, delay time.Duration, sweep func(*T)) *time.Timer {
	ref := weak.Make(owner)
	return time.AfterFunc(delay, func() {
		if cache := ref.Value(); cache != nil {
			sweep(cache)
		}
	})
}

// The six local ceilings total 520 MiB. Keep each available to a busy
// layer, but bound their combined charges across all stores and engines.
var processCacheBudget = sync.OnceValue(func() *cacheBudget {
	return newCacheBudget(itemMetaEnvLimit("KB_TOTAL_CACHE_BYTES", 384<<20))
})

const (
	cacheText = iota
	cacheKnown
	cacheDirs
	cacheMeta
	cacheItems
	cacheIndex
	cacheLayers
)

// Reservations belong to a layer across all stores and shards. Only bytes
// above the floors compete. Scale down together for smaller process caps.
func newCacheBudget(limit int64) *cacheBudget {
	b := &cacheBudget{limit: limit}
	defaults := [cacheLayers]int64{findCacheBytes, defaultFindKnownCacheBytes, defaultFindDirsCacheBytes, defaultMetaCacheBytes, defaultItemMetaCacheBytes, defaultEntryIndexCacheBytes}
	const normal = 384 << 20
	for i, n := range defaults {
		b.floor[i] = n / 2 * min(limit, normal) / normal
	}
	return b
}

type cacheBudget struct {
	limit          int64
	used           atomic.Int64
	mu             sync.Mutex
	floor, charged [cacheLayers]int64
}

// This leaf lock protects counters only. Never call a cache or wait for
// eviction here, including when refunding a garbage-collected owner.
func (b *cacheBudget) change(layer int, delta int64) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if delta > 0 {
		free := b.limit - b.used.Load()
		for i, floor := range b.floor {
			if i != layer {
				free -= max(0, floor-b.charged[i])
			}
		}
		delta = min(delta, max(0, free))
	}
	b.charged[layer] += delta
	b.used.Add(delta)
	return delta
}

// One charge per independently locked cache or shard. Only the owner
// changes its charge. No operation takes another cache's lock.
type cacheCharge struct {
	layer  int
	budget *cacheBudget
	held   *atomic.Int64
}

func (c *cacheCharge) reserve(layer int, want int64) int64 {
	c.layer = layer
	return c.resize(want)
}

// resize reserves up to want bytes before publication. The caller evicts
// locally to the grant and returns any rounding remainder before unlocking.
func (c *cacheCharge) resize(want int64) int64 {
	if want < 0 {
		want = 0
	}
	if c.held == nil {
		if want == 0 {
			return 0
		}
		if c.budget == nil {
			c.budget = processCacheBudget()
		}
		c.held = new(atomic.Int64)
		// A short-lived store or engine can disappear with live entries.
		// The cleanup holds only its detached counter and the shared budget.
		b, layer := c.budget, c.layer
		runtime.AddCleanup(c, func(held *atomic.Int64) { b.change(layer, -held.Load()) }, c.held)
	}
	defer runtime.KeepAlive(c)
	old := c.held.Load()
	if want == old {
		return old
	}
	grant := old + c.budget.change(c.layer, want-old)
	c.held.Store(grant)
	return grant
}
