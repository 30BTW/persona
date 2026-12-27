package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/i18n"
)

// look is the book's ledger without its lock, for a test that runs alone or holds it.
func (b *inboxBook) look() ledger.Look { return ledgertest.Look(b.Book) }

func waitNeedsYouIdle(t *testing.T, s *Service) {
	t.Helper()
	waitFor(t, "the inbox count teller to finish", func() bool { return !s.inbox.look().Telling() })
}

// speak has b write for people in lang, whatever the user's language is.
func speak(b *inboxBook, lang i18n.Lang) { b.look().Speak(lang) }

// newHeldInbox is a book held for good, for a test that calls what runs under the hold and nothing that takes it.
func newHeldInbox() *inboxBook {
	b := newInbox()
	b.Hold()
	return b
}
