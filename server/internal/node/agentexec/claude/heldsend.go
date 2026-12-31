package claude

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/screen"
)

// A message the node sent through an outside Claude's peer inbox that the session did not take in time (held for
// approval at the computer, or dropped) is kept here a while, with who the manager said wrote it (#25941). When the
// session's screen then shows Claude Code's held-message dialog, a screen card's read (session.screen with dialog)
// gets the one the dialog shows: the card names its sender and shows all of it, where the dialog shows a few rows. A
// message is the one shown only when its first words are in the dialog's message rows; anything less certain gives
// nothing, so a card never shows one message's text for another (the owner decides on what it shows).
//
// For a Claude session Persona cannot read a terminal pane from (the desktop app, an IDE extension, #25972) there is
// no screen dialog to match against: the session.screen handler's empty/offline fallback returns the newest record as
// a keyless read-only held payload, and the assistant projects it as the same HeldMessageCard in its no-action form.
// The card ends with the session's blocked state (the held dialog closes when the owner delivers or denies on the
// computer), exactly as every screen card does.
const (
	heldSendKeep = 24 * time.Hour // Claude Code holds a message until it is answered, or the session ends
	heldSendMost = 16             // per session; the oldest goes first
)

// HeldSends is the messages kept, by session. The zero value is empty and ready.
type HeldSends struct {
	mu    sync.Mutex
	sent  map[string][]heldSend
	scans heldScanCache
}

type heldSend struct {
	send   dialogwire.HeldSend
	cause  dialogwire.HeldCause // why Claude Code held it, read from its transcript notice (#25972)
	held   bool                 // the Persona-signed "Held peer message" notice was seen at send time
	armed  bool                 // the newest record's Held-message dialog was observed open (status waiting)
	at     time.Time
	offset int64 // transcript size just before the send; take evidence is read past it (#26490)
}

// cardRev is the stable revision of this kept occurrence for the read-only card's id: the same record polled on
// repeated screen reads keeps one card, a newer held message is a new occurrence. There is no screen-dialog hash for
// a session with no readable pane, so the record's text and send time name it; the "ro" prefix keeps it out of the
// screen-revision namespace (the hub builds the card id as scr_<machine>_<session>_<rev>).
func (h heldSend) cardRev() string {
	sum := sha256.Sum256([]byte(h.send.Text + "\x00" + h.at.UTC().Format(time.RFC3339Nano)))
	return "ro" + hex.EncodeToString(sum[:])[:14]
}

// Add keeps text, sent to session id for the sender from (zero when the manager named none), the hold cause the
// session's held notice names ("" when its wording names no reason), whether that Persona-signed notice was seen at
// send time (the evidence for the pane-less read-only card), the send time and the transcript offset before the
// send (used by reconcile to detect the later take line).
func (l *HeldSends) Add(id, text string, from dialogwire.HeldSend, cause dialogwire.HeldCause, held bool, now time.Time, offset int64) {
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
	kept = append(kept, heldSend{send: from, cause: cause, held: held, at: now, offset: offset})
	if len(kept) > heldSendMost {
		kept = kept[len(kept)-heldSendMost:]
	}
	l.sent[id] = kept
}

// latest returns the newest still-live kept record for session id, without matching a screen dialog. It feeds the
// read-only held card for pane-less sessions (#25972): the node knows the message it sent and that the session
// held it (peerHeldSeen), even though no screen read exposes the Held-message dialog. ok false when the session has
// no live kept message.
func (l *HeldSends) latest(id string, now time.Time) (heldSend, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var best *heldSend
	for i := range l.sent[id] {
		h := &l.sent[id][i]
		if now.Sub(h.at) > heldSendKeep {
			continue
		}
		if best == nil || h.at.After(best.at) {
			best = h
		}
	}
	if best == nil {
		return heldSend{}, false
	}
	return *best, true
}

// Card is the newest live message session id holds, as its read-only card shows it, and the card's revision. ok false
// when there is none, or its hold notice never appeared.
func (l *HeldSends) Card(id string, now time.Time) (card dialogwire.Held, rev string, ok bool) {
	h, ok := l.latest(id, now)
	if !ok || !h.held {
		return dialogwire.Held{}, "", false
	}
	return dialogwire.Held{Cause: h.cause, HeldSend: h.send}, h.cardRev(), true
}

// HasRecords reports whether the session has any kept held records (the cheap guard for the per-list reconcile
// call, which otherwise resolves the transcript path).
func (l *HeldSends) HasRecords(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.sent[id]) > 0
}

// recordKeys returns the occurrence identity keys of the session's current records (for pruning the transcript
// scan cache to live records).
func (l *HeldSends) recordKeys(id string) map[string]bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]bool, len(l.sent[id]))
	for _, h := range l.sent[id] {
		out[heldRecordKey(h)] = true
	}
	return out
}

// HasConfirmed reports whether session id has a live kept send whose Persona-signed "Held peer message" notice was
// seen at send time. It is the evidence that the pane-less read-only held card (#25972) exists, so the session row
// advertises the card-settling capability the clients' answer gates require (the card's only action is hand-back;
// Deliver/Deny stay on the computer).
func (l *HeldSends) HasConfirmed(id string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.sent[id] {
		h := &l.sent[id][i]
		if now.Sub(h.at) <= heldSendKeep && h.held {
			return true
		}
	}
	return false
}

// Reconcile prunes stale read-only held records for one Claude session before the session.screen fallback
// projects them and before the session list grants the card-settling capability (#26490, ARK P2 on #26464;
// the #26506 ARK P2 follow-up fixes the expiry race and the per-second transcript scan I/O).
//
// Two independent lifetime signals:
//   - transcript take: a record whose first words now appear in a queue-operation / peer-origin line past the send
//     offset means Claude delivered the message (the same evidence the send confirmation uses). This is evaluated
//     even while the current status is "waiting" on an unrelated dialog, which is exactly the ARK stale-card
//     scenario (the old hold was answered, the session later blocks again). Verdicts are memoized on the
//     transcript file identity (mtime+size) so the once-per-second list rebuild only stats unchanged files;
//   - the Held-message dialog episode: the session file status "waiting" means a dialog has the keyboard and arms
//     the newest projected record; a later busy/idle/shell status after that arm means the owner answered the hold
//     on the computer (Deliver starts the turn; Deny/expire closes the modal without a transcript take line).
//
// path is the session's transcript and status its live outside process's; an empty status gives no episode evidence.
func (l *HeldSends) Reconcile(id, path, status string, now time.Time) {
	l.reconcile(id, now, func(h heldSend) bool { return l.scans.taken(path, id, h) }, HeldEpisodeFromStatus(status))
	// Drop scan-cache entries for records the reconcile just removed (taken, episode-ended or expired).
	l.scans.prune(id, l.recordKeys(id))
}

// reconcile prunes stale records for one session before a projection or the session list uses the log (#26490).
//
// take reports whether a record's message is already taken in the transcript (the caller binds peer.Seen to the
// record's offset and needle); a nil take predicate skips transcript evidence. episode carries the current Claude
// process status. Only the newest live record is the projected card, so the episode latch arms/drops exactly that
// occurrence; older records keep their own state and are evaluated when they become newest. Filesystem evidence is
// evaluated outside the log lock; drops are matched by record identity so a concurrent add cannot shift indices.
func (l *HeldSends) reconcile(id string, now time.Time, take func(heldSend) bool, episode HeldEpisode) {
	l.mu.Lock()
	snapshot := slices.Clone(l.sent[id])
	l.mu.Unlock()
	if len(snapshot) == 0 {
		return
	}
	type liveRec struct {
		idx int
		h   heldSend
	}
	var live []liveRec
	bestSnap := -1
	for i, h := range snapshot {
		if now.Sub(h.at) > heldSendKeep {
			continue
		}
		live = append(live, liveRec{i, h})
		if bestSnap < 0 || h.at.After(snapshot[bestSnap].at) {
			bestSnap = i
		}
	}
	if len(live) == 0 {
		// Every record in the snapshot is past the keep window. Prune the CURRENT slice under the lock instead of
		// replacing it with nil: a concurrent add() may have appended a fresh record after the snapshot was taken
		// (list rebuilds and sends run on separate goroutines), and an unconditional clear would delete it and its
		// card/capability around the 24h expiry (#26506 ARK P2).
		l.mu.Lock()
		l.sent[id] = slices.DeleteFunc(l.sent[id], func(h heldSend) bool { return now.Sub(h.at) > heldSendKeep })
		l.mu.Unlock()
		return
	}
	taken := map[string]bool{}
	if take != nil {
		for _, c := range live {
			if take(c.h) {
				taken[heldRecordKey(c.h)] = true
			}
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	current := l.sent[id]
	if len(taken) > 0 {
		next := make([]heldSend, 0, len(current))
		for _, h := range current {
			if taken[heldRecordKey(h)] {
				continue
			}
			next = append(next, h)
		}
		l.sent[id] = next
		current = next
	}
	best := -1
	for i := range current {
		if now.Sub(current[i].at) <= heldSendKeep && (best < 0 || current[i].at.After(current[best].at)) {
			best = i
		}
	}
	if best < 0 {
		return
	}
	switch {
	case episode.Waiting():
		current[best].armed = true
	case current[best].armed && episode.Terminal():
		// The Held-message dialog this record's card represents has ended (Deliver started a turn, or Deny/expire
		// closed the modal): the stale occurrence must not be projected on a later unrelated block.
		l.sent[id] = append(append([]heldSend{}, current[:best]...), current[best+1:]...)
	}
}

// heldRecordKey identifies a record across the lock boundary (send text + send time are the occurrence identity
// cardRev also uses).
func heldRecordKey(h heldSend) string {
	return h.at.UTC().Format(time.RFC3339Nano) + "\x00" + h.send.Text
}

// On is the kept message to session id that the held-message dialog at the bottom of plain shows: the newest whose
// first words (peerNeedle) are in the dialog's message rows, white space aside. ok false when the screen shows no such
// dialog, or no kept message is certainly the one shown.
func (l *HeldSends) On(id, plain string) (dialogwire.HeldSend, bool) {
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
		needle := strings.Join(strings.Fields(peer.Needle(kept[i].send.Text)), "")
		if needle != "" && strings.Contains(shown, needle) && time.Since(kept[i].at) <= heldSendKeep {
			return kept[i].send, true
		}
	}
	return dialogwire.HeldSend{}, false
}

// heldScanCache memoizes the offset-scoped transcript take verdict for a kept held record (#26506 ARK P2).
//
// The once-per-second session-list rebuild reconciles every pane-less Claude with a kept record;
// without a cache each live record ran peer.Seen, which opens the transcript and reads from the record's send offset
// to EOF. Long-lived unconfirmed (held=false) records stay for 24h while the active transcript keeps growing, so
// that became repeated, ever-larger suffix scans (up to heldSendMost=16 per rebuild). The verdict is bound to the
// transcript file's identity (modtime + size): an unchanged file reuses the cached verdict (only a stat), and any
// append/rotation changes the identity and triggers a fresh scan. Entries are pruned with the log's live record
// keys after each reconcile so the cache cannot grow beyond the kept records.
type heldScanCache struct {
	mu sync.Mutex
	m  map[string]heldScanEntry
}

type heldScanEntry struct {
	modTime time.Time
	size    int64
	taken   bool
}

func (c *heldScanCache) get(key string, modTime time.Time, size int64) (bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || !e.modTime.Equal(modTime) || e.size != size {
		return false, false
	}
	return e.taken, true
}

func (c *heldScanCache) put(key string, modTime time.Time, size int64, taken bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]heldScanEntry{}
	}
	c.m[key] = heldScanEntry{modTime: modTime, size: size, taken: taken}
}

// prune drops cache entries whose record occurrence is no longer in the log for session id.
func (c *heldScanCache) prune(id string, liveKeys map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.m {
		// Keys are "<sessionID>\x00<recordKey>".
		if len(key) > len(id)+1 && key[:len(id)] == id && key[len(id)] == 0 {
			recordKey := key[len(id)+1:]
			if !liveKeys[recordKey] {
				delete(c.m, key)
			}
		}
	}
}

// taken reports whether the record's message is already taken in its session transcript, memoized on
// the transcript file identity. A stat/open failure falls through to the direct peer.Seen result (which itself
// returns false on unreadable files) rather than caching an uncertain verdict.
func (c *heldScanCache) taken(path, sessionID string, h heldSend) bool {
	if path == "" {
		return false
	}
	offset := h.offset
	if offset <= 0 {
		offset = 0 // records created by older code/tests without an offset: whole-file needle match
	}
	key := sessionID + "\x00" + heldRecordKey(h)
	if st, err := os.Stat(path); err == nil {
		if taken, ok := c.get(key, st.ModTime(), st.Size()); ok {
			return taken
		}
		taken := peer.Seen(path, offset, peer.Needle(h.send.Text))
		c.put(key, st.ModTime(), st.Size(), taken)
		return taken
	}
	return peer.Seen(path, offset, peer.Needle(h.send.Text))
}
