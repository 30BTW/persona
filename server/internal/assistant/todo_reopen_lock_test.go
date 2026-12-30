//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/db"
)

func TestTodoReopenWaitsBehindTerminalReviewAndPark(t *testing.T) {
	for _, state := range []string{todobook.ReviewAccepted, todobook.ReviewParked} {
		t.Run(state, func(t *testing.T) {
			e := newTodoEnv(t, nil)
			// Use a different to-do so the order is tested across the global writers.
			reopened := e.create("Reopen this").ID
			e.must("PATCH", "/api/v1/todos/"+reopened, `{"done":true}`)
			reviewed := e.create("Review this").ID
			if err := e.s.superviseTodo(t.Context(), reviewed, "conv1", nil, 0); err != nil {
				t.Fatal(err)
			}

			// Stop the terminal review or guarded park just after it takes the to-do writer.
			// A reopen must queue here without taking the ledger writer that this path needs next.
			s := e.s
			s.todos.writing.Lock()
			reopenDone := make(chan error, 1)
			go func() {
				_, err := s.editTodo(context.Background(), reopened, todoDoneEdit(false))
				reopenDone <- err
			}()
			holdingTodo := true
			defer func() {
				if holdingTodo {
					s.todos.writing.Unlock()
				}
				select {
				case err := <-reopenDone:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(5 * time.Second):
					t.Error("reopen did not finish after the to-do writer was released")
				}
			}()
			waitFor(t, "reopen at the write lock", func() bool {
				for _, stack := range goroutineStacks() {
					if strings.Contains(stack, "[sync.Mutex.Lock]") && strings.Contains(stack, "(*Service).editTodoWithCloseActivity") {
						return true
					}
				}
				return false
			})
			if !s.supervise.writeMu.TryLock() {
				t.Fatal("reopen holds the ledger writer while waiting for the to-do writer")
			}
			var closing *taskReviewClose
			if state == todobook.ReviewAccepted {
				closing = &taskReviewClose{reason: "accepted", accepted: true}
			}
			ledger, changed, err := s.updateSupervisionGuardedLockedAt(t.Context(), reviewed, time.Now(), func(cur Todo) bool {
				return cur.DoneAt == nil
			}, func(v *Supervision) bool {
				v.State = state
				return true
			}, closing)
			s.supervise.writeMu.Unlock()
			s.todos.writing.Unlock()
			holdingTodo = false
			if err != nil || !changed || ledger.State != state {
				t.Fatalf("review/park did not commit while reopen was queued: state=%s changed=%t err=%v", ledger.State, changed, err)
			}
			if closing != nil {
				if !closing.closed {
					t.Fatal("terminal review left the to-do open")
				}
				closing.after()
			}
		})
	}
}

func TestTodoReopenReleasesWritersWhileWaitingForIdleClose(t *testing.T) {
	e := newTodoEnv(t, nil)
	s := e.s
	id := e.create("Reopen after idle close").ID
	done := true
	if _, err := s.editTodo(t.Context(), id, db.TodoEdit{
		Done: &done, SetResponsible: true,
		Responsible: &db.TodoResponsible{Kind: db.ResponsibleSession, MachineID: "server", SessionID: "worker"},
	}); err != nil {
		t.Fatal(err)
	}
	s.todos.writing.Lock()
	release, why, ok := s.acquireIdleCloseFenceLocked("server", []string{"worker"})
	s.todos.writing.Unlock()
	if !ok {
		t.Fatalf("idle close fence: %s", why)
	}
	defer release()

	reopened := make(chan error, 1)
	go func() {
		_, err := s.editTodo(t.Context(), id, todoDoneEdit(false))
		reopened <- err
	}()
	waitFor(t, "reopen at the idle-close fence", func() bool {
		for _, stack := range goroutineStacks() {
			if strings.Contains(stack, "[select]") && strings.Contains(stack, "(*Service).lockTodoWritingForSessions") {
				return true
			}
		}
		return false
	})
	if !s.todos.writing.TryLock() {
		t.Fatal("reopen held the to-do writer while waiting for the idle close")
	}
	s.todos.writing.Unlock()
	if !s.supervise.writeMu.TryLock() {
		t.Fatal("reopen held the ledger writer while waiting for the idle close")
	}
	s.supervise.writeMu.Unlock()
	release()
	select {
	case err := <-reopened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reopen did not finish after the idle-close fence was released")
	}
}

// Every write below moves one session from a to-do to another and closes the first. A read that takes the bindings and
// the rows, or the rows twice, in two lock sections sees half of it.
func TestMergedTodoReadsSeeOneState(t *testing.T) {
	now, ref := time.Now(), [2]string{"box", "s1"}
	b := &todoBook{todos: map[string]*Todo{"p1": {ID: "p1", Origin: "c"}, "p2": {ID: "p2", Origin: "c"}}, activeBySession: map[[2]string]string{}}
	assign := func(open, done string) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.todos["t"+open] = &Todo{ID: "t" + open, Title: "open", Origin: "c", PartOf: "p" + open, Supervision: &Supervision{Supervisor: "lead" + open}}
		b.todos["t"+done] = &Todo{ID: "t" + done, Title: "done", Origin: "c", PartOf: "p" + done, DoneAt: &now, Supervision: &Supervision{State: todobook.ReviewAccepted}}
		b.activeBySession[ref] = "t" + open
	}
	assign("1", "2")
	same := func(a, b string) bool { return a == b }
	whileWriting(3000, func(int) {
		assign("2", "1")
		assign("1", "2")
	}, func(int) {
		if id, parent, bound := b.sessionWork(ref[0], ref[1]); !bound || parent != "lead"+id[1:] {
			t.Fatalf("session work: %s reports to %q", id, parent)
		}
		if !b.sessionProtection(ref[0], []string{ref[1]}, "", same).HasActiveOrUnknownTask() {
			t.Fatal("session protection: a working session counts as free to close")
		}
		if _, _, _, openAgents, _ := b.planParentCandidates("", "c", false, now); !openAgents[ref] {
			t.Fatal("plan parents: a working session is offered as finished")
		}
		accepted, open := b.orphanInputs()
		for _, row := range open {
			if row.PartOf != "" && len(accepted[row.PartOf]) != 0 {
				t.Fatalf("orphan inputs: %s is both open and accepted", row.ID)
			}
		}
	})
}

// Resolving a machine's alias can read the store, so no query may do it while it holds the to-dos' lock.
func TestTodoQueriesResolveAliasesOutsideTheLock(t *testing.T) {
	now, asked := time.Now(), 0
	b := &todoBook{activeBySession: map[[2]string]string{{"alias", "s1"}: "work"}, todos: map[string]*Todo{
		"lead": {ID: "lead", Origin: "c", DoneAt: &now, Agents: []TodoAgent{{MachineID: "box", SessionID: "lead-1", Source: sourceLeader}}},
		"work": {ID: "work", Origin: "c", Supervision: &Supervision{Supervisor: "alias/lead-1"}, Agents: []TodoAgent{{MachineID: "alias", SessionID: "s1"}}}}}
	b.gen.Store(1)
	canonical := func(machine string) string {
		asked++
		if !b.mu.TryLock() {
			t.Fatalf("resolved %q under the to-dos' lock", machine)
		}
		b.mu.Unlock()
		return strings.Replace(machine, "alias", "box", 1)
	}
	open, _, _ := b.cardCancellation("box", "s1", "", canonical)
	if !open || b.sessionTodoID("box", "s1", canonical) != "work" || !b.taskFollowers(canonical)[[2]string{"box", "s1"}] {
		t.Fatal("an agent linked under an alias was missed")
	}
	closed := b.closedDirectionRows(todobook.TodoIndexSnapshot(b.todos), map[string]bool{"work": true}, canonical)
	if tree := b.directionTreeRows(canonical); len(tree) != 2 || len(closed) != 2 || asked != 6 {
		t.Fatalf("leader named by an alias: tree %d rows, closed %d rows, %d lookups", len(tree), len(closed), asked)
	}
}

// whileWriting runs write over and over beside n calls of read.
func whileWriting(n int, write, read func(i int)) {
	var stop atomic.Bool
	var writer sync.WaitGroup
	writer.Go(func() {
		for i := 0; !stop.Load(); i++ {
			write(i)
		}
	})
	defer func() { stop.Store(true); writer.Wait() }()
	for i := range n {
		read(i)
	}
}

// A to-do is bound to its session until the write that closes it. A reader that looked at the binding and at the closed
// to-dos in two turns of the lock could find it in neither.
func TestTurnSupervisedSeesATaskOpenOrClosed(t *testing.T) {
	key, now := [2]string{"box", "s1"}, time.Now()
	task := &Todo{ID: "t", Supervision: &Supervision{Supervisor: "lead"}, Agents: []TodoAgent{{MachineID: key[0], SessionID: key[1]}}}
	b := &todoBook{todos: map[string]*Todo{"t": task}, activeBySession: map[[2]string]string{key: "t"}}
	whileWriting(50000, func(i int) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if i%2 == 0 {
			task.DoneAt = &now
			delete(b.activeBySession, key)
		} else {
			task.DoneAt = nil
			b.activeBySession[key] = "t"
		}
	}, func(int) {
		if !b.turnSupervised(key, now.Add(-time.Hour)) {
			t.Fatal("the task was neither open nor closed since the turn started")
		}
	})
}

// A line is written for one report. A writer that checked the report in one turn of the lock and wrote in the next could
// put it on the report that came between.
func TestProgressLineStaysWithItsReport(t *testing.T) {
	b := &todoBook{todos: map[string]*Todo{"t": {ID: "t", Supervision: &Supervision{Progress: &TaskProgress{}}}}}
	report := func() TaskProgress {
		b.mu.RLock()
		defer b.mu.RUnlock()
		return *b.todos["t"].Supervision.Progress
	}
	whileWriting(50000, func(i int) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.todos["t"].Supervision = &Supervision{Progress: &TaskProgress{At: time.Unix(int64(i), 0)}}
	}, func(int) {
		at := report().At
		b.setProgressLine("t", at, at.String())
		if p := report(); p.Line != "" && p.Line != p.At.String() {
			t.Fatalf("the report of %v carries the line of %s", p.At, p.Line)
		}
	})
	wrote := b.setProgressLine("gone", time.Time{}, "x")
	if gen := b.gen.Load(); gen != 0 || wrote {
		t.Fatalf("a line moved the generation to %d, or was written on a to-do that is gone", gen)
	}
}

// A leader pass skips a book still at the generation of its last clean pass, never one with a review half put in.
func TestLeaderTasksSkipOnlyAnUnchangedBook(t *testing.T) {
	b := &todoBook{todos: map[string]*Todo{"t": {ID: "t", PRs: []string{"pr"}, Supervision: &Supervision{Supervisor: "lead"}}}}
	lead := []string{"lead"}
	var put atomic.Uint64
	whileWriting(50000, func(i int) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.todos["t"].Supervision = &Supervision{Supervisor: "lead", Round: i}
		put.Add(1)
		runtime.Gosched()
		b.gen.Add(1)
	}, func(int) {
		clean, reviews := b.gen.Load(), put.Load()
		if _, _, skipped := b.leaderTasks(lead, true, time.Time{}, true, clean); skipped && reviews > clean {
			t.Fatalf("skipped at generation %d with review %d put in", clean, reviews)
		}
	})
	gen := b.gen.Load()
	if tasks, _, skipped := b.leaderTasks(lead, true, time.Time{}, true, gen); !skipped || tasks != nil {
		t.Fatal("an unchanged book was read again")
	}
	tasks, got, skipped := b.leaderTasks(lead, true, time.Time{}, false, gen)
	if skipped || got != gen || len(tasks) != 1 {
		t.Fatalf("a pass that may not skip: %v, %d of %d, %d tasks", skipped, got, gen, len(tasks))
	}
	tasks[0].PRs[0], tasks[0].Supervision.Supervisor = "edited", "edited"
	if again, _, _ := b.leaderTasks(lead, true, time.Time{}, false, 0); len(again) != 1 || again[0].PRs[0] != "pr" || again[0].Supervision.Supervisor != "lead" {
		t.Fatal("editing a task that was read changed the book")
	}
}

func TestBookWritesOfAMissingRow(t *testing.T) {
	b := &todoBook{todos: map[string]*Todo{}}
	b.setOrigin("gone", "conv2")
	b.setStage("gone", stages.TodoStage{Stage: "review"})
	if b.gen.Load() != 2 || len(b.todos) != 0 {
		t.Fatalf("generation %d, rows %v", b.gen.Load(), b.todos)
	}
	b.setFollowedPRs("gone", stages.TodoStage{})
	if b.gen.Load() != 2 {
		t.Fatal("followed PRs moved the generation")
	}
}
