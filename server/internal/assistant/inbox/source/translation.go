package source

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxtranslate"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Untranslated is a mail without a current translation into one language: a copy of its item, so that the item can be
// checked again before and after a model is asked.
type Untranslated struct {
	it     record.InboxItem
	target string
}

func (u Untranslated) ItemID() string { return u.it.ID }
func (u Untranslated) Target() string { return u.target }

// Mail is the item's latest mail.
func (u Untranslated) Mail() assistantwire.InboxMailRef {
	m := u.it.Mail
	return assistantwire.InboxMailRef{AccountID: m.AccountID, UID: m.UIDs[len(m.UIDs)-1], Mailbox: m.Mailbox}
}

// sameMail reports whether the item still shows the same mail, and may be read.
func (u Untranslated) sameMail(it *record.InboxItem) bool {
	was := &u.it
	return it != nil && it.Open() && !it.VisibilityExcluded && it.Source == was.Source && it.Last == was.Last && it.BodyOf == was.Last && it.UpdatedAt.Equal(was.UpdatedAt) &&
		it.Mail != nil && it.Mail.AccountID == was.Mail.AccountID && it.Mail.Mailbox == was.Mail.Mailbox && it.Mail.Generation == was.Mail.Generation &&
		len(it.Mail.UIDs) > 0 && it.Mail.UIDs[len(it.Mail.UIDs)-1] == was.Mail.UIDs[len(was.Mail.UIDs)-1]
}

// Untranslated are the open mails without a translation by the model fingerprint names into each of targets, newest
// first.
func (d *Desk) Untranslated(targets []string, fingerprint string) []Untranslated {
	var out []Untranslated
	d.aside(func(b *Pass) {
		b.Kept(func(it *record.InboxItem) {
			if it.Mail == nil || len(it.Mail.UIDs) == 0 {
				return
			}
			for _, t := range targets {
				if inboxtranslate.MailPassCandidate(true, it.Open(), len(it.Mail.UIDs), it.BodyOf == it.Last,
					it.Translations[t], it.Last, fingerprint, it.Title+"\n"+it.Preview, t) {
					out = append(out, Untranslated{it: inboxread.Clone(*it), target: t})
				}
			}
		})
	})
	slices.SortFunc(out, func(x, y Untranslated) int { return y.it.UpdatedAt.Compare(x.it.UpdatedAt) })
	return out
}

// StillShows reports whether the item still shows the mail, and may be read.
func (d *Desk) StillShows(u Untranslated) (still bool) {
	d.aside(func(b *Pass) { still = u.sameMail(b.Item(u.it.ID)) })
	return still
}

// Translated keeps t, with its preview, on the item while it still shows the mail; the caller saves the write. It
// returns nil when the item moved on.
func (d *Desk) Translated(u Untranslated, t inboxtranslate.MailTranslation, preview string) (w *ledger.Write) {
	d.aside(func(b *Pass) {
		it := b.Item(u.it.ID)
		if !u.sameMail(it) {
			return
		}
		w = ledger.BeginWrite(it)
		if it.Translations == nil {
			it.Translations = map[string]*assistantwire.InboxTranslation{}
		}
		it.Translations[u.target] = &assistantwire.InboxTranslation{Subject: t.Subject, Preview: preview, Text: t.Text,
			Clipped: t.Clipped, Of: it.Last, ModelFingerprint: t.ModelFingerprint}
		b.Settle(w)
	})
	return w
}

// Translation is what an item keeps for the mail, made by the model fingerprint names ("": any).
func (d *Desk) Translation(ref assistantwire.InboxMailRef, target, fingerprint string) (out inboxtranslate.MailTranslation, ok bool) {
	d.aside(func(b *Pass) {
		b.Kept(func(it *record.InboxItem) {
			m := it.Mail
			if t := it.Translations[target]; !ok && m != nil && m.FolderKey() == assistantwire.MailFolderKey(ref.AccountID, ref.Mailbox) && len(m.UIDs) > 0 &&
				m.UIDs[len(m.UIDs)-1] == ref.UID && t != nil && t.Of == it.Last && t.Text != "" && (fingerprint == "" || t.ModelFingerprint == fingerprint) {
				out, ok = inboxtranslate.MailTranslation{Subject: t.Subject, Text: t.Text, Clipped: t.Clipped, ModelFingerprint: t.ModelFingerprint}, true
			}
		})
	})
	return out, ok
}
