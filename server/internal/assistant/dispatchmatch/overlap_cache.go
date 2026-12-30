package dispatchmatch

import (
	"slices"
	"sync"
	"time"

	wire "github.com/nwverse/persona/server/internal/assistantwire"
)

// overlapCacheTTL bounds how long a published overlap snapshot stays readable. The version basis in OverlapCache
// is checked before the TTL.
const overlapCacheTTL = 2 * time.Minute

type overlapEntry struct {
	version  uint64
	overlaps []wire.PlanTaskOverlap
	at       time.Time
}

// OverlapCache owns the published suspected-overlap snapshots and their todo-version basis. It has its own lock;
// it never takes the task container lock.
type OverlapCache struct {
	mu      sync.Mutex
	version uint64
	entries map[string]overlapEntry
	refresh map[string]uint64
}

// NewOverlapCache creates an empty overlap cache with no version basis.
func NewOverlapCache() OverlapCache {
	return OverlapCache{entries: map[string]overlapEntry{}, refresh: map[string]uint64{}}
}

// TodoChanged advances the todo version basis after to-dos or agent links mutate.
func (c *OverlapCache) TodoChanged() uint64 {
	c.mu.Lock()
	c.version++
	v := c.version
	c.mu.Unlock()
	return v
}

// Basis returns the current todo version basis.
func (c *OverlapCache) Basis() uint64 {
	c.mu.Lock()
	v := c.version
	c.mu.Unlock()
	return v
}

// Publish stores the overlaps under the given version basis. Empty lists remove the entry; the returned bool is
// the same content-change signal the old cache returned. Publication deliberately performs no version gate: stale
// results are stored but stay unreadable until the basis matches.
func (c *OverlapCache) Publish(planID string, version uint64, overlaps []wire.PlanTaskOverlap) bool {
	if planID == "" {
		return false
	}
	cloned := SortedOverlaps(slices.Clone(overlaps))
	c.mu.Lock()
	defer c.mu.Unlock()
	prev, had := c.entries[planID]
	changed := !had || !slices.Equal(prev.overlaps, cloned)
	if len(cloned) == 0 {
		delete(c.entries, planID)
		return had && len(prev.overlaps) > 0
	}
	c.entries[planID] = overlapEntry{
		version:  version,
		overlaps: cloned,
		at:       time.Now(),
	}
	return changed
}

// Forget removes one plan's cached overlaps.
func (c *OverlapCache) Forget(planID string) {
	if planID == "" {
		return
	}
	c.mu.Lock()
	delete(c.entries, planID)
	c.mu.Unlock()
}

// Cached returns a copy of the overlaps only when the entry still matches the current basis and is within the TTL.
func (c *OverlapCache) Cached(planID string) []wire.PlanTaskOverlap {
	if planID == "" {
		return nil
	}
	c.mu.Lock()
	ver := c.version
	entry, ok := c.entries[planID]
	c.mu.Unlock()
	if !ok || entry.version != ver || time.Since(entry.at) > overlapCacheTTL {
		return nil
	}
	return slices.Clone(entry.overlaps)
}

// ClaimRefresh registers a background refresh for the current basis. A conversation already registered at the
// same basis gets (current, false); otherwise it is registered and the caller gets (current, true).
func (c *OverlapCache) ClaimRefresh(conversation string) (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ver := c.version
	if last, ok := c.refresh[conversation]; ok && last == ver {
		return ver, false
	}
	c.refresh[conversation] = ver
	return ver, true
}
