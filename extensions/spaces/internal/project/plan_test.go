package project_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/project"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var friday = time.Date(2028, 2, 25, 0, 5, 0, 0, time.FixedZone("east", 9*3600))

type board struct {
	base  *kernel.Base
	space *kernel.Space
	goal  string
}

func startBoard(t *testing.T, due string) board {
	t.Helper()
	b := board{base: &kernel.Base{Format: 1}}
	var err error
	b.space, err = templates.Apply(b.base, "project", "Goals", false, friday)
	if err != nil {
		t.Fatal(err)
	}
	title := "Prepare the launch"
	values := map[string]any{"summary": "private brief"}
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

func (b board) add(t *testing.T, title string, hours float64, needs ...string) string {
	t.Helper()
	values := map[string]any{"goal": b.goal}
	if hours >= 0 {
		values["effort"] = hours
	}
	if len(needs) > 0 {
		values["blocked_by"] = needs
	}
	e, err := b.space.PutEntity(b.base, kernel.EntityInput{Type: "task", Title: &title, Values: values}, friday)
	if err != nil {
		t.Fatal(err)
	}
	return e.ID
}

func (b board) edit(t *testing.T, id string, values map[string]any, status string) {
	t.Helper()
	change := kernel.EntityInput{ID: id, Values: values}
	if status != "" {
		change.Status = &status
	}
	if _, err := b.space.PutEntity(b.base, change, friday); err != nil {
		t.Fatal(err)
	}
}

func (b board) read(t *testing.T, opt project.Options) project.Schedule {
	t.Helper()
	before, _ := json.Marshal(b.base)
	result, err := project.Plan(b.base, b.goal, friday, opt)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(b.base)
	if string(before) != string(after) {
		t.Fatal("preview wrote to the board")
	}
	return result
}

func TestDependencyChainAndSoloScheduleDiffer(t *testing.T) {
	b := startBoard(t, "2028-02-29")
	outline := b.add(t, "Outline", 1)
	draft := b.add(t, "Draft", 3, outline)
	diagrams := b.add(t, "Diagrams", 2, outline)
	publish := b.add(t, "Publish", .5, draft, diagrams)
	r := b.read(t, project.Options{DailyMinutes: 180, CompareMinutes: 240, DaysOff: []string{"2028-02-28"}})
	// A single person has 390 minutes to do. The longest chain takes
	// 270 minutes even if Draft and Diagrams could run together.
	if r.Summary.WorkMinutes != 390 || r.Summary.ChainMinutes != 270 || r.Summary.Ready != 1 || !r.Summary.Complete ||
		r.Summary.Finish != "2028-03-01" || !r.Summary.Late || r.Alternative == nil || r.Alternative.Finish != "2028-02-29" || r.Alternative.Late {
		t.Fatal(r)
	}
	if len(r.Tasks) != 4 || r.Tasks[0].ID != outline || r.Tasks[1].ID != draft || r.Tasks[2].ID != diagrams || r.Tasks[3].ID != publish {
		t.Fatal(r.Tasks)
	}
	var chain []string
	for _, row := range r.Tasks {
		if row.OnChain {
			chain = append(chain, row.ID)
		}
	}
	if !slices.Equal(chain, []string{outline, draft, publish}) {
		t.Fatal(chain)
	}
	if r.Tasks[1].Start != "2028-02-25" || r.Tasks[1].Finish != "2028-02-29" || r.Tasks[2].Finish != "2028-02-29" || r.Tasks[3].Finish != "2028-03-01" {
		t.Fatal(r.Tasks)
	}
	if len(r.Days) != 3 || r.Days[0].Used != 180 || r.Days[1].Used != 180 || r.Days[2].Used != 30 {
		t.Fatal(r.Days)
	}
}

func TestCyclesAndUncertainDependenciesLeaveIndependentWorkUsable(t *testing.T) {
	b := startBoard(t, "2028-03-01")
	first := b.add(t, "Loop 1", 1)
	second := b.add(t, "Loop 2", 1, first)
	b.edit(t, first, map[string]any{"blocked_by": []string{second}}, "")
	next := b.add(t, "After loop", 1, second)
	unknown := b.add(t, "Need estimate", -1)
	slow := b.add(t, "Too precise", .0001)
	outside := b.add(t, "External", 1)
	b.edit(t, outside, map[string]any{"goal": nil}, "")
	wait := b.add(t, "Waiting for someone else", 1, outside)
	dropped := b.add(t, "Canceled task", 1)
	b.edit(t, dropped, nil, "取消")
	stopped := b.add(t, "Check canceled link", 1, dropped)
	done := b.add(t, "Already handled", 1)
	b.edit(t, done, nil, "进行中")
	b.edit(t, done, nil, "完成")
	free := b.add(t, "Can start", .5, done)
	r := b.read(t, project.Options{})
	if r.Summary.Complete || r.Summary.Finish != "" || r.Summary.Active != 8 || r.Summary.Done != 1 || r.Summary.Dropped != 1 || r.Summary.Unscheduled != 7 ||
		r.Summary.CycleGroups != 1 || r.Summary.CycleTasks != 2 || r.Summary.Ready != 1 || len(r.Days) != 1 || r.Days[0].Used != 30 {
		t.Fatal(r)
	}
	rows := map[string]project.Task{}
	for _, n := range r.Tasks {
		rows[n.ID] = n
	}
	if rows[first].Cycle == "" || rows[second].Cycle != rows[first].Cycle || rows[next].Cycle != "" || rows[next].Issue != "blocked_by_unplanned" ||
		rows[unknown].Issue != "missing_effort" || rows[slow].Issue != "invalid_effort" || rows[wait].Issue != "external_dependency" ||
		rows[stopped].Issue != "canceled_dependency" || !rows[free].Ready || rows[free].Finish != "2028-02-25" {
		t.Fatal(rows)
	}
	if _, found := rows[outside]; found {
		t.Fatal("exposed outside task")
	}
	b.edit(t, first, map[string]any{"blocked_by": nil}, "")
	if got := b.read(t, project.Options{}); got.Summary.CycleGroups != 0 || got.Summary.Unscheduled != 4 {
		t.Fatal(got)
	}
}

func TestDeadlinesPromotePrerequisitesWithoutChangingTheirDates(t *testing.T) {
	b := startBoard(t, "2028-02-28")
	long := b.add(t, "Long task", 4)
	early := b.add(t, "Prerequisite", .5)
	urgent := b.add(t, "Review", 1, early)
	b.edit(t, urgent, map[string]any{"due": "2028-02-25"}, "")
	r := b.read(t, project.Options{DailyMinutes: 60, CompareMinutes: 180})
	if r.Tasks[0].ID != early || r.Tasks[1].ID != urgent || r.Tasks[2].ID != long || !r.Tasks[1].Late || r.Summary.LateTasks != 1 ||
		r.Alternative.LateTasks != 0 || !r.Summary.Late || r.Alternative.Late || r.Tasks[0].Due != "" || r.Tasks[1].Due != "2028-02-25" {
		t.Fatal(r)
	}
}

func TestInvalidCalendarAndEditedSchema(t *testing.T) {
	b := startBoard(t, "")
	id := b.add(t, "Work", 2)
	for _, o := range []project.Options{{Start: "2028-02-30"}, {Start: "2028-02-24"}, {DailyMinutes: -1}, {DailyMinutes: 721}, {CompareMinutes: 240}, {Weekdays: []int{0, 1}},
		{Weekdays: []int{1, 1}}, {DaysOff: []string{"2027-02-28"}}, {DaysOff: []string{"2028-02-28", "2028-02-28"}}} {
		if _, err := project.Plan(b.base, b.goal, friday, o); err == nil {
			t.Fatal("accepted", o)
		}
	}
	if _, err := project.Plan(b.base, id, friday, project.Options{}); err == nil {
		t.Fatal("task used as goal")
	}
	for _, typ := range b.space.Types {
		if typ.Key != "task" {
			continue
		}
		for i, prop := range typ.Props {
			if prop.Key == "effort" {
				typ.Props[i].Unit = "days"
			}
		}
	}
	if _, err := project.Plan(b.base, b.goal, friday, project.Options{}); err == nil {
		t.Fatal("assumed hours after unit change")
	}
}
