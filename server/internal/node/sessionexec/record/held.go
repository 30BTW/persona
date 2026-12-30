//persona:layer library
package record

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The messages a rewind took back, as a conversation's record lists them. Every function leaves the list it is given
// as it is and returns the one to store, so a copy of the record read earlier never changes.

// heldGiveUp is how long a message that keeps failing holds up the ones behind it, from its first try on.
const heldGiveUp = 5 * time.Minute

// HeldDeadline is until when m may be sent, once a try has failed.
func HeldDeadline(m assistantwire.RewindHeld) time.Time {
	return time.Unix(m.FailedAt, 0).Add(heldGiveUp)
}

// Hold puts more behind the messages that still wait, each under an id of its own: a UUID, since Claude Code takes the
// message in under it.
func Hold(held, more []assistantwire.RewindHeld, newID func() string) []assistantwire.RewindHeld {
	held = slices.Clone(held)
	for _, m := range more {
		m.ID = assistantwire.RewindHeldID(newID())
		held = append(held, m)
	}
	return held
}

// NameHeld gives an id to every message from before they had one. It says whether there was any.
func NameHeld(held []assistantwire.RewindHeld, newID func() string) (_ []assistantwire.RewindHeld, named bool) {
	for i := range held {
		if held[i].ID != "" {
			continue
		}
		if !named {
			held, named = slices.Clone(held), true
		}
		held[i].ID = assistantwire.RewindHeldID(newID())
	}
	return held, named
}

// NextHeld is the first message still to be sent.
func NextHeld(held []assistantwire.RewindHeld) (m assistantwire.RewindHeld, ok bool) {
	if i := slices.IndexFunc(held, func(m assistantwire.RewindHeld) bool { return m.Refused == "" }); i >= 0 {
		return held[i], true
	}
	return m, false
}

// HasHeld says whether message id is held.
func HasHeld(held []assistantwire.RewindHeld, id assistantwire.RewindHeldID) bool {
	return indexHeld(held, id) >= 0
}

// RefusedHeld is every message that is given up.
func RefusedHeld(held []assistantwire.RewindHeld) []assistantwire.RewindHeld {
	return slices.DeleteFunc(slices.Clone(held), func(m assistantwire.RewindHeld) bool { return m.Refused == "" })
}

// DropHeld forgets message id, none for "". It says whether the message was held.
func DropHeld(held []assistantwire.RewindHeld, id assistantwire.RewindHeldID) ([]assistantwire.RewindHeld, bool) {
	i := indexHeld(held, id)
	if id == "" || i < 0 {
		return held, false
	}
	return slices.Concat(held[:i], held[i+1:]), true
}

// FailHeld notes at now that a try of message id, begun at started, failed for reason, and says whether the message is
// given up: it was the last one (final), or its time is up. The first failure and when that was are kept for a node
// that has only them to go by.
func FailHeld(held []assistantwire.RewindHeld, id assistantwire.RewindHeldID, started, now time.Time, reason string, final bool) (_ []assistantwire.RewindHeld, changed, over bool) {
	i := indexHeld(held, id)
	if i < 0 {
		return held, false, false
	}
	m := held[i]
	if m.FailedAt == 0 {
		m.FailedAt, m.Failure, changed = started.Unix(), reason, true
	}
	if over = final || !now.Before(HeldDeadline(m)); over {
		if !final {
			reason = m.Failure // the last try may only say that there was no time left
		}
		m.Refused, changed = cmp.Or(reason, "refused"), true
	}
	if changed {
		held = slices.Clone(held)
		held[i] = m
	}
	return held, changed, over
}

func indexHeld(held []assistantwire.RewindHeld, id assistantwire.RewindHeldID) int {
	return slices.IndexFunc(held, func(m assistantwire.RewindHeld) bool { return m.ID == id })
}

// SettleCuts is what a conversation's earlier rewinds left out once the pending one is over: a message went in after
// it, or another rewind replaces it. A transcript that starts anew (reset) has none of them.
func SettleCuts(cuts []assistantwire.RewindCut, pending *assistantwire.RewindCut, reset bool) []assistantwire.RewindCut {
	switch {
	case reset:
		return nil
	case pending != nil && pending.Keep:
		return append(slices.Clone(cuts), *pending)
	}
	return cuts
}
