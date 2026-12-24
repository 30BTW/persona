package kb

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// chatFactsIndexMax bounds the scalar chat facts index. One entry is a few hundred bytes, so the bound is far above any
// archive measured so far while still capping memory; past it new chats are read without being kept (admit-until-full).
const chatFactsIndexMax = 1 << 18

// sourceCatalogTTL is how long a source catalog built at one MutationVersion is used without re-checking the chat
// files. In-process writes bump MutationVersion and drop it at once; a file changed by another process or a writer
// that does not notify is seen within this window, as with the extension read cache.
const sourceCatalogTTL = 5 * time.Second

// chatFactsIndex keeps the scalar facts of every chat by meta.json stamp, apart from the byte-bounded metaCache. A
// scan of every chat (allChatSourceFacts) is larger than any LRU budget can promise, so reading it through metaCache
// evicted every entry on each scan and decoded every meta.json again (#39854's 32 MiB cap). The index holds only
// scalars, is checked with one stat per chat, and never inserts into or evicts from metaCache.
type chatFactsIndex struct {
	mu      sync.Mutex
	entries map[string]chatFactsEntry
	// misses counts the facts decoded from a file (tests).
	misses atomic.Int64
}

type chatFactsEntry struct {
	stamp metaStamp
	facts chatFacts
}

func (x *chatFactsIndex) get(p string, st metaStamp) (chatFacts, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	e, ok := x.entries[p]
	if !ok || e.stamp != st {
		return chatFacts{}, false
	}
	return e.facts, true
}

func (x *chatFactsIndex) put(p string, st metaStamp, facts chatFacts) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.entries == nil {
		x.entries = map[string]chatFactsEntry{}
	}
	if _, ok := x.entries[p]; !ok && len(x.entries) >= chatFactsIndexMax {
		return
	}
	x.entries[p] = chatFactsEntry{stamp: st, facts: facts}
}

func (x *chatFactsIndex) drop(p string) {
	x.mu.Lock()
	delete(x.entries, p)
	x.mu.Unlock()
}

func (x *chatFactsIndex) size() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.entries)
}

// retain drops the entries of chats no longer on disk (keep holds the meta.json paths of every current chat), so a
// chat directory removed outside forget does not hold index capacity until restart.
func (x *chatFactsIndex) retain(keep map[string]struct{}) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.entries) <= len(keep) {
		return
	}
	for p := range x.entries {
		if _, ok := keep[p]; !ok {
			delete(x.entries, p)
		}
	}
}

// sourceCatalogCache keeps the last source catalog (Engine.sourceCatalog) across calls: before it, every kb.get of a
// project with a linked URL scanned every chat. The map is shared and must never be changed by a reader.
type sourceCatalogCache struct {
	mu      sync.Mutex
	version uint64
	built   time.Time
	catalog map[string]kbwire.ProjectSource
	// builds counts catalog rebuilds; now replaces the clock (tests).
	builds atomic.Int64
	now    func() time.Time
}

// sourceCatalog returns the cached catalog while MutationVersion is unchanged and it is younger than
// sourceCatalogTTL, and builds a new one otherwise or when fresh is set. Concurrent callers on a stale entry share
// one build.
func (s *Store) sourceCatalog(build func() map[string]kbwire.ProjectSource, fresh bool) map[string]kbwire.ProjectSource {
	c := &s.sources
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	at, version := now(), s.MutationVersion()
	if !fresh && c.catalog != nil && c.version == version && !at.Before(c.built) && at.Sub(c.built) < sourceCatalogTTL {
		return c.catalog
	}
	c.builds.Add(1)
	catalog := build()
	// A write during the build may not be in it: keep it under the version read before the build, so the next call
	// after that write sees a newer version and builds again.
	c.catalog, c.version, c.built = catalog, version, at
	return catalog
}
