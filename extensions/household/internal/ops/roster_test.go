package ops

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
)

func TestRosterApplyAcceptsOnlyExactSelectedPairs(t *testing.T) {
	b := newBase()
	id1 := create(t, b, model.TChore, "Towels", map[string]any{"every": 2, "next": string(today), "minutes": 15, "note": "private note"}).ID
	id2 := create(t, b, model.TChore, "Vacuum", map[string]any{"next": string(today), "minutes": 20}).ID
	fixed := create(t, b, model.TChore, "Bins", map[string]any{"who": "A", "next": string(today.Add(1)), "minutes": 15}).ID
	req := rules.RosterRequest{Days: 4, People: []rules.Participant{{Name: "A", Daily: 30}, {Name: "B", Daily: 35}}}
	before := homeOf(t, b)
	plan, err := rules.PlanRoster(before, today, req)
	if err != nil || !plan.CanAssign {
		t.Fatal(err, plan)
	}
	selected := Assignment{ChoreID: id1}
	for _, row := range plan.Chores {
		if row.ID == id1 {
			selected.Person = row.Proposed
		}
	}
	prior := snapshot(t, b)
	for _, invalid := range [][]Assignment{
		nil, {selected, selected}, {{ChoreID: id2, Person: "not a participant"}},
		{selected, {ChoreID: fixed, Person: "B"}}, {selected, {ChoreID: "missing", Person: "A"}},
	} {
		if _, err := AssignChores(b, req, plan.Revision, invalid, now, shanghai); err == nil {
			t.Fatal("accepted", invalid)
		}
		if snapshot(t, b) != prior {
			t.Fatal("partially assigned a chore")
		}
	}
	if _, err := AssignChores(b, req, plan.Revision, []Assignment{selected}, now.AddDate(0, 0, 1), shanghai); err == nil {
		t.Fatal("approved after midnight")
	}
	saved, err := AssignChores(b, req, plan.Revision, []Assignment{selected}, now, shanghai)
	if err != nil || len(saved.Updated) != 1 || saved.Updated[0].ChoreID != id1 || saved.Updated[0].Person != selected.Person || saved.Updated[0].Occurrences != 2 {
		t.Fatal(err, saved)
	}
	after := homeOf(t, b)
	before.Chores[0].Who = selected.Person
	if !reflect.DeepEqual(before, after) {
		t.Fatal("unexpected non-owner change", after)
	}
	if _, err := AssignChores(b, req, plan.Revision, []Assignment{selected}, now, shanghai); err == nil {
		t.Fatal("accepted stale schedule")
	}
	if _, err := ChoreDone(b, id1, now, shanghai); err != nil {
		t.Fatal(err)
	}
	completed := homeOf(t, b).Chores[0]
	if completed.Next != today.Add(2) || completed.Last != today || completed.Who != selected.Person {
		t.Fatal(completed)
	}
}

func TestRosterRejectsReassignmentAfterAnotherPersonTakesTheJob(t *testing.T) {
	b := newBase()
	id := create(t, b, model.TChore, "Sweep", map[string]any{"minutes": 15, "next": string(today)}).ID
	req := rules.RosterRequest{Days: 1, People: []rules.Participant{{Name: "A", Daily: 25}}}
	p, err := rules.PlanRoster(homeOf(t, b), today, req)
	if err != nil {
		t.Fatal(err)
	}
	_, existing, err := b.Find(id)
	if err != nil {
		t.Fatal(err)
	}
	existing.Values["who"] = "B"
	fixed := snapshot(t, b)
	if _, err := AssignChores(b, req, p.Revision, []Assignment{{ChoreID: id, Person: "A"}}, now, shanghai); err == nil || fixed != snapshot(t, b) {
		t.Fatal("overwrote existing owner")
	}
}
