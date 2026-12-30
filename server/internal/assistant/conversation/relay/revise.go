package relay

import (
	"context"
	"errors"
	"maps"
	"slices"
)

// Replacement is a new message for the place of one that waits.
type Replacement[M, R any] interface {
	// Blocked reports whether queued has to be settled before anything may take its place, or that of one beside it.
	Blocked(queued M) bool
	// Over is the new message in the place of queued; false: it does not replace that one.
	Over(queued M) (M, bool)
	// Enter changes the entries now that the message is in.
	Enter(entries map[string]R) bool
}

// Replace has r take the place of the first message of to's queue that it replaces, and reports whether it did and that is
// saved. Queue and entries are as before otherwise. A message that is being sent, or was tried, keeps its place.
func (o Outbox[M, R]) Replace(ctx context.Context, to string, r Replacement[M, R]) bool {
	replaced := false
	_ = o.locked(ctx, func() error {
		queue := o.queues.Lines().of(to)
		if slices.ContainsFunc(queue, r.Blocked) {
			return nil
		}
		for i, queued := range queue {
			if i == 0 && o.queues.Sending(to) || o.queues.Tried(queued) {
				continue
			}
			next, ok := r.Over(queued)
			if !ok {
				continue
			}
			queues, entries := maps.Clone(all(o.queues)), o.entries()
			queues[to] = slices.Clone(queue)
			queues[to][i] = next
			r.Enter(entries)
			replaced = o.exchange(queues, entries, o.queues.Save) == nil
			return nil
		}
		return nil
	})
	return replaced
}

// errStale: the queue is not what the revision was made for.
var errStale = errors.New("the queue changed")

// Revision is a message that waits, as the feature finds it to be true now.
type Revision[M, R any] interface {
	// Find is queue without the messages this one took in, and where it is itself; false: the queue is not as it was when
	// the revision was made, or does not allow it.
	Find(queue []M) (rest []M, at int, ok bool)
	// Left is the message as it stays; false: nothing of it does.
	Left() (M, bool)
	// Moved is what other receivers get of it, by receiver; false: not now. It sees what they have.
	Moved(queues map[string][]M, entries map[string]R) (map[string]M, bool)
	// Enter changes the entries: what goes to nobody now is kept there.
	Enter(entries map[string]R) bool
}

// Revise puts r in the place of its message in to's queue, what others get of it in theirs, and the rest among the
// entries, in one save, and reports whether that is saved. Nothing changed otherwise. sender: the caller is the one that
// is about to send to's first message; anybody else leaves a queue alone that is being sent from or moved.
func (o Outbox[M, R]) Revise(ctx context.Context, to string, sender bool, r Revision[M, R]) bool {
	return o.locked(ctx, func() error {
		if !sender && o.queues.Held(to) {
			return errStale
		}
		all := all(o.queues)
		rest, at, ok := r.Find(slices.Clone(all[to]))
		if !ok {
			return errStale
		}
		moved, ok := r.Moved(shown(all), o.record.Entries())
		if !ok {
			return errStale
		}
		queues, entries := maps.Clone(all), o.entries()
		for other, msg := range moved {
			queues[other] = append(slices.Clone(queues[other]), msg)
		}
		queue := slices.Clone(rest)
		was := queue[at]
		left, stays := r.Left()
		if stays {
			queue[at] = left
		} else {
			queue = slices.Delete(queue, at, at+1)
		}
		Put(&queues, to, queue)
		r.Enter(entries)
		if err := o.exchange(queues, entries, func() error { return o.queues.SaveWithin(ctx) }); err != nil {
			return err
		}
		if !stays {
			o.queues.Left(to, was)
		}
		return nil
	}) == nil
}

// Move puts the messages of from's queue that take returns last in to's, in one save, and reports whether there were any.
// One that was tried stays, and so do all while the first is being sent.
func (o Outbox[M, R]) Move(ctx context.Context, from, to string, take func(msg M) (M, bool)) (moved bool, err error) {
	err = o.locked(ctx, func() error {
		if o.queues.Sending(from) {
			return nil
		}
		var stay, leave []M
		for _, msg := range o.queues.Lines().of(from) {
			if !o.queues.Tried(msg) {
				if next, ok := take(msg); ok {
					leave = append(leave, next)
					continue
				}
			}
			stay = append(stay, msg)
		}
		if len(leave) == 0 {
			return nil
		}
		queues := maps.Clone(all(o.queues))
		Put(&queues, from, stay)
		queues[to] = append(slices.Clone(queues[to]), leave...)
		err := o.exchange(queues, o.record.Entries(), func() error { return o.queues.SaveWithin(ctx) })
		moved = err == nil
		return err
	})
	return moved, err
}
