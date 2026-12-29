package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// look is the book's ledger without its lock, for a test that runs alone or holds it.
func (b *inboxBook) look() ledger.Look { return ledgertest.Look(b.Book) }

// Hold keeps the items still until Release, for a test that looks at them beside the flows.
func (b *inboxBook) Hold()    { b.look().Hold() }
func (b *inboxBook) Release() { b.look().Release() }

// bare is a step of the sources' without the lock, for a test that runs alone or holds it.
func (b *inboxBook) bare() *source.Pass { return b.sources.At(b.look().Step()) }

// forgetSources gives the inbox a source desk that knows nothing, and what works at that desk.
func (b *inboxBook) forgetSources() {
	b.sources = source.NewDesk(b.Book, sourceHost{b})
	b.sorter = assist.NewSorter(b.Book, b.sources, &b.pace)
}

func waitNeedsYouIdle(t *testing.T, s *Service) {
	t.Helper()
	waitFor(t, "the inbox count teller to finish", func() bool { return !s.inbox.look().Telling() })
}

// speak has b write for people in lang, whatever the user's language is.
func speak(b *inboxBook, lang i18n.Lang) { b.look().Speak(lang) }

func inboxSignalOf(it *record.InboxItem, linked bool) (superviseSignal, bool) {
	n, ok := inboxlink.NewsOf(it, linked)
	return inboxSignal(n), ok
}

// newHeldInbox is a book held for good, for a test that calls what runs under the hold and nothing that takes it.
func newHeldInbox() *inboxBook {
	b := newInbox()
	b.Hold()
	return b
}

// startInboxAgent starts the item's conversation with prompt, as the queue does once the item is being started.
func (s *Service) startInboxAgent(ctx context.Context, cfg InboxAgentConfig, it *record.InboxItem, prompt string) (machineID, sessionID string, err error) {
	settings := s.settings(ctx)
	target := s.models().InboxMachine(ctx, cfg.Machine, settings.MachineID, settings.Fallbacks.Machines(), s.machineLink)
	return s.startInboxAgentAuthorized(ctx, cfg, s.inbox.look().Reservation(it), prompt, target)
}

// itemOfAgent is the item the conversation processes, nil for none. Under b.mu.
func itemOfAgent(h *inboxHub, session string) *record.InboxItem {
	return record.OfAgentSession(h.Service.inbox.look().Items(), session)
}

// noteHandoff keeps a hand-off to the main conversation on it, as a confirmed one does. Under b.mu.
func (b *inboxBook) noteHandoff(it *record.InboxItem, to SessionRef, op string, now time.Time) {
	b.NoteHandoffLocked(it, to, op, taskapp.HandoffTargetChainText(b.UserLang(), true, ""), it.ExternalReviewGen, now)
}

// readErrsOf and mailErrsOf are the sources and the mail accounts the last rounds could not read.
func readErrsOf(b *inboxBook) map[string]string {
	sources, _ := b.sources.ReadErrors()
	return sources
}

func mailErrsOf(b *inboxBook) map[string]assistantwire.InboxMailFailed {
	_, mail := b.sources.ReadErrors()
	return mail
}

func mailBodyOf(it *record.InboxItem) source.BodyAsk {
	ask, _ := source.BodyOf(it)
	return ask
}

// judgeAllAgain has the next pass over what was handled elsewhere look at every item, as after the recheck interval.
func judgeAllAgain(b *inboxBook) {
	for id := range b.look().Items() {
		b.bare().JudgeAgain(id)
	}
}
