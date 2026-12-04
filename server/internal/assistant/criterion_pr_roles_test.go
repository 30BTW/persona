//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestCriterionReferencePRDoesNotHoldDeliveryOrLegacyPark(t *testing.T) {
	const delivery = "https://github.com/example/demo/pull/12"
	const reference = "https://github.com/example/demo/pull/99"
	now := time.Now().UTC()
	task := Todo{
		PRURL: delivery, PRs: []string{delivery},
		PRStatus:    &TodoPRStatus{URL: delivery, State: "merged", CheckedAt: now},
		Delivery:    &TodoDelivery{State: deliveryPR, At: now.Add(-time.Hour)},
		Supervision: &Supervision{Criteria: []db.TodoCriterion{{Criterion: "Reference", Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: reference, HeadOid: "checked-head"}}}}},
	}
	if got := currentDelivery(task); got.State != deliveryMerged {
		t.Errorf("criterion reference held merged delivery: %+v", got)
	}
	wait := &TaskReview{WaitingOn: parkExternalEvent, Reason: "Waiting for #12", At: now.Add(-time.Minute)}
	if !parkPRsResolved(task, wait, delivery, nil) {
		t.Error("criterion reference prevented terminal legacy park from resolving")
	}
	if got := polledPRs(task); !slices.Equal(got, []string{delivery}) {
		t.Errorf("reference changed delivery decision set: %v", got)
	}
}

func TestCriterionObservationPRsPreserveDeliveryRolesAndBounds(t *testing.T) {
	const delivery = "https://github.com/example/demo/pull/12"
	const reference = "https://github.com/example/demo/pull/99"
	task := Todo{PRURL: delivery, PRs: []string{delivery}, Supervision: &Supervision{Criteria: []db.TodoCriterion{{Criterion: "Reference"}}}}
	artifacts := []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: delivery}}
	for i := 99; i < 105; i++ {
		artifacts = append(artifacts, assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: fmt.Sprintf("https://github.com/example/demo/pull/%d", i)})
	}
	task.Supervision.Criteria[0].Artifacts = artifacts
	excluded := map[string]bool{normalizePRKey(reference): true}
	before := polledPRsExcept(task, excluded)
	got := observedPRsExcept(task, excluded)
	if len(got) != len(before)+prsPolled || !slices.Equal(got[:len(before)], before) || !slices.Contains(got, reference) {
		t.Fatalf("provider observations changed delivery sample, lost role-independent reference, or exceeded bound: %v / %v", got, before)
	}
	if !slices.Equal(polledPRsExcept(task, excluded), before) || slices.Contains(before, reference) {
		t.Fatal("evidence observation changed delivery roles")
	}
}
