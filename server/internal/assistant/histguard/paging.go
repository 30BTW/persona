package histguard

// MaxSegmentBackwardPages bounds how many backward pages a turn-bounded logical history read will fetch within
// one physical segment before yielding back to the caller with has_more=true.
const MaxSegmentBackwardPages = 8

// LogicalPageLimit returns the per-page item cap for a conversation history read.
func LogicalPageLimit(hasThrough, hasAfter bool, turns, limit int) int {
	switch {
	case hasThrough:
		return 1000
	case hasAfter:
		return 500
	case turns > 0:
		return 2000
	}
	if limit > 0 && limit <= 500 {
		return limit
	}
	return 80
}

// PageWindow computes the inclusive (from, through] durable sequence bounds and direction for a history page read.
func PageWindow(tailSeq int, after, fromParam, throughParam, before *int) (from, through int, newest, ok bool) {
	from, through, newest = 0, tailSeq, after == nil
	if after != nil {
		from = max(0, *after)
	}
	if throughParam != nil {
		f := 0
		if fromParam != nil {
			f = *fromParam
		}
		from, through, newest = max(0, f-1), *throughParam, false
	}
	if before != nil && *before > 0 {
		through = min(through, *before-1)
	}
	return from, through, newest, through >= from
}

// NormalizeBackwardToSeq closes a synthetic coverage gap when a backward source page omits to_seq and drops
// trailing non-item lines before reqBefore on an inner or frozen-segment page.
func NormalizeBackwardToSeq(to, reqBefore int, toSeqNil, innerOrFrozen bool) int {
	if toSeqNil && reqBefore > 1 && to < reqBefore-1 && innerOrFrozen {
		return reqBefore - 1
	}
	return to
}

// BackwardPageStep decides the next step after projecting one backward physical segment page inside
// logicalHistoryPage. It ensures turn-bounded reads keep paging backward within a segment that still has unread
// items (for example when a runtime omits from_seq and counts injected supervision rounds toward turns) instead
// of skipping over unread items into an older segment, and preserves has_more when older lines remain.
func BackwardPageStep(
	itemCount, limit, turns int,
	countPrompts func() int,
	inner, reqBefore, firstItemSeq int,
	sourceHasMore bool,
	from int,
	hasOlderSegments bool,
) (nextBefore int, continueInner, moreOlder, stopSegments bool) {
	segmentHasOlder := sourceHasMore || from > 0
	if itemCount >= limit {
		return 0, false, segmentHasOlder || hasOlderSegments, true
	}
	if turns > 0 && countPrompts != nil && countPrompts() >= min(turns, 10) {
		return 0, false, segmentHasOlder || hasOlderSegments, true
	}
	if !segmentHasOlder {
		return 0, false, false, false
	}
	// This segment still has unread older items. Never skip over them into an older segment:
	// keep paging backward within this segment for turn-bounded reads, or stop with has_more=true.
	if turns > 0 && inner+1 < MaxSegmentBackwardPages && firstItemSeq > 1 && (reqBefore == 0 || firstItemSeq < reqBefore) {
		return firstItemSeq, true, false, false
	}
	return 0, false, true, true
}

// PersistWithRetry saves a fetched history page and reconciles concurrent ErrConversationHistoryChanged outcomes:
//   - Same generation with a newer already-persisted tail: treats the stale tail as a no-op.
//   - Same generation otherwise: retries once against the latest stored snapshot with max(sourceRevision, latestRevision).
//   - Different generation (runtime rotated): invokes onRotated (mark dirty + wake sync) without surfacing log spam.
func PersistWithRetry[H any](
	previous H,
	sourceHistory string,
	tail bool,
	sourceRevision int64,
	save func(previous H, revision int64) error,
	loadLatest func() (latest H, history string, revision int64, ok bool),
	isChanged func(error) bool,
	isUnavailable func(error) bool,
	onRotated func(),
) error {
	err := save(previous, sourceRevision)
	if err == nil || (isUnavailable != nil && isUnavailable(err)) {
		return err
	}
	if isChanged != nil && isChanged(err) && loadLatest != nil {
		if latest, latestHistory, latestRevision, ok := loadLatest(); ok {
			if latestHistory == sourceHistory {
				if tail && sourceRevision != 0 && latestRevision > sourceRevision {
					return nil
				}
				retryErr := save(latest, max(sourceRevision, latestRevision))
				if retryErr == nil || isChanged(retryErr) || (isUnavailable != nil && isUnavailable(retryErr)) {
					return nil
				}
				return retryErr
			}
			if onRotated != nil {
				onRotated()
			}
			return nil
		}
	}
	return err
}
