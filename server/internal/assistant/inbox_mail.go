package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ---- mail ----

// collectMail applies a round's mail: each folder's latest page, then the full text of the new mail (the round's
// new items too: they are triaged on it) and of items collected before their text was read.
func (s *Service) collectMail(ctx context.Context, read *assistantwire.InboxMailRead) []*record.InboxItem {
	b := &s.inbox
	b.ReadSource("mail", "邮箱")
	var changed []*record.InboxItem
	for _, a := range read.Accounts {
		now := time.Now()
		changed = append(changed, b.sources.Mail(a, a.Messages, now)...)
		changed = append(changed, s.settleMailOffPage(ctx, a, now)...)
		for _, ask := range b.sources.Bodies(a) {
			if s.readMailBody(ctx, a, ask) {
				changed = append(changed, ask.Item())
			}
		}
	}
	s.saveMailBaselines(ctx)
	return changed
}

// readMailBody reads the newest message's text. The hub reads it peeking: the mail stays unread.
func (s *Service) readMailBody(ctx context.Context, a assistantwire.InboxMailAccount, ask source.BodyAsk) bool {
	m, err := s.inboxMailBody(ctx, assistantwire.InboxMailRef{AccountID: a.ID, UID: ask.UID(), Mailbox: ask.Mailbox()})
	if err != nil {
		s.logf("inbox: read mail %s/%d: %v", a.Email, ask.UID(), err)
		return false
	}
	s.inbox.sources.BodyRead(ask, a, m)
	return true
}

// inboxMailBaselinesKey keeps each mailbox's first-page baseline, last known UIDVALIDITY (#v) and generation
// after renumbering (#e). An old account-only entry remains its INBOX baseline.
const inboxMailBaselinesKey = "inbox_mail_baselines"

// loadMailBaselines reads the mail accounts' baselines kept; false when the database could not be read.
func (s *Service) loadMailBaselines(ctx context.Context) bool {
	st := s.store()
	if st == nil {
		return true
	}
	var kept map[string]uint32
	if _, err := st.Setting(ctx, inboxMailBaselinesKey, &kept); err != nil {
		s.logf("inbox: mail baselines: %v", err)
		return false
	}
	s.inbox.sources.KnowBaselines(kept)
	return true
}

// saveMailBaselines stores the baselines when a round set one; one that could not be written is tried again after the
// next round.
func (s *Service) saveMailBaselines(ctx context.Context) {
	kept, set := s.inbox.sources.TakeBaselines()
	st := s.store()
	if !set || st == nil {
		return
	}
	if err := st.PutSetting(ctx, inboxMailBaselinesKey, kept); err != nil {
		s.logf("inbox: mail baselines: %v", err)
		s.inbox.sources.BaselinesUnsaved()
	}
}

// A mail round reads each eligible mailbox's latest page (extmgr readMailAccount) and applyMail settles the threads on
// it. An open item whose mail is on no page any more (archived or deleted in the mail client, or pushed off by newer
// mail) would never be looked at again: neither read elsewhere nor past the window would file it, and the open side of
// the list would only grow (#5993). settleMailOffPage gives those items the same rules:
//
//   - past the window (its newest mail older than source.Window): as a mail past the window on the page;
//   - else the hub is asked once a round which of their mails are still in the mailbox, read or not
//     (inbox.mail_flags, at most assistantwire.InboxMailFlagsMost of them, the longest unasked first): an item whose
//     mail is all read or gone is read elsewhere; one with an unread mail still there stays as it is, and so does
//     every item when the hub can't say.
//
// Both end in mailReadElsewhere: an item that needs the user (Needs you, an FYI conclusion waiting for Got it) is only
// marked read, as on the page.

// settleMailOffPage settles account a's open mail items off the page a round just applied (applyMail), at now.
func (s *Service) settleMailOffPage(ctx context.Context, a assistantwire.InboxMailAccount, now time.Time) []*record.InboxItem {
	b := &s.inbox
	changed, asks := b.sources.OffPage(a, now)
	if len(asks) == 0 {
		return changed
	}
	byBox := map[string][]uint32{}
	var boxes []string
	for _, ask := range asks {
		if _, ok := byBox[ask.Mailbox()]; !ok {
			boxes = append(boxes, ask.Mailbox())
		}
		byBox[ask.Mailbox()] = append(byBox[ask.Mailbox()], ask.UIDs()...)
	}
	state := map[string]map[uint32]bool{} // mailbox → uid → seen; a mailbox the hub could not say about is missing
	for _, box := range boxes {
		var flags assistantwire.InboxMailFlags
		err := s.appCall(ctx, AppInbox, assistantwire.InboxMailFlagsMethod,
			assistantwire.InboxMailFlagsAsk{AccountID: a.ID, Mailbox: box, UIDs: byBox[box]}, &flags)
		if err != nil {
			s.logf("inbox: mail %s off the page: %v", a.Email, err)
			continue
		}
		m := map[uint32]bool{}
		for _, uid := range flags.Seen {
			m[uid] = true
		}
		for _, uid := range flags.Unseen {
			m[uid] = false
		}
		state[box] = m
	}
	return append(changed, b.sources.OffPageRead(asks, state, now)...)
}
