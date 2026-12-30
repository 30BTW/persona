// Package keyqueue serializes operations per key. Different keys never wait for
// one another; each key keeps a FIFO chain of slots whose release unblocks the
// next one.
//
//persona:layer library
package keyqueue

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
)

// ErrReleased is returned by a Reserve wait function when the reservation was
// already released before wait acquired the slot.
var ErrReleased = errors.New("keyqueue: reservation released")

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
	return q.newRelease(id, mine), true
}

func (q *Queue) newRelease(id string, mine chan struct{}) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			if q.tail[id] == mine {
				delete(q.tail, id)
			}
			close(mine)
		})
	}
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
// slots release (or ctx cancels); release is safe with defer even before wait
// runs or after wait fails due to cancellation. An abandoned or cancelled
// reservation waits for any earlier slot before unblocking successors so mutual
// exclusion, Pending, Wait, and FIFO ordering are always preserved.
func (q *Queue) Reserve(id string) (func(context.Context) error, func()) {
	releaseOnce, ahead := q.reserve(id, true)
	releasedCh := make(chan struct{})
	var handoffOnce sync.Once
	// 0 = pending, 1 = acquired by wait, 2 = released/abandoned.
	var state atomic.Int32
	handoff := func() {
		handoffOnce.Do(func() {
			state.Store(2)
			close(releasedCh)
			if ahead != nil {
				select {
				case <-ahead:
				default:
					// An abandoned or cancelled middle reservation cannot let
					// its successors overtake the still-active predecessor.
					go func() { <-ahead; releaseOnce() }()
					return
				}
			}
			releaseOnce()
		})
	}
	wait := func(ctx context.Context) error {
		if ctx == nil {
			ctx = context.Background()
		}
		switch state.Load() {
		case 1:
			return nil
		case 2:
			return ErrReleased
		}
		if err := ctx.Err(); err != nil {
			handoff()
			return err
		}
		if ahead != nil {
			select {
			case <-ahead:
			case <-releasedCh:
				return ErrReleased
			case <-ctx.Done():
				handoff()
				return ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			handoff()
			return err
		}
		if state.CompareAndSwap(0, 1) || state.Load() == 1 {
			return nil
		}
		return ErrReleased
	}
	return wait, handoff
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
	return q.newRelease(id, mine), ahead
}

func (q *Queue) Enter(ctx context.Context, id string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
