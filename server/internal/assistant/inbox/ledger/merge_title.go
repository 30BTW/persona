package ledger

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
)

// MergedRow is a row the user merged others into, while one title is written for all of them.
type MergedRow struct {
	b      *Book
	it     *record.InboxItem
	id     string
	merged int
}

// MergedRow is the row under id; nil when nothing is merged into it or the user wrote its title.
func (b *Book) MergedRow(id string) *MergedRow {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil || len(it.MergedFrom) == 0 || it.TitleBy == record.TitleByUser {
		return nil
	}
	return &MergedRow{b: b, it: it, id: id, merged: len(it.MergedFrom)}
}

// stillLocked is false once the row is gone, undone, merged with others or retitled by the user. The caller holds mu.
func (m *MergedRow) stillLocked() bool {
	return m.b.items[m.id] == m.it && len(m.it.MergedFrom) == m.merged && m.it.TitleBy != record.TitleByUser
}

// Rows are copies of the row and of those merged into it, the row first; none once it is another row.
func (m *MergedRow) Rows() []record.InboxItem {
	m.b.mu.Lock()
	defer m.b.mu.Unlock()
	if !m.stillLocked() {
		return nil
	}
	rows := []record.InboxItem{inboxread.Clone(*m.it)}
	for _, ref := range m.it.MergedFrom {
		if o := m.b.items[ref.ID]; o != nil && o.MergedInto == m.id {
			rows = append(rows, inboxread.Clone(*o))
		}
	}
	return rows
}

// Retitle gives the row the title written for it, unless it is another row by now: the answer is about that one.
func (m *MergedRow) Retitle(ctx context.Context, title string) {
	b := m.b
	b.mu.Lock()
	if !m.stillLocked() || title == m.it.Title {
		b.mu.Unlock()
		return
	}
	w := BeginWrite(m.it)
	m.it.RetitleMerged(title)
	b.Settle(w)
	b.ForgetListed([]*record.InboxItem{m.it})
	b.mu.Unlock()
	b.SaveWrites(ctx, []*Write{w}, "its merged title")
}
