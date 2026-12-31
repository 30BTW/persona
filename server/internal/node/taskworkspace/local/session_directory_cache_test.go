package local

import (
	"strconv"
	"testing"
	"time"
)

// TestSessionDirectoryCacheTTLReResolution migrates the TTL expiry behavior
// previously asserted by the node-root white-box test that reached into the
// cache's private map. The owner owns the clock and eviction policy.
func TestSessionDirectoryCacheTTLReResolution(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	c := NewSessionDirectoryCache()
	c.now = func() time.Time { return now }

	calls := 0
	resolve := func() string {
		calls++
		if calls == 1 {
			return "/real/first"
		}
		return "/real/second"
	}

	if got := c.Resolve("/alias", resolve); got != "/real/first" || calls != 1 {
		t.Fatalf("first resolve = %q calls=%d", got, calls)
	}
	if got, ok := c.Get("/alias"); !ok || got != "/real/first" {
		t.Fatalf("Get fresh entry = %q ok=%v", got, ok)
	}

	// Inside the TTL the cached answer wins without running resolve.
	now = now.Add(SessionDirectoryCacheTTL - time.Second)
	if got := c.Resolve("/alias", resolve); got != "/real/first" || calls != 1 {
		t.Fatalf("fresh cache was re-resolved: %q calls=%d", got, calls)
	}

	// Once expired the answer is re-resolved and replaced.
	now = now.Add(2 * time.Second)
	if got := c.Resolve("/alias", resolve); got != "/real/second" || calls != 2 {
		t.Fatalf("expired resolve = %q calls=%d", got, calls)
	}

	// Cached returns the last answer however old, without touching the resolver.
	now = now.Add(time.Hour)
	if got := c.Cached("/alias"); got != "/real/second" {
		t.Fatalf("Cached = %q, want last answer", got)
	}
	if _, ok := c.Get("/alias"); ok {
		t.Fatal("expired entry must not be reported fresh by Get")
	}
	if got := c.Cached("/missing"); got != "" {
		t.Fatalf("Cached missing = %q, want empty", got)
	}
}

func TestSessionDirectoryCachePutAndEmptyAnswer(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	c := NewSessionDirectoryCache()
	c.now = func() time.Time { return now }

	c.Put("/a", "/real/a")
	if got, ok := c.Get("/a"); !ok || got != "/real/a" {
		t.Fatalf("Put/Get = %q ok=%v", got, ok)
	}
	// Failed lookups (empty answer) are cached too, so a second inventory does
	// not stat a missing directory again while the entry is fresh.
	calls := 0
	if got := c.Resolve("/missing", func() string { calls++; return "" }); got != "" || calls != 1 {
		t.Fatalf("failed resolve = %q calls=%d", got, calls)
	}
	if got := c.Resolve("/missing", func() string { calls++; return "" }); got != "" || calls != 1 {
		t.Fatalf("failed lookup was not cached: calls=%d", calls)
	}
}

// TestSessionDirectoryCacheBoundedReplacement verifies the cache resets its
// map once the bounded inventory is full, keeping the long-lived node memory
// capped at sessionDirectoryCacheLimit entries.
func TestSessionDirectoryCacheBoundedReplacement(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	c := NewSessionDirectoryCache()
	c.now = func() time.Time { return now }

	for i := range sessionDirectoryCacheLimit {
		c.Put(strconv.Itoa(i), "/real")
	}
	if len(c.entries) != sessionDirectoryCacheLimit {
		t.Fatalf("entries = %d, want %d", len(c.entries), sessionDirectoryCacheLimit)
	}
	c.Put("overflow", "/real-overflow")
	if len(c.entries) != 1 {
		t.Fatalf("full cache was not replaced: %d entries", len(c.entries))
	}
	if got := c.Cached("overflow"); got != "/real-overflow" {
		t.Fatalf("new entry missing after replacement: %q", got)
	}
}
