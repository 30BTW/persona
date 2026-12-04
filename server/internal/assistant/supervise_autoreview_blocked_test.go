//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func blockedTrackerCount(s *Service) int {
	s.autoRuns.mu.Lock()
	defer s.autoRuns.mu.Unlock()
	return len(s.autoRuns.blockedSince)
}

func blockedTrackerHas(s *Service, runID string) bool {
	s.autoRuns.mu.Lock()
	defer s.autoRuns.mu.Unlock()
	_, ok := s.autoRuns.blockedSince[runID]
	return ok
}

func TestAutoReviewBlockedFastFailAndCleanup(t *testing.T) {
	t.Run("status blocked past threshold fails fast and cleans resources", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		// Even if the reviewer wrote preliminary mid-turn text before hitting a permission dialog,
		// a blocked tick must not read partial output and misclassify it as whyNoMarker.
		n.answer(f, a.SessionID, "Checking the diff before running tests...")
		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude",
				Status: proto.StatusBlocked, PermissionMode: proto.ModePlan,
			},
		)

		t0 := a.StartedAt.Add(15 * time.Second)
		for _, offset := range []time.Duration{0, 30 * time.Second, 60 * time.Second, autoReviewBlockedTimeout - time.Second} {
			s.autoReviewTick(ctx, t0.Add(offset))
			if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
				t.Fatalf("at +%s: failed early: %+v", offset, got)
			}
			closed, removed := n.cleaned(f)
			if len(closed) != 0 || len(removed) != 0 {
				t.Fatalf("at +%s: cleaned resources prematurely: closed=%v removed=%v", offset, closed, removed)
			}
		}
		if !blockedTrackerHas(s, a.ID) {
			t.Fatalf("expected run %s to be tracked while blocked", a.ID)
		}

		// Crossing autoReviewBlockedTimeout triggers fast-fail, closes the hidden reviewer, removes the snapshot,
		// notifies the supervisor with an actionable config hint, and removes the tracker entry.
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewPending || v.AutoReview.State != autoFailed {
			t.Fatalf("after blocked threshold: state=%q review=%+v", v.State, v.AutoReview)
		}
		if v.AutoReview.Error != whyBlocked ||
			!strings.Contains(v.AutoReview.Error, "agents.review.permission") ||
			!strings.Contains(v.AutoReview.Error, proto.ModeBypass) {
			t.Fatalf("unexpected error: %q", v.AutoReview.Error)
		}
		waitFor(t, "reviewer closed and worktree removed", func() bool {
			closed, removed := n.cleaned(f)
			return slices.Equal(closed, []string{a.SessionID}) &&
				len(removed) == 1 && removed[0]["path"] == reviewCopy && removed[0]["force"] == true
		})
		waitFor(t, "supervisor review notice", func() bool { return len(f.notices()) == 1 })
		msg := f.notices()[0]
		if !strings.Contains(msg, "signal=review") ||
			!strings.Contains(msg, "agents.review.permission") ||
			!strings.Contains(msg, proto.ModeBypass) {
			t.Fatalf("supervisor notice missing actionable hint:\n%s", msg)
		}
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("blocked tracker leaked %d entries after fast-fail", blockedTrackerCount(s))
		}
	})

	t.Run("working session with pending permission card fast-fails and cancels card without approving", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		// Hook-paused permission prompt: node status is still working, while manager holds an unclaimed card.
		cardDone := make(chan proto.Resolution, 1)
		s.fleet.mu.Lock()
		if s.fleet.interactions == nil {
			s.fleet.interactions = map[string]*pending{}
		}
		s.fleet.interactions["ix_rev_perm"] = &pending{
			ix: proto.Interaction{
				ID:        "ix_rev_perm",
				MachineID: "box",
				SessionID: a.SessionID,
				Kind:      proto.IxPermission,
				ToolName:  "Bash",
				CreatedAt: a.StartedAt,
			},
			done: cardDone,
		}
		s.fleet.mu.Unlock()

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude",
				Status: proto.StatusWorking, PermissionMode: proto.ModePlan,
			},
		)

		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout-time.Second))
		if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
			t.Fatalf("failed before threshold: %+v", got)
		}

		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewPending || v.AutoReview.State != autoFailed || v.AutoReview.Error != whyBlocked {
			t.Fatalf("after pending-interaction threshold: state=%q review=%+v", v.State, v.AutoReview)
		}
		waitFor(t, "reviewer closed and worktree removed", func() bool {
			closed, removed := n.cleaned(f)
			return slices.Equal(closed, []string{a.SessionID}) && len(removed) == 1
		})
		s.fleet.mu.Lock()
		_, stillPending := s.fleet.interactions["ix_rev_perm"]
		s.fleet.mu.Unlock()
		if stillPending {
			t.Fatal("pending permission card for closed hidden reviewer was not cancelled")
		}
		select {
		case res := <-cardDone:
			if (res.Allow != nil && *res.Allow) || (res.Approve != nil && *res.Approve) {
				t.Fatalf("hidden reviewer permission card must never be auto-approved: %+v", res)
			}
		default:
		}
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("blocked tracker leaked %d entries", blockedTrackerCount(s))
		}
	})
}

func TestAutoReviewTransientBlockResetsAndCompletes(t *testing.T) {
	s, f, todo, n := supervisedReview(t)
	ctx := context.Background()
	a := autoReviewOf(s, todo.ID)

	setReviewer := func(status string) {
		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude",
				Status: status, PermissionMode: proto.ModePlan,
			},
		)
	}

	t0 := a.StartedAt.Add(10 * time.Second)
	// First transient block: 60s (< 75s threshold).
	setReviewer(proto.StatusBlocked)
	s.autoReviewTick(ctx, t0)
	s.autoReviewTick(ctx, t0.Add(30*time.Second))
	s.autoReviewTick(ctx, t0.Add(60*time.Second))
	if autoReviewOf(s, todo.ID).State != autoRunning {
		t.Fatalf("killed during transient 60s block: %+v", autoReviewOf(s, todo.ID))
	}

	// Resumes working -> continuous blocked timer must reset.
	setReviewer(proto.StatusWorking)
	s.autoReviewTick(ctx, t0.Add(65*time.Second))
	if blockedTrackerHas(s, a.ID) {
		t.Fatal("blocked timer was not reset when reviewer resumed working")
	}

	// Second transient block: 45s (cumulative 105s > 75s, but continuous streak is only 45s < 75s).
	setReviewer(proto.StatusBlocked)
	s.autoReviewTick(ctx, t0.Add(80*time.Second))
	s.autoReviewTick(ctx, t0.Add(125*time.Second))
	if autoReviewOf(s, todo.ID).State != autoRunning {
		t.Fatalf("killed on non-continuous cumulative block time: %+v", autoReviewOf(s, todo.ID))
	}

	// Completes review normally -> autoClean, zero false kill.
	n.answer(f, a.SessionID, "Looks clean.\n<review-findings count=\"0\" blocking=\"0\"/>")
	setReviewer(proto.StatusIdle)
	s.autoReviewTick(ctx, t0.Add(130*time.Second))
	v := todoNow(s, todo.ID).Supervision
	if v.State != reviewPending || v.AutoReview.State != autoClean {
		t.Fatalf("expected clean completion after transient block, got state=%q review=%+v", v.State, v.AutoReview)
	}
	if blockedTrackerCount(s) != 0 {
		t.Fatalf("blocked tracker not cleared after clean completion: %d", blockedTrackerCount(s))
	}
}

func TestAutoReviewAutoDegradedDistinguishesWorkingVsStalled(t *testing.T) {
	t.Run("active working AutoDegraded session is not killed and completes normally", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
				Status: proto.StatusWorking, PermissionMode: proto.ModeBypass, AutoDegraded: true,
			},
		)

		t0 := a.StartedAt.Add(10 * time.Second)
		for _, offset := range []time.Duration{0, 30 * time.Second, 90 * time.Second, 5 * time.Minute} {
			s.autoReviewTick(ctx, t0.Add(offset))
			if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
				t.Fatalf("active working AutoDegraded reviewer killed at +%s: %+v", offset, got)
			}
			if blockedTrackerCount(s) != 0 {
				t.Fatalf("active working AutoDegraded reviewer should not arm blocked timer at +%s", offset)
			}
		}

		// Finishes with a blocking finding -> normal rework path, never false-failed.
		n.answer(f, a.SessionID, "P1 login/view.swift:11 Missing edge-case test\n<review-findings count=\"1\" blocking=\"1\"/>")
		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
				Status: proto.StatusDone, PermissionMode: proto.ModeBypass, AutoDegraded: true,
			},
		)
		s.autoReviewTick(ctx, t0.Add(6*time.Minute))
		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewRework || v.Round != 1 || v.AutoReview.State != autoBlocking {
			t.Fatalf("AutoDegraded reviewer did not finish normally: state=%q round=%d review=%+v", v.State, v.Round, v.AutoReview)
		}
	})

	t.Run("non-working AutoDegraded session with no output fails fast after threshold", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
				Status: proto.StatusIdle, PermissionMode: proto.ModeBypass, AutoDegraded: true,
			},
		)

		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)
		s.autoReviewTick(ctx, t0.Add(60*time.Second))
		if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
			t.Fatalf("stalled AutoDegraded reviewer failed before threshold: %+v", got)
		}

		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewPending || v.AutoReview.State != autoFailed || v.AutoReview.Error != whyAutoDegradedStalled {
			t.Fatalf("stalled AutoDegraded reviewer did not fast-fail: state=%q review=%+v", v.State, v.AutoReview)
		}
		if !strings.Contains(v.AutoReview.Error, "agents.review.permission") || !strings.Contains(v.AutoReview.Error, proto.ModeBypass) {
			t.Fatalf("error missing actionable config guidance: %q", v.AutoReview.Error)
		}
		waitFor(t, "reviewer closed and worktree removed", func() bool {
			closed, removed := n.cleaned(f)
			return slices.Equal(closed, []string{a.SessionID}) && len(removed) == 1 && removed[0]["path"] == reviewCopy
		})
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("blocked tracker leaked %d entries", blockedTrackerCount(s))
		}
	})

	t.Run("AutoDegraded blocked session fails fast with auto-degraded diagnostic", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
				Status: proto.StatusBlocked, PermissionMode: proto.ModeBypass, AutoDegraded: true,
			},
		)

		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		v := todoNow(s, todo.ID).Supervision
		if v.State != reviewPending || v.AutoReview.State != autoFailed || v.AutoReview.Error != whyAutoDegradedStalled {
			t.Fatalf("blocked AutoDegraded reviewer did not fast-fail: state=%q review=%+v", v.State, v.AutoReview)
		}
		waitFor(t, "cleaned up", func() bool {
			closed, removed := n.cleaned(f)
			return slices.Equal(closed, []string{a.SessionID}) && len(removed) == 1
		})
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("blocked tracker leaked %d entries", blockedTrackerCount(s))
		}
	})

	t.Run("AutoDegraded session with active background work or working state is not killed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*proto.Session)
		}{
			{"BackgroundWorking true", func(c *proto.Session) {
				c.Status = proto.StatusDone
				c.BackgroundWorking = true
			}},
			{"StateWorking true", func(c *proto.Session) {
				c.Status = proto.StatusIdle
				c.State = proto.StateWorking
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, f, todo, n := supervisedReview(t)
				ctx := context.Background()
				a := autoReviewOf(s, todo.ID)

				sess := proto.Session{
					SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
					PermissionMode: proto.ModeBypass, AutoDegraded: true,
				}
				tc.edit(&sess)
				f.setSessions("box", reviewWorker(proto.StatusIdle), sess)

				t0 := a.StartedAt.Add(10 * time.Second)
				s.autoReviewTick(ctx, t0)
				s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+time.Minute))
				if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
					t.Fatalf("killed active background/working AutoDegraded reviewer: %+v", got)
				}
				if blockedTrackerCount(s) != 0 {
					t.Fatalf("expected 0 tracked blocked runs, got %d", blockedTrackerCount(s))
				}

				// Finishes cleanly once background work completes.
				n.answer(f, a.SessionID, "All checks passed.\n<review-findings count=\"0\" blocking=\"0\"/>")
				f.setSessions("box",
					reviewWorker(proto.StatusIdle),
					proto.Session{
						SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
						Status: proto.StatusDone, PermissionMode: proto.ModeBypass, AutoDegraded: true,
					},
				)
				s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+2*time.Minute))
				if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending || v.AutoReview.State != autoClean {
					t.Fatalf("expected clean completion after background work, got state=%q review=%+v", v.State, v.AutoReview)
				}
			})
		}
	})

	t.Run("transient DeviceSessionItems RPC error does not arm blocked timer or drop completed review", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
				Status: proto.StatusDone, PermissionMode: proto.ModeBypass, AutoDegraded: true,
			},
		)

		var failItems bool
		f.mu.Lock()
		origItems := f.nodes[DeviceSessionItems]
		failItems = true
		f.nodes[DeviceSessionItems] = func(machine string, raw json.RawMessage) (any, error) {
			if failItems {
				return nil, errors.New("temporary node rpc timeout")
			}
			return origItems(machine, raw)
		}
		f.mu.Unlock()

		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+30*time.Second))
		if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
			t.Fatalf("transient items RPC error killed AutoDegraded review: %+v", got)
		}
		if closed, removed := n.cleaned(f); len(closed) != 0 || len(removed) != 0 {
			t.Fatalf("transient items RPC error cleaned resources prematurely: closed=%v removed=%v", closed, removed)
		}
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("transient items RPC error armed blocked tracker: %d", blockedTrackerCount(s))
		}

		// Once DeviceSessionItems recovers, the finished review completes normally.
		n.answer(f, a.SessionID, "No issues found.\n<review-findings count=\"0\" blocking=\"0\"/>")
		f.mu.Lock()
		failItems = false
		f.mu.Unlock()
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+45*time.Second))
		if v := todoNow(s, todo.ID).Supervision; v.State != reviewPending || v.AutoReview.State != autoClean {
			t.Fatalf("expected clean completion after RPC recovery, got state=%q review=%+v", v.State, v.AutoReview)
		}
	})

	t.Run("AutoDegraded offline/interrupted/unknown or explicit non-permission error is never misattributed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(*proto.Session)
		}{
			{"StatusOffline", func(c *proto.Session) { c.Status = proto.StatusOffline }},
			{"StatusInterrupted", func(c *proto.Session) { c.Status = proto.StatusInterrupted }},
			{"StatusUnknown", func(c *proto.Session) { c.Status = proto.StatusUnknown }},
			{"TurnError", func(c *proto.Session) {
				c.Status = proto.StatusDone
				c.TurnError = "API Error: 503 upstream overloaded"
			}},
			{"TurnErrorCode", func(c *proto.Session) {
				c.Status = proto.StatusIdle
				c.TurnErrorCode = proto.TurnErrorRateLimited
			}},
			{"StartError", func(c *proto.Session) {
				c.Status = proto.StatusIdle
				c.StartError = "launcher crashed"
			}},
			{"FailureReason", func(c *proto.Session) {
				c.Status = proto.StatusDone
				c.FailureReason = "upstream stream closed"
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, f, todo, n := supervisedReview(t)
				ctx := context.Background()
				a := autoReviewOf(s, todo.ID)

				sess := proto.Session{
					SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "agy",
					PermissionMode: proto.ModeBypass, AutoDegraded: true,
				}
				tc.edit(&sess)
				f.setSessions("box", reviewWorker(proto.StatusIdle), sess)

				t0 := a.StartedAt.Add(10 * time.Second)
				s.autoReviewTick(ctx, t0)
				s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+30*time.Second))
				if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
					t.Fatalf("%s misattributed to permission fast-fail: %+v", tc.name, got)
				}
				if closed, removed := n.cleaned(f); len(closed) != 0 || len(removed) != 0 {
					t.Fatalf("%s cleaned resources unexpectedly: closed=%v removed=%v", tc.name, closed, removed)
				}
				if blockedTrackerCount(s) != 0 {
					t.Fatalf("%s unexpectedly armed blocked tracker: %d", tc.name, blockedTrackerCount(s))
				}
			})
		}
	})
}

func TestAutoReviewTurnEndedYieldsWhenReviewerBlocked(t *testing.T) {
	t.Run("blocked status with partial text yields to tick recovery window", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		// Mid-turn text before hitting a permission dialog (no <review-findings/> marker yet).
		n.answer(f, a.SessionID, "Let me run git diff to inspect the patch...")
		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude",
				Status: proto.StatusBlocked, PermissionMode: proto.ModePlan,
			},
		)

		s.autoReviewTurnEnded(ctx, "box", a.SessionID)
		if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
			t.Fatalf("autoReviewTurnEnded preempted blocked reviewer with %+v", got)
		}

		// Tick still drives the 75s fast-fail with whyBlocked if it never unblocks.
		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		if got := autoReviewOf(s, todo.ID); got.State != autoFailed || got.Error != whyBlocked {
			t.Fatalf("expected whyBlocked fast-fail after yielding, got %+v", got)
		}
	})

	t.Run("pending interaction card yields instead of failing whySilent", func(t *testing.T) {
		s, f, todo, _ := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		s.fleet.mu.Lock()
		if s.fleet.interactions == nil {
			s.fleet.interactions = map[string]*pending{}
		}
		s.fleet.interactions["ix_rev_turn_end"] = &pending{
			ix: proto.Interaction{
				ID:        "ix_rev_turn_end",
				MachineID: "box",
				SessionID: a.SessionID,
				Kind:      proto.IxPermission,
				ToolName:  "Bash",
				CreatedAt: a.StartedAt,
			},
		}
		s.fleet.mu.Unlock()

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{
				SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude",
				Status: proto.StatusIdle, PermissionMode: proto.ModePlan,
			},
		)

		s.autoReviewTurnEnded(ctx, "box", a.SessionID)
		if got := autoReviewOf(s, todo.ID); got.State != autoRunning {
			t.Fatalf("autoReviewTurnEnded failed with pending card: %+v", got)
		}
	})
}

func TestAutoReviewBlockedTrackerCleanupAndConcurrency(t *testing.T) {
	t.Run("cancellation, timeout, backward clock, and orphan pruning clean up tracker", func(t *testing.T) {
		s, f, todo, _ := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusBlocked},
		)
		t0 := a.StartedAt.Add(20 * time.Second)
		s.autoReviewTick(ctx, t0)
		if !blockedTrackerHas(s, a.ID) {
			t.Fatal("expected blocked run to be tracked")
		}

		// Backward clock step must reset since safely instead of triggering false fast-fail.
		s.autoReviewTick(ctx, t0.Add(-5*time.Second))
		if autoReviewOf(s, todo.ID).State != autoRunning {
			t.Fatalf("backward clock step caused false fast-fail: %+v", autoReviewOf(s, todo.ID))
		}

		// Worker starts working again -> review cancelled -> tracker entry removed.
		reviewWorkerTurn(s, f, proto.StatusWorking, "")
		if autoReviewOf(s, todo.ID).State != autoCancelled {
			t.Fatalf("expected review cancelled, got %+v", autoReviewOf(s, todo.ID))
		}
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("cancelled review leaked tracker entry: %d", blockedTrackerCount(s))
		}

		// Seed a stale orphan entry and verify autoReviewTick prunes it.
		s.autoRuns.mu.Lock()
		s.autoRuns.blockedSince["rv_stale_deleted"] = autoReviewBlocked{sessionID: "s-gone", since: t0}
		s.autoRuns.mu.Unlock()
		s.autoReviewTick(ctx, t0.Add(time.Minute))
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("stale orphan entry was not pruned: %d", blockedTrackerCount(s))
		}

		// Timeout path also cleans tracker.
		s2, f2, todo2, _ := supervisedReview(t)
		a2 := autoReviewOf(s2, todo2.ID)
		f2.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{SessionID: a2.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusBlocked},
		)
		s2.autoReviewTick(ctx, a2.StartedAt.Add(10*time.Second))
		if !blockedTrackerHas(s2, a2.ID) {
			t.Fatal("expected blocked run tracked before timeout")
		}
		s2.autoReviewTick(ctx, a2.StartedAt.Add(31*time.Minute))
		if autoReviewOf(s2, todo2.ID).Error != whyTimeout {
			t.Fatalf("expected timeout error, got %+v", autoReviewOf(s2, todo2.ID))
		}
		if blockedTrackerCount(s2) != 0 {
			t.Fatalf("timed-out review leaked tracker entry: %d", blockedTrackerCount(s2))
		}
	})

	t.Run("concurrent tick, turn-end, and cancellation are race-free and leak-free", func(t *testing.T) {
		s, f, todo, n := supervisedReview(t)
		ctx := context.Background()
		a := autoReviewOf(s, todo.ID)

		f.setSessions("box",
			reviewWorker(proto.StatusIdle),
			proto.Session{SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusBlocked},
		)
		n.answer(f, a.SessionID, "Clean.\n<review-findings count=\"0\" blocking=\"0\"/>")

		t0 := a.StartedAt.Add(10 * time.Second)
		s.autoReviewTick(ctx, t0)

		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout))
		}()
		go func() {
			defer wg.Done()
			s.autoReviewTurnEnded(ctx, "box", a.SessionID)
		}()
		go func() {
			defer wg.Done()
			s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+5*time.Second))
		}()
		wg.Wait()

		// One final sweep guarantees no stale entry survives concurrent races.
		s.autoReviewTick(ctx, t0.Add(autoReviewBlockedTimeout+10*time.Second))
		if got := autoReviewOf(s, todo.ID); got.State == autoRunning {
			t.Fatalf("review stayed running after concurrent terminal events: %+v", got)
		}
		if blockedTrackerCount(s) != 0 {
			t.Fatalf("concurrent transitions leaked %d tracker entries", blockedTrackerCount(s))
		}
	})
}
