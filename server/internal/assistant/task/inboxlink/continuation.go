package inboxlink

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// FollowContinuations moves linked items whose tasks closed to the open tasks that carry them on, persists the
// governed links and saves the item writes. current resolves a successor without holding the inbox locks.
func (l *Linker) FollowContinuations(ctx context.Context, items []*record.InboxItem,
	current func(string) (string, bool), store platform.Store, logf func(string, ...any)) {
	var moves []Carried
	now := map[string]string{}
	ts := time.Now().UTC()
	for _, c := range l.Tasks(items) {
		if !taskapp.InboxLinkAllowsAutomation(ctx, store, c.Task(), c.Item(), "") {
			continue
		}
		cur, seen := now[c.Task()]
		if !seen {
			cur, _ = current(c.Task())
			now[c.Task()] = cur
		}
		if cur == "" || cur == c.Task() {
			continue
		}
		src, title, rawURL, prov := c.Ref().Parts()
		_, blocked, _, persistErr := taskapp.PersistGovernedInboxLink(ctx, store, cur, c.Item(), src, title, rawURL, prov,
			links.SourceKindHandoff(), links.AuthorityAutomatic(), links.ConfidenceNone(), ts)
		if persistErr != nil {
			logf("inbox: persist continuation link %s -> %s: %v", c.Item(), cur, persistErr)
			continue
		}
		if !blocked {
			moves = append(moves, c.To(cur))
		}
	}
	if len(moves) == 0 {
		return
	}
	moved, writes := l.Carry(moves)
	for _, c := range moved {
		logf("inbox: %s: its task %s was closed and %s carries it on: linked there", c.Item(), c.Task(), c.Now())
	}
	l.Save(ctx, writes, "its link to the task that carries on its closed one")
}
