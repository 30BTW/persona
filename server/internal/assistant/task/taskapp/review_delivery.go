package taskapp

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PrepareReviewChecks cleans artifacts and updates raw in place for the review ledger.
// When returnedCriteria is present, checks outside the returned scope keep their prior evidence.
func PrepareReviewChecks(raw []assistantwire.ReviewCheck, returnedCriteria []db.TodoCriterion, cleanArtifacts func([]assistantwire.CriterionArtifact) ([]assistantwire.CriterionArtifact, error)) ([]assistantwire.ReviewCheck, error) {
	checks := make([]assistantwire.ReviewCheck, 0, len(raw))
	for i, c := range raw {
		for _, prior := range returnedCriteria {
			if SameCriterion(prior.Criterion, c.Criterion) && !prior.ReturnPending {
				c.Met = prior.State == "met" && !slices.ContainsFunc(prior.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale })
				c.Evidence = prior.Evidence
				c.Artifacts = prior.Artifacts
				break
			}
		}
		var err error
		c.Artifacts, err = cleanArtifacts(c.Artifacts)
		if err != nil {
			return nil, err
		}
		raw[i] = c
		c.Criterion, c.Evidence = textfmt.Clip(textfmt.OneLine(c.Criterion), 200), textfmt.Clip(strings.TrimSpace(c.Evidence), 600)
		if c.Criterion != "" {
			checks = append(checks, c)
		}
	}
	return checks, nil
}

func DeliveryPRs(links []repository.TaskLink, stage []string, excluded map[string]bool, key func(string) string, isReview func(string) bool) []string {
	candidates := make([]string, 0, len(links)+len(stage))
	for _, raw := range stage {
		if url := strings.TrimSpace(raw); isReview(url) && !excluded[key(url)] {
			candidates = append(candidates, url)
		}
	}
	for _, link := range links {
		if !excluded[key(link.CanonicalURL)] {
			candidates = append(candidates, link.CanonicalURL)
		}
	}
	return CollectDeliveryPRs(candidates, key)
}

func RequiresDeliveryPR(mode assistantwire.CompletionMode) bool {
	return mode != "" && mode != assistantwire.CompletionModeInherit
}

func CheckReviewPR(taskID, pr, gate string, mode assistantwire.CompletionMode, status repository.ReviewStatus) error {
	if gate != DeliveryGateOff {
		if !status.Merged() {
			return NotMergedError(taskID, pr)
		}
		if gate == DeliveryGateLive {
			return NotLiveError(taskID, pr, "unverified", nil)
		}
		return nil
	}
	if status.Merged() || status.State == repository.ReviewOpen && (mode == assistantwire.CompletionModeDraft || mode == assistantwire.CompletionModeReady && status.DraftKnown && !status.Draft) {
		return nil
	}
	return fmt.Errorf("task %s is not accepted: %s does not prove %s delivery. Verify an open PR (explicitly non-draft for ready) or a merged PR and retry task_review", taskID, pr, mode)
}
