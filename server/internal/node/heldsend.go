package node

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/screen"
)

// A message the node sent through an outside Claude's peer inbox that the session did not take in time (held for
// approval at the computer, or dropped) is kept here a while, with who the manager said wrote it (#25941). When the
// session's screen then shows Claude Code's held-message dialog, a screen card's read (session.screen with dialog)
// gets the one the dialog shows: the card names its sender and shows all of it, where the dialog shows a few rows. A
// message is the one shown only when its first words are in the dialog's message rows; anything less certain gives
// nothing, so a card never shows one message's text for another (the owner decides on what it shows).
const (
	heldSendKeep = 24 * time.Hour // Claude Code holds a message until it is answered, or the session ends
	heldSendMost = 16             // per session; the oldest goes first
)

// heldSendLog is the messages kept, by session. The zero value is empty and ready.
type heldSendLog struct {
	mu   sync.Mutex
	sent map[string][]heldSend
}

type heldSend struct {
	send dialogwire.HeldSend
	at   time.Time
}

// add keeps text, sent to session id for the sender from (zero when the manager named none), at now.
func (l *heldSendLog) add(id, text string, from dialogwire.HeldSend, now time.Time) {
	if id == "" || strings.TrimSpace(text) == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sent == nil {
		l.sent = map[string][]heldSend{}
	}
	from.Text = text
	kept := slices.DeleteFunc(l.sent[id], func(h heldSend) bool { return now.Sub(h.at) > heldSendKeep })
	kept = append(kept, heldSend{send: from, at: now})
	if len(kept) > heldSendMost {
		kept = kept[len(kept)-heldSendMost:]
	}
	l.sent[id] = kept
}

// on is the kept message to session id that the held-message dialog at the bottom of plain shows: the newest whose
// first words (peerNeedle) are in the dialog's message rows, white space aside. ok false when the screen shows no such
// dialog, or no kept message is certainly the one shown.
func (l *heldSendLog) on(id, plain string) (dialogwire.HeldSend, bool) {
	l.mu.Lock()
	kept := slices.Clone(l.sent[id])
	l.mu.Unlock()
	if len(kept) == 0 {
		return dialogwire.HeldSend{}, false
	}
	d := screen.ParseDialog(plain)
	if d == nil || d.Held == nil {
		return dialogwire.HeldSend{}, false
	}
	shown := strings.Join(strings.Fields(d.Detail), "")
	for i := len(kept) - 1; i >= 0; i-- {
		needle := strings.Join(strings.Fields(peerNeedle(kept[i].send.Text)), "")
		if needle != "" && strings.Contains(shown, needle) && time.Since(kept[i].at) <= heldSendKeep {
			return kept[i].send, true
		}
	}
	return dialogwire.HeldSend{}, false
}
