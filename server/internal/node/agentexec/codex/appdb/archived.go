package appdb

// ArchivedEntry is one cached state database's resolved home and its archived-id
// set. The node owns the cache and symlink canonicalization; this merges the sets
// for every cache entry that resolves to the same real home.
type ArchivedEntry struct {
	realHome string
	archived map[string]bool
}

// NewArchivedEntry builds a merge entry from one cache row.
func NewArchivedEntry(realHome string, archived map[string]bool) ArchivedEntry {
	return ArchivedEntry{realHome: realHome, archived: archived}
}

// MergeArchivedForRealHome returns the archived ids across entries whose real
// home equals realHome. The first matching non-empty set is returned aliased (the
// cache treats these maps as immutable after publication); later matches are
// merged into a fresh copy. It returns nil when no entry matches or all sets are
// empty.
func MergeArchivedForRealHome(realHome string, entries []ArchivedEntry) map[string]bool {
	var merged map[string]bool
	for _, e := range entries {
		if e.realHome != realHome || len(e.archived) == 0 {
			continue
		}
		if merged == nil {
			merged = e.archived
			continue
		}
		cp := make(map[string]bool, len(merged)+len(e.archived))
		for k, v := range merged {
			cp[k] = v
		}
		for k, v := range e.archived {
			cp[k] = v
		}
		merged = cp
	}
	return merged
}

// CachedArchivedIDs prefers an exact home and merges aliases only on a miss.
// The caller holds the cache lock and shares one lazy path resolution across caches.
func CachedArchivedIDs[T any](byHome map[string]*T, home string, real func() string, entry func(*T) ArchivedEntry) map[string]bool {
	if c := byHome[home]; c != nil {
		return entry(c).archived
	}
	if len(byHome) == 0 {
		return nil
	}
	entries := make([]ArchivedEntry, 0, len(byHome))
	for _, c := range byHome {
		if c != nil {
			entries = append(entries, entry(c))
		}
	}
	return MergeArchivedForRealHome(real(), entries)
}
