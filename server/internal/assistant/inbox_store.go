package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What the rest of the assistant asks of the Inbox's stored items: the ledger's operations under the names their callers
// have, and the texts the user reads.

func (s *Service) inboxDB() ledger.Rows {
	st, _ := s.store().(ledger.Rows)
	return st
}

// errInboxUnavailable: what the inbox keeps could not be read (CodeInboxUnavailable).
var errInboxUnavailable = &rpc.Error{Code: assistantwire.CodeInboxUnavailable, Message: "收件箱暂时读不到存着的内容，稍后再试"}

// inboxReady loads what the inbox keeps (its items and rules) the first time anything needs it. A load that failed is
// errInboxUnavailable and is tried again the next time: until one goes through nothing is taken or written. So is a read
// while a purge of what is stored is unfinished.
func (s *Service) inboxReady(ctx context.Context) error {
	if s.inbox.Ready(ctx) != nil {
		return errInboxUnavailable
	}
	return nil
}

// inboxItemIsGroup reports whether the referenced item is from a group chat, including older Lark items.
func (s *Service) inboxItemIsGroup(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return false, err
	}
	b := &s.inbox
	b.Hold()
	defer b.Release()
	it := b.Held().Items()[id]
	return it != nil && (it.Kind == KindGroup || it.Kind == KindMention || it.Lark != nil && it.Lark.IsGroup), nil
}

// inboxUp is inboxReady for a route: false when it answered 503 inbox_unavailable.
func (s *Service) inboxUp(w http.ResponseWriter, r *http.Request) bool {
	if err := s.inboxReady(r.Context()); err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, err)
		return false
	}
	s.syncInboxMainHandoff(r.Context())
	return true
}

// saveInbox persists changed items and announces them. It returns the ids whose rows could not be written (the in-memory
// state of those is the caller's to roll back: with SaveUndo).
func (s *Service) saveInbox(ctx context.Context, changed []*InboxItem) map[string]bool {
	return s.inbox.Save(ctx, changed)
}

// SaveWrites persists the items of settled writes and undoes each one whose row failed; what names the change in the
// log. It returns the failed ids.
func (s *Service) saveWrites(ctx context.Context, ws []*ledger.Write, what string) map[string]bool {
	return s.inbox.SaveWrites(ctx, ws, what)
}

func (s *Service) wakeExternalInbox() {
	select {
	case s.inbox.externalWake <- struct{}{}:
	default:
	}
}

// inboxChanged tells the hub what changed (EventInboxChanged): it tells the extensions and the apps.
func (s *Service) inboxChanged(ctx context.Context, items []assistantwire.InboxChangedItem) {
	if items == nil {
		items = []assistantwire.InboxChangedItem{}
	}
	s.hub.InboxChanged(ctx, assistantwire.InboxChanged{Items: items})
	s.tellInboxNeedsYou()
}

// tellInboxNeedsYou tells the hub how many open items are in "Needs you" (EventInboxNeedsYou), for the roster's
// inbox_needs_you: after every change (inboxChanged) and each handshake (BusHub.onHello). It never waits for the hub.
func (s *Service) tellInboxNeedsYou() { s.inbox.TellNeedsYou() }

// inboxNeedsYouCounter counts the open items in "Needs you" and tells hub, the one there was when the telling was asked
// for: a test can swap the hub while a teller runs (setHub).
type inboxNeedsYouCounter struct {
	b   *inboxBook
	hub Hub
}

func (c inboxNeedsYouCounter) Tell() {
	b := c.b
	n, unread, handoffs := 0, 0, false
	b.Hold()
	cutoff := time.Now().Add(-ledger.KeepDone)
	duplicates := b.larkDuplicates(cutoff, b.ListedDoneCut(cutoff, true), true)
	for _, it := range b.Held().Items() {
		if duplicates.Hidden(it.ID) {
			continue
		}
		handoffs = handoffs || (len(it.Handoffs) > 0 && it.Open())
		if it.Section() == StatusAction {
			n++
			if !it.Read {
				unread++
			}
		}
	}
	b.Release()
	_ = c.hub.Tell(assistantwire.EventInboxNeedsYou, assistantwire.InboxNeedsYou{Count: n, Unread: &unread, HasOpenHandoffs: &handoffs}) // an error: not connected, told at the handshake
}
