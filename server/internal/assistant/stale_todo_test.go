//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func staleTimePtr(at time.Time) *time.Time { return &at }

func staleTestCandidate(t Todo, now time.Time) (string, int, bool) {
	return staleTodoCandidate(t, now, defaultStaleTodoAfter)
}

func TestStaleTodoAfterSetting(t *testing.T) {
	if got := staleTodoAfterOf(Settings{}); got != 24*time.Hour {
		t.Fatalf("default threshold = %s, want 24h", got)
	}
	short := 1
	if got := staleTodoAfterOf(Settings{StaleTodoAfterMinutes: &short}); got != time.Minute {
		t.Fatalf("configured threshold = %s, want 1m", got)
	}
	for _, invalid := range []int{0, -1, 10081} {
		n := invalid
		if got := staleTodoAfterOf(Settings{StaleTodoAfterMinutes: &n}); got != 24*time.Hour {
			t.Fatalf("invalid threshold %d = %s, want 24h fallback", invalid, got)
		}
	}
}

func TestStaleTodoCandidateNeverStartedAndSuppressedWaits(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	base := Todo{ID: "todo_stale", Title: "Never started", CreatedAt: old, UpdatedAt: old}

	if key, minutes, ok := staleTestCandidate(base, now); !ok || key == "" || minutes < 48*60 {
		t.Fatalf("never-started old to-do = %q, %d, %v; want one stale candidate", key, minutes, ok)
	}
	fresh := base
	fresh.CreatedAt, fresh.UpdatedAt = now.Add(-time.Hour), now.Add(-time.Hour)
	if _, _, ok := staleTestCandidate(fresh, now); ok {
		t.Fatal("a fresh to-do must not be stale")
	}

	cases := map[string]func(*Todo){
		"active agent": func(v *Todo) {
			v.Agents = []TodoAgent{{LinkedAt: old}}
		},
		"parked review": func(v *Todo) {
			v.Supervision = &Supervision{State: reviewParked, UpdatedAt: old, Reviews: []TaskReview{{At: old, Verdict: reviewParked}}}
		},
		"needs_user review with stale running projection": func(v *Todo) {
			// Deliberately no execution_state field is consulted: this models the persisted disagreement where the
			// board still says running but the latest review asks the owner and no Agent link remains.
			v.Supervision = &Supervision{State: "", UpdatedAt: old, Reviews: []TaskReview{{At: old, Verdict: reviewNeedsUser}}}
		},
		"pending review": func(v *Todo) {
			v.Supervision = &Supervision{State: reviewPending, UpdatedAt: old}
		},
		"structured external wait":    func(v *Todo) { v.WaitingKind = db.WaitingKindExternal },
		"structured owner decision":   func(v *Todo) { v.WaitingKind = db.WaitingKindOwnerDecision },
		"future reminder":             func(v *Todo) { v.RemindAt = staleTimePtr(now.Add(24 * time.Hour)) },
		"external responsible person": func(v *Todo) { v.Responsible = &TodoResponsible{Kind: db.ResponsiblePerson, Name: "owner"} },
		"someday":                     func(v *Todo) { v.SomedayUntil = staleTimePtr(now.Add(7 * 24 * time.Hour)) },
		"explicit personal note":      func(v *Todo) { v.ItemType = db.ItemTypePersonal },
		"runtime wait":                func(v *Todo) { v.WaitState = &assistantwire.TaskWaitState{} },
		"after prerequisite graph":    func(v *Todo) { v.After = []string{"todo_dependency"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			candidate := base
			mutate(&candidate)
			if _, _, ok := staleTestCandidate(candidate, now); ok {
				t.Fatalf("%s must suppress stale supervision", name)
			}
		})
	}

	released := base
	released.Agents = []TodoAgent{{LinkedAt: old.Add(-time.Hour), ReleasedAt: staleTimePtr(old)}}
	if _, _, ok := staleTestCandidate(released, now); !ok {
		t.Fatal("released Agents are not a current next step")
	}
	reminded := base
	reminded.RemindAt, reminded.RemindedAt = staleTimePtr(old), staleTimePtr(old.Add(time.Hour))
	if _, _, ok := staleTestCandidate(reminded, now); !ok {
		t.Fatal("a reminder already pushed long ago is not a future check")
	}
	pastUnclaimed := base
	pastUnclaimed.RemindAt = staleTimePtr(now.Add(-time.Hour))
	if _, _, ok := staleTestCandidate(pastUnclaimed, now); !ok {
		t.Fatal("an overdue reminder timestamp is not a future next check")
	}
}

func TestStaleTodoDoesNotTrustRunningExecutionProjectionOverLatestNeedsUser(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-96 * time.Hour)
	// execution_state=running is deliberately not represented on assistant.Todo: the scanner must not infer activity
	// from it. The durable latest review and absence of current Agent links are authoritative.
	task := Todo{ID: "todo_stale_running_projection", CreatedAt: old, UpdatedAt: old}
	task.Supervision = &Supervision{State: "", UpdatedAt: old, Reviews: []TaskReview{{At: old, Verdict: reviewNeedsUser}}}
	if _, _, ok := staleTestCandidate(task, now); ok {
		t.Fatal("latest needs_user review was ignored because execution_state may still say running")
	}
	task.Supervision.State = reviewRework
	task.Supervision.Reviews = []TaskReview{{At: old, Verdict: reviewRework}}
	if _, _, ok := staleTestCandidate(task, now); !ok {
		t.Fatal("rework with no Agent or next step should remain stale despite a historically running projection")
	}
}

func TestStaleTodoBaselineIgnoresLifecycleClockAndResetsOnRealChange(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	task := Todo{ID: "todo_old", CreatedAt: old, UpdatedAt: old}
	// Lifecycle review_at/last_reviewed_at/review_count are not projected onto assistant.Todo at all; the DB renewal
	// query also leaves todos.updated_at untouched. Neither can renew this baseline.
	key, _, ok := staleTestCandidate(task, now)
	if !ok {
		t.Fatal("lifecycle review_at renewal must not make an unchanged to-do fresh")
	}

	reopened := task
	reopened.ReopenedAt = staleTimePtr(now.Add(-time.Hour))
	if got := staleTodoBaseline(reopened); !got.Equal(*reopened.ReopenedAt) {
		t.Fatalf("baseline after reopen = %s, want %s", got, *reopened.ReopenedAt)
	}
	if _, _, ok := staleTestCandidate(reopened, now); ok {
		t.Fatal("reopen starts a new stagnation phase")
	}

	restored := task
	restored.RestoredAt = staleTimePtr(now.Add(-time.Hour))
	if _, _, ok := staleTestCandidate(restored, now); ok {
		t.Fatal("restore starts a new phase")
	}
	followed := task
	followed.Supervision = &Supervision{UpdatedAt: old, FollowedUpAt: staleTimePtr(now.Add(-time.Hour))}
	if _, _, ok := staleTestCandidate(followed, now); ok {
		t.Fatal("a real supervisor follow-up starts a new phase")
	}

	edited := task
	edited.UpdatedAt = now.Add(-25 * time.Hour)
	nextKey, _, ok := staleTestCandidate(edited, now)
	if !ok || nextKey == key {
		t.Fatalf("real edit phase key = %q, old %q, ok=%v; want a new key", nextKey, key, ok)
	}
}
