package wakemarks

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// MergeWakesKey is the persisted setting for PR-merge wake markers.
const MergeWakesKey = "assistant.pr_merge_wakes"

// mergeMarker records that a wake for (TodoID, PRURL, merged) was already persisted.
type mergeMarker struct {
	TodoID     string    `json:"todo_id"`
	PRURL      string    `json:"pr_url"`
	State      string    `json:"state"`
	Generation string    `json:"generation,omitempty"`
	At         time.Time `json:"at"`
}

// Merge is one filtered PR-merge wake batch entry: the primary PR and every merged PR carried by the signal.
type Merge struct {
	todo, prURL, generationKey string
	mergedPRs                  []string
}

// NewMerge builds a Merge projection; mergedPRs are copied by the caller and stored by value.
func NewMerge(todo, prURL, generation string, mergedPRs []string) Merge {
	return Merge{todo: todo, prURL: prURL, generationKey: generation, mergedPRs: mergedPRs}
}

// MergeKey returns the canonical persistence key for (todo, prURL, merged[, generation]).
func MergeKey(todoID, prURL, generation string) string {
	todoID = strings.TrimSpace(todoID)
	norm := taskapp.NormalizePRURL(prURL)
	if todoID == "" || norm == "" {
		return ""
	}
	parts := []string{todoID, norm, "merged"}
	if generation != "" {
		parts = append(parts, generation)
	}
	raw, _ := json.Marshal(parts)
	return string(raw)
}

func (b *Markers) loadMergedLocked(ctx context.Context) error {
	if b.mergeLoaded {
		if b.mergeWakes == nil {
			b.mergeWakes = map[string]mergeMarker{}
		}
		return nil
	}
	if st := b.storeValue(); st != nil {
		loaded := map[string]mergeMarker{}
		if _, err := st.Setting(ctx, MergeWakesKey, &loaded); err != nil {
			return err
		}
		b.mergeWakes = loaded
	} else if b.mergeWakes == nil {
		b.mergeWakes = map[string]mergeMarker{}
	}
	b.mergeLoaded = true
	return nil
}

// MergeRecorded reports whether the exact merge key already has a persisted marker.
func (b *Markers) MergeRecorded(ctx context.Context, key string) (bool, error) {
	if key == "" {
		return false, nil
	}
	b.mergeMu.Lock()
	defer b.mergeMu.Unlock()
	if err := b.loadMergedLocked(ctx); err != nil {
		return false, err
	}
	_, ok := b.mergeWakes[key]
	return ok, nil
}

// RememberMerged persists the filtered batch once. Entries already present are skipped; the store is written at
// most once and a write failure only logs, keeping the in-memory table unchanged.
func (b *Markers) RememberMerged(ctx context.Context, merged []Merge) {
	if len(merged) == 0 {
		return
	}
	b.mergeMu.Lock()
	defer b.mergeMu.Unlock()
	if err := b.loadMergedLocked(ctx); err != nil {
		b.logf("pr_merged: load wake markers: %v", err)
		return
	}
	next := maps.Clone(b.mergeWakes)
	if next == nil {
		next = map[string]mergeMarker{}
	}
	now := time.Now().UTC()
	changed := false
	mark := func(todoID, prURL, generation string) {
		k := MergeKey(todoID, prURL, generation)
		if k == "" {
			return
		}
		if _, ok := next[k]; ok {
			return
		}
		next[k] = mergeMarker{
			TodoID:     todoID,
			PRURL:      taskapp.NormalizePRURL(prURL),
			State:      "merged",
			Generation: generation,
			At:         now,
		}
		changed = true
	}
	for _, g := range merged {
		mark(g.todo, g.prURL, g.generationKey)
		for _, u := range g.mergedPRs {
			mark(g.todo, u, g.generationKey)
		}
	}
	if !changed {
		return
	}
	if st := b.storeValue(); st != nil {
		if err := st.PutSetting(ctx, MergeWakesKey, next); err != nil {
			b.logf("pr_merged: persist wake markers: %v", err)
			return
		}
	}
	b.mergeWakes = next
}

// PruneMerged removes markers whose todo is missing or done. The closed lookup runs once per batch while the marker
// lock is held; the table is replaced only after a successful save.
func (b *Markers) PruneMerged(ctx context.Context, closed func([]string) map[string]bool) {
	b.mergeMu.Lock()
	defer b.mergeMu.Unlock()
	if err := b.loadMergedLocked(ctx); err != nil {
		b.logf("pr_merged: load wake markers for prune: %v", err)
		return
	}
	if len(b.mergeWakes) == 0 {
		return
	}
	ids := make([]string, 0, len(b.mergeWakes))
	seen := map[string]struct{}{}
	for _, m := range b.mergeWakes {
		if _, ok := seen[m.TodoID]; ok {
			continue
		}
		seen[m.TodoID] = struct{}{}
		ids = append(ids, m.TodoID)
	}
	closedIDs := closed(ids)
	if len(closedIDs) == 0 {
		return
	}
	next := maps.Clone(b.mergeWakes)
	changed := false
	for k, m := range b.mergeWakes {
		if closedIDs[m.TodoID] {
			delete(next, k)
			changed = true
		}
	}
	if !changed {
		return
	}
	if st := b.storeValue(); st != nil {
		if err := st.PutSetting(ctx, MergeWakesKey, next); err != nil {
			b.logf("pr_merged: prune wake markers: %v", err)
			return
		}
	}
	b.mergeWakes = next
}
