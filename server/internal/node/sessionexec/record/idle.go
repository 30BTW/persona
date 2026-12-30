//persona:layer library
package record

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modelretry/httpstatus"
	"github.com/nwverse/persona/server/internal/proto"
)

// RetryDelay is how long after a transient failure a retryable generation stays eligible.
const RetryDelay = 5 * time.Minute

// transientFailureMarkers are provider/runtime errors worth one later retry. The match is
// case-insensitive against the recorded compaction error.
var transientFailureMarkers = []string{
	"summarization produced empty response", "upstream", "timeout", "deadline exceeded",
	"overloaded", "connection reset", "eof", "bad gateway",
}

// RetryEligible reports whether a failed compaction generation is a transient failure worth one later retry.
// It is a pure classification so the persistence state and the gate share one rule.
func RetryEligible(retried bool, attemptStartedAt time.Time, run *proto.Compaction, now time.Time) bool {
	if retried || attemptStartedAt.IsZero() || run == nil || run.State != proto.CompactionFailed ||
		!run.StartedAt.Equal(attemptStartedAt) || run.FinishedAt == nil || now.Sub(*run.FinishedAt) < RetryDelay {
		return false
	}
	failure := strings.ToLower(run.Error)
	if httpstatus.Has(failure, "502", "503", "504", "529") {
		return true
	}
	for _, marker := range transientFailureMarkers {
		if strings.Contains(failure, marker) {
			return true
		}
	}
	return false
}

// AgyIdleObservation is one external idle-compaction marker mutation requested by the agy compactor.
// Its constructors name the distinct meanings: markers cleared after progress, a successful
// compaction watermark, or a permanent unreadable-session failure.
type AgyIdleObservation struct {
	clearUnreadable bool
	clearCompacted  bool
	setUnreadable   bool
	setCompacted    bool
	unreadableAt    time.Time
	compactedAt     time.Time
}

// ClearAgyIdleMarkers clears the requested presence bits after the session advanced or became idle.
func ClearAgyIdleMarkers(clearUnreadable, clearCompacted bool) AgyIdleObservation {
	return AgyIdleObservation{clearUnreadable: clearUnreadable, clearCompacted: clearCompacted}
}

// MarkAgyIdleCompacted records a successful compaction at its row time.
func MarkAgyIdleCompacted(at time.Time) AgyIdleObservation {
	return AgyIdleObservation{setCompacted: true, compactedAt: at}
}

// MarkAgyIdleUnreadable records a permanent unreadable-session failure at its row time.
func MarkAgyIdleUnreadable(at time.Time) AgyIdleObservation {
	return AgyIdleObservation{setUnreadable: true, unreadableAt: at}
}

func (o AgyIdleObservation) ClearsUnreadable() bool { return o.clearUnreadable }
func (o AgyIdleObservation) ClearsCompacted() bool  { return o.clearCompacted }
func (o AgyIdleObservation) SetsUnreadable() bool   { return o.setUnreadable }
func (o AgyIdleObservation) SetsCompacted() bool    { return o.setCompacted }

// AgyIdleMarkers are the two durable per-session watermarks in their domain form. A zero time with the
// matching presence bit set is a real timestamp value, not an absent marker.
type AgyIdleMarkers struct {
	unreadable   bool
	compacted    bool
	unreadableAt time.Time
	compactedAt  time.Time
}

func (m AgyIdleMarkers) Unreadable() bool        { return m.unreadable }
func (m AgyIdleMarkers) Compacted() bool         { return m.compacted }
func (m AgyIdleMarkers) UnreadableAt() time.Time { return m.unreadableAt }
func (m AgyIdleMarkers) CompactedAt() time.Time  { return m.compactedAt }

// NewAgyIdleMarkers rebuilds markers from the persisted row times; a nil pointer means that marker
// is absent, while a non-nil zero time is still a present marker.
func NewAgyIdleMarkers(unreadableAt, compactedAt *time.Time) AgyIdleMarkers {
	var m AgyIdleMarkers
	if unreadableAt != nil {
		m.unreadable, m.unreadableAt = true, *unreadableAt
	}
	if compactedAt != nil {
		m.compacted, m.compactedAt = true, *compactedAt
	}
	return m
}

// Observe applies the clear bits first and then the set bits, reporting whether any marker changed.
// Clearing and setting the same value in one observation still counts as a change.
func (m AgyIdleMarkers) Observe(o AgyIdleObservation) (next AgyIdleMarkers, changed bool) {
	next = m
	if o.clearUnreadable && next.unreadable {
		next.unreadable = false
		next.unreadableAt = time.Time{}
		changed = true
	}
	if o.clearCompacted && next.compacted {
		next.compacted = false
		next.compactedAt = time.Time{}
		changed = true
	}
	if o.setUnreadable && (!next.unreadable || !next.unreadableAt.Equal(o.unreadableAt)) {
		next.unreadable = true
		next.unreadableAt = o.unreadableAt
		changed = true
	}
	if o.setCompacted && (!next.compacted || !next.compactedAt.Equal(o.compactedAt)) {
		next.compacted = true
		next.compactedAt = o.compactedAt
		changed = true
	}
	return next, changed
}
