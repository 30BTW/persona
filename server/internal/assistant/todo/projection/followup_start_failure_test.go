package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFollowUpStartFailurePreservesPriorCompletedRound(t *testing.T) {
	now := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	round1At := now.Add(-30 * time.Minute)
	retryFailedAt := now.Add(-5 * time.Minute)
	priorAgent := Agent{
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
		LastText:   "Completed read-only audit report.",
	}
	canonicalStartFailed := &assistantwire.TodoDisplayState{
		Section:        "needs_you",
		Lifecycle:      "open",
		ExecutionState: "start_failed",
	}

	for _, mode := range []struct {
		name      string
		canonical *assistantwire.TodoDisplayState
	}{
		{name: "legacy", canonical: nil},
		{name: "canonical", canonical: canonicalStartFailed},
	} {
		t.Run(mode.name+"_unread_prior_round_stays_finished", func(t *testing.T) {
			f := Facts{
				ID:          "todo_ro_review",
				Title:       "Review PR changes",
				Origin:      "owner",
				CreatedAt:   round1At.Add(-10 * time.Minute),
				UpdatedAt:   retryFailedAt,
				DoneAt:      &retryFailedAt,
				StartError:  "readonly_unsupported: fallback launcher does not support read-only starts",
				Agents:      []Agent{priorAgent},
				Sessions:    []proto.Session{finishedSession},
				Supervision: &Supervision{Supervisor: "owner", State: "working", UpdatedAt: round1At},
				Canonical:   mode.canonical,
			}
			var gotView assistantwire.TodoSummary
			var gotSection string
			VisitRows([]Facts{f}, now, func(_ int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
				gotView, gotSection = v, section
			})
			if gotView.Phase != assistantwire.TodoPhaseReady || gotView.Reason != assistantwire.TodoReasonFinishedUnseen {
				t.Fatalf("view = %+v (boardSection=%q), want ready/finished_unseen preserving round 1", gotView, gotSection)
			}
			if gotView.Line == nil || gotView.Line.Key != string(assistantwire.TodoLineKeyFinished) {
				t.Fatalf("line = %+v, want finished line instead of failed_start", gotView.Line)
			}
			if mode.canonical != nil && gotSection != "pending_review" {
				t.Fatalf("canonical board section = %q, want pending_review", gotSection)
			}
		})

		t.Run(mode.name+"_pending_review_prior_round_stays_working", func(t *testing.T) {
			f := Facts{
				ID:          "todo_ro_pending",
				Title:       "Audit kernel changes",
				Origin:      "owner",
				CreatedAt:   round1At.Add(-10 * time.Minute),
				UpdatedAt:   retryFailedAt,
				DoneAt:      &retryFailedAt,
				StartError:  "readonly_unsupported: fallback launcher does not support read-only starts",
				Agents:      []Agent{priorAgent},
				Sessions:    []proto.Session{finishedSession},
				Supervision: &Supervision{Supervisor: "owner", State: reviewPending, PendingSince: &round1At, UpdatedAt: round1At},
				Canonical:   mode.canonical,
			}
			v := View(f, now)
			if v.Phase != assistantwire.TodoPhaseWorking || v.Reason != assistantwire.TodoReasonPersonaWorking {
				t.Fatalf("view = %+v, want working/persona_working", v)
			}
			if v.Line != nil && v.Line.Key == string(assistantwire.TodoLineKeyFailedStart) {
				t.Fatalf("line overwritten to failed_start: %+v", v.Line)
			}
		})

		t.Run(mode.name+"_released_prior_round_does_not_render_as_failed_start", func(t *testing.T) {
			released := priorAgent
			releasedAt := retryFailedAt.Add(-time.Minute)
			released.ReleasedAt = &releasedAt
			f := Facts{
				ID:          "todo_ro_released",
				Title:       "Research issue",
				Origin:      "owner",
				CreatedAt:   round1At.Add(-10 * time.Minute),
				UpdatedAt:   retryFailedAt,
				DoneAt:      &retryFailedAt,
				StartError:  "readonly_unsupported: fallback launcher does not support read-only starts",
				Agents:      []Agent{released},
				Supervision: &Supervision{Supervisor: "owner", State: "working", UpdatedAt: round1At},
				Canonical:   mode.canonical,
			}
			v := View(f, now)
			if v.Reason == assistantwire.TodoReasonFailedStart || (v.Line != nil && v.Line.Key == string(assistantwire.TodoLineKeyFailedStart)) {
				t.Fatalf("released prior round overwritten to failed_start: %+v", v)
			}
		})

		t.Run(mode.name+"_initial_failed_start_without_prior_round_still_fails_start", func(t *testing.T) {
			f := Facts{
				ID:         "todo_never_started",
				Title:      "Never started task",
				Origin:     "owner",
				CreatedAt:  retryFailedAt.Add(-time.Minute),
				UpdatedAt:  retryFailedAt,
				DoneAt:     &retryFailedAt,
				StartError: "readonly_unsupported: launcher does not support read-only starts",
				Canonical:  mode.canonical,
			}
			v := View(f, now)
			if v.Phase != assistantwire.TodoPhaseNeedsYou || v.Reason != assistantwire.TodoReasonFailedStart {
				t.Fatalf("initial failed start view = %+v, want needs_you/failed_start", v)
			}
		})
	}

	t.Run("prior_round_follow_up_failure_not_auto_superseded", func(t *testing.T) {
		first := Facts{
			ID:         "todo_prior_round",
			Title:      "Audit issue #39513",
			Origin:     "owner",
			CreatedAt:  round1At.Add(-10 * time.Minute),
			UpdatedAt:  retryFailedAt,
			DoneAt:     &retryFailedAt,
			StartError: "readonly_unsupported",
			Agents:     []Agent{priorAgent},
			Sessions:   []proto.Session{finishedSession},
			Canonical:  canonicalStartFailed,
		}
		sibling := Facts{
			ID:        "todo_sibling",
			Title:     "Audit issue #39513",
			Origin:    "owner",
			CreatedAt: now.Add(-time.Minute),
			UpdatedAt: now,
		}
		if sup := SupersededAt([]Facts{first, sibling}, now); sup[first.ID] {
			t.Fatalf("task with completed prior round was falsely marked superseded: %+v", sup)
		}
	})

	t.Run("failed_or_dismissed_prior_agent_does_not_count_as_completed_round", func(t *testing.T) {
		dismissedAt := round1At
		cases := []struct {
			name   string
			agents []Agent
			sess   []proto.Session
		}{
			{name: "agent_start_error", agents: []Agent{{MachineID: "m", SessionID: "s1", StartError: "boom"}}},
			{name: "dismissed_agent", agents: []Agent{{MachineID: "m", SessionID: "s1", DismissedAt: &dismissedAt}}},
			{name: "session_start_error", agents: []Agent{{MachineID: "m", SessionID: "s1"}}, sess: []proto.Session{{MachineID: "m", SessionID: "s1", StartError: "boom"}}},
			{name: "session_still_starting", agents: []Agent{{MachineID: "m", SessionID: "s1"}}, sess: []proto.Session{{MachineID: "m", SessionID: "s1", Starting: true}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f := Facts{
					ID:         "todo_failed_agent_" + tc.name,
					Title:      "Initial failed start",
					Origin:     "owner",
					CreatedAt:  retryFailedAt.Add(-time.Minute),
					UpdatedAt:  retryFailedAt,
					DoneAt:     &retryFailedAt,
					StartError: "readonly_unsupported",
					Agents:     tc.agents,
					Sessions:   tc.sess,
					Canonical:  canonicalStartFailed,
				}
				v := View(f, now)
				if v.Phase != assistantwire.TodoPhaseNeedsYou || v.Reason != assistantwire.TodoReasonFailedStart {
					t.Fatalf("view = %+v for %s, want needs_you/failed_start", v, tc.name)
				}
			})
		}
	})

	t.Run("multi_round_sequence_preserves_prior_round_and_recovers_on_next_round", func(t *testing.T) {
		r1FailAt := now.Add(-45 * time.Minute)
		r1At := now.Add(-30 * time.Minute)
		r2FailAt := now.Add(-10 * time.Minute)
		r3RunAt := now.Add(-2 * time.Minute)
		doneAt := now.Add(-1 * time.Minute)

		// Round 1 failed start before any successful agent round.
		s1 := Facts{
			ID: "todo_seq", Title: "Multi-round task", Origin: "owner",
			CreatedAt: r1FailAt.Add(-time.Minute), UpdatedAt: r1FailAt, DoneAt: &r1FailAt,
			StartError: "launcher_missing",
			Agents:     []Agent{{MachineID: "box", SessionID: "fail-r1", StartError: "launcher_missing"}},
			Canonical:  canonicalStartFailed,
		}
		if v := View(s1, now); v.Phase != assistantwire.TodoPhaseNeedsYou || v.Reason != assistantwire.TodoReasonFailedStart {
			t.Fatalf("round 1 initial failure view = %+v, want needs_you/failed_start", v)
		}

		// Round 1 retried and finished, then Round 2 follow-up retry fails.
		s2 := Facts{
			ID: "todo_seq", Title: "Multi-round task", Origin: "owner",
			CreatedAt: r1FailAt.Add(-time.Minute), UpdatedAt: r2FailAt, DoneAt: &r2FailAt,
			StartError: "readonly_unsupported: fallback launcher cannot run readonly",
			Agents: []Agent{
				{MachineID: "box", SessionID: "fail-r1", StartError: "launcher_missing"},
				priorAgent,
				{MachineID: "box", SessionID: "fail-r2", StartError: "readonly_unsupported"},
			},
			Sessions:    []proto.Session{finishedSession},
			Supervision: &Supervision{Supervisor: "owner", State: "working", UpdatedAt: r1At},
			Canonical:   canonicalStartFailed,
		}
		if v := View(s2, now); v.Phase != assistantwire.TodoPhaseReady || v.Reason != assistantwire.TodoReasonFinishedUnseen {
			t.Fatalf("round 2 follow-up failure view = %+v, want ready/finished_unseen", v)
		}

		// Round 3 launches successfully and runs.
		s3 := s2
		s3.UpdatedAt, s3.DoneAt, s3.StartError = r3RunAt, nil, ""
		s3.Agents = append(append([]Agent(nil), s2.Agents...), Agent{MachineID: "box", SessionID: "worker-r3", LinkedAt: &r3RunAt})
		s3.Sessions = []proto.Session{
			finishedSession,
			{MachineID: "box", SessionID: "worker-r3", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: r3RunAt},
		}
		s3.Canonical = &assistantwire.TodoDisplayState{Lifecycle: "open", ExecutionState: "running", Section: "working"}
		if v := View(s3, now); v.Phase != assistantwire.TodoPhaseWorking || v.Reason != assistantwire.TodoReasonAgentRunning {
			t.Fatalf("round 3 running view = %+v, want working/agent_running", v)
		}

		// Task finishes and closes.
		s4 := s3
		s4.UpdatedAt, s4.DoneAt, s4.DoneBy = doneAt, &doneAt, doneByReview
		s4.Canonical = &assistantwire.TodoDisplayState{Lifecycle: "closed", ExecutionState: "idle", Section: "done"}
		if v := View(s4, now); v.Phase != assistantwire.TodoPhaseDone || v.Reason != assistantwire.TodoReasonCompleted {
			t.Fatalf("closed task view = %+v, want done/completed", v)
		}
	})
}
