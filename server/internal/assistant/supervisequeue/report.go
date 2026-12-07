package supervisequeue

import (
	"slices"
	"sync"
	"time"
)

// FoldReportTime keeps the latest occurrence time when multiple reports share a queue slot.
// The original key supplies the time for older entries without a saved occurrence time.
func FoldReportTime(oldKey, newKey string, oldLatest, newLatest time.Time) time.Time {
	if oldKey == newKey {
		return laterReportTime(oldLatest, newLatest)
	}
	at := reportTime(newKey, newLatest)
	if at.IsZero() {
		return newLatest
	}
	return laterReportTime(reportTime(oldKey, oldLatest), at)
}

// StaleParkedReport reports whether the current park review already covers the report.
// Questions and delivery-association failures follow their own checks.
func StaleParkedReport(key string, latest, parkedAt time.Time, needsSeparateCheck, progressed bool) bool {
	if parkedAt.IsZero() || needsSeparateCheck || progressed {
		return false
	}
	at := reportTime(key, latest)
	return !at.IsZero() && !at.After(parkedAt)
}

func reportTime(key string, latest time.Time) time.Time {
	if !latest.IsZero() {
		return latest
	}
	at, _ := time.Parse(time.RFC3339Nano, key)
	return at
}

func laterReportTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// JoinReportEvidence appends distinct evidence to the older report's evidence up to the queue's limit.
func JoinReportEvidence(old, next []string) []string {
	evidence := slices.Clone(old)
	for _, item := range next {
		if !slices.Contains(evidence, item) && len(evidence) < 12 {
			evidence = append(evidence, item)
		}
	}
	return evidence
}

// ReportRate counts each session's recent reports. Its zero value is ready to use.
type ReportRate struct {
	mu   sync.Mutex
	seen map[[2]string][]time.Time
}

// Allow records a report at now if the session has made fewer than limit reports in the window.
func (r *ReportRate) Allow(machine, session string, now time.Time, limit int, window time.Duration) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[[2]string][]time.Time{}
	}
	key := [2]string{machine, session}
	kept := r.seen[key][:0]
	for _, at := range r.seen[key] {
		if now.Sub(at) < window {
			kept = append(kept, at)
		}
	}
	if len(kept) >= limit {
		r.seen[key] = kept
		return false
	}
	r.seen[key] = append(kept, now)
	for other, list := range r.seen {
		if other != key && (len(list) == 0 || now.Sub(list[len(list)-1]) >= window) {
			delete(r.seen, other)
		}
	}
	return true
}
