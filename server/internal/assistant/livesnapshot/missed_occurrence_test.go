package livesnapshot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestMissedRoutineUnconfirmedIsOccurrenceScoped(t *testing.T) {
	task := missedTestTask()
	due := task.ArmedAt.Add(73 * time.Hour)
	previous := due.Add(-24 * time.Hour)
	task.StatusRun, task.LastRun, task.LastPhase = previous, due.Add(time.Minute), "unconfirmed"
	old := schedule.ScheduleRun{ID: "old", RefID: task.ID, Due: previous.Add(-24 * time.Hour), At: previous, Phase: "unconfirmed"}
	now := due.Add(missedRoutineDefaultGrace)
	for _, at := range []time.Time{old.At, due.Add(2 * time.Minute)} {
		old.At = at
		runs := []schedule.ScheduleRun{old}
		assertMissedCount(t, task, runs, now.Add(-time.Nanosecond), nil, 0)
		got := assertMissedCount(t, task, runs, now, nil, 1)
		if got[0].Reason != "unrecorded_start" || !got[0].At.Equal(due) {
			t.Fatalf("wrong occurrence: %+v", got)
		}
		src := staticScheduleReader{tasks: []schedule.Task{task}, runs: runs}
		rows := ScheduleHealth(t.Context(), src, now, "", func(context.Context, schedule.Task) (string, bool) { return "owner", true }, nil, nil)
		if len(rows) != 1 || !rows[0].Since.Equal(due) || !strings.Contains(rows[0].Reason, "unrecorded_start") || !strings.Contains(rows[0].Reason, "alert_id=") {
			t.Fatalf("missing actionable radar row: %+v", rows)
		}
	}
	for _, phase := range []assistantwire.ScheduleRunPhase{"running", "accepted", "unconfirmed"} {
		current := schedule.ScheduleRun{ID: "current", RefID: task.ID, Due: due, At: task.LastRun}
		current.Phase = phase
		assertMissedCount(t, task, []schedule.ScheduleRun{old, current}, now, nil, 0)
	}
	// Matching a late start yesterday must still allow the cursor to advance
	// to today's missing slot, even if yesterday never received a status.
	task.StatusRun, task.LastRun = previous.Add(-24*time.Hour), previous.Add(time.Minute)
	old.Due, old.At = previous, task.LastRun
	got := assertMissedCount(t, task, []schedule.ScheduleRun{old}, now, nil, 1)
	if got[0].Reason != "not_triggered" || !got[0].At.Equal(due) {
		t.Fatalf("old phase masked a new missed slot: %+v", got)
	}
}
