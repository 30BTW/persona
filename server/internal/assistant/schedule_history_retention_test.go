//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRunHistoryRetainsEnabledRecurringTaskFloorAndPreservesStreak(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h,
		Task{ID: "nightly", Title: "Nightly audit", Prompt: "audit", Repeat: repeatDaily, Time: "02:00", Enabled: true},
		Task{ID: "patrol", Title: "Fast patrol", Prompt: "patrol", Repeat: repeatInterval, EveryMinutes: 5, Enabled: true},
		Task{ID: "paused", Title: "Paused check", Prompt: "paused", Repeat: repeatDaily, Time: "03:00", Enabled: false},
		Task{ID: "once", Title: "One-off", Prompt: "once", Repeat: repeatOnce, Enabled: false},
	)

	// Night 1 and Night 2 fail; paused and one-off also have runs.
	outcome(h, "nightly", runFailed, "night 1 failed")
	outcome(h, "paused", runFailed, "paused failed")
	outcome(h, "once", runOK, "")
	for range maxRuns + 50 {
		outcome(h, "patrol", runOK, "")
	}
	outcome(h, "nightly", runFailed, "night 2 failed")
	for range maxRuns + 50 {
		outcome(h, "patrol", runOK, "")
	}

	sc := h.loadSchedule(context.Background())
	sc.mu.Lock()
	runs := slices.Clone(sc.runs)
	sc.mu.Unlock()
	if len(runs) != maxRuns {
		t.Fatalf("kept %d runs, want global cap %d", len(runs), maxRuns)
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
	outcome(h, "nightly", runFailed, "night 3 failed")
	pushes := n.pushed()
	if len(pushes) != 1 || !strings.Contains(pushes[0].Title, "Nightly audit") || !strings.Contains(pushes[0].Body, "night 3 failed") {
		t.Fatalf("streak alert did not fire after high-frequency patrol runs: %+v", pushes)
	}

	// A 4th failure after another wave of patrol runs must not re-alert the same streak.
	for range maxRuns + 50 {
		outcome(h, "patrol", runOK, "")
	}
	outcome(h, "nightly", runFailed, "night 4 failed")
	if got := len(n.pushed()); got != 1 {
		t.Fatalf("same streak alerted %d times, want 1", got)
	}
}

func TestRunHistoryKeepsPerTaskFloorAndGlobalCap(t *testing.T) {
	n := newFakeHub().withMachine()
	h := newStorelessService(t, n)
	setTasks(h,
		Task{ID: "nightly", Title: "Nightly audit", Prompt: "audit", Repeat: repeatDaily, Time: "02:00", Enabled: true},
		Task{ID: "patrol", Title: "Fast patrol", Prompt: "patrol", Repeat: repeatInterval, EveryMinutes: 5, Enabled: true},
	)

	const nightlyTotal = minEnabledRecurringRuns + 5
	for i := 1; i <= nightlyTotal; i++ {
		h.recordRun(ScheduleRun{ID: fmt.Sprintf("nightly-%d", i), Kind: "routine", RefID: "nightly", Status: runOK})
	}
	const patrolTotal = maxRuns + 100
	for i := 1; i <= patrolTotal; i++ {
		h.recordRun(ScheduleRun{ID: fmt.Sprintf("patrol-%d", i), Kind: "routine", RefID: "patrol", Status: runOK})
	}

	_, runs := scheduleState(h)
	if len(runs) != maxRuns {
		t.Fatalf("total runs = %d, want global cap %d", len(runs), maxRuns)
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
	if len(nightlyIDs) != minEnabledRecurringRuns {
		t.Fatalf("nightly kept %d runs, want floor %d: %v", len(nightlyIDs), minEnabledRecurringRuns, nightlyIDs)
	}
	// Must keep the exact newest contiguous suffix in chronological order.
	for i, id := range nightlyIDs {
		want := fmt.Sprintf("nightly-%d", nightlyTotal-minEnabledRecurringRuns+1+i)
		if id != want {
			t.Fatalf("nightly[%d] = %q, want %q (all: %v)", i, id, want, nightlyIDs)
		}
	}
	wantPatrol := maxRuns - minEnabledRecurringRuns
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

func TestRunHistoryManyEnabledRecurringTasksShareGlobalCapFairly(t *testing.T) {
	const taskCount = 25 // 25 * 10 = 250 > maxRuns (200)
	tasks := make([]Task, 0, taskCount+1)
	for i := range taskCount {
		tasks = append(tasks, Task{
			ID: fmt.Sprintf("rt-%02d", i), Title: fmt.Sprintf("Task %02d", i), Prompt: "check",
			Repeat: repeatDaily, Time: "09:00", Enabled: true,
		})
	}
	tasks = append(tasks, Task{ID: "once-last", Title: "One-off", Prompt: "once", Repeat: repeatOnce, Enabled: false})

	runs := make([]ScheduleRun, 0, taskCount*12+1)
	for round := 1; round <= 12; round++ {
		for i := range taskCount {
			runs = append(runs, ScheduleRun{
				ID: fmt.Sprintf("rt-%02d-%02d", i, round), Kind: "routine", RefID: fmt.Sprintf("rt-%02d", i), Status: runOK,
			})
		}
	}
	lastRun := ScheduleRun{ID: "once-newest", Kind: "followup", RefID: "once-last", Status: runOK}
	runs = append(runs, lastRun)

	trimmed := trimRuns(runs, tasks)
	if len(trimmed) != maxRuns {
		t.Fatalf("trimmed len = %d, want global cap %d", len(trimmed), maxRuns)
	}
	if trimmed[len(trimmed)-1].ID != lastRun.ID {
		t.Fatalf("newest appended run was not retained at end: got %q, want %q", trimmed[len(trimmed)-1].ID, lastRun.ID)
	}
	counts := map[string]int{}
	lastRound := map[string]int{}
	for _, r := range trimmed {
		if r.RefID == "once-last" {
			continue
		}
		counts[r.RefID]++
		var idx, round int
		if _, err := fmt.Sscanf(r.ID, "rt-%02d-%02d", &idx, &round); err != nil {
			t.Fatal(err)
		}
		if prev := lastRound[r.RefID]; prev != 0 && round != prev+1 {
			t.Fatalf("%s history has a gap: round %d after %d", r.RefID, round, prev)
		}
		lastRound[r.RefID] = round
	}
	for i := range taskCount {
		id := fmt.Sprintf("rt-%02d", i)
		if counts[id] < 7 || lastRound[id] != 12 {
			t.Fatalf("%s kept %d runs ending at round %d, want >=7 ending at 12", id, counts[id], lastRound[id])
		}
	}
}

func TestRunHistoryFloorSurvivesOwnerSkipSaveAndUpdateMissing(t *testing.T) {
	st := &memStore{}
	n := readyHub()
	h := newServiceOn(t, n, st)
	now := time.Now().UTC()
	tasks := []Task{
		{ID: "nightly", Title: "Nightly", Prompt: "audit", Repeat: repeatDaily, Time: "02:00", Enabled: true},
		{ID: "patrol", Title: "Patrol", Prompt: "patrol", Repeat: repeatInterval, EveryMinutes: 5, At: now.Add(time.Hour), Enabled: true},
	}
	saveTasksForDispatchTest(t, h, tasks...)

	h.recordRun(ScheduleRun{ID: "nightly-keep", Kind: "routine", RefID: "nightly", Status: runFailed, Error: "err"})
	for range maxRuns {
		h.recordRun(ScheduleRun{Kind: "routine", RefID: "patrol", Status: runOK})
	}
	// saveScheduleLocked with ownerSkips must also preserve nightly's floor.
	sc := h.loadSchedule(context.Background())
	sc.mu.Lock()
	err := h.saveScheduleLocked(sc, sc.tasks, []ScheduleRun{{ID: "owner-skip", Kind: "routine", RefID: "patrol", Status: runSkipped, OwnerSkipped: true}})
	sc.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	// updateRunResultMissing appending an unknown run must also preserve nightly's floor.
	if _, err := h.updateRunResultMissing(ScheduleRun{ID: "unknown-missing", Kind: "routine", RefID: "patrol", DeliveryUnknown: true}, runFailed, "unknown", true); err != nil {
		t.Fatal(err)
	}
	_, runs := scheduleState(h)
	if len(runs) != maxRuns {
		t.Fatalf("len(runs) = %d, want %d", len(runs), maxRuns)
	}
	if !slices.ContainsFunc(runs, func(r ScheduleRun) bool { return r.ID == "nightly-keep" }) {
		t.Fatal("nightly floor run was evicted by owner skip or missing-run update")
	}
}
