package historyadapt

import (
	"cmp"
	"context"
	"crypto/rand"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

type issuedSearch struct {
	source       *boundSource
	period       searchPeriod
	positions    map[*boundChat]*history.PositionState
	hits         []history.HistoryAnchor
	continuation bool
}

// A source page also owns references to the approved chats it matched.
// Retain its cursor only while the stored search boundary is unchanged.
func (p *issuedSearch) rebind(sources []*boundSource, page *stepPage) bool {
	for _, s := range sources {
		if s.config.Name != p.source.config.Name || s.owner != p.source.owner {
			continue
		}
		if !s.view.Anchors || p.period.Local && !s.view.Local || p.source.progress.check() != nil {
			return false
		}
		positions := make(map[*boundChat]*history.PositionState, len(p.positions))
		refs := make(map[string]string, len(p.positions))
		for old, ps := range p.positions {
			c := s.personal[old.read.Chat.ID]
			if c == nil || c.read != old.read || !reflect.DeepEqual(c.previous, old.previous) {
				return false
			}
			positions[c], refs[old.view.Ref] = ps, c.view.Ref
		}
		for i, m := range page.Messages {
			page.Messages[i].Chat = refs[m.Chat]
		}
		p.source, p.positions, page.Source = s, positions, s.view.Ref
		return true
	}
	return false
}

func (s *boundSource) searchQuery(op stepResponse, now time.Time) (history.HistoryAnchorsQuery, error) {
	q := history.HistoryAnchorsQuery{Since: op.Since.UTC(), Until: op.Until.UTC(), Limit: op.Limit}
	if !s.view.Anchors || len(s.personal) == 0 || op.Local && !s.view.Local || op.Limit < 0 || op.Limit > s.view.Limit {
		return q, errStep
	}
	if op.Local {
		q.Fill = "local"
	}
	// The existing local seed has no bounds. Dated ranges must intersect
	// at least one personal plan. Filter each hit by its own cutoff below.
	if !op.Local || !q.Since.IsZero() || !q.Until.IsZero() {
		if q.Since.IsZero() || q.Until.After(now) || q.Until.Before(q.Since) || q.Until.Before(s.cutoff) {
			return q, errStep
		}
	}
	_, w := s.progress.find(q.Since, q.Until, op.Local)
	if w != nil {
		if w.Done || w.Partial || w.ref != op.Before {
			return q, errStep
		}
		q.Cursor = w.Cursor
	} else if op.Before != "" {
		return q, errStep
	}
	if !q.Since.IsZero() && q.Since.Before(s.cutoff) && q.Cursor == "" {
		return q, errStep
	}
	return q, nil
}

func (r *stepRound) anchors(ctx context.Context, s *boundSource, op stepResponse, now time.Time) (*issuedPage, error) {
	q, err := s.searchQuery(op, now)
	if err != nil {
		return nil, err
	}
	if err := r.current(ctx, s); err != nil {
		return nil, err
	}
	if err := r.beforeRead(s); err != nil {
		return nil, err
	}
	out, callErr := r.host.HistoryAnchors(ctx, s.config.Name, q)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := r.current(ctx, s); err != nil {
		return nil, err
	}
	if err := s.checkGeneration(); err != nil {
		return nil, err
	}
	page := &issuedPage{view: stepPage{Ref: rand.Text(), Op: "anchors", Source: s.view.Ref}}
	search := &issuedSearch{source: s, positions: make(map[*boundChat]*history.PositionState), continuation: q.Cursor != "",
		period: searchPeriod{Since: q.Since, Until: q.Until, Local: op.Local, Pages: 1}}
	page.search = search
	if callErr != nil {
		page.view.failure(callErr)
		return page, nil
	}
	page.view.LocalOnly, page.view.More = out.Fill == "local", out.More
	v := &page.view
	if out.MonotonicOrder == "asc" || out.MonotonicOrder == "desc" {
		v.Order = out.MonotonicOrder
	}
	v.Stuck = out.More && (out.Next == "" || out.Next == q.Cursor)
	page.pace(out.Pace)
	search.period.Done, search.period.Order = !out.More, v.Order
	if out.More && !v.Stuck {
		v.Next = rand.Text()
		search.period.Cursor = out.Next
	}
	for _, hit := range out.Anchors {
		m, err := search.observe(hit)
		if err != nil {
			return nil, err
		}
		if m.Chat != "" {
			m.Ref = rand.Text()
			v.Messages = append(v.Messages, m)
		}
	}
	return page, nil
}

// Reject malformed evidence only after matching the hit to a listed,
// approved chat. A source-wide result can contain unrelated conversations.
func (s *issuedSearch) observe(a history.HistoryAnchor) (stepMessage, error) {
	c := s.source.personal[a.Chat]
	if c == nil || c.previous.Finished() || a.Source != "" && a.Source != cmp.Or(c.read.Chat.Source, c.read.Source) {
		return stepMessage{}, nil
	}
	if a.At.IsZero() && a.Message != nil {
		a.At = a.Message.At
	}
	if a.At.Before(c.view.Cutoff) {
		return stepMessage{}, nil
	}
	pos := number(a.Position)
	if pos == nil || !s.period.Since.IsZero() && (a.At.Before(s.period.Since) || a.At.After(s.period.Until)) {
		return stepMessage{}, errStep
	}
	m := stepMessage{Chat: c.view.Ref, Position: pos, At: a.At.UTC(), Mention: a.Mention && c.view.Plan.Mentions && !(c.read.Chat.Bot && c.view.Plan.IgnoreBotSenders)}
	if body := a.Message; body != nil {
		if body.Position != "" && body.Position != a.Position || !body.At.IsZero() && !body.At.Equal(a.At) {
			return stepMessage{}, errStep
		}
		m.Mention = m.Mention && !c.rules.Excluded(*body)
		m.Reacted = c.reacted(*body)
	}
	// An unclassified search hit uses the owner window. It never
	// attributes a page message to the owner.
	m.Mine = c.view.Plan.Mine && (a.Mine || !a.Mention && !m.Reacted)
	if !m.Mine && !m.Reacted && c.view.Positions != nil {
		if _, dropped := slices.BinarySearch(c.view.Positions.Dropped, *pos); dropped {
			return stepMessage{}, nil
		}
	}
	if !m.Mine && !m.Mention && !m.Reacted {
		return stepMessage{}, nil
	}
	switch {
	case m.Mine:
		m.Kind = "mine"
	case m.Mention:
		m.Kind = "mention"
	default:
		m.Kind = "reaction"
	}
	if a.Message != nil {
		// The checkpoint already stores numeric positions. Save the
		// eligible body in the source's existing search cache only.
		body := *a.Message
		body.SenderHandles = nil
		a.Message = &body
		a.Mention = m.Mention
		s.hits = append(s.hits, a)
	}
	ps := s.positions[c]
	if ps == nil {
		ps = copyPositions(c.view.Positions.saved())
		s.positions[c] = ps
	}
	mergeAnchor(ps, history.PositionAnchor{Pos: *pos, At: m.At, Mine: m.Mine, MentionChecked: !m.Mine && m.Mention && a.Message != nil})
	return m, nil
}

func (s *issuedSearch) remember() {
	for _, a := range s.hits {
		c := s.source.personal[a.Chat]
		pos := *number(a.Position)
		if c.hits == nil {
			c.hits = make(map[int64]history.HistoryAnchor)
		}
		prev := c.hits[pos]
		if prev.Mine || prev.Mention && !a.Mine {
			a.Mine, a.Mention = prev.Mine, prev.Mention
		}
		c.hits[pos] = a
	}
}

func (p *issuedPage) refused() bool {
	switch p.view.Reason {
	case "bad_request", "cursor_expired", "cursor_invalid", "cursor_too_large", "cursor_too_long",
		"invalid_argument", "invalid_cursor", "invalid_input", "invalid_parameter", "invalid_request", "invalid_window",
		"range_too_large", "window_too_large", "history_anchors_refused", "anchors_refused", "search_refused":
		return true
	case "error":
		return p.search.continuation
	}
	return connectorScope(p.view.Reason) != history.HistoryPaused
}

func (r *stepRound) commitSearch(ctx context.Context, p *issuedPage, op stepResponse, now time.Time) error {
	v := p.view
	if op.Cover != nil || op.Finish || op.Keep != nil || op.Context != nil || op.Buffer != nil || op.Drop != nil {
		return errStep
	}
	if v.failed() {
		if !p.refused() {
			return errStep
		}
	} else if v.Stop || v.RetryAfterMS > 0 || op.Partial != v.Stuck {
		return errStep
	}
	issued := p.search
	s := issued.source
	if err := r.current(ctx, s); err != nil {
		return err
	}
	period := issued.period
	if op.Partial {
		period.Done, period.Partial, period.Cursor = true, true, ""
	}
	page := s.sourceCommit(r.revision)
	page.SaveSource = func() error {
		if err := s.progress.check(); err != nil {
			return err
		}
		for c := range issued.positions {
			prev, _, err := r.assets.HistoryState(c.id)
			if err != nil || !reflect.DeepEqual(prev, c.previous) {
				return history.ErrHistoryNotApproved
			}
		}
		// Publishing the cursor last makes interruption replay the same
		// page. Merging a position already present has no effect.
		for c, ps := range issued.positions {
			if reflect.DeepEqual(ps, c.previous.Positions) {
				continue
			}
			next := c.state()
			next.Positions, next.UpdatedAt = ps, now.UTC()
			if err := r.assets.PutHistoryState(c.id, next); err != nil {
				return err
			}
		}
		return s.saveSearch(period, v.Next, now.UTC(), issued.hits)
	}
	if err := r.assets.CommitPage(ctx, page); err != nil {
		return err
	}
	r.pending = nil
	issued.remember()
	for c := range issued.positions {
		if err := r.load(c, c.view.Before); err != nil {
			return err
		}
	}
	return nil
}
