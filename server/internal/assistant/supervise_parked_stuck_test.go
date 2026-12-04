//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A to-do parked until an explicit future time waits on a known external event, person or hand-off, and carries its
// own wake-up: parkedDueSignal raises parked_due when Until comes due. Before that time the wait is the recorded plan,
// not stalled work, so the shared stuck rule (taskStuck, read by leader reports and the direction tree) must not raise
// leader_stuck over it. The exemption is windowed on purpose: a legacy park with no Until and a park whose time came
// are not exempt, because after the deadline parked_due may go unanswered (and hand-off parks have no parked_due), so
// taskStuck stays the backstop that keeps an external wait from being forgotten. This mirrors the reviewUserCheck
// exemption (#17962/#17975), bounded by the park's own clock.

// parkedStuckTask builds an aged, already-worked parked to-do whose triage places it in the PR/other bucket the park
// rule uses. The 48 h-old last activity is well past leaderTaskStuckAfter's two-hour floor, so without the window
// exemption every case below is stuck.
func parkedStuckTask(now, until time.Time) Todo {
	return Todo{
		Agents: []TodoAgent{{SessionID: "worked"}},
		Supervision: &Supervision{
			State: reviewParked,
			Reviews: []TaskReview{{
				At:      now.Add(-48 * time.Hour),
				Verdict: reviewParked,
				Until:   until,
			}},
		},
	}
}

func TestTaskStuckSkipsParkedInsideWaitWindow(t *testing.T) {
	now := time.Now().UTC()
	agedParkTriage := todoTriage{Section: triagePR, Last: now.Add(-48 * time.Hour)}

	for _, tc := range []struct {
		name  string
		until time.Time
		want  bool
	}{
		{"inside the explicit wait window", now.Add(72 * time.Hour), false},
		{"deadline reached stays a backstop", now.Add(-time.Minute), true},
		{"a legacy park with no until stays a backstop", time.Time{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := taskStuck(parkedStuckTask(now, tc.until), agedParkTriage, true, now); got != tc.want {
				t.Fatalf("taskStuck = %v, want %v", got, tc.want)
			}
		})
	}

	// Control: the exact same aged, worked fixture under another waiting review state is still stuck, so the
	// in-window assertion is the parked exemption doing work, not a fixture that can never be stuck.
	control := parkedStuckTask(now, now.Add(72*time.Hour))
	control.Supervision.State = reviewNeedsUser
	control.Supervision.Reviews[0].Verdict = reviewNeedsUser
	if !taskStuck(control, agedParkTriage, true, now) {
		t.Fatal("control: an aged non-parked wait is still stuck")
	}
	// The reached-machine gate is unchanged: a machine that did not answer is never reported stuck.
	if taskStuck(parkedStuckTask(now, now.Add(-time.Minute)), agedParkTriage, false, now) {
		t.Fatal("an unreached task is not reported stuck")
	}
}

// TestLeaderReportsParkedInsideWindowIsNotStuck drives the real leader report sync: a worked to-do parked until after
// the report time produces neither a stuck leader report nor a told.Stuck mark (which is what raises sigLeaderStuck).
// Once its Until is in the past the same aged task may be told as stuck again, pinning the backstop end of the rule.
func TestLeaderReportsParkedInsideWindowIsNotStuck(t *testing.T) {
	ctx := context.Background()
	e := directionEnv(t, &memStore{})
	e.leaders("conv_lead_a")
	e.s.leaderReportsSync(ctx, time.Now(), false) // start the report ledger, as the existing stuck tests do

	id := e.leaderTask("Wait for the external approval queue", "conv_lead_a")
	e.worked(id)
	at := time.Now().Add(25 * time.Hour) // past the daily stuck repeat, mirroring TestLeaderReportsStuckWaitingAndEndedLeader
	e.seedParkUntil(id, at.Add(48*time.Hour))

	for _, r := range e.reports(at, true) {
		if r.Kind == assistantwire.LeaderStuck {
			t.Fatalf("an in-window parked to-do produced a leader stuck report: %+v", r)
		}
	}
	e.s.lreports.mu.Lock()
	_, told := e.s.lreports.told.Stuck[id]
	e.s.lreports.mu.Unlock()
	if told {
		t.Fatal("an in-window parked to-do recorded a stuck tell, which also raises sigLeaderStuck")
	}
}
