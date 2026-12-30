package inboxlink

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/repository"
)

// filedCI says the PR status claim filed the item for a CI failure it saw.
func filedCI(it *record.InboxItem) bool {
	return it.Kind == "ci_failed" && strings.HasPrefix(it.Last, "pr-ci:")
}

// FilesCI reports whether Inbox can file the failures of the review at url. Any other link keeps the direct route.
func FilesCI(url string) bool {
	_, link, err := repository.ParseTaskLink(url)
	return err == nil && link.Kind == "pull_request"
}

// ClaimedCI reports whether the PR status claim tells of the item: it filed it, or the item notifies of a failure on one
// of own, the pull requests the claim follows for the task. They are read beforehand: the items are held here.
func (l *Linker) ClaimedCI(it *record.InboxItem, own []string) (claimed bool) {
	l.book.Step(func(*ledger.Step) {
		if claimed = filedCI(it); !claimed && it.Kind == "ci_failed" {
			prs, _ := PRs(it)
			claimed = len(prs) == 1 && slices.Contains(own, prs[0])
		}
	})
	return claimed
}
