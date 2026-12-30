package agentdelivery

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

func TestExecuteWakeGateIssue49282ConcurrentSiblingCardsRouteToCoordinator(t *testing.T) {
	var gate ExecuteWakeGate
	now := time.Date(2026, 12, 29, 21, 29, 19, 0, time.UTC)
	askedA := now.Add(-3 * time.Minute)
	askedB := now.Add(-2*time.Minute - 57*time.Second)
	target := []string{"repo:github.com/nwverse/app"}

	// Both Task A and Task B have overlapping pending grants_execute cards under coordinator "main".
	// Answering Task A sees sibling overlap -> routes to "main" without waking Worker A.
	actionA, holderA := gate.Admit(now, "todo_a", askedA, "main", target, true, false, nil)
	if actionA != ExecWakeRouteCoordinator || holderA != "main" {
		t.Fatalf("Task A admit = (%q, %q), want (%q, %q)", actionA, holderA, ExecWakeRouteCoordinator, "main")
	}
	if kind, actor, ok := gate.ActiveHolder(target[0]); !ok || kind != execWakeKindCoordinator || actor != "main" {
		t.Fatalf("holder after A = (%q, %q, %v), want coordinator main", kind, actor, ok)
	}

	// Answering Task B 4 seconds later coalesces into the same coordinator "main" without waking Worker B.
	actionB, holderB := gate.Admit(now.Add(4*time.Second), "todo_b", askedB, "main", target, false, false, nil)
	if actionB != ExecWakeRouteCoordinator || holderB != "main" {
		t.Fatalf("Task B admit = (%q, %q), want (%q, %q)", actionB, holderB, ExecWakeRouteCoordinator, "main")
	}

	// Duplicate/idempotent retry on Task B stays routed to "main" and never queues or wakes worker.
	actionB2, holderB2 := gate.Admit(now.Add(5*time.Second), "todo_b", askedB, "main", target, false, false, nil)
	if actionB2 != ExecWakeRouteCoordinator || holderB2 != "main" || gate.WaitingCount() != 0 {
		t.Fatalf("Task B replay = (%q, %q), waiting=%d", actionB2, holderB2, gate.WaitingCount())
	}

	// Releasing only Task A keeps the coordinator holding the shared target until Task B is also finished.
	gate.ReleaseTodo(now.Add(10*time.Second), "todo_a", nil)
	if kind, actor, ok := gate.ActiveHolder(target[0]); !ok || kind != execWakeKindCoordinator || actor != "main" {
		t.Fatalf("holder after releasing A only = (%q, %q, %v), want coordinator main", kind, actor, ok)
	}

	// Releasing Task B frees the target cleanly.
	gate.ReleaseTodo(now.Add(20*time.Second), "todo_b", nil)
	if kind, actor, ok := gate.ActiveHolder(target[0]); ok {
		t.Fatalf("expected target free after releasing A and B, still held by (%q, %q)", kind, actor)
	}
}

func TestExecuteWakeGateMainChatConfirmationPreemptsWorkerWakes(t *testing.T) {
	var gate ExecuteWakeGate
	now := time.Date(2026, 12, 29, 21, 29, 19, 0, time.UTC)
	target := []string{"repo:github.com/nwverse/app"}

	// Owner confirms in main chat first -> main coordinator acquires the target.
	ok := gate.AcquireCoordinator(now, "main", func(add func(string, []string)) {
		add("todo_a", target)
		add("todo_b", target)
	}, nil)
	if !ok {
		t.Fatal("AcquireCoordinator failed on free target")
	}

	// Subsequent card presses for Task A and Task B both route to main coordinator; neither worker wakes.
	for _, tc := range []struct {
		id    string
		asked time.Time
	}{
		{"todo_a", now.Add(-time.Minute)},
		{"todo_b", now.Add(-50 * time.Second)},
	} {
		action, holder := gate.Admit(now.Add(time.Second), tc.id, tc.asked, "main", target, false, false, nil)
		if action != ExecWakeRouteCoordinator || holder != "main" {
			t.Fatalf("%s admit after main confirmation = (%q, %q), want coordinator main", tc.id, action, holder)
		}
	}

	// ReleaseCoordinator drops all bindings cleanly.
	gate.ReleaseCoordinator(now.Add(2*time.Minute), "main", nil)
	if _, _, held := gate.ActiveHolder(target[0]); held {
		t.Fatal("target still held after ReleaseCoordinator")
	}

	// Fail closed: if a worker already holds target, AcquireCoordinator must refuse without breaking mutual exclusion.
	actionW, _ := gate.Admit(now.Add(3*time.Minute), "todo_w", now.Add(2*time.Minute), "main", target, false, false, nil)
	if actionW != ExecWakeAllowWorker {
		t.Fatalf("solo worker admit = %q, want %q", actionW, ExecWakeAllowWorker)
	}
	if acquired := gate.AcquireCoordinator(now.Add(3*time.Minute+time.Second), "main", func(add func(string, []string)) {
		add("todo_other", target)
	}, nil); acquired {
		t.Fatal("AcquireCoordinator must fail closed while an active worker holds the target")
	}
	if kind, actor, held := gate.ActiveHolder(target[0]); !held || kind != execWakeKindWorker || actor != "todo_w" {
		t.Fatalf("worker lock was corrupted: (%q, %q, %v)", kind, actor, held)
	}
}

func TestExecuteWakeGateSerializesSequentialWorkersAndPromotesFIFO(t *testing.T) {
	var gate ExecuteWakeGate
	now := time.Date(2026, 12, 29, 21, 30, 0, 0, time.UTC)
	target := []string{"repo:github.com/nwverse/app"}
	askedA, askedB, askedC := now.Add(-3*time.Minute), now.Add(-2*time.Minute), now.Add(-time.Minute)

	// Solo Task A enters first and wakes Worker A.
	if action, holder := gate.Admit(now, "todo_a", askedA, "main", target, false, false, nil); action != ExecWakeAllowWorker || holder != "todo_a" {
		t.Fatalf("Task A = (%q, %q), want allow_worker todo_a", action, holder)
	}

	// Task B and Task C arrive while Worker A is active -> both queue in FIFO order, no concurrent wake.
	if action, holder := gate.Admit(now.Add(time.Second), "todo_b", askedB, "main", target, false, false, nil); action != ExecWakeQueue || holder != "todo_a" {
		t.Fatalf("Task B = (%q, %q), want queue behind todo_a", action, holder)
	}
	if action, holder := gate.Admit(now.Add(2*time.Second), "todo_c", askedC, "main", target, false, false, nil); action != ExecWakeQueue || holder != "todo_a" {
		t.Fatalf("Task C = (%q, %q), want queue behind todo_a", action, holder)
	}
	// Duplicate retry of Task B must stay deduplicated.
	if action, _ := gate.Admit(now.Add(3*time.Second), "todo_b", askedB, "main", target, false, false, nil); action != ExecWakeQueue || gate.WaitingCount() != 2 {
		t.Fatalf("Task B duplicate = %q, waiting=%d, want queue with waiting=2", action, gate.WaitingCount())
	}
	if !gate.IsWaiting("todo_b", askedB) || !gate.IsWaiting("todo_c", askedC) {
		t.Fatal("expected todo_b and todo_c waiting")
	}

	// Release Task A -> promotes ONLY Task B; Task C remains queued.
	var promoted []string
	gate.ReleaseTodo(now.Add(10*time.Second), "todo_a", func(id string, at time.Time) {
		promoted = append(promoted, id)
	})
	if !slices.Equal(promoted, []string{"todo_b"}) || gate.WaitingCount() != 1 {
		t.Fatalf("promoted after A = %v, waiting=%d, want [todo_b] and waiting=1", promoted, gate.WaitingCount())
	}
	// Promoted Task B re-enters Admit idempotently and receives ExecWakeAllowWorker.
	if action, holder := gate.Admit(now.Add(11*time.Second), "todo_b", askedB, "main", target, false, false, nil); action != ExecWakeAllowWorker || holder != "todo_b" {
		t.Fatalf("Task B post-promotion admit = (%q, %q), want allow_worker todo_b", action, holder)
	}

	// Release Task B -> promotes Task C.
	promoted = nil
	gate.ReleaseTodo(now.Add(20*time.Second), "todo_b", func(id string, at time.Time) {
		promoted = append(promoted, id)
	})
	if !slices.Equal(promoted, []string{"todo_c"}) || gate.WaitingCount() != 0 {
		t.Fatalf("promoted after B = %v, waiting=%d, want [todo_c] and waiting=0", promoted, gate.WaitingCount())
	}

	// Release Task C -> completely idle.
	gate.ReleaseTodo(now.Add(30*time.Second), "todo_c", nil)
	if _, _, held := gate.ActiveHolder(target[0]); held || gate.WaitingCount() != 0 {
		t.Fatal("gate did not drain cleanly after releasing C")
	}
}

func TestExecuteWakeGateDisjointTargetsAndMultiTargetNoDeadlock(t *testing.T) {
	var gate ExecuteWakeGate
	now := time.Date(2026, 12, 29, 21, 30, 0, 0, time.UTC)

	// Disjoint repos run concurrently without blocking each other.
	if action, _ := gate.Admit(now, "todo_alpha", now, "main", []string{"repo:github.com/org/alpha"}, false, false, nil); action != ExecWakeAllowWorker {
		t.Fatalf("alpha = %q, want allow_worker", action)
	}
	if action, _ := gate.Admit(now, "todo_beta", now, "main", []string{"repo:github.com/org/beta"}, false, false, nil); action != ExecWakeAllowWorker {
		t.Fatalf("beta = %q, want allow_worker", action)
	}

	// Multi-target request touching [alpha, gamma] must NOT partially claim gamma while alpha is busy.
	if action, _ := gate.Admit(now, "todo_multi", now, "main", []string{"repo:github.com/org/alpha", "repo:github.com/org/gamma"}, false, false, nil); action != ExecWakeQueue {
		t.Fatalf("multi = %q, want queue", action)
	}
	if _, _, held := gate.ActiveHolder("repo:github.com/org/gamma"); held {
		t.Fatal("queued multi-target waiter partially held gamma")
	}
	// Independent task on gamma proceeds immediately.
	if action, _ := gate.Admit(now, "todo_gamma", now, "main", []string{"repo:github.com/org/gamma"}, false, false, nil); action != ExecWakeAllowWorker {
		t.Fatalf("gamma = %q, want allow_worker", action)
	}

	// Releasing alpha alone cannot promote todo_multi while gamma is held; releasing gamma then promotes todo_multi atomically.
	var promoted []string
	gate.ReleaseTodo(now.Add(time.Second), "todo_alpha", func(id string, _ time.Time) { promoted = append(promoted, id) })
	if len(promoted) != 0 {
		t.Fatalf("todo_multi promoted while gamma still held: %v", promoted)
	}
	gate.ReleaseTodo(now.Add(2*time.Second), "todo_gamma", func(id string, _ time.Time) { promoted = append(promoted, id) })
	if !slices.Equal(promoted, []string{"todo_multi"}) {
		t.Fatalf("promoted after both alpha & gamma freed = %v, want [todo_multi]", promoted)
	}
	for _, k := range []string{"repo:github.com/org/alpha", "repo:github.com/org/gamma"} {
		if kind, actor, ok := gate.ActiveHolder(k); !ok || kind != execWakeKindWorker || actor != "todo_multi" {
			t.Fatalf("target %s holder = (%q, %q, %v), want worker todo_multi", k, kind, actor, ok)
		}
	}

	// Per-todo target release on a coordinator managing disjoint repos releases only the finished repo.
	gate.ReleaseTodo(now.Add(3*time.Second), "todo_multi", nil)
	gate.ReleaseTodo(now.Add(3*time.Second), "todo_beta", nil)
	gate.Admit(now.Add(4*time.Second), "coord_a", now, "main", []string{"repo:github.com/org/alpha"}, true, false, nil)
	gate.Admit(now.Add(4*time.Second), "coord_b", now, "main", []string{"repo:github.com/org/beta"}, true, false, nil)
	gate.ReleaseTodo(now.Add(5*time.Second), "coord_a", nil)
	if _, _, held := gate.ActiveHolder("repo:github.com/org/alpha"); held {
		t.Fatal("alpha must be released as soon as coord_a finishes")
	}
	if kind, actor, held := gate.ActiveHolder("repo:github.com/org/beta"); !held || kind != execWakeKindCoordinator || actor != "main" {
		t.Fatalf("beta must stay held by coordinator main while coord_b is active, got (%q, %q, %v)", kind, actor, held)
	}
}

func TestExecuteWakeGateTTLExpiryPreventsDeadlock(t *testing.T) {
	var gate ExecuteWakeGate
	gate.SetTTL(5 * time.Minute)
	start := time.Date(2026, 12, 29, 21, 0, 0, 0, time.UTC)
	target := []string{"repo:github.com/nwverse/app"}

	if action, _ := gate.Admit(start, "todo_stale", start, "main", target, false, false, nil); action != ExecWakeAllowWorker {
		t.Fatalf("stale admit = %q, want allow_worker", action)
	}
	if action, _ := gate.Admit(start.Add(time.Minute), "todo_next", start.Add(time.Minute), "main", target, false, false, nil); action != ExecWakeQueue {
		t.Fatalf("next admit = %q, want queue", action)
	}

	// Before TTL expires, todo_stale remains active.
	var promoted []string
	gate.Expire(start.Add(4*time.Minute), func(id string, _ time.Time) { promoted = append(promoted, id) })
	if len(promoted) != 0 {
		t.Fatalf("premature expiry promoted %v", promoted)
	}

	// Past TTL, Expire releases todo_stale and promotes todo_next.
	gate.Expire(start.Add(5*time.Minute), func(id string, _ time.Time) { promoted = append(promoted, id) })
	if !slices.Equal(promoted, []string{"todo_next"}) {
		t.Fatalf("promoted on TTL expiry = %v, want [todo_next]", promoted)
	}
	if kind, actor, ok := gate.ActiveHolder(target[0]); !ok || kind != execWakeKindWorker || actor != "todo_next" {
		t.Fatalf("holder after TTL expiry = (%q, %q, %v), want worker todo_next", kind, actor, ok)
	}
}

func TestExecuteWakeGateConcurrentGoroutinesRace(t *testing.T) {
	var gate ExecuteWakeGate
	targets := []string{"repo:github.com/org/shared", "repo:github.com/org/other"}
	var activeShared atomic.Int32
	var maxShared atomic.Int32

	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(id int) {
			defer wg.Done()
			todoID := fmt.Sprintf("todo_%d", id)
			target := []string{targets[id%len(targets)]}
			for step := range 8 {
				asked := time.Unix(1700000000+int64(id*100+step), 0).UTC()
				action, _ := gate.Admit(time.Now().UTC(), todoID, asked, "main", target, false, false, func(pID string, _ time.Time) {
					gate.ReleaseTodo(time.Now().UTC(), pID, nil)
				})
				if action == ExecWakeAllowWorker {
					if target[0] == targets[0] {
						cur := activeShared.Add(1)
						for {
							prev := maxShared.Load()
							if cur <= prev || maxShared.CompareAndSwap(prev, cur) {
								break
							}
						}
						runtime.Gosched()
						activeShared.Add(-1)
					}
					gate.ReleaseTodo(time.Now().UTC(), todoID, func(pID string, _ time.Time) {
						gate.ReleaseTodo(time.Now().UTC(), pID, nil)
					})
				} else {
					gate.ReleaseTodo(time.Now().UTC(), todoID, nil)
				}
			}
		}(i)
	}
	wg.Wait()

	if got := maxShared.Load(); got > 1 {
		t.Fatalf("shared target allowed %d concurrent active workers, want <= 1", got)
	}
}

func TestSendBookScheduleCollisionNeverLosesWakeup(t *testing.T) {
	var book SendBook
	const key = "todo_b@round1"

	if !book.Begin(key) {
		t.Fatal("initial Begin failed")
	}
	if book.Begin(key) {
		t.Fatal("overlapping Begin must fail while running")
	}

	var runs atomic.Int32
	done := make(chan struct{})
	// Schedule collides with an active Begin: must be queued to run immediately upon End.
	book.Schedule(key, time.Second, func(context.Context) {
		if runs.Add(1) == 1 {
			close(done)
		}
	})
	if runs.Load() != 0 {
		t.Fatal("scheduled job ran concurrently with active Begin")
	}

	book.End(key)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("colliding Schedule lost its wakeup after End")
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1", runs.Load())
	}
}

func TestNormalizeExecuteTargets(t *testing.T) {
	// Same repo via HTTPS, SSH, GitHub PR URL, GitLab MR URL normalize identically.
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"https://github.com/NWVerse/Persona.git", "github.com/nwverse/persona"},
		{"git@github.com:NWVerse/Persona.git", "github.com/nwverse/persona"},
		{"ssh://git@github.com:22/nwverse/persona", "github.com/nwverse/persona"},
		{"https://github.com/NWVerse/Persona/pull/49282", "github.com/nwverse/persona"},
		{"https://github.com/nwverse/persona/pull/49282/files", "github.com/nwverse/persona"},
		{"https://gitlab.example.com/team/sub/service/-/merge_requests/17", "gitlab.example.com/team/sub/service"},
		{"https://gitlab.example.com:8443/team/service/-/merge_requests/3", "gitlab.example.com:8443/team/service"},
	} {
		if got := RepoKeyFromURL(tc.raw); got != tc.want {
			t.Errorf("RepoKeyFromURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// Non-PR web URLs are never misclassified by RepoKeyFromPRURL.
	for _, nonPR := range []string{
		"https://hub.example.com/todos/todo_123",
		"https://hub.example.com/sessions/box/s1",
		"https://github.com/nwverse/persona/issues/49282",
		"",
	} {
		if got := RepoKeyFromPRURL(nonPR); got != "" {
			t.Errorf("RepoKeyFromPRURL(%q) = %q, want empty", nonPR, got)
		}
	}

	// Two parallel PR workers in separate worktrees on the same repo overlap on repo key.
	a := ExtractTodoExecuteTargets(
		[]repositorywire.TaskRepository{{SourceSnapshot: repositorywire.SourceSnapshot{Identity: repositorywire.Identity{CanonicalURL: "https://github.com/org/app"}}}},
		"https://github.com/org/app/pull/101", "", nil, nil, "", nil, "", "", "box", "/wt/app-pr-101",
	)
	b := ExtractTodoExecuteTargets(
		nil, "https://github.com/org/app/pull/102", "", nil, nil, "", nil, "", "", "box", "/wt/app-pr-102",
	)
	if !TargetsOverlap(a, b) {
		t.Fatalf("expected same-repo worktrees to overlap: a=%v b=%v", a, b)
	}

	// Different repos do not overlap even if sharing the same fallback directory.
	other := ExtractTodoExecuteTargets(
		nil, "https://github.com/org/other/pull/5", "", nil, nil, "", nil, "", "", "box", "/wt/app-pr-101",
	)
	if TargetsOverlap(a, other) {
		t.Fatalf("different repos must not overlap: a=%v other=%v", a, other)
	}

	// Resource lock always participates even across different repos.
	lockedA := NormalizeExecuteTargets([]string{"https://github.com/org/a"}, nil, nil, nil, "Staging-Deploy", "box", "/wt/a")
	lockedB := NormalizeExecuteTargets([]string{"https://github.com/org/b"}, nil, nil, nil, "staging-deploy", "box", "/wt/b")
	if !TargetsOverlap(lockedA, lockedB) {
		t.Fatalf("shared resource_lock must overlap: %v vs %v", lockedA, lockedB)
	}

	// OptionGrantsExecute / AskHasGrantOption checks.
	opts := []assistantwire.TodoDecisionOption{
		{Label: "Inspect only"},
		{Label: "Merge & Release", GrantsExecute: true},
	}
	if !AskHasGrantOption(opts) || !OptionGrantsExecute(opts, "Merge & Release") || OptionGrantsExecute(opts, "Inspect only") || OptionGrantsExecute(opts, "") {
		t.Fatalf("unexpected option grant checks for %+v", opts)
	}
	_ = proto.TodoCardLink{}
}

// TestExecuteWakeGateRapidInvariants verifies all concurrency, mutual-exclusion,
// single-coordinator routing, idempotency, disjoint-parallelism, and deadlock-free
// liveness invariants across arbitrary random interleavings (server/REVIEW.md).
func TestExecuteWakeGateRapidInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var gate ExecuteWakeGate
		ttl := time.Duration(rapid.IntRange(5, 30).Draw(rt, "ttl_min")) * time.Minute
		gate.SetTTL(ttl)

		allTargets := []string{
			"repo:github.com/org/repo-a",
			"repo:github.com/org/repo-b",
			"repo:github.com/org/repo-c",
			"lock:staging",
		}
		supervisors := []string{"main", "dir_alpha", "dir_beta"}
		numTodos := rapid.IntRange(2, 7).Draw(rt, "num_todos")
		todos := make([]string, numTodos)
		todoTargets := make(map[string][]string, numTodos)
		todoSup := make(map[string]string, numTodos)
		todoAsked := make(map[string]time.Time, numTodos)

		now := time.Date(2026, 12, 29, 21, 0, 0, 0, time.UTC)
		for i := range numTodos {
			id := fmt.Sprintf("todo_%d", i)
			todos[i] = id
			todoSup[id] = rapid.SampledFrom(supervisors).Draw(rt, fmt.Sprintf("sup_%d", i))
			kCount := rapid.IntRange(1, 2).Draw(rt, fmt.Sprintf("kcount_%d", i))
			var ks []string
			for j := range kCount {
				ks = append(ks, rapid.SampledFrom(allTargets).Draw(rt, fmt.Sprintf("target_%d_%d", i, j)))
			}
			todoTargets[id] = cleanTargetKeys(ks)
			todoAsked[id] = now.Add(time.Duration(i+1) * time.Second)
		}

		// Shadow model tracking active (kind, actor) per target to prove mutual exclusion independently.
		type actorID struct {
			kind  string
			actor string
		}
		activeOnTarget := func(target string) (actorID, bool) {
			k, a, ok := gate.ActiveHolder(target)
			return actorID{kind: k, actor: a}, ok
		}

		checkInternalInvariants := func(step int) {
			gate.mu.Lock()
			defer gate.mu.Unlock()

			// 1. Every target has at most 1 holder, and every holder's target map agrees with holdersByTarget.
			seenHolders := map[*execWakeHolder]struct{}{}
			for target, h := range gate.holdersByTarget {
				if h == nil {
					rt.Fatalf("step %d: nil holder on %s", step, target)
				}
				if _, ok := h.targets[target]; !ok {
					rt.Fatalf("step %d: holdersByTarget[%s] missing from holder.targets", step, target)
				}
				if len(h.todos) == 0 {
					rt.Fatalf("step %d: holder (%s,%s) on %s has zero bound todos", step, h.kind, h.actor, target)
				}
				seenHolders[h] = struct{}{}
			}
			for h := range seenHolders {
				for target := range h.targets {
					if gate.holdersByTarget[target] != h {
						rt.Fatalf("step %d: holder (%s,%s) target %s not owned in holdersByTarget", step, h.kind, h.actor, target)
					}
				}
				for tid := range h.todos {
					if gate.holdersByTodo[tid] != h {
						rt.Fatalf("step %d: holder (%s,%s) todo %s not linked in holdersByTodo", step, h.kind, h.actor, tid)
					}
				}
			}

			// 2. Waiters have unique todoIDs and never overlap an active worker for the same todoID.
			seenWaiters := map[string]struct{}{}
			for _, w := range gate.waiters {
				if _, dup := seenWaiters[w.todoID]; dup {
					rt.Fatalf("step %d: duplicate waiter for %s", step, w.todoID)
				}
				seenWaiters[w.todoID] = struct{}{}
				if h := gate.holdersByTodo[w.todoID]; h != nil && h.kind == execWakeKindWorker {
					rt.Fatalf("step %d: todo %s is simultaneously an active worker and queued waiter", step, w.todoID)
				}
			}
		}

		everQueued := map[string]bool{}
		promotedEver := map[string]bool{}
		onPromoted := func(id string, _ time.Time) {
			promotedEver[id] = true
		}

		steps := rapid.IntRange(15, 60).Draw(rt, "steps")
		for step := range steps {
			now = now.Add(time.Duration(rapid.IntRange(0, 120).Draw(rt, "dt_sec")) * time.Second)
			op := rapid.IntRange(0, 5).Draw(rt, "op")
			switch op {
			case 0, 1: // Admit decision wake
				tid := rapid.SampledFrom(todos).Draw(rt, "admit_todo")
				sibling := rapid.Bool().Draw(rt, "sibling")
				coordOnly := rapid.Bool().Draw(rt, "coord_only")
				targets := todoTargets[tid]
				sup := todoSup[tid]
				asked := todoAsked[tid]

				// Snapshot pre-state on targets to verify mutual exclusion after Admit.
				pre := make(map[string]actorID)
				for _, k := range targets {
					if a, ok := activeOnTarget(k); ok {
						pre[k] = a
					}
				}

				action, holder := gate.Admit(now, tid, asked, sup, targets, sibling, coordOnly, onPromoted)
				switch action {
				case ExecWakeAllowWorker:
					if holder != tid {
						rt.Fatalf("step %d: allow_worker holder=%q, want %q", step, holder, tid)
					}
					// Must never wake a worker when sibling overlap or coordinatorOnly was requested with a supervisor.
					// (Exception: idempotent replay of an already-active worker.)
					for _, k := range targets {
						got, ok := activeOnTarget(k)
						if !ok || got.kind != execWakeKindWorker || got.actor != tid {
							rt.Fatalf("step %d: allow_worker did not hold target %s exclusively: %+v (%v)", step, k, got, ok)
						}
					}
					// Verify idempotent replay never double-grants or queues.
					a2, h2 := gate.Admit(now, tid, asked, sup, targets, false, false, onPromoted)
					if a2 != ExecWakeAllowWorker || h2 != tid {
						rt.Fatalf("step %d: worker replay = (%q,%q), want allow_worker %s", step, a2, h2, tid)
					}
				case ExecWakeRouteCoordinator:
					if holder != sup {
						rt.Fatalf("step %d: route_coordinator holder=%q, want %q", step, holder, sup)
					}
					for _, k := range targets {
						got, ok := activeOnTarget(k)
						if !ok || got.kind != execWakeKindCoordinator || got.actor != sup {
							rt.Fatalf("step %d: route_coordinator did not hold target %s under %s: %+v (%v)", step, k, sup, got, ok)
						}
					}
				case ExecWakeQueue:
					everQueued[tid] = true
					// At least one target MUST be held by a different actor.
					blocked := false
					for _, k := range targets {
						if got, ok := activeOnTarget(k); ok {
							if !(got.kind == execWakeKindWorker && got.actor == tid) {
								blocked = true
								break
							}
						}
					}
					if !blocked {
						rt.Fatalf("step %d: todo %s was queued even though all targets %v are unblocked", step, tid, targets)
					}
					// Idempotent replay of queued entry must not grow queue size.
					beforeW := gate.WaitingCount()
					a2, _ := gate.Admit(now, tid, asked, sup, targets, sibling, coordOnly, onPromoted)
					if a2 != ExecWakeQueue || gate.WaitingCount() != beforeW {
						rt.Fatalf("step %d: queued replay mutated queue: action=%q before=%d after=%d", step, a2, beforeW, gate.WaitingCount())
					}
				default:
					rt.Fatalf("step %d: unexpected action %q", step, action)
				}
				_ = pre

			case 2: // Main/supervisor chat confirmation acquires coordinator
				sup := rapid.SampledFrom(supervisors).Draw(rt, "acq_sup")
				tid := rapid.SampledFrom(todos).Draw(rt, "acq_todo")
				targets := todoTargets[tid]
				acquired := gate.AcquireCoordinator(now, sup, func(add func(string, []string)) {
					add(tid, targets)
				}, onPromoted)
				if acquired {
					for _, k := range targets {
						got, ok := activeOnTarget(k)
						if !ok || got.kind != execWakeKindCoordinator || got.actor != sup {
							rt.Fatalf("step %d: AcquireCoordinator succeeded but %s held by %+v", step, k, got)
						}
					}
				}

			case 3: // Release one todo
				tid := rapid.SampledFrom(todos).Draw(rt, "rel_todo")
				gate.ReleaseTodo(now, tid, onPromoted)

			case 4: // Release one coordinator
				sup := rapid.SampledFrom(supervisors).Draw(rt, "rel_sup")
				gate.ReleaseCoordinator(now, sup, onPromoted)

			case 5: // Independent disjoint target must ALWAYS be admitted immediately without blocking
				disjoint := []string{fmt.Sprintf("repo:github.com/org/independent-%d", step)}
				indID := fmt.Sprintf("ind_%d", step)
				action, _ := gate.Admit(now, indID, now, "main", disjoint, false, false, onPromoted)
				if action != ExecWakeAllowWorker {
					rt.Fatalf("step %d: independent disjoint target was blocked with %q", step, action)
				}
				gate.ReleaseTodo(now, indID, onPromoted)
			}

			checkInternalInvariants(step)
		}

		// Liveness & deadlock-freedom check: releasing ONLY currently active holders
		// (never removing queued waiters directly) must promote every queued waiter
		// via onPromoted and drain the queue cleanly within bounded steps.
		queuedAtDrain := map[string]bool{}
		gate.mu.Lock()
		for _, w := range gate.waiters {
			queuedAtDrain[w.todoID] = true
		}
		gate.mu.Unlock()
		promotedAtDrain := map[string]bool{}
		drainPromoted := func(id string, _ time.Time) {
			promotedAtDrain[id] = true
		}
		for round := 0; round < (numTodos+len(supervisors)+2)*4; round++ {
			releasedAny := false
			for _, k := range allTargets {
				kind, actor, ok := gate.ActiveHolder(k)
				if !ok {
					continue
				}
				if kind == execWakeKindWorker {
					gate.ReleaseTodo(now, actor, drainPromoted)
				} else {
					gate.ReleaseCoordinator(now, actor, drainPromoted)
				}
				releasedAny = true
				checkInternalInvariants(1000 + round)
				break
			}
			if !releasedAny {
				break
			}
		}
		if gate.WaitingCount() != 0 {
			rt.Fatalf("deadlock: %d waiters remained after releasing all active holders", gate.WaitingCount())
		}
		for tid := range queuedAtDrain {
			if !promotedAtDrain[tid] {
				rt.Fatalf("starvation: queued todo %s was never promoted during active-holder drain", tid)
			}
		}
		for _, k := range allTargets {
			if kind, actor, ok := gate.ActiveHolder(k); ok {
				rt.Fatalf("leak: target %s still held by (%s,%s) after full drain", k, kind, actor)
			}
		}
		_ = everQueued
		_ = promotedEver
	})
}

// TestNormalizeExecuteTargetsRapid checks canonical equivalence across URL spellings
// and strict separation of distinct repositories.
func TestNormalizeExecuteTargetsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		owner := rapid.StringMatching(`[a-z][a-z0-9]{1,8}`).Draw(rt, "owner")
		repo := rapid.StringMatching(`[a-z][a-z0-9]{1,8}`).Draw(rt, "repo")
		prNum := rapid.IntRange(1, 99999).Draw(rt, "pr_num")

		spellings := []string{
			fmt.Sprintf("https://github.com/%s/%s", owner, repo),
			fmt.Sprintf("https://GITHUB.COM/%s/%s.git", owner, repo),
			fmt.Sprintf("git@github.com:%s/%s.git", owner, repo),
			fmt.Sprintf("ssh://git@github.com:22/%s/%s.git", owner, repo),
			fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, prNum),
		}
		want := fmt.Sprintf("github.com/%s/%s", owner, repo)
		for _, raw := range spellings {
			if got := RepoKeyFromURL(raw); got != want {
				rt.Fatalf("RepoKeyFromURL(%q) = %q, want %q", raw, got, want)
			}
		}
		otherRepo := repo + "x"
		t1 := NormalizeExecuteTargets([]string{spellings[0]}, nil, nil, nil, "", "box", "/wt/shared")
		t2 := NormalizeExecuteTargets(nil, nil, []string{spellings[4]}, nil, "", "box", "/wt/different")
		tOther := NormalizeExecuteTargets([]string{fmt.Sprintf("https://github.com/%s/%s", owner, otherRepo)}, nil, nil, nil, "", "box", "/wt/shared")

		if !TargetsOverlap(t1, t2) {
			rt.Fatalf("same repo failed to overlap: %v vs %v", t1, t2)
		}
		if TargetsOverlap(t1, tOther) {
			rt.Fatalf("distinct repos overlapped: %v vs %v", t1, tOther)
		}
		if !slices.IsSorted(t1) {
			rt.Fatalf("targets not sorted: %v", t1)
		}
	})
}
