package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func visibleSegments(c *db.LogicalConversation) []conversationlog.Segment {
	out := make([]conversationlog.Segment, 0, len(c.Segments))
	for _, seg := range c.Segments {
		if seg.State == "active" || seg.State == "retired" {
			out = append(out, seg)
		}
	}
	return out
}

func logicalSegmentContext(ctx context.Context, seg conversationlog.Segment, strict bool) context.Context {
	if seg.FrozenEnd != nil {
		// Retired frozen segments cannot receive new sends or late native exports; keep durable history authoritative.
		ctx = context.WithValue(withoutLiveHistoryRead(ctx), views.InlineViewSourceKey{}, nil)
		if !strict && seg.State == "retired" && seg.SourceHistory != "" {
			return withFrozenSegmentRead(ctx, seg.SourceHistory, *seg.FrozenEnd)
		}
	}
	return ctx
}

// historySegments excludes pre-clear segments before any transcript or navigation source is read.
func historySegments(c *db.LogicalConversation, includeBeforeClear bool) []conversationlog.Segment {
	segs := visibleSegments(c)
	if c.ClearFloorOrdinal > 0 && !includeBeforeClear {
		segs = slices.DeleteFunc(segs, func(seg conversationlog.Segment) bool { return seg.Ordinal < c.ClearFloorOrdinal })
	}
	return segs
}

// observeReadSource records a newly discovered source history generation during a read path.
// Unchanged generations skip Postgres entirely to avoid needless transactions and NOWAIT locks;
// transient ErrConversationSwitchBusy contention during read-path metadata updates is treated
// as non-fatal because checkLogicalRead enforces snapshot consistency at the end of the read.
func observeReadSource(ctx context.Context, st logicalConversationStore, seg conversationlog.Segment, history string) error {
	if history == "" {
		return logicalRefusal(ctx, "missing_generation")
	}
	if seg.SourceHistory == history {
		return nil
	}
	err := st.ObserveConversationSource(ctx, seg.MachineID, seg.SessionID, history)
	if errors.Is(err, db.ErrConversationSwitchBusy) {
		return nil
	}
	return err
}

func (s *Service) physicalHistoryCall(ctx context.Context, machine, method string, p any, out any) error {
	ctx = context.WithValue(ctx, logicalSourceKey{}, true)
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	data, handled, err := s.historyCall(ctx, machine, method, raw)
	if !handled {
		data, err = s.logicalPhysical(readOnlyPhysical(ctx), machine, method, p)
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func (s *Service) logicalHistoryCall(ctx context.Context, st logicalConversationStore, c *db.LogicalConversation, method string, raw json.RawMessage) (json.RawMessage, error) {
	switch method {
	case proto.MethodSessionInputPreviews:
		return s.logicalInputPreviews(ctx, st, c, raw)
	case proto.MethodSessionItemsWindow:
		return s.logicalItemsWindow(ctx, st, c, raw)
	}
	var p historyParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if method == "session.item" || method == "session.image" {
		return s.logicalFullItem(ctx, c, method, p)
	}
	if method == DeviceAssistantHandoff {
		p.Turns, p.LazyImages = 6, true
		if p.SkipBackground {
			p.Turns = 10 // the page's most: the background rounds left out make room for the owner's
		}
		page, err := s.logicalHistoryPage(ctx, st, c, p)
		if err != nil {
			return nil, err
		}
		h := mainHandoff{Partial: page.Partial}
		if hs, ok := s.store().(conversationHistoryStore); ok {
			segs := historySegments(c, false)
			for i := len(segs) - 1; i >= 0; i-- {
				seg := segs[i]
				source, e := hs.ConversationHistory(ctx, seg.MachineID, seg.SessionID)
				if e != nil {
					return nil, e
				}
				if source != nil && source.SummaryKnown {
					h.Summary = source.Summary
					break
				}
			}
		}
		var rounds prompts.BackgroundRounds
		for _, it := range page.Items {
			background := rounds.In(it)
			if it.Kind != proto.KindText || (it.Role != "user" && it.Role != "assistant") {
				continue
			}
			if it.Stored != nil && !it.Stored.Complete {
				h.Partial = true
				continue
			}
			if p.SkipBackground && background {
				continue
			}
			text := strings.TrimSpace(transcript.StripInjected(it.Text))
			if text == "" {
				continue
			}
			h.Recent = append(h.Recent, struct {
				Role string `json:"role"`
				Text string `json:"text"`
			}{it.Role, clip(text, 800)})
		}
		return json.Marshal(boundLogicalHandoff(h))
	}
	if p.UserInputs {
		return s.logicalUserInputs(ctx, st, c, p)
	}
	page, err := s.logicalHistoryPage(ctx, st, c, p)
	if err != nil {
		return nil, err
	}
	return json.Marshal(page)
}

func (s *Service) logicalFullItem(ctx context.Context, c *db.LogicalConversation, method string, p historyParams) (json.RawMessage, error) {
	segs := visibleSegments(c)
	if len(segs) == 0 {
		return nil, logicalRefusal(ctx, "unavailable")
	}
	seg, source := segs[0], p.ItemID
	if id, item, ok := proto.ParseSegmentItemID(p.ItemID); ok {
		i := slices.IndexFunc(segs, func(candidate conversationlog.Segment) bool { return candidate.Ordinal > 1 && candidate.ID == id })
		if i < 0 {
			return nil, logicalRefusal(ctx, "private_segment")
		}
		seg, source = segs[i], item
	}
	st, ok := s.store().(logicalConversationStore)
	if !ok {
		return nil, logicalRefusal(ctx, "unavailable")
	}
	segCtx := logicalSegmentContext(ctx, seg, p.Strict)
	check := func() error {
		var tail historyPage
		if err := s.physicalHistoryCall(segCtx, seg.MachineID, DeviceSessionItems, map[string]any{"session_id": seg.SessionID, "limit": 1, "lazy_images": true, "strict_read": p.Strict}, &tail); err != nil {
			return err
		}
		if err := observeReadSource(ctx, st, seg, tail.History); err != nil {
			return err
		}
		return s.checkLogicalRead(ctx, st, c)
	}
	if err := check(); err != nil {
		return nil, err
	}
	params := map[string]any{"session_id": seg.SessionID, "item_id": source, "strict_read": p.Strict}
	// Fetch the item first even for images: prove it is inside the frozen public
	// range before fetching or returning its bytes through a scoped logical link.
	var it proto.Item
	if err := s.physicalHistoryCall(segCtx, seg.MachineID, "session.item", params, &it); err != nil {
		return nil, err
	}
	projected, ok, err := seg.Project(it, c.MachineID, c.SessionID, c.History)
	if err != nil {
		return nil, err
	}
	if !ok || projected.ID != p.ItemID {
		return nil, logicalRefusal(ctx, "private_segment")
	}
	projected.RetiredSegment = projected.RetiredSegment || seg.State == "retired"
	if method == "session.image" {
		var image proto.Image
		params["preview"] = p.Preview
		if err := s.physicalHistoryCall(segCtx, seg.MachineID, method, params, &image); err != nil {
			return nil, err
		}
		if err := check(); err != nil {
			return nil, err
		}
		return json.Marshal(image)
	}
	if err := check(); err != nil {
		return nil, err
	}
	return json.Marshal(projected)
}

func logicalPageLimit(p historyParams) int {
	return histguard.LogicalPageLimit(p.Through != nil, p.After != nil, p.Turns, p.Limit)
}

func mergeLogicalSpan(coverage []conversationlog.Range, end int, seg conversationlog.Segment, from, to int) ([]conversationlog.Range, int, error) {
	a, b, err := seg.Span(from, to)
	if err != nil {
		return coverage, end, err
	}
	var r conversationlog.Range
	r.From, r.Through = a, b
	return conversationlog.MergeRanges(coverage, r), max(end, b), nil
}

// Physical line intervals, not normalized-item counts, compose the public cursor.
// A second read of the root detects activation or source rewrites during a page.
func (s *Service) logicalHistoryPage(ctx context.Context, st logicalConversationStore, c *db.LogicalConversation, p historyParams) (historyPage, error) {
	page := historyPage{History: c.History, Items: []proto.Item{}, ClearFloorSeq: c.ClearFloorSeq}
	segs := historySegments(c, p.IncludeBeforeClear)
	floor := 0
	if c.ClearFloorSeq != nil && !p.IncludeBeforeClear {
		floor = *c.ClearFloorSeq
		if p.After != nil {
			after := max(*p.After, floor)
			p.After = &after
		}
	}
	forward := p.After != nil || p.Through != nil
	if !forward {
		for i, j := 0, len(segs)-1; i < j; i, j = i+1, j-1 {
			segs[i], segs[j] = segs[j], segs[i]
		}
	}
	limit := logicalPageLimit(p)
	var coverage []conversationlog.Range
	end := floor
	moreSource, moreOlder := false, false
	strictQueried := 0
	allStrict := p.Strict
	var committedToSeq *int
	coveragePartial := false
	payloadIncomplete := false
	for index, seg := range segs {
		if p.Before != nil && *p.Before > 0 && seg.Offset >= *p.Before {
			continue
		}
		if p.Through != nil && seg.Offset >= *p.Through {
			continue
		}
		if p.Through != nil && seg.FrozenEnd != nil && seg.Offset+*seg.FrozenEnd < max(1, intValue(p.From)) {
			continue
		}
		if p.After != nil && seg.FrozenEnd != nil && seg.Offset+*seg.FrozenEnd <= *p.After {
			continue
		}
		if seg.FrozenEnd != nil && *seg.FrozenEnd == 0 {
			var err error
			coverage, end, err = mergeLogicalSpan(coverage, end, seg, 0, 0)
			if err != nil {
				return page, err
			}
			continue
		}
		params := map[string]any{"session_id": seg.SessionID, "limit": limit, "lazy_images": p.LazyImages, "strict_read": p.Strict}
		if p.After != nil {
			params["after_seq"] = max(0, *p.After-seg.Offset)
		}
		if p.Through != nil {
			params["from_seq"] = max(1, intValue(p.From)-seg.Offset)
			params["through_seq"] = max(0, *p.Through-seg.Offset)
		}
		if p.Before != nil && *p.Before > 0 {
			params["before_seq"] = max(1, *p.Before-seg.Offset)
		}
		if seg.FrozenEnd != nil {
			if forward {
				params["from_seq"] = max(1, intValue(p.After)+1-seg.Offset)
				if p.Through != nil {
					params["from_seq"] = max(1, intValue(p.From)-seg.Offset)
				}
				params["through_seq"] = *seg.FrozenEnd
				if p.Through != nil {
					params["through_seq"] = min(*seg.FrozenEnd, max(0, *p.Through-seg.Offset))
				}
				delete(params, "after_seq")
			} else {
				before := *seg.FrozenEnd + 1
				if v, ok := params["before_seq"].(int); ok {
					before = min(before, v)
				}
				params["before_seq"] = before
			}
		}
		if p.Turns > 0 && !forward {
			params["turns"] = min(p.Turns, 10)
		}
		segCtx := logicalSegmentContext(ctx, seg, p.Strict)
		stopSegments := false
		for inner := 0; inner < histguard.MaxSegmentBackwardPages; inner++ {
			reqBefore, _ := params["before_seq"].(int)
			segMeta := &historyPageMeta{}
			innerCtx := withHistoryPageMeta(segCtx, segMeta)
			var source historyPage
			if err := s.physicalHistoryCall(innerCtx, seg.MachineID, DeviceSessionItems, params, &source); err != nil {
				if isMissingTranscriptErr(err) && s.isUnwrittenSegmentReadable(ctx, c, seg) {
					var spanErr error
					coverage, end, spanErr = mergeLogicalSpan(coverage, end, seg, 0, 0)
					if spanErr != nil {
						return page, spanErr
					}
					break
				}
				return page, err
			}
			// A raw range can omit its generation. In a frozen segment, a newer source can supply a verified
			// continuation so a cursor from a detached window can still page forward through that segment.
			if source.History == "" && p.After != nil && seg.FrozenEnd != nil {
				from := max(1, *p.After+1-seg.Offset)
				through := from + min(*seg.FrozenEnd-from, 2*proto.MaxWindowRadius)
				scoped := proto.ItemsWindowRequest{SessionID: proto.NavigationSessionID(seg.SessionID), FromSeq: from, ThroughSeq: through, BeforeSeq: *seg.FrozenEnd + 1}
				var window proto.ItemsWindow
				if err := s.physicalHistoryCall(innerCtx, seg.MachineID, proto.MethodSessionItemsWindow, scoped, &window); err == nil && window.Matches(scoped) {
					source = historyPage{Items: window.Items, History: window.History, FromSeq: &window.FromSeq, ToSeq: &window.ToSeq, MoreAfter: window.MoreAfter}
				}
			}
			if source.History == "" {
				if len(source.Items) == 0 && intValue(source.ToSeq) == 0 && s.isUnwrittenSegmentReadable(ctx, c, seg) {
					var spanErr error
					coverage, end, spanErr = mergeLogicalSpan(coverage, end, seg, 0, 0)
					if spanErr != nil {
						return page, spanErr
					}
					break
				}
				return page, logicalRefusal(ctx, "missing_generation")
			}
			if source.Partial {
				// Never let a degraded durable fallback overwrite a segment's observed source
				// generation or project items from a mismatched/stale generation.
				if seg.SourceHistory != "" && source.History != seg.SourceHistory {
					return page, logicalRefusal(ctx, "unavailable")
				}
			} else if err := observeReadSource(ctx, st, seg, source.History); err != nil {
				return page, err
			}
			strictQueried++
			allStrict = allStrict && source.StrictRead
			// A fold must be built after combining segments, never imported as source data.
			for _, it := range source.Items {
				if !forward && inner > 0 && reqBefore > 0 && it.Seq >= reqBefore {
					continue
				}
				projected, ok, err := seg.Project(it, c.MachineID, c.SessionID, c.History)
				if err != nil {
					return page, err
				}
				if !ok {
					continue
				}
				if p.After != nil && projected.Seq <= *p.After || p.Before != nil && *p.Before > 0 && projected.Seq >= *p.Before || p.Through != nil && (projected.Seq < intValue(p.From) || projected.Seq > *p.Through) {
					continue
				}
				if seg.State == "retired" {
					projected.RetiredSegment = true
				}
				page.Items = append(page.Items, projected)
			}
			sourceHasMore := source.HasMore != nil && *source.HasMore
			from, to := intValue(source.FromSeq), intValue(source.ToSeq)
			if source.ToSeq == nil {
				for _, it := range source.Items {
					to = max(to, it.Seq)
				}
			}
			if !forward && source.FromSeq == nil && (source.HasMore == nil || *source.HasMore) {
				if len(source.Items) > 0 {
					from = max(0, source.Items[0].Seq-1)
				} else if sourceHasMore {
					from = to
				}
			}
			if !forward {
				to = histguard.NormalizeBackwardToSeq(to, reqBefore, source.ToSeq == nil, inner > 0 || seg.FrozenEnd != nil)
			}
			var err error
			coverage, end, err = mergeLogicalSpan(coverage, end, seg, from, to)
			if err != nil {
				return page, err
			}
			if !forward && (p.Before == nil || *p.Before <= 0) && index == 0 && inner == 0 && seg.FrozenEnd == nil &&
				source.CommittedToSeq != nil && *source.CommittedToSeq >= 0 {
				projectedCommitted := seg.Offset + *source.CommittedToSeq
				committedToSeq = &projectedCommitted
			}
			if seg.FrozenEnd != nil {
				segEnd := seg.Offset + *seg.FrozenEnd
				if p.Through != nil {
					segEnd = min(segEnd, *p.Through)
				}
				end = max(end, segEnd)
			}
			page.Partial = page.Partial || source.Partial
			page.Fallback = page.Fallback || source.Fallback
			coveragePartial = coveragePartial || source.Fallback || (source.Partial && (!segMeta.observed || segMeta.coveragePartial))
			payloadIncomplete = payloadIncomplete || (segMeta.observed && segMeta.payloadIncomplete)
			moreSource = moreSource || source.MoreAfter || source.More
			if forward {
				if (p.After != nil || p.Through != nil) && seg.FrozenEnd != nil && (source.MoreAfter || source.More) {
					stopSegments = true
					break // finish this segment before advancing to its successor
				}
				if len(page.Items) >= limit && p.Turns <= 0 {
					moreSource = moreSource || index+1 < len(segs)
					stopSegments = true
				}
				break
			}
			firstSeq := 0
			if len(source.Items) > 0 {
				firstSeq = source.Items[0].Seq
			}
			nextBefore, continueInner, segMoreOlder, stop := histguard.BackwardPageStep(
				len(page.Items), limit, p.Turns,
				func() int {
					seen := 0
					for _, it := range page.Items {
						if transcript.IsPagePrompt(it) {
							seen++
						}
					}
					return seen
				},
				inner, reqBefore, firstSeq, sourceHasMore, from, index+1 < len(segs),
			)
			moreOlder = moreOlder || segMoreOlder
			if continueInner {
				params["before_seq"] = nextBefore
				continue
			}
			stopSegments = stop
			break
		}
		if stopSegments {
			break
		}
	}
	sort.SliceStable(page.Items, func(i, j int) bool { return page.Items[i].Seq < page.Items[j].Seq })
	trimmedFront := false
	if len(page.Items) > limit {
		if forward {
			last := limit
			for last < len(page.Items) && page.Items[last].Seq == page.Items[last-1].Seq {
				last++
			}
			page.Items = page.Items[:last]
		} else {
			first := len(page.Items) - limit
			for first > 0 && page.Items[first].Seq == page.Items[first-1].Seq {
				first--
			}
			trimmedFront = first > 0
			page.Items = page.Items[first:]
		}
	}
	if p.Turns > 0 && !forward {
		first, seen := len(page.Items), 0
		for first > 0 && seen < min(p.Turns, 10) {
			first--
			if transcript.IsPagePrompt(page.Items[first]) {
				seen++
			}
		}
		for first > 0 && page.Items[first].Seq == page.Items[first-1].Seq {
			first--
		}
		if first > 0 {
			trimmedFront = true
		}
		page.Items = page.Items[first:]
	}
	from, to := floor, end
	if len(coverage) > 0 {
		from = coverage[0].From
		to = coverage[len(coverage)-1].Through
	}
	if p.After != nil {
		from = max(from, *p.After)
	}
	if p.Through != nil {
		from = max(from, intValue(p.From)-1)
		to = min(to, *p.Through)
	}
	if p.Before != nil && *p.Before > 0 {
		to = min(to, *p.Before-1)
	}
	if forward && len(page.Items) > 0 && len(page.Items) >= limit {
		to = min(to, page.Items[len(page.Items)-1].Seq)
	}
	if trimmedFront && len(page.Items) > 0 {
		from = max(from, page.Items[0].Seq-1)
	}
	if to < from {
		to = from
	}
	page.ToSeq = &to
	if forward || p.Strict || c.ClearFloorSeq != nil {
		page.FromSeq = &from
	}
	if p.Strict && strictQueried > 0 && allStrict {
		page.StrictRead = true
	}
	if committedToSeq != nil && *committedToSeq < to {
		page.CommittedToSeq = committedToSeq
	}
	logicalCoverageGap := !conversationlog.Covers(coverage, from, to)
	page.Partial = page.Partial || logicalCoverageGap
	coveragePartial = coveragePartial || logicalCoverageGap
	if forward {
		page.MoreAfter = moreSource || to < end
	} else {
		more := from > floor || moreOlder
		page.HasMore = &more
	}
	if p.Through != nil {
		page.More = page.MoreAfter
		page.MoreAfter = false
	}
	page.Items = finalizeHistoryItems(page.Items, p)
	if err := s.checkLogicalRead(ctx, st, c); err != nil {
		return page, err
	}
	recordHistoryPageMeta(ctx, coveragePartial || page.Fallback, payloadIncomplete)
	return page, nil
}

func (s *Service) checkLogicalRead(ctx context.Context, st logicalConversationStore, c *db.LogicalConversation) error {
	latest, err := st.LogicalConversation(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return err
	}
	if latest == nil || latest.Deleted {
		return db.ErrConversationDeleted
	}
	// Preparing a switch freezes the active source before activation moves epoch or history.
	if latest.Epoch != c.Epoch || latest.History != c.History ||
		!slices.EqualFunc(visibleSegments(c), visibleSegments(latest), func(a, b conversationlog.Segment) bool {
			return a.ID == b.ID && a.Offset == b.Offset && (a.FrozenEnd == nil) == (b.FrozenEnd == nil) &&
				intValue(a.FrozenEnd) == intValue(b.FrozenEnd)
		}) {
		s.logicalChanged()
		return db.ErrConversationHistoryChanged
	}
	return nil
}

func (s *Service) logicalUserInputs(ctx context.Context, st logicalConversationStore, c *db.LogicalConversation, p historyParams) (json.RawMessage, error) {
	out := proto.UserInputIndex{History: c.History, Inputs: []proto.UserInputPosition{}, ClearFloorSeq: c.ClearFloorSeq}
	for _, seg := range historySegments(c, p.IncludeBeforeClear) {
		if seg.FrozenEnd != nil && *seg.FrozenEnd == 0 {
			continue
		}
		params := map[string]any{"session_id": seg.SessionID, "user_inputs": true}
		if p.MetaOnly {
			params["meta_only"] = true
		}
		if p.Highlights {
			params["highlights"] = true
			if len(p.PendingToolUseIDs) > 0 {
				params["pending_tool_use_ids"] = p.PendingToolUseIDs
			}
			if segStars := views.SegmentStarredItemIDs(seg, p.StarredItemIDs); len(segStars) > 0 {
				params["starred_item_ids"] = segStars
			}
		}
		if seg.FrozenEnd != nil {
			// Scope excerpts as well as positions. The final visible input can have a reply in the private tail.
			params["before_seq"] = *seg.FrozenEnd + 1
		}
		segCtx := ctx
		if seg.FrozenEnd != nil {
			segCtx = withoutLiveHistoryRead(ctx)
		}
		var source proto.UserInputIndex
		if err := s.physicalHistoryCall(segCtx, seg.MachineID, DeviceSessionItems, params, &source); err != nil {
			if isMissingTranscriptErr(err) && s.isUnwrittenSegmentReadable(ctx, c, seg) {
				continue
			}
			return nil, err
		}
		if source.Total != len(source.Inputs) || source.Inputs == nil {
			return nil, errors.New("incomplete source input positions")
		}
		if source.History != "" {
			if err := observeReadSource(ctx, st, seg, source.History); err != nil {
				return nil, err
			}
		}
		for _, it := range source.Inputs {
			// Older nodes ignore the boundary and send positions alone.
			if seg.FrozenEnd != nil && it.Seq > *seg.FrozenEnd {
				continue
			}
			if p.MetaOnly {
				it = it.WithoutExcerpts()
			}
			seq, err := seg.Seq(it.Seq)
			if err != nil {
				return nil, err
			}
			it.ID, it.Seq = seg.ItemID(it.ID), seq
			out.Inputs = append(out.Inputs, it)
		}
	}
	if err := s.checkLogicalRead(ctx, st, c); err != nil {
		return nil, err
	}
	out.Total = len(out.Inputs)
	return json.Marshal(out)
}
