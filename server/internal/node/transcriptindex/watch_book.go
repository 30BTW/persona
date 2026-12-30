// WatchBook owns active and waiting transcript watches and the shared pump state.
//
//persona:layer library
package transcriptindex

import (
	"maps"
	"slices"
	"sync"
)

// WatchBook is the node process's mutable watch registry. Its zero value is ready to use.
type WatchBook[W comparable] struct {
	mu      sync.Mutex
	active  map[string]W
	waiting map[string]W
	pumping bool
}

// Active returns the watch for id and whether it exists.
func (b *WatchBook[W]) Active(id string) (W, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	w, ok := b.active[id]
	return w, ok
}

// ActiveValue returns the watch for id or its zero value.
func (b *WatchBook[W]) ActiveValue(id string) W {
	w, _ := b.Active(id)
	return w
}

// Waiting returns the pending watch for id and whether it exists.
func (b *WatchBook[W]) Waiting(id string) (W, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	w, ok := b.waiting[id]
	return w, ok
}

// WaitingValue returns the pending watch for id or its zero value.
func (b *WatchBook[W]) WaitingValue(id string) W {
	w, _ := b.Waiting(id)
	return w
}

// HasActiveOrWaiting reports whether id already has an active or pending watch.
func (b *WatchBook[W]) HasActiveOrWaiting(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	var zero W
	_, active := b.active[id]
	w, waiting := b.waiting[id]
	return active || (waiting && w != zero)
}

// ActiveMatchesOrWaiting reports whether watch is the active watch for id, or the pending watch when no active watch exists.
func (b *WatchBook[W]) ActiveMatchesOrWaiting(id string, watch W) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	var zero W
	if current, ok := b.active[id]; ok && current != zero {
		return current == watch
	}
	current, ok := b.waiting[id]
	return ok && current == watch
}

// SetActive stores an active watch.
func (b *WatchBook[W]) SetActive(id string, watch W) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active == nil {
		b.active = map[string]W{}
	}
	b.active[id] = watch
}

// SetWaiting stores a pending watch.
func (b *WatchBook[W]) SetWaiting(id string, watch W) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.waiting == nil {
		b.waiting = map[string]W{}
	}
	b.waiting[id] = watch
}

// DeleteWaitingIf removes a pending watch only when it is still watch.
func (b *WatchBook[W]) DeleteWaitingIf(id string, watch W) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if current, ok := b.waiting[id]; ok && current == watch {
		delete(b.waiting, id)
	}
}

// Remove deletes both active and pending watches for id and returns the removed values.
func (b *WatchBook[W]) Remove(id string) (active W, waiting W) {
	b.mu.Lock()
	defer b.mu.Unlock()
	active = b.active[id]
	waiting = b.waiting[id]
	delete(b.active, id)
	delete(b.waiting, id)
	return active, waiting
}

// DeleteActiveIf removes an active watch only when it is still watch.
func (b *WatchBook[W]) DeleteActiveIf(id string, watch W) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if current, ok := b.active[id]; ok && current == watch {
		delete(b.active, id)
	}
}

// ActiveSnapshot returns a copy of the active watch map.
func (b *WatchBook[W]) ActiveSnapshot() map[string]W {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.active)
}

// ActiveLen returns the number of active watches.
func (b *WatchBook[W]) ActiveLen() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.active)
}

// WaitingLen returns the number of pending watches.
func (b *WatchBook[W]) WaitingLen() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.waiting)
}

// StartPump marks the shared pump running. It reports whether this call started it.
func (b *WatchBook[W]) StartPump() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pumping {
		return false
	}
	b.pumping = true
	return true
}

// PumpSnapshot returns all active watches and stops the pump when the registry is empty.
func (b *WatchBook[W]) PumpSnapshot() ([]W, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.active) == 0 {
		b.pumping = false
		return nil, false
	}
	return slices.Collect(maps.Values(b.active)), true
}

// ReplaceActive installs a complete active-watch set, copying the map.
func (b *WatchBook[W]) ReplaceActive(watches map[string]W) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active = maps.Clone(watches)
}

// ReplaceWaiting installs a complete pending-watch set, copying the map.
func (b *WatchBook[W]) ReplaceWaiting(watches map[string]W) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.waiting = maps.Clone(watches)
}
