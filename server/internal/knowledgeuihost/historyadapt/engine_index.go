package historyadapt

import (
	"cmp"
	"crypto/rand"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

type openedIndex struct {
	full  bool
	store *historyAnchorsCache
	ref   string
	stamp anchorFileStamp
	times []history.HistoryAnchor
	chat  *conversation
	rows  map[string]history.HistoryAnchor
}
type indexSlice struct {
	Source, Base, Chat string
	Part               int
}

func (r *session) stamp(g *grant) anchorFileStamp {
	info, err := os.Stat(historyAnchorsPath(r.assets.DataDir(), g.config.Name))
	if err != nil {
		return anchorFileStamp{}
	}
	return anchorStampFromInfo(info)
}

func searchScopeKey(q history.HistoryAnchorsQuery) string {
	return fmt.Sprintf("%s/%s/%d/%d", q.Chat, q.Fill, q.Since.UnixNano(), q.Until.UnixNano())
}

func (g *grant) cursors(c *historyAnchorsCache, restore bool) error {
	change := func(v *string, q history.HistoryAnchorsQuery) error {
		scope := searchScopeKey(q)
		if restore {
			raw, ok := g.cursor(scope, *v)
			if !ok {
				return errStep
			}
			*v = raw
		} else {
			*v = g.token(scope, *v)
		}
		return nil
	}
	for i := range c.Years {
		y := &c.Years[i]
		if err := change(&y.Cursor, history.HistoryAnchorsQuery{Since: y.Since, Until: y.Until}); err != nil {
			return err
		}
		y.Periods = slices.Clone(y.Periods)
		for j := range y.Periods {
			p := &y.Periods[j]
			if err := change(&p.Cursor, history.HistoryAnchorsQuery{Since: p.Since, Until: p.Until}); err != nil {
				return err
			}
		}
	}
	if c.LocalSeed != nil {
		seed := *c.LocalSeed
		c.LocalSeed = &seed
		return change(&seed.Cursor, history.HistoryAnchorsQuery{Fill: "local"})
	}
	return nil
}

func (r *session) openIndex(g *grant, summary bool) error {
	data, name := r.assets.DataDir(), g.config.Name
	stamp := r.stamp(g)
	var c *historyAnchorsCache
	if summary {
		s, err := loadHistoryAnchorsSummary(data, name)
		if err != nil {
			return r.failedWrite(g, "anchors_unreadable", err)
		}
		c = &historyAnchorsCache{Source: s.Source, Since: s.Since, Years: s.Years, Done: s.Done, UpdatedAt: s.UpdatedAt, LocalSeed: s.LocalSeed, chatOrder: s.chatOrder, chatSources: s.chatSources}
	} else {
		if r.lock == nil || !r.backed {
			return errStep
		}
		var err error
		c, err = loadHistoryAnchors(data, name)
		if err != nil {
			return r.failedWrite(g, "anchors_unreadable", err)
		}
	}
	approved := func(id, source string) bool {
		chat := g.chats[g.listed[id]]
		return chat != nil && chat.filing == cmp.Or(source, name)
	}
	if len(c.Years) > 0 && slices.ContainsFunc(c.chatOrder, func(id string) bool { return !approved(id, c.chatSources[id]) }) {
		hits := c
		if summary {
			var err error
			hits, err = loadHistoryAnchors(data, name)
			if err != nil {
				return r.failedWrite(g, "anchors_unreadable", err)
			}
		}
		if err := hits.limitStatistics(approved); err != nil {
			return r.failedWrite(g, "anchors_unreadable", err)
		}
		c.Years = hits.Years
	}
	if stamp != r.stamp(g) || c.Source != "" && c.Source != name {
		return errStep
	}
	g.index = &openedIndex{full: !summary, store: c, stamp: stamp, ref: rand.Text()}
	return nil
}

// Only windows containing excluded hits need new statistics. The importer
// still owns the cutoff, search progress and partitioning of each year.
func (c *historyAnchorsCache) limitStatistics(approved func(string, string) bool) error {
	type counts struct {
		hidden      bool
		hits        int
		first, last time.Time
	}
	totals := make(map[[2]int]counts)
	defer c.releaseActiveChat()
	for _, id := range c.chatOrder {
		hits, err := c.anchorsForChat(id)
		if err != nil {
			return err
		}
		for _, h := range hits {
			at := historyAnchorAt(h)
			for i, y := range c.Years {
				if at.Before(y.Since) || at.After(y.Until) {
					continue
				}
				j := slices.IndexFunc(y.Periods, func(p historyAnchorPeriod) bool {
					return !at.Before(p.Since) && !at.After(p.Until)
				})
				key := [2]int{i, j}
				n := totals[key]
				if !approved(h.Chat, h.Source) {
					n.hidden = true
				} else {
					n.hits++
					if n.first.IsZero() || at.Before(n.first) {
						n.first = at
					}
					if at.After(n.last) {
						n.last = at
					}
				}
				totals[key] = n
				break
			}
		}
	}
	for i := range c.Years {
		y := &c.Years[i]
		if n := totals[[2]int{i, -1}]; len(y.Periods) == 0 && n.hidden {
			y.Hits = n.hits
		}
		total, changed := 0, false
		for j := range y.Periods {
			p := &y.Periods[j]
			if n := totals[[2]int{i, j}]; n.hidden {
				p.Hits, p.MinSeenAt, p.MaxSeenAt = n.hits, n.first, n.last
				changed = true
			}
			total += max(p.Hits, 0)
		}
		if changed {
			y.Hits = total
		}
	}
	return nil
}

func chunk[T any](all []T, n int) ([]T, bool, error) {
	if n < 0 || n > len(all)/512 {
		return nil, false, errStep
	}
	end := min((n+1)*512, len(all))
	return all[n*512 : end], end == len(all), nil
}

func (r *session) indexOp(g *grant, op engineOp) (any, error) {
	if !g.info.History || !g.info.HistoryAnchors {
		return nil, errStep
	}
	if op.Op == "anchors" && r.callChat != "" {
		return r.search(g, op.Args)
	}
	// A different source may already have accepted a narrower revision.
	// Only a new listing can authorize a source-wide result under it.
	if g.listRevision != r.revision {
		return nil, history.ErrHistoryReadChanged
	}
	var result any
	var err error
	switch op.Op {
	case "addUnlisted":
		return r.addChats(g, op)
	case "anchors":
		result, err = r.search(g, op.Args)
	case "stageHits", "saveIndex":
		result, err = r.saveIndex(g, op)
	default:
		result, err = r.readIndex(g, op)
	}
	if err == nil && g.listRevision != r.assets.HistoryRevision() {
		return nil, history.ErrHistoryReadChanged
	}
	return result, err
}

func (r *session) readIndex(g *grant, op engineOp) (any, error) {
	var q indexSlice
	if unpack(op.Args, &q) != nil {
		return nil, errStep
	}
	if q.Part == 0 && (op.Op == "summary" || op.Op == "openIndex") {
		if err := r.openIndex(g, op.Op == "summary"); err != nil {
			return nil, err
		}
	} else if g.index == nil || q.Base != g.index.ref || r.stamp(g) != g.index.stamp {
		return nil, errStep
	}
	i := g.index
	c := i.store
	switch op.Op {
	case "summary", "openIndex":
		chats, last, err := chunk(c.chatOrder, q.Part)
		if err != nil {
			return nil, err
		}
		result := map[string]any{"Last": last, "Base": i.ref}
		var refs []struct{ Chat, Filing string }
		for _, id := range chats {
			filing := cmp.Or(c.chatSources[id], g.config.Name)
			if !r.visible(g, history.HistoryAnchor{Chat: id, Source: filing}) {
				continue
			}
			source := ""
			if g.listed[id] != "" {
				source = g.alias("source:" + filing)
			}
			refs = append(refs, struct{ Chat, Filing string }{g.alias("chat:" + id), source})
		}
		result["Chats"] = refs
		if q.Part == 0 {
			meta := &historyAnchorsCache{Format: c.Format, Source: g.ref, Since: c.Since, UpdatedAt: c.UpdatedAt, Done: c.Done, LocalSeed: c.LocalSeed, Years: slices.Clone(c.Years)}
			if err := g.cursors(meta, false); err != nil {
				return nil, err
			}
			result["Meta"] = meta
		}
		return result, nil
	case "chatHits":
		chat := g.chats[q.Chat]
		if _, err := r.authorize(g, chat); err != nil {
			return nil, err
		}
		g.selectChat(chat)
		if q.Part == 0 {
			i.chat, i.rows = chat, map[string]history.HistoryAnchor{}
		}
		if i.chat != chat {
			return nil, errStep
		}
		hits, err := c.anchorsForChat(chat.read.Chat.ID)
		if err != nil {
			return nil, r.failedWrite(g, "anchors_unreadable", err)
		}
		batch, last, err := chunk(hits, q.Part)
		if last {
			c.releaseActiveChat()
		}
		keys := map[string]rowKey{}
		var out []history.HistoryAnchor
		// An old checkpoint can lack timestamps. Resolve just those positions,
		// without exposing an expired hit's body, flags or any new position.
		var missing map[int64]bool
		for _, hit := range batch {
			if a, ok := r.hit(g, hit, keys, false); ok {
				out = append(out, a)
				continue
			}
			ps := chat.previous.Positions
			if ps == nil || hit.Chat != chat.read.Chat.ID || cmp.Or(hit.Source, g.config.Name) != chat.filing {
				continue
			}
			if missing == nil {
				missing = map[int64]bool{}
				for _, a := range ps.Anchors {
					if a.At.IsZero() {
						missing[a.Pos] = true
					}
				}
			}
			if pos, err := strconv.ParseInt(hit.Position, 10, 64); err == nil && missing[pos] {
				out = append(out, history.HistoryAnchor{Chat: chat.ref, Position: hit.Position, At: historyAnchorAt(hit)})
			}
		}
		return map[string]any{"Hits": out, "Keys": keys, "Last": last}, err
	case "scanTimes":
		if q.Part == 0 {
			i.times = nil
			if err := c.scanTimes(func(a history.HistoryAnchor) {
				if r.visible(g, a) && g.listed[a.Chat] != "" {
					i.times = append(i.times, history.HistoryAnchor{Chat: g.listed[a.Chat], Position: g.position(a.Position), At: historyAnchorAt(a)})
				}
			}); err != nil {
				return nil, r.failedWrite(g, "anchors_unreadable", err)
			}
		}
		times, last, err := chunk(i.times, q.Part)
		if last {
			i.times = nil
		}
		return map[string]any{"Times": times, "Last": last}, err
	}
	return nil, errStep
}

func (r *session) visible(g *grant, h history.HistoryAnchor) bool {
	filing := cmp.Or(h.Source, g.config.Name)
	at := historyAnchorAt(h)
	if ref, listed := g.listed[h.Chat]; listed {
		c := g.chats[ref]
		return c != nil && c.filing == filing && (at.IsZero() || !at.Before(c.cut))
	}
	if filing != g.config.Name && !slices.Contains(g.info.Sources, filing) {
		return false
	}
	need := r.assets.Selection().Need(g.config.Name, history.HistoryChat{Kind: "unlisted", ID: h.Chat, Source: filing})
	return need.Read && (at.IsZero() || !at.Before(r.assets.CutoffFor(need.Days)))
}

func (r *session) hit(g *grant, h history.HistoryAnchor, keys map[string]rowKey, fresh bool) (history.HistoryAnchor, bool) {
	if h.Chat == "" || h.Position == "" {
		return history.HistoryAnchor{}, true
	}
	if !r.visible(g, h) {
		return history.HistoryAnchor{}, false
	}
	c := g.chats[g.listed[h.Chat]]
	if c == nil {
		return history.HistoryAnchor{Chat: g.alias("chat:" + h.Chat)}, true
	}
	filing := cmp.Or(h.Source, g.config.Name)
	at := historyAnchorAt(h)
	out := history.HistoryAnchor{Chat: g.alias("chat:" + h.Chat), Source: g.alias("source:" + filing), At: at, Position: g.position(h.Position), Mine: h.Mine, Mention: h.Mention}
	if h.Message != nil {
		if !c.read.Need.Whole && (fresh || g.index != nil && g.index.chat == c && keys != nil) {
			m := *h.Message
			if m.At.IsZero() {
				m.At = h.At
			}
			m.Mine = m.Mine || h.Mine
			m.Mentioned = m.Mentioned || h.Mention && !m.MentionedAll
			view := g.project(c, m, keys)
			out.Message = &view
			h.Message = &m
			if fresh {
				g.response.fresh[view.ID] = h
			} else if g.index != nil && g.index.chat == c {
				g.index.rows[view.ID] = h
			}
			delete(c.rows, view.ID)
		} else if out.At.IsZero() {
			out.At = at
		}
	}
	return out, true
}

func (r *session) search(g *grant, opArgs []byte) (any, error) {
	var req struct {
		Source string
		Query  history.HistoryAnchorsQuery
	}
	if unpack(opArgs, &req) != nil || r.method != "history_anchors" || r.callChat != req.Query.Chat || !g.info.History || !g.info.HistoryAnchors || r.leaseSource != g {
		return nil, errStep
	}
	q := req.Query
	if q.Check() != nil || g.cut.IsZero() {
		return nil, errStep
	}
	var ok bool
	if q.Cursor, ok = g.cursor(searchScopeKey(q), q.Cursor); !ok {
		return nil, errStep
	}
	c := g.chats[q.Chat]
	if q.Fill == "local" {
		if !g.info.HistoryLocalAnchors || !q.Since.IsZero() || !q.Until.IsZero() || q.Chat != "" {
			return nil, errStep
		}
	} else if q.Fill != "" || q.Since.Before(g.cut) || q.Until.After(r.now().Add(time.Second)) {
		return nil, errStep
	}
	if q.Chat != "" {
		if _, err := r.authorize(g, c); err != nil {
			return nil, err
		}
		p := g.response
		if p == nil || p.chat != c || p.base != c.base || p.cached || p.first.IsZero() || q.Cursor != "" || q.Since.Before(c.cut) || !q.Since.Equal(p.first) || !q.Until.Equal(p.last.Add(time.Second)) {
			return nil, errStep
		}
		q.Chat = c.read.Chat.ID
	}
	page, callErr := r.ctl.host.HistoryAnchors(r.ctx, g.config.Name, q.Clamped())
	if c != nil {
		if _, err := r.authorize(g, c); err != nil {
			return nil, err
		}
	} else if err := r.current(g); err != nil {
		return nil, err
	}
	p := &resultPage{ref: rand.Text(), chat: c, search: true}
	if c != nil {
		p.base, p.first, p.last, p.known = c.base, g.response.first, g.response.last, g.response.known
		p.fresh = map[string]history.HistoryAnchor{}
	}
	g.replacePage(p)
	keys := map[string]rowKey{}
	result := map[string]any{"Ref": p.ref, "Keys": keys}
	if callErr != nil {
		result["Failure"] = g.code(errCode(callErr))
		return result, nil
	}
	out := history.HistoryAnchors{More: page.More, Next: g.token(searchScopeKey(req.Query), page.Next), Pace: g.reason(page.Pace), Fill: safeFill(page.Fill)}
	if page.MonotonicOrder == "desc" {
		out.MonotonicOrder = "desc"
	}
	for _, h := range page.Anchors {
		if q.Chat != "" && h.Chat != q.Chat {
			continue
		}
		view := h
		if c == nil {
			view.At, view.Message = historyAnchorAt(h), nil
		}
		a, ok := r.hit(g, view, keys, c != nil)
		if !ok || a.Position == "" && a.Chat != "" {
			// A source-wide search can cover a currently excluded chat.
			// Keep only the local position for a later grant.
			filing := cmp.Or(h.Source, g.config.Name)
			if c == nil && (filing == g.config.Name || slices.Contains(g.info.Sources, filing)) {
				h.At, h.Message = historyAnchorAt(h), nil
				p.local = append(p.local, h)
			}
			if !ok {
				continue
			}
			h = history.HistoryAnchor{}
		}
		p.hits = append(p.hits, h)
		p.hitRefs = append(p.hitRefs, rand.Text())
		out.Anchors = append(out.Anchors, a)
	}
	result["Hits"], result["Refs"] = out, p.hitRefs
	return result, nil
}

func (r *session) saveIndex(g *grant, op engineOp) (any, error) {
	i, p := g.index, g.response
	if i == nil || !i.full || r.lock == nil || !r.backed || r.stamp(g) != i.stamp {
		return nil, errStep
	}
	c := i.store
	if op.Op == "stageHits" {
		var q struct {
			Source, Base, Search string
			Refs                 []string
		}
		if unpack(op.Args, &q) != nil || q.Base != i.ref || p == nil || q.Search != p.ref || p.staged || p.chat != nil || !slices.Equal(q.Refs, p.hitRefs) {
			return nil, errStep
		}
		for _, h := range p.local {
			c.addAnchor(h)
			// An upgrade can inherit a body from an earlier grant. Keep it out of this delta.
			if j, ok := c.pendingAnchorIndex[historyAnchorKey{h.Chat, h.Position}]; ok {
				c.pendingAnchors[j].Message = nil
			}
			if c.lastReadErr != nil {
				return nil, r.failedWrite(g, "anchors_unreadable", c.lastReadErr)
			}
		}
		results := make([]struct{ Added, Upgraded bool }, len(p.hits))
		for j, h := range p.hits {
			if h.Chat != "" && h.Position != "" {
				results[j].Added, results[j].Upgraded = c.addAnchor(h)
			}
			if c.lastReadErr != nil {
				return nil, r.failedWrite(g, "anchors_unreadable", c.lastReadErr)
			}
		}
		p.staged = true
		return results, nil
	}
	var q struct {
		Source, Base, Search string
		Years                []historyAnchorYear
		Since                time.Time
		Done                 bool
		LocalSeed            *historyLocalAnchorSeed
	}
	if unpack(op.Args, &q) != nil || q.Base != i.ref || q.Search != "" && (p == nil || q.Search != p.ref) || p != nil && len(p.hits)+len(p.local) > 0 && !p.staged {
		return nil, errStep
	}
	next := historyAnchorsCache{Years: q.Years, LocalSeed: q.LocalSeed}
	if err := g.cursors(&next, true); err != nil {
		return nil, err
	}
	// Preparing a still-valid cursor must not append a timestamp-only
	// journal record before the first result arrives.
	if q.Search == "" && len(c.pendingAnchors) == 0 && c.Done == q.Done && c.Since.Equal(q.Since) &&
		slices.EqualFunc(c.Years, next.Years, historyAnchorYearEqual) && reflect.DeepEqual(c.LocalSeed, next.LocalSeed) {
		return map[string]string{"Base": i.ref}, nil
	}
	// Journal deltas replace individual years, but cannot delete one.
	for year := range c.savedYears {
		if !slices.ContainsFunc(q.Years, func(y historyAnchorYear) bool { return y.Year == year }) {
			c.needsCompact = true
			break
		}
	}
	c.Years, c.Since, c.Done, c.LocalSeed = next.Years, q.Since, q.Done, next.LocalSeed
	err := r.save(g, func() error {
		if i.stamp != r.stamp(g) {
			return history.ErrHistoryNotApproved
		}
		// Compaction replaces the file by rename. It must respect a read-only
		// journal just as an append would, even after a partial final line.
		if c.needsCompact && i.stamp != (anchorFileStamp{}) {
			f, err := os.OpenFile(historyAnchorsPath(r.assets.DataDir(), g.config.Name), os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			if err = f.Close(); err != nil {
				return err
			}
		}
		return saveHistoryAnchors(r.assets.DataDir(), g.config.Name, c, r.now())
	})
	if err != nil {
		return nil, r.failedWrite(g, "write_failed", err)
	}
	i.ref, i.stamp, g.response = rand.Text(), r.stamp(g), nil
	return map[string]string{"Base": i.ref}, nil
}

func (r *session) addChats(g *grant, op engineOp) (any, error) {
	var q struct {
		Source string
		Chats  []string
	}
	if unpack(op.Args, &q) != nil || g.index == nil || r.lock == nil || !r.backed {
		return nil, errStep
	}
	var list []history.HistoryChat
	for _, ref := range q.Chats {
		id, ok := strings.CutPrefix(g.original[ref], "chat:")
		if _, seen := g.listed[id]; !ok || seen {
			return nil, errStep
		}
		filing, ok := g.index.store.chatSources[id]
		if !ok {
			return nil, errStep
		}
		list = append(list, history.HistoryChat{ID: id, Kind: "unlisted", Source: filing})
	}
	if err := g.plan.Regenerate(list, r.now()); err != nil {
		return nil, err
	}
	n, err := g.plan.Review(true)
	if err != nil {
		return nil, err
	}
	r.revision = r.assets.HistoryRevision()
	if n > 0 {
		why := newReason("plan_changed", "count", strconv.Itoa(n))
		if r.ctl.recordBlock(r.assets.DataDir(), g.config.Name, why, r.now(), r.ctl.host.Logf) {
			r.ctl.stopped(r.ctx, g.config.Name, why)
		}
		r.order = slices.DeleteFunc(r.order, func(ref string) bool { return ref == g.ref })
		delete(r.sources, g.ref)
	} else {
		err = r.list(g)
	}
	return n, err
}

// An unreadable chat grants one scoped lookup. Bind both endpoints and the
// usable rows to the positions that were already known before the refusal.
func (p *resultPage) restrictHits(g *grant) {
	c := p.chat
	ps := c.previous.Positions
	if ps == nil {
		return
	}
	p.known = map[string]bool{}
	add := func(pos int64, at time.Time) {
		if !p.cached && at.IsZero() || !at.IsZero() && at.Before(c.cut) {
			return
		}
		p.known[strconv.FormatInt(pos, 10)] = true
		if p.first.IsZero() || at.Before(p.first) {
			p.first = at
		}
		if at.After(p.last) {
			p.last = at
		}
	}
	for _, a := range ps.Anchors {
		add(a.Pos, a.At)
	}
	if c.read.Need.Mine && len(ps.Dropped) > 0 && g.index != nil && g.index.chat == c {
		dropped := map[int64]bool{}
		for _, pos := range ps.Dropped {
			dropped[pos] = true
		}
		for _, a := range g.index.rows {
			pos, err := strconv.ParseInt(a.Position, 10, 64)
			if err == nil && dropped[pos] && slices.ContainsFunc(a.Message.Reactions, func(x history.SourceReaction) bool { return x.Mine && strings.TrimSpace(x.Key) != "" }) {
				add(pos, a.At)
			}
		}
	}
}
