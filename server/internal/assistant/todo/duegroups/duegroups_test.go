package duegroups_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/duegroups"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func at(t *testing.T, s string) *time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return &v
}

// buckets reads a board's buckets as key -> ids, and checks the counts agree with the rows and the order is fixed.
func buckets(t *testing.T, due *assistantwire.TodoBoardDue) map[assistantwire.TodoBoardDueKey][]wireids.TodoID {
	t.Helper()
	out := map[assistantwire.TodoBoardDueKey][]wireids.TodoID{}
	var keys []assistantwire.TodoBoardDueKey
	for _, g := range due.Groups {
		if g.TotalCount != len(g.TodoIds) || g.VisibleCount != len(g.TodoIds) {
			t.Errorf("%s: total %d visible %d for %d rows", g.Key, g.TotalCount, g.VisibleCount, len(g.TodoIds))
		}
		keys = append(keys, g.Key)
		out[g.Key] = g.TodoIds
	}
	if !slices.Equal(keys, assistantwire.TodoBoardDueKeys) {
		t.Errorf("bucket order %v, want %v", keys, assistantwire.TodoBoardDueKeys)
	}
	return out
}

func ids(s ...string) []wireids.TodoID {
	out := make([]wireids.TodoID, len(s))
	for i, id := range s {
		out[i] = wireids.TodoID(id)
	}
	return out
}

// The same to-dos at the same moment in two zones: 2026-12-05 20:00 UTC is already 2026-12-06 04:00 in Shanghai.
func TestBucketsInTwoZones(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("no zone data:", err)
	}
	now := *at(t, "2026-12-05T20:00:00Z")
	rows := func(loc *time.Location) []projection.Facts {
		return []projection.Facts{
			{ID: "undated-new", Loc: loc},
			{ID: "day-dec5", DueDate: "2026-12-05", Loc: loc},                // UTC: today; Shanghai: its day ended, overdue
			{ID: "day-dec6", DueDate: "2026-12-06", Loc: loc},                // UTC: later; Shanghai: today
			{ID: "at-2200z", DueAt: at(t, "2026-12-05T22:00:00Z"), Loc: loc}, // both: later today (Shanghai 06:00)
			{ID: "at-0100z", DueAt: at(t, "2026-12-06T01:00:00Z"), Loc: loc}, // UTC: tomorrow; Shanghai: today 09:00
			{ID: "at-1000z", DueAt: at(t, "2026-12-05T10:00:00Z"), Loc: loc}, // both: passed, overdue
			{ID: "day-dec3", DueDate: "2026-12-03", Loc: loc},                // both: overdue, the longest ago
			{ID: "closed-dec5", DueDate: "2026-12-05", Loc: loc},             // not open: in no bucket
			{ID: "day-dec9", DueDate: "2026-12-09", Loc: loc},                // both: later
			{ID: "undated-old", Loc: loc},
		}
	}
	open := func(list []projection.Facts) func(int) bool {
		return func(i int) bool { return list[i].ID != "closed-dec5" }
	}
	cases := []struct {
		name                     string
		loc                      *time.Location
		overdue, dueToday, later []wireids.TodoID
		next, zone               string
	}{
		{
			name:     "UTC",
			loc:      time.UTC,
			overdue:  ids("at-1000z", "day-dec3"),
			dueToday: ids("day-dec5", "at-2200z"),
			// A day before its timed to-do on the same day, then the undated in the list's order.
			later: ids("day-dec6", "at-0100z", "day-dec9", "undated-new", "undated-old"),
			next:  "2026-12-05T22:00:00Z",
			zone:  "UTC",
		},
		{
			name:     "Shanghai",
			loc:      shanghai,
			overdue:  ids("day-dec5", "at-1000z", "day-dec3"),
			dueToday: ids("day-dec6", "at-2200z", "at-0100z"),
			later:    ids("day-dec9", "undated-new", "undated-old"),
			next:     "2026-12-06T06:00:00+08:00",
			zone:     "Asia/Shanghai",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			list := rows(c.loc)
			due := duegroups.Board(list, open(list), now, c.loc)
			got := buckets(t, due)
			for key, want := range map[assistantwire.TodoBoardDueKey][]wireids.TodoID{
				assistantwire.TodoBoardDueKeyOverdue:  c.overdue,
				assistantwire.TodoBoardDueKeyDueToday: c.dueToday,
				assistantwire.TodoBoardDueKeyLater:    c.later,
			} {
				if !slices.Equal(got[key], want) {
					t.Errorf("%s = %v, want %v", key, got[key], want)
				}
			}
			total := 0
			for _, g := range due.Groups {
				total += g.TotalCount
			}
			if total != len(list)-1 {
				t.Errorf("buckets hold %d to-dos, want every open one (%d)", total, len(list)-1)
			}
			raw, err := json.Marshal(due)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				NextBoundary string `json:"next_boundary"`
				Zone         string `json:"zone"`
			}
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if wire.NextBoundary != c.next || wire.Zone != c.zone {
				t.Errorf("next_boundary %q zone %q, want %q %q", wire.NextBoundary, wire.Zone, c.next, c.zone)
			}
		})
	}
}

// At the boundary the to-do has moved, and the next boundary is a later one: a client that reads again then sees the
// change and never the same boundary twice.
func TestBoundaryMovesTheTodo(t *testing.T) {
	list := []projection.Facts{
		{ID: "at-2200z", DueAt: at(t, "2026-12-05T22:00:00Z")},
		{ID: "day-dec6", DueDate: "2026-12-06"},
	}
	all := func(int) bool { return true }
	first := duegroups.Board(list, all, *at(t, "2026-12-05T20:00:00Z"), time.UTC)
	if want := *at(t, "2026-12-05T22:00:00Z"); !first.NextBoundary.Equal(want) {
		t.Fatalf("first boundary %v, want %v", first.NextBoundary, want)
	}
	second := duegroups.Board(list, all, first.NextBoundary, time.UTC)
	got := buckets(t, second)
	if !slices.Equal(got[assistantwire.TodoBoardDueKeyOverdue], ids("at-2200z")) {
		t.Errorf("at the boundary overdue = %v", got[assistantwire.TodoBoardDueKeyOverdue])
	}
	if want := *at(t, "2026-12-06T00:00:00Z"); !second.NextBoundary.Equal(want) {
		t.Errorf("second boundary %v, want the next midnight %v", second.NextBoundary, want)
	}
	third := duegroups.Board(list, all, second.NextBoundary, time.UTC)
	got = buckets(t, third)
	if !slices.Equal(got[assistantwire.TodoBoardDueKeyDueToday], ids("day-dec6")) {
		t.Errorf("after midnight today = %v", got[assistantwire.TodoBoardDueKeyDueToday])
	}
	if want := *at(t, "2026-12-07T00:00:00Z"); !third.NextBoundary.Equal(want) {
		t.Errorf("third boundary %v, want the end of the day %v", third.NextBoundary, want)
	}
	// The list's cache expires at the start of a due day too, or a cached answer would keep the old buckets.
	if got := projection.NextReadBoundary(&list[1], *at(t, "2026-12-05T20:00:00Z")); !got.Equal(*at(t, "2026-12-06T00:00:00Z")) {
		t.Errorf("NextReadBoundary = %v, want the start of the due day", got)
	}
}

// Nothing dated left to move: no boundary, every bucket still listed, the undated in later, and no zone for the
// machine's own.
func TestUndatedAndEmpty(t *testing.T) {
	list := []projection.Facts{{ID: "b"}, {ID: "a"}, {ID: "old", DueDate: "2026-01-01"}}
	machine := time.FixedZone("Local", 0) // what the manager reads days in while the owner's zone is unknown
	due := duegroups.Board(list, func(int) bool { return true }, *at(t, "2026-12-05T20:00:00Z"), machine)
	got := buckets(t, due)
	if !slices.Equal(got[assistantwire.TodoBoardDueKeyLater], ids("b", "a")) || len(got[assistantwire.TodoBoardDueKeyDueToday]) != 0 ||
		!slices.Equal(got[assistantwire.TodoBoardDueKeyOverdue], ids("old")) {
		t.Errorf("buckets %v", got)
	}
	if !due.NextBoundary.IsZero() || due.Zone != "" {
		t.Errorf("next_boundary %v zone %q, want neither", due.NextBoundary, due.Zone)
	}
	empty := duegroups.Board(nil, func(int) bool { return true }, *at(t, "2026-12-05T20:00:00Z"), time.UTC)
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"groups":[{"key":"overdue","total_count":0,"visible_count":0,"todo_ids":[]},{"key":"due_today","total_count":0,"visible_count":0,"todo_ids":[]},{"key":"later","total_count":0,"visible_count":0,"todo_ids":[]}],"zone":"UTC"}`; string(raw) != want {
		t.Errorf("empty board\n got %s\nwant %s", raw, want)
	}
}
