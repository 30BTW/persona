package kbhistory

import (
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

const (
	historyStallLimit = 6
	historyRetryLimit = 256
)

// scheduleRetry accounts for one deferred answer at the same checkpoint. A first or missing
// estimate proves nothing. After a source restart the estimate can jump far above the old low,
// so compare only adjacent observations. A decrease releases the chat for its next paced turn.
// Every answer consumes one of 256 attempts, even a decrease. Thus a sawtooth cannot run forever.
// Only a committed page or release from hard deferral starts a fresh budget.
func scheduleRetry(st *kbwire.HistoryState, remaining int64, now time.Time) bool {
	st.Retries++
	st.RetryAt = time.Time{}
	if remaining > 0 && remaining < st.RetryLast {
		st.Stalls = 0
	} else {
		st.Stalls++
	}
	st.RetryLast = remaining
	if st.Stalls >= historyStallLimit || st.Retries >= historyRetryLimit {
		return false
	}
	if st.Stalls > 0 {
		delay := min(5*time.Minute<<(st.Stalls-1), time.Hour)
		st.RetryAt = now.Add(delay).UTC()
	}
	return true
}

func clearRetry(st *kbwire.HistoryState) {
	st.Retries, st.RetryLast, st.Stalls, st.RetryAt = 0, 0, 0, time.Time{}
}

// nextHistoryWork scans one rotation, returning the earliest deadline only if nobody is ready.
// Deadlines are loaded from the chat checkpoints, never from the best-effort status mirror.
func nextHistoryWork(work []historyWork, start int, now time.Time) (int, time.Duration) {
	var earliest time.Time
	for offset := range work {
		i := (start + offset) % len(work)
		at := work[i].retryAt
		if !at.After(now) {
			return i, 0
		}
		if earliest.IsZero() || at.Before(earliest) {
			earliest = at
		}
	}
	return start, earliest.Sub(now)
}

// Ordinary gaps retain the entire checkpoint, including buffered context. The
// first resumed page must pass answered before the filter can emit any messages.
// Only an explicit exclusion invalidates the checkpoint. An empty, non-nil filter
// bypasses cached anchors and forces a fresh backward read under the selection.
func releaseDeferred(st *kbwire.HistoryState) {
	if st.DeferredReason == "visibility_excluded" {
		st.Cursor, st.Positions, st.Filter = "", nil, &kbwire.AnchorFilterState{}
	}
	st.State, st.LastError = kbwire.HistoryRunning, ""
	st.DeferredReason, st.DeferredFill = "", ""
	clearRetry(st)
}
