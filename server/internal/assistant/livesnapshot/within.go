package livesnapshot

import (
	"context"
	"time"
)

// digestWait is how long a read waits for a new knowledge digest while the last one is usable.
const digestWait = 300 * time.Millisecond

// Within is what read returns, when it does so within wait and before ctx ends. A later one runs on, so that what it
// leaves in its own caches is there for the next read.
func Within[T any](ctx context.Context, wait time.Duration, read func(context.Context) T) (got T, ok bool) {
	done := make(chan T, 1)
	go func() { done <- read(context.WithoutCancel(ctx)) }()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case got = <-done:
		return got, true
	case <-timer.C:
	case <-ctx.Done():
	}
	return got, false
}

// Digest is the knowledge digest for a new reading: the one read returns or, when that takes longer than digestWait,
// the one in last. A last reading older than stale is not used: then read has until ctx ends.
func Digest(ctx context.Context, last Reading, stale time.Duration, read func(context.Context) string) string {
	if last.snap == nil || time.Since(last.snap.Now) > stale {
		return read(ctx)
	}
	if digest, ok := Within(ctx, digestWait, read); ok {
		return digest
	}
	return last.snap.KB
}
