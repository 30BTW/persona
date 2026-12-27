package uiplacementsadapt

import (
	"slices"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Keep the stored buckets, including composer order and unknown fields. A resolved view
// loses those details and would freeze inherited settings into the owner's choices.
func (row storedLayout) webCustom() *storedWebCustom {
	return &storedWebCustom{Baseline: customBuckets(row.Baseline), Overrides: customBuckets(row.Overrides)}
}

func customBuckets(sheet []settingshape.Preserving[storedBucket]) []settingshape.Preserving[storedBucket] {
	web := onlyWeb(sheet)
	for i, bucket := range web {
		b := bucket.Value()
		if b.RegionID == legacyBackgroundRegion {
			b.Entries = slices.DeleteFunc(slices.Clone(b.Entries), func(e settingshape.Preserving[storedEntry]) bool {
				return e.Value().ID == legacyBackgroundEntry
			})
			web[i] = bucket.With(b)
		}
	}
	return web
}

// Older clients can put the independent background activity fold at either Web width.
// Carry today's fold into the restored sheet, including when its region was absent.
func restoreWeb(current, saved []settingshape.Preserving[storedBucket]) []settingshape.Preserving[storedBucket] {
	out := append(withoutWeb(current), saved...)
	for _, bucket := range current {
		b := bucket.Value()
		if !isWebScope(b.Scope) || b.RegionID != legacyBackgroundRegion {
			continue
		}
		for _, entry := range b.Entries {
			if entry.Value().ID != legacyBackgroundEntry {
				continue
			}
			i := slices.IndexFunc(out, func(candidate settingshape.Preserving[storedBucket]) bool {
				return candidate.Value().Scope == b.Scope && candidate.Value().RegionID == b.RegionID
			})
			if i < 0 {
				out = append(out, bucket.With(storedBucket{Scope: b.Scope, RegionID: b.RegionID}))
				i = len(out) - 1
			}
			region := out[i].Value()
			region.Entries = append(region.Entries, entry)
			out[i] = out[i].With(region)
		}
	}
	return out
}
