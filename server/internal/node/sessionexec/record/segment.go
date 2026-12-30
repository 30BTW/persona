package record

import "slices"

// SegmentInputReceiptCap bounds the accepted-input list persisted on a segment record: the newest receipts are kept.
const SegmentInputReceiptCap = 64

// AppendSegmentInput appends client to list unless it is empty or already present, keeping the newest
// SegmentInputReceiptCap entries. It never mutates list.
func AppendSegmentInput(list []string, client string) ([]string, bool) {
	if client == "" || slices.Contains(list, client) {
		return list, false
	}
	next := make([]string, 0, min(len(list)+1, SegmentInputReceiptCap))
	if len(list) >= SegmentInputReceiptCap {
		next = append(next, list[len(list)-(SegmentInputReceiptCap-1):]...)
	} else {
		next = append(next, list...)
	}
	return append(next, client), true
}

// MergeSegmentInputs returns the union of older then newer without sorting. Duplicates keep their first position and
// the result is bounded by the same cap as AppendSegmentInput. Neither input slice is shared or mutated.
func MergeSegmentInputs(older, newer []string) []string {
	var out []string
	for _, id := range older {
		out, _ = AppendSegmentInput(out, id)
	}
	for _, id := range newer {
		out, _ = AppendSegmentInput(out, id)
	}
	return out
}

// SegmentState is the storage projection a segment operation reads under the record lock. Found is false when the row
// is absent; the zero value is the state of a missing record.
type SegmentState struct {
	found     bool
	retired   bool
	minEpoch  int64
	retiredAt int64
}

// NewSegmentState builds a segment projection for a stored row.
func NewSegmentState(found, retired bool, minEpoch, retiredAt int64) SegmentState {
	return SegmentState{found: found, retired: retired, minEpoch: minEpoch, retiredAt: retiredAt}
}

// Found reports whether the segment's record exists.
func (s SegmentState) Found() bool { return s.found }

// Retired reports whether the segment is currently retired.
func (s SegmentState) Retired() bool { return s.retired }

// Stale reports whether epoch names a generation the record no longer accepts. An epoch of zero (an older manager) is
// never refused. An epoch below the minimum comes from a manager that lost its lease to an activation (a GC pause or a
// late packet), which the caller refuses as conversation_retired. A restore additionally cannot name an epoch below
// the one retirement recorded.
func (s SegmentState) Stale(epoch int64, restore bool) bool {
	return epoch > 0 && (epoch < s.minEpoch || restore && epoch < s.retiredAt)
}

// RetireEpoch returns the retirement high-water mark and whether epoch is below the current minimum fence. The
// retirement flag itself is a constant the caller sets; the fence comparison is the judgment this rule owns.
func RetireEpoch(epoch, minEpoch, retiredAt int64) (retiredAtOut int64, stale bool) {
	return max(retiredAt, epoch), SegmentState{minEpoch: minEpoch}.Stale(epoch, false)
}

// StaleModelFingerprint marks a model reset to the launcher default.
const StaleModelFingerprint = "launcher-default"

// ClearStaleModel reports whether the persisted model still names badModel on the same launcher (an empty launcher on
// either side matches). The cleared field values are constants the caller writes; the returned bit is the actual
// clear, never the row-existence bit.
func ClearStaleModel(model, launcher, rowLauncher, badModel string) bool {
	if model != badModel {
		return false
	}
	return launcher == "" || rowLauncher == "" || launcher == rowLauncher
}
