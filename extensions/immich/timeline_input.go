package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
	_ "time/tzdata" // Named locations must work on hosts without a zoneinfo database.
)

func parseTimeline(raw json.RawMessage) (timelineQuery, error) {
	var fields map[string]json.RawMessage
	if err := decodeStrictObject(raw, 8192, &fields, true, "album_id", "time_zone", "from", "through", "gap_minutes", "shortlist", "section", "offset", "revision"); err != nil {
		return timelineQuery{}, errTimelineArgs
	}
	for _, v := range fields {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return timelineQuery{}, errTimelineArgs
		}
	}
	q := timelineQuery{Zone: "UTC", Gap: 90, Section: "days"}
	if json.Unmarshal(raw, &q) != nil || !validAssetID(q.Album) || q.Gap < 1 || q.Gap > 360 ||
		q.Shortlist < 0 || q.Shortlist > 24 || fields["shortlist"] != nil && q.Shortlist == 0 ||
		q.Offset < 0 || q.Offset >= maxTimelinePages*albumAssetsMost || q.Offset > 0 && q.Revision == "" ||
		q.Section != "days" && q.Section != "groups" {
		return timelineQuery{}, errTimelineArgs
	}
	if fields["revision"] != nil {
		if _, err := hex.DecodeString(q.Revision); err != nil || len(q.Revision) != 64 {
			return timelineQuery{}, errTimelineArgs
		}
	}
	if (fields["from"] != nil || fields["through"] != nil) && (q.From == "" || q.Through == "") {
		return timelineQuery{}, errTimelineArgs
	}
	if !timelineZone(q.Zone) {
		return timelineQuery{}, errTimelineArgs
	}
	return q, nil
}

func timelineZone(zone string) bool {
	if zone == "" || len(zone) > 96 || zone == "Local" || strings.Contains(zone, "..") || strings.HasPrefix(zone, "/") {
		return false
	}
	for _, ch := range zone {
		if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || strings.ContainsRune("_/-+", ch) {
			continue
		}
		return false
	}
	return true
}

func timelineDates(q timelineQuery) (*time.Location, []string, error) {
	loc, err := time.LoadLocation(q.Zone)
	if err != nil {
		return nil, nil, errTimelineArgs
	}
	var dates []string
	if q.From != "" || q.Through != "" {
		start, err := time.Parse(time.DateOnly, q.From)
		end, other := time.Parse(time.DateOnly, q.Through)
		if err != nil || other != nil || start.Year() < 1 || end.Before(start) || !end.Before(start.AddDate(0, 0, maxTimelineDays)) {
			return nil, nil, errTimelineArgs
		}
		for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
			// Check at noon so a midnight offset change does not move
			// a date into its predecessor. Omit genuinely skipped dates.
			noon := time.Date(d.Year(), d.Month(), d.Day(), 12, 0, 0, 0, loc)
			if noon.Format(time.DateOnly) == d.Format(time.DateOnly) {
				dates = append(dates, d.Format(time.DateOnly))
			}
		}
		if len(dates) == 0 {
			return nil, nil, errTimelineArgs
		}
	}
	return loc, dates, nil
}
