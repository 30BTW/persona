// Package keyqueue serializes operations per key. Different keys never wait for
// one another; each key keeps a FIFO chain of slots whose release unblocks the
// next one.
//
//persona:layer library
package keyqueue

import (
	"context"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
)

// Queue serializes operations per key. Its mutex protects only the chain of
// completions. Different keys never wait for one another's work.
type Queue struct {
	mu   sync.Mutex
	tail map[string]chan struct{}
	gen  [64]uint64
}

func keyStripe(id string) int {
	var h uint32 = 2166136261
	for i := range len(id) {
		h ^= uint32(id[i])
		h *= 16777619
	}
	return int(h & 63)
}

// Snapshot returns id's current write stripe generation and whether id currently
// has an in-flight or queued slot. Callers can read outside the queue and commit
// later with TryTakeIfUnchanged so background work never blocks writers.
func (q *Queue) Snapshot(id string) (seq uint64, busy bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.gen[keyStripe(id)], q.tail[id] != nil
}

// TryTakeIfUnchanged acquires id's slot without waiting only if id is idle and
// its write stripe generation still matches seq.
func (q *Queue) TryTakeIfUnchanged(id string, seq uint64) (func(), bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	stripe := keyStripe(id)
	if q.tail[id] != nil || q.gen[stripe] != seq {
		return nil, false
	}
	if q.tail == nil {
		q.tail = make(map[string]chan struct{})
	}
	q.gen[stripe]++
	mine := make(chan struct{})
	q.tail[id] = mine
	return func() {
		q.mu.Lock()
		if q.tail[id] == mine {
			delete(q.tail, id)
		}
		close(mine)
		q.mu.Unlock()
	}, true
}

// Tail returns the channel that closes when the last slot for id finishes, or nil
// when no slot is queued.
func (q *Queue) Tail(id string) <-chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.tail[id]
}

func (q *Queue) Take(id string) func() {
	release, _ := q.Enter(context.Background(), id)
	return release
}

// Pending reports whether id currently has an in-flight or queued slot.
func (q *Queue) Pending(id string) bool { return q.Tail(id) != nil }

// Reserve claims id's next FIFO slot synchronously. Wait blocks until earlier
// slots release (or ctx cancels); release is safe with defer even if wait fails
// due to cancellation, and may be called after wait returns nil (or instead of wait
// when no earlier slot is ahead).
func (q *Queue) Reserve(id string) (func(context.Context) error, func()) {
	rawRelease, ahead := q.reserve(id, true)
	var once sync.Once
	releaseOnce := func() { once.Do(rawRelease) }
	var waitCancelled atomic.Bool
	wait := func(ctx context.Context) error {
		if ahead != nil {
			select {
			case <-ahead:
			case <-ctx.Done():
				waitCancelled.Store(true)
				// A cancelled middle request cannot let its successors overtake.
				go func() { <-ahead; releaseOnce() }()
				return ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			waitCancelled.Store(true)
			releaseOnce()
			return err
		}
		return nil
	}
	release := func() {
		if waitCancelled.Load() {
			return
		}
		releaseOnce()
	}
	return wait, release
}

// Wait returns once everything queued now, for any key, is done.
func (q *Queue) Wait() {
	q.mu.Lock()
	tails := slices.Collect(maps.Values(q.tail))
	q.mu.Unlock()
	for _, done := range tails {
		<-done
	}
}

func (q *Queue) TryTake(id string) (func(), bool) {
	release, ahead := q.reserve(id, false)
	return release, ahead == nil
}

func (q *Queue) reserve(id string, wait bool) (func(), chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	ahead := q.tail[id]
	if !wait && ahead != nil {
		return nil, ahead
	}
	if q.tail == nil {
		q.tail = make(map[string]chan struct{})
	}
	q.gen[keyStripe(id)]++
	mine := make(chan struct{})
	q.tail[id] = mine
	return func() {
		q.mu.Lock()
		if q.tail[id] == mine {
			delete(q.tail, id)
		}
		close(mine)
		q.mu.Unlock()
	}, ahead
}

func (q *Queue) Enter(ctx context.Context, id string) (func(), error) {
	release, ahead := q.reserve(id, true)
	if ahead != nil {
		select {
		case <-ahead:
		case <-ctx.Done():
			// A cancelled middle request cannot let its successors overtake.
			go func() { <-ahead; release() }()
			return nil, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}
