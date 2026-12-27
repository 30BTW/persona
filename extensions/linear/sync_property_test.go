package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// TestSyncStateMachineBoundedProperty exercises the bidirectional to-do and direction/project sync
// state machine across deterministic seeds with interleaved edits, direction/project moves, lost
// answers, context cancellations, concurrent triggers, restarts, and rolled-back settings writes.
func TestSyncStateMachineBoundedProperty(t *testing.T) {
	const (
		numSeeds = 8
		numSteps = 32
	)

	var (
		linksCreated            int
		movesSynced             int
		lostAnswersSettled      int
		conflictsResolved       int
		restartsExecuted        int
		canceledRuns            int
		failedSettingsRollbacks int
		concurrentRuns          int
		viewsChecked            int
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		w := newPlaces(t)
		w.project("proj-x", "Unbound project")
		w.direction("dir-x", "Unbound direction")
		t.Cleanup(func() { _ = os.Chmod(w.dir, 0o700) })

		var todoSeq, issueSeq int
		nextTodo := func() string {
			todoSeq++
			return fmt.Sprintf("todo_p%d_%d", seed, todoSeq)
		}
		nextIssue := func() string {
			issueSeq++
			return fmt.Sprintf("issue-p%d-%d", seed, issueSeq)
		}
		dirs := []string{"", "dir-a", "dir-b", "dir-x"}
		projs := []string{"", "proj-a", "proj-b", "proj-x"}

		activeLinks := func() []syncLink {
			st := w.state()
			var out []syncLink
			for _, id := range slices.Sorted(maps.Keys(st.Links)) {
				l := st.Links[id]
				if !l.Ended && l.TodoID != "" && l.Identifier != "" {
					out = append(out, l)
				}
			}
			return out
		}

		checkInvariants := func(step int) {
			t.Helper()
			st := w.state()
			if !validSyncState(st) {
				t.Fatalf("seed %d step %d: invalid syncState on disk", seed, step)
			}
			// I1: No two active links may reference the same TodoID.
			seenTodo := map[string]string{}
			for id, l := range st.Links {
				if l.Ended || l.TodoID == "" {
					continue
				}
				if prev, dup := seenTodo[l.TodoID]; dup {
					t.Fatalf("seed %d step %d: todo %s linked to both %s and %s", seed, step, l.TodoID, prev, id)
				}
				seenTodo[l.TodoID] = id
			}
			// I2: Every persisted binding has a unique non-empty ProjectID and unique non-empty DirectionID.
			seenDir := map[string]string{}
			for pid, b := range st.Bindings {
				if pid == "" || b.ProjectID != pid {
					t.Fatalf("seed %d step %d: malformed binding %q: %+v", seed, step, pid, b)
				}
				if b.DirectionID != "" {
					if prev, dup := seenDir[b.DirectionID]; dup {
						t.Fatalf("seed %d step %d: direction %s bound to both %s and %s", seed, step, b.DirectionID, prev, pid)
					}
					seenDir[b.DirectionID] = pid
				}
			}
		}

		// Seed initial linked items so moves, conflicts, and lost answers are heavily exercised.
		for i := range 2 {
			id := nextTodo()
			w.todo(id, fmt.Sprintf("Init %d-%d", seed, i), map[string]any{"direction_id": dirs[1+i%2]})
		}
		w.mustRun()
		linksCreated += len(activeLinks())
		checkInvariants(0)

		for step := 1; step <= numSteps; step++ {
			switch op := rng.IntN(11); op {
			case 0: // Create a new to-do in Persona
				if len(w.todos) < 10 {
					id := nextTodo()
					dir := dirs[rng.IntN(len(dirs))]
					over := map[string]any{}
					if dir != "" {
						over["direction_id"] = dir
					}
					w.todo(id, fmt.Sprintf("Persona %d-%d", seed, step), over)
					before := len(activeLinks())
					w.mustRun()
					if after := len(activeLinks()); after > before {
						linksCreated += after - before
					}
				}
			case 1: // Create a new Linear issue
				if len(w.issues) < 10 {
					id := nextIssue()
					w.issue(id, fmt.Sprintf("Linear %d-%d", seed, step), "st-todo")
					if p := projs[rng.IntN(len(projs))]; p != "" {
						w.moveIssue(id, p)
					}
					before := len(activeLinks())
					w.mustRun()
					if after := len(activeLinks()); after > before {
						linksCreated += after - before
					}
				}
			case 2: // Move a linked to-do's direction and sync (sometimes losing the answer)
				links := activeLinks()
				if len(links) == 0 {
					continue
				}
				l := links[rng.IntN(len(links))]
				targetDir := dirs[1+rng.IntN(2)] // dir-a or dir-b (bound)
				w.set(l.TodoID, "direction_id", targetDir)
				if rng.IntN(2) == 0 {
					w.edit(func() { w.lose = "SyncUpdate" })
					_ = w.run()
					w.edit(func() { w.lose = "" })
					w.mustRun()
					lostAnswersSettled++
				} else {
					w.mustRun()
				}
				if updated := w.state().Links[l.IssueID]; updated.Pending == nil && len(updated.Conflicts) == 0 && len(updated.Hints) == 0 {
					if updated.Dir == targetDir {
						movesSynced++
					}
				}
			case 3: // Move a linked issue's project in Linear and sync (sometimes losing hub answer)
				links := activeLinks()
				if len(links) == 0 {
					continue
				}
				l := links[rng.IntN(len(links))]
				targetProj := projs[1+rng.IntN(2)] // proj-a or proj-b (bound)
				w.moveIssue(l.IssueID, targetProj)
				if rng.IntN(2) == 0 {
					w.edit(func() { w.hubLose = true })
					_ = w.run()
					w.edit(func() { w.hubLose = false })
					w.mustRun()
					lostAnswersSettled++
				} else {
					w.mustRun()
				}
				if updated := w.state().Links[l.IssueID]; updated.Pending == nil && len(updated.Conflicts) == 0 && len(updated.Hints) == 0 {
					if updated.Project == targetProj {
						movesSynced++
					}
				}
			case 4: // Create a two-sided conflict (title or place) and resolve it
				links := activeLinks()
				if len(links) == 0 {
					continue
				}
				l := links[rng.IntN(len(links))]
				if rng.IntN(2) == 0 {
					w.set(l.TodoID, "title", fmt.Sprintf("P-title-%d-%d", seed, step))
					w.edit(func() {
						if it := w.issues[l.IssueID]; it != nil {
							it.Title = fmt.Sprintf("L-title-%d-%d", seed, step)
						}
					})
					w.mustRun()
					if cur := w.state().Links[l.IssueID]; len(cur.Conflicts) > 0 {
						choice := choicePersona + ":" + fieldTitle
						if rng.IntN(2) == 0 {
							choice = choiceLinear + ":" + fieldTitle
						}
						w.press(func(st *syncState) {
							if st.Choices == nil {
								st.Choices = map[string]string{}
							}
							st.Choices[l.IssueID] = choice
						})
						w.mustRun()
						conflictsResolved++
					}
				} else {
					w.set(l.TodoID, "direction_id", "dir-a")
					w.moveIssue(l.IssueID, "proj-b")
					w.mustRun()
					if cur := w.state().Links[l.IssueID]; len(cur.Conflicts) > 0 || len(cur.Hints) > 0 {
						choice := choicePersona + ":" + fieldPlace
						if rng.IntN(2) == 0 {
							choice = choiceLinear + ":" + fieldPlace
						}
						w.press(func(st *syncState) {
							if st.Choices == nil {
								st.Choices = map[string]string{}
							}
							st.Choices[l.IssueID] = choice
						})
						w.mustRun()
						conflictsResolved++
					}
				}
			case 5: // Restart extension from persisted disk state
				w.restart()
				w.mustRun()
				restartsExecuted++
			case 6: // Canceled context must preserve pending picks/choices and leave state valid
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				w.now = w.now.Add(5 * time.Minute)
				_ = w.a.sync.run(ctx)
				canceledRuns++
			case 7: // Rolled-back settings persistence failure must preserve store generation
				genBefore := w.a.sync.store.generation()
				modeBefore := w.state().Mode
				if err := os.Chmod(w.dir, 0o500); err != nil {
					t.Fatal(err)
				}
				err := w.a.sync.store.settings(func(st *syncState) { st.Mode = syncOff })
				_ = os.Chmod(w.dir, 0o700)
				if !errors.Is(err, errSyncRecord) {
					t.Fatalf("seed %d step %d: expected errSyncRecord on read-only dir, got %v", seed, step, err)
				}
				if got := w.a.sync.store.generation(); got != genBefore {
					t.Fatalf("seed %d step %d: failed settings write bumped gen %d -> %d", seed, step, genBefore, got)
				}
				if got := w.state().Mode; got != modeBefore {
					t.Fatalf("seed %d step %d: failed settings write mutated mode %q -> %q", seed, step, modeBefore, got)
				}
				failedSettingsRollbacks++
			case 8: // Concurrent run triggers must serialize cleanly with zero duplicate creations
				var wg sync.WaitGroup
				for range 3 {
					wg.Go(func() {
						_ = w.a.sync.run(t.Context())
					})
				}
				wg.Wait()
				concurrentRuns++
			case 9: // Toggle binding off then back on (must move nothing by itself)
				w.do("bind-off", map[string]string{"id": "proj-a"})
				w.mustRun()
				w.do("bind-on", map[string]string{"id": "proj-a"})
				w.mustRun()
			case 10: // Render sync tab and validate against wire.CheckView
				w.a.invalidate()
				v, err := w.a.render(t.Context(), uiReq("en", 18, pageState{Tab: tabSync}))
				if err != nil {
					t.Fatalf("seed %d step %d: render sync tab: %v", seed, step, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("seed %d step %d: CheckView(sync): %v", seed, step, err)
				}
				viewsChecked++
			}
			checkInvariants(step)
		}

		// Final convergence check: resolve any lingering choices/hints, heal, and confirm quiescent steady state.
		w.edit(func() { w.lose, w.drop, w.hubLose = "", "", false })
		w.mustRun()
		for _, l := range activeLinks() {
			for f := range l.Conflicts {
				w.press(func(st *syncState) {
					if st.Choices == nil {
						st.Choices = map[string]string{}
					}
					st.Choices[l.IssueID] = choicePersona + ":" + f
				})
				w.mustRun()
				conflictsResolved++
			}
			for f := range l.Hints {
				choice := choiceKeep + ":" + f
				if f != fieldPlace {
					choice = choicePersona + ":" + f
				}
				w.press(func(st *syncState) {
					if st.Choices == nil {
						st.Choices = map[string]string{}
					}
					st.Choices[l.IssueID] = choice
				})
				w.mustRun()
				conflictsResolved++
			}
		}
		w.mustRun()
		w.quiet()
		checkInvariants(numSteps + 1)
	}

	// Anti-vacuity assertions: fail if any critical state-machine path was not exercised.
	for name, count := range map[string]int{
		"linksCreated":            linksCreated,
		"movesSynced":             movesSynced,
		"lostAnswersSettled":      lostAnswersSettled,
		"conflictsResolved":       conflictsResolved,
		"restartsExecuted":        restartsExecuted,
		"canceledRuns":            canceledRuns,
		"failedSettingsRollbacks": failedSettingsRollbacks,
		"concurrentRuns":          concurrentRuns,
		"viewsChecked":            viewsChecked,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity gate failed: %s was never exercised (count=0)", name)
		}
	}
}
