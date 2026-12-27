package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// newPlaces is a workspace with two projects and two directions, bound pairwise and turned on.
func newPlaces(t *testing.T) *syncWorld {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	for _, x := range []string{"a", "b"} {
		w.project("proj-"+x, "Project "+x)
		w.direction("dir-"+x, "Direction "+x)
		w.bind("proj-"+x, "dir-"+x)
	}
	return w
}

func (w *syncWorld) try(action string, values map[string]string) error {
	w.a.sync.kicked = true // the test runs the sync itself
	_, err := w.a.syncAction(w.t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: action, Values: values, Locale: "en"}})
	return err
}

func (w *syncWorld) do(action string, values map[string]string) {
	w.t.Helper()
	if err := w.try(action, values); err != nil {
		w.t.Fatal(err)
	}
}

func (w *syncWorld) bind(project, direction string) {
	w.t.Helper()
	w.do("bind-add", map[string]string{"bind_project": project, "bind_direction": direction, "bind_under": "kb-home"})
	w.do("bind-on", map[string]string{"id": project})
}

func (w *syncWorld) linkOf(todoID string) syncLink {
	w.t.Helper()
	for _, l := range w.state().Links {
		if l.TodoID == todoID {
			return l
		}
	}
	w.t.Fatalf("%s is not linked", todoID)
	return syncLink{}
}

func (w *syncWorld) where(todoID string) string {
	d, _ := w.get(todoID, "direction_id").(string)
	return d + "|" + w.in(w.linkOf(todoID).IssueID)
}

func (w *syncWorld) at(todoID, want string) {
	w.t.Helper()
	if got := w.where(todoID); got != want {
		w.t.Fatalf("%s is at %s, want %s", todoID, got, want)
	}
}

func TestBindingIsOffUntilTurnedOn(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.project("proj-a", "Project a")
	w.direction("dir-a", "Direction a")
	w.do("bind-add", map[string]string{"bind_project": "proj-a", "bind_direction": "dir-a"})
	if w.state().Bindings["proj-a"].On {
		t.Fatal("a new binding is on")
	}
	w.todo("todo_1", "Before", map[string]any{"direction_id": "dir-a"})
	w.mustRun()
	w.at("todo_1", "dir-a|")
	w.do("bind-on", map[string]string{"id": "proj-a"})
	w.quiet() // what was linked before stays where it is
	w.at("todo_1", "dir-a|")
	w.todo("todo_2", "After", map[string]any{"direction_id": "dir-a"})
	w.mustRun()
	w.at("todo_2", "dir-a|proj-a")
	if w.count("mutation Project") != 0 {
		t.Fatal("a project was written")
	}
}

func TestBoundItemsInheritTheirPlace(t *testing.T) {
	w := newPlaces(t)
	w.todo("todo_a", "In a", map[string]any{"direction_id": "dir-a"})
	w.todo("todo_b", "In b", map[string]any{"direction_id": "dir-b"})
	w.todo("todo_0", "In none", nil)
	w.issue("issue-a", "From a", "st-todo")
	w.issue("issue-b", "From b", "st-todo")
	w.moveIssue("issue-a", "proj-a")
	w.moveIssue("issue-b", "proj-b")
	w.mustRun()
	w.mustRun()
	w.at("todo_a", "dir-a|proj-a")
	w.at("todo_b", "dir-b|proj-b")
	w.at("todo_0", "|")
	for issue, dir := range map[string]string{"issue-a": "dir-a", "issue-b": "dir-b"} {
		id := w.state().Links[issue].TodoID
		if w.get(id, "direction_id") != dir {
			t.Fatalf("%s: %v", issue, w.todos[id])
		}
		// Without an explicit type the direction's lead could pull it and start an Agent on it.
		if w.get(id, "stored_type") != "personal" {
			t.Fatalf("filed without being marked personal: %v", w.todos[id])
		}
	}
	w.quiet()
}

func TestBoundItemsFollowMoves(t *testing.T) {
	w := newPlaces(t)
	w.todo("todo_1", "Movable", map[string]any{"direction_id": "dir-a"})
	w.mustRun()
	id := w.linkOf("todo_1").IssueID
	w.set("todo_1", "direction_id", "dir-b")
	w.mustRun()
	w.at("todo_1", "dir-b|proj-b")
	w.moveIssue(id, "proj-a")
	w.mustRun()
	w.at("todo_1", "dir-a|proj-a")
	w.moveIssue(id, "")
	w.mustRun()
	w.at("todo_1", "|")
	w.moveIssue(id, "proj-b")
	w.mustRun()
	w.at("todo_1", "dir-b|proj-b")
	w.quiet()
}

func TestBothMovedWaitsForTheOwner(t *testing.T) {
	setup := func(t *testing.T) *syncWorld {
		w := newPlaces(t)
		w.project("proj-c", "Project c")
		w.direction("dir-c", "Direction c")
		w.bind("proj-c", "dir-c")
		w.todo("todo_1", "Pulled apart", map[string]any{"direction_id": "dir-a"})
		w.mustRun()
		w.set("todo_1", "direction_id", "dir-b")
		w.moveIssue(w.linkOf("todo_1").IssueID, "proj-c")
		w.mustRun()
		w.at("todo_1", "dir-b|proj-c")
		if d := w.linkOf("todo_1").Conflicts[fieldPlace]; d != (syncDiffer{"proj-b", "proj-c"}) {
			t.Fatalf("%+v", w.linkOf("todo_1"))
		}
		w.quiet()
		return w
	}
	t.Run("Persona", func(t *testing.T) {
		w := setup(t)
		w.choose(choicePersona + ":" + fieldPlace)
		w.at("todo_1", "dir-b|proj-b")
		w.quiet()
	})
	t.Run("Linear", func(t *testing.T) {
		w := setup(t)
		w.choose(choiceLinear + ":" + fieldPlace)
		w.at("todo_1", "dir-c|proj-c")
		w.quiet()
	})
}

func TestMoveToSomewhereNotBoundIsOnlyShown(t *testing.T) {
	w := newPlaces(t)
	w.project("proj-x", "Not bound")
	w.direction("dir-x", "Not bound")
	w.todo("todo_1", "Wanderer", map[string]any{"direction_id": "dir-a"})
	w.mustRun()
	w.set("todo_1", "direction_id", "dir-x")
	w.mustRun()
	w.at("todo_1", "dir-x|proj-a")
	if len(w.linkOf("todo_1").Hints) != 1 {
		t.Fatalf("%+v", w.linkOf("todo_1"))
	}
	w.choose(choiceKeep + ":" + fieldPlace)
	if len(w.linkOf("todo_1").Hints) != 0 {
		t.Fatal("still shown")
	}
	w.quiet()
	w.at("todo_1", "dir-x|proj-a")
}

func TestUnbindingAndPausingMoveNothing(t *testing.T) {
	for _, action := range []string{"bind-end", "bind-off"} {
		t.Run(action, func(t *testing.T) {
			w := newPlaces(t)
			w.todo("todo_1", "Stays", map[string]any{"direction_id": "dir-a"})
			w.mustRun()
			w.do(action, map[string]string{"id": "proj-a"})
			w.quiet()
			w.at("todo_1", "dir-a|proj-a")
			if len(w.projects) != 2 || w.directions["dir-a"].Ended || len(w.state().Links) != 1 {
				t.Fatal("something was taken away")
			}
			w.set("todo_1", "direction_id", "")
			w.quiet()
			w.at("todo_1", "|proj-a")
			if action == "bind-end" {
				w.bind("proj-a", "dir-a")
			} else {
				w.do("bind-on", map[string]string{"id": "proj-a"})
			}
			w.quiet()
			w.at("todo_1", "|proj-a") // nor does binding again
		})
	}
}

func TestEndingADirectionDoesNotEmptyItsProject(t *testing.T) {
	for name, after := range map[string]func(w *syncWorld){
		"stays ended":   func(*syncWorld) {},
		"current later": func(w *syncWorld) { w.mustRun(); w.edit(func() { w.directions["dir-a"].Ended = false }) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newPlaces(t)
			w.todo("todo_1", "Stays", map[string]any{"direction_id": "dir-a"})
			w.mustRun()
			w.end("dir-a")
			after(w)
			w.mustRun()
			w.quiet()
			w.at("todo_1", "|proj-a")
			if w.directions["dir-a"].Ended {
				w.issue("issue-9", "Made after the end", "st-todo")
				w.moveIssue("issue-9", "proj-a")
				w.mustRun()
				w.quiet()
				if d := w.get(w.state().Links["issue-9"].TodoID, "direction_id"); d != nil && d != "" {
					t.Fatalf("filed under a direction that ended: %v", d)
				}
				if w.state().Bindings["proj-a"].Notice != noticeEnded {
					t.Fatal("not shown")
				}
			}
			w.edit(func() { w.directions["dir-a"].Ended = false })
			w.quiet()
			w.at("todo_1", "|proj-a")
		})
	}
}

func TestArchivingAProjectDoesNotEmptyItsDirection(t *testing.T) {
	w := newPlaces(t)
	w.todo("todo_1", "Stays", map[string]any{"direction_id": "dir-a"})
	w.mustRun()
	id := w.linkOf("todo_1").IssueID
	w.edit(func() { w.projects["proj-a"].ArchivedAt = "2026-12-02T00:00:00Z"; w.issues[id].Project = nil })
	w.quiet()
	w.at("todo_1", "dir-a|")
	if w.state().Bindings["proj-a"].Notice != noticeClosed {
		t.Fatalf("%+v", w.state().Bindings["proj-a"])
	}
	w.todo("todo_2", "Waits", map[string]any{"direction_id": "dir-a"})
	w.mustRun()
	if len(w.state().Links) != 1 {
		t.Fatal("sent into the team without its project")
	}
}

func TestLostAccessPausesAndResumes(t *testing.T) {
	t.Run("project", func(t *testing.T) {
		w := newPlaces(t)
		w.todo("todo_1", "Known", map[string]any{"direction_id": "dir-a"})
		w.mustRun()
		id := w.linkOf("todo_1").IssueID
		gone := w.projects["proj-a"]
		w.edit(func() { delete(w.projects, "proj-a"); w.issues[id].Project = nil }) // as Linear shows it then
		w.todo("todo_2", "New meanwhile", map[string]any{"direction_id": "dir-a"})
		w.todo("todo_3", "Elsewhere", map[string]any{"direction_id": "dir-b"})
		w.mustRun()
		w.at("todo_1", "dir-a|")
		w.at("todo_3", "dir-b|proj-b") // the other binding goes on
		w.set("todo_1", "direction_id", "dir-b")
		w.quiet() // its project only looks empty: nothing is written over it
		w.at("todo_1", "dir-b|")
		if len(w.state().Links) != 2 || w.state().Bindings["proj-a"].Notice != noticeUnseen {
			t.Fatalf("%+v", w.state().Bindings["proj-a"])
		}
		w.edit(func() { w.projects["proj-a"] = gone })
		w.moveIssue(id, "proj-a")
		w.mustRun()
		w.at("todo_1", "dir-b|proj-b")
		w.at("todo_2", "dir-a|proj-a")
		w.quiet()
	})
	t.Run("directions", func(t *testing.T) {
		w := newPlaces(t)
		w.todo("todo_1", "Known", map[string]any{"direction_id": "dir-a"})
		w.mustRun()
		w.edit(func() { w.noLeaders = true })
		w.set("todo_1", "direction_id", "dir-b")
		w.set("todo_1", "title", "Renamed")
		w.todo("todo_2", "New meanwhile", map[string]any{"direction_id": "dir-a"})
		if w.run() == nil {
			t.Fatal("not reported")
		}
		w.at("todo_1", "dir-b|proj-a")
		if len(w.state().Links) != 1 || w.only().Title != "Renamed" {
			t.Fatal("a new item went in without its project, or the rest stopped")
		}
		w.edit(func() { w.noLeaders = false })
		w.mustRun()
		w.at("todo_1", "dir-b|proj-b") // the move made meanwhile is not lost
		w.at("todo_2", "dir-a|proj-a")
	})
	t.Run("team", func(t *testing.T) {
		w := newPlaces(t)
		w.edit(func() { w.projects["proj-a"].Teams.Nodes = []named{{ID: "team-b"}} })
		w.todo("todo_1", "Waits", map[string]any{"direction_id": "dir-a"})
		w.mustRun()
		if len(w.state().Links) != 0 || w.state().Bindings["proj-a"].Notice != noticeTeam {
			t.Fatalf("%+v", w.state())
		}
	})
}

// Names decide nothing: neither a rename nor a second project or direction of the same name.
func TestNamesDecideNothing(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	for _, x := range []string{"1", "2"} {
		w.project("proj-"+x, "Garden")
		w.direction("dir-"+x, "Garden")
		w.bind("proj-"+x, "dir-"+x)
	}
	w.todo("todo_1", "One", map[string]any{"direction_id": "dir-1"})
	w.todo("todo_2", "Two", map[string]any{"direction_id": "dir-2"})
	w.mustRun()
	w.at("todo_1", "dir-1|proj-1")
	w.at("todo_2", "dir-2|proj-2")

	w.edit(func() { w.directions["dir-1"].Name = "Balcony" })
	w.mustRun()
	if w.projects["proj-1"].Name != "Balcony" || w.projects["proj-2"].Name != "Garden" {
		t.Fatalf("%+v %+v", w.projects["proj-1"], w.projects["proj-2"])
	}
	w.edit(func() { w.projects["proj-1"].Name = "Garden" }) // now named as the other one
	w.todo("todo_3", "Three", map[string]any{"direction_id": "dir-1"})
	w.mustRun()
	w.at("todo_3", "dir-1|proj-1")
	if w.directions["dir-1"].Name != "Balcony" || w.projects["proj-1"].Name != "Garden" || w.state().Bindings["proj-1"].ProjectNow != "Garden" {
		t.Fatal("a rename in Linear was written, or not noticed")
	}
	w.quiet()
	w.edit(func() { w.directions["dir-1"].Name = "Roof" }) // both renamed by now: shown, not settled
	w.quiet()
	if w.projects["proj-1"].Name != "Garden" {
		t.Fatal("overwritten")
	}
	w.do("bind-name", map[string]string{"id": "proj-1"})
	w.mustRun()
	if w.projects["proj-1"].Name != "Roof" {
		t.Fatal(w.projects["proj-1"].Name)
	}
	w.edit(func() { w.directions["dir-2"].Name = "password: hunter2" })
	w.mustRun()
	if w.projects["proj-2"].Name != "Garden" || w.state().Bindings["proj-2"].Notice != noticeHeld {
		t.Fatal("a sensitive name was sent")
	}
	w.quiet()
}

func TestAgentWorkKeepsItsDirection(t *testing.T) {
	for name, set := range map[string]map[string]any{
		"task":        {"item_type": "task", "origin": "conv", "direction_id": "dir-a"},
		"handed over": {"direction_id": "dir-a", "handoffs": []any{map[string]any{"kind": "agent"}}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newPlaces(t)
			w.todo("todo_1", "Being worked on", set)
			w.mustRun()
			w.at("todo_1", "dir-a|proj-a")
			before := w.writes()
			w.moveIssue(w.linkOf("todo_1").IssueID, "proj-b")
			w.quiet()
			w.at("todo_1", "dir-a|proj-b")
			if w.writes() != before || len(w.linkOf("todo_1").Hints) != 1 {
				t.Fatalf("%+v", w.linkOf("todo_1"))
			}
			w.choose(choiceLinear + ":" + fieldPlace)
			w.at("todo_1", "dir-a|proj-b")
			w.choose(choicePersona + ":" + fieldPlace)
			w.at("todo_1", "dir-a|proj-a")
		})
	}
}

func TestAMoveUnderWayIsNotOverwritten(t *testing.T) {
	w := newPlaces(t)
	w.todo("todo_1", "Racing", map[string]any{"direction_id": "dir-a"})
	w.mustRun()
	w.moveIssue(w.linkOf("todo_1").IssueID, "proj-b")
	hub := w.a.sync.hub
	w.a.sync.hub = racingHub{hub, func() { w.set("todo_1", "state_revision", float64(9)); w.set("todo_1", "direction_id", "") }}
	_ = w.run()
	w.a.sync.hub = hub
	if got, _ := w.get("todo_1", "direction_id").(string); got != "" {
		t.Fatalf("overwrote the owner's move with %q", got)
	}
	w.mustRun()
	if len(w.linkOf("todo_1").Conflicts) != 1 {
		t.Fatalf("%+v", w.linkOf("todo_1"))
	}
}

type racingHub struct {
	todoHub
	before func()
}

func (h racingHub) File(ctx context.Context, row todoRow, dir string) error {
	h.before()
	return h.todoHub.File(ctx, row, dir)
}

func TestPlacesSurviveLostAnswersRestartsAndRepeats(t *testing.T) {
	for _, restart := range []bool{false, true} {
		again := func(w *syncWorld) {
			if restart {
				w.restart()
			}
		}
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			w := newPlaces(t)
			w.todo("todo_1", "Created", map[string]any{"direction_id": "dir-a"})
			w.lose = "SyncCreate"
			_ = w.run()
			again(w)
			w.mustRun()
			w.at("todo_1", "dir-a|proj-a")
			w.set("todo_1", "direction_id", "dir-b")
			w.lose = "SyncUpdate"
			_ = w.run()
			again(w)
			w.mustRun()
			w.at("todo_1", "dir-b|proj-b")
			w.moveIssue(w.linkOf("todo_1").IssueID, "proj-a")
			w.edit(func() { w.hubLose = true })
			_ = w.run()
			again(w)
			w.mustRun()
			w.at("todo_1", "dir-a|proj-a")
			w.a.sync.kicked = true
			for range 3 {
				w.a.sync.heardDirection("dir-a")
				w.a.sync.heard("todo_1", "updated")
			}
			if w.quiet(); w.count("SyncCreate") != 1 || len(w.issues) != 1 {
				t.Fatal("made twice")
			}
		})
	}
}

func TestMakingTheOtherEnd(t *testing.T) {
	t.Run("project", func(t *testing.T) {
		for _, lost := range []string{"", "lose", "drop"} {
			w := newSyncWorld(t)
			w.on(syncAuto, false, false)
			w.direction("dir-a", "Garden")
			w.project("proj-x", "Garden") // of the same name, and not the one
			w.do("bind-add", map[string]string{"bind_project": bindNew, "bind_direction": "dir-a"})
			if w.count("ProjectCreate") != 0 {
				t.Fatal("made before the run")
			}
			switch lost {
			case "lose":
				w.lose = "ProjectCreate"
			case "drop":
				w.drop = "ProjectCreate"
			}
			for range 4 {
				_ = w.run()
				w.restart()
			}
			if len(w.projects) != 2 || len(w.state().Bindings) != 1 {
				t.Fatalf("%s: %d projects", lost, len(w.projects))
			}
			for id, b := range w.state().Bindings {
				if id == "proj-x" || b.Make != "" || b.On || w.projects[id].Name != "Garden" {
					t.Fatalf("%s: %+v", lost, b)
				}
			}
		}
	})
	t.Run("direction", func(t *testing.T) {
		for _, lost := range []bool{false, true} {
			w := newSyncWorld(t)
			w.on(syncAuto, false, false)
			w.project("proj-a", "Garden")
			w.direction("dir-x", "Garden") // of the same name, and not the one
			w.edit(func() { w.directions["dir-x"].External = true })
			w.do("bind-add", map[string]string{"bind_project": "proj-a", "bind_direction": bindNew, "bind_under": "kb-home"})
			w.edit(func() { w.hubLose = lost })
			for range 4 {
				_ = w.run()
				w.restart()
			}
			b := w.state().Bindings["proj-a"]
			if len(w.directions) != 2 || b.DirectionID == "dir-x" || b.DirectionID == "" || b.Make != "" {
				t.Fatalf("lost=%v: %d directions, %+v", lost, len(w.directions), b)
			}
		}
	})
	t.Run("direction never made", func(t *testing.T) {
		w := newSyncWorld(t)
		w.on(syncAuto, false, false)
		w.project("proj-a", "Garden")
		w.direction("dir-x", "Other")
		w.do("bind-add", map[string]string{"bind_project": "proj-a", "bind_direction": bindNew, "bind_under": "kb-home"})
		hub := w.a.sync.hub
		w.a.sync.hub = deafHub{hub}
		for range 4 {
			_ = w.run()
		}
		w.a.sync.hub = hub
		w.quiet() // never asked for again by itself: the hub could not tell it was the same one
		if b := w.state().Bindings["proj-a"]; b.Notice != noticeUnknown || len(w.directions) != 1 {
			t.Fatalf("%+v", b)
		}
		w.do("bind-retry", map[string]string{"id": "proj-a"})
		w.mustRun()
		if b := w.state().Bindings["proj-a"]; b.DirectionID == "" || len(w.directions) != 2 {
			t.Fatalf("%+v", b)
		}
	})
}

type deafHub struct{ todoHub }

func (deafHub) CreateDirection(context.Context, string, string) (syncDirection, error) {
	return syncDirection{}, errTodoLater
}

func TestBindingRefusals(t *testing.T) {
	w := newPlaces(t)
	w.project("proj-c", "Project c")
	w.direction("dir-c", "Direction c")
	w.direction("dir-ended", "Over")
	w.edit(func() { w.directions["dir-ended"].Ended = true })
	for what, v := range map[string][3]string{
		"a bound project":     {"proj-a", "dir-c"},
		"a bound direction":   {"proj-c", "dir-a"},
		"an ended direction":  {"proj-c", "dir-ended"},
		"a hidden direction":  {"proj-c", "dir-of-another-space"},
		"an unknown project":  {"proj-?", "dir-c"},
		"two new ends":        {bindNew, bindNew},
		"nothing":             {"", ""},
		"an unknown kb place": {"proj-c", bindNew, "kb-secret"},
	} {
		if w.try("bind-add", map[string]string{"bind_project": v[0], "bind_direction": v[1], "bind_under": v[2]}) == nil {
			t.Errorf("bound %s", what)
		}
	}
	if len(w.state().Bindings) != 2 {
		t.Fatal(w.state().Bindings)
	}
	// Another workspace takes the bindings with it; turning the sync off only rests them.
	w.on(syncOff, false, false)
	n := w.count("")
	w.quiet()
	if w.count("") != n || len(w.state().Bindings) != 2 {
		t.Fatal("not at rest")
	}
	w.edit(func() { w.org = "org-2" })
	w.on(syncAuto, false, false)
	if len(w.state().Bindings) != 0 {
		t.Fatal("bindings of another workspace were kept")
	}
}

// Two presses overlap when both have read the two sides before either is saved.
func TestOverlappingPressesBindOnce(t *testing.T) {
	for name, press := range map[string][2]map[string]string{
		"two projects, one direction":        {{"bind_project": "proj-1", "bind_direction": "dir-1"}, {"bind_project": "proj-2", "bind_direction": "dir-1"}},
		"one project, two directions":        {{"bind_project": "proj-1", "bind_direction": "dir-1"}, {"bind_project": "proj-1", "bind_direction": "dir-2"}},
		"a new project for one direction":    {{"bind_project": bindNew, "bind_direction": "dir-1"}, {"bind_project": bindNew, "bind_direction": "dir-1"}},
		"a new direction for one project":    {{"bind_project": "proj-1", "bind_direction": bindNew, "bind_under": "kb-home"}, {"bind_project": "proj-1", "bind_direction": bindNew, "bind_under": "kb-home"}},
		"a new project and one that existed": {{"bind_project": bindNew, "bind_direction": "dir-1"}, {"bind_project": "proj-1", "bind_direction": "dir-1"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			w.on(syncAuto, false, false)
			for _, x := range []string{"1", "2"} {
				w.project("proj-"+x, "Project "+x)
				w.direction("dir-"+x, "Direction "+x)
			}
			before, _ := w.a.sync.store.snapshot()
			w.do("bind-add", press[0])
			for id := range w.state().Bindings {
				w.do("bind-on", map[string]string{"id": id})
			}
			w.mustRun()
			first := w.state().Bindings
			projects, directions, gen := len(w.projects), len(w.directions), w.a.sync.store.generation()
			if err := w.a.bindAction(t.Context(), textsFor("en"), w.a.sync, before, "bind-add", press[1]); err == nil {
				t.Error("the second press was taken")
			}
			if w.a.sync.store.generation() != gen {
				t.Error("a refused press stopped the run of the first one")
			}
			w.mustRun()
			if got := w.state().Bindings; string(mustJSON(got)) != string(mustJSON(first)) {
				t.Errorf("the first binding changed: %+v, want %+v", got, first)
			}
			if len(w.projects) != projects || len(w.directions) != directions {
				t.Errorf("%d projects and %d directions, want %d and %d", len(w.projects), len(w.directions), projects, directions)
			}
		})
	}
	t.Run("another team meanwhile", func(t *testing.T) {
		w := newSyncWorld(t)
		w.on(syncAuto, false, false)
		w.project("proj-1", "Project")
		w.direction("dir-1", "Direction")
		before, _ := w.a.sync.store.snapshot()
		w.press(func(st *syncState) { st.TeamID = "team-b" })
		if err := w.a.bindAction(t.Context(), textsFor("en"), w.a.sync, before, "bind-add", map[string]string{"bind_project": "proj-1", "bind_direction": "dir-1"}); err == nil {
			t.Fatal("bound a project of the team before")
		}
	})
}

// "Leave as is" writes neither name, whatever was asked before, until one of them changes again.
func TestLeavingBothNames(t *testing.T) {
	for _, asked := range []bool{false, true} {
		w := newPlaces(t)
		w.mustRun()
		w.edit(func() { w.projects["proj-a"].Name = "Linear's words"; w.directions["dir-a"].Name = "Persona's words" })
		w.mustRun()
		if asked { // pressed first, and not carried out yet
			w.do("bind-name", map[string]string{"id": "proj-a"})
		}
		w.do("bind-seen", map[string]string{"id": "proj-a"})
		w.quiet()
		names := func(project, direction string) {
			t.Helper()
			if p, d := w.projects["proj-a"].Name, w.directions["dir-a"].Name; p != project || d != direction {
				t.Fatalf("asked=%v: %q and %q, want %q and %q", asked, p, d, project, direction)
			}
		}
		names("Linear's words", "Persona's words")
		w.a.invalidate()
		if v, err := w.a.render(t.Context(), uiReq("en", 18, pageState{Tab: tabSync})); err != nil || strings.Contains(viewJSON(t, v), "Linear renamed the project") {
			t.Fatalf("asked=%v: still shown, %v", asked, err)
		}
		w.edit(func() { w.projects["proj-a"].Name = "Linear's new words" })
		w.quiet() // shown again, not written
		names("Linear's new words", "Persona's words")
		w.do("bind-seen", map[string]string{"id": "proj-a"})
		w.edit(func() { w.directions["dir-a"].Name = "Persona's new words" })
		w.mustRun()
		names("Persona's new words", "Persona's new words")
	}
}

func TestBindingViewsCheck(t *testing.T) {
	w := newPlaces(t)
	w.project("proj-c", "Project a") // a name twice
	w.direction("dir-c", "Direction a")
	w.todo("todo_1", "Pulled apart", map[string]any{"direction_id": "dir-a"})
	w.todo("todo_2", "Agent work", map[string]any{"item_type": "task", "origin": "conv", "direction_id": "dir-a"})
	w.todo("todo_3", "Wanderer", map[string]any{"direction_id": "dir-a"})
	w.mustRun()
	w.moveIssue(w.linkOf("todo_1").IssueID, "proj-b")
	w.moveIssue(w.linkOf("todo_2").IssueID, "proj-b")
	w.set("todo_1", "direction_id", "")
	w.set("todo_3", "direction_id", "dir-c")
	w.edit(func() { w.projects["proj-b"].Name = "Renamed in Linear" })
	w.mustRun()
	check := func(want ...string) {
		t.Helper()
		w.a.invalidate()
		for _, locale := range []string{"en", "ja", "zh-Hans", "zh-Hant", "fr"} {
			for _, version := range []int{1, 6, 18} {
				v, err := w.a.render(t.Context(), uiReq(locale, version, pageState{Tab: tabSync}))
				if err != nil {
					t.Fatal(err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s %d: %v", locale, version, err)
				}
				text := viewJSON(t, v)
				if strings.Contains(text, `"bind.`) || strings.Contains(text, "%!") {
					t.Fatalf("%s: missing words in %s", locale, text)
				}
				for _, s := range want {
					if locale == "en" && !strings.Contains(text, s) {
						t.Fatalf("no %q in %s", s, text)
					}
				}
			}
		}
	}
	check("Turn off", "Unbind", "Moved. Direction in Persona", "somewhere not bound", "Leave as is", "Renamed in Linear", "Create one for the direction", "Project a · ")
	for _, n := range []string{noticeEnded, noticeClosed, noticeUnseen, noticeTeam, noticeUnknown, noticeRefused, noticeHeld} {
		w.press(func(st *syncState) {
			b := st.Bindings["proj-a"]
			b.Notice, b.Make = n, bindDirection
			st.Bindings["proj-a"] = b
		})
		if n == noticeUnknown || n == noticeRefused || n == noticeHeld {
			check("Try again")
		} else {
			check("Unbind")
		}
	}
	w.edit(func() { w.noLeaders = true })
	check("consent")
}

// A direction's name is the owner's own wording, and the project's name is seen by a team. The
// form, both confirmations and the settings say that it goes there, in every language.
func TestTheTabSaysThatADirectionsNameIsSent(t *testing.T) {
	w := newPlaces(t)
	w.do("bind-off", map[string]string{"id": "proj-a"})
	for locale, say := range map[string][]string{
		"en":      {"project name your Linear team sees: when a project is created", "A new project gets the direction's name, which your Linear team can see", "the new name becomes the project name your Linear team sees", "it also receives the direction's name"},
		"fr":      {"project name your Linear team sees: when a project is created", "A new project gets the direction's name, which your Linear team can see", "the new name becomes the project name your Linear team sees", "it also receives the direction's name"},
		"zh-Hans": {"方向名会成为 Linear 上团队可见的项目名", "新项目会用方向名，Linear 上的团队可以看到", "新名称会成为 Linear 上团队可见的项目名", "绑定项目后，还有方向名"},
		"zh-Hant": {"方向名会成为 Linear 上团队可见的项目名", "新项目会用方向名，Linear 上的团队可以看到", "新名称会成为 Linear 上团队可见的项目名", "绑定项目后，还有方向名"},
		"ja":      {"Linear でチームに見えるプロジェクト名になります。方向に", "新しいプロジェクトには方向の名前が付き", "新しい名前が Linear でチームに見えるプロジェクト名", "方向の名前も送ります"},
	} {
		v, err := w.a.render(t.Context(), uiReq(locale, 18, pageState{Tab: tabSync}))
		if err != nil {
			t.Fatal(err)
		}
		text := viewJSON(t, v)
		for _, s := range say {
			if !strings.Contains(text, s) {
				t.Errorf("%s: the tab does not say %q", locale, s)
			}
		}
	}
}

func TestBindingEventsStartARun(t *testing.T) {
	w := newPlaces(t)
	for id, want := range map[string]bool{"dir-other": false, "dir-a": true} {
		w.a.sync.kicked = false
		if _, err := w.a.event(t.Context(), "leader.changed", mustJSON(wire.LeaderChangedEvent{ID: id, Title: "x", Ended: true})); err != nil {
			t.Fatal(err)
		}
		w.a.sync.kickMu.Lock()
		got := w.a.sync.kicked
		w.a.sync.kickMu.Unlock()
		if got != want {
			t.Errorf("%s: a run is due: %v", id, got)
		}
	}
	w.on(syncOff, false, false) // the run that is due finds nothing to do
}

// Ending a direction clears its to-dos' labels. Once it is current again nothing tells that from
// the owner taking each one out, so no issue leaves its project without a press.
func TestADirectionEndedAndBackMovesNothing(t *testing.T) {
	back := func(w *syncWorld) { w.edit(func() { w.directions["dir-a"].Ended = false }) }
	for name, happen := range map[string]func(w *syncWorld){
		"heard": func(w *syncWorld) { w.end("dir-a"); back(w) },
		"while the extension is not running": func(w *syncWorld) {
			w.edit(func() {
				for _, row := range w.todos {
					row["direction_id"] = ""
				}
			})
			w.restart()
		},
		"while the sync is off": func(w *syncWorld) {
			w.on(syncOff, false, false)
			w.end("dir-a")
			back(w)
			w.on(syncAuto, false, false)
		},
		"while the binding is off": func(w *syncWorld) {
			w.do("bind-off", map[string]string{"id": "proj-a"})
			w.end("dir-a")
			back(w)
			w.do("bind-on", map[string]string{"id": "proj-a"})
		},
		"and a rate limit cuts the run short": func(w *syncWorld) {
			w.end("dir-a")
			back(w)
			w.set("todo_0", "title", "Renamed 0")
			w.set("todo_1", "title", "Renamed 1")
			w.onWrite = func() { w.limited = true }
			_ = w.run()
			w.edit(func() { w.onWrite, w.limited = nil, false })
			w.now = w.now.Add(2 * time.Hour)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newPlaces(t)
			ids := []string{"todo_0", "todo_1", "todo_2", "todo_3", "todo_4", "todo_5"}
			for _, id := range ids {
				w.todo(id, "Item "+id, map[string]any{"direction_id": "dir-a"})
			}
			w.mustRun()
			happen(w)
			w.mustRun()
			w.mustRun()
			w.quiet()
			for _, id := range ids {
				w.at(id, "|proj-a")
				if d := w.linkOf(id).Hints[fieldPlace]; d != (syncDiffer{"", "proj-a"}) {
					t.Errorf("%s is not shown: %+v", id, w.linkOf(id))
				}
			}
		})
	}
}

func TestAToDoWithoutADirectionWaitsForTheOwner(t *testing.T) {
	for choice, want := range map[string]string{choicePersona: "|", choiceLinear: "dir-a|proj-a", choiceKeep: "|proj-a"} {
		t.Run(choice, func(t *testing.T) {
			w := newPlaces(t)
			w.todo("todo_1", "Taken out", map[string]any{"direction_id": "dir-a"})
			w.mustRun()
			w.set("todo_1", "direction_id", "")
			w.mustRun()
			w.quiet()
			w.at("todo_1", "|proj-a")
			w.a.invalidate()
			v, err := w.a.render(t.Context(), uiReq("en", 18, pageState{Tab: tabSync}))
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range []string{"until you move it out", "Move issue out", "Use Linear's", "Leave as is"} {
				if !strings.Contains(viewJSON(t, v), s) {
					t.Errorf("no %q on the tab", s)
				}
			}
			w.choose(choice + ":" + fieldPlace)
			w.at("todo_1", want)
			if l := w.linkOf("todo_1"); len(l.Hints)+len(l.Conflicts) != 0 {
				t.Errorf("still shown: %+v", l)
			}
			w.quiet()
			w.set("todo_1", "direction_id", "dir-b") // the next real move is followed
			w.mustRun()
			w.at("todo_1", "dir-b|proj-b")
		})
	}
}

// A refused move rests by itself: the title and the status of the pair go on.
func TestARefusedMoveStopsOnlyThePlace(t *testing.T) {
	for _, side := range []string{"Linear", "Persona"} {
		t.Run("refused by "+side, func(t *testing.T) {
			w := newPlaces(t)
			w.todo("todo_1", "Stuck", map[string]any{"direction_id": "dir-a"})
			w.mustRun()
			id, was, choice := w.linkOf("todo_1").IssueID, "dir-b|proj-a", choicePersona
			w.edit(func() { w.noMove = true })
			if side == "Linear" {
				w.set("todo_1", "direction_id", "dir-b")
			} else {
				w.moveIssue(id, "proj-b")
				was, choice = "dir-a|proj-b", choiceLinear
			}
			w.mustRun()
			w.quiet() // not asked for again and again
			w.restart()
			w.a.sync.kicked = true
			w.quiet()
			w.at("todo_1", was)
			if l := w.linkOf("todo_1"); l.Notice != "" || l.Refused == nil || len(l.Hints) != 1 {
				t.Fatalf("%+v", l)
			}
			w.set("todo_1", "title", "New words")
			w.each(func(it *syncIssue) { it.State = syncStates["st-done"] })
			w.mustRun()
			if w.only().Title != "New words" || w.get("todo_1", "done_at") == nil {
				t.Fatal("title or status stopped with the move")
			}
			w.a.invalidate()
			if v, err := w.a.render(t.Context(), uiReq("en", 18, pageState{Tab: tabSync})); err != nil || !strings.Contains(viewJSON(t, v), "The move was refused") {
				t.Fatalf("not shown: %v", err)
			}
			w.choose(choice + ":" + fieldPlace) // tried again, and refused again
			w.at("todo_1", was)
			w.quiet()
			w.edit(func() { w.noMove = false })
			w.quiet()
			w.choose(choice + ":" + fieldPlace)
			w.at("todo_1", "dir-b|proj-b")
			if l := w.linkOf("todo_1"); l.Refused != nil || len(l.Hints) != 0 {
				t.Fatalf("%+v", l)
			}
			w.quiet()
		})
	}
}

// A record written before bindings existed holds pairs without a place. Turning a binding on
// starts from where they are.
func TestPairsFromBeforeBindingsStay(t *testing.T) {
	w := newPlaces(t)
	w.todo("todo_1", "Old pair", map[string]any{"direction_id": "dir-b"})
	w.mustRun()
	w.moveIssue(w.linkOf("todo_1").IssueID, "proj-a")
	w.press(func(st *syncState) {
		for id, l := range st.Links {
			l.Placed, l.Dir, l.Project, l.Persona.Place, l.Linear.Place = false, "", "", "", ""
			st.Links[id] = l
		}
	})
	w.quiet()
	w.at("todo_1", "dir-b|proj-a")
	if l := w.linkOf("todo_1"); len(l.Hints)+len(l.Conflicts) != 0 {
		t.Fatalf("%+v", l)
	}
	w.set("todo_1", "direction_id", "dir-a")
	w.mustRun()
	w.set("todo_1", "direction_id", "dir-b")
	w.mustRun()
	w.at("todo_1", "dir-b|proj-b") // a move made from here on is followed
}

func TestCanceledMakeDoesNotPersistSent(t *testing.T) {
	t.Run("direction", func(t *testing.T) {
		w := newSyncWorld(t)
		w.on(syncAuto, false, false)
		w.project("proj-a", "Garden")
		w.direction("dir-x", "Other")
		w.do("bind-add", map[string]string{"bind_project": "proj-a", "bind_direction": bindNew, "bind_under": "kb-home"})

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		st, _, gen := w.a.sync.store.begin()
		r := &syncRun{s: w.a.sync, st: st, gen: gen, now: w.now}
		_, err := r.make(ctx, st.Bindings["proj-a"], map[string]syncProject{}, map[string]syncDirection{"dir-x": {ID: "dir-x", Name: "Other", Project: "kb-home"}})
		if err == nil {
			t.Fatal("expected error on canceled context")
		}
		if b := w.state().Bindings["proj-a"]; !b.Sent.IsZero() {
			t.Fatalf("canceled make persisted Sent=%v without calling CreateDirection", b.Sent)
		}
		w.mustRun()
		if b := w.state().Bindings["proj-a"]; b.DirectionID == "" || b.Make != "" || b.Notice != "" {
			t.Fatalf("binding stalled after canceled run: %+v", b)
		}
	})
	t.Run("project", func(t *testing.T) {
		w := newSyncWorld(t)
		w.on(syncAuto, false, false)
		w.direction("dir-a", "Garden")
		w.do("bind-add", map[string]string{"bind_project": bindNew, "bind_direction": "dir-a"})
		var pid string
		for id := range w.state().Bindings {
			pid = id
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		st, _, gen := w.a.sync.store.begin()
		r := &syncRun{s: w.a.sync, st: st, gen: gen, now: w.now}
		_, err := r.make(ctx, st.Bindings[pid], map[string]syncProject{}, map[string]syncDirection{"dir-a": {ID: "dir-a", Name: "Garden"}})
		if err == nil {
			t.Fatal("expected error on canceled context")
		}
		if b := w.state().Bindings[pid]; !b.Sent.IsZero() {
			t.Fatalf("canceled make persisted Sent=%v without calling createProject", b.Sent)
		}
	})
}

func TestPendingPlaceSettlementPersistsBaseline(t *testing.T) {
	w := newPlaces(t)
	w.todo("todo_1", "Original", map[string]any{"direction_id": "dir-a"})
	w.mustRun()
	w.at("todo_1", "dir-a|proj-a")

	w.set("todo_1", "direction_id", "dir-b")
	w.lose = "SyncUpdate"
	if err := w.run(); err == nil {
		t.Fatal("expected lost SyncUpdate error")
	}
	w.at("todo_1", "dir-b|proj-b")

	w.set("todo_1", "title", "Renamed")
	w.drop = "SyncUpdate"
	if err := w.run(); err == nil {
		t.Fatal("expected dropped title update error")
	}
	if l := w.linkOf("todo_1"); l.Dir != "dir-b" || l.Project != "proj-b" {
		t.Fatalf("settled place was not persisted before subsequent field error: dir=%q project=%q", l.Dir, l.Project)
	}

	w.set("todo_1", "direction_id", "dir-a")
	w.mustRun()
	w.at("todo_1", "dir-a|proj-a")
}
