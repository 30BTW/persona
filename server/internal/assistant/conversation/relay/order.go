package relay

import (
	"cmp"
	"slices"
)

// Insert is queue with msg in its place: behind what waits with the same tier or a lower one, which goes first. pinned
// keeps the first message where it is. queue is not changed.
func Insert[M any](queue []M, msg M, pinned bool, tierOf func(M) int) []M {
	return Order(append(slices.Clip(queue), msg), pinned, tierOf)
}

// Order is queue by tier, the lowest first, and in the order it had within one. pinned keeps the first message where it
// is. queue is not changed.
func Order[M any](queue []M, pinned bool, tierOf func(M) int) []M {
	out := slices.Clone(queue)
	rest := out
	if pinned && len(out) > 0 {
		rest = out[1:]
	}
	slices.SortStableFunc(rest, func(a, b M) int { return cmp.Compare(tierOf(a), tierOf(b)) })
	return out
}
