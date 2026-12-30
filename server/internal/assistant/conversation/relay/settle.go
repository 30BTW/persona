package relay

import (
	"context"
	"slices"
	"time"
)

// Outcome is what came of one try, as its sender knows it. The zero Outcome of a message is that it was not sent, and stays.
type Outcome[M any] struct {
	was, now                                     M
	accepted, arrived, leaves, refused, untried  bool
	failed, originRefused, projected, refusesNow bool
	letOthers, makesWay, workSeen, goneOnce      bool
	told                                         bool
	backoff, retry                               time.Duration
}

// Tried is the outcome for was, the message as the queue has it, which its sender leaves as now.
func Tried[M any](was, now M) Outcome[M] { return Outcome[M]{was: was, now: now} }

// Accepted: the receiver took it with this try. Arrived: an earlier try did, as is known now.
func (o Outcome[M]) Accepted() Outcome[M] { o.accepted, o.arrived = true, true; return o }
func (o Outcome[M]) Arrived() Outcome[M]  { o.accepted, o.arrived = false, true; return o }

// Leaves: it leaves the queue, whatever came of it.
func (o Outcome[M]) Leaves() Outcome[M] { o.leaves = true; return o }

// Told: somebody hears what came of it, or the receiver has it. When it cannot leave, the next try has nothing to tell.
func (o Outcome[M]) Told() Outcome[M] { o.told = true; return o }

// After has it tried again after wait, 0: when a list tells.
func (o Outcome[M]) After(wait time.Duration) Outcome[M] { o.retry = wait; return o }

// Untried: the receiver was not asked. The message keeps its turn.
func (o Outcome[M]) Untried() Outcome[M] { o.untried = true; return o }

// LetOthers has it wait as after a failed try, so that the others get a turn.
func (o Outcome[M]) LetOthers() Outcome[M] { o.letOthers = true; return o }

// MakesWay: nobody knows yet what came of an earlier try, so another message that may go in does not wait for the next look.
func (o Outcome[M]) MakesWay() Outcome[M] { o.makesWay = true; return o }

// Failed: the receiver did not take it, which is known. It waits for backoff after this and every such try, 0: the usual gap.
func (o Outcome[M]) Failed(backoff time.Duration) Outcome[M] {
	o.failed, o.backoff = true, backoff
	return o
}

// Refused: it is not tried again by itself, though it stays.
func (o Outcome[M]) Refused() Outcome[M] { o.refused = true; return o }

// OriginRefused: it failed because of where it comes from, which is looked at once more.
func (o Outcome[M]) OriginRefused() Outcome[M] { o.originRefused = true; return o }

// Projected: the receiver was only projected. gone: it was said to be gone, which need not be so yet.
func (o Outcome[M]) Projected(gone bool) Outcome[M] { o.projected, o.goneOnce = true, gone; return o }

// UntilWorkEnds: the receiver refuses until its old process's work ends. seen: the list used for this try showed that work,
// so the next one without it is its end.
func (o Outcome[M]) UntilWorkEnds(seen bool) Outcome[M] {
	o.refusesNow, o.workSeen = true, seen
	return o
}

// Hearing is who else keeps something of a try. All of it is called under the lock.
type Hearing[M any] interface {
	// Took hears that the receiver took a message; queue is what waits there, with it. It reports whether that changed what
	// is saved.
	Took(queue []M) (changed bool)
	// Paced says how long until the next try, when those of every message to this receiver are paced together. wait is what
	// this one came to.
	Paced(now time.Time, wait time.Duration) time.Duration
	// Retired hears that the message left the queue and that is saved.
	Retired(now time.Time)
	// Again has the queue looked at after wait.
	Again(wait time.Duration)
}

// Settled is what an outcome came to.
type Settled struct{ left, moved, absent, more, turnEnded, lookAgain bool }

// Left: the message left the queue, and that is saved. Moved: the head was another one by then, or is it again. Absent: it
// is not in the queue, whoever took it out. More: others wait. TurnEnded: the turn it started is over already. LookAgain:
// its origin is to be looked at, this once.
func (s Settled) Left() bool      { return s.left }
func (s Settled) Moved() bool     { return s.moved }
func (s Settled) Absent() bool    { return s.absent }
func (s Settled) More() bool      { return s.more }
func (s Settled) TurnEnded() bool { return s.turnEnded }
func (s Settled) LookAgain() bool { return s.lookAgain }

const (
	// reloadWithin bounds reading the state again when an answer committed while the message was on its way.
	reloadWithin = 5 * time.Second
	// ResaveAfter is when what could not be saved is saved again, or a message that was not the head any more looked at.
	ResaveAfter = 2 * time.Second
)

// Settle takes in what came of the try whose message is the head of w's queue: what is remembered of the tries, the queue,
// and when it is looked at again. It returns false when the state could not be read: nothing is settled, and it is tried
// again.
func (d Delivery[M, S]) Settle(o Outcome[M], w Waiting[M], shelf Shelf[M, S], from Leaving[M, S], h Hearing[M]) (Settled, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	to := w.To()
	ctx, cancel := context.WithTimeout(context.Background(), reloadWithin)
	defer cancel()
	if !d.load(ctx) {
		d.sending.GiveUp(to, d.clock())
		h.Again(d.gap)
		return Settled{}, false
	}
	var s Settled
	id := from.ID(o.now)
	d.tries.tried(to)
	if o.arrived {
		d.tries.took(to, id)
		if h.Took(slices.Clone(queueOf(shelf))) && !o.leaves {
			shelf.SaveSoon()
		}
	}
	if o.failed {
		now := d.clock()
		o.retry = h.Paced(now, o.retry)
		s.lookAgain = missed(d.tries, to, id, now, o)
		if o.goneOnce && o.retry == 0 {
			o.retry = d.gap
		}
	}
	again, look := time.Duration(0), false
	if o.leaves {
		left, requeued, err := Retire(to, o.now, shelf, from, d.tries, d.sending)
		s.left, s.moved = left, requeued || err == nil && !left && len(queueOf(shelf)) > 0
		if left {
			h.Retired(d.clock())
		} else if o.told && hasID(queueOf(shelf), id, from.ID) {
			setIn(&d.tries.stuck, to, id, from.ID)
		}
		again, look = ResaveAfter, err != nil || s.moved
	} else {
		if Note(queueOf(shelf), o.was, o.now, from.Unchanged) {
			shelf.SaveSoon()
		}
		if !o.untried {
			set(&d.tries.passed, to, o.now)
		}
	}
	d.sending.Release(to)
	switch {
	case o.letOthers && len(queueOf(shelf)) > 1:
		now := d.clock()
		setIn(&d.tries.msgFailed, to, id, now)
		_, again = d.Next(w, queueOf(shelf), now)
		look = true
	case o.retry > 0:
		again, look = o.retry, true
		if o.makesWay && len(queueOf(shelf)) > 1 {
			if at, _ := d.Next(w, queueOf(shelf), d.clock()); at > 0 {
				again = 0
			}
		}
	case o.failed && !o.refused && d.gap > 0:
		again, look = d.gap, true
	}
	if look {
		h.Again(again)
	}
	s.more = len(queueOf(shelf)) > 0
	s.turnEnded = d.sending.TurnEnded(to, s.left && s.more && o.accepted, d.clock(), d.gap)
	s.absent = !hasID(queueOf(shelf), id, from.ID)
	return s, true
}

// missed is what is remembered of a failed try of id. It reports whether the origin of id is to be looked at, which only the
// first refusal because of it asks for.
func missed[M comparable](a *Attempts[M], to, id string, now time.Time, o Outcome[M]) (lookAgain bool) {
	a.Missed(to, id, now)
	if lookAgain = o.originRefused && !a.origins[to][id]; lookAgain {
		setIn(&a.origins, to, id, true)
	}
	if o.backoff > 0 {
		setIn(&a.backoff, to, id, o.backoff)
	} else {
		dropIn(a.backoff, to, id)
	}
	if o.projected {
		set(&a.projected, to, true)
	}
	if o.refusesNow {
		set(&a.working, to, o.workSeen)
	}
	return lookAgain
}
