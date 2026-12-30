package inboxlink

import (
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// PRStatusUrgent reports cached PR facts that block delivery or need owner action.
func PRStatusUrgent(f *stages.TodoPRStatus) bool {
	if f == nil {
		return false
	}
	return f.State == "merged" || f.State == "closed" || f.Conflicts || f.Checks == "failure" ||
		f.Review == "changes_requested" || f.ActionableReview.State == "CHANGES_REQUESTED"
}

// ForwardWakesSupervisor is the unavailable-Agent policy: needsUser, an explicit wait, non-PR events and anything
// PRForwardVisible does not cover keep the previous supervisor fallback.
func ForwardWakesSupervisor(kind, url string, needsUser, wait, urgent bool) bool {
	if needsUser || wait || taskapp.PRKey(url) == "" {
		return true
	}
	return !PRForwardVisible(kind, url, urgent)
}

// FailedEventRetire resolves the event's PRs and reports whether its failed turn may leave the Inbox without waking
// the supervisor. urgent reads the task's cached facts for the resolved URL; waitRef is the task's current wait.
func (l *Linker) FailedEventRetire(itemID, kind, url string, carried []string, needsUser bool, urgent func(string) bool, waitRef string) bool {
	prs := carried
	if len(prs) == 0 {
		prs = l.PRsNow(itemID, url, carried...)
	}
	if len(prs) > 0 {
		url = prs[0]
	}
	if itemID == "" || taskapp.PRKey(url) == "" || waitRef != "" && taskapp.WaitsOnPR(waitRef, kind, prs, nil) {
		return false
	}
	return !ForwardWakesSupervisor(kind, url, needsUser, false, urgent(url))
}
