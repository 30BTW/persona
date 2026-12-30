package book

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestPRStatusRecordedSourceDoesNotDisplaceOtherPolledPRs(t *testing.T) {
	const prefix = "https://github.com/example/app/pull/"
	now := time.Now()
	task := Todo{
		PRURL: prefix + "17",
		PRs:   []string{prefix + "11", prefix + "12", prefix + "13", prefix + "14", prefix + "15", prefix + "16", prefix + "17"},
		OtherPRs: []stages.TodoPRStatus{
			{URL: prefix + "11", State: "merged", CheckedAt: now.Add(-time.Hour)},
		},
		Supervision: &Supervision{State: ReviewParked, Reviews: []TaskReview{{
			At: now, Verdict: ReviewParked, WaitingOn: ParkSomeoneElse,
			Evidence: &ParkEvidence{Kind: "merge_review", URL: prefix + "11", Ready: true},
		}}},
	}
	want := []string{prefix + "17", prefix + "16", prefix + "15", prefix + "14", prefix + "13", prefix + "11"}
	if got := PolledPRs(task); !slices.Equal(got, want) {
		t.Fatalf("the bound source displaced an ordinary open/unknown PR: %v, want %v", got, want)
	}
}

func TestCriterionObservationPRsDoNotJoinDeliveryPolling(t *testing.T) {
	const delivery = "https://github.com/example/demo/pull/12"
	const reference = "https://github.com/example/demo/pull/99"
	task := Todo{PRURL: delivery, PRs: []string{delivery}, Supervision: &Supervision{Criteria: []db.TodoCriterion{{Criterion: "Reference"}}}}
	artifacts := []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: delivery}}
	for i := 99; i < 105; i++ {
		artifacts = append(artifacts, assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: fmt.Sprintf("https://github.com/example/demo/pull/%d", i)})
	}
	task.Supervision.Criteria[0].Artifacts = artifacts
	excluded := map[string]bool{taskapp.NormalizePRURL(reference): true}
	before := PolledPRsExcept(task, excluded)
	got := ObservedPRsExcept(task, excluded, 1)
	if !slices.Equal(got, before) || slices.Contains(got, reference) {
		t.Fatalf("criterion-only PR joined scheduled provider reads: before=%v after=%v", before, got)
	}
}
