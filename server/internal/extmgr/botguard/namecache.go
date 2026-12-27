package botguard

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
)

const (
	// NamesCap bounds the positive Contact API display-name cache in memory.
	NamesCap = 500
	// NameMissesCap bounds the negative cache for definitive Contact API errors.
	NameMissesCap = 500
	// NameMissTTL is how long a definitive Contact API error suppresses repeat lookups before re-probing.
	NameMissTTL = 10 * time.Minute
)

// UserNameReader resolves a user's display name from the Contact API.
type UserNameReader interface {
	UserName(ctx context.Context, openID string) (string, error)
}

// IsDefinitiveContactError reports Contact API errors that will not succeed on an immediate retry
// for the same open_id: cross-app open_id (99992361), user outside app contact visibility scope
// (41050), no such user (41012), or invalid parameter (40001). Rate limits, timeouts, network
// failures and 5xx errors return false.
func IsDefinitiveContactError(err error) bool {
	switch botcard.ErrorCode(err) {
	case 99992361, 41050, 41012, 40001:
		return true
	}
	return false
}

// NameCache caches resolved Contact display names in a bounded FIFO map and suppresses repeat
// lookups for definitive Contact errors in a bounded short-TTL negative cache. Transient errors
// are never cached so lookups recover automatically. Its zero value is ready to use.
type NameCache struct {
	mu     sync.Mutex
	names  map[string]string
	order  []string
	misses map[string]time.Time
}

// Resolve returns the cached or freshly resolved display name for openID, calling fallback when
// openID cannot be resolved. Fallback values are never stored in the positive cache so language or
// owner-name changes take effect immediately.
func (c *NameCache) Resolve(ctx context.Context, client UserNameReader, openID string, now func() time.Time, fallback func() string) string {
	if openID == "" || client == nil {
		return fallback()
	}
	clock := now
	if clock == nil {
		clock = time.Now
	}

	c.mu.Lock()
	if n, ok := c.names[openID]; ok {
		c.mu.Unlock()
		return n
	}
	ts := clock()
	if exp, ok := c.misses[openID]; ok {
		if ts.Before(exp) {
			c.mu.Unlock()
			return fallback()
		}
		delete(c.misses, openID)
	}
	c.mu.Unlock()

	name, err := client.UserName(ctx, openID)
	name = strings.TrimSpace(name)
	if err != nil || name == "" {
		if err != nil && IsDefinitiveContactError(err) {
			c.mu.Lock()
			if _, ok := c.names[openID]; !ok {
				c.recordMissLocked(openID, clock())
			}
			c.mu.Unlock()
		}
		return fallback()
	}
	c.mu.Lock()
	c.rememberLocked(openID, name)
	c.mu.Unlock()
	return name
}

func (c *NameCache) rememberLocked(openID, name string) {
	delete(c.misses, openID)
	if c.names == nil {
		c.names = map[string]string{}
	}
	if _, exists := c.names[openID]; !exists {
		c.order = append(c.order, openID)
		for len(c.order) > NamesCap {
			evict := c.order[0]
			c.order[0] = ""
			c.order = c.order[1:]
			delete(c.names, evict)
		}
	}
	c.names[openID] = name
}

func (c *NameCache) recordMissLocked(openID string, now time.Time) {
	if c.misses == nil {
		c.misses = map[string]time.Time{}
	}
	if _, exists := c.misses[openID]; !exists && len(c.misses) >= NameMissesCap {
		for k, exp := range c.misses {
			if !now.Before(exp) {
				delete(c.misses, k)
			}
		}
		if len(c.misses) >= NameMissesCap {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, exp := range c.misses {
				if first || exp.Before(oldestExp) {
					oldestKey, oldestExp, first = k, exp, false
				}
			}
			if !first {
				delete(c.misses, oldestKey)
			}
		}
	}
	c.misses[openID] = now.Add(NameMissTTL)
}
