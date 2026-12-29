package ledger

import (
	"context"
	"slices"
	"sort"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Unplaced are the ids of at most most listed items without a path, open ones before done ones and newest first.
func (b *Book) Unplaced(most int) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	cutoff := b.core.Now().Add(-KeepDone)
	var todo []*record.InboxItem
	for _, it := range b.items {
		if !it.VisibilityExcluded && it.Unfiled() && (it.DoneAt == nil || !it.DoneAt.Before(cutoff)) {
			todo = append(todo, it)
		}
	}
	sort.Slice(todo, func(i, j int) bool {
		if todo[i].Open() != todo[j].Open() {
			return todo[i].Open()
		}
		return todo[i].UpdatedAt.After(todo[j].UpdatedAt)
	})
	out := make([]string, 0, min(most, len(todo)))
	for _, it := range todo[:min(most, len(todo))] {
		out = append(out, it.ID)
	}
	return out
}

// PathQuestion asks where some items go: copies of them, the paths in use, and what the user placed by hand.
type PathQuestion struct {
	b      *Book
	asked  []*record.InboxItem
	items  []record.InboxItem
	placed []record.InboxItem
	paths  []PathStat
}

// AskPaths asks about those of the items that still have no path and may be read. Both the current configuration and the
// persistent quarantine marker apply to the at most examples items the user placed too: an excluded one must not
// accompany an allowed item to a model.
func (b *Book) AskPaths(ids []string, visibility *assistantwire.InboxVisibilityConfig, examples int) *PathQuestion {
	b.mu.Lock()
	defer b.mu.Unlock()
	q := &PathQuestion{b: b, paths: b.PathAggregateLocked(true, visibility, nil, true)}
	var placed []*record.InboxItem
	for _, it := range b.items {
		if it.PlacedByUser() && !b.VisibilityWithMembersExcludedLocked(it, visibility) {
			placed = append(placed, it)
		}
	}
	slices.SortFunc(placed, func(x, y *record.InboxItem) int { return y.UpdatedAt.Compare(x.UpdatedAt) })
	for _, it := range placed[:min(examples, len(placed))] {
		q.placed = append(q.placed, inboxread.Clone(*it))
	}
	for _, id := range ids {
		if it := b.items[id]; it != nil && it.Unfiled() && !b.VisibilityWithMembersExcludedLocked(it, visibility) {
			q.asked, q.items = append(q.asked, it), append(q.items, inboxread.Clone(*it))
		}
	}
	return q
}

func (q *PathQuestion) Items() []record.InboxItem  { return q.items }
func (q *PathQuestion) Placed() []record.InboxItem { return q.placed }
func (q *PathQuestion) Paths() []PathStat          { return q.paths }

// Answer places the items asked about where paths says, by id. One without a usable path is marked as asked, so the same
// content is not asked about again; one that left, was placed or got new content meanwhile is left to the next question.
func (q *PathQuestion) Answer(ctx context.Context, paths map[string]string, what string) {
	b := q.b
	b.mu.Lock()
	var ws []*Write
	for i, it := range q.asked {
		if b.items[it.ID] != it || !it.Unfiled() || it.Last != q.items[i].Last {
			continue
		}
		w := BeginWrite(it)
		it.ApplyModelPath(paths[it.ID])
		b.Settle(w)
		ws = append(ws, w)
	}
	b.mu.Unlock()
	b.SaveWrites(ctx, ws, what)
}
