package historyadapt

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type resultPage struct {
	ref                    string
	chat                   *conversation
	base                   string
	body                   []string
	hits, local            []history.HistoryAnchor
	hitRefs                []string
	staged, search, cached bool
	known                  map[string]bool
	first, last            time.Time
	fresh                  map[string]history.HistoryAnchor
}

// Only the latest result and the saved filter ring can supply message rows.
func (g *grant) replacePage(p *resultPage) {
	if prev := g.response; prev != nil && prev.chat != nil {
		for _, id := range prev.body {
			delete(prev.chat.rows, id)
		}
	}
	g.response = p
}

type rowKey struct {
	Key               string
	Mention, Excluded bool
}

func messageKey(m history.SourceMessage) string {
	key := m.ID
	if key == "" {
		key = m.Position + "\x00" + m.At.UTC().Format(time.RFC3339Nano) + "\x00" + m.SenderID + "\x00" + m.Text
	}
	return key
}

func (g *grant) project(c *conversation, m history.SourceMessage, keys map[string]rowKey) history.SourceMessage {
	ref := rand.Text()
	keys[ref] = rowKey{g.alias("key:" + c.ref + ":" + messageKey(m)), c.rules.Mention(m), c.rules.Excluded(m)}
	row := history.SourceMessage{ID: ref, Position: g.position(m.Position), At: m.At, Mine: m.Mine, Mentioned: m.Mentioned, MentionedAll: m.MentionedAll}
	if m.Type == history.TypeOmitted {
		row.Type = m.Type
	}
	if slices.ContainsFunc(m.Reactions, func(x history.SourceReaction) bool { return x.Mine && strings.TrimSpace(x.Key) != "" }) {
		row.Reactions = []history.SourceReaction{{Mine: true, Key: "+"}}
	}
	c.rows[ref] = m
	return row
}

func (r *session) checkpoint(g *grant, c *conversation, base string, part int) (any, error) {
	if _, err := r.authorize(g, c); err != nil {
		// The archive rejects ambiguous IDs before handing us any checkpoint.
		if c != nil && errors.Is(err, history.ErrHistoryNotApproved) {
			for _, other := range g.chats {
				if other != c && other.id == c.id {
					return nil, r.failedWrite(g, "state_unreadable", errors.New("ambiguous checkpoint"))
				}
			}
		}
		return r.changed(g, c, err, false)
	}
	g.selectChat(c)
	if part != 0 {
		if part < 0 || base == "" || base != c.base || c.previous.Positions == nil {
			return nil, errStep
		}
		anchors := c.previous.Positions.Anchors
		if part > len(anchors)/8192 {
			return nil, errStep
		}
		end := min(len(anchors), (part+1)*8192)
		return map[string]any{"Anchors": anchors[part*8192 : end], "More": end < len(anchors)}, nil
	}
	st, ok, err := r.assets.HistoryState(c.id)
	if err != nil {
		return nil, r.failedWrite(g, "state_unreadable", err)
	}
	if ok && !matchesCheckpoint(c.read.Source, st, c.read.Chat) {
		return nil, r.failedWrite(g, "state_unreadable", errors.New("checkpoint belongs to another conversation"))
	}
	same := base != "" && base == c.base && ok && reflect.DeepEqual(c.previous, st)
	c.previous, c.base = st, rand.Text()
	c.incoming = nil
	more := false
	if st.Positions != nil {
		ps := *st.Positions
		if same {
			ps.Anchors = nil
		} else if len(ps.Anchors) > 8192 {
			ps.Anchors, more = ps.Anchors[:8192], true
		}
		st.Positions = &ps
	}
	c.rows = map[string]history.SourceMessage{}
	keys := map[string]rowKey{}
	if ok {
		st.Source = g.alias("source:" + c.filing)
		if st.Connector != "" {
			st.Connector = g.ref
		}
		if st.SourceID != "" {
			st.SourceID = history.HistoryChatID(c.ref)
		}
		st.Cursor = g.token(c.ref, st.Cursor)
		st.State, st.Mode, st.DeferredFill = g.code(st.State), g.code(st.Mode), g.code(st.DeferredFill)
		st.LastError, st.DeferredReason = g.code(st.LastError), g.code(st.DeferredReason)
		if st.Filter != nil {
			f := st.Filter.Clean()
			for i, m := range f.Ring {
				f.Ring[i] = g.project(c, m, keys)
			}
			st.Filter = &f
		}
	}
	return map[string]any{"State": st, "Reuse": same, "More": more, "Exists": ok, "Archived": r.assets.HasArchive(c.id), "Base": c.base, "Keys": keys}, nil
}

func (g *grant) reason(p *history.Pace) *history.Pace {
	if p == nil {
		return nil
	}
	copy := *p
	if copy.Reason != "" && copy.Reason != "read_timeout" {
		copy.Reason = g.alias("reason:" + textfmt.Clip(strings.TrimSpace(copy.Reason), 200))
	}
	return &copy
}

func (r *session) readPage(g *grant, args json.RawMessage) (any, error) {
	var req struct {
		Source string
		Query  history.HistoryQuery
	}
	if unpack(args, &req) != nil || r.method != "history" || r.callChat != req.Query.Chat || g != r.leaseSource {
		return nil, errStep
	}
	q := req.Query
	c := g.chats[q.Chat]
	if _, err := r.authorize(g, c); err != nil {
		return r.changed(g, c, err, false)
	}
	if c.base == "" || q.Check() != nil {
		return nil, errStep
	}
	q.Chat = c.read.Chat.ID
	if raw, ok := g.cursor(c.ref, q.Before); ok {
		q.Before = raw
	} else if number(q.Before) == nil {
		return nil, errStep
	}
	if q.After != "" && number(q.After) == nil || q.Around != "" && number(q.Around) == nil {
		return nil, errStep
	}
	page, callErr := r.ctl.host.HistoryPage(r.ctx, g.config.Name, q.Bounded(g.info.HistoryPageLimit))
	if _, err := r.authorize(g, c); err != nil {
		return r.changed(g, c, err, false)
	}
	p := &resultPage{ref: rand.Text(), chat: c, base: c.base}
	g.replacePage(p)
	keys := map[string]rowKey{}
	result := map[string]any{"Ref": p.ref, "Keys": keys}
	if callErr != nil {
		result["Failure"] = g.code(errCode(callErr))
		return result, nil
	}
	if page.Unreadable && !page.Deferred && page.Pace == nil && c.previous.Deferred == 0 {
		p.cached = page.CachedAnchorsAllowed && g.index != nil && g.index.store.Done
		p.restrictHits(g)
	}
	if ps := c.previous.Positions; ps != nil && ps.Year == 0 && page.Advances(q) {
		if before, older := number(req.Query.Before), number(page.Older); before != nil && older != nil && *older < *before {
			result["Lower"] = older
		}
		if after, newer := number(req.Query.After), number(page.Newer); after != nil && newer != nil && *newer > *after {
			result["Upper"] = newer
		}
	}
	page.Messages = slices.Clone(page.Messages)
	for i, m := range page.Messages {
		page.Messages[i] = g.project(c, m, keys)
		p.body = append(p.body, page.Messages[i].ID)
	}
	page.Older, page.Newer = g.token(c.ref, page.Older), g.token(c.ref, page.Newer)
	page.DeferredReason = g.code(textfmt.Clip(strings.TrimSpace(page.DeferredReason), 80))
	page.Pace, page.Fill = g.reason(page.Pace), safeFill(page.Fill)
	result["Page"] = page
	return result, nil
}

type publication struct {
	Source, Chat, Base, Page, Search string
	Media, Reuse, More               bool
	Offset                           int
	Next                             history.HistoryState
	Rows                             []struct {
		Ref                                    string
		Mine, Mentioned, NearMine, NearMention bool
		GapAt                                  time.Time
		Count                                  int
	}
}

func (r *session) commit(g *grant, args json.RawMessage) (any, error) {
	var q publication
	if unpack(args, &q) != nil || r.lock == nil || !r.backed && r.releaseOnly == "" || q.Base == "" {
		return nil, errStep
	}
	c, p := g.chats[q.Chat], g.response
	if _, err := r.authorize(g, c); err != nil {
		if c == nil || !consentError(err) {
			return nil, err
		}
		return r.finishCommit(g, c, q.Media, c.rows, err)
	}
	if q.Base != c.base || q.Media && !g.info.Media {
		return nil, errStep
	}
	if q.Page != "" || q.Search != "" {
		if p == nil || p.chat != c || p.base != c.base || p.search != (q.Search != "") || p.ref != q.Page+q.Search {
			return nil, errStep
		}
	} else if len(q.Rows) > 0 && (c.previous.Positions == nil || !r.assets.HasArchive(c.id)) {
		return nil, errStep
	}
	next := q.Next
	if q.Offset != len(c.incoming) {
		return nil, errStep
	}
	if ps := next.Positions; ps != nil {
		switch {
		case q.Reuse:
			if q.More || q.Offset != 0 || len(ps.Anchors) > 0 || c.previous.Positions == nil {
				return nil, errStep
			}
			ps.Anchors = c.previous.Positions.Anchors
		case q.More:
			if len(ps.Anchors) != 8192 || len(q.Rows) > 0 {
				return nil, errStep
			}
			c.incoming = append(c.incoming, ps.Anchors...)
			return struct{}{}, nil
		case q.Offset > 0:
			ps.Anchors = append(c.incoming, ps.Anchors...)
			c.incoming = nil
		}
	} else if q.More || q.Reuse || q.Offset > 0 {
		return nil, errStep
	}
	samePlan := reflect.DeepEqual(next.Plan, c.previous.Plan)
	if !samePlan && !reflect.DeepEqual(next.Plan, &c.read.Need) {
		return nil, errStep
	}
	next.Source, next.Connector, next.SourceID = c.filing, g.config.Name, history.HistoryChatID(c.read.Chat.ID)
	raw, ok := g.cursor(c.ref, next.Cursor)
	if !ok {
		pos := number(next.Cursor)
		if pos == nil || next.Cursor != c.previous.Cursor && !lowerBound(c.previous.Positions, *pos) && !lowerBound(next.Positions, *pos) {
			return nil, errStep
		}
		raw = next.Cursor
	}
	next.Cursor = raw
	next.State, next.Mode, next.DeferredFill = g.restore(next.State), g.restore(next.Mode), g.restore(next.DeferredFill)
	next.LastError, next.DeferredReason = g.restore(next.LastError), g.restore(next.DeferredReason)
	ring := map[string]history.SourceMessage{}
	if next.Filter != nil {
		for i, v := range next.Filter.Ring {
			original, ok := c.rows[v.ID]
			if !ok {
				return nil, errStep
			}
			ring[v.ID], next.Filter.Ring[i] = original, original
		}
	}
	// A full reread replaces the old ring. A buffered fallback year can
	// also be discarded once the entire year is outside the authorized span.
	reset := !samePlan && next.Cursor == "" && next.Filter == nil
	prev := c.previous.Positions
	expired := prev != nil && prev.Year > 0 && prev.Year < c.cut.In(r.assets.Zone()).Year() &&
		next.Positions != nil && next.Positions.Year == 0 && next.Filter == nil
	if !reset && !expired && q.Page == "" && q.Search == "" && c.previous.Filter != nil {
		if next.Filter == nil && len(c.previous.Filter.Ring) > 0 || next.Filter != nil && !slices.EqualFunc(c.previous.Filter.Ring, next.Filter.Ring, func(a, b history.SourceMessage) bool { return reflect.DeepEqual(a, b) }) {
			return nil, errStep
		}
	}
	if next.Positions != nil && !q.Reuse {
		if err := r.checkAnchors(g, c, next.Positions.Anchors, q.Page != ""); err != nil {
			return nil, err
		}
	}
	if r.releaseOnly != "" {
		if len(q.Rows) != 0 || q.Media || c.previous.State != history.HistoryDeferred || next.State != history.HistoryRunning || next.Cursor != c.previous.Cursor && c.previous.DeferredReason != "visibility_excluded" {
			return nil, errStep
		}
		r.released++
	}
	page := assistantwire.KBHistoryCommit{Read: c.read, Owner: g.owner, Fence: g.fence, Revision: r.revision, Previous: c.previous, Next: next, Media: g.media}
	mine, mention := map[string]bool{}, map[string]bool{}
	seen := map[string]bool{}
	for _, row := range q.Rows {
		if row.Ref == "" && row.Count > 0 {
			if c.read.Need.Whole || row.GapAt.IsZero() || row.GapAt.Before(c.cut) {
				return nil, errStep
			}
			page.Messages = append(page.Messages, history.OmissionLine(row.GapAt, row.Count))
			continue
		}
		m, ok := c.rows[row.Ref]
		implicit := false
		if p != nil && (p.search || p.cached) {
			hit := p.fresh[row.Ref]
			if p.cached && g.index.chat == c {
				hit = g.index.rows[row.Ref]
			}
			if q.Media || hit.Message == nil || !p.known[hit.Position] {
				return nil, errStep
			}
			m, ok = *hit.Message, true
			implicit = c.read.Need.Mine && !hit.Mention && !m.Mine
		}
		// A search hit can prove a mention omitted from its full page.
		if row.Mentioned && !m.Mentioned && !m.Mine && !m.MentionedAll && c.read.Need.Mentions && !c.rules.Excluded(m) {
			if ps := c.previous.Positions; ps != nil {
				m.Mentioned = slices.ContainsFunc(ps.Anchors, func(a history.PositionAnchor) bool { return !a.Mine && strconv.FormatInt(a.Pos, 10) == m.Position })
			}
		}
		if !ok || seen[row.Ref] || q.Page == "" && q.Search == "" || row.Mine != m.Mine || row.Mentioned != m.Mentioned {
			return nil, errStep
		}
		seen[row.Ref] = true
		if !m.At.IsZero() && m.At.Before(c.cut) {
			return nil, errStep
		}
		if row.NearMine && !implicit && !near(c, p, row.Ref, true) || row.NearMention && !near(c, p, row.Ref, false) {
			return nil, errStep
		}
		mine[messageKey(m)], mention[messageKey(m)] = row.NearMine, row.NearMention
		page.Messages = append(page.Messages, m)
	}
	page.Window.NearMine = func(m history.SourceMessage) bool { return mine[messageKey(m)] }
	page.Window.NearMention = func(m history.SourceMessage) bool { return mention[messageKey(m)] }
	rows := c.rows
	c.rows = ring
	g.response = nil
	err := r.publish(g, c, page, q.Media)
	return r.finishCommit(g, c, q.Media, rows, err)
}

func near(c *conversation, p *resultPage, id string, mine bool) bool {
	width, anchor := c.rules.Mentions, c.rules.Mention
	if mine {
		width, anchor = c.rules.Mine, func(m history.SourceMessage) bool { return m.Mine }
	}
	if p == nil {
		return false
	}
	if anchor(c.rows[id]) {
		return true
	}
	// The saved ring is newest first. The connector supplies the rest oldest first.
	var ring []history.SourceMessage
	left := 0
	if f := c.previous.Filter; f != nil {
		ring, left = f.Ring, f.OlderMention
		if mine {
			left = f.Older
		}
	}
	idx := slices.Index(p.body, id)
	if idx >= 0 {
		idx = len(ring) + len(p.body) - 1 - idx
	} else {
		idx = slices.IndexFunc(ring, func(m history.SourceMessage) bool { return reflect.DeepEqual(m, c.rows[id]) })
	}
	if idx >= 0 && (c.previous.Positions == nil || c.previous.Positions.Year != 0) {
		if idx < min(left, width) {
			return true
		}
		for i := max(0, idx-width); i <= min(idx+width, len(ring)+len(p.body)-1); i++ {
			if i < len(ring) && anchor(ring[i]) || i >= len(ring) && anchor(c.rows[p.body[len(ring)+len(p.body)-1-i]]) {
				return true
			}
		}
	}
	pos := number(c.rows[id].Position)
	if pos != nil && c.previous.Positions != nil {
		// A page can reveal a second anchor, or correct the class
		// of one reported by search.
		for _, ref := range p.body {
			m := c.rows[ref]
			if at := number(m.Position); at != nil && anchor(m) && *pos >= *at-int64(width) && *pos-*at <= int64(width) {
				return true
			}
		}
		for _, a := range c.previous.Positions.Anchors {
			if a.Mine == mine && *pos >= a.Pos-int64(width) && *pos-a.Pos <= int64(width) {
				return true
			}
		}
	}
	return false
}

func (r *session) published(g *grant, c *conversation, err error) (any, error) {
	if err != nil {
		return nil, r.failedWrite(g, "write_failed", err)
	}
	st, ok, err := r.assets.HistoryState(c.id)
	if err != nil {
		return nil, r.failedWrite(g, "state_unreadable", err)
	}
	if !ok {
		return nil, history.ErrHistoryNotApproved
	}
	c.previous, c.base = st, rand.Text()
	g.response = nil
	return map[string]any{"Written": st.Written, "Archived": r.assets.HasArchive(c.id), "Base": c.base}, nil
}

func lowerBound(ps *history.PositionState, pos int64) bool {
	return ps != nil && slices.ContainsFunc(ps.Have, func(span [2]int64) bool { return span[0] == pos })
}

// Only an observed position can grant retention of neighbouring rows.
// Ranges, scheduling and completion belong to the importer.
func (r *session) checkAnchors(g *grant, c *conversation, next []history.PositionAnchor, page bool) error {
	if len(next) == 0 {
		return nil
	}
	type key struct {
		pos  int64
		mine bool
	}
	seen := make(map[key]bool, len(next))
	if ps := c.previous.Positions; ps != nil {
		for _, a := range ps.Anchors {
			seen[key{a.Pos, a.Mine}] = true
		}
	}
	if page {
		for _, id := range g.response.body {
			m := c.rows[id]
			if pos := number(m.Position); pos != nil {
				if m.Mine {
					seen[key{*pos, true}] = true
				}
				if c.rules.Mention(m) {
					seen[key{*pos, false}] = true
				}
			}
		}
	}
	loaded := false
	for _, a := range next {
		k := key{a.Pos, a.Mine}
		if !seen[k] && !loaded && g.index != nil && g.index.full {
			hits, err := g.index.store.anchorsForChat(c.read.Chat.ID)
			if err != nil {
				return r.failedWrite(g, "anchors_unreadable", err)
			}
			for _, h := range hits {
				pos, err := strconv.ParseInt(h.Position, 10, 64)
				if err != nil || pos < 0 || !r.visible(g, h) {
					continue
				}
				if h.Mine || !h.Mention {
					seen[key{pos, true}] = true
				}
				if h.Mention {
					seen[key{pos, false}] = true
				}
			}
			loaded = true
		}
		if !seen[k] {
			return errStep
		}
	}
	return nil
}

func number(s string) *int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != s {
		return nil
	}
	return &n
}
