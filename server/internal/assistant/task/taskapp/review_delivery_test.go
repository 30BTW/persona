package taskapp

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestPrepareReviewChecksCountsFreshDeployEvidence(t *testing.T) {
	deploy := []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "local-build"}}
	returned := []db.TodoCriterion{{Criterion: "Keep deployment", State: "met", Evidence: "old proof", Artifacts: deploy}}
	clean := func(artifacts []assistantwire.CriterionArtifact) ([]assistantwire.CriterionArtifact, error) {
		return CleanCriterionArtifacts(artifacts, nil, nil)
	}
	checks := []assistantwire.ReviewCheck{{Criterion: "Keep deployment"}, {Criterion: " ", Artifacts: deploy}}
	got, fresh, err := PrepareReviewChecks(checks, returned, clean)
	if err != nil || fresh || len(got) != 1 || !got[0].Met || got[0].Evidence != "old proof" {
		t.Fatalf("retained and unnamed evidence: %+v, fresh=%t, err=%v", got, fresh, err)
	}
	checks = append(checks, assistantwire.ReviewCheck{Criterion: "Verify deployment", Artifacts: deploy})
	if _, fresh, err := PrepareReviewChecks(checks, returned, clean); err != nil || !fresh {
		t.Fatalf("fresh deployment evidence: fresh=%t, err=%v", fresh, err)
	}
}
