package relay

import (
	"cmp"
	"slices"
)

// Merging is how two writers' changes of the same message are told apart, and in which order messages wait.
type Merging[M any] interface {
	// Key is what msg keeps through every change while it waits for to.
	Key(to string, msg M) string
	Clone(queue []M) []M
	// Equal and EqualAll compare all of a message, and of a queue. Same leaves out what was noted on it since.
	Equal(a, b M) bool
	EqualAll(a, b []M) bool
	Same(a, b M) bool
	Tried(msg M) bool
	Tier(msg M) int
}

// MergeLines makes the changes from base to target on fresh, which another writer stored meanwhile. sending has the
// receivers whose head in target is on its way: that stays the first.
func MergeLines[M any](base, target, fresh Lines[M], how Merging[M], sending map[string]bool) Lines[M] {
	var out Lines[M]
	out.store(mergeQueues(base.queuesOf(), target.queuesOf(), fresh.queuesOf(), how, func(to string, a, b, c []M) []M {
		return mergeQueue(a, b, c, func(m M) string { return how.Key(to, m) }, how.Equal, how.Same, how.Tried, sending[to], how.Tier)
	}))
	return out
}

// MergeQuiet is MergeLines for quiet messages, which keep the order they came in.
func MergeQuiet[M any](base, target, fresh map[string][]M, how Merging[M]) map[string][]M {
	return mergeQueues(base, target, fresh, how, func(to string, a, b, c []M) []M {
		return mergeQueue(a, b, c, func(m M) string { return how.Key(to, m) }, how.Equal, how.Same, nil, false, nil)
	})
}

// mergeQueues rebuilds only the queues changed by the local writer.
func mergeQueues[M any](base, target, fresh map[string][]M, how Merging[M], merge func(to string, base, target, fresh []M) []M) map[string][]M {
	out := make(map[string][]M, len(fresh))
	for k, v := range fresh {
		out[k] = how.Clone(v)
	}
	apply := func(k string, before, after []M) {
		if q := merge(k, before, after, out[k]); len(q) != 0 {
			out[k] = q
		} else {
			delete(out, k)
		}
	}
	for k, before := range base {
		if after := target[k]; !how.EqualAll(slices.Clone(before), slices.Clone(after)) {
			apply(k, before, after)
		}
	}
	for k, after := range target {
		if _, existed := base[k]; !existed {
			apply(k, nil, after)
		}
	}
	return out
}

// mergeQueue replays per-message additions, updates, and removals from (base -> target) onto fresh,
// preserving priority tier ordering (lower tier first), FIFO order within each tier, and any pinned
// in-flight head at index 0. pinTargetHead reserves target[0] for an active drain whose attempt fields
// have not been persisted yet. Without isHeadPinned and tierOf the order is the one the messages came in.
func mergeQueue[M any](
	base, target, fresh []M,
	keyOf func(M) string,
	equal func(a, b M) bool,
	sameContent func(a, b M) bool,
	isHeadPinned func(M) bool,
	pinTargetHead bool,
	tierOf func(M) int,
) []M {
	baseIdx := make(map[string]M, len(base))
	for _, m := range base {
		baseIdx[keyOf(m)] = m
	}
	targetIdx := make(map[string]M, len(target))
	for _, m := range target {
		targetIdx[keyOf(m)] = m
	}
	out := make([]M, 0, len(fresh)+len(target))
	seen := make(map[string]bool, len(fresh)+len(target))
	for _, fm := range fresh {
		k := keyOf(fm)
		bm, hadBase := baseIdx[k]
		tm, hasTarget := targetIdx[k]
		if hadBase && !hasTarget && sameContent(bm, fm) {
			continue // remove only the content generation our mutation selected
		}
		seen[k] = true
		if hadBase && hasTarget && !equal(bm, tm) && equal(bm, fm) {
			// A newer write under this ID owns its content and attempt state.
			out = append(out, tm)
		} else {
			out = append(out, fm)
		}
	}
	for _, tm := range target {
		k := keyOf(tm)
		if _, hadBase := baseIdx[k]; !hadBase && !seen[k] {
			out = append(out, tm)
			seen[k] = true
		}
	}
	if len(out) <= 1 {
		return out
	}
	targetHeadAtFront := false
	if pinTargetHead && len(target) > 0 {
		headKey := keyOf(target[0])
		for i := range out {
			if keyOf(out[i]) == headKey {
				if i > 0 {
					head := out[i]
					copy(out[1:i+1], out[:i])
					out[0] = head
				}
				targetHeadAtFront = true
				break
			}
		}
	}
	if !targetHeadAtFront && isHeadPinned != nil && len(target) > 0 && isHeadPinned(target[0]) && !isHeadPinned(out[0]) {
		headKey := keyOf(target[0])
		for i := 1; i < len(out); i++ {
			if keyOf(out[i]) == headKey {
				head := out[i]
				copy(out[1:i+1], out[:i])
				out[0] = head
				break
			}
		}
	}
	start := 0
	if targetHeadAtFront || isHeadPinned != nil && isHeadPinned(out[0]) {
		start = 1
	}
	if len(out) > start+1 && tierOf != nil {
		slices.SortStableFunc(out[start:], func(a, b M) int {
			return cmp.Compare(tierOf(a), tierOf(b))
		})
	}
	return out
}
