package inboxlink

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
)

// readonlyPRKinds only inform: discussion, review requests, assignments and "your PR moved".
var readonlyPRKinds = map[string]bool{
	"mention": true, "team_mention": true, "review_requested": true, "assign": true, "author": true,
	"comment": true, "review": true, "mr_comment": true, "mr_review": true, "mr_approval": true,
}

// PRForwardVisible reports whether a PR event whose Agent cannot receive it may stay in the Inbox without waking
// the supervisor. urgent carries current blocking PR facts (conflict, failed CI, changes requested, terminal).
// Unknown kinds, unsupported hosts and explicit blocking kinds keep the conservative supervisor fallback.
func PRForwardVisible(kind, url string, urgent bool) bool {
	if urgent {
		return false
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	switch kind {
	case "review_conflict", "ci_failed", "deployment_skip", "mr_ci", "mr_conflict", "mr_merge":
		return false
	}
	id, _, err := repository.ParseTaskLink(url)
	if err != nil {
		return false
	}
	github := strings.EqualFold(id.Provider, repository.GitHub) || strings.Contains(strings.ToLower(id.InstanceURL), "github.com")
	if !github || kind == "" {
		return false
	}
	return readonlyPRKinds[kind]
}
