package project_test

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/project"
)

func TestSmallProjectSchedulesConserveEffortAndRespectEveryEdge(t *testing.T) {
	random := rand.New(rand.NewPCG(17, 24))
	for example := range 32 {
		b := startBoard(t, "2028-03-21")
		var ids []string
		duration := map[string]int{}
		needs := map[string][]string{}
		for i := range 2 + random.IntN(10) {
			var deps []string
			for _, id := range ids {
				if random.IntN(3) == 0 {
					deps = append(deps, id)
				}
			}
			minutes := 15 * (1 + random.IntN(12))
			id := b.add(t, fmt.Sprintf("Task %d", i), float64(minutes)/60, deps...)
			duration[id] = minutes
			needs[id] = deps
			ids = append(ids, id)
		}
		budget := 45 + random.IntN(180)
		o := project.Options{DailyMinutes: budget, Weekdays: []int{6, 5, 1, 2, 3}, DaysOff: []string{"2028-03-01", "2028-02-26"}}
		result := b.read(t, o)
		if !result.Summary.Complete || len(result.Tasks) != len(ids) {
			t.Fatal(example, result)
		}
		positions := map[string]int{}
		for index, n := range result.Tasks {
			positions[n.ID] = index
			for _, id := range needs[n.ID] {
				if _, seen := positions[id]; !seen {
					t.Fatalf("%s came before its prerequisite %s", n.ID, id)
				}
			}
		}
		spent := map[string]int{}
		minutes := 0
		for _, day := range result.Days {
			d, err := time.Parse(time.DateOnly, day.Date)
			if err != nil || d.Weekday() == time.Sunday || d.Weekday() == time.Thursday || slices.Contains(o.DaysOff, day.Date) {
				t.Fatal(day)
			}
			daily := 0
			for _, line := range day.Work {
				for _, pre := range needs[line.TaskID] {
					if spent[pre] != duration[pre] {
						t.Fatal("overlapping dependencies", day)
					}
				}
				if line.Minutes <= 0 {
					t.Fatal("empty work block")
				}
				daily += line.Minutes
				spent[line.TaskID] += line.Minutes
			}
			if daily != day.Used || daily > budget {
				t.Fatal(day)
			}
			minutes += daily
		}
		if !reflect.DeepEqual(spent, duration) || minutes != result.Summary.WorkMinutes {
			t.Fatal(spent, duration)
		}
		// An independent recursive walk is small enough for these fixtures.
		var longest func(string) int
		longest = func(id string) int {
			previous := 0
			for _, p := range needs[id] {
				previous = max(previous, longest(p))
			}
			return duration[id] + previous
		}
		expected := 0
		for _, id := range ids {
			expected = max(expected, longest(id))
		}
		if result.Summary.ChainMinutes != expected {
			t.Fatal(expected, result.Summary)
		}
		slices.Reverse(b.space.Entities)
		if reordered := b.read(t, o); !reflect.DeepEqual(result, reordered) {
			t.Fatalf("entity order changed schedule %d", example)
		}
	}
}

func TestWindowExhaustionCannotClaimCompletionOrOfferAnUnfinishedDate(t *testing.T) {
	b := startBoard(t, "2028-04-30")
	initial := b.add(t, "First", .25)
	b.add(t, "Beyond this year", 500, initial)
	plan := b.read(t, project.Options{DailyMinutes: 15, Weekdays: []int{7}})
	if plan.Summary.Complete || plan.Summary.Finish != "" || plan.Summary.Unscheduled != 1 || plan.Summary.Proposed != 1 ||
		plan.Tasks[1].CanFill || plan.Tasks[1].Issue != "past_horizon" || plan.Tasks[1].Finish != "" || plan.Tasks[0].Finish != "2028-02-27" {
		t.Fatal(plan.Summary)
	}
	if _, err := project.Apply(b.base, b.goal, friday, plan.Calendar, plan.Revision, []project.Choice{{TaskID: plan.Tasks[1].ID, Due: "2028-03-01"}}); err == nil {
		t.Fatal("invented end date")
	}
}

func TestScheduleKeepsBoardDataPrivateAndOtherGoalsIndependent(t *testing.T) {
	b := startBoard(t, "")
	first := b.add(t, "Draft", 1)
	prerequisite := b.add(t, "Other work", 2)
	b.edit(t, prerequisite, map[string]any{"goal": nil}, "")
	original := b.read(t, project.Options{})
	b.edit(t, prerequisite, map[string]any{"effort": 3}, "")
	after := b.read(t, project.Options{})
	if !reflect.DeepEqual(original, after) {
		t.Fatal("unrelated edit changed the scope")
	}
	if len(after.Tasks) != 1 || after.Tasks[0].ID != first {
		t.Fatal(after)
	}
}
