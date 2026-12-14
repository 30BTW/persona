package inboxreconcile

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NewestUID is the folder's read-on-arrival baseline, zero for an empty page.
func NewestUID(msgs []assistantwire.InboxMailSummary) uint32 {
	var newest uint32
	for _, m := range msgs {
		newest = max(newest, m.UID)
	}
	return newest
}

// An IMAP UID identifies a message only within its generation. Persist the
// identities of all messages admitted to a thread, including ones no longer
// on its current page. Message-ID is preferred, with a content fingerprint
// for mail lacking one. Never use a bare UID across generations.
func mailReceipt(m assistantwire.InboxMailSummary) string {
	if m.MessageID != "" {
		return "id:" + m.MessageID
	}
	return fmt.Sprintf("hash:%x", sha256.Sum256([]byte(m.From.Email+"\x00"+m.Date+"\x00"+m.Subject+"\x00"+m.Snippet)))
}

// IndexMail includes the last Message-ID of items stored before receipts.
func IndexMail(index map[string]bool, receipts []string, legacy string) {
	if legacy != "" {
		index["id:"+legacy] = true
	}
	for _, key := range receipts {
		index[key] = true
	}
}

// RememberMail replaces the current UID targets while retaining stable
// identities from every page that has contributed to the thread.
func RememberMail(receipts []string, legacy string, msgs []assistantwire.InboxMailSummary) ([]uint32, []string) {
	uids := make([]uint32, len(msgs))
	keys := make(map[string]bool)
	IndexMail(keys, receipts, legacy)
	for i, m := range msgs {
		uids[i] = m.UID
		keys[mailReceipt(m)] = true
	}
	return uids, slices.Sorted(maps.Keys(keys))
}

// WithoutMailReplays keeps the source page intact for the other readers.
func WithoutMailReplays(msgs []assistantwire.InboxMailSummary, previous map[string]bool) []assistantwire.InboxMailSummary {
	if len(previous) == 0 {
		return msgs
	}
	return slices.DeleteFunc(slices.Clone(msgs), func(m assistantwire.InboxMailSummary) bool { return previous[mailReceipt(m)] })
}
