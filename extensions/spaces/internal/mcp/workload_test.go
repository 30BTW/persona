package mcp

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestSharedWorkloadPagesAcrossIndependentStoreHandles(t *testing.T) {
	dir := t.TempDir()
	s, first := projectScheduleSession(t, dir)
	goal := s.done("entity_write", `{"type":"goal","title":"Publish","values":{"due":"2026-11-11","summary":"unrelated private memo"}}`)
	second := asStr(t, get(t, goal, "id"))
	var needs []string
	for i := range 14 {
		needs = append(needs, projectTask(t, s, first, fmt.Sprintf("Section %d", i), 1))
	}
	values := map[string]any{"goal": second, "effort": 1, "blocked_by": needs}
	result := s.done("entity_write", rawArgs(t, map[string]any{"type": "task", "title": "Publish", "values": values}))
	final := asStr(t, get(t, result, "id"))
	other := start(t, store.Open(dir))
	t.Cleanup(other.finish)
	disk := func() []byte {
		data, err := os.ReadFile(filepath.Join(dir, "spaces.json"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	original := disk()
	args := map[string]any{"goal_ids": []string{first, second}, "daily_minutes": 120, "compare_minutes": 240}
	summary := s.done("project_workload", rawArgs(t, args))
	if get(t, summary, "matches") != 1.0 || get(t, summary, "section") != "deadlines" || get(t, summary, "cross_goal_prerequisites") != 14.0 ||
		get(t, summary, "deadlines", 0, "minutes_through_due") != 900.0 || get(t, summary, "deadlines", 0, "shortfall_minutes") != 660.0 ||
		get(t, summary, "deadlines", 0, "alternative_shortfall_minutes") != 420.0 ||
		get(t, summary, "demand", "minimum_daily_minutes") != 450.0 {
		t.Fatal(summary)
	}
	encoded := []byte(rawArgs(t, asMap(t, summary)))
	for _, hidden := range []string{"unrelated private memo", "private brief", "Section 0"} {
		if bytes.Contains(encoded, []byte(hidden)) {
			t.Fatal(hidden)
		}
	}
	revision := get(t, summary, "revision")
	args["goal_ids"] = []string{second, first}
	args["section"] = "dependencies"
	links := other.done("project_workload", rawArgs(t, args))
	if get(t, links, "revision") != revision || get(t, links, "matches") != 14.0 || get(t, links, "dependencies", 0, "task_id") != final ||
		get(t, links, "dependencies", 0, "prerequisite_goal_id") != first || get(t, links, "dependencies", 0, "cross_goal") != true {
		t.Fatal(links)
	}
	args["offset"] = get(t, links, "next_offset")
	s.failed("project_workload", rawArgs(t, args))
	args["revision"] = revision
	rest := s.done("project_workload", rawArgs(t, args))
	if len(asList(t, get(t, rest, "dependencies"))) != 6 {
		t.Fatal(rest)
	}
	args["section"] = "tasks"
	last := other.done("project_workload", rawArgs(t, args))
	if get(t, last, "tasks", 6, "id") != final || get(t, last, "tasks", 6, "prerequisite_count") != 14.0 ||
		get(t, last, "tasks", 6, "can_fill_due") != false || get(t, last, "tasks", 6, "prerequisites_clipped") != true ||
		len(asList(t, get(t, last, "tasks", 6, "waiting_for"))) != prerequisitePreview {
		t.Fatal(last)
	}
	delete(args, "offset")
	args["section"] = "ready"
	if ready := s.done("project_workload", rawArgs(t, args)); get(t, ready, "matches") != 14.0 || len(asList(t, get(t, ready, "tasks"))) != 8 {
		t.Fatal(ready)
	}
	args["section"] = "days"
	days := s.done("project_workload", rawArgs(t, args))
	if get(t, days, "matches") != 8.0 || get(t, days, "days", 0, "minutes_used") != 120.0 ||
		get(t, days, "days", 7, "work", 0, "goal_id") != second || get(t, days, "days", 7, "work", 0, "task_id") != final {
		t.Fatal(days)
	}
	for _, section := range []string{"chain", "review", "late"} {
		args["section"] = section
		s.done("project_workload", rawArgs(t, args))
	}
	if !bytes.Equal(original, disk()) {
		t.Fatal("a workload section changed the board")
	}
	args["daily_minutes"] = 90
	s.failed("project_workload", rawArgs(t, args))
	args["daily_minutes"] = 120
	s.done("entity_write", fmt.Sprintf(`{"id":%q,"values":{"effort":2}}`, needs[5]))
	afterEdit := disk()
	other.failed("project_workload", rawArgs(t, args))
	delete(args, "revision")
	fresh := other.done("project_workload", rawArgs(t, args))
	if get(t, fresh, "revision") == revision || !bytes.Equal(disk(), afterEdit) {
		t.Fatal(fresh)
	}
}

func TestWorkloadRejectsMalformedOrMixedCalls(t *testing.T) {
	s, first := projectScheduleSession(t, t.TempDir())
	second := asStr(t, get(t, s.done("entity_write", `{"type":"goal","title":"Second"}`), "id"))
	for _, text := range []string{
		`{}`,
		fmt.Sprintf(`{"goal_ids":[%q]}`, first),
		fmt.Sprintf(`{"goal_ids":[%q,%q]}`, first, first),
		fmt.Sprintf(`{"goal_ids":[%q,null]}`, first),
		fmt.Sprintf(`{"goal_ids":[%q,%q],"goal_ids":[%q,%q]}`, first, second, first, second),
	} {
		s.failed("project_workload", text)
	}
	for _, field := range []string{
		`"goal_id":"other"`, `"dates":[]`, `"offset":1`, `"offset":-1`, `"offset":8`, `"revision":"stale"`, `"section":"invalid"`,
		`"daily_minutes":0`, `"daily_minutes":60,"compare_minutes":60`, `"weekdays":[]`, `"days_off":["2026-11-11","2026-11-11"]`,
		`"Daily_minutes":120`, `"start":"2026-10-01"`,
	} {
		s.failed("project_workload", fmt.Sprintf(`{"goal_ids":[%q,%q],%s}`, first, second, field))
	}
}
