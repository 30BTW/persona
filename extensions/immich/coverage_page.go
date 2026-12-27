package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// The revision binds the complete source and selection, even when a page
// includes no matching items. Do not permit a continuation to escalate
// from numeric coverage to individual asset IDs.
func coverageRevision(q coverageQuery, source, selected timelineData) (string, error) {
	q.Offset, q.Revision = 0, ""
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	if err := enc.Encode(q); err != nil {
		return "", errTimelineData
	}
	for _, album := range []timelineData{source, selected} {
		if err := enc.Encode(album.version); err != nil {
			return "", errTimelineData
		}
		items := slices.Clone(album.items)
		slices.SortFunc(items, func(x, y timelineMedia) int { return cmp.Compare(x.ID, y.ID) })
		for _, item := range items {
			if err := enc.Encode(item); err != nil {
				return "", errTimelineData
			}
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (r *coverageReport) page(q coverageQuery, source, selected timelineData) error {
	revision, err := coverageRevision(q, source, selected)
	if err != nil {
		return err
	}
	if (q.Revision != "" || q.Offset > 0) && q.Revision != revision {
		return errTimelineMoved
	}
	r.Revision = revision
	r.Matches = len(r.Days)
	if q.Section != "days" {
		r.Days = nil
		slices.SortFunc(r.Items, func(a, b assetDifference) int {
			return cmp.Or(cmp.Compare(a.Date, b.Date), cmp.Compare(a.ID, b.ID))
		})
		r.Matches = len(r.Items)
	}
	if q.Offset > 0 && q.Offset >= r.Matches {
		return errCoverage
	}
	end := min(q.Offset+timelinePageSize, r.Matches)
	if end < r.Matches {
		r.Next = end
	}
	if q.Section == "days" {
		r.Days = r.Days[q.Offset:end]
	} else {
		r.Items = r.Items[q.Offset:end]
	}
	return nil
}

func coverageDefinition() tool {
	album := func(description string) map[string]any {
		return map[string]any{"type": "string", "format": "uuid", "description": description}
	}
	date := func(description string) map[string]any {
		return map[string]any{"type": "string", "format": "date", "description": description}
	}
	return tool{
		Name:        coverageTool,
		Description: "Compare exact Immich asset IDs between a source album and a selection by local day. The default gives counts only. Report incomplete scans and withheld comparisons. If dates_complete is false, explain undated or excluded items. Never infer a backup, a deleted file or visual similarity. Only request an ID list when the owner explicitly wants individual items. No changes, downloads or sharing.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false,
			"required": []string{"source_album", "selection_album"}, "properties": map[string]any{
				"source_album":    album("Exact source album ID from immich_albums."),
				"selection_album": album("Different album ID holding the selection."),
				"time_zone":       map[string]any{"type": "string", "minLength": 1, "maxLength": 96, "description": "IANA location to use for both albums. Default UTC."},
				"from":            date("First included local date. Pass both dates for a range."),
				"through":         date("Last included local date. At most 366 calendar days."),
				"section":         map[string]any{"type": "string", "enum": []string{"days", "source_only", "selection_only", "shared"}, "description": "Days returns counts. Other sections explicitly return a page of individual asset IDs."},
				"offset":          map[string]any{"type": "integer", "minimum": 0, "maximum": 2*maxTimelinePages*albumAssetsMost - 1, "description": "Copy next_offset with the same options and revision."},
				"revision":        map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$", "description": "Version of the same two albums and options. Refresh after a change."},
			}},
	}
}
