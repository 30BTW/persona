package relay

import (
	"context"
	"maps"
	"slices"
)

// Leaving is a message that was sent, on its way out of the queue, as the feature it comes from knows it.
type Leaving[M, S any] interface {
	// ID is what msg keeps through every try.
	ID(msg M) string
	// Same reports whether queued is still what was sent, whatever the sender noted on it since.
	Same(queued, sent M) bool
	// Unchanged reports whether a and b are the same with all that was noted on them.
	Unchanged(a, b M) bool
	// Rest reports whether queued is what stayed of sent when the feature took something back while it was on its way.
	Rest(queued, sent M) bool
	// Settle changes what the feature has saved beside the queue, now that sent goes. rest: only its Rest was still there.
	// It runs again when another writer's state is taken in, and only the last run counts.
	Settle(st S, rest bool)
	// Left hears of the queue without it, in the same save.
	Left(st S, queue []M)
}

// Shelf is one receiver's queue, and how the state is stored when a message leaves it.
type Shelf[M, S any] interface {
	// Lines are the queues in memory, LinesIn those in st.
	Lines() *Lines[M]
	To() string
	LinesIn(st S) *Lines[M]
	// Retire saves change, which reports whether it changed anything. whole runs first when the state is saved as one. When
	// the save fails the state is as before, and read again before its next use.
	Retire(change func(st S) bool, whole func()) (changed bool, err error)
	// SaveSoon saves the queue, and tries again later when that fails.
	SaveSoon()
}

// Retire takes sent, which its sender is done with, from the head of to's queue. The head goes only if it still is that
// message: one that was changed meanwhile was not sent. left: it is gone, and so is
// what was remembered of its tries. requeued: it was taken out, but the queue as saved holds it again. The caller holds the lock.
func Retire[M comparable, S any](to string, sent M, shelf Shelf[M, S], from Leaving[M, S], tries *Attempts[M], sending *Occupancy) (left, requeued bool, err error) {
	taken, err := shelf.Retire(func(st S) bool {
		queue := shelf.LinesIn(st).of(to)
		if len(queue) == 0 {
			return false
		}
		rest := from.Rest(queue[0], sent)
		if !rest && !from.Same(queue[0], sent) {
			return false
		}
		from.Settle(st, rest)
		queue = slices.Clone(queue[1:])
		shelf.LinesIn(st).put(to, queue)
		from.Left(st, slices.Clone(queue))
		return true
	}, func() { sending.Release(to) })
	if err != nil || !taken {
		return false, false, err
	}
	id, queue := from.ID(sent), queueOf(shelf)
	if hasID(queue, id, from.ID) {
		return false, true, nil
	}
	tries.left(to, id, len(queue) == 0)
	return true, false, nil
}

// Note has the head of queue say what its sender learned: now, in the place of was. It reports whether the head changed;
// another message, or one that was changed meanwhile, stays as it is.
func Note[M any](queue []M, was, now M, same func(a, b M) bool) bool {
	if len(queue) == 0 || !same(queue[0], was) || same(queue[0], now) {
		return false
	}
	queue[0] = now
	return true
}

// Take takes the messages pick picks out of to's queue and returns them. A head that is being sent stays. They are gone in
// this process also when the save fails, which is saved later.
func (d Delivery[M, S]) Take(ctx context.Context, to string, pick func(M) bool) []M {
	d.mu.Lock()
	defer d.unlock()
	before, taken, next := d.pick(ctx, to, false, pick)
	if len(taken) > 0 {
		install(d.queues, before, to, next)
		d.queues.SaveSoon()
	}
	return taken
}

// TakeSaved is Take for a caller that has to know they are gone: when the save fails they stay, and none is returned. None
// goes while the head is being sent: together they would overtake it.
func (d Delivery[M, S]) TakeSaved(ctx context.Context, to string, pick func(M) bool) []M {
	d.mu.Lock()
	defer d.unlock()
	before, taken, next := d.pick(ctx, to, true, pick)
	if len(taken) == 0 {
		return nil
	}
	install(d.queues, before, to, next)
	if d.queues.Save() != nil {
		setAll(d.queues, before)
		return nil
	}
	return taken
}

// Look is what TakeSaved would take. The caller takes it once it told it.
func (d Delivery[M, S]) Look(ctx context.Context, to string, pick func(M) bool) []M {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, taken, _ := d.pick(ctx, to, true, pick)
	return taken
}

func (d Delivery[M, S]) pick(ctx context.Context, to string, together bool, pick func(M) bool) (queues map[string][]M, taken, kept []M) {
	if !d.load(ctx) {
		return nil, nil, nil
	}
	queues = all(d.queues)
	sending := d.queues.Sending(to)
	if sending && together {
		return queues, nil, nil
	}
	for i, msg := range queues[to] {
		if i == 0 && sending || !pick(msg) {
			kept = append(kept, msg)
		} else {
			taken = append(taken, msg)
		}
	}
	return queues, taken, kept
}

func install[M any](to Queues[M], queues map[string][]M, receiver string, queue []M) {
	next := maps.Clone(queues)
	Put(&next, receiver, queue)
	setAll(to, next)
}

// PutBack puts messages that Take took, and nobody told, behind to's queue, and reports whether it added any: not one that
// waits there again. It holds in this process also when the save fails, and is saved later.
func (d Delivery[M, S]) PutBack(ctx context.Context, to string, msgs []M, same func(a, b M) bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.load(ctx) {
		return false
	}
	added := appendNew(d.queues, to, msgs, same)
	if added {
		d.queues.SaveSoon()
	}
	return added
}

func appendNew[M any](queues Queues[M], to string, msgs []M, same func(a, b M) bool) (added bool) {
	next := maps.Clone(all(queues))
	queue := slices.Clip(next[to])
	for _, msg := range msgs {
		if !slices.ContainsFunc(queue, func(m M) bool { return same(m, msg) }) {
			queue, added = append(queue, msg), true
		}
	}
	if added {
		Put(&next, to, queue)
		setAll(queues, next)
	}
	return added
}

// sift goes through every queue that is not held and takes out the messages stays does not keep. One that waits for another
// receiver now is returned under that receiver. changed: something was taken out.
func sift[M any](queues Queues[M], stays func(to string, msg M) (other string, ok bool)) (moved map[string][]M, changed bool) {
	next := maps.Clone(all(queues))
	for to, queue := range all(queues) {
		if queues.Held(to) {
			continue
		}
		kept := make([]M, 0, len(queue))
		for _, msg := range queue {
			other, ok := stays(to, msg)
			switch {
			case ok:
				kept = append(kept, msg)
			case other != "":
				set(&moved, other, append(moved[other], msg))
			}
		}
		if len(kept) != len(queue) {
			changed = true
			Put(&next, to, kept)
		}
	}
	if changed {
		setAll(queues, next)
	}
	return moved, changed
}
