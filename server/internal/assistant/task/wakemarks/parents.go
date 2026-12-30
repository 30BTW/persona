package wakemarks

import (
	"context"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// ParentWakesKey is the persisted setting for parent-closeout wake markers.
const ParentWakesKey = "assistant.parent_closeout_wakes"

// parentMarker records the child-outcome set a parent closeout wake was sent for.
type parentMarker struct {
	Key    string    `json:"key"`
	Target string    `json:"target,omitempty"`
	At     time.Time `json:"at"`
}

func (b *Markers) loadParentsLocked(ctx context.Context) error {
	if !b.parentLoaded {
		if st := b.storeValue(); st != nil {
			loaded := map[string]parentMarker{}
			if _, err := st.Setting(ctx, ParentWakesKey, &loaded); err != nil {
				return err
			}
			b.parentWakes = loaded
		}
		b.parentLoaded = true
	}
	if b.parentWakes == nil {
		b.parentWakes = map[string]parentMarker{}
	}
	return nil
}

func (b *Markers) ParentRecorded(ctx context.Context, id, key string) (bool, error) {
	b.parentMu.Lock()
	defer b.parentMu.Unlock()
	if err := b.loadParentsLocked(ctx); err != nil {
		return false, err
	}
	m, ok := b.parentWakes[id]
	return ok && m.Key == key, nil
}

// RememberParents persists changed parent markers in one write.
func (b *Markers) RememberParents(ctx context.Context, wakes []Delivered) {
	if len(wakes) == 0 {
		return
	}
	b.parentMu.Lock()
	defer b.parentMu.Unlock()
	if err := b.loadParentsLocked(ctx); err != nil {
		b.logf("parent_closeout: load wake markers: %v", err)
		return
	}
	next, now, changed := maps.Clone(b.parentWakes), time.Now().UTC(), false
	for _, g := range wakes {
		if cur, ok := next[g.todo]; !ok || cur.Key != g.key {
			next[g.todo] = parentMarker{Key: g.key, Target: g.to, At: now}
			changed = true
		}
	}
	if !changed {
		return
	}
	if st := b.storeValue(); st != nil {
		if err := st.PutSetting(ctx, ParentWakesKey, next); err != nil {
			b.logf("parent_closeout: persist wake markers: %v", err)
			return
		}
	}
	b.parentWakes = next
}

// ResetParents removes the parent and child ids computed by the root after the pending/sent signals were cleared.
func (b *Markers) ResetParents(ctx context.Context, id string, ids []string) {
	b.parentMu.Lock()
	defer b.parentMu.Unlock()
	if err := b.loadParentsLocked(ctx); err != nil {
		b.logf("parent_closeout: load wake markers for reset (%s): %v", id, err)
		return
	}
	next, changed := taskapp.DeleteKeysCopy(b.parentWakes, ids)
	if !changed {
		return
	}
	st := b.storeValue()
	if st == nil {
		b.parentWakes = next
		return
	}
	if err := st.PutSetting(ctx, ParentWakesKey, next); err != nil {
		b.logf("parent_closeout: clear wake marker for %s: %v", id, err)
		return
	}
	b.parentWakes = next
}

// PruneParents removes markers for closed or missing parents via one batched closed lookup while the marker lock
// is held.
func (b *Markers) PruneParents(ctx context.Context, closed func([]string) map[string]bool) {
	b.parentMu.Lock()
	defer b.parentMu.Unlock()
	if err := b.loadParentsLocked(ctx); err != nil || len(b.parentWakes) == 0 {
		if err != nil {
			b.logf("parent_closeout: load wake markers for prune: %v", err)
		}
		return
	}
	ids := make([]string, 0, len(b.parentWakes))
	for id := range b.parentWakes {
		ids = append(ids, id)
	}
	closedIDs := closed(ids)
	if len(closedIDs) == 0 {
		return
	}
	var remove []string
	for id := range b.parentWakes {
		if closedIDs[id] {
			remove = append(remove, id)
		}
	}
	next, changed := taskapp.DeleteKeysCopy(b.parentWakes, remove)
	if !changed {
		return
	}
	if st := b.storeValue(); st != nil {
		if err := st.PutSetting(ctx, ParentWakesKey, next); err != nil {
			b.logf("parent_closeout: prune wake markers: %v", err)
			return
		}
	}
	b.parentWakes = next
}
