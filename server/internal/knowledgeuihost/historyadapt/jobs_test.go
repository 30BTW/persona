package historyadapt

import (
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestJobSnapshotWithoutSTOPReadsLastStopCode(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	at := now.Add(-10 * time.Minute)
	for _, tc := range []struct {
		code     string
		expected bool
		reason   string
	}{
		{"plan_save_failed", false, "driver_self_stop:plan_save_failed"},
		{"asked", true, "intentional_stop"},
	} {
		st := lineStatus{State: "stopped", LastStop: &statusEvent{At: at, historyReason: historyReason{Code: tc.code}}}
		j := jobSnapshot("", st, false, time.Time{}, now, history.KBHistoryStop{})
		if j.Expected != tc.expected || j.ReasonCode != tc.reason {
			t.Fatalf("%s: expected=%t reason=%q", tc.code, j.Expected, j.ReasonCode)
		}
	}
}

func TestHistoryDisabledSnapshotIsIntentional(t *testing.T) {
	f := newStepFixture(t, "dm")
	f.h.config.Enabled = false
	c, _ := New(f.h)
	jobs := c.JobSnapshots(t.Context(), nil)
	if len(jobs) != 1 || !jobs[0].Expected || jobs[0].ReasonCode != "intentional_stop" {
		t.Fatalf("disabled history snapshots: %+v", jobs)
	}
}

func TestJobSnapshotDistinguishesEngineSelfStopFromIntentionalStop(t *testing.T) {
	now := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	stoppedAt := now.Add(-30 * time.Minute)
	st := lineStatus{State: "stopped"}

	driver := history.KBHistoryStop{At: stoppedAt, By: "driver", Code: "engine_halt"}
	j := jobSnapshot("", st, true, time.Time{}, now, driver)
	if j.Expected || string(j.State) != "paused" || j.ReasonCode != "driver_self_stop:engine_halt" {
		t.Fatalf("driver self-stop: %+v", j)
	}
	if j.Since == nil || !j.Since.Equal(stoppedAt) {
		t.Fatalf("stop time: %+v", j.Since)
	}

	for _, by := range []string{"tool", ""} {
		expected := history.KBHistoryStop{At: stoppedAt, By: by}
		j := jobSnapshot("", st, true, time.Time{}, now, expected)
		if !j.Expected || j.ReasonCode != "intentional_stop" {
			t.Fatalf("intentional stop by %q: %+v", by, j)
		}
	}
}
func TestSupervisedJobsHistoryBlocks(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		block, state, want string
		stop               bool
	}{
		{"not_approved", "resting", "waiting_confirmation", false}, {"widened", "idle", "waiting_confirmation", false},
		{"no_plan", "idle", "unknown", false}, {"needs_search_index", "error", "unknown", false},
		{"plan_unreadable", "", "failed", false}, {"selection_unavailable", "", "failed", false},
		{"done", "running", "running", false}, {"done", "quiet", "resting", false},
		{"done", "retry_wait", "resting", false}, {"done", "resting", "resting", false},
		{"done", "paused", "resting", false}, {"done", "stopped", "paused", false},
		{"done", "done", "paused", true}, {"done", "idle", "completed", false}, {"deferred", "", "resting", false}, {"error", "running", "failed", false},
		{"", "quiet", "resting", false}, {"", "retry_wait", "resting", false}, {"", "resting", "resting", false},
		{"", "paused", "resting", false}, {"", "stopped", "paused", false}, {"", "running", "paused", true},
		{"", "running", "running", false}, {"", "idle", "unknown", false}, {"", "error", "failed", false},
	} {
		j := jobSnapshot(c.block, lineStatus{State: c.state, Until: now.Add(time.Hour)}, c.stop, now, now, history.KBHistoryStop{})
		if string(j.State) != c.want || c.want == "resting" && j.ResumeAt == nil {
			t.Errorf("%+v: %+v", c, j)
		}
	}
}
