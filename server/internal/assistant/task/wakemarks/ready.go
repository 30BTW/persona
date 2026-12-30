package wakemarks

import (
	"context"
	"maps"
	"time"
)

// ReadyWakesKey is the persisted setting for after-ready wake markers.
const ReadyWakesKey = "assistant.todo_ready_wakes"

// readyMarker records the prerequisite set a dependent todo was already woken for.
type readyMarker struct {
	Key    string    `json:"key"`
	Target string    `json:"target,omitempty"`
	At     time.Time `json:"at"`
}

// Delivered is one delivered or durably queued ready signal projected by the root. Its fields stay private; the
// root constructs it with NewDelivered.
type Delivered struct {
	todo, key, to string
}

// NewDelivered builds a Delivered projection.
func NewDelivered(todo, key, to string) Delivered {
	return Delivered{todo: todo, key: key, to: to}
}

func (b *Markers) loadReadyLocked(ctx context.Context) error {
	if st := b.storeValue(); !b.readyLoaded && st != nil {
		loaded := map[string]readyMarker{}
		if _, err := st.Setting(ctx, ReadyWakesKey, &loaded); err != nil {
			return err
		}
		b.readyWakes = loaded
	}
	if b.readyWakes == nil {
		b.readyWakes = map[string]readyMarker{}
	}
	b.readyLoaded = true
	return nil
}

func (b *Markers) saveReadyLocked(ctx context.Context, next map[string]readyMarker) {
	if st := b.storeValue(); st != nil {
		if err := st.PutSetting(ctx, ReadyWakesKey, next); err != nil {
			b.logf("todo_ready: persist wake markers: %v", err)
			return
		}
	}
	b.readyWakes = next
}

// ReadyRecorded reports whether id already has a marker for key.
func (b *Markers) ReadyRecorded(ctx context.Context, id, key string) (bool, error) {
	b.readyMu.Lock()
	defer b.readyMu.Unlock()
	if err := b.loadReadyLocked(ctx); err != nil {
		return false, err
	}
	m, ok := b.readyWakes[id]
	return ok && m.Key == key, nil
}

// RememberReady stores markers for the given delivered items in one write, lazily cloning the table only when an
// entry changes.
func (b *Markers) RememberReady(ctx context.Context, list []Delivered) {
	if len(list) == 0 {
		return
	}
	b.readyMu.Lock()
	defer b.readyMu.Unlock()
	if err := b.loadReadyLocked(ctx); err != nil {
		b.logf("todo_ready: load wake markers: %v", err)
		return
	}
	var next map[string]readyMarker
	now := time.Now().UTC()
	for _, d := range list {
		if b.readyWakes[d.todo].Key == d.key {
			continue
		}
		if next == nil {
			next = maps.Clone(b.readyWakes)
		}
		next[d.todo] = readyMarker{Key: d.key, Target: d.to, At: now}
	}
	if next != nil {
		b.saveReadyLocked(ctx, next)
	}
}

// ResetReady removes one todo's marker. An absent entry writes nothing; a failed load logs and leaves the table.
func (b *Markers) ResetReady(ctx context.Context, id string) {
	b.readyMu.Lock()
	defer b.readyMu.Unlock()
	if err := b.loadReadyLocked(ctx); err != nil {
		b.logf("todo_ready: load wake markers for reset (%s): %v", id, err)
		return
	}
	if _, ok := b.readyWakes[id]; !ok {
		return
	}
	next := maps.Clone(b.readyWakes)
	delete(next, id)
	b.saveReadyLocked(ctx, next)
}

// PruneReady removes markers for closed or missing todos via one batched closed lookup while the marker lock is
// held.
func (b *Markers) PruneReady(ctx context.Context, closed func([]string) map[string]bool) {
	b.readyMu.Lock()
	defer b.readyMu.Unlock()
	if err := b.loadReadyLocked(ctx); err != nil {
		b.logf("todo_ready: load wake markers for prune: %v", err)
		return
	}
	if len(b.readyWakes) == 0 {
		return
	}
	ids := make([]string, 0, len(b.readyWakes))
	for id := range b.readyWakes {
		ids = append(ids, id)
	}
	closedIDs := closed(ids)
	if len(closedIDs) == 0 {
		return
	}
	var next map[string]readyMarker
	for id := range b.readyWakes {
		if !closedIDs[id] {
			continue
		}
		if next == nil {
			next = maps.Clone(b.readyWakes)
		}
		delete(next, id)
	}
	if next != nil {
		b.saveReadyLocked(ctx, next)
	}
}
