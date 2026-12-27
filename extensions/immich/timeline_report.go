package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

const timelinePageSize = 14

func (r *timelineReport) page(data timelineData, query timelineQuery) error {
	// Hash the entire bounded input, including off-page favorite and
	// visibility changes. Neither cursors nor raw metadata are returned.
	items := slices.Clone(data.items)
	slices.SortFunc(items, func(a, b timelineMedia) int { return cmp.Compare(a.ID, b.ID) })
	options := query
	options.Offset = 0
	options.Revision = ""
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, v := range []any{"album-timeline-v1", options, data.version, r.Summary, items} {
		if err := enc.Encode(v); err != nil {
			return errTimelineData
		}
	}
	r.Revision = hex.EncodeToString(h.Sum(nil))
	if (query.Offset != 0 || query.Revision != "") && query.Revision != r.Revision {
		return errTimelineMoved
	}
	r.Section = query.Section
	r.From = query.From
	r.Through = query.Through
	r.Matches = len(r.Days)
	if query.Section == "groups" {
		r.Matches = len(r.Groups)
	}
	if query.Offset > 0 && (query.Offset >= r.Matches || query.Offset%timelinePageSize != 0) {
		return errTimelineArgs
	}
	end := min(query.Offset+timelinePageSize, r.Matches)
	if end < r.Matches {
		r.Next = end
	}
	if query.Section == "groups" {
		r.Groups = r.Groups[query.Offset:end]
		r.Days = nil
	} else {
		r.Days = r.Days[query.Offset:end]
		r.Groups = nil
	}
	return nil
}

func timelineDefinition() tool {
	date := func(description string) map[string]any {
		return map[string]any{"type": "string", "format": "date", "description": description}
	}
	return tool{Name: timelineTool, Description: "Review the capture timeline of one Immich album by local day or time group. No downloads, face data or EXIF. Use gaps_reliable before describing empty dates. Distinguish a limited metadata scan from a complete album. Request shortlist IDs only when the owner wants candidates to review. Selection uses capture times and favorite flags only. No favorites or sharing change.",
		InputSchema: map[string]any{"type": "object", "required": []string{"album_id"}, "additionalProperties": false, "properties": map[string]any{
			"album_id":    map[string]any{"type": "string", "format": "uuid", "description": "Exact album ID returned by immich_albums."},
			"time_zone":   map[string]any{"type": "string", "maxLength": 96, "description": "IANA time zone for local dates and times. Default UTC."},
			"from":        date("Inclusive start date. Use both dates to include empty days."),
			"through":     date("Inclusive last date. At most 366 calendar days."),
			"gap_minutes": map[string]any{"type": "integer", "minimum": 1, "maximum": 360, "description": "Start a new group after a longer elapsed gap or at a new local date. Default 90."},
			"section":     map[string]any{"type": "string", "enum": []string{"days", "groups"}, "description": "Return daily totals or individual groups. Default days."},
			"shortlist":   map[string]any{"type": "integer", "minimum": 1, "maximum": 24, "description": "Optional number of review candidates across the entire selection. Omit for counts without IDs."},
			"offset":      map[string]any{"type": "integer", "minimum": 0, "maximum": maxTimelinePages*albumAssetsMost - 1, "description": "Use next_offset with the same options and revision."},
			"revision":    map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$", "description": "Revision from the first page. Start again on a change."},
		}}}
}
