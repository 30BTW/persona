package project_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/project"
)

func TestSavingOnlySelectedNewDatesIsAtomic(t *testing.T) {
	b := startBoard(t, "2028-03-12")
	first := b.add(t, "Prepare", 2)
	second := b.add(t, "Publish", 2, first)
	fixed := b.add(t, "Hand over", 1, second)
	b.edit(t, fixed, map[string]any{"due": "2028-03-01"}, "")
	options := project.Options{DailyMinutes: 120}
	preview := b.read(t, options)
	if preview.Summary.Proposed != 2 || len(preview.Revision) != 64 {
		t.Fatal(preview)
	}
	choice := project.Choice{TaskID: first, Due: "2028-02-25"}
	stable, _ := json.Marshal(b.base)
	for _, choices := range [][]project.Choice{
		nil, {choice, choice}, {choice, {TaskID: fixed, Due: "2028-02-29"}},
		{choice, {TaskID: second, Due: "2028-03-01"}}, {choice, {TaskID: "other", Due: "2028-02-28"}},
	} {
		if _, err := project.Apply(b.base, b.goal, friday, options, preview.Revision, choices); err == nil {
			t.Fatalf("accepted %v", choices)
		}
		if after, _ := json.Marshal(b.base); string(stable) != string(after) {
			t.Fatal("failed change left partial dates")
		}
	}
	receipt, err := project.Apply(b.base, b.goal, friday.Add(time.Hour), options, preview.Revision, []project.Choice{choice})
	if err != nil || !slices.Equal(receipt.Saved, []project.Choice{choice}) {
		t.Fatal(receipt, err)
	}
	for id, want := range map[string]string{b.goal: "2028-03-12", first: "2028-02-25", second: "", fixed: "2028-03-01"} {
		_, e, err := b.base.Find(id)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := e.Values["due"].(string); got != want {
			t.Fatalf("%s due %s want %s", id, got, want)
		}
	}
	if _, err := project.Apply(b.base, b.goal, friday, options, preview.Revision, []project.Choice{choice}); err == nil {
		t.Fatal("accepted an old selection")
	}
}

func TestScheduleRevisionCoversRelevantChangesAndTheLocalDay(t *testing.T) {
	for _, edit := range []string{"effort", "status", "deadline", "dependency", "date", "budget", "day off", "title"} {
		t.Run(edit, func(t *testing.T) {
			b := startBoard(t, "")
			first := b.add(t, "Outline", .5)
			next := b.add(t, "Draft", 1)
			req := project.Options{}
			now := friday
			p := b.read(t, req)
			switch edit {
			case "effort":
				b.edit(t, next, map[string]any{"effort": 2}, "")
			case "status":
				b.edit(t, next, nil, "进行中")
			case "deadline":
				b.edit(t, b.goal, map[string]any{"due": "2028-04-05"}, "")
			case "dependency":
				b.edit(t, next, map[string]any{"blocked_by": []string{first}}, "")
			case "date":
				now = friday.AddDate(0, 0, 1)
			case "budget":
				req.DailyMinutes = 180
			case "day off":
				req.DaysOff = []string{"2028-03-01"}
			case "title":
				b.add(t, "New task", .25)
			}
			_, err := project.Apply(b.base, b.goal, now, req, p.Revision, []project.Choice{{TaskID: first, Due: "2028-02-25"}})
			if err == nil {
				t.Fatal("accepted stale revision")
			}
		})
	}
}

func TestApprovedCalendarIsBoundToTheLocalDayAtExecution(t *testing.T) {
	b := startBoard(t, "")
	id := b.add(t, "Prepare", .25)
	chosen := []project.Choice{{TaskID: id, Due: "2028-02-25"}}
	request := project.Options{Start: "2028-02-25"}
	p := b.read(t, request)
	// The same instant is Thursday in UTC and Friday at this home.
	if _, err := project.Apply(b.base, b.goal, friday.UTC(), request, p.Revision, chosen); err == nil {
		t.Fatal("accepted a different local day")
	}
	receipt, err := project.Apply(b.base, b.goal, friday, request, p.Revision, chosen)
	if err != nil || len(receipt.Saved) != 1 {
		t.Fatal(receipt, err)
	}
	_, edited, err := b.base.Find(id)
	if err != nil || !edited.Updated.Equal(friday) || edited.Updated.Location() != time.UTC {
		t.Fatal(err, edited)
	}
}

func TestTaskOutsideHorizonNeverReceivesAProposedDate(t *testing.T) {
	b := startBoard(t, "")
	first := b.add(t, "Years of work", 10000)
	next := b.add(t, "Only after", 1, first)
	p := b.read(t, project.Options{})
	if p.Summary.Proposed != 0 || p.Summary.Finish != "" || p.Tasks[1].ID != next || p.Tasks[1].Start != "" || p.Tasks[1].CanFill {
		t.Fatal(p.Summary, p.Tasks)
	}
}
