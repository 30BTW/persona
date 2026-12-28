package historyadapt

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func positionsOf(ps *history.PositionState) *stepPositions {
	if ps == nil {
		return nil
	}
	v := &stepPositions{PositionState: *ps}
	v.PositionState.Anchors = nil
	for _, a := range ps.Anchors {
		kind := "mention"
		if a.Mine {
			kind = "mine"
		}
		v.Anchors = append(v.Anchors, stepAnchor{PositionAnchor: a, Kind: kind})
	}
	return v
}

func (v *stepPositions) kind(pos int64) string {
	i, ok := slices.BinarySearchFunc(v.Anchors, pos, func(a stepAnchor, p int64) int { return cmp.Compare(a.Pos, p) })
	if !ok {
		return ""
	}
	return v.Anchors[i].Kind
}

// Reactions are distinguished by the original search hit in the existing
// source cache. A position alone cannot establish one.
func (c *boundChat) projectPositions(ps *history.PositionState) *stepPositions {
	v := positionsOf(ps)
	if v != nil {
		for i, a := range v.Anchors {
			hit := c.hits[a.Pos]
			if !a.Mine && !a.MentionChecked && !hit.Mention && hit.Message != nil && c.reacted(*hit.Message) {
				v.Anchors[i].Kind = "reaction"
			}
		}
	}
	return v
}

func (v *stepPositions) saved() *history.PositionState {
	if v == nil {
		return nil
	}
	ps := v.PositionState
	for _, a := range v.Anchors {
		ps.Anchors = append(ps.Anchors, a.PositionAnchor)
	}
	return &ps
}

func copyPositions(ps *history.PositionState) *history.PositionState {
	if ps == nil {
		return &history.PositionState{}
	}
	out := *ps
	out.Anchors = slices.Clone(ps.Anchors)
	out.Dropped = slices.Clone(ps.Dropped)
	out.Have = slices.Clone(ps.Have)
	out.Edges = maps.Clone(ps.Edges)
	return &out
}

func anchorIndex(ps *history.PositionState, pos int64) (int, bool) {
	return slices.BinarySearchFunc(ps.Anchors, pos, func(a history.PositionAnchor, p int64) int { return cmp.Compare(a.Pos, p) })
}

// A full page can extend the windows just like search. Owner hits have
// priority at a shared position, even after an excluded mention.
func mergeAnchor(ps *history.PositionState, hit history.PositionAnchor) {
	i, found := anchorIndex(ps, hit.Pos)
	if !found {
		ps.Anchors = slices.Insert(ps.Anchors, i, hit)
	} else {
		a := &ps.Anchors[i]
		if a.At.IsZero() {
			a.At = hit.At
		}
		a.Mine = a.Mine || hit.Mine
		a.MentionChecked = !a.Mine && (a.MentionChecked || hit.MentionChecked)
	}
}

func windowAt(chat stepChat, pos int64) (mine, mention bool) {
	for _, a := range chat.Positions.Anchors {
		lo, hi, ok := anchorBounds(chat, a.PositionAnchor)
		if !ok || pos < lo || pos > hi {
			continue
		}
		mine = mine || a.Mine && chat.Plan.Mine
		mention = mention || !a.Mine && a.MentionChecked && chat.Plan.Mentions
	}
	return
}

func allowsPosition(chat stepChat, dir string, pos int64) bool {
	if pos < 0 || pos == math.MaxInt64 || chat.Positions == nil {
		return false
	}
	for _, a := range chat.Positions.Anchors {
		lo, hi, ok := anchorBounds(chat, a.PositionAnchor)
		if ok && (lo <= pos && pos <= hi || dir == "before" && pos == hi+1 || dir == "after" && pos == lo-1) {
			return true
		}
	}
	return false
}

// A positional page is continuous between surviving rows. A directional
// cursor also proves the gap next to it, but that gap cannot verify a mention.
func (v stepPage) evidence(first, last int64) [][2]int64 {
	center := *v.Position
	empty := len(v.Messages) == 0
	if v.Deferred && !(empty && v.Direction == "around" && v.Reason == "history_around_incomplete") {
		return nil
	}
	switch v.Direction {
	case "before":
		if last >= center {
			return nil
		}
		if v.End {
			first = 0
		} else if empty && v.Edge != nil {
			first = *v.Edge
		}
		if first < center {
			return [][2]int64{{first, center - 1}}
		}
	case "after":
		if first <= center {
			return nil
		}
		if v.End {
			last = math.MaxInt64 - 1
		} else if empty && v.Edge != nil {
			last = *v.Edge
		}
		if last > center {
			return [][2]int64{{center + 1, last}}
		}
	case "around":
		if empty && !v.Deferred {
			return nil
		}
		var spans [][2]int64
		if !empty {
			spans = append(spans, [2]int64{first, last})
		}
		if v.ProvenLo == nil && v.ProvenHi == nil {
			return spans
		}
		if v.ProvenLo == nil || v.ProvenHi == nil || *v.ProvenLo < 0 || *v.ProvenLo > center || *v.ProvenHi < center {
			return nil
		}
		return mergeRanges(append(spans, [2]int64{*v.ProvenLo, *v.ProvenHi}))
	}
	return nil
}

// Both commit and put-down use the same evidence, independent of the
// range claimed by the program.
type positionProof struct {
	state                     *history.PositionState
	ranges                    [][2]int64
	windows                   [][2]int64
	changed, removed, advance bool
}

func (p *issuedPage) inspectPositions() positionProof {
	v, chat := p.view, p.chat.view
	live := make(map[int64]stepMessage, len(v.Messages))
	first, last := int64(math.MaxInt64), int64(-1)
	for _, m := range v.Messages {
		if m.Position == nil || *m.Position < 0 {
			return positionProof{}
		}
		pos := *m.Position
		if _, duplicate := live[pos]; duplicate {
			return positionProof{}
		}
		first, last = min(first, pos), max(last, pos)
		live[pos] = m
	}
	proof := positionProof{ranges: v.evidence(first, last)}
	if len(proof.ranges) == 0 {
		return proof
	}
	prior := chat.Positions.saved()
	ps := copyPositions(prior)
	for _, m := range v.Messages {
		pos := *m.Position
		mine := chat.Plan.Mine && m.Mine
		mention := chat.Plan.Mentions && m.Mention
		if (!mine && !mention) || m.At.Before(chat.Cutoff) {
			continue
		}
		mergeAnchor(ps, history.PositionAnchor{Pos: pos, At: m.At, Mine: mine, MentionChecked: !mine && mention})
	}
	kept := ps.Anchors[:0]
	for _, a := range ps.Anchors {
		if !a.Mine && chat.Plan.Mentions && !a.At.Before(chat.Cutoff) && chat.Positions.kind(a.Pos) != "reaction" {
			m, found := live[a.Pos]
			if found && m.Excluded {
				ps.Dropped = append(ps.Dropped, a.Pos)
				proof.removed = true
				continue
			}
			if !found && !a.MentionChecked {
				certified := v.Direction == "around" && v.ProvenLo != nil && *v.ProvenLo <= a.Pos && a.Pos <= *v.ProvenHi
				a.MentionChecked = certified || first < a.Pos && a.Pos < last
			}
		}
		kept = append(kept, a)
	}
	ps.Anchors = kept
	if proof.removed {
		slices.Sort(ps.Dropped)
		ps.Dropped = slices.Compact(ps.Dropped)
	}
	proof.state = ps
	proof.changed = proof.removed || !slices.Equal(ps.Anchors, prior.Anchors)
	proof.windows = windowsFor(chat, ps)
	for _, w := range proof.windows {
		for _, span := range proof.ranges {
			lo, hi := max(w[0], span[0]), min(w[1], span[1])
			if lo <= hi && !containsRange(ps.Have, lo, hi) {
				proof.advance = true
			}
		}
		for _, edge := range w {
			if m, ok := live[edge]; ok {
				if ps.Edges == nil {
					ps.Edges = map[int64]time.Time{}
				}
				ps.Edges[edge] = m.At
			}
		}
	}
	return proof
}

func (p *issuedPage) covered(interval *[2]int64) (*history.PositionState, bool) {
	proof := p.inspectPositions()
	ps := proof.state
	if interval == nil {
		return ps, proof.removed && !proof.advance
	}
	lo, hi := interval[0], interval[1]
	if lo < 0 || hi < lo || !containsRange(proof.ranges, lo, hi) || !containsRange(proof.windows, lo, hi) || !proof.changed && containsRange(ps.Have, lo, hi) {
		return nil, false
	}
	ps.Have = mergeRanges(append(ps.Have, *interval))
	return ps, true
}

func containsRange(ranges [][2]int64, lo, hi int64) bool {
	return slices.ContainsFunc(ranges, func(piece [2]int64) bool { return piece[0] <= lo && piece[1] >= hi })
}

func mergeRanges(ranges [][2]int64) [][2]int64 {
	slices.SortFunc(ranges, func(a, b [2]int64) int { return cmp.Compare(a[0], b[0]) })
	merged := ranges[:0]
	for _, piece := range ranges {
		if len(merged) > 0 && merged[len(merged)-1][1] >= piece[0]-1 {
			last := &merged[len(merged)-1]
			last[1] = max(last[1], piece[1])
		} else {
			merged = append(merged, piece)
		}
	}
	return merged
}

// Only observed, in-scope windows can be credited. Check intervals without
// walking potentially large ranges claimed by a connector.
func anchorBounds(chat stepChat, a history.PositionAnchor) (int64, int64, bool) {
	width := 0
	if a.Mine && chat.Plan.Mine {
		width = max(0, chat.Plan.Context)
	} else if !a.Mine && chat.Plan.Mentions && a.MentionChecked {
		width = max(0, chat.Plan.MentionContext)
	}
	if a.At.Before(chat.Cutoff) || a.Pos < 0 || a.Pos >= math.MaxInt64-int64(width) {
		return 0, 0, false
	}
	return max(0, a.Pos-int64(width)), a.Pos + int64(width), true
}

func windowsFor(chat stepChat, ps *history.PositionState) [][2]int64 {
	var windows [][2]int64
	for _, a := range ps.Anchors {
		if lo, hi, ok := anchorBounds(chat, a); ok {
			windows = append(windows, [2]int64{lo, hi})
		}
	}
	return mergeRanges(windows)
}

func allCovered(chat stepChat, ps *history.PositionState) bool {
	if ps == nil {
		return true
	}
	if len(ps.Fallback) != 0 || ps.Year != 0 {
		return false
	}
	for _, a := range ps.Anchors {
		if a.At.Before(chat.Cutoff) {
			continue
		}
		if !a.Mine && chat.Plan.Mentions && chat.Plan.MentionContext > 0 && !a.MentionChecked && chat.Positions.kind(a.Pos) != "reaction" {
			return false
		}
		lo, hi, ok := anchorBounds(chat, a)
		if !ok || !containsRange(ps.Have, lo, hi) {
			return false
		}
	}
	return true
}

func (c *boundChat) complete() bool {
	target := c.source.view.ApprovedAt
	end := c.view.Cutoff
	// Search intervals are inclusive. The old calendar periods meet at
	// adjacent whole seconds. Only a completed remote range proves coverage.
	for _, w := range c.source.view.Search {
		if w.Local || !w.Done || w.Partial || !w.Until.After(end) {
			continue
		}
		adjacent := !end.Equal(c.view.Cutoff) && end.Nanosecond() == 0 && w.Since.Sub(end) == time.Second
		if w.Since.After(end) && !adjacent {
			return false
		}
		end = w.Until
		if !end.Before(target) {
			return true
		}
	}
	return false
}

// Existing positional checkpoints save the timestamps at window edges.
// Where a boundary was deleted, use the outermost hit as the old writer did.
func positionGaps(chat stepChat, ps *history.PositionState) []history.SourceMessage {
	windows := windowsFor(chat, ps)
	var lines []history.SourceMessage
	// Both lists are ordered. Visit each anchor at most once.
	remaining := ps.Anchors
	for i, w := range windows {
		var low, high time.Time
		for len(remaining) > 0 && remaining[0].Pos <= w[1] {
			a := remaining[0]
			remaining = remaining[1:]
			if w[0] <= a.Pos && !a.At.Before(chat.Cutoff) {
				if low.IsZero() {
					low = a.At
				}
				high = a.At
			}
		}
		if i == 0 && w[0] > 0 {
			at := cmp.Or(ps.Edges[w[0]], low)
			lines = append(lines, history.OmissionLine(at.Truncate(time.Minute).Add(-time.Second), int(w[0])))
		}
		if i+1 < len(windows) {
			lines = append(lines, history.OmissionLine(cmp.Or(ps.Edges[w[1]], high), int(windows[i+1][0]-w[1]-1)))
		}
	}
	return lines
}
