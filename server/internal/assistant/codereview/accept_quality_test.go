package codereview

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestAcceptQualityRefusalMatrix(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	start := now.Add(-5 * time.Minute)
	view := func(state assistantwire.AutoReviewRunState, outcome assistantwire.AutoReviewOutcome, started time.Time, reworkStarted time.Time) assistantwire.AutoReviewViewInput {
		return assistantwire.AutoReviewViewInput{
			TodoID: wireids.TodoID("t1"), RunState: state, Outcome: outcome,
			Launcher: "codex", Model: "gpt-5", StartedAt: started, DeadlineAt: now.Add(25 * time.Minute), Now: now,
			ReworkStartedAt: reworkStarted,
		}
	}
	empty := NewAcceptDisposition("", "", "", "", "", "", false)
	refuse := func(t *testing.T, in assistantwire.AutoReviewViewInput, round, current int, d AcceptDisposition, want string) {
		t.Helper()
		err := AcceptQualityRefusal(in, round, current, d, 30*time.Minute)
		if want == "" {
			if err != nil {
				t.Fatalf("expected allowed, got %v", err)
			}
			return
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected refusal containing %q, got %v", want, err)
		}
	}

	// Disabled, synthetic zero StartedAt running and normal terminal states stay allowed; terminal failures and
	// blocking states stay fail-closed even when their StartedAt is missing.
	refuse(t, assistantwire.AutoReviewViewInput{}, 0, 0, empty, "")
	refuse(t, view(assistantwire.AutoReviewRunStateRunning, "", time.Time{}, time.Time{}), 0, 0, empty, "")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, time.Time{}, time.Time{}), 0, 0, empty, "failed")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, "", time.Time{}, time.Time{}), 0, 0, empty, "failed")
	refuse(t, view(assistantwire.AutoReviewRunStateBlocking, assistantwire.AutoReviewOutcomeBlocking, time.Time{}, time.Time{}), 0, 0, empty, "blocking")
	for _, st := range []assistantwire.AutoReviewRunState{assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewRunStateSkipped, assistantwire.AutoReviewRunStateCancelled} {
		refuse(t, view(st, "", start, time.Time{}), 0, 0, empty, "")
		refuse(t, view(st, "", time.Time{}, time.Time{}), 0, 0, empty, "")
	}

	// Started running review (active or past deadline) refuses bare acceptance, but explicit paths pass.
	running := view(assistantwire.AutoReviewRunStateRunning, "", start, time.Time{})
	refuse(t, running, 0, 0, empty, "auto-review is still running")
	expired := view(assistantwire.AutoReviewRunStateRunning, "", now.Add(-2*time.Hour), time.Time{})
	expired.DeadlineAt = now.Add(-time.Hour)
	refuse(t, expired, 0, 0, empty, "auto-review is still running")
	refuse(t, running, 0, 0, NewAcceptDisposition("cannot", "", "", "", "", "", false), "")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "", "", "", "", "", true), "")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "", "", "", "dec_owner", "", false), "")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "", "", "", "", "reviewer timed out", false), "auto-review is still running")
	refuse(t, running, 0, 0, NewAcceptDisposition("", "todo_follow", "remaining validation", "", "", "", false), "auto-review is still running")

	// Current-round blocking and failed reviews require an explicit structured disposition.
	blocking := view(assistantwire.AutoReviewRunStateBlocking, assistantwire.AutoReviewOutcomeBlocking, start, time.Time{})
	blocking.Findings = "P1 auth token refresh race in auth.go"
	failed := view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, start, time.Time{})
	failed.FailureText = WhyTimeout
	refuse(t, blocking, 0, 0, empty, "blocking")
	refuse(t, view(assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeBlocking, start, time.Time{}), 0, 0, empty, "blocking")
	refuse(t, view(assistantwire.AutoReviewRunStateClean, assistantwire.AutoReviewOutcomeReworkCapReached, start, time.Time{}), 0, 0, empty, "blocking")
	refuse(t, failed, 0, 0, empty, "failed")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, "", start, time.Time{}), 0, 0, empty, "failed")
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeUnavailable, start, time.Time{}), 0, 0, empty, "failed")
	// Historical failed/unavailable records fail closed, but the explicit disabled/unconfigured degradation stays exempt.
	refuse(t, view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeUnavailable, start, time.Time{}), 0, 0, empty, "failed")
	for _, degradation := range []string{WhyReviewDisabled, WhyReviewNotConfigured} {
		exempt := view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeUnavailable, start, time.Time{})
		exempt.FailureText = degradation
		refuse(t, exempt, 0, 0, empty, "")
	}
	// No-change reviews are skipped, including records persisted before the skip state: neither is a failed review.
	for _, noChange := range []assistantwire.AutoReviewViewInput{
		view(assistantwire.AutoReviewRunStateSkipped, assistantwire.AutoReviewOutcomeSkipped, start, time.Time{}),
		func() assistantwire.AutoReviewViewInput {
			in := view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeFailed, start, time.Time{})
			in.FailureText = WhyNoChange
			return in
		}(),
	} {
		if noChange.RunState == assistantwire.AutoReviewRunStateSkipped {
			noChange.FailureText = WhyNoChange
		}
		refuse(t, noChange, 0, 0, empty, "")
	}
	noChangeLegacyNoStarted := view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeFailed, time.Time{}, time.Time{})
	noChangeLegacyNoStarted.FailureText = WhyNoChange
	refuse(t, noChangeLegacyNoStarted, 0, 0, empty, "")
	historical := view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeUnavailable, start, time.Time{})
	historical.FailureText = "评审员没开起来：launcher does not support enforced read-only reviews"
	refuse(t, historical, 0, 0, empty, "failed")
	// A round bump alone does not make a blocking review old until new worker work is confirmed.
	refuse(t, blocking, 1, 0, empty, "blocking")
	refuse(t, failed, 1, 0, empty, "failed")
	confirmed := view(assistantwire.AutoReviewRunStateBlocking, assistantwire.AutoReviewOutcomeBlocking, start, start.Add(time.Minute))
	confirmed.Findings = blocking.Findings
	refuse(t, confirmed, 1, 0, empty, "")
	failedConfirmed := view(assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeTimedOut, start, start.Add(time.Minute))
	failedConfirmed.FailureText = failed.FailureText
	refuse(t, failedConfirmed, 1, 0, empty, "")
	for _, d := range []AcceptDisposition{
		NewAcceptDisposition("cannot", "", "", "", "", "", false),
		NewAcceptDisposition("", "", "", "", "", "", true),
		NewAcceptDisposition("", "", "", "", "", "manually verified the diff", false),
		NewAcceptDisposition("", "", "", "", "dec_owner", "", false),
	} {
		refuse(t, blocking, 0, 0, d, "")
		refuse(t, failed, 0, 0, d, "")
	}
	linked := NewAcceptDisposition("", "todo_follow", "Fix auth token refresh race", "", "", "", false).
		WithFollowUp("Follow up auth token refresh race", "")
	refuse(t, blocking, 0, 0, linked, "")
	// A follow-up id or deferred_scope alone is not a linked deferral.
	refuse(t, failed, 0, 0, NewAcceptDisposition("", "todo_follow", "", "", "", "", false), "failed")
	refuse(t, failed, 0, 0, NewAcceptDisposition("", "", "remaining validation", "", "", "", false), "failed")
}

func TestAcceptQualityReviewTargetBinding(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	view := assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID("t1"), ReviewID: assistantwire.AutoReviewID("rv_current"),
		RunState: assistantwire.AutoReviewRunStateBlocking, Outcome: assistantwire.AutoReviewOutcomeBlocking,
		StartedAt: now.Add(-time.Minute), Now: now, Findings: "P1 auth token refresh race in auth.go",
	}
	waiver := NewAcceptDisposition("", "", "", "", "", "manually verified the diff", false)
	bound := waiver.WithReviewTarget("rv_current", 0, 1)
	if err := AcceptQualityRefusal(view, 0, 1, bound, 30*time.Minute); err != nil {
		t.Fatalf("bound matching disposition refused: %v", err)
	}
	for _, tc := range []struct {
		name  string
		d     AcceptDisposition
		round int
	}{
		{"review id changed", waiver.WithReviewTarget("rv_old", 0, 1), 1},
		{"review round changed", waiver.WithReviewTarget("rv_current", 1, 1), 1},
		{"task round changed", waiver.WithReviewTarget("rv_current", 0, 0), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := AcceptQualityRefusal(view, 0, tc.round, tc.d, 30*time.Minute)
			if err == nil || !strings.Contains(err.Error(), "changed while accepting") || !strings.Contains(err.Error(), "retry task_review") {
				t.Fatalf("stale bound disposition was not refused retryably: %v", err)
			}
		})
	}
}

func TestAcceptQualityDispositionCarriersMustCoverReview(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	view := assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID("t1"), RunState: assistantwire.AutoReviewRunStateBlocking,
		Outcome: assistantwire.AutoReviewOutcomeBlocking, StartedAt: now.Add(-time.Minute), Now: now,
		Findings: "P1 auth token refresh race in auth.go",
	}
	refused := func(t *testing.T, d AcceptDisposition, want string) {
		t.Helper()
		err := AcceptQualityRefusal(view, 0, 0, d, 30*time.Minute)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("carrier was not refused with %q: %v", want, err)
		}
	}
	t.Run("unrelated linked follow-up refused", func(t *testing.T) {
		d := NewAcceptDisposition("", "todo_follow", "Documentation polish", "", "", "", false).
			WithFollowUp("Update README documentation", "Polish examples")
		refused(t, d, "do not cover the independent auto-review findings")
	})
	t.Run("matching scope with unrelated follow-up refused", func(t *testing.T) {
		d := NewAcceptDisposition("", "todo_follow", "Fix auth token refresh race", "", "", "", false).
			WithFollowUp("Update README documentation", "Polish examples")
		refused(t, d, "do not cover the independent auto-review findings")
	})
	t.Run("matching linked follow-up accepted", func(t *testing.T) {
		d := NewAcceptDisposition("", "todo_follow", "Fix auth token refresh race", "", "", "", false).
			WithFollowUp("Follow up auth token refresh race", "")
		if err := AcceptQualityRefusal(view, 0, 0, d, 30*time.Minute); err != nil {
			t.Fatalf("matching linked follow-up refused: %v", err)
		}
	})
	t.Run("unrelated covered-by refused", func(t *testing.T) {
		d := NewAcceptDisposition("", "", "", "todo_other", "", "", false).
			WithCoveredBy("Update README documentation", "Polish examples")
		refused(t, d, "does not cover the independent auto-review findings")
	})
	t.Run("matching covered-by accepted", func(t *testing.T) {
		d := NewAcceptDisposition("", "", "", "todo_other", "", "", false).
			WithCoveredBy("Carry auth token refresh race fix", "")
		if err := AcceptQualityRefusal(view, 0, 0, d, 30*time.Minute); err != nil {
			t.Fatalf("matching covered-by refused: %v", err)
		}
	})
	t.Run("empty review text fails closed for linked follow-up", func(t *testing.T) {
		empty := view
		empty.Findings = ""
		d := NewAcceptDisposition("", "todo_follow", "Fix auth token refresh race", "", "", "", false).
			WithFollowUp("Follow up auth token refresh race", "")
		if err := AcceptQualityRefusal(empty, 0, 0, d, 30*time.Minute); err == nil {
			t.Fatal("missing review findings must fail closed")
		}
	})
	t.Run("failed review rejects unrelated follow-up", func(t *testing.T) {
		failed := view
		failed.RunState, failed.Outcome = assistantwire.AutoReviewRunStateFailed, assistantwire.AutoReviewOutcomeFailed
		failed.Findings, failed.FailureText = "", "readonly_unsupported: launcher cannot enforce read-only reviews"
		d := NewAcceptDisposition("", "todo_follow", "Documentation polish", "", "", "", false).
			WithFollowUp("Update README documentation", "")
		if err := AcceptQualityRefusal(failed, 0, 0, d, 30*time.Minute); err == nil || !strings.Contains(err.Error(), "do not cover") {
			t.Fatalf("unrelated failed-review follow-up not refused: %v", err)
		}
	})
}

func TestAcceptQualityGateAppliesAndStructuredKinds(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	start := now.Add(-time.Minute)
	blocking := assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID("t1"), RunState: assistantwire.AutoReviewRunStateBlocking,
		Outcome: assistantwire.AutoReviewOutcomeBlocking, StartedAt: start, Now: now,
	}
	if !AcceptQualityGateApplies(blocking, 0, 0) {
		t.Fatal("current blocking review must apply the acceptance gate")
	}
	zeroStarted := blocking
	zeroStarted.StartedAt = time.Time{}
	if !AcceptQualityGateApplies(zeroStarted, 0, 0) {
		t.Fatal("terminal blocking review missing StartedAt must still apply the acceptance gate")
	}
	zeroFailed := assistantwire.AutoReviewViewInput{
		TodoID: wireids.TodoID("t1"), RunState: assistantwire.AutoReviewRunStateFailed,
		Outcome: assistantwire.AutoReviewOutcomeFailed, Now: now, FailureText: "reviewer crashed",
	}
	if !AcceptQualityGateApplies(zeroFailed, 0, 0) {
		t.Fatal("terminal failed review missing StartedAt must still apply the acceptance gate")
	}
	if !AcceptQualityGateApplies(blocking, 1, 0) {
		t.Fatal("unconfirmed round bump must not bypass the gate")
	}
	confirmed := blocking
	confirmed.ReworkStartedAt = start.Add(time.Second)
	if AcceptQualityGateApplies(confirmed, 1, 0) {
		t.Fatal("a blocking review superseded by confirmed new work is stale")
	}
	for _, tc := range []struct {
		d    AcceptDisposition
		kind string
	}{
		{NewAcceptDisposition("cannot", "", "", "", "", "", false), "cannot"},
		{NewAcceptDisposition("", "", "", "", "", "", true), "user_check"},
		{NewAcceptDisposition("", "todo_follow", "remaining", "", "", "", false), "linked_follow_up"},
		{NewAcceptDisposition("", "", "", "todo_cover", "", "", false), "covered_by"},
		{NewAcceptDisposition("", "", "", "", "dec_owner", "", false), "owner_decision"},
		{NewAcceptDisposition("", "", "", "", "", "manual verification complete", false), "auto_review_waiver"},
	} {
		if got := tc.d.Kind(); got != tc.kind {
			t.Fatalf("Kind() = %q, want %q", got, tc.kind)
		}
	}
	// A configured reviewer whose start fails as readonly_unsupported is a failed attempt, not unconfigured degradation.
	var re *rpc.Error
	err := &rpc.Error{Code: "readonly_unsupported", Message: "launcher cannot enforce read-only mode"}
	if !errors.As(err, &re) || ResolveStartOutcome(err) != assistantwire.AutoReviewOutcomeFailed {
		t.Fatalf("readonly_unsupported start failure outcome = %v, want failed", ResolveStartOutcome(err))
	}
}
