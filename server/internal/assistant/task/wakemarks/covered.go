package wakemarks

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
)

// CoveredByWakesKey is the persisted setting for covered-by look-back markers.
const CoveredByWakesKey = "assistant.covered_by_wakes"

func (b *Markers) loadCoveredLocked(ctx context.Context) (map[string]db.CoveredByWakeMarker, error) {
	if b.coveredWakes == nil {
		b.coveredWakes = map[string]db.CoveredByWakeMarker{}
	}
	if b.coveredLoaded {
		return b.coveredWakes, nil
	}
	if st := b.storeValue(); st != nil {
		var loaded map[string]db.CoveredByWakeMarker
		if _, err := st.Setting(ctx, CoveredByWakesKey, &loaded); err != nil {
			return nil, err
		}
		if loaded != nil {
			b.coveredWakes = loaded
		}
	}
	b.coveredLoaded = true
	return b.coveredWakes, nil
}

// CoveredRecorded reports whether the episode key already has a look-back marker.
func (b *Markers) CoveredRecorded(ctx context.Context, key string) (bool, error) {
	b.coveredMu.Lock()
	defer b.coveredMu.Unlock()
	m, err := b.loadCoveredLocked(ctx)
	if err != nil {
		return false, err
	}
	_, ok := m[key]
	return ok, nil
}

// RememberCovered stores the marker in memory before persisting it; a failed write returns the error but keeps the
// in-memory marker, matching the previous write-before-publish behavior.
func (b *Markers) RememberCovered(ctx context.Context, marker db.CoveredByWakeMarker) error {
	b.coveredMu.Lock()
	defer b.coveredMu.Unlock()
	m, err := b.loadCoveredLocked(ctx)
	if err != nil {
		return err
	}
	m[marker.Key] = marker
	if st := b.storeValue(); st != nil {
		return st.PutSetting(ctx, CoveredByWakesKey, m)
	}
	return nil
}
