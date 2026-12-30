package source

import (
	"cmp"
	"fmt"
	"iter"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// subjectlessThread is the key every subject-less mail had before #4852 grouped them by sender too.
var subjectlessThread = MailThread("")

// MailNoticeFailures gives automatic recovery two complete mail rounds before a
// transient read failure appears in the apps. A refused login needs action now.
const MailNoticeFailures = 3

// OffPageAsk is one item's mail asked about: the item as it was when asked.
type OffPageAsk struct {
	ref     ledger.Ref
	last    string
	mailbox string
	uids    []uint32
}

// mailReadElsewhere is an open mail item whose mail is all read in another client, gone from the mailbox or past the
// window: read, and done unless it needs the user. An FYI conclusion is still waiting for Got it: the
// source is read, but the card is never filed before that explicit confirmation (#5471).
func (b *Pass) mailReadElsewhere(it *record.InboxItem, now time.Time) {
	b.RoundWrite(it)
	it.Read = true
	g := record.CurrentSuggestion(it)
	if it.CanFileOnRead() && (g == nil || g.Kind != record.SuggestConclusion) {
		b.File(it, now, "read")
	}
}

// mailAnswered files an open mail item as replied when one of its mails on the page carries IMAP \Answered (the owner
// replied from a mail client) and no unread mail of the thread came after that one, whatever its tier. An
// item its processing conversation handles or that has a suggestion is left to that. Reports whether it filed the item.
func (b *Pass) mailAnswered(it *record.InboxItem, list, unseen []assistantwire.InboxMailSummary, now time.Time) bool {
	if it.Mail == nil || !it.Open() || it.Handled() || record.CurrentSuggestion(it) != nil {
		return false
	}
	var answered uint32
	for _, m := range list {
		if m.Answered && slices.Contains(it.Mail.UIDs, m.UID) {
			answered = max(answered, m.UID)
		}
	}
	evidence := "mail:" + strconv.FormatUint(uint64(answered), 10)
	if answered == 0 || it.SettledOf == evidence || slices.ContainsFunc(unseen, func(m assistantwire.InboxMailSummary) bool { return m.UID > answered }) {
		return false // nothing answered, reopened by hand after being filed on this answer, or newer mail came since
	}
	b.RoundWrite(it)
	b.NoteSelfReplied(it, now)
	it.Read = true
	it.Done(now, "replied")
	it.SettledOf = evidence
	return true
}

// mailThread is what keeps replies in one item: the subject without Re: / Fwd: / [list] prefixes. A subject that is
// empty once they are gone says nothing about which mails go together: those are grouped by who sent them too, so a
// subject-less mail from one person is not folded under another's (#4852).
func MailThread(subject string, from ...string) string {
	// The upgrade looks up the old subjectless item without a sender.
	// New messages supply an address so each sender gets a separate thread.
	var sender string
	if len(from) > 0 {
		sender = from[0]
	}
	return mailwire.ThreadKey(subject, sender)
}

// mailThreads retains the old subjectless thread for messages that still
// belong to an item the owner or the assistant has acted on.
func mailThreads(msgs []assistantwire.InboxMailSummary, stay map[uint32]bool) iter.Seq2[string, []assistantwire.InboxMailSummary] {
	key := func(m assistantwire.InboxMailSummary) string {
		if stay[m.UID] {
			return subjectlessThread
		}
		return MailThread(m.Subject, m.From.Email)
	}
	return mailwire.Threads(msgs, key, func(m assistantwire.InboxMailSummary) uint32 {
		return m.UID
	})
}

// applyMail turns one account's latest pages into items: unseen messages grouped by folder and thread, and mail that
// was already read when the inbox first saw it as items read and done (mailReadOnArrival).
func (b *Pass) ApplyMail(a assistantwire.InboxMailAccount, msgs []assistantwire.InboxMailSummary, now time.Time) []*record.InboxItem {
	byFolder := map[string][]*record.InboxItem{}
	b.Each(func(it *record.InboxItem) {
		if it.Mail != nil && it.Mail.AccountID == a.ID {
			key := it.Mail.FolderKey()
			byFolder[key] = append(byFolder[key], it)
		}
	})
	var changed []*record.InboxItem
	a.Messages = msgs
	for f := range a.Mailboxes() {
		key := assistantwire.MailFolderKey(a.ID, f.Name)
		changed = append(changed, b.applyMailFolder(a, f, key, byFolder[key], now)...)
	}
	return changed
}

// UIDs, read-on-arrival baselines and thread comparisons belong to one IMAP mailbox.
func (b *Pass) applyMailFolder(a assistantwire.InboxMailAccount, f assistantwire.InboxMailFolder, key string, items []*record.InboxItem, now time.Time) []*record.InboxItem {
	baseline, since, generation := b.mailBaseline(key, f)
	source := record.InboxMail{AccountID: a.ID, Mailbox: f.Name, Generation: generation}
	index := ledger.NewThreads(func(it *record.InboxItem) (string, bool) {
		return it.Mail.Thread, it.Mail.Generation == generation
	}, nil)
	var changed []*record.InboxItem
	previous := make(map[string]bool)
	for _, it := range items {
		if it.Mail.Generation < generation {
			inboxreconcile.IndexMail(previous, it.MailReceipts, it.Mail.MessageID)
		}
		if it.Mail.Generation < generation && len(it.Mail.UIDs) != 0 {
			// Old UIDs can now target unrelated mail. Preserve the history and invalidate the targets.
			b.RoundWrite(it)
			it.Mail.UIDs = []uint32{}
			if it.Open() {
				b.mailReadElsewhere(it, now)
			}
			changed = append(changed, it)
		}
		index.File(it)
	}
	msgs := inboxreconcile.WithoutMailReplays(f.Messages, previous)
	superseded, stay := b.supersedeSubjectless(index, msgs, now)
	changed = append(changed, superseded...)
	for t, list := range mailThreads(msgs, stay) {
		var unseen, seen []assistantwire.InboxMailSummary
		for _, m := range list {
			d, _ := time.Parse(time.RFC3339, m.Date)
			switch {
			case now.Sub(d) > Window:
			case !m.Seen:
				unseen = append(unseen, m)
			case since && m.UID > baseline: // arrived since the account's baseline, already read
				seen = append(seen, m)
			}
		}
		open, done := index.OpenFor(t)
		if open == nil && done != nil {
			last, _ := strconv.ParseUint(done.Last, 10, 32)
			older := func(m assistantwire.InboxMailSummary) bool { return uint64(m.UID) <= last }
			unseen = slices.DeleteFunc(unseen, older)
			seen = slices.DeleteFunc(seen, older)
		}
		// Mail the thread's other items hold (a done one still unread on the server, an older one moved back) is
		// theirs: it does not come into the open one too, counted twice (#3796).
		held := map[uint32]bool{}
		for _, it := range index.Others(t, open) {
			for _, uid := range it.Mail.UIDs {
				held[uid] = true
			}
		}
		if len(held) > 0 {
			unseen = slices.DeleteFunc(unseen, func(m assistantwire.InboxMailSummary) bool { return held[m.UID] })
			seen = slices.DeleteFunc(seen, func(m assistantwire.InboxMailSummary) bool { return held[m.UID] })
		}
		if open != nil && b.mailAnswered(open, list, unseen, now) {
			changed = append(changed, open)
			continue
		}
		if len(unseen) == 0 {
			// Read in another client (or past the window): done unless it needs the user (mailReadElsewhere).
			if open != nil && !open.Read {
				b.mailReadElsewhere(open, now)
				changed = append(changed, open)
			} else if open == nil && len(seen) > 0 {
				changed = append(changed, b.mailReadOnArrival(a, source, t, seen, index, now))
			}
			continue
		}
		newest := unseen[len(unseen)-1]
		if open != nil && open.Last == strconv.FormatUint(uint64(newest.UID), 10) && len(open.Mail.UIDs) == len(unseen) {
			continue
		}
		it := open
		var prev Seen
		if it != nil {
			prev = SeenOf(it)
			b.RoundWrite(it)
		}
		if it == nil {
			it = source.Item(t, unseen[0].UID)
			it.StartedAt, _ = time.Parse(time.RFC3339, unseen[0].Date)
			b.RoundNew(it)
			index.Note(it)
		}
		fillMail(it, a, unseen)
		it.Read = false
		b.ReplaceContext(it, mailContext(a, unseen, false))
		b.NoteReceived(it, prev, inboxview.MailMessages(unseen, prev.uids, chainText))
		if open == nil {
			b.enter("mail", it)
		}
		changed = append(changed, it)
	}
	return changed
}

// fillMail sets what a mail item shows and holds from its mails (oldest first, at least one).
func fillMail(it *record.InboxItem, a assistantwire.InboxMailAccount, msgs []assistantwire.InboxMailSummary) {
	newest := msgs[len(msgs)-1]
	last := strconv.FormatUint(uint64(newest.UID), 10)
	it.AccountName = a.Email
	it.Title = cmp.Or(newest.Subject, inboxview.SubjectlessMailTitle)
	it.Sender = cmp.Or(newest.From.Name, newest.From.Email)
	// Older unread messages can fall off the page without changing Last.
	// collectMail won't read that body again, so keep its readable preview.
	if it.Last != last || it.BodyOf != last || strings.TrimSpace(inboxview.MailPreviewText(it.Preview)) == "" {
		it.Preview = textfmt.Clip(textfmt.OneLine(inboxview.MailPreviewText(newest.Snippet)), 200)
	}
	it.Count = len(msgs)
	it.UpdatedAt, _ = time.Parse(time.RFC3339, newest.Date)
	it.Last, it.LastAlias = last, ""
	it.Mail.UIDs, it.MailReceipts = inboxreconcile.RememberMail(it.MailReceipts, it.Mail.MessageID, msgs)
	it.Mail.MessageID, it.Mail.From = newest.MessageID, newest.From
	SetPath(it, "", connector.InboxThing{})
	it.Mail.Direct = slices.ContainsFunc(newest.To, func(to assistantwire.MailAddress) bool {
		return strings.EqualFold(to.Email, a.Email)
	})
}

// mailReadOnArrival files a thread's mail that was already read when the inbox first saw it (read in another client,
// or marked read by a forwarding rule, between two rounds) as one item, read and done (#8298): Done lists it, so the
// mail is never missing from the inbox, but it is no push, no unread and nothing in "Needs you". No model is asked
// about it: it has its rule tier, as filed.
func (b *Pass) mailReadOnArrival(a assistantwire.InboxMailAccount, source record.InboxMail, t string, seen []assistantwire.InboxMailSummary,
	index *ledger.Threads, now time.Time) *record.InboxItem {
	it := source.Item(t, seen[0].UID)
	it.StartedAt, _ = time.Parse(time.RFC3339, seen[0].Date)
	b.enter("mail", it)
	b.RoundNew(it)
	index.Note(it)
	fillMail(it, a, seen)
	it.Read = true
	it.Context = mailContext(a, seen, true)
	it.Tier, it.Reason = b.dir.RuleTier(it), ByRules(b.UserLang())
	it.TriagedAt, it.TriageRev = it.Last, record.TierRev
	b.NoteReceived(it, Seen{}, inboxview.MailMessages(seen, nil, chainText))
	b.File(it, now, "read")
	return it
}

// mailBaseline records an empty folder too: read mail delivered by a rule after that first visit should be filed.
func (b *Pass) mailBaseline(key string, f assistantwire.InboxMailFolder) (baseline uint32, since bool, generation uint32) {
	b.d.mu.Lock()
	defer b.d.mu.Unlock()
	validity := b.d.baselines[key+"#v"]
	renumbered := false
	if f.UIDValidity != 0 && validity != f.UIDValidity {
		b.d.baselines[key+"#v"] = f.UIDValidity
		b.d.dirty = true
		if validity != 0 {
			renumbered = true
			b.d.baselines[key+"#e"]++
		}
	}
	generation = b.d.baselines[key+"#e"]
	newest := inboxreconcile.NewestUID(f.Messages)
	baseline, since = b.d.baselines[key]
	if since && !renumbered && (newest >= baseline || validity != 0 && f.UIDValidity != 0) {
		return baseline, true, generation
	}
	// When either validity is unknown (including an upgrade), retain the original lower-page heuristic.
	b.d.baselines[key] = newest
	b.d.dirty = true
	return newest, false, generation
}

// supersedeSubjectless settles an open item from before #4852 that holds subject-less mail of several senders under
// the empty subject's key: no round matches it by its senders any more, so each mail is listed once
// (#3796, #4920).
//
//   - One the owner has to act on (Needs you) or the AI twin worked on keeps its mail as it was (stay: those UIDs stay under
//     the empty subject's key), with its tier and draft; it is read and filed like any item. A sender item a round
//     since #4852 opened with only that mail is filed as superseded.
//   - Any other is filed as superseded once every unread mail of it on the page has a sender (each goes into its
//     sender's item); while some have none it stays open for those, and the round keeps them in it.
//   - When all of its mail on the page is read elsewhere it is read like any item; while none is on the page it is
//     left alone.
//
// An item the owner moved back (Move back) is filed as superseded again the same way.
func (b *Pass) supersedeSubjectless(index *ledger.Threads, msgs []assistantwire.InboxMailSummary, now time.Time) ([]*record.InboxItem, map[uint32]bool) {
	open, _ := index.OpenFor(subjectlessThread)
	if open == nil {
		return nil, nil
	}
	byUID := make(map[uint32]assistantwire.InboxMailSummary, len(msgs))
	for _, m := range msgs {
		byUID[m.UID] = m
	}
	if open.Tier == record.TierAction || open.Agent != nil {
		stay := map[uint32]bool{}
		for _, uid := range open.Mail.UIDs {
			stay[uid] = true
		}
		// A hub that already ran #4852 opened sender items for the same mail: one holding only mail the old item
		// keeps would list it a second time and no round touches it again, so it is filed. One with other mail too
		// keeps only that (the round lists its thread's mail, without these); one the owner has to act on, or with a
		// draft, is left as it is.
		var filed []*record.InboxItem
		for _, it := range b.Rows() {
			if it == open || !it.Open() || it.Mail == nil || it.Mail.FolderKey() != open.Mail.FolderKey() || it.Mail.Generation != open.Mail.Generation || it.Mail.Thread == subjectlessThread ||
				it.Tier == record.TierAction || it.Agent != nil || len(it.Mail.UIDs) == 0 ||
				slices.ContainsFunc(it.Mail.UIDs, func(uid uint32) bool { return !stay[uid] }) {
				continue
			}
			b.RoundWrite(it)
			it.Done(now, "superseded")
			filed = append(filed, it)
		}
		return filed, stay
	}
	onPage, seen, moved, remain := 0, 0, 0, 0
	for _, uid := range open.Mail.UIDs {
		m, ok := byUID[uid]
		switch {
		case !ok:
			continue
		case m.Seen:
			seen++
		case strings.TrimSpace(m.From.Email) != "" && MailThread(m.Subject, m.From.Email) != subjectlessThread:
			moved++
		default:
			remain++
		}
		onPage++
	}
	switch {
	case moved > 0 && remain == 0:
		b.RoundWrite(open)
		open.Done(now, "superseded")
	case onPage > 0 && seen == onPage && !open.Read:
		b.RoundWrite(open)
		open.Read = true
		if open.Tier != "" {
			open.Done(now, "read")
		}
	default:
		return nil, nil // nothing on the page, or mail without a sender that the round keeps in it
	}
	return []*record.InboxItem{open}, nil
}

// mailContext is the item's mails as the models read them; read: they were already read when they came.
func mailContext(a assistantwire.InboxMailAccount, msgs []assistantwire.InboxMailSummary, read bool) string {
	var b strings.Builder
	head := "邮箱 %s 收到的未读邮件：\n" // i18n-ignore: text for a model
	if read {
		head = "邮箱 %s 收到的邮件（来时已读）：\n" // i18n-ignore: text for a model
	}
	fmt.Fprintf(&b, head, a.Email)
	for _, m := range msgs {
		fmt.Fprintf(&b, "---\n发件人：%s <%s>\n收件人：%s\n时间：%s\n主题：%s\n%s\n", m.From.Name, m.From.Email, inboxview.MailAddresses(m.To), // i18n-ignore: text for a model
			m.Date, m.Subject, textfmt.Clip(textfmt.OneLine(inboxview.MailPreviewText(m.Snippet)), messageText))
	}
	return strings.TrimSpace(b.String())
}

// mailOffPage is account a's open, unread mail items with no mail on their folder's page (by thread or by mail), under
// b.mu: those past the window are read elsewhere at once (changed), the others are what to ask the hub about, the
// longest unasked first, as many as fit in one ask.
func (b *Pass) mailOffPage(a assistantwire.InboxMailAccount, now time.Time) ([]*record.InboxItem, []OffPageAsk) {
	b.d.mu.Lock()
	defer b.d.mu.Unlock()
	type page struct {
		threads map[string]bool
		uids    map[uint32]bool
	}
	pages := map[string]page{}
	for f := range a.Mailboxes() {
		p := page{threads: map[string]bool{}, uids: map[uint32]bool{}}
		for _, m := range f.Messages {
			p.threads[MailThread(m.Subject, m.From.Email)] = true
			p.uids[m.UID] = true
		}
		pages[assistantwire.MailFolderKey(a.ID, f.Name)] = p
	}
	for id := range b.d.asked { // asked about before, and settled since
		if it := b.Item(id); it == nil || !it.Open() || it.Read {
			delete(b.d.asked, id)
		}
	}
	var changed []*record.InboxItem
	var asks []OffPageAsk
	for _, it := range b.Rows() {
		if it.Mail == nil || it.Mail.AccountID != a.ID || !it.Open() || it.Read || len(it.Mail.UIDs) == 0 {
			continue
		}
		p, ok := pages[it.Mail.FolderKey()]
		if !ok || p.threads[it.Mail.Thread] || slices.ContainsFunc(it.Mail.UIDs, func(uid uint32) bool { return p.uids[uid] }) {
			continue // skip unreadable folders and mail already settled on its own page
		}
		if now.Sub(it.UpdatedAt) > Window {
			b.mailReadElsewhere(it, now)
			changed = append(changed, it)
			continue
		}
		asks = append(asks, OffPageAsk{ref: b.Ref(it), last: it.Last, mailbox: it.Mail.Mailbox, uids: slices.Clone(it.Mail.UIDs)})
	}
	sort.SliceStable(asks, func(i, j int) bool {
		ai, aj := b.d.asked[asks[i].ref.ID()], b.d.asked[asks[j].ref.ID()]
		if !ai.Equal(aj) {
			return ai.Before(aj)
		}
		return asks[i].ref.ID() < asks[j].ref.ID()
	})
	room := assistantwire.InboxMailFlagsMost
	kept := asks[:0]
	for _, ask := range asks {
		if len(ask.uids) > room {
			continue
		}
		room -= len(ask.uids)
		kept = append(kept, ask)
		b.d.asked[ask.ref.ID()] = now
	}
	return changed, kept
}

// recordMailReads updates visible notices under d.mu. Polls without mail preserve
// state; a complete mail round replaces it, clearing recovered or removed accounts.
// Older source managers omit Notice, so those rounds still use the legacy local grace counter.
func (d *Desk) recordMailReads(r assistantwire.InboxRound) bool {
	if _, there := r.Names["mail"]; r.MailReadError != "" || r.Mail == nil && (r.Names == nil || there) {
		return false
	}
	notices, failures := inboxview.MailReadNotices(r.Mail, d.mailErrs, d.mailFails, MailNoticeFailures)
	changed := !maps.Equal(notices, d.mailErrs)
	d.mailErrs, d.mailFails = notices, failures
	return changed
}

// Mail takes an account's latest pages.
func (d *Desk) Mail(a assistantwire.InboxMailAccount, msgs []assistantwire.InboxMailSummary, now time.Time) (changed []ledger.Ref) {
	d.collect(func(b *Pass) { changed = refsOf(b, b.ApplyMail(a, msgs, now)) })
	return changed
}

// OffPage is account a's open, unread mail that is on no page: what is past the window is read elsewhere at once, the
// rest is to be asked about.
func (d *Desk) OffPage(a assistantwire.InboxMailAccount, now time.Time) (changed []ledger.Ref, asks []OffPageAsk) {
	d.collect(func(b *Pass) {
		var items []*record.InboxItem
		items, asks = b.mailOffPage(a, now)
		changed = refsOf(b, items)
	})
	return changed, asks
}

// Mailbox and UIDs are what to ask about.
func (k OffPageAsk) Mailbox() string { return k.mailbox }
func (k OffPageAsk) UIDs() []uint32  { return k.uids }

// OffPageRead settles the asked items whose mail is all read or gone. state is by mailbox and mail whether it was read; a
// mailbox that could not be asked is missing, and a mail that is gone is missing in its mailbox.
func (d *Desk) OffPageRead(asks []OffPageAsk, state map[string]map[uint32]bool, now time.Time) (changed []ledger.Ref) {
	d.collect(func(b *Pass) {
		var items []*record.InboxItem
		for _, ask := range asks {
			m, ok := state[ask.mailbox]
			it := b.Of(ask.ref)
			// Asked about as it was: one that changed meanwhile (done by hand, new mail) is the next round's.
			if it == nil || !ok || b.Item(ask.ref.ID()) != it || !it.Open() || it.Read || it.Last != ask.last || !slices.Equal(it.Mail.UIDs, ask.uids) {
				continue
			}
			if slices.ContainsFunc(ask.uids, func(uid uint32) bool { seen, there := m[uid]; return there && !seen }) {
				continue // still unread in the mailbox: it stays until it is read, gone or past the window
			}
			b.mailReadElsewhere(it, now)
			items = append(items, it)
		}
		changed = refsOf(b, items)
	})
	return changed
}

// BodyAsk is a mail item whose newest message's text is still to be read.
type BodyAsk struct {
	ref           ledger.Ref
	uid           uint32
	mailbox, last string
}

func (k BodyAsk) Ref() ledger.Ref { return k.ref }
func (k BodyAsk) UID() uint32     { return k.uid }
func (k BodyAsk) Mailbox() string { return k.mailbox }

// Bodies are the open unread mail items of an account in the folders the round read whose newest text is not read yet,
// those the round started too.
func (d *Desk) Bodies(a assistantwire.InboxMailAccount) (asks []BodyAsk) {
	read := map[string]bool{}
	for f := range a.Mailboxes() {
		read[assistantwire.MailFolderKey(a.ID, f.Name)] = true
	}
	d.aside(func(b *Pass) {
		b.Each(func(it *record.InboxItem) {
			if it.Mail != nil && it.Mail.AccountID == a.ID && read[it.Mail.FolderKey()] && it.Open() && !it.Read && it.BodyOf != it.Last {
				if ask, ok := BodyOf(b.Ref(it), *it); ok {
					asks = append(asks, ask)
				}
			}
		})
	})
	return asks
}

// BodyOf asks for the newest message of a mail item; false for an item without mail.
func BodyOf(r ledger.Ref, it record.InboxItem) (BodyAsk, bool) {
	if it.Mail == nil || len(it.Mail.UIDs) == 0 {
		return BodyAsk{}, false
	}
	return BodyAsk{ref: r, uid: it.Mail.UIDs[len(it.Mail.UIDs)-1], mailbox: it.Mail.Mailbox, last: it.Last}, true
}

// BodyRead replaces the list's snippet with the newest message's text (HTML-only newsletters have nothing but CSS in their
// first bytes).
func (d *Desk) BodyRead(ask BodyAsk, a assistantwire.InboxMailAccount, m assistantwire.InboxMailMessage) {
	text := strings.TrimSpace(inboxview.MailPreviewText(m.Text))
	body := textfmt.Clip(text, 3000)
	truncated := body != text
	d.collect(func(b *Pass) {
		it := b.Of(ask.ref)
		if it == nil {
			return
		}
		b.RoundWrite(it)
		it.BodyOf = ask.last
		if text == "" {
			// Nothing replaces the context: it stays the mailbox's snippet, and whether that is the whole mail is not known.
			it.MailBodyTruncated = nil
			return
		}
		it.MailBodyTruncated = &truncated
		it.Preview = textfmt.Clip(textfmt.OneLine(text), 200)
		b.ReplaceContext(it, fmt.Sprintf("邮箱 %s 收到的未读邮件（共 %d 封，下面是最新一封）：\n发件人：%s <%s>\n收件人：%s\n抄送：%s\n时间：%s\n主题：%s\n\n%s", // i18n-ignore: text for a model
			a.Email, len(it.Mail.UIDs), m.From.Name, m.From.Email, inboxview.MailAddresses(m.To), inboxview.MailAddresses(m.Cc), m.Date, m.Subject, body))
	})
}

// KnowBaselines takes the stored baselines; what a round set before that is newer.
func (d *Desk) KnowBaselines(kept map[string]uint32) {
	d.mu.Lock()
	defer d.mu.Unlock()
	all := maps.Clone(kept)
	if all == nil {
		all = map[string]uint32{}
	}
	maps.Copy(all, d.baselines)
	d.baselines = all
}

// TakeBaselines are the baselines to store, when a round set one; BaselinesUnsaved has them taken again after the next
// round (until then a restart sets them again, a little later).
func (d *Desk) TakeBaselines() (map[string]uint32, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.dirty {
		return nil, false
	}
	d.dirty = false
	return maps.Clone(d.baselines), true
}

func (d *Desk) BaselinesUnsaved() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dirty = true
}

// MailGeneration is how often a folder was renumbered: a mail's number means nothing in another generation.
func (d *Desk) MailGeneration(folder string) uint32 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.baselines[folder+"#e"]
}
