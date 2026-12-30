package inboxlink

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// filedCI says the PR status claim filed the item for a CI failure it saw.
func filedCI(it *record.InboxItem) bool {
	return it.Kind == "ci_failed" && strings.HasPrefix(it.Last, "pr-ci:")
}

// ClaimedCI reports whether the PR status claim tells of the item: it filed it, or the item notifies of a failure on a
// pull request the claim follows for the task (own, by url).
func (l *Linker) ClaimedCI(it *record.InboxItem, own func(url string) bool) (claimed bool) {
	l.book.Step(func(*ledger.Step) {
		if claimed = filedCI(it); !claimed && it.Kind == "ci_failed" {
			prs, _ := PRs(it)
			claimed = len(prs) == 1 && own(prs[0])
		}
	})
	return claimed
}
