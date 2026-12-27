package rules

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
)

const rosterDay model.Day = "2028-02-28"

func householdPeople() RosterRequest {
	return RosterRequest{Days: 4, People: []Participant{
		{Name: "A", Daily: 45, Away: []model.Day{rosterDay.Add(1)}},
		{Name: "B", Daily: 40},
	}}
}

func rosterHome() *model.Home {
	return &model.Home{Chores: []model.Chore{
		{ID: "first", Title: "Dishes", Minutes: 20, Every: 1, Next: rosterDay.Add(-3), Note: "private note"},
		{ID: "second", Title: "Wash towels", Minutes: 30, Every: 1.5, Next: rosterDay},
		{ID: "fixed", Title: "Plants", Who: "B", Minutes: 15, Next: rosterDay, PlaceID: "private place"},
		{ID: "hidden", Title: "private future job", Minutes: 8, Next: rosterDay.Add(4)},
		{ID: "undated", Title: "private someday", Minutes: 15},
	}}
}

func previewRoster(t *testing.T, h *model.Home, q RosterRequest) Roster {
	t.Helper()
	input, _ := json.Marshal(h)
	request, _ := json.Marshal(q)
	p, err := PlanRoster(h, rosterDay, q)
	if err != nil {
		t.Fatal(err)
	}
	now, _ := json.Marshal(h)
	args, _ := json.Marshal(q)
	text, _ := json.Marshal(p)
	if string(input) != string(now) || string(request) != string(args) || len(p.Revision) != 64 || strings.Contains(string(text), "private") {
		t.Fatal("roster changed its input, omitted revision or exposed unrelated content")
	}
	return p
}

func rosterItem(t *testing.T, p Roster, id string) ChoreLine {
	t.Helper()
	for _, r := range p.Chores {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("missing chore %s", id)
	return ChoreLine{}
}

func TestRosterProtectsExistingAssignmentsAndEveryOccurrence(t *testing.T) {
	h := rosterHome()
	q := householdPeople()
	p := previewRoster(t, h, q)
	if p.Through != "2028-03-02" || p.Undated != 1 || p.Scheduled != 3 || p.Occurrences != 7 || p.Proposed != 2 || p.Minutes != 155 || !p.CanAssign || !p.Complete {
		t.Fatal(p)
	}
	first := rosterItem(t, p, "first")
	if first.Proposed != "B" || first.Overdue != 3 || !slices.Equal(first.Dates, []model.Day{"2028-02-28", "2028-02-29", "2028-03-01", "2028-03-02"}) {
		t.Fatal(first)
	}
	second := rosterItem(t, p, "second")
	if second.Proposed != "A" || !slices.Equal(second.Dates, []model.Day{"2028-02-28", "2028-03-01"}) {
		t.Fatal(second)
	}
	if steady := rosterItem(t, p, "fixed"); steady.Proposed != "" || steady.Owner != "B" {
		t.Fatal(steady)
	}
	if p.People[0].Days[1].Available != 0 || p.People[0].ProposedMinutes != 60 || p.People[1].Days[0].Remaining != 5 ||
		p.People[1].ExistingMinutes != 15 || p.People[1].ProposedMinutes != 80 {
		t.Fatal(p.People)
	}
	slices.Reverse(h.Chores)
	if !reflect.DeepEqual(p, previewRoster(t, h, q)) {
		t.Fatal("record order changed suggestions")
	}
}

func TestRosterBalancesByAvailableTimeAndAvoidsStrandingWork(t *testing.T) {
	h := &model.Home{Chores: []model.Chore{
		{ID: "a", Title: "Kitchen", Minutes: 20, Next: rosterDay},
		{ID: "b", Title: "Garden", Minutes: 40, Next: rosterDay},
	}}
	req := RosterRequest{Days: 2, People: []Participant{{Name: "A", Daily: 45}, {Name: "B", Daily: 20}}}
	plan := previewRoster(t, h, req)
	if plan.Proposed != 2 || rosterItem(t, plan, "a").Proposed != "B" || rosterItem(t, plan, "b").Proposed != "A" {
		t.Fatal(plan)
	}
	req.People[1].Daily = 60
	req.People[0].Daily = 60
	h.Chores[1].Minutes = 20
	balanced := previewRoster(t, h, req)
	if balanced.People[0].ProposedMinutes != 20 || balanced.People[1].ProposedMinutes != 20 {
		t.Fatal(balanced.People)
	}
}

func TestRosterNeverFillsUnknownOrOverloadedDays(t *testing.T) {
	h := &model.Home{Chores: []model.Chore{
		{ID: "a", Title: "Clean", Who: "A", Next: rosterDay},
		{ID: "b", Title: "Wash", Who: "B", Next: rosterDay, Minutes: 40.2},
		{ID: "c", Title: "Outside", Who: "private guest", Next: rosterDay, Minutes: 20},
		{ID: "d", Title: "Trash", Next: rosterDay, Minutes: 5},
		{ID: "e", Title: "Fold", Next: rosterDay.Add(1), Minutes: 15},
		{ID: "f", Title: "Laundry", Next: rosterDay.Add(2), Minutes: 0},
	}}
	p := previewRoster(t, h, householdPeople())
	if p.Complete || p.Proposed != 1 || p.People[0].Days[0].Unknown != 1 || p.People[0].Days[0].Remaining != 0 ||
		p.People[1].Days[0].Over != 1 || p.People[1].Days[0].Remaining != 0 || rosterItem(t, p, "d").Issue != "no_capacity" ||
		rosterItem(t, p, "c").Issue != "outside_roster" || rosterItem(t, p, "e").Proposed != "B" || rosterItem(t, p, "f").Issue != "unknown_duration" {
		t.Fatal(p)
	}
}

func TestRosterValidationAndBoundedSearch(t *testing.T) {
	h := rosterHome()
	for _, mutate := range []func(*RosterRequest){
		func(r *RosterRequest) { r.Days = 0 }, func(r *RosterRequest) { r.Days = 15 },
		func(r *RosterRequest) { r.People = nil }, func(r *RosterRequest) { r.People[0].Daily = -1 },
		func(r *RosterRequest) { r.People[0].Daily = 721 }, func(r *RosterRequest) { r.People[1].Name = "a" },
		func(r *RosterRequest) { r.People[0].Name = " name" }, func(r *RosterRequest) { r.People[0].Name = "line\nbreak" },
		func(r *RosterRequest) { r.People[0].Name = "x\u202ey" }, func(r *RosterRequest) { r.People[1].Away = []model.Day{"2028-02-30"} },
		func(r *RosterRequest) { r.People[1].Away = []model.Day{rosterDay, rosterDay} },
		func(r *RosterRequest) { r.People[1].Away = []model.Day{rosterDay.Add(4)} },
	} {
		req := householdPeople()
		mutate(&req)
		if _, err := PlanRoster(h, rosterDay, req); err == nil {
			t.Fatalf("accepted %+v", req)
		}
	}
	q := householdPeople()
	q.People[0].Away = nil
	q.People[1].Daily = 45
	h.Chores = nil
	for i := range 12 {
		h.Chores = append(h.Chores, model.Chore{ID: string(rune('a' + i)), Title: "Task", Minutes: 5, Next: rosterDay})
	}
	r := previewRoster(t, h, q)
	if !r.SearchLimited || r.Proposed != 12 || !reflect.DeepEqual(r, previewRoster(t, h, q)) {
		t.Fatal(r)
	}
	if r.People[0].ProposedMinutes != 30 || r.People[1].ProposedMinutes != 30 {
		t.Fatal(r.People)
	}
	for len(h.Chores) <= MaxChores {
		h.Chores = append(h.Chores, h.Chores[0])
	}
	if _, err := PlanRoster(h, rosterDay, q); err == nil {
		t.Fatal("truncated without telling the owner")
	}
}

func TestRosterConservesEveryAssignedMinute(t *testing.T) {
	for sample := range 24 {
		q := householdPeople()
		q.Days = 7
		q.People = append(q.People, Participant{Name: "C", Daily: 30, Away: []model.Day{rosterDay.Add(5)}})
		h := &model.Home{}
		for i := range 9 {
			c := model.Chore{ID: string(rune('a' + i)), Title: "Chore", Minutes: float64(5 + ((i+sample)*7)%28),
				Every: float64(1 + (i*sample+3)%6), Next: rosterDay.Add((i + sample) % 5)}
			if i == 1 {
				c.Who = "B"
			}
			h.Chores = append(h.Chores, c)
		}
		result := previewRoster(t, h, q)
		known, placed, count := 0, 0, 0
		for _, row := range result.Chores {
			if row.Proposed == "" {
				continue
			}
			if row.Owner != "" || row.Issue != "" {
				t.Fatal("invalid assignment", row)
			}
			count++
			placed += len(row.Dates) * row.Minutes
		}
		scheduled := 0
		for _, p := range result.People {
			current, proposed := 0, 0
			for _, day := range p.Days {
				if day.Proposed > 0 && day.Existing+day.Proposed > day.Available {
					t.Fatal(sample, p.Name, day)
				}
				if day.Remaining != max(0, day.Available-day.Existing-day.Proposed) {
					t.Fatal(day)
				}
				current += day.Existing
				proposed += day.Proposed
			}
			if proposed != p.ProposedMinutes || current != p.ExistingMinutes {
				t.Fatal(p)
			}
			scheduled += proposed
			known += current
		}
		if scheduled != placed || count != result.Proposed || known+placed > result.Minutes {
			t.Fatal(sample, result)
		}
	}
}
