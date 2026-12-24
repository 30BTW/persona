package rolepipeline

import (
	"testing"

	"pgregory.net/rapid"
)

// The plan tells one task for the to-do, tells that it has none, or tells nothing. Checked against the rule counted out:
// one name, else one reservation, else the only task of a plan that names and reserves nobody.
func TestRapidMatchPlanTaskIndex(t *testing.T) {
	type task struct {
		todo, reserved string
		skipped        bool
	}
	names, reserves := rapid.SampledFrom([]string{"", "", "", "mine", "other"}), rapid.SampledFrom([]string{"", "mine", "mine", "other"})
	rapid.Check(t, func(t *rapid.T) {
		tasks := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) task {
			return task{names.Draw(t, "todo"), reserves.Draw(t, "reserved"), rapid.Bool().Draw(t, "skipped")}
		}), 0, 4).Draw(t, "tasks")
		var naming, reservations []int
		for i, task := range tasks {
			if task.todo == "mine" {
				naming = append(naming, i)
			} else if task.todo == "" && task.reserved == "mine" {
				reservations = append(reservations, i)
			}
		}
		free := len(tasks) == 1 && tasks[0].todo == "" && !tasks[0].skipped // the only task, and it names nobody
		wantIndex, wantNamed, wantClear := -1, len(naming) > 0, true
		switch {
		case len(naming) == 1:
			wantIndex = naming[0]
		case len(naming) > 1, len(naming) == 0 && len(reservations) > 1:
			wantClear = false
		case len(reservations) == 1:
			wantIndex = reservations[0]
		case free && tasks[0].reserved == "other":
			wantClear = false
		case free:
			wantIndex = 0
		}
		index, named, clear := MatchPlanTaskIndex("mine", len(tasks), func(i int) (string, string, bool) {
			return tasks[i].todo, tasks[i].reserved, tasks[i].skipped
		})
		if index != wantIndex || named != wantNamed || clear != wantClear {
			t.Fatalf("%+v: got %d, %v, %v; want %d, %v, %v", tasks, index, named, clear, wantIndex, wantNamed, wantClear)
		}
	})
}
