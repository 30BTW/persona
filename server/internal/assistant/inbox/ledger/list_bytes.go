package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Listing is how the list is asked for as the bytes an answer is made of.
type Listing struct {
	all, lean, owner, omitFolded bool
	lang                         i18n.Lang
	read                         *inboxview.Read
	stale                        *inboxview.Verification
}

// NewListing starts one of all items, or only the newest window.
func NewListing(all bool) Listing { return Listing{all: all} }

// Lean lists done items with their newest chain entry only, Owner captures what the user's own apps are shown besides,
// and WithoutFolded drops folded noise.
func (l Listing) Lean(on bool) Listing          { l.lean = on; return l }
func (l Listing) Owner(on bool) Listing         { l.owner = on; return l }
func (l Listing) WithoutFolded(on bool) Listing { l.omitFolded = on; return l }

// In is the language of the answer, Reading the delta read the list belongs to, and Verifying has every kept item
// checked against a fresh encoding, the differences noted in stale.
func (l Listing) In(lang i18n.Lang) Listing            { l.lang = lang; return l }
func (l Listing) Reading(read *inboxview.Read) Listing { l.read = read; return l }
func (l Listing) Verifying(stale *inboxview.Verification) Listing {
	l.stale = stale
	return l
}

func (l Listing) verify() func(it *record.InboxItem, kept, lean []byte) {
	if l.stale == nil {
		return nil
	}
	return func(it *record.InboxItem, kept, lean []byte) {
		inboxview.VerifyListed(l.stale, it.ID, kept, lean, it.Listed(), (*record.InboxItem).Lean)
	}
}

// Shape is what tells the listing's bytes from those of another.
func (l Listing) Shape() inboxview.Shape {
	return inboxview.NewShape(l.all, l.lean, l.owner, l.omitFolded, l.lang)
}

// ListBytes is the list as GET /api/v1/inbox writes it: each item's JSON, newest first, their ids when asked for, and
// as_of. Only the items without kept bytes are copied (under the lock) and encoded (after it); hints are captured under
// the same lock. False when an item cannot be encoded.
func (b *Book) ListBytes(l Listing, withIDs bool, hints *inboxview.Hints) (out [][]byte, ids []string, now time.Time, ok bool) {
	b.mu.Lock()
	m := &b.listMemo
	now = time.Now()
	l.read.Acquired(now)
	cutoff := now.Add(-KeepDone)
	if l.read != nil {
		m.VerifyKept(b.items, l.verify())
	}
	if raw, ids, hit := m.LookupList(l.read, l.Shape(), len(b.items), cutoff, hints); hit {
		b.mu.Unlock()
		l.read.Released()
		return raw, ids, now, true
	}
	var cut inboxview.DoneCut
	var duplicates record.DuplicateIndex
	items := inboxview.SingleEdit(l.read, b.items, func(it *record.InboxItem) (string, bool) {
		return it.Source, it.DoneAt == nil && shows(it, cutoff, cut, l.all) && (!l.omitFolded || it.KeepWithoutFoldedNoise())
	}, func(it *record.InboxItem) time.Time { return it.UpdatedAt })
	if items == nil {
		items = b.items
		cut = b.ListedDoneCut(cutoff, l.all)
		duplicates = record.BuildDuplicateIndex(items, l.all, cutoff, cut)
	}
	visible := func(it *record.InboxItem) bool {
		return !duplicates.Hidden(it.ID) && shows(it, cutoff, cut, l.all)
	}
	items = inboxview.SelectInitial(l.read, items, visible, func(it *record.InboxItem) (time.Time, bool) { return it.UpdatedAt, it.Section() == record.TierAction })
	batch := m.BeginBatch(len(b.items), len(items), l.lean)
	hitVerify := l.verify()
	if l.read != nil {
		hitVerify = nil
	}
	for _, it := range items {
		l.read.Observe(it.ID, it.Source, it.DoneAt)
		if !visible(it) {
			continue
		}
		it.Arrived(now)
		if l.omitFolded && !it.KeepWithoutFoldedNoise() {
			continue
		}
		if l.owner {
			hints.Capture(it.ID, it.Viewed())
		}
		if duplicates.Linked(it.ID) {
			// This copy depends on another row. Keep the ordinary memo item-local.
			c := it.Listed()
			record.ApplyDuplicateLink(&c, duplicates)
			batch.AddUncached(it.ID, it.UpdatedAt, &c)
		} else {
			m.Reserve(batch, it.ID, it, it.UpdatedAt, (*record.InboxItem).Listed, hitVerify)
		}
	}
	m.Sweep(b.items)
	b.mu.Unlock()
	l.read.Released()
	withIDs = withIDs || l.owner && len(*hints) > 0
	ids, out, encoded, ok := batch.Encode(withIDs, l.read, hints, (*record.InboxItem).Lean)
	if !ok {
		return nil, nil, now, false
	}
	if batch.NeedsCommit(l.read) {
		b.mu.Lock()
		m.Commit(encoded, batch.Misses(), l.read, ids, out, hints)
		b.mu.Unlock()
	}
	return out, ids, now, true
}

// shows says whether a list of all (or not) made with cutoff and cut shows the item.
func shows(it *record.InboxItem, cutoff time.Time, cut inboxview.DoneCut, all bool) bool {
	return cut.Shows(it.ID, it.MergedInto, it.DoneAt, it.Connector != nil, cutoff, all)
}

// ListedRow is an item of the full list, and the row it stands for: its own, or a merged member's.
type ListedRow struct{ shown, row record.InboxItem }

func (r ListedRow) Shown() *record.InboxItem { return &r.shown }
func (r ListedRow) Row() *record.InboxItem   { return &r.row }

// ListedRows are the rows from accepts that the full list shows, as themselves or through the survivor they were merged
// into. from only reads.
func (b *Book) ListedRows(from func(*record.InboxItem) bool) (out []ListedRow) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cutoff := time.Now().Add(-KeepDone)
	cut := b.ListedDoneCut(cutoff, true)
	for _, it := range b.items {
		shown := it
		if it.MergedInto != "" { // its survivor shows, as a link naming it opens that one
			if shown = b.items[it.MergedInto]; shown == nil {
				continue
			}
		}
		if shown.MergedInto == "" && shows(shown, cutoff, cut, true) && from(it) {
			out = append(out, ListedRow{shown: inboxread.Clone(*shown), row: inboxread.Clone(*it)})
		}
	}
	return out
}
