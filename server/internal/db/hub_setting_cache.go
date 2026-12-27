package db

import (
	"bytes"
	"context"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	hubSettingTTL      = 30 * time.Second
	hubSettingTimeout  = 5 * time.Second
	hubSettingCapacity = 256
	hubSettingMaxBytes = 64 << 10
)

type hubSettingCache struct {
	mu      sync.Mutex
	entries map[string]*hubSettingEntry
}

// A missing row has nil raw and a valid expiry. JSON null is a nonempty value.
// Each entry owns its flight so a write can detach even a pending read by
// deleting the entry. Its late result can only update the detached object.
type hubSettingEntry struct {
	flight singleflight.Group
	raw    []byte
	until  time.Time
}

func (c *hubSettingCache) invalidate(keys ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(keys) == 0 {
		clear(c.entries)
	}
	for _, key := range keys {
		delete(c.entries, key)
	}
}

func (c *hubSettingCache) read(ctx context.Context, key string, load func(context.Context, string) ([]byte, error)) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	entry := c.entries[key]
	if entry != nil && time.Now().Before(entry.until) {
		raw := entry.raw
		c.mu.Unlock()
		return bytes.Clone(raw), nil
	}
	if entry == nil || !entry.until.IsZero() {
		if c.entries == nil {
			c.entries = make(map[string]*hubSettingEntry)
		}
		if len(c.entries) >= hubSettingCapacity {
			for k, old := range c.entries {
				if !old.until.IsZero() {
					delete(c.entries, k)
					break
				}
			}
		}
		entry = &hubSettingEntry{}
		c.entries[key] = entry
	}
	result := entry.flight.DoChan(key, func() (any, error) {
		query, cancel := context.WithTimeout(context.WithoutCancel(ctx), hubSettingTimeout)
		defer cancel()
		raw, err := load(query, key)
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.entries[key] == entry {
			// Limit retained data without evicting pending reads.
			if err != nil || len(raw) > hubSettingMaxBytes || len(c.entries) > hubSettingCapacity {
				delete(c.entries, key)
			} else {
				entry.raw, entry.until = raw, time.Now().Add(hubSettingTTL)
			}
		}
		return raw, err
	})
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-result:
		if r.Err != nil {
			return nil, r.Err
		}
		return bytes.Clone(r.Val.([]byte)), nil
	}
}
