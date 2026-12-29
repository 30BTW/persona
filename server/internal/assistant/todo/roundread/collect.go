// Package layer (library) is declared in memo.go.
package roundread

import (
	"context"
	"sync"
	"sync/atomic"
)

// Collect evaluates fn over items with at most maxConcurrency concurrent workers and returns
// the non-skipped results in the exact order of items. Cancellation stops dispatching new work
// while letting already-started calls observe ctx. Any panic in a worker is re-panicked on the
// caller goroutine after active workers finish.
func Collect[T, R any](ctx context.Context, items []T, maxConcurrency int, fn func(context.Context, T) (R, bool)) []R {
	if len(items) == 0 {
		return nil
	}
	if len(items) == 1 || maxConcurrency <= 1 {
		var out []R
		for _, item := range items {
			if ctx.Err() != nil {
				break
			}
			if r, ok := fn(ctx, item); ok {
				out = append(out, r)
			}
		}
		return out
	}
	slots := make([]*R, len(items))
	workers := min(len(items), maxConcurrency)
	var next atomic.Int64
	var aborted atomic.Bool
	var panicMu sync.Mutex
	var panicVal any
	var panicked bool
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					aborted.Store(true)
					panicMu.Lock()
					if !panicked {
						panicked = true
						panicVal = r
					}
					panicMu.Unlock()
				}
			}()
			for {
				if ctx.Err() != nil || aborted.Load() {
					return
				}
				i := int(next.Add(1) - 1)
				if i >= len(items) {
					return
				}
				if r, ok := fn(ctx, items[i]); ok {
					slots[i] = &r
				}
			}
		}()
	}
	wg.Wait()
	if panicked {
		panic(panicVal)
	}
	var out []R
	for _, r := range slots {
		if r != nil {
			out = append(out, *r)
		}
	}
	return out
}
