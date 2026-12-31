package local

import (
	"sync"
	"time"
)

// SessionDirectoryCacheTTL bounds how long a resolved session directory stays
// fresh. Offline transcripts and live sessions are listed every second, often
// sharing a cwd, so successful and failed lookups are cached.
const SessionDirectoryCacheTTL = 30 * time.Second

const sessionDirectoryCacheLimit = 512

type sessionDirectoryEntry struct {
	cwd string
	at  time.Time
}

// SessionDirectoryCache holds the node's recent session-directory identities.
// The node owns path policy and filesystem resolution; this owner owns the
// bounded, TTL-bounded map and its eviction.
type SessionDirectoryCache struct {
	mu      sync.Mutex
	entries map[string]sessionDirectoryEntry
	now     func() time.Time
}

func (c *SessionDirectoryCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// NewSessionDirectoryCache builds an empty cache.
func NewSessionDirectoryCache() *SessionDirectoryCache {
	return &SessionDirectoryCache{}
}

// Resolve returns a still-fresh cached answer for path, including an empty
// one; otherwise it runs resolve while holding the cache lock (the node
// resolves symlinks and stats the directory) and records the result. Holding
// the lock across the filesystem lookup preserves the node's serialized
// session-directory resolution and the atomic bounded-map replacement.
func (c *SessionDirectoryCache) Resolve(path string, resolve func() string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[path]; ok && c.clock().Sub(entry.at) < SessionDirectoryCacheTTL {
		return entry.cwd
	}
	cwd := resolve()
	if c.entries == nil || len(c.entries) >= sessionDirectoryCacheLimit {
		c.entries = map[string]sessionDirectoryEntry{}
	}
	c.entries[path] = sessionDirectoryEntry{cwd: cwd, at: c.clock()}
	return cwd
}

// Get returns a still-fresh cached answer for path, including an empty one.
func (c *SessionDirectoryCache) Get(path string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[path]; ok && c.clock().Sub(entry.at) < SessionDirectoryCacheTTL {
		return entry.cwd, true
	}
	return "", false
}

// Put records the resolved answer for path. The catalog is bounded; old entries
// are discarded when a long-lived node visits more paths than the recent
// inventory holds.
func (c *SessionDirectoryCache) Put(path, cwd string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) >= sessionDirectoryCacheLimit {
		c.entries = map[string]sessionDirectoryEntry{}
	}
	c.entries[path] = sessionDirectoryEntry{cwd: cwd, at: c.clock()}
}

// Cached returns the last answer for path however old, without reading the
// filesystem: "" when nothing was cached (#29180, personal_folders.go).
func (c *SessionDirectoryCache) Cached(path string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries[path].cwd
}
