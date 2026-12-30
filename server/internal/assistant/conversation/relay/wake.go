package relay

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Waking is one sender's quiet messages for a receiver whose time to wake it has come: the feature that keeps them says
// which are due and what they become, and the limits of the sender say whether it may wake the receiver now.
type Waking[M any] interface {
	// Due splits quiet into the messages due now and the rest; next is when the first of the rest is due, zero for never.
	Due(quiet []M) (due, rest []M, next time.Time)
	// Message is due as one message. The same messages always become one with the same ID.
	Message(due []M) M
	// TakeSlot takes the sender's place among those it may wake now. Without one, next is when there is.
	TakeSlot() (next time.Time, ok bool)
	ReturnSlot()
	// Admit counts msg against the sender's limits, and returns it as it goes into the queue. Withdraw undoes that.
	Admit(msg M) (M, error)
	Withdraw()
	// Refused is quiet after the relay refused its wake for good, and those of them that changed.
	Refused(quiet []M, why error) (kept, changed []M)
}

// Woken is what a timed wake came to. The zero Woken had nothing to do, and nothing is left to wake for.
type Woken struct {
	moved   bool
	again   time.Time
	behind  bool
	next    time.Time
	refused error
}

// Moved reports whether the messages are in the receiver's queue.
func (w Woken) Moved() bool { return w.moved }

// Again is when to try this wake again, and whether it then goes behind the sender's other wakes; ok is false when it is
// settled.
func (w Woken) Again() (at time.Time, behind, ok bool) { return w.again, w.behind, !w.again.IsZero() }

// Next is when messages that stay kept are due, zero for never.
func (w Woken) Next() time.Time { return w.next }

// Refused is why the relay will never let these messages wake the receiver, nil when it did not refuse. They stay kept.
func (w Woken) Refused() error { return w.refused }

// Wake moves the quiet messages of w that are due at now into the receiver's queue, as one message.
func (r Receiver[M]) Wake(ctx context.Context, w Waking[M], now time.Time) Woken {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.book.Load(ctx) {
		return Woken{again: now.Add(retryAfter)}
	}
	r.book.DropExpired()
	return wake(r.book, w, now)
}

func wake[M any](b Book[M], w Waking[M], now time.Time) Woken {
	queue, quiet := queueOf(b), b.Quiet()
	due, rest, next := w.Due(quiet)
	if len(due) == 0 {
		return Woken{next: next}
	}
	if b.Busy() {
		return Woken{again: now.Add(busyDelay)}
	}
	msg := w.Message(due)
	if holds(b, msg) { // a wake before this one stopped between its two saves
		return finish(b, due, rest, next, now)
	}
	if slot, ok := w.TakeSlot(); !ok {
		return Woken{again: slot, behind: true}
	}
	admitted, err := w.Admit(msg)
	if err != nil {
		w.ReturnSlot()
		if errors.As(err, new(backlogFull)) {
			return Woken{again: now.Add(retryAfter)}
		}
		refuse(b, w, quiet, err)
		return Woken{refused: err}
	}
	setQueue(b, append(slices.Clone(queue), admitted))
	if !b.OwnRows() {
		b.SetQuiet(rest)
	}
	if b.Save() != nil {
		setQueue(b, queue)
		b.SetQuiet(quiet)
		w.Withdraw()
		w.ReturnSlot()
		b.Reload()
		return Woken{again: now.Add(retryAfter)}
	}
	if b.OwnRows() {
		return finish(b, due, rest, next, now)
	}
	return Woken{moved: true, next: next}
}

// finish takes due, which the saved queue holds, away from the quiet messages.
func finish[M any](b Book[M], due, rest []M, next, now time.Time) Woken {
	quiet := b.Quiet()
	b.SetQuiet(rest)
	if b.OwnRows() {
		if !b.DeleteRows(due) {
			b.Reload()
		}
	} else if b.Save() != nil {
		b.SetQuiet(quiet)
		b.Reload()
		return Woken{again: now.Add(retryAfter)}
	}
	return Woken{moved: true, next: next}
}

// refuse keeps the messages the relay will not let wake the receiver.
func refuse[M any](b Book[M], w Waking[M], quiet []M, why error) {
	kept, changed := w.Refused(quiet, why)
	b.SetQuiet(kept)
	if b.OwnRows() && !b.UpdateRows(changed) {
		b.Reload()
	}
	if b.Save() != nil {
		b.Reload()
	}
}

// backlogFull is the refusal of a sender with too many messages already waiting for the rate: later there is room.
type backlogFull struct{ waiting, most int }

func (e backlogFull) Error() string {
	return fmt.Sprintf("not sent: %d messages to that conversation already wait for the rate (at most %d). Wait for them to go in, or put what you have together in one message", e.waiting, e.most)
}

// BacklogFull is the error for a sender with waiting messages of at most most.
func BacklogFull(waiting, most int) error { return backlogFull{waiting: waiting, most: most} }
