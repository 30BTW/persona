package taskapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PrepareReviewChecks cleans artifacts and updates raw in place for the review ledger.
// When returnedCriteria is present, checks outside the returned scope keep their prior evidence.
// The returned checks use normalized text. Only fresh deploy evidence on those checks counts toward delivery.
func PrepareReviewChecks(raw []assistantwire.ReviewCheck, returnedCriteria []db.TodoCriterion, cleanArtifacts func([]assistantwire.CriterionArtifact) ([]assistantwire.CriterionArtifact, error)) ([]assistantwire.ReviewCheck, bool, error) {
	checks := make([]assistantwire.ReviewCheck, 0, len(raw))
	hasDeployArtifact := false
	for i, c := range raw {
		retained := false
		for _, prior := range returnedCriteria {
			if SameCriterion(prior.Criterion, c.Criterion) && !prior.ReturnPending {
				c.Met = prior.State == "met" && !slices.ContainsFunc(prior.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale })
				c.Evidence = prior.Evidence
				c.Artifacts = prior.Artifacts
				retained = true
				break
			}
		}
		var err error
		c.Artifacts, err = cleanArtifacts(c.Artifacts)
		if err != nil {
			return nil, false, err
		}
		raw[i] = c
		c.Criterion, c.Evidence = textfmt.Clip(textfmt.OneLine(c.Criterion), 200), textfmt.Clip(strings.TrimSpace(c.Evidence), 600)
		if c.Criterion != "" {
			checks = append(checks, c)
			hasDeployArtifact = hasDeployArtifact || !retained && slices.ContainsFunc(c.Artifacts, func(a assistantwire.CriterionArtifact) bool {
				return a.Kind == assistantwire.CriterionArtifactKindDeploy
			})
		}
	}
	return checks, hasDeployArtifact, nil
}

// ReviewLinkIsDisplayOnly reports whether a deployment review can cite a link
// without using it to verify delivery. Saved PR and issue bindings take precedence.
func ReviewLinkIsDisplayOnly(hasDeployArtifact bool, stagePR string, hasDeliveryRefs bool) bool {
	return hasDeployArtifact && stagePR == "" && !hasDeliveryRefs
}
