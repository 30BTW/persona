package echomatch

import "time"

// ApplyQueuedStatus computes the next unmatched queued status timestamps for an echo record.
// When markConsumed is true, Send-now consumption supersedes any racing queued withdrawal.
// When markConsumed is false, a withdrawal is recorded only if neither consumed nor withdrawn.
func ApplyQueuedStatus(line string, withdrawn, consumed time.Time, markConsumed bool, at time.Time) (nextWithdrawn, nextConsumed time.Time, changed, matchedLine bool) {
	if line != "" {
		return withdrawn, consumed, false, true
	}
	if markConsumed {
		if withdrawn.IsZero() && !consumed.IsZero() {
			return withdrawn, consumed, false, false
		}
		if consumed.IsZero() {
			consumed = at
		}
		return time.Time{}, consumed, true, false
	}
	if !consumed.IsZero() || !withdrawn.IsZero() {
		return withdrawn, consumed, false, false
	}
	return at, consumed, true, false
}

// MergeQueuedStatus reconciles incoming withdrawal/consumption timestamps onto an existing echo record.
// A transcript line match wins over queued consumption; for unmatched records, Send-now consumption
// supersedes any queued withdrawal.
func MergeQueuedStatus(curLine string, curWithdrawn, curConsumed time.Time, incLine string, incWithdrawn, incConsumed time.Time) (nextWithdrawn, nextConsumed time.Time) {
	if curLine == "" && !incConsumed.IsZero() {
		if curConsumed.IsZero() {
			curConsumed = incConsumed
		}
		curWithdrawn = time.Time{}
	}
	if curWithdrawn.IsZero() && curConsumed.IsZero() && !incWithdrawn.IsZero() && (curLine == "" || incLine != "") {
		curWithdrawn = incWithdrawn
	}
	return curWithdrawn, curConsumed
}

// NormalizeQueuedWithdrawn clears any stale queued withdrawal when an unmatched record is marked consumed.
func NormalizeQueuedWithdrawn(line string, withdrawn, consumed time.Time) time.Time {
	if line == "" && !consumed.IsZero() {
		return time.Time{}
	}
	return withdrawn
}
