package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func albumTimelineFixture(t *testing.T, items []map[string]any) *app {
	t.Helper()
	a, _ := timelineApp(t, func(step int, cursor string, album bool) any {
		if album {
			return albumFixture(len(items))
		}
		return metadataPage(items, "")
	})
	return a
}

func TestTimelineShortlistSpreadsDaysGroupsAndHonorsFavorites(t *testing.T) {
	items := []map[string]any{
		photo(1, "2026-11-01T08:00:00Z", false), photo(2, "2026-11-01T08:01:00Z", false),
		photo(3, "2026-11-01T08:02:00Z", true), photo(4, "2026-11-01T08:04:00Z", false),
		photo(5, "2026-11-01T14:00:00Z", false), photo(6, "2026-11-02T14:00:00Z", false),
		photo(7, "2026-11-03T14:00:00Z", false), photo(8, "2026-11-03T15:00:00Z", false),
		photo(9, "2026-11-03T16:00:00Z", false),
	}
	items[7]["type"] = "VIDEO"
	a := albumTimelineFixture(t, items)
	short := timelineRead(t, a, `,"shortlist":2`)
	if len(short.Picks) != 2 || short.Picks[0].ID != timelineID(3) || short.Picks[1].ID != timelineID(8) || !short.Picks[0].Favorite || short.Picks[1].Kind != "VIDEO" {
		t.Fatal(short.Picks)
	}
	all := timelineRead(t, a, `,"shortlist":12,"section":"groups"`)
	if len(all.Picks) != 4 || len(all.Groups) != 4 || len(all.Days) != 0 || all.Groups[0].Images != 4 || all.Groups[0].Favorites != 1 {
		t.Fatal(all)
	}
	seen := map[string]bool{}
	for _, pick := range all.Picks {
		if seen[pick.ID] {
			t.Fatal("duplicate recommendation")
		}
		seen[pick.ID] = true
	}
	for _, i := range []int{3, 5, 6, 8} {
		if !seen[timelineID(i)] {
			t.Fatal(all.Picks)
		}
	}
	reverse := slices.Clone(items)
	slices.Reverse(reverse)
	other := timelineRead(t, albumTimelineFixture(t, reverse), `,"shortlist":12,"section":"groups"`)
	if !reflect.DeepEqual(other, all) {
		t.Fatal("order-dependent results")
	}
	raw, err := callTimeline(t.Context(), a, `,"section":"groups"`)
	if err != nil || strings.Contains(raw, "123e4567") {
		t.Fatal("group report leaked IDs")
	}
}

func TestTimelinePinsDatesAcrossPagesAndRefusesChangedMedia(t *testing.T) {
	var change atomic.Bool
	a, _ := timelineApp(t, func(step int, cursor string, album bool) any {
		if album {
			return albumFixture(28)
		}
		var rows []map[string]any
		for i := range 28 {
			rows = append(rows, photo(i+1, fmt.Sprintf("2026-11-%02dT05:00:00Z", i+1), change.Load() && i == 25))
		}
		return metadataPage(rows, "")
	})
	first := timelineRead(t, a, "")
	if first.Next <= 0 || first.Next != len(first.Days) || first.Matches != 28 || len(first.Revision) != 64 {
		t.Fatal(first)
	}
	next := fmt.Sprintf(`,"offset":%d,"revision":%q`, first.Next, first.Revision)
	last := timelineRead(t, a, next)
	if last.Next != 0 || len(first.Days)+len(last.Days) != 28 || first.Summary != last.Summary {
		t.Fatal(last)
	}
	for _, extra := range []string{`,"shortlist":2`, `,"section":"groups"`, `,"time_zone":"Asia/Tokyo"`, `,"gap_minutes":45`} {
		if out, err := callTimeline(t.Context(), a, next+extra); err == nil || out != "" {
			t.Fatal("accepted different query", extra)
		}
	}
	change.Store(true)
	if out, err := callTimeline(t.Context(), a, next); err == nil || out != "" {
		t.Fatal("accepted changed favorite on another page")
	}
}

func TestTimelineUsesElapsedGapsDuringRepeatedWallTime(t *testing.T) {
	a := albumTimelineFixture(t, []map[string]any{
		photo(1, "2026-11-01T01:45:00-04:00", true),
		photo(2, "2026-11-01T01:15:00-05:00", false),
		photo(3, "2026-11-01T02:00:01-05:00", false),
	})
	report := timelineRead(t, a, `,"time_zone":"America/New_York","gap_minutes":30,"section":"groups"`)
	if len(report.Groups) != 2 || report.Groups[0].Images != 2 || report.Groups[0].First != "2026-11-01T01:45:00-04:00" || report.Groups[0].Last != "2026-11-01T01:15:00-05:00" {
		t.Fatal(report)
	}
}

func TestTimelineHandlesMoreThanAnAlbumPreview(t *testing.T) {
	a, calls := timelineApp(t, func(n int, cursor string, album bool) any {
		if album {
			return albumFixture(113)
		}
		start, limit, next := 0, 100, "second"
		if cursor == "second" {
			start, limit, next = 100, 113, ""
		}
		batch := make([]map[string]any, 0, limit-start)
		for i := start; i < limit; i++ {
			batch = append(batch, photo(i+1, time.Date(2026, 11, 1, 9, i, 0, 0, time.UTC).Format(time.RFC3339), false))
		}
		return metadataPage(batch, next)
	})
	req := json.RawMessage(`{"contribution":"immich","name":"immich_timeline","args":{"album_id":"` + albumID + `"}}`)
	out, err := a.connector(t.Context(), "tools.call", req)
	if err != nil {
		t.Fatal(err)
	}
	var r timelineReport
	if err := json.Unmarshal([]byte(out.(map[string]any)["text"].(string)), &r); err != nil || r.Summary.Images != 113 || !r.Summary.Complete || calls.Load() != 4 {
		t.Fatal(err, r.Summary, calls.Load())
	}
	tools, err := a.connector(t.Context(), "tools.list", nil)
	if err != nil || !slices.ContainsFunc(tools.(map[string]any)["tools"].([]tool), func(v tool) bool { return v.Name == timelineTool }) {
		t.Fatal(err, "missing read tool")
	}
	if slices.ContainsFunc(actionTools, func(v tool) bool { return v.Name == timelineTool }) {
		t.Fatal("exposed a new write")
	}
}
