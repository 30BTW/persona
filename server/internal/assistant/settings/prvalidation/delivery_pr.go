package prvalidation

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// ResolveDeliveryPR resolves an explicit delivery_pr value against stored repository links,
// task state, owned-checkout imports, and the user's configured custom PR/MR URL prefixes.
func (s Settings) ResolveDeliveryPR(
	raw, taskPRURL string,
	rows []repository.TaskRepository,
	rowsOK bool,
	samePR func(a, b string) bool,
	importOwned func(pr string) (string, error),
) (string, error) {
	pr := strings.TrimSpace(raw)
	customAllowed := s.MatchesPRURL(pr)
	_, link, err := repository.ParseTaskLink(raw)
	custom := err != nil || link.Kind != "pull_request"
	if !custom {
		pr = link.CanonicalURL
	} else if repository.CheckLinkInput(repository.LinkInput{URL: pr}) != nil {
		return "", fmt.Errorf("%w: delivery_pr must be a full pull request URL", taskapp.ErrDeliveryAssociation)
	}
	if !rowsOK {
		return "", errors.New("task repository links could not be read")
	}
	for _, row := range rows {
		for _, saved := range row.Links {
			if saved.Kind != "pull_request" || saved.CanonicalURL != pr && (custom || !samePR(saved.CanonicalURL, pr)) {
				continue
			}
			role, _ := repository.NormalizeLinkRole(saved.Role)
			switch role {
			case repository.LinkRoleDelivery:
				return saved.CanonicalURL, nil
			case repository.LinkRoleReference:
				return "", fmt.Errorf("%w: delivery_pr is recorded as a reference", taskapp.ErrDeliveryAssociation)
			}
		}
	}
	if custom {
		if customAllowed {
			if samePR(taskPRURL, pr) {
				return taskPRURL, nil
			}
			return pr, nil
		}
		return "", fmt.Errorf("%w: delivery_pr must be a full pull request URL", taskapp.ErrDeliveryAssociation)
	}
	if samePR(taskPRURL, pr) {
		return taskPRURL, nil
	}
	if importOwned != nil {
		accepted, err := importOwned(pr)
		if err != nil {
			return "", err
		}
		if accepted != "" {
			return accepted, nil
		}
	}
	if customAllowed {
		return pr, nil
	}
	return "", fmt.Errorf("%w: delivery_pr needs a bound delivery link or proof from the Agent's checkout: %w", taskapp.ErrDeliveryAssociation, taskapp.ErrDeliveryUnbound)
}
