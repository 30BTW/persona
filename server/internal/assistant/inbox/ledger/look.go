package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/internal/door"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Look is a book as a test sets it up and reads it, without the lock: nothing else may use the book meanwhile. Only
// ledgertest can open one.
type Look struct{ book *Book }

// Look opens the book to ledgertest.
func (b *Book) Look(door.Key) Look { return Look{book: b} }

// Hold keeps the items still until Release, for a test that looks at them beside the flows.
func (l Look) Hold()    { l.book.mu.Lock() }
func (l Look) Release() { l.book.mu.Unlock() }

// HoldSaves keeps every save out until ReleaseSaves.
func (l Look) HoldSaves()    { l.book.holdSaves() }
func (l Look) ReleaseSaves() { l.book.releaseSaves() }

func (l Look) Items() map[string]*record.InboxItem         { return l.book.items }
func (l Look) SetItems(items map[string]*record.InboxItem) { l.book.items = items }
func (l Look) Round() *Round                               { return l.book.batch }
func (l Look) Memo() *inboxview.ListMemo[record.InboxItem] { return &l.book.listMemo }

// Filing says whether a filing of the item has not settled yet.
func (l Look) Filing(id string) bool { return l.book.filing[id] != nil }

func (l Look) Mutes() []InboxMute                 { return l.book.mutes }
func (l Look) SetMutes(mutes []InboxMute)         { l.book.mutes = mutes }
func (l Look) SetPolicies(policies []InboxPolicy) { l.book.policies = policies }
func (l Look) SetLoaded(loaded bool)              { l.book.loaded.Store(loaded) }
func (l Look) SetPurgedAt(at time.Time)           { l.book.purgedAt = at }

// Marks are the generations of the items' changes.
func (l Look) Marks() map[string]uint64 { return l.book.mark }

// Telling says whether the number of items that need the user is being counted or told.
func (l Look) Telling() bool {
	l.book.countMu.Lock()
	defer l.book.countMu.Unlock()
	return l.book.counting.telling
}

// Reservation is the place of an item a test has set up as being started.
func (l Look) Reservation(it *record.InboxItem) *Reservation {
	return &Reservation{b: l.book, it: it, agent: it.Agent, turn: it.Agent.ProcessingTurn, version: record.ReplyPolicyContentVersion(it),
		carried: it.Agent.NotesTold(), seq: it.SuggestSeq}
}

// Step is a collection's step without the lock.
func (l Look) Step() *Step { return &Step{b: l.book} }

// Speak has the book write for people in lang, whatever the user's language is.
func (l Look) Speak(lang i18n.Lang) { l.book.core = speaking{l.book.core, lang} }

type speaking struct {
	Core
	lang i18n.Lang
}

func (s speaking) Lang() i18n.Lang { return s.lang }

// Live is the item the inbox has now, to name it to other operations; false when it has none.
func (b *Book) Live(id string) (*record.InboxItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	return it, it != nil
}
