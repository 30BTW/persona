package mcp

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func projectScheduleSession(t *testing.T, dir string) (*session, string) {
	t.Helper()
	s := start(t, store.Open(dir))
	t.Cleanup(s.finish)
	s.done("space_write", `{"template":"project","name":"Launch"}`)
	result := s.done("entity_write", `{"type":"goal","title":"Release","values":{"summary":"private brief"}}`)
	return s, asStr(t, get(t, result, "id"))
}

func projectTask(t *testing.T, s *session, goal, title string, hours int) string {
	t.Helper()
	result := s.done("entity_write", fmt.Sprintf(`{"type":"task","title":%q,"values":{"goal":%q,"effort":%d}}`, title, goal, hours))
	return asStr(t, get(t, result, "id"))
}

func TestProjectPlannerAcrossTwoHandles(t *testing.T) {
	dir := t.TempDir()
	s, goal := projectScheduleSession(t, dir)
	rows := []string{}
	for i := range 14 {
		rows = append(rows, projectTask(t, s, goal, fmt.Sprintf("Task %02d", i), 1))
	}
	other := start(t, store.Open(dir))
	t.Cleanup(other.finish)
	disk := func() []byte {
		data, err := os.ReadFile(filepath.Join(dir, "spaces.json"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := disk()
	args := map[string]any{"goal_id": goal, "daily_minutes": 120, "compare_minutes": 180, "weekdays": []int{1, 2, 3, 4, 5}, "days_off": []string{"2026-11-11"}}
	input := rawArgs(t, args)
	got := s.done("project_plan", input)
	if get(t, got, "matches") != 14.0 || get(t, got, "summary", "known_work_minutes") != 840.0 ||
		get(t, got, "summary", "estimated_finish") != "2026-11-19" || get(t, got, "alternative", "estimated_finish") != "2026-11-17" {
		t.Fatal(got)
	}
	if bytes.Contains([]byte(rawArgs(t, asMap(t, got))), []byte("private brief")) {
		t.Fatal("goal summary exposed")
	}
	revision := get(t, got, "revision")
	args["offset"] = get(t, got, "next_offset")
	other.failed("project_plan", rawArgs(t, args))
	args["revision"] = revision
	second := other.done("project_plan", rawArgs(t, args))
	if len(asList(t, get(t, second, "tasks")))+int(args["offset"].(float64)) != 14 {
		t.Fatal(second)
	}
	delete(args, "offset")
	args["section"] = "days"
	dates := other.done("project_plan", rawArgs(t, args))
	if get(t, dates, "matches") != 7.0 || get(t, dates, "days", 1, "date") != "2026-11-12" {
		t.Fatal(dates)
	}
	selection := map[string]any{"task_id": get(t, got, "tasks", 0, "id"), "due": get(t, got, "tasks", 0, "finish")}
	args["dates"] = []any{selection}
	s.failed("project_fill_dates", rawArgs(t, args))
	delete(args, "section")
	if !bytes.Equal(before, disk()) {
		t.Fatal("preview wrote to disk")
	}
	s.done("entity_write", fmt.Sprintf(`{"id":%q,"values":{"effort":2}}`, rows[10]))
	edited := disk()
	other.failed("project_fill_dates", rawArgs(t, args))
	if !bytes.Equal(edited, disk()) {
		t.Fatal("stale request changed dates")
	}
	fresh := other.done("project_plan", input)
	args["revision"] = get(t, fresh, "revision")
	selection["task_id"] = get(t, fresh, "tasks", 0, "id")
	selection["due"] = get(t, fresh, "tasks", 0, "finish")
	receipt := s.done("project_fill_dates", rawArgs(t, args))
	if get(t, receipt, "saved", 0, "task_id") != selection["task_id"] {
		t.Fatal(receipt)
	}
	stable := disk()
	other.failed("project_fill_dates", rawArgs(t, args))
	confirmed := other.done("query", fmt.Sprintf(`{"id":%q}`, selection["task_id"]))
	if get(t, confirmed, "entities", 0, "values", "due") != selection["due"] || !bytes.Equal(stable, disk()) {
		t.Fatal(confirmed)
	}
}

func TestProjectCalendarRejectsUnknownAndMixedInputs(t *testing.T) {
	s, goal := projectScheduleSession(t, t.TempDir())
	projectTask(t, s, goal, "First", 1)
	for _, field := range []string{
		`"weekdays":[]`, `"weekdays":[6,6]`, `"weekdays":[0]`, `"daily_minutes":0`,
		`"daily_minutes":1.5`, `"daily_minutes":60,"daily_minutes":120`, `"compare_minutes":240`,
		`"days_off":["2026-11-10",null]`, `"start":"2026-11-09"`, `"Start":"2027-01-01"`,
		`"section":"unknown"`, `"offset":-1`, `"revision":null`, `"dates":[]`,
	} {
		s.failed("project_plan", fmt.Sprintf(`{"goal_id":%q,%s}`, goal, field))
	}
	s.failed("project_fill_dates", fmt.Sprintf(`{"goal_id":%q}`, goal))
	r := s.done("project_plan", fmt.Sprintf(`{"goal_id":%q,"section":"ready"}`, goal))
	revision := get(t, r, "revision")
	task := get(t, r, "tasks", 0, "id")
	for _, entry := range []string{
		`"task_id":"wrong"`, `"task_id":"wrong","due":"2026-11-10"`,
		fmt.Sprintf(`"task_id":%q,"due":"2026-11-10","Due":"2026-11-11"`, task),
		fmt.Sprintf(`"task_id":%q,"due":"2026-11-11","due":"2026-11-10"`, task),
	} {
		s.failed("project_fill_dates", fmt.Sprintf(`{"goal_id":%q,"revision":%q,"dates":[{%s}]}`, goal, revision, entry))
	}
}
