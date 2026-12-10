package uiplacementsadapt

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

type storedLayout struct {
	Owner     settingshape.Preserving[assistantwire.UIPlacementOwnerRef] `json:"owner"`
	Revision  assistantwire.UIPlacementRevision                          `json:"revision"`
	Baseline  []settingshape.Preserving[storedBucket]                    `json:"baseline"`
	Overrides []settingshape.Preserving[storedBucket]                    `json:"overrides"`
}

type storedBucket struct {
	Scope    assistantwire.UIPlacementScope         `json:"scope"`
	RegionID assistantwire.UIPlacementRegionID      `json:"region_id"`
	Entries  []settingshape.Preserving[storedEntry] `json:"entries,omitempty"`
	Order    []assistantwire.UIPlacementID          `json:"order,omitempty"`
	Limit    *int                                   `json:"limit,omitempty"`
	Variant  assistantwire.UIPlacementVariantID     `json:"variant,omitempty"`
}

type storedEntry struct {
	ID         assistantwire.UIPlacementID                                `json:"id"`
	Binding    *settingshape.Preserving[assistantwire.UIPlacementBinding] `json:"binding,omitempty"`
	Visibility assistantwire.UIPlacementVisibility                        `json:"visibility,omitempty"`
}

func (r storedLayout) wire() assistantwire.UIPlacementLayout {
	return assistantwire.UIPlacementLayout{
		Owner: r.Owner.Value(), Revision: r.Revision, Baseline: bucketValues(r.Baseline), Overrides: bucketValues(r.Overrides),
	}
}

func bucketValues(buckets []settingshape.Preserving[storedBucket]) []assistantwire.UIPlacementBucket {
	result := make([]assistantwire.UIPlacementBucket, 0, len(buckets))
	for _, bucket := range buckets {
		b := bucket.Value()
		w := assistantwire.UIPlacementBucket{Scope: b.Scope, RegionID: b.RegionID, Order: b.Order, Limit: b.Limit, Variant: b.Variant}
		for _, entry := range b.Entries {
			e := entry.Value()
			value := assistantwire.UIPlacementEntry{ID: e.ID, Visibility: e.Visibility}
			if e.Binding != nil {
				binding := e.Binding.Value()
				value.Binding = &binding
			}
			w.Entries = append(w.Entries, value)
		}
		result = append(result, w)
	}
	return result
}

func (r storedLayout) merge(layout assistantwire.UIPlacementLayout) storedLayout {
	r.Owner = r.Owner.With(layout.Owner)
	r.Revision = layout.Revision
	r.Baseline = mergeBuckets(r.Baseline, layout.Baseline)
	r.Overrides = mergeBuckets(r.Overrides, layout.Overrides)
	return r
}

type bucketKey struct {
	scope assistantwire.UIPlacementScope
	id    assistantwire.UIPlacementRegionID
}

// Merge the recognized leaves by key at every array boundary. Each preserved object retains its own unknown
// members. A cleared entry stays addressable by ID even when it has no remaining recognized leaves.
func mergeBuckets(before []settingshape.Preserving[storedBucket], after []assistantwire.UIPlacementBucket) []settingshape.Preserving[storedBucket] {
	old := make(map[bucketKey]settingshape.Preserving[storedBucket], len(before))
	for _, bucket := range before {
		b := bucket.Value()
		old[bucketKey{b.Scope, b.RegionID}] = bucket
	}
	next := make([]settingshape.Preserving[storedBucket], 0, len(after))
	for _, w := range after {
		bucket := old[bucketKey{w.Scope, w.RegionID}]
		value := storedBucket{
			Scope: w.Scope, RegionID: w.RegionID, Order: w.Order, Limit: w.Limit, Variant: w.Variant,
			Entries: mergeEntries(bucket.Value().Entries, w.Entries),
		}
		next = append(next, bucket.With(value))
	}
	return next
}

func mergeEntries(before []settingshape.Preserving[storedEntry], after []assistantwire.UIPlacementEntry) []settingshape.Preserving[storedEntry] {
	old := make(map[assistantwire.UIPlacementID]settingshape.Preserving[storedEntry], len(before))
	for _, entry := range before {
		old[entry.Value().ID] = entry
	}
	next := make([]settingshape.Preserving[storedEntry], 0, len(after))
	for _, w := range after {
		entry := old[w.ID]
		value := storedEntry{ID: w.ID, Visibility: w.Visibility}
		if w.Binding != nil {
			var binding settingshape.Preserving[assistantwire.UIPlacementBinding]
			if previous := entry.Value().Binding; previous != nil {
				binding = *previous
			}
			binding = binding.With(*w.Binding)
			value.Binding = &binding
		}
		next = append(next, entry.With(value))
	}
	return next
}
