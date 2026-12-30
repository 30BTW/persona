package kb

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"time"

	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// DayIdentity is archive metadata for a single coherent day read. It is internal
// matching evidence, not a claim that an unmarked message was written by the user.
type DayIdentity struct {
	Chat     *Chat
	Zone     *time.Location
	Messages map[int]MessageIdentity // source-file line number
}

type MessageIdentity struct {
	Ref        string
	At         time.Time
	Mine       bool
	AuthorType kbwire.SourceAuthorType
	Ambiguous  bool // indistinguishable lines or receipts must not use text fallback
}

// sourceArchivedAuthorType admits only source-reported author classes (human, bot, app).
// agent_on_behalf is reserved for the platform's own sent-as-user ledger and is never accepted from connectors.
func sourceArchivedAuthorType(t kbwire.SourceAuthorType) kbwire.SourceAuthorType {
	switch t {
	case kbwire.SourceAuthorHuman, kbwire.SourceAuthorBot, kbwire.SourceAuthorApp:
		return t
	default:
		return ""
	}
}

// DayWithIdentity reads a day and its receipt metadata under the archive locks.
// Legacy receipts only contain timestamps; those cannot establish a message ID.
func (e *Engine) DayWithIdentity(chatID, day string) (msgs []DayMessage, prev, next string, identity DayIdentity, err error) {
	if e.ArchiveHidden(KindChat, chatID) {
		return nil, "", "", DayIdentity{}, ErrNotFound
	}
	revision := memorypurge.Revision()
	defer func() {
		if revision != memorypurge.Revision() {
			msgs, prev, next, identity, err = nil, "", "", DayIdentity{}, memorypurge.ErrRevoked
		}
	}()
	s := e.Store
	s.lockArchive()
	defer s.unlockArchive()
	if err = s.pendingIngestLocked(chatID); err != nil {
		return
	}
	if _, err = s.settleChatLocked(chatID); err != nil {
		return
	}
	var c Chat
	var ok bool
	if ok, err = readJSON(s.entityPath(KindChat, chatID), &c); err != nil {
		return
	}
	if !ok {
		err = ErrNotFound
		return
	}
	zone := s.zoneLocked()
	raw, readErr := os.ReadFile(s.path(KindChat, chatID, "messages", zoneFile))
	if readErr != nil && !os.IsNotExist(readErr) {
		err = readErr
		return
	}
	if readErr == nil {
		if zone, err = loadZone(strings.TrimSpace(string(raw))); err != nil {
			return
		}
	}
	msgs, prev, next, err = e.readDayFiles(chatID, day)
	if err != nil {
		return
	}
	rv, err := s.receiptView(c.Source, c.SourceID, chatID)
	if err != nil {
		return
	}
	identity = DayIdentity{Chat: &c, Zone: zone, Messages: applyDayReceiptView(msgs, day, zone, rv)}
	return
}

// ClearUnreconciledOwnerHuman clears author_type="human" on owner-account messages (Mine=true)
// when the platform sent-as-user ledger is unavailable, so callers cannot mistake an unreconciled
// agent_on_behalf message for a verified human message. Non-owner human, bot, and app records stay intact.
func ClearUnreconciledOwnerHuman(msgs []DayMessage, identity DayIdentity) {
	for i := range msgs {
		if msgs[i].AuthorType != kbwire.SourceAuthorHuman {
			continue
		}
		if id, ok := identity.Messages[msgs[i].N]; ok && id.Mine {
			msgs[i].AuthorType = ""
		}
	}
}

// applyDayReceiptView attaches uniquely matched receipt identities and verified author_type values onto msgs.
// Ambiguous lines or receipts stay unmarked and never guess from message text.
func applyDayReceiptView(msgs []DayMessage, day string, zone *time.Location, rv receiptView) map[int]MessageIdentity {
	matched := map[int]MessageIdentity{}
	// The time remains separate from the body hash so re-zoning needs no receipt rewrite.
	byLine := map[string][]int{}
	indexByN := make(map[int]int, len(msgs))
	for i, m := range msgs {
		indexByN[m.N] = i
		if len(m.Text) < 6 || m.Text[5] != ' ' {
			continue
		}
		key := m.Text[:6] + receiptBodyHash(m.Text[6:])
		byLine[key] = append(byLine[key], m.N)
	}
	byReceipt := map[string][]MessageIdentity{}
	rv.eachLine(func(ref string, at time.Time, line messageReceiptLine) {
		if line.Hash == "" || at.In(zone).Format("2006-01-02") != day {
			return
		}
		key := at.In(zone).Format("15:04 ") + line.Hash
		byReceipt[key] = append(byReceipt[key], MessageIdentity{
			Ref:        ref,
			At:         at,
			Mine:       line.Mine,
			AuthorType: sourceArchivedAuthorType(line.AuthorType),
		})
	})
	for key, ns := range byLine {
		refs := byReceipt[key]
		if len(ns) > 1 || len(refs) > 1 {
			for _, n := range ns {
				matched[n] = MessageIdentity{Ambiguous: true}
			}
		} else if len(refs) == 1 {
			matched[ns[0]] = refs[0]
			if idx, ok := indexByN[ns[0]]; ok && refs[0].AuthorType != "" {
				msgs[idx].AuthorType = refs[0].AuthorType
			}
		}
	}
	return matched
}

func receiptBodyHash(body string) string {
	h := sha256.Sum256([]byte(body))
	return hex.EncodeToString(h[:])
}

func receiptLineHash(l Line) string {
	// Use the day reader's rendering, including its continuation-line whitespace.
	ms := messages(l.Format(time.UTC))
	return receiptBodyHash(ms[0].text[6:])
}
