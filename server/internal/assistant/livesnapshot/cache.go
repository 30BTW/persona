package livesnapshot

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Reading is one read of the sources as published. Its snapshot is never changed afterwards.
type Reading struct {
	snap *prompts.Snapshot
	at   time.Time
	took time.Duration
	// usage: the merged usage accounts read with snap (usageKnown: there is a fleet to ask), turned into the model
	// allowance line at each message's own time (quota.go), so its countdowns are never as old as the read.
	usage      []proto.UsageAccount
	usageKnown bool
}

// Snapshot is nil before the first read and after Reset.
func (r Reading) Snapshot() *prompts.Snapshot { return r.snap }

// At is when it was read; zero once Stale.
func (r Reading) At() time.Time { return r.at }

// Took is how long the read took.
func (r Reading) Took() time.Duration { return r.took }

// Usage is the usage accounts read with it, and whether there was a fleet to ask.
func (r Reading) Usage() ([]proto.UsageAccount, bool) { return r.usage, r.usageKnown }

// Cache is the last live context snapshot taken and the read under way. The caller reads the sources; the cache
// decides when a read is due and lets only one run. The zero value is ready to use.
type Cache struct {
	mu       sync.Mutex
	last     Reading
	snapping chan struct{} // closed when the snapshot being taken is in

	digesting atomic.Bool // Digest's read is still running
}

// Read is the last reading.
func (c *Cache) Read() Reading {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

// Refresh is the last reading and, when it is missing or fresh old at now, the channel that closes once the next one
// is in. start: no read was under way, so the caller runs it, hands it to Publish and closes the channel.
func (c *Cache) Refresh(now time.Time, fresh time.Duration) (last Reading, in chan struct{}, start bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last.snap != nil && now.Sub(c.last.at) < fresh {
		return c.last, nil, false
	}
	if c.snapping == nil {
		c.snapping, start = make(chan struct{}), true
	}
	return c.last, c.snapping, start
}

// Publish stores a completed read; the caller then closes the channel Refresh gave it.
func (c *Cache) Publish(snap *prompts.Snapshot, usage []proto.UsageAccount, usageKnown bool, took time.Duration, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last = Reading{snap: snap, at: at, took: took, usage: usage, usageKnown: usageKnown}
	c.snapping = nil
}

// Stale makes the next message take a new read.
func (c *Cache) Stale() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last.at = time.Time{}
}

// Old makes a reading younger than fresh exactly that old, so the next message takes a new read but may still go with
// this one.
func (c *Cache) Old(now time.Time, fresh time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old := now.Add(-fresh); c.last.at.After(old) {
		c.last.at = old
	}
}

// Reset drops the snapshot.
func (c *Cache) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last.snap, c.last.at = nil, time.Time{}
}

// InFlight is the channel of the read under way, nil when none is.
func (c *Cache) InFlight() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapping
}
