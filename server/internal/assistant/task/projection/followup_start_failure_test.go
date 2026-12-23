package projection

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSummaryFollowUpStartFailurePreservesCompletedRound(t *testing.T) {
	now := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	round1At := now.Add(-30 * time.Minute)
	retryFailedAt := now.Add(-5 * time.Minute)
	priorAgent := todoview.Agent{
		MachineID: "box",
		SessionID: "worker-r1",
		LinkedAt:  &round1At,
		Title:     "Read-only review",
	}
	finishedSession := proto.Session{
		MachineID:  "box",
		SessionID:  "worker-r1",
		Title:      "Read-only review",
		State:      proto.StateUnread,
		Status:     proto.StatusIdle,
		StateSince: round1At,
		UpdatedAt:  round1At,
		LastText:   "Full review report.",
	}
	stoppedSession := finishedSession
	stoppedSession.State = proto.StateIdle

	canonicalStartFailed := &assistantwire.TodoDisplayState{
		Lifecycle:      "open",
		ExecutionState: "start_failed",
		Section:        "needs_you",
	}

	for _, mode := range []struct {
		name      string
		canonical *assistantwire.TodoDisplayState
	}{
		{name: "legacy", canonical: nil},
		{name: "canonical", canonical: canonicalStartFailed},
	} {
		t.Run(mode.name+"_finished_round1_not_overwritten_to_start_failed", func(t *testing.T) {
			facts := todoview.Facts{
				ID:          "todo_ro_done_r1",
				Title:       "Read-only review",
				Origin:      "owner",
				CreatedAt:   round1At.Add(-10 * time.Minute),
				UpdatedAt:   retryFailedAt,
				DoneAt:      &retryFailedAt,
				StartError:  "readonly_unsupported: fallback launcher does not support read-only starts",
				Agents:      []todoview.Agent{priorAgent},
				Sessions:    []proto.Session{finishedSession},
				Supervision: &todoview.Supervision{Supervisor: "owner", State: "working", UpdatedAt: round1At},
				Canonical:   mode.canonical,
			}
			view := todoview.View(facts, now)
			got := Summary("assistant", &facts, view, nil, false)
			if got.Phase != assistantwire.CoreTaskPhaseIdle {
				t.Fatalf("phase = %q, want idle", got.Phase)
			}
			if got.Idle == nil || got.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished {
				t.Fatalf("idle = %+v, want finished (not start_failed)", got.Idle)
			}
			if got.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
				t.Fatalf("failed_start_superseded = %v, want default/omitted", got.FailedStartSuperseded)
			}
			if !got.DoneAt.IsZero() {
				t.Fatalf("done_at = %v, want zero for open follow-up start failure", got.DoneAt)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"failed_start_superseded"`) {
				t.Fatalf("JSON unexpectedly carries failed_start_superseded: %s", raw)
			}
			if strings.Contains(string(raw), `"done_at"`) {
				t.Fatalf("JSON unexpectedly carries done_at on open follow-up failure: %s", raw)
			}
		})

		t.Run(mode.name+"_stopped_round1_surfaces_stopped_not_start_failed", func(t *testing.T) {
			facts := todoview.Facts{
				ID:          "todo_ro_stopped_r1",
				Title:       "Read-only audit",
				Origin:      "owner",
				CreatedAt:   round1At.Add(-10 * time.Minute),
				UpdatedAt:   retryFailedAt,
				DoneAt:      &retryFailedAt,
				StartError:  "readonly_unsupported",
				Agents:      []todoview.Agent{priorAgent},
				Sessions:    []proto.Session{stoppedSession},
				Supervision: &todoview.Supervision{Supervisor: "owner", State: "working", UpdatedAt: round1At},
				Canonical:   mode.canonical,
			}
			view := todoview.View(facts, now)
			got := Summary("assistant", &facts, view, nil, false)
			if got.Phase != assistantwire.CoreTaskPhaseIdle || got.Idle == nil || got.Idle.Reason != assistantwire.CoreTaskIdleReasonStopped {
				t.Fatalf("phase=%q idle=%+v, want idle/stopped", got.Phase, got.Idle)
			}
			if got.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
				t.Fatalf("failed_start_superseded = %v, want default/omitted", got.FailedStartSuperseded)
			}
			if !got.DoneAt.IsZero() {
				t.Fatalf("done_at = %v, want zero for open follow-up start failure", got.DoneAt)
			}
		})

		t.Run(mode.name+"_pending_review_round1_surfaces_reviewing_not_start_failed", func(t *testing.T) {
			facts := todoview.Facts{
				ID:          "todo_ro_reviewing_r1",
				Title:       "Read-only review",
				Origin:      "owner",
				CreatedAt:   round1At.Add(-10 * time.Minute),
				UpdatedAt:   retryFailedAt,
				DoneAt:      &retryFailedAt,
				StartError:  "readonly_unsupported",
				Agents:      []todoview.Agent{priorAgent},
				Sessions:    []proto.Session{finishedSession},
				Supervision: &todoview.Supervision{Supervisor: "owner", State: "pending_review", PendingSince: &round1At, UpdatedAt: round1At},
				Canonical:   mode.canonical,
			}
			view := todoview.View(facts, now)
			got := Summary("assistant", &facts, view, nil, false)
			if got.Phase != assistantwire.CoreTaskPhaseWorking || got.Working == nil || got.Working.Reason != assistantwire.CoreTaskWorkingReasonReviewing {
				t.Fatalf("phase=%q working=%+v idle=%+v, want working/reviewing", got.Phase, got.Working, got.Idle)
			}
			if got.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
				t.Fatalf("failed_start_superseded = %v, want default/omitted", got.FailedStartSuperseded)
			}
			if !got.DoneAt.IsZero() {
				t.Fatalf("done_at = %v, want zero for open pending_review follow-up start failure", got.DoneAt)
			}
		})

		t.Run(mode.name+"_initial_start_failed_without_prior_round_keeps_start_failed", func(t *testing.T) {
			facts := todoview.Facts{
				ID:          "todo_initial_fail",
				Title:       "Never started",
				Origin:      "owner",
				CreatedAt:   retryFailedAt.Add(-time.Minute),
				UpdatedAt:   retryFailedAt,
				DoneAt:      &retryFailedAt,
				StartError:  "readonly_unsupported",
				Supervision: &todoview.Supervision{Supervisor: "owner"},
				Canonical:   mode.canonical,
			}
			view := todoview.View(facts, now)
			got := Summary("assistant", &facts, view, nil, false)
			if got.Phase != assistantwire.CoreTaskPhaseIdle || got.Idle == nil || got.Idle.Reason != assistantwire.CoreTaskIdleReasonStartFailed {
				t.Fatalf("phase=%q idle=%+v, want idle/start_failed", got.Phase, got.Idle)
			}
			if got.FailedStartSuperseded != assistantwire.FailedStartSupersededFalse {
				t.Fatalf("failed_start_superseded = %v, want false", got.FailedStartSuperseded)
			}
			if !got.DoneAt.Equal(retryFailedAt) {
				t.Fatalf("done_at = %v, want initial failure timestamp %v", got.DoneAt, retryFailedAt)
			}
		})
	}

	t.Run("multi_round_lifecycle_sequence", func(t *testing.T) {
		r1FailAt := now.Add(-50 * time.Minute)
		r1DoneAt := now.Add(-30 * time.Minute)
		r2FailAt := now.Add(-15 * time.Minute)
		r3FailAt := now.Add(-10 * time.Minute)
		r4RunAt := now.Add(-5 * time.Minute)
		closedAt := now.Add(-1 * time.Minute)

		// Step 1: Initial start failure (no prior successful round) -> idle/start_failed with done_at and failed_start_superseded=false.
		step1 := todoview.Facts{
			ID:          "todo_seq",
			Title:       "Multi-round readonly review",
			Origin:      "owner",
			CreatedAt:   r1FailAt.Add(-time.Minute),
			UpdatedAt:   r1FailAt,
			DoneAt:      &r1FailAt,
			StartError:  "launcher_missing: initial attempt failed",
			Agents:      []todoview.Agent{{MachineID: "box", SessionID: "fail-r1", StartError: "launcher_missing"}},
			Supervision: &todoview.Supervision{Supervisor: "owner"},
			Canonical:   canonicalStartFailed,
		}
		got1 := Summary("assistant", &step1, todoview.View(step1, now), nil, false)
		if got1.Phase != assistantwire.CoreTaskPhaseIdle || got1.Idle == nil || got1.Idle.Reason != assistantwire.CoreTaskIdleReasonStartFailed ||
			!got1.DoneAt.Equal(r1FailAt) || got1.FailedStartSuperseded != assistantwire.FailedStartSupersededFalse {
			t.Fatalf("step 1 (initial failure) = %+v", got1)
		}

		// Step 2: Retry starts Round 1 and completes -> idle/finished, no done_at, no failed_start_superseded.
		r1Agent := todoview.Agent{MachineID: "box", SessionID: "worker-r1", LinkedAt: &r1DoneAt, Title: "Round 1"}
		r1Sess := proto.Session{
			MachineID: "box", SessionID: "worker-r1", State: proto.StateUnread, Status: proto.StatusIdle,
			StateSince: r1DoneAt, UpdatedAt: r1DoneAt, LastText: "Round 1 report.",
		}
		step2 := todoview.Facts{
			ID: "todo_seq", Title: "Multi-round readonly review", Origin: "owner",
			CreatedAt: r1FailAt.Add(-time.Minute), UpdatedAt: r1DoneAt,
			Agents:      []todoview.Agent{{MachineID: "box", SessionID: "fail-r1", StartError: "launcher_missing"}, r1Agent},
			Sessions:    []proto.Session{r1Sess},
			Supervision: &todoview.Supervision{Supervisor: "owner", State: "working", UpdatedAt: r1DoneAt},
		}
		got2 := Summary("assistant", &step2, todoview.View(step2, now), nil, false)
		if got2.Phase != assistantwire.CoreTaskPhaseIdle || got2.Idle == nil || got2.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished ||
			!got2.DoneAt.IsZero() || got2.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
			t.Fatalf("step 2 (round 1 finished) = %+v", got2)
		}

		// Step 3: Round 2 follow-up retry fails -> keeps idle/finished, omits done_at and failed_start_superseded.
		step3 := step2
		step3.UpdatedAt = r2FailAt
		step3.DoneAt = &r2FailAt
		step3.StartError = "readonly_unsupported: fallback launcher does not support read-only starts"
		step3.Agents = append(append([]todoview.Agent(nil), step2.Agents...), todoview.Agent{MachineID: "box", SessionID: "fail-r2", StartError: step3.StartError})
		step3.Canonical = canonicalStartFailed
		got3 := Summary("assistant", &step3, todoview.View(step3, now), nil, false)
		if got3.Phase != assistantwire.CoreTaskPhaseIdle || got3.Idle == nil || got3.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished ||
			!got3.DoneAt.IsZero() || got3.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
			t.Fatalf("step 3 (round 2 follow-up failure) = %+v", got3)
		}

		// Step 4: Round 3 follow-up retry fails after Round 1 session went offline -> keeps idle/stopped, omits done_at.
		step4 := step3
		step4.UpdatedAt = r3FailAt
		step4.DoneAt = &r3FailAt
		step4.StartError = "machine_offline: box is unreachable"
		step4.Sessions = nil
		got4 := Summary("assistant", &step4, todoview.View(step4, now), nil, false)
		if got4.Phase != assistantwire.CoreTaskPhaseIdle || got4.Idle == nil || got4.Idle.Reason != assistantwire.CoreTaskIdleReasonStopped ||
			!got4.DoneAt.IsZero() || got4.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
			t.Fatalf("step 4 (round 3 failure with offline round 1) = %+v", got4)
		}

		// Step 4b: Re-queued retry with StartQueuedAt set (even while prior failure DoneAt/StartError remain
		// on the row) -> idle/queued, omits done_at and failed_start_superseded in both legacy and canonical modes.
		r4QueueAt := now.Add(-7 * time.Minute)
		for _, queuedMode := range []struct {
			name      string
			canonical *assistantwire.TodoDisplayState
		}{
			{name: "legacy", canonical: nil},
			{name: "canonical", canonical: &assistantwire.TodoDisplayState{Lifecycle: "open", ExecutionState: "queued", Section: "todo"}},
		} {
			stepQueued := step4
			stepQueued.UpdatedAt = r4QueueAt
			stepQueued.StartQueuedAt = r4QueueAt
			stepQueued.Canonical = queuedMode.canonical
			gotQueued := Summary("assistant", &stepQueued, todoview.View(stepQueued, now), nil, false)
			if gotQueued.Phase != assistantwire.CoreTaskPhaseIdle || gotQueued.Idle == nil ||
				gotQueued.Idle.Reason != assistantwire.CoreTaskIdleReasonQueued || !gotQueued.Idle.Since.Equal(r4QueueAt) ||
				!gotQueued.DoneAt.IsZero() || gotQueued.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
				t.Fatalf("step 4b (%s re-queued retry) = %+v", queuedMode.name, gotQueued)
			}
			rawQueued, err := json.Marshal(gotQueued)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(rawQueued), `"done_at"`) || strings.Contains(string(rawQueued), `"failed_start_superseded"`) {
				t.Fatalf("step 4b (%s re-queued retry) JSON leaked closed/failed fields: %s", queuedMode.name, rawQueued)
			}
		}

		// Step 5: Round 4 starts running -> working/running, omits done_at and failed_start_superseded.
		step5 := step4
		step5.UpdatedAt = r4RunAt
		step5.DoneAt = nil
		step5.StartError = ""
		step5.Agents = append(append([]todoview.Agent(nil), step4.Agents...), todoview.Agent{MachineID: "box", SessionID: "worker-r4", LinkedAt: &r4RunAt})
		step5.Sessions = []proto.Session{{MachineID: "box", SessionID: "worker-r4", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: r4RunAt}}
		step5.Canonical = &assistantwire.TodoDisplayState{Lifecycle: "open", ExecutionState: "running", Section: "working"}
		got5 := Summary("assistant", &step5, todoview.View(step5, now), nil, false)
		if got5.Phase != assistantwire.CoreTaskPhaseWorking || got5.Working == nil || got5.Working.Reason != assistantwire.CoreTaskWorkingReasonRunning ||
			!got5.DoneAt.IsZero() || got5.FailedStartSuperseded != assistantwire.FailedStartSupersededDefault {
			t.Fatalf("step 5 (round 4 running) = %+v", got5)
		}

		// Step 6: Task finally closes -> phase=done, emits done_at.
		step6 := step5
		step6.UpdatedAt = closedAt
		step6.DoneAt = &closedAt
		step6.DoneBy = "review"
		step6.Canonical = &assistantwire.TodoDisplayState{Lifecycle: "closed", ExecutionState: "idle", Section: "done"}
		got6 := Summary("assistant", &step6, todoview.View(step6, now), nil, false)
		if got6.Phase != assistantwire.CoreTaskPhaseDone || !got6.DoneAt.Equal(closedAt) {
			t.Fatalf("step 6 (closed) = %+v", got6)
		}

		// Step 7: Cancellation after a follow-up failure -> phase=cancelled, emits done_at and cancelled_at.
		cancelAt := r3FailAt.Add(time.Minute)
		step7 := step3
		step7.Supervision = &todoview.Supervision{
			Supervisor: "owner",
			State:      "cancelled",
			Reviews:    []todoview.Review{{At: cancelAt, Verdict: "cancelled", Note: "No longer needed"}},
		}
		got7 := Summary("assistant", &step7, todoview.View(step7, now), nil, false)
		if got7.Phase != assistantwire.CoreTaskPhaseCancelled || !got7.DoneAt.Equal(r2FailAt) || !got7.CancelledAt.Equal(r2FailAt) {
			t.Fatalf("step 7 (cancelled after follow-up failure) = %+v", got7)
		}
	})
}
