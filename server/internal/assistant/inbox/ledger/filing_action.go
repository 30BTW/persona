package ledger

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxage"
)

// Inactive are the folded rows nothing happened to since cutoff. The caller asks what else is linked to them before
// it has them filed (FileInactive).
func (b *Book) Inactive(cutoff time.Time) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var ids []string
	for id, it := range b.items {
		if it.NoiseCanAgeOut(cutoff) {
			ids = append(ids, id)
		}
	}
	return ids
}

// FileInactive files those of ids that still are inactive and that no filing under way holds, and saves them. A row
// whose save fails is open again.
func (b *Book) FileInactive(ctx context.Context, ids []string, cutoff, now time.Time) {
	var writes []*Filing
	b.mu.Lock()
	for _, id := range ids {
		it := b.items[id]
		if it == nil || !it.NoiseCanAgeOut(cutoff) || b.filing[id] != nil {
			continue
		}
		w := b.BeginFiling(it, now, inboxage.Reason)
		b.File(it, now, inboxage.Reason)
		w.Close()
		b.SettleFiling(w)
		writes = append(writes, w)
	}
	b.mu.Unlock()
	b.SaveFilings(ctx, writes)
}

// TaskArchiveID is the entry that filed the row for task, the credential its undo needs; "" when the row moved from
// version, was filed otherwise, or its filing is not settled yet.
func (b *Book) TaskArchiveID(id, version, task string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil || version != record.VersionOf(it) || b.filing[id] != nil {
		return ""
	}
	return it.ArchiveIDForTask(task)
}
