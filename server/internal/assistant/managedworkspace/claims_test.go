package managedworkspace

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestStoppedHoldersAreEdgesPerMachine(t *testing.T) {
	b := NewOccupancy()
	ended := []StoppedHolder{Stopped("writer", "/work"), Stopped("writer", "/docs")}
	want := []string{"/work", "/docs"}
	const n = 8
	changes := make(chan []string, n)
	for range n {
		go func() { changes <- b.NewlyStopped("one", ended) }()
	}
	var paths []string
	for range n {
		paths = append(paths, (<-changes)...)
	}
	if !slices.Equal(paths, want) {
		t.Fatalf("simultaneous pushes drained %v", paths)
	}
	if got := b.NewlyStopped("two", ended); !slices.Equal(got, want) {
		t.Fatalf("same session on another machine drained %v", got)
	}
	b.NewlyStopped("one", nil)
	if got := b.NewlyStopped("two", ended); len(got) != 0 {
		t.Fatalf("another machine's live list reset the stop: %v", got)
	}
	if got := b.NewlyStopped("one", ended); !slices.Equal(got, want) {
		t.Fatalf("missed the next stop: %v", got)
	}
}

func TestQueueTimeSurvivesClockReversal(t *testing.T) {
	b := NewOccupancy()
	t0 := time.Now().UTC().Truncate(time.Microsecond)
	for i, now := range []time.Time{t0.Add(time.Nanosecond), t0, t0.Add(-time.Minute)} {
		if got := b.QueueTime(now); got != t0.Add(time.Duration(i)*time.Microsecond) {
			t.Fatalf("queue position %d = %v", i, got)
		}
	}
}

type checkoutQueue struct {
	book            *Occupancy
	job             *waitingCheckout
	lookups         int
	occupiedAtClaim bool
}

func (q *checkoutQueue) WorkspaceWaiters(ctx context.Context, machine, cwd string) (string, []Waiter) {
	return machine, []Waiter{WaitingTask(q.job, "next", "Title", cwd)}
}

func (q *checkoutQueue) PrioritizeOwnerRequests(context.Context) bool { return false }
func (q *checkoutQueue) WorkspaceDirectory(_ context.Context, m, path string) Directory {
	return At(m, path)
}
func (q *checkoutQueue) WorkspaceOccupant(_ context.Context, machine, path, except string, isolated bool) (string, string, string) {
	q.lookups++
	if q.occupiedAtClaim && q.lookups == 2 {
		return "concurrent", "Concurrent", path
	}
	id, dir := q.book.Claimant(At(machine, path), path, except, func(string) bool { return false })
	return id, "", dir
}

type waitingCheckout struct {
	saved, started int
	conflict       bool
	finish         func()
}

func (*waitingCheckout) Ready(context.Context, string) bool                { return true }
func (*waitingCheckout) ShowOwner(context.Context, string, string, string) {}
func (w *waitingCheckout) SaveClaim(context.Context) bool {
	w.saved++
	return !w.conflict
}
func (w *waitingCheckout) Start(_ context.Context, _ string, done func()) {
	w.started++
	w.finish = done
}

func TestWorkspaceDispatchRechecksThenReleasesFailedClaim(t *testing.T) {
	b := NewOccupancy()
	job := &waitingCheckout{}
	q := &checkoutQueue{book: &b, job: job, occupiedAtClaim: true}
	drain := func() { b.Drain(t.Context(), q, "box", "/work") }
	drain()
	if job.saved != 0 || job.started != 0 || b.Dispatching("next") {
		t.Fatal("a writer appeared during selection but the waiter claimed its directory")
	}
	job.conflict = true
	drain()
	if job.saved != 1 || job.started != 0 || b.Owns(At("box", "/work"), "next") || b.Dispatching("next") {
		t.Fatal("failed queue comparison leaked a claim or launched a task")
	}
	job.conflict = false
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(drain)
	}
	wg.Wait()
	if job.saved != 2 || job.started != 1 || !b.Owns(At("box", "/work"), "next") || !b.Dispatching("next") {
		t.Fatalf("successful saves=%d launches=%d dispatching=%v", job.saved-1, job.started, b.Dispatching("next"))
	}
	job.finish()
	if b.Dispatching("next") {
		t.Fatal("finished launch still dispatching")
	}
}

type multiWaiterQueue struct {
	book    *Occupancy
	waiters []Waiter
}

func (q *multiWaiterQueue) WorkspaceWaiters(_ context.Context, machine, _ string) (string, []Waiter) {
	return machine, slices.Clone(q.waiters)
}
func (q *multiWaiterQueue) PrioritizeOwnerRequests(context.Context) bool { return false }
func (q *multiWaiterQueue) WorkspaceDirectory(_ context.Context, m, path string) Directory {
	return At(m, path)
}
func (q *multiWaiterQueue) WorkspaceOccupant(_ context.Context, machine, path, except string, _ bool) (string, string, string) {
	id, dir := q.book.Claimant(At(machine, path), path, except, func(string) bool { return false })
	return id, "", dir
}

type multiWaiterJob struct {
	ready       bool
	saveOK      bool
	saved       int
	started     int
	shownOwners []string
	finish      func()
}

func (j *multiWaiterJob) Ready(context.Context, string) bool { return j.ready }
func (j *multiWaiterJob) SaveClaim(context.Context) bool {
	j.saved++
	return j.saveOK
}
func (j *multiWaiterJob) ShowOwner(_ context.Context, _, id, _ string) {
	j.shownOwners = append(j.shownOwners, id)
}
func (j *multiWaiterJob) Start(_ context.Context, _ string, done func()) {
	j.started++
	j.finish = done
}

func TestDrainContinuesToNextWaiterAfterSaveClaimConflict(t *testing.T) {
	b := NewOccupancy()
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	stale := &multiWaiterJob{ready: true, saveOK: false}
	next := &multiWaiterJob{ready: true, saveOK: true}
	third := &multiWaiterJob{ready: true, saveOK: true}

	q := &multiWaiterQueue{
		book: &b,
		waiters: []Waiter{
			WaitingTask(stale, "todo-stale", "Stale", "/work").QueuedBehind("old", nil, t0),
			WaitingTask(next, "todo-next", "Next", "/work").QueuedBehind("old", nil, t0.Add(time.Second)),
			WaitingTask(third, "todo-third", "Third", "/work").QueuedBehind("old", nil, t0.Add(2*time.Second)),
		},
	}

	b.Drain(t.Context(), q, "box", "/work")

	if stale.saved != 1 || stale.started != 0 || b.Owns(At("box", "/work"), "todo-stale") {
		t.Fatalf("stale waiter: saved=%d started=%d owns=%v", stale.saved, stale.started, b.Owns(At("box", "/work"), "todo-stale"))
	}
	if next.saved != 1 || next.started != 1 || !b.Owns(At("box", "/work"), "todo-next") || !b.Dispatching("todo-next") {
		t.Fatalf("next ready waiter was stranded after SaveClaim conflict: saved=%d started=%d owns=%v dispatching=%v",
			next.saved, next.started, b.Owns(At("box", "/work"), "todo-next"), b.Dispatching("todo-next"))
	}
	if third.started != 0 || !slices.Equal(third.shownOwners, []string{"todo-next"}) {
		t.Fatalf("third waiter: started=%d shownOwners=%v, want [todo-next]", third.started, third.shownOwners)
	}
}

func TestDrainStartsFirstEligibleClaimableWaiterProperty(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "n")
		b := NewOccupancy()
		jobs := make([]*multiWaiterJob, n)
		waiters := make([]Waiter, n)
		wantWinner := -1
		for i := range n {
			ready := rapid.Bool().Draw(rt, fmt.Sprintf("ready_%d", i))
			saveOK := rapid.Bool().Draw(rt, fmt.Sprintf("saveOK_%d", i))
			jobs[i] = &multiWaiterJob{ready: ready, saveOK: saveOK}
			id := fmt.Sprintf("todo-%d", i)
			waiters[i] = WaitingTask(jobs[i], id, id, "/work").QueuedBehind("prev", nil, base.Add(time.Duration(i)*time.Second))
			if wantWinner < 0 && ready && saveOK {
				wantWinner = i
			}
		}
		q := &multiWaiterQueue{book: &b, waiters: waiters}
		b.Drain(context.Background(), q, "box", "/work")

		startedCount := 0
		for i, j := range jobs {
			startedCount += j.started
			id := fmt.Sprintf("todo-%d", i)
			if i == wantWinner {
				if j.started != 1 || !b.Owns(At("box", "/work"), id) || !b.Dispatching(id) {
					rt.Fatalf("winner %d not started/owned/dispatching", i)
				}
			} else {
				if j.started != 0 || b.Owns(At("box", "/work"), id) || b.Dispatching(id) {
					rt.Fatalf("non-winner %d started=%d owns=%v dispatching=%v", i, j.started, b.Owns(At("box", "/work"), id), b.Dispatching(id))
				}
			}
			if wantWinner >= 0 && i > wantWinner {
				wantID := fmt.Sprintf("todo-%d", wantWinner)
				if !slices.Equal(j.shownOwners, []string{wantID}) {
					rt.Fatalf("trailing waiter %d shownOwners=%v, want [%s]", i, j.shownOwners, wantID)
				}
			}
		}
		if wantWinner < 0 && startedCount != 0 {
			rt.Fatalf("expected 0 started, got %d", startedCount)
		}
		if wantWinner >= 0 && startedCount != 1 {
			rt.Fatalf("expected 1 started, got %d", startedCount)
		}
	})
}
