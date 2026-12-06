//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
)

func TestRunHistoryRetainsEnabledRecurringTaskFloorAndPreservesStreak(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h,
		schedule.Task{ID: "nightly", Title: "Nightly audit", Prompt: "audit", Repeat: schedule.RepeatDaily, Time: "02:00", Enabled: true},
		schedule.Task{ID: "patrol", Title: "Fast patrol", Prompt: "patrol", Repeat: schedule.RepeatInterval, EveryMinutes: 5, Enabled: true},
		schedule.Task{ID: "paused", Title: "Paused check", Prompt: "paused", Repeat: schedule.RepeatDaily, Time: "03:00", Enabled: false},
		schedule.Task{ID: "once", Title: "One-off", Prompt: "once", Repeat: schedule.RepeatOnce, Enabled: false},
	)

	// Night 1 and Night 2 fail; paused and one-off also have runs.
	outcome(h, "nightly", schedule.RunFailed, "night 1 failed")
	outcome(h, "paused", schedule.RunFailed, "paused failed")
	outcome(h, "once", schedule.RunOK, "")
	for range schedule.MaxRuns + 50 {
		outcome(h, "patrol", schedule.RunOK, "")
	}
	outcome(h, "nightly", schedule.RunFailed, "night 2 failed")
	for range schedule.MaxRuns + 50 {
		outcome(h, "patrol", schedule.RunOK, "")
	}

	sc := h.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	runs := slices.Clone(sc.Runs)
	sc.Mu.Unlock()
	if len(runs) != schedule.MaxRuns {
		t.Fatalf("kept %d runs, want global cap %d", len(runs), schedule.MaxRuns)
	}
	nightlyCount, pausedCount, onceCount := 0, 0, 0
	for _, r := range runs {
		switch r.RefID {
		case "nightly":
			nightlyCount++
		case "paused":
			pausedCount++
		case "once":
			onceCount++
		}
	}
	if nightlyCount != 2 {
		t.Fatalf("enabled recurring task kept %d runs after high-frequency patrol, want 2", nightlyCount)
	}
	if pausedCount != 0 || onceCount != 0 {
		t.Fatalf("disabled/one-off tasks should not take protected floor slots: paused=%d once=%d", pausedCount, onceCount)
	}

	// Night 3 fails: streak alert must fire even though 500 patrol runs happened in between.
	outcome(h, "nightly", schedule.RunFailed, "night 3 failed")
	pushes := n.pushed()
	if len(pushes) != 1 || !strings.Contains(pushes[0].Title, "Nightly audit") || !strings.Contains(pushes[0].Body, "night 3 failed") {
		t.Fatalf("streak alert did not fire after high-frequency patrol runs: %+v", pushes)
	}

	// A 4th failure after another wave of patrol runs must not re-alert the same streak.
	for range schedule.MaxRuns + 50 {
		outcome(h, "patrol", schedule.RunOK, "")
	}
	outcome(h, "nightly", schedule.RunFailed, "night 4 failed")
	if got := len(n.pushed()); got != 1 {
		t.Fatalf("same streak alerted %d times, want 1", got)
	}
}

func TestRunHistoryKeepsPerTaskFloorAndGlobalCap(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h,
		schedule.Task{ID: "nightly", Title: "Nightly audit", Prompt: "audit", Repeat: schedule.RepeatDaily, Time: "02:00", Enabled: true},
		schedule.Task{ID: "patrol", Title: "Fast patrol", Prompt: "patrol", Repeat: schedule.RepeatInterval, EveryMinutes: 5, Enabled: true},
	)

	const nightlyTotal = schedule.MinEnabledRecurringRuns + 5
	for i := 1; i <= nightlyTotal; i++ {
		h.schedule().RecordRun(schedule.ScheduleRun{ID: fmt.Sprintf("nightly-%d", i), Kind: "routine", RefID: "nightly", Status: schedule.RunOK})
	}
	const patrolTotal = schedule.MaxRuns + 100
	for i := 1; i <= patrolTotal; i++ {
		h.schedule().RecordRun(schedule.ScheduleRun{ID: fmt.Sprintf("patrol-%d", i), Kind: "routine", RefID: "patrol", Status: schedule.RunOK})
	}

	_, runs := scheduleState(h)
	if len(runs) != schedule.MaxRuns {
		t.Fatalf("total runs = %d, want global cap %d", len(runs), schedule.MaxRuns)
	}
	var nightlyIDs, patrolIDs []string
	for _, r := range runs {
		switch r.RefID {
		case "nightly":
			nightlyIDs = append(nightlyIDs, r.ID)
		case "patrol":
			patrolIDs = append(patrolIDs, r.ID)
		}
	}
	if len(nightlyIDs) != schedule.MinEnabledRecurringRuns {
		t.Fatalf("nightly kept %d runs, want floor %d: %v", len(nightlyIDs), schedule.MinEnabledRecurringRuns, nightlyIDs)
	}
	// Must keep the exact newest contiguous suffix in chronological order.
	for i, id := range nightlyIDs {
		want := fmt.Sprintf("nightly-%d", nightlyTotal-schedule.MinEnabledRecurringRuns+1+i)
		if id != want {
			t.Fatalf("nightly[%d] = %q, want %q (all: %v)", i, id, want, nightlyIDs)
		}
	}
	wantPatrol := schedule.MaxRuns - schedule.MinEnabledRecurringRuns
	if len(patrolIDs) != wantPatrol {
		t.Fatalf("patrol kept %d runs, want %d", len(patrolIDs), wantPatrol)
	}
	for i, id := range patrolIDs {
		want := fmt.Sprintf("patrol-%d", patrolTotal-wantPatrol+1+i)
		if id != want {
			t.Fatalf("patrol[%d] = %q, want %q", i, id, want)
		}
	}
}

func TestRunHistoryFloorSurvivesOwnerSkipSaveAndUpdateMissing(t *testing.T) {
	st := &memStore{}
	n := readyHub()
	h := newServiceOn(t, n, st)
	now := time.Now().UTC()
	tasks := []schedule.Task{
		{ID: "nightly", Title: "Nightly", Prompt: "audit", Repeat: schedule.RepeatDaily, Time: "02:00", Enabled: true},
		{ID: "patrol", Title: "Patrol", Prompt: "patrol", Repeat: schedule.RepeatInterval, EveryMinutes: 5, At: now.Add(time.Hour), Enabled: true},
	}
	saveTasksForDispatchTest(t, h, tasks...)

	h.schedule().RecordRun(schedule.ScheduleRun{ID: "nightly-keep", Kind: "routine", RefID: "nightly", Status: schedule.RunFailed, Error: "err"})
	for range schedule.MaxRuns {
		h.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "patrol", Status: schedule.RunOK})
	}
	// saveScheduleLocked with ownerSkips must also preserve nightly's floor.
	sc := h.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	err := h.schedule().SaveScheduleLocked(sc, sc.Tasks, []schedule.ScheduleRun{{ID: "owner-skip", Kind: "routine", RefID: "patrol", Status: schedule.RunSkipped, OwnerSkipped: true}})
	sc.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	// updateRunResultMissing appending an unknown run must also preserve nightly's floor.
	if _, err := h.schedule().UpdateRunResultMissing(schedule.ScheduleRun{ID: "unknown-missing", Kind: "routine", RefID: "patrol", DeliveryUnknown: true}, schedule.RunFailed, "unknown", true); err != nil {
		t.Fatal(err)
	}
	_, runs := scheduleState(h)
	if len(runs) != schedule.MaxRuns {
		t.Fatalf("len(runs) = %d, want %d", len(runs), schedule.MaxRuns)
	}
	if !slices.ContainsFunc(runs, func(r schedule.ScheduleRun) bool { return r.ID == "nightly-keep" }) {
		t.Fatal("nightly floor run was evicted by owner skip or missing-run update")
	}
}
