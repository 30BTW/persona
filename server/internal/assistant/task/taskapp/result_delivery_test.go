package taskapp

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestTaskResultReviewBoundToPendingRound(t *testing.T) {
	now := time.Now().UTC()
	d := &assistantwire.DeferredTaskAction{Parent: "reviewer", Round: 4, ReviewSince: now.Truncate(time.Microsecond)}
	if !ResultReviewMatches(d, "reviewer", 4, true, &now) {
		t.Fatal("lost the pending review at database precision")
	}
	later := now.Add(time.Second)
	if ResultReviewMatches(d, "other", 4, true, &now) || ResultReviewMatches(d, "reviewer", 5, true, &now) ||
		ResultReviewMatches(d, "reviewer", 4, false, &now) || ResultReviewMatches(d, "reviewer", 4, true, &later) ||
		ResultReviewMatches(d, "reviewer", 4, true, nil) {
		t.Fatal("an old result moved between review rounds")
	}
}

func TestTaskResultOutcomeOnlyAdvancesCurrentAttempt(t *testing.T) {
	ctx := t.Context()
	d := assistantwire.DeferredTaskAction{ResultID: "original", Parent: "reviewer", Released: true}
	key := ResultSignalKey(&d)
	writes := 0
	raced := false
	record := func(outcome string) bool {
		changed, err := RecordResultOutcome(ctx, "task", d.ResultID, key, outcome, true,
			func(context.Context, string) (assistantwire.DeferredTaskAction, bool) { return d, true },
			func(snapshot assistantwire.DeferredTaskAction) *assistantwire.DeferredTaskAction { return &snapshot },
			func(_ context.Context, _ string, old, next assistantwire.DeferredTaskAction, retry bool) (assistantwire.DeferredTaskAction, error) {
				if old != d || retry {
					t.Fatal("outcome recording tried to release a new attempt")
				}
				if !raced {
					raced = true
					return old, ErrTaskResultChanged
				}
				d = next
				writes++
				return next, nil
			})
		if err != nil {
			t.Fatal(err)
		}
		return changed
	}
	if !record(ResultRetryable) || record(ResultRetryable) || writes != 1 {
		t.Fatalf("duplicate refusal: writes=%d", writes)
	}
	if report := DescribeResult(i18n.En, &d); !report.CanSend || report.Reason == "" || report.ID != "original" {
		t.Fatalf("missing retry: %+v", report)
	}
	var retry bool
	d, retry = ReleaseResult(&d)
	if !retry || d.OrchestratorConflict || d.Outcome != "" || ResultSignalKey(&d) == key || record(ResultRetryable) {
		t.Fatal("a delayed refusal changed the new attempt")
	}
	key = ResultSignalKey(&d)
	if !record(ResultUnconfirmed) || record(ResultRetryable) {
		t.Fatal("a later refusal made an uncertain delivery retryable")
	}
	if report := DescribeResult(i18n.En, &d); report.CanSend || report.Reason != "" || report.State != ResultUnconfirmed {
		t.Fatalf("ambiguous delivery offered retry: %+v", report)
	}
	if !record(ResultDelivered) || record(ResultRetryable) || writes != 3 {
		t.Fatalf("confirmed outcome changed: %+v, writes=%d", d, writes)
	}
}
