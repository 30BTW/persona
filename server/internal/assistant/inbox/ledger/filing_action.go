package ledger

import (
	"context"
	"strings"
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

// SettleActivity closes older observations of an object after a new head,
// recovery or handoff. A late observation cannot close a newer activity.
// Those at the commit current stay: another task may have filed them.
func (b *Book) SettleActivity(ctx context.Context, kind, url, prefix, current string, at time.Time) error {
	return b.settleMatching(ctx, at, func(it *record.InboxItem) bool {
		return it.Kind == kind && it.Connector != nil && strings.EqualFold(it.Connector.URL, url) && strings.HasPrefix(it.Last, prefix) && !it.UpdatedAt.After(at) &&
			(current == "" || string(it.Connector.HeadOID) != current)
	})
}

// SettleMirror only files the exact notification that prompted the read.
// A newer move or an activity that adopted this row must keep its own state.
func (b *Book) SettleMirror(ctx context.Context, id, last string, at time.Time) error {
	return b.settleMatching(ctx, at, func(it *record.InboxItem) bool { return it.ID == id && it.Last == last })
}

func (b *Book) settleMatching(ctx context.Context, at time.Time, matches func(*record.InboxItem) bool) error {
	if err := b.Ready(ctx); err != nil {
		return err
	}
	defer b.OneRound()()
	b.mu.Lock()
	var writes []*Write
	for _, it := range b.items {
		if !it.Open() || !matches(it) {
			continue
		}
		w := BeginWrite(it)
		b.File(it, at, record.DoneByManager)
		b.Settle(w)
		writes = append(writes, w)
	}
	b.mu.Unlock()
	if len(b.SaveWrites(ctx, writes, "settle activity")) > 0 {
		return ErrNotPersisted
	}
	return nil
}
