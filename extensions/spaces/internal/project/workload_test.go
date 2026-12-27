package project_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/project"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func anotherGoal(t *testing.T, b board, title, due string) board {
	t.Helper()
	values := map[string]any{"summary": "private details"}
	if due != "" {
		values["due"] = due
	}
	e, err := b.space.PutEntity(b.base, kernel.EntityInput{Type: "goal", Title: &title, Values: values}, friday)
	if err != nil {
		t.Fatal(err)
	}
	b.goal = e.ID
	return b
}

func combined(t *testing.T, b board, ids []string, opts project.Options) project.Workload {
	t.Helper()
	before, _ := json.Marshal(b.base)
	plan, err := project.PlanWorkload(b.base, ids, friday, opts)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(b.base)
	if string(before) != string(after) {
		t.Fatal("reading shared work mutated the board")
	}
	return plan
}

func forecast(t *testing.T, result project.Workload, id string) project.GoalForecast {
	t.Helper()
	for _, g := range result.Goals {
		if g.GoalID == id {
			return g
		}
	}
	t.Fatal("missing goal", id)
	return project.GoalForecast{}
}

func TestOneCalendarExposesTheShortfallHiddenByTwoIndependentPlans(t *testing.T) {
	a := startBoard(t, "2028-02-25")
	b := anotherGoal(t, a, "Second", "2028-02-25")
	a.add(t, "First", 2)
	b.add(t, "Second", 2)
	opts := project.Options{DailyMinutes: 180, CompareMinutes: 240}
	for _, goal := range []board{a, b} {
		if solo := goal.read(t, opts); solo.Summary.Finish != "2028-02-25" || solo.Summary.Late {
			t.Fatal(solo)
		}
	}
	ids := []string{a.goal, b.goal}
	result := combined(t, a, ids, opts)
	if result.Summary.Finish != "2028-02-28" || result.Summary.LateGoals != 1 || result.Alternative == nil ||
		result.Alternative.Finish != "2028-02-25" || result.Alternative.LateGoals != 0 || len(result.Days) != 2 ||
		result.Days[0].Used != 180 || result.Days[1].Used != 60 || result.WorkMinutes != 240 || !result.Summary.Complete {
		t.Fatal(result)
	}
	if result.Demand.Minimum != 240 || result.Demand.Dated != 2 || result.Demand.Undated != 0 ||
		result.Summary.FirstShortfall != "2028-02-25" || result.Alternative.FirstShortfall != "" || len(result.Deadlines) != 1 {
		t.Fatal(result)
	}
	row := result.Deadlines[0]
	if row.Tasks != 2 || row.Minutes != 240 || row.Workdays != 1 || row.Shortfall != 60 || row.AlternativeShortfall == nil ||
		*row.AlternativeShortfall != 0 || row.Minimum != 240 || row.Capacity != 180 {
		t.Fatal(row)
	}
	slices.Reverse(ids)
	if reversed := combined(t, a, ids, opts); !reflect.DeepEqual(result, reversed) || ids[0] != b.goal {
		t.Fatal("selection order changed the forecast")
	}
}

func TestSelectedGoalResolvesDependenciesAndInheritsTheEarliestDeadline(t *testing.T) {
	a := startBoard(t, "")
	b := anotherGoal(t, a, "Final", "2028-02-28")
	c := anotherGoal(t, a, "Other", "2028-03-01")
	c.add(t, "Long unrelated job", 5)
	blocker := a.add(t, "Write notes", 1)
	final := b.add(t, "Deliver", 1.5, blocker)
	b.edit(t, final, map[string]any{"due": "2028-02-25"}, "")
	ids := []string{a.goal, b.goal, c.goal}
	opts := project.Options{DailyMinutes: 120, CompareMinutes: 150}
	got := combined(t, a, ids, opts)
	if got.CrossLinks != 1 || got.Ready != 2 || len(got.Tasks) != 3 || got.Tasks[0].ID != blocker || got.Tasks[1].ID != final ||
		!got.Tasks[0].Ready || got.Tasks[1].Ready || got.Tasks[0].Deadline != "2028-02-25" ||
		got.Tasks[0].CanFill || got.Tasks[1].GoalID != b.goal || !slices.Equal(got.Tasks[1].Across, []string{blocker}) {
		t.Fatal(got)
	}
	if len(got.Deadlines) != 2 || got.Deadlines[0].Minutes != 150 || got.Deadlines[1].Minutes != 450 ||
		got.Demand.Minimum != 150 || got.Demand.Dated != 3 || got.Summary.LateTasks != 1 || got.Summary.LateGoals != 0 ||
		got.Alternative.LateTasks != 0 || got.Alternative.Finish != "2028-02-29" {
		t.Fatal(got)
	}
	if g := forecast(t, got, b.goal); g.Primary.Finish != "2028-02-28" || g.Primary.Late || g.Primary.LateTasks != 1 ||
		g.Alternative == nil || g.Alternative.Finish != "2028-02-25" {
		t.Fatal(g)
	}
	if g := forecast(t, got, a.goal); g.Primary.Finish != "2028-02-25" || g.CrossLinks != 0 {
		t.Fatal(g)
	}
	if solo := b.read(t, opts); solo.Summary.Complete || solo.Tasks[0].Issue != "external_dependency" {
		t.Fatal("a standalone forecast included a different goal")
	}
}

func TestIncompleteGoalsDoNotHideOtherGoalsOrLeakExcludedRecords(t *testing.T) {
	a := startBoard(t, "2028-02-26")
	b := anotherGoal(t, a, "Review", "2028-02-27")
	c := anotherGoal(t, a, "Independent", "2028-02-28")
	outside := anotherGoal(t, a, "Not selected", "2028-02-25")
	open := outside.add(t, "External private title", 2)
	first := a.add(t, "Draft", 1)
	second := b.add(t, "Review", 1, first)
	a.edit(t, first, map[string]any{"blocked_by": []string{second}}, "")
	after := b.add(t, "After the loop", 1, first)
	missing := a.add(t, "Still estimating", -1)
	external := a.add(t, "External wait", 2, open)
	c.add(t, "Independent", 1.5)
	ids := []string{a.goal, b.goal, c.goal}
	r := combined(t, a, ids, project.Options{DailyMinutes: 60, CompareMinutes: 120})
	if r.CycleGroups != 1 || r.Summary.Complete || r.Summary.Finish != "" || r.Summary.Unscheduled != 5 ||
		r.Demand.Blocked != 5 || r.Demand.Minimum != 0 || r.Demand.Dated != 1 || r.Deadlines[0].Minutes != 90 ||
		r.Alternative.Complete || r.CrossLinks != 3 {
		t.Fatal(r)
	}
	byID := map[string]project.WorkTask{}
	for _, task := range r.Tasks {
		byID[task.ID] = task
	}
	if byID[first].Cycle == "" || byID[first].Cycle != byID[second].Cycle || byID[after].Issue != "blocked_by_unplanned" ||
		byID[after].Cycle != "" || byID[missing].Issue != "missing_effort" || byID[external].External != 1 ||
		byID[external].Issue != "external_dependency" || len(byID[external].Across) != 0 {
		t.Fatal(r)
	}
	if g := forecast(t, r, c.goal); !g.Primary.Complete || g.Primary.Finish != "2028-02-28" || g.Alternative.Finish != "2028-02-25" {
		t.Fatal(g)
	}
	if g := forecast(t, r, b.goal); g.Primary.Complete || g.Primary.Finish != "" || g.Primary.Unscheduled != 2 {
		t.Fatal(g)
	}
	raw, _ := json.Marshal(r)
	for _, private := range []string{"Not selected", "External private title", "private brief", "private details"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("exposed unselected or private content", private)
		}
	}
	outside.add(t, "Independent external work", 4)
	unchanged := combined(t, a, ids, project.Options{DailyMinutes: 60, CompareMinutes: 120})
	if unchanged.Revision != r.Revision {
		t.Fatal("unrelated record invalidated the forecast")
	}
}

func TestWorkdayBoundsDistinguishUnknownCapacityFromZero(t *testing.T) {
	a := startBoard(t, "2028-02-27")
	b := anotherGoal(t, a, "Later", "2030-01-01")
	a.add(t, "Before any workday", 1)
	b.add(t, "Outside the calendar", 2)
	r := combined(t, a, []string{a.goal, b.goal}, project.Options{DaysOff: []string{"2028-02-25"}, CompareMinutes: 60})
	if r.Demand.NoWorkday != 1 || r.Demand.Beyond != 1 || r.Demand.Minimum != 0 || r.Summary.FirstShortfall != "2028-02-27" ||
		r.Deadlines[0].Workdays != 0 || r.Deadlines[0].Shortfall != 60 || *r.Deadlines[0].AlternativeShortfall != 60 ||
		!r.Deadlines[1].Beyond || r.Deadlines[1].DeadlineCapacity != nil || r.Deadlines[1].Minutes != 180 {
		t.Fatal(r)
	}
	raw, _ := json.Marshal(r.Deadlines[1])
	if strings.Contains(string(raw), "shortfall_minutes") || strings.Contains(string(raw), "working_days") {
		t.Fatal("unknown looked free", string(raw))
	}
}

func TestMinimumDailyMinutesRoundUpAndUseOnlyDatedWork(t *testing.T) {
	a := startBoard(t, "2028-02-29")
	b := anotherGoal(t, a, "Flexible", "")
	a.add(t, "First", 1.25)
	a.add(t, "Second", 1.5)
	b.add(t, "Optional work", 4)
	opts := project.Options{DailyMinutes: 82, CompareMinutes: 83, DaysOff: []string{"2028-02-28"}}
	r := combined(t, a, []string{b.goal, a.goal}, opts)
	if r.Demand.Dated != 2 || r.Demand.Undated != 1 || r.Demand.Minimum != 83 || r.Demand.ExceedsLimit ||
		r.Deadlines[0].Workdays != 2 || r.Deadlines[0].Shortfall != 1 || *r.Deadlines[0].AlternativeShortfall != 0 ||
		r.Summary.LateGoals != 1 || r.Alternative.LateGoals != 0 || r.Summary.FirstShortfall != "2028-02-29" {
		t.Fatal(r)
	}
	if g := forecast(t, r, a.goal); g.Primary.Finish != "2028-03-01" || g.Alternative.Finish != "2028-02-29" {
		t.Fatal(g)
	}
}

func TestLargeDeadlineDemandIsNeverClampedToThePlannerLimit(t *testing.T) {
	a := startBoard(t, "2028-02-25")
	b := anotherGoal(t, a, "Later", "")
	a.add(t, "Long job", 16)
	b.add(t, "Beyond the schedule", 9000)
	r := combined(t, a, []string{a.goal, b.goal}, project.Options{DailyMinutes: 720})
	if r.Demand.Minimum != 960 || !r.Demand.ExceedsLimit || r.Summary.Complete || r.Summary.Unscheduled != 1 ||
		r.Summary.Finish != "" || r.Tasks[1].Issue != "past_horizon" || r.Tasks[1].Start == "" ||
		!forecast(t, r, a.goal).Primary.Complete || forecast(t, r, b.goal).Primary.Complete {
		t.Fatal(r.Summary, r.Demand)
	}
}

func TestSharedWorkloadScopeAndApprovalAreDistinct(t *testing.T) {
	a := startBoard(t, "")
	b := anotherGoal(t, a, "Second", "")
	first := a.add(t, "One", 1)
	b.add(t, "Two", 1)
	invalid := [][]string{{}, {a.goal}, {a.goal, a.goal}, {a.goal, first}, {a.goal, "unknown"}, {a.goal, ""}, make([]string, project.MaxWorkloadGoals+1)}
	for _, ids := range invalid {
		if _, err := project.PlanWorkload(a.base, ids, friday, project.Options{}); !errors.Is(err, project.ErrWorkload) {
			t.Fatal(ids, err)
		}
	}
	ids := []string{a.goal, b.goal}
	r := combined(t, a, ids, project.Options{})
	if len(r.Revision) != 64 || r.Demand.Minimum != 0 || r.Demand.Undated != 2 {
		t.Fatal(r)
	}
	if _, err := project.Apply(a.base, a.goal, friday, project.Options{}, r.Revision, []project.Choice{{TaskID: first, Due: "2028-02-25"}}); !errors.Is(err, project.ErrStale) {
		t.Fatal(err)
	}
	tomorrow := friday.Add(24 * time.Hour)
	next, err := project.PlanWorkload(a.base, ids, tomorrow, project.Options{})
	if err != nil || r.Revision == next.Revision {
		t.Fatal(next, err)
	}
	if _, err := project.PlanWorkload(a.base, ids, friday, project.Options{CompareMinutes: 240}); !errors.Is(err, project.ErrCalendar) {
		t.Fatal(err)
	}
}

func TestWorkloadRejectsAnotherSpaceOrClosedGoal(t *testing.T) {
	first := startBoard(t, "")
	second := anotherGoal(t, first, "Closed", "")
	second.edit(t, second.goal, nil, "已放弃")
	if _, err := project.PlanWorkload(first.base, []string{first.goal, second.goal}, friday, project.Options{}); !errors.Is(err, project.ErrWorkload) {
		t.Fatal(err)
	}
	other, err := templates.Apply(first.base, "project", "Other board", false, friday)
	if err != nil {
		t.Fatal(err)
	}
	goal := anotherGoal(t, board{base: first.base, space: other}, "Unrelated", "")
	if _, err := project.PlanWorkload(first.base, []string{first.goal, goal.goal}, friday, project.Options{}); !errors.Is(err, project.ErrWorkload) {
		t.Fatal(err)
	}
}

func TestSharedPrerequisiteConsumesOneBlockAndTheMinimumMeetsEveryDeadline(t *testing.T) {
	a := startBoard(t, "2028-02-29")
	b := anotherGoal(t, a, "Second", "2028-02-28")
	c := anotherGoal(t, a, "Third", "2028-03-01")
	common := a.add(t, "Shared", 1)
	first := b.add(t, "Review", 2, common)
	second := c.add(t, "Publish", 2.5, common)
	c.add(t, "Archive", .5, first, second)
	ids := []string{a.goal, b.goal, c.goal}
	initial := combined(t, a, ids, project.Options{DailyMinutes: 60})
	// 180 minutes by Monday over two days, then 360 by Wednesday
	// over four. The shared hour is charged once.
	if initial.Demand.Minimum != 90 || initial.CrossLinks != 3 || initial.WorkMinutes != 360 || initial.Active != 4 ||
		len(initial.Deadlines) != 2 || initial.Deadlines[0].Tasks != 2 || initial.Deadlines[1].Tasks != 4 {
		t.Fatal(initial)
	}
	r := combined(t, a, ids, project.Options{DailyMinutes: initial.Demand.Minimum, CompareMinutes: initial.Demand.Minimum - 1})
	if r.Summary.LateGoals != 0 || r.Summary.FirstShortfall != "" || r.Alternative.LateGoals == 0 || r.Alternative.FirstShortfall != "2028-02-28" {
		t.Fatal(r)
	}
	owners := map[string]string{}
	pending := map[string]int{}
	dependencies := map[string][]string{}
	for _, task := range r.Tasks {
		owners[task.ID] = task.GoalID
		pending[task.ID] = task.Minutes
		dependencies[task.ID] = task.WaitingFor
	}
	for _, d := range r.Days {
		used := 0
		for _, block := range d.Work {
			for _, need := range dependencies[block.TaskID] {
				if pending[need] != 0 {
					t.Fatal("early start", block, need)
				}
			}
			if owners[block.TaskID] != block.GoalID || block.Minutes <= 0 {
				t.Fatal(block)
			}
			pending[block.TaskID] -= block.Minutes
			used += block.Minutes
		}
		if used != d.Used || used > 90 {
			t.Fatal(d)
		}
	}
	for id, left := range pending {
		if left != 0 {
			t.Fatal(id, left)
		}
	}
}
