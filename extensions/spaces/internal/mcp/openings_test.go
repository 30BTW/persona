package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestTripActivityOnlyOnePreviewCanWriteAcrossHandles(t *testing.T) {
	dir := t.TempDir()
	first, id := travelSession(t, dir)
	second := start(t, store.Open(dir))
	defer second.finish()
	first.done("entity_write", rawArgs(t, map[string]any{"type": "plan", "title": "private train",
		"values": map[string]any{"trip": id, "date": "2026-04-01", "start_time": "08:30", "end_time": "11:00", "cost": 20, "note": "private reference"}}))
	read := func() string {
		data, err := os.ReadFile(filepath.Join(dir, "spaces.json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	before := read()
	fields := map[string]any{"trip_id": id, "from": "2026-04-01", "minutes": 90}
	plain := first.done("trip_openings", rawArgs(t, fields))
	if _, ok := asMap(t, get(t, plain, "options", 0))["preview"]; ok {
		t.Fatal("untitled opening is actionable")
	}
	encoded, _ := json.Marshal(plain)
	if strings.Contains(string(encoded), "private") || get(t, plain, "connection_min") != 35.0 ||
		get(t, plain, "options", 0, "start") != "2026-04-01T11:35:00+01:00" {
		t.Fatal("unexpected label or missing transfer", plain)
	}
	fields["title"], fields["place"], fields["preferred"] = "Lunch", "Park", "12:15"
	choice := first.done("trip_openings", rawArgs(t, fields))
	if before != read() {
		t.Fatal("search changed the store")
	}
	fields["preview"] = get(t, choice, "options", 0, "preview")
	second.done("entity_write", rawArgs(t, map[string]any{"type": "plan", "title": "Tour",
		"values": map[string]any{"trip": id, "date": "2026-04-01", "start_time": "12:30", "end_time": "13:00"}}))
	edited := read()
	first.failed("trip_add_activity", rawArgs(t, fields))
	if edited != read() {
		t.Fatal("stale intent overwrote an edit")
	}
	delete(fields, "preview")
	fresh := first.done("trip_openings", rawArgs(t, fields))
	if get(t, fresh, "matches") != 1.0 || get(t, fresh, "options", 0, "start") != "2026-04-01T13:35:00+01:00" {
		t.Fatal(fresh)
	}
	fields["preview"] = get(t, fresh, "options", 0, "preview")
	fields["title"] = "Unapproved"
	first.failed("trip_add_activity", rawArgs(t, fields))
	fields["title"] = "Lunch"
	receipt := second.done("trip_add_activity", rawArgs(t, fields))
	after := read()
	first.failed("trip_add_activity", rawArgs(t, fields))
	if after != read() {
		t.Fatal("replay wrote a second plan")
	}
	trip := first.done("trip_report", rawArgs(t, map[string]any{"trip_id": id}))
	if get(t, receipt, "plan_id") != get(t, trip, "plans", 2, "id") || get(t, trip, "totals", "plans") != 3.0 ||
		get(t, trip, "plans", 2, "place") != "Park" || get(t, trip, "plans", 2, "start_time") != "13:35" ||
		get(t, trip, "spending", "remaining") != "380" || get(t, trip, "totals", "short_connections") != 0.0 {
		t.Fatalf("wrong stored plan or changed spending: %v / %v", receipt, trip)
	}
}

func TestTripOpeningsPageTracksPreferencesAndAvailability(t *testing.T) {
	s, id := travelSession(t, "")
	for day := 1; day <= 3; day++ {
		for i := 0; i < 7; i++ {
			hour := 2*i + 7
			s.done("entity_write", rawArgs(t, map[string]any{"type": "plan", "title": "Meeting",
				"values": map[string]any{"trip": id, "date": fmt.Sprintf("2026-04-%02d", day),
					"start_time": fmt.Sprintf("%02d:00", hour), "end_time": fmt.Sprintf("%02d:10", hour)}}))
		}
	}
	fields := map[string]any{"trip_id": id, "from": "2026-04-01", "through": "2026-04-03", "earliest": "05:00", "latest": "22:00", "minutes": 30}
	first := s.done("trip_openings", rawArgs(t, fields))
	if len(asList(t, get(t, first, "options"))) != pageSize || get(t, first, "matches") != 24.0 || get(t, first, "next_offset") != float64(pageSize) {
		t.Fatal(first)
	}
	fields["offset"] = get(t, first, "next_offset")
	s.failed("trip_openings", rawArgs(t, fields))
	fields["revision"] = get(t, first, "revision")
	second := s.done("trip_openings", rawArgs(t, fields))
	if len(asList(t, get(t, second, "options"))) != 4 || get(t, second, "options", 0, "date") != "2026-04-03" {
		t.Fatal(second)
	}
	fields["preferred"] = "15:30"
	s.failed("trip_openings", rawArgs(t, fields))
	delete(fields, "preferred")
	s.done("entity_write", rawArgs(t, map[string]any{"type": "plan", "title": "Extra", "values": map[string]any{"trip": id, "date": "2026-04-01"}}))
	s.failed("trip_openings", rawArgs(t, fields))
}

func TestTripOpeningsArgumentsCannotSilentlyChangeAProposal(t *testing.T) {
	s, id := travelSession(t, "")
	base := fmt.Sprintf(`"trip_id":%q,"from":"2026-04-01","minutes":45`, id)
	for _, extra := range []string{
		`"minutes":60`, `"Title":"x"`, `"title":null`, `"title":""`, `"from":"2026-04-02"`,
		`"zone":"Local"`, `"offset":1.5`, `"preview":"x"`, `"trip_id":"other"`, `"place":"Park"`,
	} {
		s.failed("trip_openings", "{"+base+","+extra+"}")
	}
	for _, extra := range []string{
		`"title":"x"`, `"preview":"x"`, `"title":"x","preview":"x","offset":0`,
		`"title":"x","preview":"x","revision":"x"`, `"title":"x","preview":"x","preview":"y"`,
	} {
		s.failed("trip_add_activity", "{"+base+","+extra+"}")
	}
}
