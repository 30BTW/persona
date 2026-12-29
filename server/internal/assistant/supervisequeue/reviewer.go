package supervisequeue

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

// Reviewer coordinates the one conversation used by card review and independent task follow-up.
// The caller's mutex serializes start admission with retirement. Never hold it across a node call.
type Reviewer struct {
	flight      *reviewerStart
	lastFailure time.Time
	// Retirement can be recorded during admission, so it has a separate leaf lock.
	retiredMu sync.Mutex
	retired   map[string]struct{}
}

type reviewerStart struct {
	done chan struct{}
	id   string
	err  error
}

// Retire records only concrete evidence of a replacement or an outgrown round.
func (r *Reviewer) Retire(id string) {
	if id == "" {
		return
	}
	r.retiredMu.Lock()
	defer r.retiredMu.Unlock()
	if r.retired == nil {
		r.retired = make(map[string]struct{})
	}
	r.retired[id] = struct{}{}
}

func (r *Reviewer) Retired() []string {
	r.retiredMu.Lock()
	defer r.retiredMu.Unlock()
	return slices.Sorted(maps.Keys(r.retired))
}

func (r *Reviewer) StartingLocked() bool { return r.flight != nil }

// Resolve probes a consistent snapshot outside the lock. A changed identity must pass
// its own health check. Cancelling one waiter leaves the bounded shared start running.
func (r *Reviewer) Resolve(ctx context.Context, mu *sync.Mutex, cooldown time.Duration,
	snapshot func() (string, func() bool), start func(string) (string, error)) (string, error) {
	for {
		mu.Lock()
		id, probe := snapshot()
		mu.Unlock()
		healthy := probe()
		mu.Lock()
		current, _ := snapshot()
		switch {
		case ctx.Err() != nil:
			mu.Unlock()
			return "", ctx.Err()
		case current != id:
			mu.Unlock()
			continue
		case healthy:
			mu.Unlock()
			return id, nil
		case !r.lastFailure.IsZero() && time.Since(r.lastFailure) < cooldown:
			mu.Unlock()
			return "", nil
		}
		f := r.flight
		if f == nil {
			f = &reviewerStart{done: make(chan struct{})}
			r.flight = f
			go func() {
				f.id, f.err = start(id)
				mu.Lock()
				r.flight = nil
				if f.err != nil {
					r.lastFailure = time.Now()
				}
				mu.Unlock()
				close(f.done)
			}()
		}
		mu.Unlock()
		select {
		case <-f.done:
			return f.id, f.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}
