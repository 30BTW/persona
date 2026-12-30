package codereview

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func beginTestDispatch(t *testing.T, r *assistantwire.ReworkState, now time.Time, token, machine, session string) {
	t.Helper()
	if !BeginReworkDispatch(r, now, "rv_1", 2, token, machine, session) {
		t.Fatal("begin dispatch failed")
	}
}

func TestReworkDispatchBindsPendingToExactTarget(t *testing.T) {
	now := time.Now().UTC()
	var r assistantwire.ReworkState
	beginTestDispatch(t, &r, now, "tok-1", "box", "worker-sess")
	if !ReworkDispatchPending(r.ReworkDispatch) {
		t.Fatal("dispatch should be pending")
	}

	// An empty target is rejected at registration.
	var empty assistantwire.ReworkState
	if BeginReworkDispatch(&empty, now, "rv_1", 2, "tok", "", "s") {
		t.Fatal("empty machine target must not register a pending attempt")
	}
	if BeginReworkDispatch(&empty, now, "rv_1", 2, "tok", "box", "") {
		t.Fatal("empty session target must not register a pending attempt")
	}

	// A turn from another session/machine never matches the bound target.
	if r.ReworkDispatch.MatchesTarget("box", "other-sess") {
		t.Fatal("different session matched")
	}
	if r.ReworkDispatch.MatchesTarget("other-box", "worker-sess") {
		t.Fatal("different machine matched")
	}
	if !r.ReworkDispatch.MatchesTarget("box", "worker-sess") {
		t.Fatal("bound target should match")
	}
}

func TestReworkDispatchJoinsOnlyMatchingEarlyTurn(t *testing.T) {
	t0 := time.Now().UTC()
	var r assistantwire.ReworkState
	beginTestDispatch(t, &r, t0, "tok-1", "box", "worker-B")

	// Old worker A starts early but the rework is bound to B: it must not be recorded or unlock anything.
	if ObservePendingReworkTurn(&r, t0.Add(100*time.Millisecond), "box", "worker-A") {
		t.Fatal("early turn from non-target worker A must not be observed")
	}
	if !r.ReworkDispatch.TurnSeenAt.IsZero() {
		t.Fatal("non-target early turn must not be stored")
	}
	if !ObservePendingReworkTurn(&r, t0.Add(200*time.Millisecond), "box", "worker-B") {
		t.Fatal("bound worker B early turn must be observed")
	}
	if !r.ReworkStartedAt.IsZero() {
		t.Fatal("an early pending turn must not stamp ReworkStartedAt before the receipt")
	}

	// A receipt for A (cross-target) is ignored.
	if ConfirmReworkDispatch(&r, t0.Add(400*time.Millisecond), "tok-1", "rv_1", 2, "box", "worker-A") {
		t.Fatal("cross-target receipt must not confirm")
	}
	// The correct B receipt joins the stored B turn.
	receipt := t0.Add(500 * time.Millisecond)
	if !ConfirmReworkDispatch(&r, receipt, "tok-1", "rv_1", 2, "box", "worker-B") {
		t.Fatal("matching receipt failed")
	}
	if r.ReworkDispatchedAt != receipt || r.ReworkTargetSession != "worker-B" {
		t.Fatalf("receipt not recorded: %+v", r)
	}
	if want := t0.Add(200 * time.Millisecond); !r.ReworkStartedAt.Equal(want) {
		t.Fatalf("receipt did not join B early turn: started=%v want=%v", r.ReworkStartedAt, want)
	}
	if !r.ReworkDispatch.IsZero() {
		t.Fatal("confirm must clear the pending dispatch")
	}
}

func TestReworkDispatchLateWorkerBUnlocksAfterConfirm(t *testing.T) {
	t0 := time.Now().UTC()
	var r assistantwire.ReworkState
	beginTestDispatch(t, &r, t0, "tok-1", "box", "worker-B")
	if !ConfirmReworkDispatch(&r, t0.Add(time.Second), "tok-1", "rv_1", 2, "box", "worker-B") {
		t.Fatal("confirm failed")
	}
	// B's late turn (even though the review originally ran on A) confirms the new round.
	turnAt := t0.Add(2 * time.Second)
	if !ObserveConfirmedReworkTurn(&r, turnAt, "box", "worker-B") {
		t.Fatal("confirmed target B turn must unlock the new round")
	}
	if !r.ReworkStartedAt.Equal(turnAt) {
		t.Fatalf("ReworkStartedAt=%v want %v", r.ReworkStartedAt, turnAt)
	}
	// A's turn after B's confirmation does not move the stamp.
	if ObserveConfirmedReworkTurn(&r, t0.Add(3*time.Second), "box", "worker-A") {
		t.Fatal("non-target A turn must not confirm")
	}
}

func TestReworkDispatchStaleReceiptCannotConsumeNewAttempt(t *testing.T) {
	t0 := time.Now().UTC()
	var r assistantwire.ReworkState
	beginTestDispatch(t, &r, t0, "tok-old", "box", "worker-B")
	// First attempt failed send and was cancelled.
	if !CancelReworkDispatch(&r) {
		t.Fatal("cancel failed")
	}
	// A new retry attempt with a fresh token and seq.
	if !BeginReworkDispatch(&r, t0.Add(time.Minute), "rv_1", 2, "tok-new", "box", "worker-B") {
		t.Fatal("retry begin failed")
	}
	if r.ReworkAttemptSeq != 2 || r.ReworkDispatch.AttemptSeq != 2 {
		t.Fatalf("attempt seq should be monotonic 2, state=%+v", r)
	}
	// The old attempt's async receipt arrives late with its old token: ignored.
	if ConfirmReworkDispatch(&r, t0.Add(2*time.Minute), "tok-old", "rv_1", 2, "box", "worker-B") {
		t.Fatal("old-token receipt must not consume the new pending attempt")
	}
	if r.ReworkDispatch.PendingAt.IsZero() {
		t.Fatal("new pending attempt must survive the stale receipt")
	}
	// A receipt for a different review round is ignored too.
	if ConfirmReworkDispatch(&r, t0.Add(2*time.Minute), "tok-new", "rv_1", 3, "box", "worker-B") {
		t.Fatal("wrong review round receipt must be ignored")
	}
	// The current token confirms.
	if !ConfirmReworkDispatch(&r, t0.Add(2*time.Minute), "tok-new", "rv_1", 2, "box", "worker-B") {
		t.Fatal("current receipt must confirm")
	}
}

func TestReworkDispatchReviewIdentityMismatchRejected(t *testing.T) {
	now := time.Now().UTC()
	var r assistantwire.ReworkState
	beginTestDispatch(t, &r, now, "tok-1", "box", "worker-B")
	if ConfirmReworkDispatch(&r, now.Add(time.Second), "tok-1", "rv_other", 2, "box", "worker-B") {
		t.Fatal("different review run receipt must be ignored")
	}
	if !ConfirmReworkDispatch(&r, now.Add(time.Second), "tok-1", "rv_1", 2, "box", "worker-B") {
		t.Fatal("matching review receipt must confirm")
	}
}

func TestReworkDispatchCancelDropsPending(t *testing.T) {
	now := time.Now().UTC()
	var r assistantwire.ReworkState
	beginTestDispatch(t, &r, now, "tok-1", "box", "worker-sess")
	if !CancelReworkDispatch(&r) {
		t.Fatal("cancel should clear a pending attempt")
	}
	if ReworkDispatchPending(r.ReworkDispatch) {
		t.Fatal("pending dispatch survived cancel")
	}
	if ConfirmReworkDispatch(&r, now, "tok-1", "rv_1", 2, "box", "worker-sess") {
		t.Fatal("confirm after cancel must fail closed")
	}
}

func TestBindCurrentEscalatedReworkTargetGuard(t *testing.T) {
	now := time.Now().UTC()
	var r assistantwire.ReworkState
	if BindCurrentEscalatedReworkTarget(&r, now, "box", "B", 1, 1, time.Time{}, "blocking") {
		t.Fatal("a non-ahead task round must not bind")
	}
	if !BindCurrentEscalatedReworkTarget(&r, now, "box", "B", 0, 1, time.Time{}, "blocking") {
		t.Fatal("current-round blocking review should bind the ladder target")
	}
	if m, s, _, ok := r.ConfirmedTarget(); !ok || m != "box" || s != "B" {
		t.Fatalf("ladder target not bound: %+v", r)
	}
	r = assistantwire.ReworkState{ReworkStartedAt: now}
	if BindCurrentEscalatedReworkTarget(&r, now, "box", "C", 0, 1, now, "blocking") {
		t.Fatal("an already-started round must not be retargeted")
	}
	r = assistantwire.ReworkState{}
	if BindCurrentEscalatedReworkTarget(&r, now, "box", "B", 0, 1, time.Time{}, "clean") {
		t.Fatal("clean review must not be retargeted")
	}
}

func TestBindEscalatedReworkTargetReplacesStaleTarget(t *testing.T) {
	now := time.Now().UTC()
	var r assistantwire.ReworkState
	beginTestDispatch(t, &r, now, "tok-1", "box", "worker-A")
	// Ladder handoff to B supersedes the in-flight A attempt.
	ResetReworkAttempt(&r)
	if !BindEscalatedReworkTarget(&r, now.Add(time.Second), "box2", "worker-B") {
		t.Fatal("escalated target bind failed")
	}
	m, s, since, ok := r.ConfirmedTarget()
	if !ok || m != "box2" || s != "worker-B" || !since.Equal(now.Add(time.Second)) {
		t.Fatalf("escalated target not bound: m=%q s=%q since=%v ok=%v", m, s, since, ok)
	}
	if !ObserveConfirmedReworkTurn(&r, now.Add(2*time.Second), "box2", "worker-B") {
		t.Fatal("new ladder worker B must confirm the round")
	}
}

func TestConfirmRoundZeroIsNotWildcard(t *testing.T) {
	now := time.Now().UTC()
	var r assistantwire.ReworkState
	// First review round is 0 with an explicit token.
	if !BeginReworkDispatch(&r, now, "rv_1", 0, "tok-0", "box", "B") {
		t.Fatal("begin round 0 failed")
	}
	// A receipt claiming round 1 must not consume the round-0 pending.
	if ConfirmReworkDispatch(&r, now.Add(time.Second), "tok-0", "rv_1", 1, "box", "B") {
		t.Fatal("round 1 receipt matched a round 0 pending")
	}
	if !ReworkDispatchPending(r.ReworkDispatch) {
		t.Fatal("mismatched receipt must leave the pending attempt")
	}
	// Correct round 0 confirms.
	if !ConfirmReworkDispatch(&r, now.Add(time.Second), "tok-0", "rv_1", 0, "box", "B") {
		t.Fatal("round 0 receipt should confirm")
	}
}

func TestCancelAttemptGuardsTupleAndStaleFailures(t *testing.T) {
	now := time.Now().UTC()
	var r assistantwire.ReworkState
	BeginReworkDispatch(&r, now, "rv_1", 0, "tok-1", "box", "A")
	// Failure before a target exists never cancels.
	if CancelReworkDispatchAttempt(&r, "tok-1", "rv_1", 0, "", "") {
		t.Fatal("empty-target cleanup must not touch pending")
	}
	// Old attempt failure with wrong token does not clear.
	if CancelReworkDispatchAttempt(&r, "tok-old", "rv_1", 0, "box", "A") {
		t.Fatal("stale token cleanup cleared the current pending")
	}
	// Simulate a newer attempt #2 after #1.
	if !CancelReworkDispatchAttempt(&r, "tok-1", "rv_1", 0, "box", "A") {
		t.Fatal("matching attempt #1 should cancel")
	}
	BeginReworkDispatch(&r, now.Add(time.Minute), "rv_1", 0, "tok-2", "box", "B")
	// Attempt #1's late failure must not clear attempt #2.
	if CancelReworkDispatchAttempt(&r, "tok-1", "rv_1", 0, "box", "A") {
		t.Fatal("old attempt #1 failure cleared attempt #2")
	}
	if !ReworkDispatchPending(r.ReworkDispatch) {
		t.Fatal("attempt #2 pending must survive")
	}
	if !CancelReworkDispatchAttempt(&r, "tok-2", "rv_1", 0, "box", "B") {
		t.Fatal("matching attempt #2 cleanup failed")
	}
}

func TestEscalationWatchJoinsCachedFirstTurnAndRejectsStale(t *testing.T) {
	base := time.Now().UTC()
	var r assistantwire.ReworkState
	BeginReworkDispatch(&r, base, "rv_1", 0, "tok-old", "box", "A")
	BeginEscalationWatch(&r, base, "rv_1", 0, "tok-old")
	// Candidate B's first turn arrives after linking, before bind.
	if !ObserveEscalationTurn(&r, base.Add(200*time.Millisecond), "box", "B") {
		t.Fatal("B early turn should be cached")
	}
	// Old worker A event is cached only if it arrives (different source); it must not join B.
	ObserveEscalationTurn(&r, base.Add(100*time.Millisecond), "box", "A") // first cached wins; B already set
	// Fresh bind to B joins the cached B turn.
	if !BindFreshEscalatedTarget(&r, base.Add(time.Second), "box", "B", "rv_1", 0) {
		t.Fatal("fresh escalation bind failed")
	}
	if r.ReworkTargetSession != "B" || r.ReworkStartedAt.IsZero() {
		t.Fatalf("B target not bound/joined: %+v", r)
	}
	if !r.ReworkStartedAt.Equal(base.Add(200 * time.Millisecond)) {
		t.Fatalf("joined wrong turn time: %v", r.ReworkStartedAt)
	}
	if r.Escalation != nil {
		t.Fatal("watch must be cleared after bind")
	}

	// Stale handoff: a newer pending token supersedes the watch; bind refuses without resetting.
	var r2 assistantwire.ReworkState
	BeginReworkDispatch(&r2, base, "rv_1", 0, "tok-old", "box", "A")
	BeginEscalationWatch(&r2, base, "rv_1", 0, "tok-old")
	ResetReworkAttempt(&r2)
	BeginReworkDispatch(&r2, base.Add(time.Minute), "rv_1", 0, "tok-new", "box", "C")
	if BindFreshEscalatedTarget(&r2, base.Add(2*time.Minute), "box", "B", "rv_1", 0) {
		t.Fatal("stale handoff must not bind over a newer pending")
	}
	if r2.ReworkDispatch.AttemptToken != "tok-new" {
		t.Fatal("stale handoff reset the newer pending")
	}

	// A watch armed with no prior pending token must still lose to an attempt that appears during the window.
	var r3 assistantwire.ReworkState
	BeginEscalationWatch(&r3, base, "rv_2", 1, "")
	BeginReworkDispatch(&r3, base.Add(time.Second), "rv_2", 1, "tok-late", "box", "C")
	if BindFreshEscalatedTarget(&r3, base.Add(2*time.Second), "box", "B", "rv_2", 1) {
		t.Fatal("handoff must not bind over a pending attempt that appeared after an empty-prior arm")
	}
	if r3.ReworkDispatch.AttemptToken != "tok-late" || r3.Escalation == nil {
		t.Fatalf("newer pending/watch must survive stale bind: %+v", r3)
	}
}

func TestReworkResumeKeepsTaskCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ordinary, closeOrdinary := ResumeContext(ctx, time.Minute)
	defer closeOrdinary()
	bound := WithReworkTargetBound(ctx, func(context.Context, string, string) error { return nil })
	manual, closeManual := ResumeContext(bound, time.Minute)
	defer closeManual()
	cancel()
	if manual.Err() != context.Canceled || ordinary.Err() != nil {
		t.Fatalf("rework=%v ordinary=%v", manual.Err(), ordinary.Err())
	}
}
