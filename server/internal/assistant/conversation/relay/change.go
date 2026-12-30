package relay

import (
	"context"
	"maps"
	"slices"
	"time"
)

// The changes a feature makes to messages that wait, each in one hold of the lock from its look to its save. The head of a
// queue that is being sent stays as it is, unless an operation says otherwise.

// Discard takes the messages pick picks out of every queue. changed: there were any, and they are gone in this process also
// when the save fails, which is saved later. ok is false when the state cannot be read.
func (d Delivery[M, S]) Discard(ctx context.Context, pick func(to string, msg M) bool) (changed, ok bool) {
	d.mu.Lock()
	defer d.unlock()
	if !d.load(ctx) {
		return false, false
	}
	next := maps.Clone(all(d.queues))
	for to, queue := range all(d.queues) {
		sending := d.queues.Sending(to)
		kept := make([]M, 0, len(queue))
		for i, msg := range queue {
			if i == 0 && sending || !pick(to, msg) {
				kept = append(kept, msg)
			}
		}
		if len(kept) != len(queue) {
			changed = true
			Put(&next, to, kept)
		}
	}
	if changed {
		setAll(d.queues, next)
		d.queues.SaveSoon()
	}
	return changed, true
}

// Rewrite has over put another message in the place of the first one of to's queue that it finds. over says so with found;
// changed is false when that one is to stay. It reports whether one was found. The change is saved soon.
func (d Delivery[M, S]) Rewrite(ctx context.Context, to string, over func(msg M) (next M, found, changed bool)) bool {
	found, _ := d.rewrite(ctx, to, func(at int, msg M) (next M, found, changed bool) {
		if at == 0 && d.queues.Sending(to) {
			return msg, false, false
		}
		return over(msg)
	})
	return found
}

// Amend is Rewrite for what is known of a message itself, so it may be the head that is being sent. at is its place in the
// queue. The change holds in this process also when the save fails, and is saved later. known is false when the state cannot
// be read.
func (d Delivery[M, S]) Amend(ctx context.Context, to string, over func(at int, msg M) (next M, found, changed bool)) (found, known bool) {
	return d.rewrite(ctx, to, over)
}

func (d Delivery[M, S]) rewrite(ctx context.Context, to string, over func(at int, msg M) (next M, found, changed bool)) (found, known bool) {
	d.mu.Lock()
	defer d.unlock()
	if !d.load(ctx) {
		return false, false
	}
	for i, msg := range d.queues.Lines().of(to) {
		next, found, changed := over(i, msg)
		if !found {
			continue
		}
		if changed {
			d.replace(to, i, next)
			d.queues.SaveSoon()
		}
		return true, true
	}
	return false, true
}

// replace puts next at at in to's queue.
func (d Delivery[M, S]) replace(to string, at int, next M) {
	queues := maps.Clone(all(d.queues))
	queues[to] = slices.Clone(queues[to])
	queues[to][at] = next
	setAll(d.queues, queues)
}

// Going is the message that is being sent to to.
func (d Delivery[M, S]) Going(to string) (msg M, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	queue := d.queues.Lines().of(to)
	if len(queue) == 0 || !d.queues.Sending(to) {
		return msg, false
	}
	return queue[0], true
}

// Mark has every waiting message that mark changes noted so, and returns whether that is saved. Otherwise all are as before.
// at is a message's place in its queue of of.
func (d Delivery[M, S]) Mark(ctx context.Context, mark func(to string, msg M, at, of int) (M, bool)) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.load(ctx) {
		return false
	}
	before, marked := all(d.queues), false
	next := maps.Clone(before)
	for to, queue := range before {
		own := false
		for i, msg := range queue {
			if i == 0 && d.queues.Sending(to) {
				continue
			}
			noted, ok := mark(to, msg, i, len(queue))
			if !ok {
				continue
			}
			if !own {
				next[to], own, marked = slices.Clone(queue), true, true
			}
			next[to][i] = noted
		}
	}
	if !marked {
		return false
	}
	setAll(d.queues, next)
	if d.queues.Save() != nil {
		setAll(d.queues, before)
		return false
	}
	return true
}

// Attempt notes on the head of to's queue, which the caller is about to send, that it is tried: now in the place of was. A
// manager that stops during the send finds that note. noted is false, and the head is to be looked at again, when it is
// another one by then, before the save or after it.
func (d Delivery[M, S]) Attempt(to string, was, now M, same func(a, b M) bool) (noted bool, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	queue := d.queues.Lines().of(to)
	if !d.queues.Loaded() || len(queue) == 0 || !same(queue[0], was) {
		return false, nil
	}
	before := all(d.queues)
	d.replace(to, 0, now)
	if err := d.queues.Save(); err != nil {
		setAll(d.queues, before)
		return false, err
	}
	queue = d.queues.Lines().of(to)
	return len(queue) > 0 && same(queue[0], now), nil
}

// DoubtQueued is NoteDoubt for a message that may still be in to's queue. noted hears the time of its first try in doubt, and
// says how the message there keeps it, nil: it does not. saved: the message is there, and is saved as it is now. It is saved
// also when nothing on it changed, since an earlier change may be in memory only.
func (d Delivery[M, S]) DoubtQueued(to, id string, tried time.Time, of func(M) string, noted func(since time.Time) func(msg M) M) (saved bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	note := noted(d.tries.NoteDoubt(id, tried))
	if note == nil {
		return false
	}
	queue := d.queues.Lines().of(to)
	i := slices.IndexFunc(queue, func(m M) bool { return of(m) == id })
	if i < 0 {
		return false
	}
	d.replace(to, i, note(queue[i]))
	return d.queues.SaveSoon() == nil
}

// Placing is a message on its way into a queue whose feature says where it goes.
type Placing[M any] interface {
	// Place is the message as it waits, and which one of queue it replaces, -1: it goes last. An error has it stay out.
	Place(queue []M, sending bool) (msg M, instead int, err error)
	// Same reports whether two messages are the same with all that was noted on them.
	Same(a, b M) bool
	// Placed hears, under the lock, that the message waits. first: it is the head, and nobody sends it. sending: the head is
	// being sent.
	Placed(msg M, first, sending bool)
}

// Place puts a message where p says in to's queue, which is saved soon.
func (d Delivery[M, S]) Place(ctx context.Context, to string, p Placing[M]) error {
	d.mu.Lock()
	defer d.unlock()
	if !d.load(ctx) {
		return ErrUnreadable
	}
	msg, instead, err := p.Place(d.queues.Lines().Of(to), d.queues.Sending(to))
	if err != nil {
		return err
	}
	if instead >= 0 {
		d.replace(to, instead, msg)
	} else {
		next := maps.Clone(all(d.queues))
		Put(&next, to, append(slices.Clone(next[to]), msg))
		setAll(d.queues, next)
	}
	d.queues.SaveSoon()
	queue, sending := d.queues.Lines().of(to), d.queues.Sending(to)
	p.Placed(msg, !sending && len(queue) > 0 && p.Same(queue[0], msg), sending)
	return nil
}

// Moved is a message that waits for another receiver from now on.
type Moved[M any] struct {
	to  string
	msg M
}

// MovedTo is msg as it waits last for to.
func MovedTo[M any](to string, msg M) Moved[M] { return Moved[M]{to: to, msg: msg} }

// Vacate has refs hold to back from now on, whose feature gives it up, and look see what waits there; sending: the head is on
// its way. It returns false when the state cannot be read: then nothing is held.
func (d Delivery[M, S]) Vacate(ctx context.Context, to string, refs RefCounts, look func(queue []M, sending bool)) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.load(ctx) {
		return false
	}
	refs.AddLocked(to)
	look(d.queues.Lines().Of(to), d.queues.Sending(to))
	return true
}

// Clear moves what waits for from, which its feature gives up. ready is asked first, under the lock; false: nothing is done
// now, and Clear returns that. where says what stays of the queue and what goes elsewhere; it sees the head also when that is
// being sent. The change holds in this process also when the save fails, and is saved later. done hears the end of it.
func (d Delivery[M, S]) Clear(from string, ready func() bool, where func(queue []M, sending bool) (stays []M, moved []Moved[M]), done func()) bool {
	d.mu.Lock()
	defer d.unlock()
	if !ready() {
		return false
	}
	if queue := d.queues.Lines().Of(from); len(queue) > 0 {
		stays, moved := where(queue, d.queues.Sending(from))
		next := maps.Clone(all(d.queues))
		for _, m := range moved {
			next[m.to] = append(slices.Clip(next[m.to]), m.msg)
		}
		Put(&next, from, stays)
		setAll(d.queues, next)
		d.queues.SaveSoon()
	}
	done()
	return true
}

// Listed has seen take in a list of the receivers under the lock, which reports whether that changed what is saved, and
// reports whether any message waits.
func (d Delivery[M, S]) Listed(ctx context.Context, seen func() (changed bool)) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	loaded := d.load(ctx)
	waits := loaded && len(*d.queues.Lines()) > 0
	if seen() {
		d.queues.SaveSoon()
	}
	return waits
}

// Holds is what keeps queues waiting beside the messages in them. It is asked under the lock.
type Holds[M any] interface {
	// Any reports whether something is held at all.
	Any() bool
	// Release ends the holds of to, of all with to "", and says whose they were. changed: what is saved of them did.
	Release(to string) (of []string, changed bool)
	// Due is msg without a wait of its own that ends with the holds; false: it has none.
	Due(to string, msg M) (M, bool)
	// Ended hears that to is to be tried now. waits: it has messages, and none is being sent.
	Ended(to string, waits bool)
}

// Resume ends what keeps the messages for to waiting, or for everybody with to "", which then only looks at queues that are
// loaded. A head that is being sent loses its wait as well: what the sender notes of it may come before the end of its try.
// What it changed is saved soon.
func (d Delivery[M, S]) Resume(ctx context.Context, to string, h Holds[M]) {
	d.mu.Lock()
	defer d.mu.Unlock()
	loaded := (to != "" || d.queues.Loaded()) && d.load(ctx)
	next, due := map[string][]M{}, []string(nil)
	if loaded {
		next = maps.Clone(all(d.queues))
		for of, queue := range all(d.queues) {
			if to != "" && of != to {
				continue
			}
			queue, own := slices.Clone(queue), false
			for i, msg := range queue {
				if now, ok := h.Due(of, msg); ok {
					queue[i], own = now, true
				}
			}
			if own {
				next[of], due = queue, append(due, of)
			}
		}
	}
	if to == "" && len(due) == 0 && !h.Any() {
		return
	}
	released, changed := h.Release(to)
	if len(due) > 0 {
		setAll(d.queues, next)
	}
	if loaded && (changed || len(due) > 0) {
		d.queues.SaveSoon()
	}
	slices.Sort(due)
	for _, of := range append(released, slices.DeleteFunc(due, func(of string) bool { return slices.Contains(released, of) })...) {
		h.Ended(of, loaded && d.queues.Lines().Waiting(of) > 0 && !d.queues.Sending(of))
	}
}

// Commit puts a message last in to's queue in a transaction of its feature's: commit stores the queues with it,
// and whatever else belongs to it, and they are taken over once it returns no error. make hears how many wait then.
func Commit[M any](ctx context.Context, r Receiver[M], to string, make func(depth int) M, commit func(with Lines[M]) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.book.Load(ctx) {
		return ErrUnreadable
	}
	lines := r.book.Lines()
	next := maps.Clone(*lines)
	next.set(to, append(slices.Clone(lines.of(to)), make(lines.Waiting(to)+1)))
	if err := commit(next); err != nil {
		return err
	}
	*lines = next
	return nil
}
