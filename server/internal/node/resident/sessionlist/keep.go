package sessionlist

import (
	"maps"
	"slices"
	"sync"
)

// Keep is the set of sessions the manager asks to keep in every list. It is connection-local policy, not a property of
// a runtime connection.
type Keep struct {
	mu  sync.RWMutex
	ids map[string]bool
}

// Replace installs the validated keep set and reports whether it changed.
func (k *Keep) Replace(ids map[string]bool) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	changed := k.ids == nil || !maps.Equal(k.ids, ids)
	k.ids = maps.Clone(ids)
	return changed
}

// Has reports whether id is kept.
func (k *Keep) Has(id string) bool {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.ids[id]
}

// Snapshot returns a copy of the keep set. Callers may read the map while the owner replaces it.
func (k *Keep) Snapshot() map[string]bool {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return maps.Clone(k.ids)
}

// IDs returns the deterministic, bounded list of kept session IDs forwarded to runtime companions.
func (k *Keep) IDs(limit int) []string {
	k.mu.RLock()
	defer k.mu.RUnlock()
	if len(k.ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(k.ids))
	for id := range k.ids {
		out = append(out, id)
	}
	slices.Sort(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Outside tracks sessions the current outside-CLAUDE scan listed.
type Outside struct {
	mu  sync.RWMutex
	ids map[string]bool
}

// Replace installs the latest outside-listed set.
func (o *Outside) Replace(ids map[string]bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ids = maps.Clone(ids)
}

// Has reports whether id was listed by the latest scan.
func (o *Outside) Has(id string) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.ids[id]
}
