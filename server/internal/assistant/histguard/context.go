package histguard

import "context"

type liveReadKey struct{}

// WithLiveRead asks durable history reads to bypass the database cache and read the live source directly.
func WithLiveRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, liveReadKey{}, true)
}

// WithoutLiveRead restores durable history caching for child reads (such as retired frozen logical segments).
func WithoutLiveRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, liveReadKey{}, false)
}

// LiveRead reports whether ctx requests bypassing the durable history cache.
func LiveRead(ctx context.Context) bool {
	v, _ := ctx.Value(liveReadKey{}).(bool)
	return v
}

type frozenSegmentKey struct{}

type frozenSegmentSpec struct {
	history string
	end     int
}

// WithFrozenSegment marks ctx as reading an immutable retired logical segment within [1..end] under history.
func WithFrozenSegment(ctx context.Context, history string, end int) context.Context {
	return context.WithValue(ctx, frozenSegmentKey{}, frozenSegmentSpec{history: history, end: end})
}

// FrozenSegment returns the frozen segment generation and inclusive upper sequence bound carried by ctx.
func FrozenSegment(ctx context.Context) (history string, end int, ok bool) {
	v, ok := ctx.Value(frozenSegmentKey{}).(frozenSegmentSpec)
	return v.history, v.end, ok && v.history != "" && v.end > 0
}

// HasFrozenSegment reports whether ctx carries a frozen-segment read marker (regardless of end).
func HasFrozenSegment(ctx context.Context) bool {
	return ctx.Value(frozenSegmentKey{}) != nil
}

// FrozenCovered reports whether ctx targets a retired frozen segment whose verified generation matches history
// and whose durable coverage spans [0..end].
func FrozenCovered(ctx context.Context, history string, covers func(from, through int) bool) (int, bool) {
	frozenHistory, end, ok := FrozenSegment(ctx)
	if !ok || history != frozenHistory || covers == nil || !covers(0, end) {
		return 0, false
	}
	return end, true
}
