package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSyncIsOffAndSilentByDefault(t *testing.T) {
	w := newSyncWorld(t)
	w.todo("todo_1", "Plan the reading list", nil)
	w.issue("issue-1", "Fix the footer", "st-todo")
	w.a.sync.heard("todo_1", "created")
	w.mustRun()
	if w.count("") != 0 || w.writes() != 0 || w.state().Mode != syncOff {
		t.Fatalf("a sync that is off made %d Linear requests", w.count(""))
	}
}

func TestSyncFromPersona(t *testing.T) {
	w := newSyncWorld(t)
	w.todo("todo_old", "Made before the sync was on", nil)
	w.now = w.now.Add(time.Minute)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Plan the reading list", map[string]any{"notes": "Private notes"})
	w.mustRun()
	if w.only().Title != "Plan the reading list" || w.link().TodoID != "todo_1" || w.outcomes["todo_1"] != "ENG-1 https://linear.app/example/issue/ENG-1" {
		t.Fatalf("%+v %+v %v", w.only(), w.link(), w.outcomes)
	}
	w.quiet()

	w.set("todo_1", "title", "Plan the winter reading list")
	w.mustRun()
	w.set("todo_1", "done_at", "2026-12-02T09:00:00Z")
	w.mustRun()
	if it := w.only(); it.Title != "Plan the winter reading list" || it.State.Type != "completed" {
		t.Fatalf("%+v", it)
	}
	w.set("todo_1", "done_at", nil)
	w.mustRun()
	if it := w.only(); it.State.Type != "unstarted" {
		t.Fatalf("reopening: %+v", it)
	}
	w.quiet()
}

func TestSyncFromLinear(t *testing.T) {
	w := newSyncWorld(t)
	w.issue("issue-old", "Made before the sync was on", "st-todo")
	w.now = w.now.Add(time.Minute)
	w.on(syncAuto, false, false)
	w.issue("issue-1", "Fix the\nfooter \u202eevil", "st-todo")
	w.edit(func() { w.newIssue("issue-2", "Someone else's issue", "st-todo") })
	w.mustRun()
	id := w.link().TodoID
	if w.get(id, "title") != "Fix the footer evil" || w.get(id, "notes") != "Linear ENG-2\nhttps://linear.app/example/issue/ENG-2" || w.attached["issue-1"] != "persona://task/"+id {
		t.Fatalf("%v %v", w.todos, w.attached)
	}
	w.quiet()

	w.edit(func() {
		w.issues["issue-1"].Title, w.issues["issue-1"].State = "Fix the page footer", syncStates["st-started"]
	})
	w.mustRun()
	if w.get(id, "title") != "Fix the page footer" || w.get(id, "done_at") != nil {
		t.Fatal(w.todos[id])
	}
	w.edit(func() { w.issues["issue-1"].State = syncStates["st-done"] })
	w.mustRun()
	if w.get(id, "done_at") == nil || w.count("SyncUpdate") != 0 {
		t.Fatal("completing in Linear was not carried over, or was written back")
	}
	w.quiet()
}

func TestSyncTakesOnlyTheOwnersOwnItems(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_agent", "An Agent's own to-do", map[string]any{"owner_requested": false, "item_type": "task", "origin": "conv"})
	w.todo("todo_piece", "A piece of a request", map[string]any{"part_of": "todo_x"})
	w.todo("todo_split", "Split off", map[string]any{"split_from": "todo_x"})
	w.todo("todo_concern", "Noted by the main conversation", map[string]any{"kind": "concern"})
	w.todo("todo_inbox", "Someone's mail", map[string]any{"inbox_item": "in_1"})
	w.todo("todo_done", "Already done", map[string]any{"done_at": "2026-12-01T09:00:00Z"})
	w.todo("todo_plain", "Typed into the checklist", map[string]any{"owner_requested": false})
	w.mustRun()
	if len(w.issues) != 0 {
		t.Fatalf("synced what is not the owner's request: %+v", w.issues)
	}
	w.on(syncAuto, false, true)
	w.todo("todo_plain2", "Typed into the checklist later", map[string]any{"owner_requested": false})
	w.todo("todo_mail", "From a mail", map[string]any{"owner_requested": false, "inbox_item": "in_1"})
	w.mustRun()
	if w.only().Title != "Typed into the checklist later" {
		t.Fatalf("%+v", w.only())
	}
}

func TestSyncManualTakesOnlyPicks(t *testing.T) {
	w := newSyncWorld(t)
	w.todo("todo_1", "Pick me", nil)
	w.todo("todo_2", "Not me", nil)
	w.issue("issue-9", "Make a to-do of this", "st-todo")
	w.on(syncManual, false, false)
	w.mustRun()
	if len(w.state().Links) != 0 {
		t.Fatal("manual mode linked something by itself")
	}
	press := func(action string, values map[string]string) {
		if _, err := w.a.syncAction(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Action: action, Values: values}}); err != nil {
			t.Fatal(err)
		}
	}
	w.a.sync.kicked = true // the test runs the sync itself
	press("sync-pick", map[string]string{"id": "todo_1"})
	press("sync-pick", map[string]string{"id": "todo_1"})
	press("sync-choose", map[string]string{"id": "issue-9", "choice": choiceAdd})
	w.mustRun()
	w.mustRun()
	if len(w.issues) != 2 || len(w.sources) != 1 || len(w.state().Links) != 2 || len(w.state().Picks)+len(w.state().Choices) != 0 {
		t.Fatalf("%+v", w.state())
	}
}

// What an Agent works on is accepted in Persona: Linear may only say something about it.
func TestSyncNeverClosesATask(t *testing.T) {
	for name, over := range map[string]map[string]any{
		"task":                        {"item_type": "task", "origin": "conv"},
		"personal item with an Agent": {"agents": []any{map[string]any{"machine_id": "m", "session_id": "s", "linked_at": "2026-12-01T09:00:00Z"}}},
		"personal item in a plan":     {"plan_id": "plan_1"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSyncWorld(t)
			w.on(syncAuto, false, false)
			w.todo("todo_1", "Build the exporter", over)
			w.mustRun()
			w.each(func(it *syncIssue) { it.State, it.Title = syncStates["st-done"], "Changed in Linear" })
			before := w.writes()
			w.mustRun()
			l := w.link()
			if w.get("todo_1", "done_at") != nil || w.get("todo_1", "title") != "Build the exporter" || w.writes() != before {
				t.Fatalf("Linear changed a task: %v", w.hubWrites[before:])
			}
			if l.Hints[fieldStatus].Linear != statusDone || l.Hints[fieldTitle].Linear != "Changed in Linear" {
				t.Fatalf("not shown: %+v", l)
			}
			w.choose(choiceLinear + ":" + fieldStatus) // not offered for a task, and refused if it comes anyway
			if w.get("todo_1", "done_at") != nil || w.writes() != before {
				t.Fatal("a choice closed a task")
			}
			w.set("todo_1", "done_at", "2026-12-03T09:00:00Z") // accepted in Persona
			w.choose(choicePersona + ":" + fieldTitle)
			if l := w.link(); len(l.Hints) != 0 || w.only().State.Type != "completed" || w.only().Title != "Build the exporter" {
				t.Fatalf("%+v", l)
			}
		})
	}
}

func TestSyncLeavesAChecklistItemWithOpenWork(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Write the summary", nil)
	w.mustRun()
	w.edit(func() { w.linked["todo_1"] = []map[string]string{{"id": "task_1", "phase": "working"}} })
	w.each(func(it *syncIssue) { it.State = syncStates["st-done"] })
	w.mustRun()
	if w.get("todo_1", "done_at") != nil || w.link().Hints[fieldStatus].Linear != statusDone {
		t.Fatalf("closed while its task runs: %+v", w.link())
	}
	w.edit(func() { w.linked["todo_1"][0]["phase"] = "done" })
	w.mustRun()
	if w.get("todo_1", "done_at") == nil || len(w.link().Hints) != 0 {
		t.Fatalf("not carried over once the work ended: %+v", w.link())
	}
}

func TestSyncConflictWaitsForTheOwner(t *testing.T) {
	setup := func(t *testing.T) *syncWorld {
		w := newSyncWorld(t)
		w.on(syncAuto, false, false)
		w.todo("todo_1", "Draft", nil)
		w.mustRun()
		w.set("todo_1", "title", "Persona's title")
		w.each(func(it *syncIssue) { it.Title = "Linear's title" })
		w.mustRun()
		if d := w.link().Conflicts[fieldTitle]; d != (syncDiffer{"Persona's title", "Linear's title"}) || w.only().Title != "Linear's title" || w.get("todo_1", "title") != "Persona's title" {
			t.Fatalf("overwritten: %+v", w.link())
		}
		w.quiet()
		return w
	}
	t.Run("keep Persona", func(t *testing.T) {
		w := setup(t)
		w.choose(choicePersona + ":" + fieldTitle)
		if w.only().Title != "Persona's title" || len(w.link().Conflicts) != 0 {
			t.Fatalf("%+v", w.link())
		}
		w.quiet()
	})
	t.Run("take Linear", func(t *testing.T) {
		w := setup(t)
		w.choose(choiceLinear + ":" + fieldTitle)
		if w.get("todo_1", "title") != "Linear's title" || len(w.link().Conflicts) != 0 {
			t.Fatalf("%+v", w.link())
		}
		w.quiet()
	})
	t.Run("changed again before the answer", func(t *testing.T) {
		w := setup(t)
		w.set("todo_1", "title", "Newer title")
		w.choose(choiceLinear + ":" + fieldTitle)
		if w.get("todo_1", "title") != "Newer title" || w.link().Conflicts[fieldTitle].Persona != "Newer title" {
			t.Fatalf("an answer to older values was used: %+v", w.link())
		}
	})
	t.Run("agree by themselves", func(t *testing.T) {
		w := setup(t)
		w.set("todo_1", "title", "Linear's title")
		w.mustRun()
		if len(w.link().Conflicts) != 0 {
			t.Fatal("still in conflict")
		}
		w.quiet()
	})
}

func TestSyncCanceledInLinearIsOnlyShown(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Maybe later", nil)
	w.mustRun()
	w.each(func(it *syncIssue) { it.State = syncStates["st-canceled"] })
	w.mustRun()
	if w.get("todo_1", "done_at") != nil || w.link().Hints[fieldStatus].Linear != statusCancelled {
		t.Fatalf("%+v", w.link())
	}
	w.choose(choiceLinear + ":" + fieldStatus)
	if w.get("todo_1", "done_at") == nil || w.only().State.Type != "canceled" {
		t.Fatal("the owner's choice was not carried out")
	}
	w.quiet()
}

func TestSyncDeletionKeepsTheOtherSide(t *testing.T) {
	for side, want := range map[string]string{fromPersona: noticePersonaDeleted, fromLinear: noticeLinearDeleted} {
		t.Run(side, func(t *testing.T) {
			w := newSyncWorld(t)
			w.on(syncAuto, false, false)
			w.todo("todo_1", "Short lived", nil)
			w.mustRun()
			id := w.link().IssueID
			w.edit(func() {
				if side == fromPersona {
					delete(w.todos, "todo_1")
				} else {
					delete(w.issues, id)
				}
			})
			w.mustRun()
			if l := w.link(); !l.Ended || l.Notice != want {
				t.Fatalf("%+v", l)
			}
			if len(w.issues)+len(w.todos) != 1 {
				t.Fatal("the other side was deleted")
			}
			w.quiet() // and nothing is made again
			w.restart()
			w.quiet()
		})
	}
}

func TestSyncDoesNotTakeSilenceForDeletion(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Still here", nil)
	w.mustRun()
	w.edit(func() { w.untold["todo_1"] = true })
	if err := w.run(); err == nil || w.link().Ended {
		t.Fatalf("a to-do the hub cannot tell of yet was taken for deleted (%v)", err)
	}
	w.edit(func() { delete(w.untold, "todo_1"); w.hubDown = true })
	if err := w.run(); err == nil || w.link().Ended || w.state().LastErr != "persona" {
		t.Fatalf("%v %+v", err, w.state())
	}
	w.edit(func() { w.hubDown = false; w.org = "org-2"; clear(w.issues) })
	if err := w.run(); !errors.Is(err, errSyncWorkspace) || w.link().Ended {
		t.Fatalf("another workspace: %v %+v", err, w.link())
	}
	w.on(syncAuto, false, false) // the owner starts over there
	if l := w.link(); !l.Ended || l.Notice != noticeWorkspace {
		t.Fatalf("%+v", l)
	}
	w.quiet()
}

// A lost answer is settled by looking, in both directions and across a restart.
func TestSyncUnknownOutcomes(t *testing.T) {
	both := func(name string, f func(t *testing.T, w *syncWorld, again func())) {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restart=%v", name, restart), func(t *testing.T) {
				w := newSyncWorld(t)
				w.on(syncAuto, false, true)
				f(t, w, func() {
					if restart {
						w.restart()
					}
				})
			})
		}
	}
	both("create carried out", func(t *testing.T, w *syncWorld, again func()) {
		w.todo("todo_1", "Only once", nil)
		w.lose = "SyncCreate"
		if err := w.run(); err == nil || w.link().Pending == nil {
			t.Fatal("the unknown outcome was not kept")
		}
		again()
		w.mustRun()
		if w.count("SyncCreate") != 1 || w.link().Identifier != "ENG-1" || w.only().Title != "Only once" {
			t.Fatalf("sent %d times: %+v", w.count("SyncCreate"), w.link())
		}
		w.quiet()
	})
	both("create never arrived", func(t *testing.T, w *syncWorld, again func()) {
		w.todo("todo_1", "Only once", nil)
		w.drop = "SyncCreate"
		if w.run() == nil {
			t.Fatal("no error")
		}
		again()
		w.now = w.now.Add(-5 * time.Minute) // the next run follows at once
		w.mustRun()
		if w.count("SyncCreate") != 1 || len(w.issues) != 0 {
			t.Fatal("sent again while the outcome was unknown")
		}
		w.mustRun()
		w.only()
		reqs := w.requests("SyncCreate")
		id := func(i int) any { return reqs[i].Variables["input"].(map[string]any)["id"] }
		if len(reqs) != 2 || id(0) != id(1) {
			t.Fatalf("made under another ID: %v", reqs)
		}
		w.quiet()
	})
	both("update carried out", func(t *testing.T, w *syncWorld, again func()) {
		w.todo("todo_1", "Before", nil)
		w.mustRun()
		w.set("todo_1", "title", "After")
		w.lose = "SyncUpdate"
		if w.run() == nil {
			t.Fatal("no error")
		}
		again()
		w.mustRun()
		if w.count("SyncUpdate") != 1 || w.link().Pending != nil || w.only().Title != "After" {
			t.Fatalf("%+v", w.link())
		}
		w.quiet()
	})
	both("to-do made", func(t *testing.T, w *syncWorld, again func()) {
		w.issue("issue-1", "Only once", "st-todo")
		w.hubLose = true
		if w.run() == nil {
			t.Fatal("no error")
		}
		again()
		w.mustRun()
		if len(w.todos) != 1 || len(w.issues) != 1 || w.link().TodoID == "" {
			t.Fatalf("doubled: %v", w.todos)
		}
		w.quiet()
	})
	both("to-do changed", func(t *testing.T, w *syncWorld, again func()) {
		w.todo("todo_1", "Before", nil)
		w.mustRun()
		w.each(func(it *syncIssue) { it.Title = "After" })
		w.hubLose = true
		if w.run() == nil {
			t.Fatal("no error")
		}
		n := w.writes()
		again()
		w.mustRun()
		if w.writes() != n || w.get("todo_1", "title") != "After" || w.link().Pending != nil {
			t.Fatalf("%+v", w.link())
		}
		w.quiet()
	})
}

func TestSyncRateLimitBacksOff(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Patience", nil)
	w.limited = true
	if err := w.run(); !errors.Is(err, errRateLimited) || w.state().LastErr != "rate" {
		t.Fatal(err)
	}
	n := w.count("")
	w.now = w.now.Add(-2 * time.Minute)
	w.mustRun() // still inside the wait
	if w.count("") != n {
		t.Fatal("asked again while limited")
	}
	w.restart()
	w.now = w.now.Add(time.Minute)
	if w.run() == nil || w.state().RetryAt.Sub(w.now) != 10*time.Minute {
		t.Fatalf("the wait did not grow: %+v", w.state())
	}
	w.limited = false
	w.now = w.now.Add(10 * time.Minute)
	w.mustRun()
	if w.only(); w.state().LastErr != "" || w.state().Fails != 0 {
		t.Fatalf("%+v", w.state())
	}
}

func TestSyncRefusedChangeWaits(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Refuse me", nil)
	w.refuse = "SyncCreate"
	w.mustRun()
	w.quiet()
	if w.link().Notice != noticeRefused || w.count("SyncCreate") != 1 {
		t.Fatalf("%+v", w.link())
	}
	w.refuse = ""
	w.choose(choiceRetry)
	if w.only().Title != "Refuse me" || w.link().Notice != "" {
		t.Fatalf("%+v", w.link())
	}
}

func TestSyncRepeatedAndConcurrentTriggers(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Once", nil)
	w.issue("issue-1", "Once too", "st-todo")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { _ = w.a.sync.run(t.Context()) })
	}
	wg.Wait()
	if len(w.issues) != 2 || len(w.todos) != 2 || w.count("SyncCreate") != 1 {
		t.Fatalf("doubled: %d issues, %d to-dos", len(w.issues), len(w.todos))
	}
	w.quiet()
}

func TestSyncPairsTheSameIdeaNotedTwice(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Same idea", nil)
	w.issue("issue-1", "Same idea", "st-todo")
	w.mustRun()
	if l := w.link(); l.TodoID != "todo_1" || l.IssueID != "issue-1" || len(w.issues) != 1 || len(w.todos) != 1 ||
		w.attached["issue-1"] != "persona://task/todo_1" || w.outcomes["todo_1"] == "" {
		t.Fatalf("%+v", l)
	}
	w.quiet()
}

// An edit made while a run is under way is not overwritten by it.
func TestSyncReadsAgainBeforeItWrites(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "First", nil)
	w.todo("todo_2", "Second", nil)
	w.mustRun()
	w.set("todo_1", "title", "First, from Persona")
	w.set("todo_2", "title", "Second, from Persona")
	w.onWrite = func() { // as one of the two is written, the owner edits the other in Linear
		w.onWrite = nil
		id := w.linear[len(w.linear)-1].Variables["id"].(string)
		for other, it := range w.issues {
			if other != id {
				it.Title = "Edited in Linear"
			}
		}
	}
	w.mustRun()
	w.mustRun()
	conflicts := 0
	for _, l := range w.state().Links {
		conflicts += len(l.Conflicts)
	}
	if w.count("SyncUpdate") != 1 || conflicts != 1 {
		t.Fatalf("%d writes, %d conflicts", w.count("SyncUpdate"), conflicts)
	}
}

func TestSyncOverMonthsStaysBounded(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Long done", nil)
	w.mustRun()
	w.set("todo_1", "done_at", w.now.Format(time.RFC3339))
	w.mustRun()
	w.now = w.now.Add(60 * 24 * time.Hour)
	w.mustRun()
	if got := w.state().Scan; w.now.Sub(got) > 2*time.Hour {
		t.Fatalf("still looks for new issues since %s", got)
	}
	n := w.count("query SyncIssues")
	w.mustRun()
	if got := w.count("query SyncIssues") - n; got != 2 { // new issues, and a page of the settled ones
		t.Fatalf("%d reads for one pair closed long ago", got)
	}
	w.set("todo_1", "done_at", nil)
	w.mustRun()
	if w.only().State.Type != "unstarted" {
		t.Fatal("reopening it was missed")
	}
}

func TestSyncTurnedOffMidRunSendsNothingMore(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	for i := range 5 {
		w.todo(fmt.Sprintf("todo_%d", i), fmt.Sprintf("Idea %d", i), nil)
	}
	w.onWrite = func() { w.stop() }
	w.mustRun()
	if len(w.issues) != 1 {
		t.Fatalf("sent %d after it was turned off", len(w.issues)-1)
	}
	w.onWrite = nil
	w.mustRun()
	if len(w.issues) != 5 {
		t.Fatalf("%d issues", len(w.issues))
	}
	// Changes to linked items stop the same way.
	for i := range 5 {
		w.set(fmt.Sprintf("todo_%d", i), "title", fmt.Sprintf("Renamed %d", i))
	}
	w.onWrite = func() { w.stop() }
	w.mustRun()
	if n := w.count("SyncUpdate"); n != 1 {
		t.Fatalf("sent %d changes after it was turned off", n-1)
	}
}

func TestSyncUnlinkAndRelink(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Apart", nil)
	w.mustRun()
	w.choose(choiceUnlink)
	w.set("todo_1", "title", "Changed apart")
	w.quiet()
	if w.only().Title != "Apart" {
		t.Fatal("an unlinked issue was changed")
	}
	if err := w.a.sync.store.update(func(st *syncState) { st.Picks = []string{"todo_1"} }); err != nil {
		t.Fatal(err)
	}
	w.mustRun()
	w.mustRun()
	if l := w.link(); l.Ended || l.Conflicts[fieldTitle].Persona != "Changed apart" || len(w.issues) != 1 {
		t.Fatalf("%+v", l)
	}
}

// Everything Linear is ever sent is checked against what must stay in Persona.
func TestSyncSendsOnlyTitleNoteStatusAndLink(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, true, false)
	secret := "sk-" + strings.Repeat("a1B2", 8)
	w.todo("todo_task", "Ship the exporter", map[string]any{"item_type": "task", "origin": "conv_secret", "notes": "DISPATCH on box-7: run /home/me/repo/build.sh"})
	w.todo("todo_note", "Buy a lamp", map[string]any{"notes": "Warm light.\n\nSecond paragraph stays."})
	w.todo("todo_notesecret", "Renew the plan", map[string]any{"notes": "Card in the drawer.\n\nkey " + secret})
	w.todo("todo_titlesecret", "Rotate "+secret, nil)
	w.todo("todo_path", "Clean /home/me/Downloads", nil)
	w.mustRun()
	var texts []string
	for _, r := range w.requests("SyncCreate") {
		in := r.Variables["input"].(map[string]any)
		texts = append(texts, in["title"].(string)+"|"+in["description"].(string))
		if len(in) != 4 {
			t.Errorf("unexpected fields: %v", in)
		}
	}
	slices.Sort(texts)
	want := []string{"Buy a lamp|Warm light.\n\nPersona: persona://task/todo_note", "Renew the plan|Persona: persona://task/todo_notesecret", "Ship the exporter|Persona: persona://task/todo_task"}
	if !slices.Equal(texts, want) || len(w.state().Held) != 2 {
		t.Fatalf("%q %v", texts, w.state().Held)
	}
	w.set("todo_path", "title", "Clean the downloads folder")
	w.set("todo_note", "title", "Buy a lamp, password: hunter2")
	w.mustRun()
	if len(w.state().Held) != 1 || len(w.issues) != 4 {
		t.Fatalf("%v", w.state().Held)
	}
	var sent strings.Builder
	for _, r := range w.requests("") {
		data, _ := json.Marshal(r.Variables)
		sent.Write(data)
	}
	for _, bad := range []string{"DISPATCH", "box-7", "/home/", secret, "conv_secret", "Second paragraph", "drawer", "hunter2", w.hubURL} {
		if strings.Contains(sent.String(), bad) {
			t.Errorf("sent %q", bad)
		}
	}
}

func TestMayLeave(t *testing.T) {
	for _, bad := range []string{
		"ghp_0123456789abcdef", "lin_api_0123456789", "token: abc", "密码：abc", "API key = x", "AKIAIOSFODNN7EXAMPLE",
		"see ~/notes", "/Users/me/x", "C:\\Users\\me", "file:///x", "10.1.2.3 is down", "http://192.168.1.4:8080", "nas.local", "ssh me@box", "localhost:3000",
		"persona://task/x", "todo_0123456789abcdef", "01234567-89ab-4cde-8f01-23456789abcd", "Zm9vYmFyMTIzNDU2Nzg5MGFiY2RlZg9x2",
	} {
		if mayLeave(bad) {
			t.Errorf("let %q leave", bad)
		}
	}
	for _, fine := range []string{
		"Plan the reading list", "整理书架并列出 reading list", "Compare v1.2.3 and v2.0", "Read https://example.com/data-report", "TCP/IP and and/or", "Mail me@example.com",
		"Refactor the ExtensionSettingsPageController", "24/7 support by 2027", "Rename the token counter",
	} {
		if !mayLeave(fine) {
			t.Errorf("held back %q", fine)
		}
	}
	if got := syncTitle("a\r\n b\u200b\x00 👨\u200d👩"); got != "a b 👨\u200d👩" {
		t.Errorf("%q", got)
	}
}

func TestSyncRecordIsPrivateAndNeverOverwrittenWhenDamaged(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	path := filepath.Join(w.dir, "todo-sync.json")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), testKey) || strings.Contains(string(data), "synthetic-token") {
		t.Fatal("a credential is in the record")
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.restart()
	n := w.count("")
	if err := w.run(); !errors.Is(err, errSyncRecord) || w.count("") != n {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "{" {
		t.Fatal("the damaged record was overwritten")
	}
	if v, err := w.a.render(t.Context(), uiReq("en", 18, pageState{Tab: tabSync})); err != nil || !strings.Contains(viewJSON(t, v), "sync record cannot be read") {
		t.Fatal(err)
	}
}

// The tab is drawn in every state it can be in, for every locale and UI version.
func TestSyncViewsCheck(t *testing.T) {
	w := newSyncWorld(t)
	check := func(want ...string) {
		t.Helper()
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
				if strings.Contains(text, `"sync.`) || strings.Contains(text, "%!") {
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
	check("Off", "sync-save")
	w.on(syncAuto, false, false)
	w.todo("todo_c", "Conflicting", nil)
	w.todo("todo_t", "Agent work", map[string]any{"item_type": "task", "origin": "conv"})
	w.todo("todo_h", "password: x", nil)
	w.mustRun()
	w.todo("todo_p", "Something to pick", map[string]any{"owner_requested": false})
	w.set("todo_c", "title", "Mine")
	w.each(func(it *syncIssue) {
		if it.Title == "Conflicting" {
			it.Title = "Theirs"
		} else {
			it.State = syncStates["st-done"]
		}
	})
	w.mustRun()
	if out := os.Getenv("SYNC_VIEW_OUT"); out != "" { // the views behind the PR's screenshots
		for _, locale := range []string{"en", "zh-Hans"} {
			v, _ := w.a.render(t.Context(), uiReq(locale, 18, pageState{Tab: tabSync}))
			_ = os.WriteFile(filepath.Join(out, "sync-"+locale+".json"), []byte(viewJSON(t, v)), 0o600)
		}
	}
	check("Keep Persona", "Use Linear", "handed over is finished in Persona", "Not sent", "Something to pick", "persona://task/todo_c", "Unlink")
	if err := w.a.sync.store.update(func(st *syncState) {
		for id, l := range st.Links {
			for _, n := range []string{noticeLinearDeleted, noticePersonaDeleted, noticeWorkspace, noticeRefused} {
				x := l
				x.IssueID, x.Notice, x.Ended, x.CreatedAt = id+n, n, n != noticeRefused, time.Now()
				st.Links[x.IssueID] = x
			}
			x := l
			x.IssueID, x.Pending = id+"p", &syncPending{Side: fromLinear, Field: fieldTitle}
			st.Links[x.IssueID] = x
			x.IssueID, x.TodoID = id+"t", ""
			st.Links[x.IssueID] = x
		}
		st.Picks = []string{"todo_p"}
	}); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"token", "rate", "workspace", "missing", "full", "record", "persona", "linear"} {
		_ = w.a.sync.store.update(func(st *syncState) { st.LastErr = code })
		check("In progress", "refused", "no answer yet", "has not confirmed the to-do")
	}
}

func TestSyncScheduleReachesTheRun(t *testing.T) {
	w := newSyncWorld(t)
	w.on(syncAuto, false, false)
	w.todo("todo_1", "Through the hub", nil)
	prog := program(w.a)
	prog.Init = func(_ context.Context, _ *ext.Init, hub *ext.Hub) (map[string]any, error) {
		w.a.sync.sent = ledger(hub)
		return nil, nil
	}
	h := exttest.Start(t, manifest, exttest.Serve(t, prog))
	if err := h.Hear("event.todo.changed", wire.TodoChangedEvent{ID: "todo_1", Title: "Through the hub", What: "created"}); err != nil {
		t.Fatal(err)
	}
	if err := h.Call("schedule.run", map[string]any{"contribution": syncJob, "run": "20261205T070000Z-3fa9c1", "due": "2026-12-05T07:00:00Z", "attempt": 1, "language": "en", "time_zone": "UTC"}, nil); err != nil {
		t.Fatal(err)
	}
	if w.only().Title != "Through the hub" {
		t.Fatal(w.only())
	}
	if sent := h.Sent(); len(sent) != 1 || !strings.HasPrefix(sent[0].Text, "Through the hub\n") || sent[0].Setting != syncJob {
		t.Fatalf("not in the sent-as-user ledger: %+v", sent)
	}
}

// The words the assistant reads must not ask for a confirmation of their own: whether a write
// shows a card is the hub's decision (autonomous runs it, guided asks). confirm_always stays,
// so a broad allow rule still asks outside the autonomous tier.
func TestWritesLeaveConfirmationToTheHub(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range actionTools {
		names = append(names, tool.Name)
		if strings.Contains(strings.ToLower(tool.Description), "confirm") {
			t.Errorf("%s asks for its own confirmation: %s", tool.Name, tool.Description)
		}
		for _, word := range []string{"delete", "remove", "archive"} {
			if strings.Contains(tool.Name, word) {
				t.Errorf("%s deletes", tool.Name)
			}
		}
	}
	if got := m.Contributes.Connectors[0].ConfirmAlways; !slices.Equal(names, got) {
		t.Fatalf("confirm_always %v, writes %v", got, names)
	}
	if strings.Contains(handoffPromptText, "等我确认") {
		t.Fatal("the hand-off prompt asks to wait")
	}
}

// withBlockedSyncFile temporarily replaces todo-sync.json with a directory so
// atomic persistence fails deterministically under both root and non-root accounts.
func withBlockedSyncFile(t *testing.T, dir string, fn func()) {
	t.Helper()
	path := filepath.Join(dir, "todo-sync.json")
	backup := filepath.Join(dir, "todo-sync.json.bak")
	hadFile := false
	if err := os.Rename(path, backup); err == nil {
		hadFile = true
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		if hadFile {
			_ = os.Rename(backup, path)
		}
		t.Fatal(err)
	}
	defer func() {
		if err := os.Remove(path); err != nil && !t.Failed() {
			t.Errorf("remove blocking dir %s: %v", path, err)
		}
		if hadFile {
			if err := os.Rename(backup, path); err != nil && !t.Failed() {
				t.Errorf("restore sync state %s: %v", path, err)
			}
		}
	}()
	fn()
}

func TestSyncSettingsFailurePreservesGeneration(t *testing.T) {
	dir := t.TempDir()
	store := openSyncStore(dir)
	if err := store.settings(func(st *syncState) { st.Mode = syncAuto }); err != nil {
		t.Fatal(err)
	}
	_, _, gen := store.begin()

	withBlockedSyncFile(t, dir, func() {
		if err := store.settings(func(st *syncState) { st.Mode = syncOff }); !errors.Is(err, errSyncRecord) {
			t.Fatalf("expected errSyncRecord when sync file cannot be saved, got %v", err)
		}
		if got := store.generation(); got != gen {
			t.Fatalf("failed settings write bumped generation from %d to %d", gen, got)
		}
		if st, _ := store.snapshot(); st.Mode != syncAuto {
			t.Fatalf("failed settings write mutated mode to %q, want %q", st.Mode, syncAuto)
		}
	})

	if err := store.updateAt(gen, func(st *syncState) { st.LastErr = "" }); err != nil {
		t.Fatalf("in-flight run at gen %d was aborted after rolled-back settings failure: %v", gen, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSyncCanceledContextPreservesPicksAndChoices(t *testing.T) {
	t.Run("chosenIssues preserves choiceAdd", func(t *testing.T) {
		w := newSyncWorld(t)
		w.on(syncManual, false, false)
		w.issue("issue-1", "Keep my choice", "st-todo")
		w.press(func(st *syncState) { st.Choices = map[string]string{"issue-1": choiceAdd} })

		ctx, cancel := context.WithCancel(t.Context())
		st, _, gen := w.a.sync.store.begin()
		r := &syncRun{s: w.a.sync, st: st, gen: gen, now: w.now}
		origTransport := w.a.client.http.Transport
		w.a.client.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := http.DefaultTransport.RoundTrip(req)
			cancel()
			return resp, err
		})
		defer func() { w.a.client.http.Transport = origTransport }()

		_ = r.chosenIssues(ctx)
		if _, linked := w.state().Links["issue-1"]; !linked && w.state().Choices["issue-1"] != choiceAdd {
			t.Fatalf("canceled run dropped choiceAdd without creating link: state=%+v", w.state())
		}
	})

	t.Run("chosenTodos preserves manual pick", func(t *testing.T) {
		w := newSyncWorld(t)
		w.on(syncManual, false, false)
		w.todo("todo_1", "Keep my pick", nil)
		w.press(func(st *syncState) { st.Picks = []string{"todo_1"} })

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		st, _, gen := w.a.sync.store.begin()
		row, err := w.a.sync.hub.Get(t.Context(), "todo_1")
		if err != nil {
			t.Fatal(err)
		}
		r := &syncRun{s: w.a.sync, st: st, gen: gen, now: w.now, rows: map[string]todoRow{"todo_1": row}}
		_ = r.chosenTodos(ctx, map[string]syncLink{})
		if len(w.state().Links) == 0 && !slices.Contains(w.state().Picks, "todo_1") {
			t.Fatalf("canceled run deleted todo_1 from Picks without saving a link: state=%+v", w.state())
		}
	})

	t.Run("relink choiceAdd preserved on canceled makeTodo", func(t *testing.T) {
		w := newSyncWorld(t)
		w.on(syncManual, false, false)
		w.press(func(st *syncState) {
			st.Links["issue-1"] = syncLink{IssueID: "issue-1", Identifier: "ENG-1", From: fromLinear, Ended: true, Notice: noticeUnlinked, Linear: syncSide{Title: "Old"}}
			st.Choices = map[string]string{"issue-1": choiceAdd}
		})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		st, _, gen := w.a.sync.store.begin()
		r := &syncRun{s: w.a.sync, st: st, gen: gen, now: w.now, rows: map[string]todoRow{}}
		_ = r.link(ctx, st.Links["issue-1"])
		if l := w.state().Links["issue-1"]; l.Ended && w.state().Choices["issue-1"] != choiceAdd {
			t.Fatalf("canceled relink deleted choiceAdd while link remained ended: %+v", w.state())
		}
	})
}

type notifyHub struct {
	todoHub
	onList func()
}

func (h notifyHub) List(context.Context) ([]todoRow, bool, error) {
	h.onList()
	return nil, false, errTodoLater
}

func TestSyncUrgentKickPreemptsSlowKickAndStopsOnCancel(t *testing.T) {
	t.Run("preempts slower kick", func(t *testing.T) {
		ran := make(chan struct{}, 1)
		s := &todoSync{store: newSyncStore(""), now: time.Now}
		t.Cleanup(s.stopKick)
		_ = s.store.settings(func(st *syncState) { st.Mode = syncAuto })
		s.hub = notifyHub{onList: func() {
			select {
			case ran <- struct{}{}:
			default:
			}
		}}
		s.kick(time.Hour)
		s.kick(time.Millisecond)
		select {
		case <-ran:
		case <-time.After(2 * time.Second):
			t.Fatal("urgent kick was swallowed by slower pending kick")
		}
	})

	t.Run("respects parent context cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		s := &todoSync{store: newSyncStore(""), now: time.Now, parentCtx: ctx, hub: notifyHub{onList: func() {}}}
		_ = s.store.settings(func(st *syncState) { st.Mode = syncAuto })
		s.kick(time.Hour)
		cancel()
		s.stopKick()
		s.kick(time.Millisecond)
		s.kickMu.Lock()
		kicked := s.kicked
		s.kickMu.Unlock()
		if kicked {
			t.Fatal("kick scheduled timer after parent context was canceled")
		}
	})
}

func TestSyncSubSecondRenameHistoryWorkspaceAndHubEdgeCases(t *testing.T) {
	t.Run("renamedByMe compares RFC3339Nano timestamps properly", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"issue":{"history":{"nodes":[
				{"createdAt":"2026-12-01T10:00:00Z","toTitle":"Earlier","actor":{"isMe":false}},
				{"createdAt":"2026-12-01T10:00:00.500Z","toTitle":"Mine","actor":{"isMe":true}}
			]}}}}`))
		}))
		defer srv.Close()
		mine, err := newClient(srv.URL, testKey).renamedByMe(t.Context(), "issue-1", "Mine")
		if err != nil || !mine {
			t.Fatalf("renamedByMe sub-second comparison failed: mine=%v err=%v", mine, err)
		}
	})

	t.Run("syncByID detects workspace mismatch across batches", func(t *testing.T) {
		batch := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			batch++
			org := "org-1"
			if batch == 2 {
				org = "org-2"
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"data":{"organization":{"id":%q},"issues":{"nodes":[],"pageInfo":{"hasNextPage":false}}}}`, org)
		}))
		defer srv.Close()
		ids := make([]string, syncPageSize+1)
		for i := range ids {
			ids[i] = fmt.Sprintf("i-%d", i)
		}
		if _, _, err := newClient(srv.URL, testKey).syncByID(t.Context(), ids); !errors.Is(err, errSyncWorkspace) {
			t.Fatalf("expected errSyncWorkspace across batches, got %v", err)
		}
	})

	t.Run("hubTodos treats HTTP 408 as errTodoLater and rejects null body", func(t *testing.T) {
		if err := hubWriteError(&ext.HubHTTPError{StatusCode: http.StatusRequestTimeout}); !errors.Is(err, errTodoLater) {
			t.Fatalf("HTTP 408 mapped to %v, want errTodoLater", err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`null`))
		}))
		defer srv.Close()
		h, err := newHubTodos(srv.URL, "synthetic-token")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := h.List(t.Context()); !errors.Is(err, errTodoLater) {
			t.Fatalf("List on null JSON body returned %v, want errTodoLater", err)
		}
	})
}
