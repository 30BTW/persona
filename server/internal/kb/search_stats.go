package kb

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// searchRunStats accumulates numbers for one top-level search. Its counters are atomic because directory probes and
// candidate reads run in parallel. It never stores a query, path or document text.
type searchRunStats struct {
	started time.Time

	waitSlotNS atomic.Int64
	indexNS    atomic.Int64
	walkNS     atomic.Int64
	scanNS     atomic.Int64
	readNS     atomic.Int64

	filesTotal                         atomic.Int64
	statChecked                        atomic.Int64
	indexExcluded                      atomic.Int64
	filesRead                          atomic.Int64
	diskReads, knownRebuilt, textGrant atomic.Int64
	matched                            atomic.Int64
	interrupted                        atomic.Bool
	// redactHidden is set when a caller-supplied path predicate can hide unauthorized or out-of-scope entries.
	// Enumeration and index-exclusion totals are then omitted (reported as zero): both depend on entries the caller
	// must not know about. Match/read counters are only incremented after that predicate admits a path.
	redactHidden bool
}

type searchRunStatsKey struct{}

func newSearchRunStats() *searchRunStats { return &searchRunStats{started: time.Now()} }

func contextWithSearchStats(ctx context.Context, stats *searchRunStats) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, searchRunStatsKey{}, stats)
}

func searchStatsFromContext(ctx context.Context) *searchRunStats {
	if ctx == nil {
		return nil
	}
	stats, _ := ctx.Value(searchRunStatsKey{}).(*searchRunStats)
	return stats
}

func (s *searchRunStats) waitSlotDone(start time.Time) {
	if s != nil {
		s.waitSlotNS.Add(time.Since(start).Nanoseconds())
	}
}

func (s *searchRunStats) indexDone(start time.Time) {
	if s != nil {
		s.indexNS.Add(time.Since(start).Nanoseconds())
	}
}

// walkDone records one directory-enumeration wait. Legacy searches have one main walk; tiered searches use
// walkRound because an enumeration round also includes the extra directories.
func (s *searchRunStats) walkDone(start time.Time, files int) {
	s.walkRound(time.Since(start), files)
}

// walkRound adds enumeration wall time and keeps the largest single-round file count. Fallback stages can walk the
// same archive again, so adding every round would misrepresent the archive's size; extra-directory entries belong
// to the current round's count supplied by the caller.
func (s *searchRunStats) walkRound(took time.Duration, files int) {
	if s == nil {
		return
	}
	s.walkNS.Add(took.Nanoseconds())
	n := int64(files)
	if s.redactHidden {
		n = 0
	}
	for {
		old := s.filesTotal.Load()
		if n <= old || s.filesTotal.CompareAndSwap(old, n) {
			break
		}
	}
}

func (s *searchRunStats) scanDone(start time.Time) {
	if s != nil {
		s.scanNS.Add(time.Since(start).Nanoseconds())
	}
}

func (s *searchRunStats) readDone(start time.Time, ok bool) {
	if s != nil {
		s.readNS.Add(time.Since(start).Nanoseconds())
		if ok {
			s.filesRead.Add(1)
		}
	}
}

func (s *searchRunStats) noteDiskRead() {
	if s != nil {
		s.diskReads.Add(1)
	}
}

func (s *searchRunStats) noteStat() {
	if s != nil {
		s.statChecked.Add(1)
	}
}

func (s *searchRunStats) noteIndexExcluded() {
	if s != nil && !s.redactHidden {
		s.indexExcluded.Add(1)
	}
}

// redactForVisibility keeps the request's slow-search counts independent of how many hidden entries the archive
// contains or whether those entries match the query. It must be called before the first directory walk.
func (s *searchRunStats) redactForVisibility() {
	if s != nil {
		s.redactHidden = true
	}
}

func (s *searchRunStats) visibilityRedacted() bool {
	return s != nil && s.redactHidden
}

func (s *searchRunStats) noteMatch() {
	if s != nil {
		s.matched.Add(1)
	}
}

func (s *searchRunStats) noteInterrupted() {
	if s != nil {
		s.interrupted.Store(true)
	}
}

// classifySearchAdmission explains a failure to acquire a scan slot. Only observed context errors become a cause.
func classifySearchAdmission(parent context.Context, err error) (reason, cause string) {
	switch {
	case errors.Is(err, context.Canceled):
		return kbwire.SearchStopCanceled, kbwire.SearchCauseCanceled
	case errors.Is(err, context.DeadlineExceeded):
		if parent.Err() != nil {
			return kbwire.SearchStopIncomplete, kbwire.SearchCauseDeadline
		}
		return kbwire.SearchStopQueueTimeout, kbwire.SearchCauseDeadline
	default:
		return kbwire.SearchStopIncomplete, kbwire.SearchCauseUnknown
	}
}

// classifySearchStop separates a completed search from an interrupted one. interrupted is set only when a scan loop
// actually observed its context at a boundary; a deadline firing after the last candidate does not turn a complete
// search into a partial one. An interruption with no recognized context error stays unknown rather than blaming load.
func classifySearchStop(ctxErr error, interrupted bool, hits int, truncated bool) (reason, cause string) {
	if interrupted {
		switch {
		case errors.Is(ctxErr, context.Canceled):
			return kbwire.SearchStopCanceled, kbwire.SearchCauseCanceled
		case errors.Is(ctxErr, context.DeadlineExceeded):
			if hits > 0 {
				return kbwire.SearchStopPartialResults, kbwire.SearchCauseDeadline
			}
			return kbwire.SearchStopScanTruncated, kbwire.SearchCauseDeadline
		default:
			return kbwire.SearchStopIncomplete, kbwire.SearchCauseUnknown
		}
	}
	if truncated {
		if hits > 0 {
			return kbwire.SearchStopResultLimit, kbwire.SearchCauseResultLimit
		}
		return kbwire.SearchStopIncomplete, kbwire.SearchCauseUnknown
	}
	return kbwire.SearchStopComplete, kbwire.SearchCauseNone
}

func searchMillis(ns *atomic.Int64) int64 { return ns.Load() / int64(time.Millisecond) }

// slowLine is deliberately a flat sequence of numeric fields plus two closed enums. It receives no query or paths.
func (s *searchRunStats) slowLine(hits, matched int, reason, cause string) string {
	reason = kbwire.NormalizeSearchStop(reason)
	cause = kbwire.NormalizeSearchCause(cause)
	return fmt.Sprintf("search: slow total_ms=%d wait_slot_ms=%d index_ms=%d walk_ms=%d scan_ms=%d read_ms=%d "+
		"files_total=%d index_excluded=%d stat_checked=%d files_read=%d hits=%d matched_candidates=%d "+
		"disk_reads=%d known_rebuilt=%d text_grant_bytes=%d budget_used=%d budget_limit=%d stop_reason=%s stop_cause=%s",
		time.Since(s.started).Milliseconds(), searchMillis(&s.waitSlotNS), searchMillis(&s.indexNS),
		searchMillis(&s.walkNS), searchMillis(&s.scanNS), searchMillis(&s.readNS),
		s.filesTotal.Load(), s.indexExcluded.Load(), s.statChecked.Load(), s.filesRead.Load(),
		hits, matched, s.diskReads.Load(), s.knownRebuilt.Load(), s.textGrant.Load(), processCacheBudget().used.Load(), processCacheBudget().limit, reason, cause)
}
