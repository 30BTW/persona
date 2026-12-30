package relay

import (
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/db"
)

// Attempts is what is remembered of the tries to deliver the waiting messages: when one failed, how long the next waits,
// which message is passed over, and what a receiver has to do first. It is kept in memory only; a writer lease hands it to
// the next process (Snapshot, Restore). The lock of the relay state guards it. The zero value remembers nothing.
//
// Receivers are named by conversation and messages by the ID they keep through every try.
type Attempts[M comparable] struct {
	doubted   map[string]time.Time                 // by message: when the first try nobody knows the end of began
	failed    map[string]time.Time                 // by receiver: when it last did not take a message
	msgFailed map[string]map[string]time.Time      // by receiver and message: so that a queue in which every message failed waits, and one that never failed does not (#17592, #10194)
	backoff   map[string]map[string]time.Duration  // by receiver and message: a wait longer than the usual gap
	origins   map[string]map[string]bool           // by receiver and message: its origin was looked at again once
	finals    map[string]int                       // by message: errors in a row that no retry mends
	gone      map[string]int                       // by message: how often its receiver, which was only projected, was said to be gone
	projected map[string]bool                      // by receiver: a try failed while it was only projected
	passed    map[string]M                         // by receiver: the message that could not go in at the last try
	working   map[string]bool                      // by receiver: it refused until its old process's work ends; true once a list showed that work
	stuck     map[string]map[string]func(M) string // by receiver and message: it was told or delivered, and could not leave as that was not saved; the value is what tells the ID of a queued message. The next process does not hear of it
}

func set[K comparable, V any](m *map[K]V, key K, v V) {
	if *m == nil {
		*m = map[K]V{}
	}
	(*m)[key] = v
}

func setIn[V any](m *map[string]map[string]V, to, id string, v V) {
	per := (*m)[to]
	set(&per, id, v)
	set(m, to, per)
}

func dropIn[V any](m map[string]map[string]V, to, id string) {
	if delete(m[to], id); len(m[to]) == 0 {
		delete(m, to)
	}
}

// NoteDoubt notes that nobody knows whether the try of id that began at tried arrived, and returns when the first such try
// began: a message found later is told from an older one with the same words by that.
func (a *Attempts[M]) NoteDoubt(id string, tried time.Time) time.Time {
	if first, ok := a.doubted[id]; ok {
		return first
	}
	set(&a.doubted, id, tried)
	return tried
}

// Doubted is when the first try of id in doubt began, and whether there was one.
func (a *Attempts[M]) Doubted(id string) (since time.Time, ok bool) {
	since, ok = a.doubted[id]
	return since, ok
}

// InDoubt reports whether a try of id may have arrived.
func (a *Attempts[M]) InDoubt(id string) bool { return !a.doubted[id].IsZero() }

// Settled forgets the doubt about id: it arrived, or it left the queue.
func (a *Attempts[M]) Settled(id string) { delete(a.doubted, id) }

// isPassed reports whether msg is the one that could not go in at the last try.
func (a *Attempts[M]) isPassed(to string, msg M) bool {
	last, ok := a.passed[to]
	return ok && msg == last
}

// wait is how long msg, with id, still waits before the next try. gate is what its receiver waits for, whatever the message;
// gap is the usual time between two tries, and none is waited out without one.
func (a *Attempts[M]) wait(to, id string, msg M, now time.Time, gate, gap time.Duration) time.Duration {
	if gap <= 0 {
		return 0
	}
	if gate > 0 {
		return gate
	}
	last := a.msgFailed[to][id]
	if at := a.failed[to]; a.isPassed(to, msg) && !at.IsZero() {
		last = at
	}
	if last.IsZero() {
		return 0
	}
	return max(max(gap, a.backoff[to][id])-now.Sub(last), 0)
}

// receiverWait is how long the receiver itself still waits before message id is tried, whichever message failed last.
func (a *Attempts[M]) receiverWait(to, id string, now time.Time, gap time.Duration) time.Duration {
	return max(max(gap, a.backoff[to][id])-now.Sub(a.failed[to]), 0)
}

// listed has the messages tried at once: a list shows the receiver itself, or its computer is back.
func (a *Attempts[M]) listed(to string) {
	delete(a.projected, to)
	delete(a.passed, to)
	a.retryNow(to)
}

func (a *Attempts[M]) retryNow(to string) {
	delete(a.failed, to)
	delete(a.msgFailed, to)
	delete(a.backoff, to)
}

// stillWorking notes that a list shows that work, and reports whether the receiver waits for its end.
func (a *Attempts[M]) stillWorking(to string) bool {
	_, waits := a.working[to]
	if waits {
		a.working[to] = true
	}
	return waits
}

// workEnded is told of a list without that work, and reports whether the receiver still waits: nobody saw the work yet. Its
// end is when to try again, with no gap after it.
func (a *Attempts[M]) workEnded(to string) (waits bool) {
	seen, waits := a.working[to]
	if seen {
		delete(a.working, to)
		a.retryNow(to)
		return false
	}
	return waits
}

// tried forgets what only held until the next try into the receiver, whatever came of it.
func (a *Attempts[M]) tried(to string) {
	delete(a.passed, to)
	delete(a.failed, to)
	delete(a.working, to)
	delete(a.projected, to)
}

// took notes that the receiver took id: the others are tried without a wait.
func (a *Attempts[M]) took(to, id string) {
	delete(a.msgFailed, to)
	delete(a.backoff, to)
	delete(a.finals, id)
}

// Missed notes that the receiver did not take id at now, in a send that its sender made itself. ReceiverMissed is that for a
// message that is told apart from none in the queue.
func (a *Attempts[M]) Missed(to, id string, now time.Time) {
	a.ReceiverMissed(to, now)
	setIn(&a.msgFailed, to, id, now)
}
func (a *Attempts[M]) ReceiverMissed(to string, now time.Time) { set(&a.failed, to, now) }

// HeadMissed is Missed for msg, which is the head of the queue now: another one goes in first. refuses and seen are as with
// Outcome.UntilWorkEnds; when the receiver refused for another reason it waits for no such work.
func (a *Attempts[M]) HeadMissed(to, id string, msg M, now time.Time, refuses, seen bool) {
	a.Missed(to, id, now)
	set(&a.passed, to, msg)
	if delete(a.working, to); refuses {
		set(&a.working, to, seen)
	}
}

// refused counts an error of id. It returns how many in a row no retry mends, whether this one ends such a row, and the wait
// that was set for id.
func (a *Attempts[M]) refused(to, id string, final bool) (finals int, ended bool, previous time.Duration) {
	if final {
		set(&a.finals, id, a.finals[id]+1)
	} else if ended = a.finals[id] > 0; ended {
		delete(a.finals, id)
	}
	return a.finals[id], ended, a.backoff[to][id]
}

// Spoken forgets the longer waits: the owner is in the conversation again.
func (a *Attempts[M]) Spoken(to string) { delete(a.backoff, to) }

// Woken has the receiver's messages tried now, whichever failed last. What each was refused for stays.
func (a *Attempts[M]) Woken(to string) {
	delete(a.failed, to)
	delete(a.msgFailed, to)
	delete(a.passed, to)
	delete(a.working, to)
}

// Cleared forgets the failures of the receiver's messages: what they waited for is over, or none is left (empty).
func (a *Attempts[M]) Cleared(to string, empty bool) {
	delete(a.passed, to)
	a.retryNow(to)
	if empty {
		delete(a.origins, to)
		delete(a.stuck, to)
	}
}

// left forgets id, which left the queue, and the waits of the others once none is left (empty).
func (a *Attempts[M]) left(to, id string, empty bool) {
	a.Settled(id)
	delete(a.gone, id)
	delete(a.finals, id)
	dropIn(a.msgFailed, to, id)
	dropIn(a.backoff, to, id)
	dropIn(a.origins, to, id)
	dropIn(a.stuck, to, id)
	if empty {
		delete(a.msgFailed, to)
		delete(a.backoff, to)
	}
}

// forgetGone forgets the stuck messages that wait no more, whoever took them out: one that comes back under its ID is news.
func (a *Attempts[M]) forgetGone(lines *Lines[M]) {
	for to, marked := range a.stuck {
		for id, of := range marked {
			if !hasID(lines.of(to), id, of) {
				dropIn(a.stuck, to, id)
			}
		}
	}
}

// Doubts is a copy of when each try in doubt began, by message.
func (a *Attempts[M]) Doubts() map[string]time.Time { return maps.Clone(a.doubted) }

// Snapshot is what is remembered since cutoff, for the next process a writer lease goes to: a copy with at most limit
// receivers or messages of each kind, and inner messages of a receiver.
func (a *Attempts[M]) Snapshot(cutoff time.Time, limit, inner int) db.DeliveryTries {
	return db.DeliveryTries{
		Doubted: writerlease.PruneTimeMap(a.doubted, cutoff, limit), Failed: writerlease.PruneTimeMap(a.failed, cutoff, limit),
		MsgFail: writerlease.PruneNestedTimeMap(a.msgFailed, cutoff, inner, limit), MsgBack: writerlease.CapNestedMap(a.backoff, inner, limit),
		Gone: writerlease.CapMap(a.gone, limit), Perm: writerlease.CapMap(a.finals, limit), Wait: writerlease.CapMap(a.projected, limit),
	}
}

// Restore adds what the last process handed over, without the times before cutoff.
func (a *Attempts[M]) Restore(s db.DeliveryTries, cutoff time.Time, limit, inner int) {
	writerlease.CopyMapInto(&a.doubted, writerlease.PruneTimeMap(s.Doubted, cutoff, limit))
	writerlease.CopyMapInto(&a.failed, writerlease.PruneTimeMap(s.Failed, cutoff, limit))
	writerlease.CopyMapInto(&a.gone, s.Gone)
	writerlease.CopyMapInto(&a.finals, s.Perm)
	writerlease.CopyMapInto(&a.projected, s.Wait)
	writerlease.UnpackNestedTimeMap(&a.msgFailed, s.MsgFail, cutoff, inner)
	writerlease.CloneNestedMap(&a.backoff, s.MsgBack)
}
