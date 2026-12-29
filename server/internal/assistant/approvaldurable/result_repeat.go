package approvaldurable

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A result whose send may have gone in is looked for in the conversation. When it is not found it is sent once more,
// under the same once_id and worded by RepeatedResultText, and after a second send in doubt it is not sent again: it
// leaves the queue and the owner is told (UnconfirmedNotice). The owner's own words are only looked for (package
// undelivered), since the owner has Retry and Delete there. A result has neither, and one that the computer never got
// would be lost (#44214).

// ErrResultUnconfirmed ends the delivery of a result that was sent twice with neither send confirmed.
var ErrResultUnconfirmed = errors.New("the approval result was sent twice and neither send could be confirmed")

// SentTwice reports whether a queued result already had its second send, from the marks saved before each send:
// doubtedAt is the start of the first one, set when the second begins.
func SentTwice(triedAt, doubtedAt time.Time) bool {
	return !doubtedAt.IsZero() && doubtedAt.Before(triedAt)
}

const repeatedResultNote = " This may be a second copy: an earlier delivery of this result could not be confirmed. Do not act on it twice."

// RepeatedResultText words approval id's result for a send after one that may have gone in. An instruction to retry a
// call (continuation) becomes a notice without one: the receiver may be about to follow the first copy, and a standing
// rule could allow the second retry too. Any other text only reports, so it stays, with a note. Repeating it is safe.
func RepeatedResultText(id, text string, continuation bool) string {
	if continuation {
		return fmt.Sprintf("Approval %s is approved and is no longer pending. An earlier message about it may already have reached you; its delivery could not be confirmed. This message does not ask you to run the call. Check whether the exact call already ran. If it did, do nothing more. If it did not, tell the owner and let them decide.", id)
	}
	return strings.TrimSuffix(text, repeatedResultNote) + repeatedResultNote
}

// UnconfirmedNotice tells the owner that conversation conv, named name, may not have received approval id's result, which is
// not sent again.
func UnconfirmedNotice(lang i18n.Lang, machine, conv, name, id string) assistantwire.Notification {
	return notice("unconfirmed", machine, conv, id, i18n.T(lang, "assistant-conversations.approval_unconfirmed_title"),
		i18n.T(lang, "assistant-conversations.approval_unconfirmed", i18n.Args{"conversation": name}))
}

// UnreadableNotice tells the owner that nobody can read whether approval id's result reached conversation conv, and that it is
// still looked for. Its id and key are its own: UnconfirmedNotice may follow, and is no repeat of it.
func UnreadableNotice(lang i18n.Lang, machine, conv, name, id string) assistantwire.Notification {
	return notice("unreadable", machine, conv, id, i18n.T(lang, "assistant-conversations.approval_unreadable_title"),
		i18n.T(lang, "assistant-conversations.approval_unreadable", i18n.Args{"conversation": name}))
}

func notice(what, machine, conv, id, title, body string) assistantwire.Notification {
	sum := sha256.Sum256([]byte(conv + "\x00" + id))
	return assistantwire.Notification{
		ID:         "approval_" + what + "_" + hex.EncodeToString(sum[:8]),
		DeviceID:   machine,
		SessionID:  conv,
		RelatedKey: "approval." + what + "." + id,
		Level:      assistantwire.LevelP1,
		Title:      title,
		Body:       body,
	}
}
