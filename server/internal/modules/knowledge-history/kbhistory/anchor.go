package kbhistory

import (
	"context"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// A personal read (only what the mentions and mine rules keep) from a source that can search (history_anchors), whose
// positions are consecutive numbers:
//
//  1. The owner's messages (sent and mentioned) are gathered for the whole account, one calendar year at a time from
//     this year back as far as a personal read goes (the source's back_days, else the personal rules' days), into
//     history/anchors-<source>.json, then grouped by chat. A chat the plan does not list (often one the account left)
//     is added to it, by its anchors; the selection judges it as a group.
//  2. In each chat, the window around every anchor is read: the mine rule's context on each side of the owner's own
//     messages, the message alone for one that only mentions the owner. Around the anchor first, then before or after
//     what was read until the window is covered. Windows that overlap or touch merge, and what was read already is
//     never asked for again. A message read that is the owner's or mentions the owner becomes an anchor too (a
//     search can miss one). Once every window is read, each gap between two windows gets one omission line with the
//     number of positions it leaves out, and so does the gap below the oldest window; above the newest none is
//     written, since the newer messages may be the live archive's.
//  3. A year the search found nothing in is taken as not covered by it (an index may not reach that far back): there,
//     anchor chats are read backwards through kb.AnchorFilter instead, that year only, and only the years since the
//     conversation began (one page around position 0 says when, unless the windows reached it).
//
// A chat that cannot be read any more (unreadable, not found) keeps only the anchors' own messages the search
// returned. A chat whose positions are not numbers is read backwards through the filter, as from a source that
// cannot search.

// maxAnchorCursorBytes is the hub's own guard before sending an opaque search cursor. A connector or its source may
// reject a much smaller cursor than the transport allows, so an oversized next cursor is never persisted and paged
// further: its window is split and the children start from their first page.
const maxAnchorCursorBytes = 512 * 1024

// An anchor window wider than a day can be split again. A day or less is the floor: a rejection there makes the
// period partial and the year falls back to reading the chats backwards, as a refused year did before periods.
const minAnchorSplitWindow = 24 * time.Hour

// A legacy window wider than this is split by calendar month first; smaller ones are bisected.
const anchorMonthlySplitSpan = 45 * 24 * time.Hour

// historyAnchorPeriod is one searched part of a year. The periods of a year cover [Since, Until] without overlap and
// are newest first. Their cursors belong to that exact window and must never be reused for another window.
type historyAnchorPeriod struct {
	Since   time.Time `json:"since"`
	Until   time.Time `json:"until"`
	Cursor  string    `json:"cursor,omitempty"`
	Done    bool      `json:"done,omitempty"`
	Hits    int       `json:"hits"`
	Partial bool      `json:"partial,omitempty"`
}

type historyAnchorYear struct {
	Year   int       `json:"year"`
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
	Cursor string    `json:"cursor,omitempty"`
	Done   bool      `json:"done,omitempty"`
	Hits   int       `json:"hits"`
	// Partial: the search of this year ended before its last page (a page refused, or More with no cursor to go
	// on), so its hits are not all of the owner's messages that year: the year is not covered either.
	Partial bool `json:"partial,omitempty"`
	// Periods splits the year's search windows. Year, Since, Until, Done, Hits and Partial stay the year-level
	// aggregate and the fallback unit; PositionState.Fallback is unchanged. An old file has no periods.
	Periods []historyAnchorPeriod `json:"periods,omitempty"`
}

// historyAnchorKey identifies a hit within one source. A position is the message's identity in its chat; a search
// can return the same message once as mine and once as a mention, which merges into one record with both flags.
type historyAnchorKey struct {
	chat     string
	position string
}

// historyAnchorsCache is anchors-<source>.json. The file starts with one full snapshot line (Format 1), followed by
// one delta line per save; the runtime fields below are never persisted.
type historyAnchorsCache struct {
	Format  int                           `json:"format,omitempty"`
	Source  string                        `json:"source"`
	Years   []historyAnchorYear           `json:"years"`
	Anchors []connectorwire.HistoryAnchor `json:"anchors,omitempty"`
	Done    bool                          `json:"done,omitempty"`
	// Since is how far back the years go; a selection that goes further back adds the years before it.
	Since     time.Time `json:"since,omitzero"`
	UpdatedAt time.Time `json:"updated_at"`

	anchorIndex map[historyAnchorKey]int
	// savedYears is the year state already present in the file. Comparing the small year/period slice at each save
	// avoids writing the whole anchor store again.
	savedYears map[int]historyAnchorYear
	// pendingAnchors are the merges received since the last successful save, coalesced by chat and position.
	pendingAnchors     []connectorwire.HistoryAnchor
	pendingAnchorIndex map[historyAnchorKey]int
	deltaBytes         int64
	// compactAfter overrides historyAnchorCompactAfter in tests.
	compactAfter int64
	needsCompact bool
	// Write accounting for the scaling test and operational diagnostics.
	writeBytes     int64
	appendBytes    int64
	fullBytes      int64
	maxAppendBytes int64
	fullWrites     int
}

// since is how far back the gathered years go.
func (c *historyAnchorsCache) since() time.Time {
	if !c.Since.IsZero() || len(c.Years) == 0 {
		return c.Since
	}
	return c.Years[len(c.Years)-1].Since
}

// covers says whether the cache finished gathering anchors back to cut.
func (c *historyAnchorsCache) covers(cut time.Time) bool {
	return c.Done && len(c.Years) > 0 && !cut.Before(c.since())
}

// reach makes the years go back to cut: the years missing are added, and one that was cut short is gathered again
// from the start (its anchors found twice count once).
func (c *historyAnchorsCache) reach(now, cut time.Time, zone *time.Location) {
	if len(c.Years) > 0 && !cut.Before(c.since()) {
		return
	}
	for _, y := range historyYears(now, cut, zone) {
		i := slices.IndexFunc(c.Years, func(x historyAnchorYear) bool { return x.Year == y.Year })
		switch {
		case i < 0:
			c.Years = append(c.Years, y)
			c.Done = false
		case y.Since.Before(c.Years[i].Since):
			c.Years[i].Since, c.Years[i].Cursor, c.Years[i].Done = y.Since, "", false
			c.Years[i].Hits, c.Years[i].Partial = 0, false
			// The old cursors belong to the narrower window. The year is searched again from its new start in
			// fresh monthly periods; anchors already in cache are merged by key rather than appended twice.
			c.Years[i].Periods = historyAnchorMonths(y.Since, c.Years[i].Until, zone)
			c.Done = false
		}
	}
	sort.SliceStable(c.Years, func(i, j int) bool { return c.Years[i].Year > c.Years[j].Year })
	c.Since = cut.UTC()
}

func historyAnchorsPath(data, source string) string {
	return filepath.Join(Dir(data), "anchors-"+kb.SafeID(source)+".json")
}

func loadHistoryAnchors(data, source string) (*historyAnchorsCache, error) {
	c, err := readHistoryAnchors(historyAnchorsPath(data, source), source)
	if err != nil {
		return nil, err
	}
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.pendingAnchors = nil
	c.pendingAnchorIndex = make(map[historyAnchorKey]int)
	return c, nil
}

func sanitizeHistoryAnchor(a *connectorwire.HistoryAnchor) {
	if a.Message == nil {
		return
	}
	m := *a.Message // identity hints are kept in memory only
	m.SenderHandles = nil
	a.Message = &m
}

func mergeHistoryAnchor(dst *connectorwire.HistoryAnchor, src connectorwire.HistoryAnchor) {
	dst.Mine = dst.Mine || src.Mine
	dst.Mention = dst.Mention || src.Mention
	if dst.At.IsZero() && !src.At.IsZero() {
		dst.At = src.At
	}
	if dst.Source == "" {
		dst.Source = src.Source
	}
	if dst.Message == nil && src.Message != nil {
		m := *src.Message
		m.SenderHandles = nil
		dst.Message = &m
	}
}

// dedupeAnchors merges repeated keys in place, keeping the first record's order.
func (c *historyAnchorsCache) dedupeAnchors() {
	c.anchorIndex = make(map[historyAnchorKey]int, len(c.Anchors))
	out := make([]connectorwire.HistoryAnchor, 0, len(c.Anchors))
	for _, a := range c.Anchors {
		if a.Chat == "" || a.Position == "" {
			out = append(out, a) // not usable as a search anchor; leave untouched rather than deleting user data
			continue
		}
		k := historyAnchorKey{chat: a.Chat, position: a.Position}
		if i, ok := c.anchorIndex[k]; ok {
			mergeHistoryAnchor(&out[i], a)
			continue
		}
		c.anchorIndex[k] = len(out)
		out = append(out, a)
	}
	c.Anchors = out
}

// addAnchor appends a new hit or merges its classes into the one already stored. It reports whether a new record
// was added, which is the only case that raises hit counts. The incoming merge is also queued for the next delta;
// replay applies the same merge, so both a new record and new classes on an existing one survive a restart.
func (c *historyAnchorsCache) addAnchor(a connectorwire.HistoryAnchor) bool {
	if a.Chat == "" || a.Position == "" {
		return false
	}
	sanitizeHistoryAnchor(&a)
	if c.anchorIndex == nil {
		c.dedupeAnchors()
	}
	c.queuePendingAnchor(a)
	return c.mergeAnchor(a)
}

// mergeAnchor applies one incoming hit without queuing it for another write (journal replay and compaction setup).
func (c *historyAnchorsCache) mergeAnchor(a connectorwire.HistoryAnchor) bool {
	if a.Chat == "" || a.Position == "" {
		return false
	}
	if c.anchorIndex == nil {
		c.dedupeAnchors()
	}
	k := historyAnchorKey{chat: a.Chat, position: a.Position}
	if i, ok := c.anchorIndex[k]; ok {
		mergeHistoryAnchor(&c.Anchors[i], a)
		return false
	}
	c.anchorIndex[k] = len(c.Anchors)
	c.Anchors = append(c.Anchors, a)
	return true
}

func (c *historyAnchorsCache) queuePendingAnchor(a connectorwire.HistoryAnchor) {
	k := historyAnchorKey{chat: a.Chat, position: a.Position}
	if c.pendingAnchorIndex == nil {
		c.pendingAnchorIndex = make(map[historyAnchorKey]int)
	}
	if i, ok := c.pendingAnchorIndex[k]; ok {
		mergeHistoryAnchor(&c.pendingAnchors[i], a)
		return
	}
	c.pendingAnchorIndex[k] = len(c.pendingAnchors)
	c.pendingAnchors = append(c.pendingAnchors, a)
}

func historyAnchorAt(a connectorwire.HistoryAnchor) time.Time {
	if !a.At.IsZero() || a.Message == nil {
		return a.At
	}
	return a.Message.At
}

func (d *historyDriver) saveAnchors(ctx context.Context, c *historyAnchorsCache) error {
	if err := saveHistoryAnchors(d.data, d.source, c, d.now()); err != nil {
		return failed(ctx, "anchors_save_failed", err)
	}
	return nil
}

// uncovered are the years whose search found nothing or did not finish, newest first.
func (c *historyAnchorsCache) uncovered() []int {
	var out []int
	for _, y := range c.Years {
		if y.Done && (y.Hits == 0 || y.Partial) {
			out = append(out, y.Year)
		}
	}
	return out
}

// historyYears are the calendar years from now back to the text retention (in zone), newest first.
func historyYears(now, cut time.Time, zone *time.Location) []historyAnchorYear {
	now = now.In(zone)
	var out []historyAnchorYear
	for y := now.Year(); y >= cut.In(zone).Year(); y-- {
		since := time.Date(y, 1, 1, 0, 0, 0, 0, zone)
		until := time.Date(y+1, 1, 1, 0, 0, 0, 0, zone).Add(-time.Second)
		if since.Before(cut) {
			since = cut
		}
		if until.After(now) {
			until = now
		}
		out = append(out, historyAnchorYear{Year: y, Since: since.UTC(), Until: until.UTC(),
			Periods: historyAnchorMonths(since.UTC(), until.UTC(), zone)})
	}
	return out
}

// historyAnchorMonths covers [since, until] with natural calendar months in zone, newest first. The first and last
// month are clipped to the exact bounds, so a retention cutoff in the middle of a month does not search before it.
func historyAnchorMonths(since, until time.Time, zone *time.Location) []historyAnchorPeriod {
	if zone == nil {
		zone = time.UTC
	}
	if since.IsZero() || until.IsZero() || until.Before(since) {
		return nil
	}
	var out []historyAnchorPeriod
	end := until
	for !end.Before(since) {
		z := end.In(zone)
		start := time.Date(z.Year(), z.Month(), 1, 0, 0, 0, 0, zone)
		if start.Before(since) {
			start = since
		}
		out = append(out, historyAnchorPeriod{Since: start.UTC(), Until: end.UTC()})
		if !start.After(since) {
			break
		}
		end = start.Add(-time.Second)
	}
	return out
}

// splitHistoryAnchorWindow turns one too-large window into smaller ones, newest first. A wide legacy window becomes
// natural months; a narrower one is bisected with a one-second boundary so both children cover the old range.
func splitHistoryAnchorWindow(p historyAnchorPeriod, zone *time.Location) []historyAnchorPeriod {
	if p.Until.Sub(p.Since) > anchorMonthlySplitSpan {
		if out := historyAnchorMonths(p.Since, p.Until, zone); len(out) > 1 {
			return out
		}
	}
	// Truncate to a whole second: an odd-second span otherwise puts mid at .500 and mid+1s at .500, leaving the
	// whole-second message between the old Until and the new Since unsearched. The stored windows use inclusive
	// whole-second bounds, so [since, mid] and [mid+1s, until] are contiguous.
	mid := p.Since.Add(p.Until.Sub(p.Since) / 2).Truncate(time.Second)
	if !mid.After(p.Since) || !mid.Before(p.Until) {
		return nil
	}
	return []historyAnchorPeriod{
		{Since: mid.Add(time.Second).UTC(), Until: p.Until},
		{Since: p.Since, Until: mid},
	}
}

func canSplitHistoryAnchorWindow(p historyAnchorPeriod) bool {
	return p.Until.Sub(p.Since) > minAnchorSplitWindow
}

// aggregateHistoryAnchorYear recomputes the year's old fields from its periods. The year-level cursor is never used
// while periods exist: it belongs to a whole-year query and would be invalid for every child window.
func aggregateHistoryAnchorYear(y *historyAnchorYear) {
	if len(y.Periods) == 0 {
		return
	}
	y.Cursor = ""
	y.Hits, y.Partial, y.Done = 0, false, true
	for i := range y.Periods {
		p := &y.Periods[i]
		y.Hits += max(p.Hits, 0)
		y.Partial = y.Partial || p.Partial
		if !p.Done {
			y.Done = false
		}
	}
}

// periodIndexAt is the period containing at, or -1 when the time is outside every period.
func (y *historyAnchorYear) periodIndexAt(at time.Time) int {
	if at.IsZero() {
		return -1
	}
	for i := range y.Periods {
		if !at.Before(y.Periods[i].Since) && !at.After(y.Periods[i].Until) {
			return i
		}
	}
	return -1
}

// recountYearHits rebuilds each period's Hits from the unique anchors already cached. It runs when periods are
// created or split, so hits found before a split are counted once in the child that contains their message time.
// Anchors without a usable time, and times outside the year, are charged to the newest year's first period only;
// otherwise the same undatable anchor would make every older year look non-empty.
func (c *historyAnchorsCache) recountYearHits(y *historyAnchorYear, catchAll bool) {
	for i := range y.Periods {
		y.Periods[i].Hits = 0
	}
	for _, a := range c.Anchors {
		at := historyAnchorAt(a)
		j := y.periodIndexAt(at)
		if j < 0 {
			insideYear := !at.IsZero() && !at.Before(y.Since) && !at.After(y.Until)
			if !insideYear && !catchAll {
				continue
			}
			j = 0
		}
		y.Periods[j].Hits++
	}
	aggregateHistoryAnchorYear(y)
}

// noteNewHit charges a newly appended anchor to the period covering its time. A source that returns a hit just
// outside the asked window still counts in the period that returned it.
func (y *historyAnchorYear) noteNewHit(a connectorwire.HistoryAnchor, current int) {
	if j := y.periodIndexAt(historyAnchorAt(a)); j >= 0 {
		y.Periods[j].Hits++
		return
	}
	if current >= 0 && current < len(y.Periods) {
		y.Periods[current].Hits++
	}
}

// prepareHistoryAnchorPeriods upgrades one year's persisted state in place. Completed years without periods are
// left alone. An unfinished whole-year cursor is inherited by one window with its old progress, so a compatible
// old file resumes exactly where it stopped; an old writer's cursor is also recognized when periods exist, because
// that cursor was made for the whole-year query, not for the stored periods.
func (c *historyAnchorsCache) prepareHistoryAnchorPeriods(y *historyAnchorYear, zone *time.Location) {
	if y.Done {
		if y.Cursor != "" && len(y.Periods) > 0 {
			// An older writer ignored periods and finished the whole year. Its year-level hits and partial flag
			// are authoritative; do not let stale per-period progress mark that completed year unfinished.
			hits, partial := y.Hits, y.Partial
			for i := range y.Periods {
				y.Periods[i].Done, y.Periods[i].Hits, y.Periods[i].Partial = true, 0, false
			}
			y.Periods[0].Hits, y.Periods[0].Partial = hits, partial
			aggregateHistoryAnchorYear(y)
		}
		y.Cursor = ""
		return
	}
	inherited := false
	if !y.Done && y.Cursor != "" {
		// Carry the old hit count and partial flag with the cursor; they describe the same whole-year search.
		y.Periods = []historyAnchorPeriod{{Since: y.Since, Until: y.Until, Cursor: y.Cursor, Hits: y.Hits, Partial: y.Partial}}
		inherited = true
	} else if len(y.Periods) == 0 && !y.Done {
		y.Periods = historyAnchorMonths(y.Since, y.Until, zone)
	}
	if len(y.Periods) == 0 {
		return
	}
	y.Cursor = ""
	if !inherited {
		// New, reset and already-periodized years derive their hit counts from the deduplicated anchor store;
		// a repeated scan therefore cannot raise Hits without adding an anchor.
		catchAll := len(c.Years) > 0 && &c.Years[0] == y
		c.recountYearHits(y, catchAll)
	} else {
		aggregateHistoryAnchorYear(y)
	}
}

// gatherAnchors gathers the source's anchors once (going on where it stopped, and further back when the selection
// goes further), when the selection reads a chat of the plan personally that is not finished yet, or would read a
// chat the search finds outside the list; then adds the chats the plan does not list.
func (d *historyDriver) gatherAnchors(ctx context.Context) error {
	p, ok, err := LoadPlan(d.data, d.source)
	if err != nil || !ok {
		return halt(false, "plan_gone")
	}
	cache, err := loadHistoryAnchors(d.data, d.source)
	if err != nil {
		return halt(true, "anchors_unreadable")
	}
	e, err := d.eng(ctx)
	if err != nil {
		return halt(false, "kb_unavailable")
	}
	sel, ret := Selection(e)
	days, need := 0, false
	if u := unlistedNeed(sel, ret, d.source); u.Read {
		days, need = u.Days, !cache.covers(e.CutoffFor(u.Days))
	}
	for _, r := range planReading(*p, sel, ret) {
		if r.need.Whole {
			continue
		}
		days = max(days, r.need.Days)
		if !historyChatDone(d.data, kb.ChatID(r.chat.FiledAs, r.chat.ID), r.need) {
			need = true
		}
	}
	if !need || days == 0 {
		return nil
	}
	cache.reach(d.now(), e.CutoffFor(days), e.Store.Zone())
	if !cache.Done {
		for i := range cache.Years {
			if err := d.gatherYear(ctx, cache, &cache.Years[i], e.Store.Zone()); err != nil {
				return err
			}
		}
		cache.Done = true
		if err := d.saveAnchors(ctx, cache); err != nil {
			return err
		}
	}
	return d.addUnlisted(ctx, cache)
}

// historyAnchorRequestRefused lists request/window rejections that a smaller search window may fix. Authorization
// and membership codes are deliberately absent: they keep the existing refused handling and never multiply into
// one request per child window.
var historyAnchorRequestRefused = map[string]bool{
	"bad_request":             true,
	"cursor_expired":          true,
	"cursor_invalid":          true,
	"cursor_too_large":        true,
	"cursor_too_long":         true,
	"invalid_argument":        true,
	"invalid_cursor":          true,
	"invalid_input":           true,
	"invalid_parameter":       true,
	"invalid_request":         true,
	"invalid_window":          true,
	"query":                   true,
	"range_too_large":         true,
	"window_too_large":        true,
	"history_anchors_refused": true,
	"anchors_refused":         true,
	"search_refused":          true,
}

// gatherYear pages through one year's periods, newest first.
func (d *historyDriver) gatherYear(ctx context.Context, cache *historyAnchorsCache, y *historyAnchorYear, zone *time.Location) error {
	cache.prepareHistoryAnchorPeriods(y, zone)
	if len(y.Periods) == 0 {
		if y.Done {
			return nil // a completed legacy year is never searched again just because it has no periods
		}
		y.Done, y.Partial = true, true
	}
	aggregateHistoryAnchorYear(y)
	if err := d.saveAnchors(ctx, cache); err != nil {
		return err
	}
	for i := 0; i < len(y.Periods); i++ {
		if y.Periods[i].Done {
			continue
		}
		split, err := d.gatherPeriod(ctx, cache, y, i, zone)
		if err != nil {
			return err
		}
		if split {
			i-- // the children replaced period i; start with their newest one
		}
	}
	aggregateHistoryAnchorYear(y)
	return d.saveAnchors(ctx, cache)
}

// gatherPeriod pages through one period until it is done or has to be split. split reports that y.Periods changed
// and the caller must reload the current index.
func (d *historyDriver) gatherPeriod(ctx context.Context, cache *historyAnchorsCache, y *historyAnchorYear, idx int, zone *time.Location) (split bool, err error) {
	for {
		p := &y.Periods[idx]
		if len(p.Cursor) > maxAnchorCursorBytes {
			if canSplitHistoryAnchorWindow(*p) {
				children := splitHistoryAnchorWindow(*p, zone)
				if len(children) > 0 {
					y.Periods = slices.Replace(y.Periods, idx, idx+1, children...)
					catchAll := len(cache.Years) > 0 && &cache.Years[0] == y
					cache.recountYearHits(y, catchAll)
					aggregateHistoryAnchorYear(y)
					if err := d.saveAnchors(ctx, cache); err != nil {
						return false, err
					}
					return true, nil
				}
			}
			// A day or less cannot be made smaller usefully. Do not send or persist the poisoned cursor: the
			// year is partial and its chats fall back to a backward read.
			p.Cursor, p.Done, p.Partial = "", true, true
			aggregateHistoryAnchorYear(y)
			if err := d.saveAnchors(ctx, cache); err != nil {
				return false, err
			}
			return false, nil
		}
		q := connectorwire.HistoryAnchorsQuery{Since: p.Since, Until: p.Until, Cursor: p.Cursor, Limit: d.pacer.pace.PageLimit}
		var ans connectorwire.HistoryAnchors
		c, callErr := d.call(ctx, "history_anchors", d.source, "", false, func(cctx context.Context) (int, string, string, error) {
			a, err := d.src.Anchors(cctx, d.source, q)
			ans = a
			res := "ok"
			if a.Pace != nil {
				res = "paced"
			}
			return len(a.Anchors), res, paceText(a.Pace), err
		})
		if callErr != nil {
			return false, callErr
		}
		switch {
		case c.err != nil:
			o, code := c.Classify()
			explicit := historyAnchorRequestRefused[code]
			// Older connectors lose the stable code of a rejected continuation request and it arrives as
			// "error". A bad opaque cursor is then indistinguishable from other permanent failures, so try a
			// split only after a cursor page: the child's first page keeps the existing stop behavior if the
			// window itself is refused. Timeouts, closed connections, auth, unreadable and transient codes are
			// never candidates (only the missing-code case reaches this fallback).
			suspect := code == "error" && p.Cursor != "" && o == StopIt
			switch {
			case (explicit || suspect) && canSplitHistoryAnchorWindow(*p):
				split = true
			case explicit || suspect:
				p.Cursor, p.Done, p.Partial = "", true, true
			default:
				switch o {
				case historyPauseIt:
					if c.stop != nil {
						return false, c.stop
					}
					if err := d.pause(ctx, d.pauseWait(code), pauseFor(code)); err != nil {
						return false, err
					}
					continue
				case StopIt:
					return false, HaltWhy(true, c.stopWhy(code))
				}
				// A chat/window refusal that splitting cannot improve keeps the old behavior: the year is
				// partial and its chats are read backwards.
				p.Cursor, p.Done, p.Partial = "", true, true
			}
		case ans.Pace != nil && ans.Pace.Stop:
			return false, historySourceStop(ans.Pace)
		case ans.Pace != nil:
			if c.stop != nil {
				return false, c.stop
			}
			if err := d.pause(ctx, d.pauseWait(paceText(ans.Pace)), pauseFor(paceText(ans.Pace))); err != nil {
				return false, err
			}
			continue
		default:
			for _, a := range ans.Anchors {
				if cache.addAnchor(a) {
					y.noteNewHit(a, idx)
				}
			}
			switch {
			case ans.More && len(ans.Next) > maxAnchorCursorBytes && canSplitHistoryAnchorWindow(*p):
				// The next cursor is already too large. Drop it and search both smaller windows from page one;
				// the hits this page added stay in cache and are deduplicated when seen again.
				split = true
			case !ans.More || ans.Next == "" || ans.Next == p.Cursor:
				// More with no new cursor: the rest of this window cannot be paged to, so it is not covered.
				p.Cursor, p.Done = "", true
				p.Partial = ans.More
			case len(ans.Next) > maxAnchorCursorBytes:
				// At the split floor there is no smaller useful window; never store the oversized cursor.
				p.Cursor, p.Done, p.Partial = "", true, true
			default:
				p.Cursor = ans.Next
			}
		}
		if split {
			children := splitHistoryAnchorWindow(*p, zone)
			if len(children) == 0 {
				p.Cursor, p.Done, p.Partial = "", true, true
				split = false
			} else {
				y.Periods = slices.Replace(y.Periods, idx, idx+1, children...)
				catchAll := len(cache.Years) > 0 && &cache.Years[0] == y
				cache.recountYearHits(y, catchAll)
			}
		}
		aggregateHistoryAnchorYear(y)
		if err := d.saveAnchors(ctx, cache); err != nil {
			return false, err
		}
		if err := d.after(ctx, c); err != nil {
			return false, err
		}
		if !split && p.Done {
			return false, nil
		}
		if split {
			return true, nil
		}
	}
}

// addUnlisted adds the chats anchors were found in that the plan does not list. Ones the selection reads take the
// plan's approval back, as new chats in a refreshed list do (the approval's fingerprint does not have them): the run
// ends at the next call, the owner is told, and nothing of them is read until the owner approves the plan again.
func (d *historyDriver) addUnlisted(ctx context.Context, cache *historyAnchorsCache) error {
	p, ok, err := LoadPlan(d.data, d.source)
	if err != nil || !ok {
		return halt(false, "plan_gone")
	}
	added, err := addUnlistedChats(p, cache.Anchors)
	if err != nil {
		return failed(ctx, "plan_save_failed", err)
	}
	if len(added) == 0 {
		return nil
	}
	if err := SavePlan(d.data, p); err != nil {
		return failed(ctx, "plan_save_failed", err)
	}
	return d.gate(ctx)
}

// historyAnchorKind is whether an anchor the search found is read around (the owner's own message: Mine) and whether
// it is wanted at all, for what the chat needs. A hit that says neither is taken as the owner's.
func historyAnchorKind(a connectorwire.HistoryAnchor, need kb.ReadPlan) (mine, ok bool) {
	own := a.Mine || !a.Mention
	switch {
	case own && need.Mine:
		return true, true
	case a.Mention && need.Mentions:
		return false, true
	}
	return false, false
}

// initPositions starts a chat's personal read from the anchors gathered (within the chat's days): by position, or
// (positions that are not numbers) through the filter. Nothing to read at all: done.
func (d *historyDriver) initPositions(e *kb.Engine, w historyWork, st *kb.HistoryState) {
	cache, err := loadHistoryAnchors(d.data, d.source)
	if err != nil {
		cache = &historyAnchorsCache{}
	}
	cut := e.CutoffFor(w.need.Days)
	ps := &kb.PositionState{Fallback: slices.DeleteFunc(cache.uncovered(), func(y int) bool {
		_, end := historyYearBounds(y, e.Store.Zone())
		return !end.After(cut)
	})}
	at := map[int64]int{}
	for _, a := range cache.Anchors {
		if a.Chat != w.chat.ID {
			continue
		}
		mine, ok := historyAnchorKind(a, w.need)
		if !ok || !a.At.IsZero() && a.At.Before(cut) {
			continue
		}
		p, err := strconv.ParseInt(a.Position, 10, 64)
		if err != nil || p < 0 {
			st.Filter = &kb.AnchorFilterState{} // not numbers: read backwards through the filter
			return
		}
		if i, ok := at[p]; ok {
			ps.Anchors[i].Mine = ps.Anchors[i].Mine || mine
			continue
		}
		at[p] = len(ps.Anchors)
		ps.Anchors = append(ps.Anchors, kb.PositionAnchor{Pos: p, At: a.At, Mine: mine})
	}
	sort.Slice(ps.Anchors, func(i, j int) bool { return ps.Anchors[i].Pos < ps.Anchors[j].Pos })
	st.Positions = ps
	if len(ps.Anchors) == 0 && len(ps.Fallback) == 0 {
		st.State = kb.HistoryDone
	}
}

// historyWindow is a merged window of positions, inclusive.
type historyWindow struct{ lo, hi int64 }

// historySpan is how far a window reaches on each side of an anchor: mineSpan (the mine rule's context) around the
// owner's own message, mentionSpan (the mentions rule's context) around one that only mentions the owner. A zero
// span keeps the anchor message alone.
func historySpan(a kb.PositionAnchor, mineSpan, mentionSpan int) int64 {
	if a.Mine {
		return int64(mineSpan)
	}
	return int64(mentionSpan)
}

// historyWindows are the anchors' windows (historySpan on each side, with the class's span), merged where they
// overlap or touch, oldest first.
func historyWindows(anchors []kb.PositionAnchor, mineSpan, mentionSpan int) []historyWindow {
	if len(anchors) == 0 {
		return nil
	}
	raw := make([]historyWindow, len(anchors))
	for i, a := range anchors {
		r := max(int64(0), historySpan(a, mineSpan, mentionSpan))
		hi := a.Pos + r
		if a.Pos > math.MaxInt64-r {
			hi = math.MaxInt64
		}
		raw[i] = historyWindow{lo: max(0, a.Pos-r), hi: hi}
	}
	sort.Slice(raw, func(i, j int) bool {
		if raw[i].lo != raw[j].lo {
			return raw[i].lo < raw[j].lo
		}
		return raw[i].hi < raw[j].hi
	})
	out := raw[:1]
	for _, w := range raw[1:] {
		last := &out[len(out)-1]
		if last.hi == math.MaxInt64 || w.lo <= last.hi+1 {
			last.hi = max(last.hi, w.hi)
			continue
		}
		out = append(out, w)
	}
	return out
}

// historyCover adds [lo, hi] to the merged ranges have.
func historyCover(have [][2]int64, lo, hi int64) [][2]int64 {
	if hi < lo {
		return have
	}
	have = append(have, [2]int64{lo, hi})
	sort.Slice(have, func(i, j int) bool { return have[i][0] < have[j][0] })
	out := have[:1]
	for _, r := range have[1:] {
		last := &out[len(out)-1]
		if r[0] <= last[1]+1 || last[1] == math.MaxInt64 {
			last[1] = max(last[1], r[1])
			continue
		}
		out = append(out, r)
	}
	return out
}

func historyCovered(have [][2]int64, p int64) bool {
	for _, r := range have {
		if p >= r[0] && p <= r[1] {
			return true
		}
	}
	return false
}

// historyGap is the newest part of w that have does not cover (false: w is covered).
func historyGap(have [][2]int64, w historyWindow) (int64, int64, bool) {
	hi := w.hi
	for hi >= w.lo {
		if !historyCovered(have, hi) {
			lo := hi
			for lo > w.lo && !historyCovered(have, lo-1) {
				lo--
			}
			return lo, hi, true
		}
		for _, r := range have { // jump below the range covering hi
			if hi >= r[0] && hi <= r[1] {
				hi = r[0] - 1
				break
			}
		}
	}
	return 0, 0, false
}

func (d *historyDriver) stepPositional(ctx context.Context, e *kb.Engine, w historyWork, st *kb.HistoryState) (bool, error) {
	ps := st.Positions
	if ps.WindowsDone {
		return d.stepFallback(ctx, e, w, st)
	}
	// The spans are the approved read plan's (the source's history view, resolved per the chat's filing source):
	// mine context for owner anchors, mention context for mention-only anchors.
	mineSpan, mentionSpan := w.need.Context, w.need.MentionContext
	// The mention predicate is the Selection's single rule for this chat's history view — the same
	// MentionOwns the backward AnchorFilter and WriteHistory's Evaluate use, so include_all and
	// IgnoreBotSenders cannot diverge between the positional and backward paths. The search anchors
	// gathered earlier carry neither sender_type nor mention-all distinction, so both mention filters
	// for a search hit are applied once an around page returns the full message below.
	sel, _ := Selection(e)
	hsel := sel.HistoryView(d.source)
	filing := w.chat.FiledAs
	mentionPred := func(m kb.SourceMessage) bool {
		return hsel.MentionOwns(filing, kb.MessageFactsOf(m))
	}
	mentionRule := hsel.EffectiveMessageRule(filing, kb.RuleMentions)
	ignoreBotMentions := mentionRule.IgnoreBotSenders != nil && *mentionRule.IgnoreBotSenders
	excludeAtAllMentions := mentionRule.IncludeAll != nil && !*mentionRule.IncludeAll
	windows := historyWindows(ps.Anchors, mineSpan, mentionSpan)
	var a, b int64
	found := false
	for i := len(windows) - 1; i >= 0 && !found; i-- {
		a, b, found = historyGap(ps.Have, windows[i])
	}
	if !found {
		if err := d.markGaps(ctx, e, w, ps, mineSpan, mentionSpan); err != nil {
			return false, err
		}
		ps.WindowsDone = true
		done := len(ps.Fallback) == 0
		if done {
			st.State = kb.HistoryDone
		}
		return done, d.saveState(ctx, e, w, st)
	}
	var q connectorwire.HistoryQuery
	for i := len(ps.Anchors) - 1; i >= 0; i-- {
		if p := ps.Anchors[i].Pos; p >= a && p <= b && !historyCovered(ps.Have, p) {
			q.Around = strconv.FormatInt(p, 10)
			break
		}
	}
	if q.Around == "" {
		if a > 0 && historyCovered(ps.Have, a-1) {
			q.After = strconv.FormatInt(a-1, 10)
		} else {
			q.Before = strconv.FormatInt(b+1, 10)
		}
	}
	page, c, callErr := d.page(ctx, w, q)
	if handled, done, err := d.answered(ctx, e, w, st, page, c, callErr, func() error { return d.keepAnchorHits(ctx, e, w) }); handled {
		return done, err
	}
	before := slices.Clone(ps.Have)
	lo, hi := int64(math.MaxInt64), int64(-1)
	var parsed []kb.SourceMessage
	var pos []int64
	msgByPos := map[int64]kb.SourceMessage{}
	for _, m := range page.Messages {
		p, err := strconv.ParseInt(m.Position, 10, 64)
		if err != nil || p < 0 {
			continue
		}
		parsed, pos = append(parsed, m), append(pos, p)
		msgByPos[p] = m
		lo, hi = min(lo, p), max(hi, p)
		mine := w.need.Mine && m.Mine
		if !mine && !(w.need.Mentions && mentionPred(m)) {
			continue
		}
		if i := slices.IndexFunc(ps.Anchors, func(x kb.PositionAnchor) bool { return x.Pos == p }); i >= 0 {
			ps.Anchors[i].Mine = ps.Anchors[i].Mine || mine
		} else {
			ps.Anchors = append(ps.Anchors, kb.PositionAnchor{Pos: p, At: m.At, Mine: mine})
		}
	}
	sort.Slice(ps.Anchors, func(i, j int) bool { return ps.Anchors[i].Pos < ps.Anchors[j].Pos })
	// A search-found mention anchor has no sender class or @all flag of its own (history.anchors returns
	// position, time and the mine/mention flags; the around page is the first place the full SourceMessage
	// arrives). When that page proves a mention-class anchor is excluded by the effective mentions rule
	// (a bot/agent sender when IgnoreBotSenders is on, or an @all-only message when include_all is false),
	// drop it before windows are rebuilt so it opens no NearMention window and is not written as a mention.
	// A same-position owner anchor (Mine merged from a mine hit or from m.Mine above) keeps its mine window;
	// pages that omit sender_type or mention flags fail open.
	// droppedMentionAnchors is read again by the gap give-up block below.
	var droppedMentionAnchors []int64
	if ignoreBotMentions || excludeAtAllMentions {
		for _, a := range ps.Anchors {
			if a.Mine {
				continue
			}
			m, ok := msgByPos[a.Pos]
			if !ok {
				continue
			}
			if (ignoreBotMentions && kb.SenderIsBot(m.SenderType)) ||
				(excludeAtAllMentions && m.MentionedAll && !m.Mentioned) {
				droppedMentionAnchors = append(droppedMentionAnchors, a.Pos)
			}
		}
		if len(droppedMentionAnchors) > 0 {
			ps.Anchors = slices.DeleteFunc(ps.Anchors, func(x kb.PositionAnchor) bool {
				return !x.Mine && slices.Contains(droppedMentionAnchors, x.Pos)
			})
		}
	}
	for i, p := range pos {
		if p == 0 {
			ps.Start = parsed[i].At
		}
	}
	// Covered is what was kept: the page's positions inside the windows as they are now (with the anchors it brought).
	// A position read outside them is not, so a window an anchor found later widens over it is read there again.
	windows = historyWindows(ps.Anchors, mineSpan, mentionSpan)
	if hi >= 0 {
		for _, w := range windows {
			ps.Have = historyCover(ps.Have, max(lo, w.lo), min(hi, w.hi))
		}
		if !page.More || page.Older == "" { // nothing older than what came
			ps.Have = historyCover(ps.Have, 0, lo-1)
		}
		if page.Newer == "" && q.Before == "" { // nothing newer
			ps.Have = historyCover(ps.Have, hi+1, math.MaxInt64)
		}
	}
	switch {
	case hi < 0 && q.Before != "": // nothing older than b+1
		ps.Have = historyCover(ps.Have, 0, b)
	case hi < 0 && q.After != "": // nothing newer than a-1
		ps.Have = historyCover(ps.Have, a, math.MaxInt64)
	}
	// Nothing new came: give the gap up so the scan does not ask for it forever. When this step dropped
	// at least one bot anchor, ps.Anchors shrank strictly (monotonic progress) and the rebuilt windows
	// already decide what remains; covering [a,b] here — blanket or intersected with rebuilt windows —
	// could mark a still-active overlapping neighbor window (for example a coexisting real human anchor
	// whose ±span overlaps the dropped bot's) as read and lose messages. A later step against the
	// remaining windows with no new coverage drops nothing and takes this give-up branch normally.
	if slices.Equal(before, ps.Have) && len(droppedMentionAnchors) == 0 {
		ps.Have = historyCover(ps.Have, a, b)
	}
	edges := map[int64]bool{}
	for _, x := range ps.Anchors {
		r := historySpan(x, mineSpan, mentionSpan)
		edges[x.Pos-r], edges[x.Pos+r] = true, true
	}
	cut := e.CutoffFor(w.need.Days)
	var kept []kb.SourceMessage
	near := map[string]bool{}
	nearMention := map[string]bool{}
	for i := range parsed {
		p := pos[i]
		if !slices.ContainsFunc(windows, func(w historyWindow) bool { return p >= w.lo && p <= w.hi }) {
			continue
		}
		if m := parsed[i]; !m.At.IsZero() && m.At.Before(cut) {
			continue
		}
		// A mention the search found is one, should the page not say so itself. Who sent a message is the page's
		// word alone: a hit that says neither mine nor mention is read around as the owner's, but its window (near)
		// is all that gives it, never the owner as its sender.
		if j := slices.IndexFunc(ps.Anchors, func(x kb.PositionAnchor) bool { return x.Pos == p }); j >= 0 && !ps.Anchors[j].Mine && !parsed[i].Mine && !historyMention(parsed[i]) {
			parsed[i].Mentioned = true
		}
		if slices.ContainsFunc(ps.Anchors, func(x kb.PositionAnchor) bool {
			return x.Mine && p >= x.Pos-int64(mineSpan) && p <= x.Pos+int64(mineSpan)
		}) {
			near[historyKey(parsed[i])] = true
		}
		if slices.ContainsFunc(ps.Anchors, func(x kb.PositionAnchor) bool {
			return !x.Mine && p >= x.Pos-int64(mentionSpan) && p <= x.Pos+int64(mentionSpan)
		}) {
			nearMention[historyKey(parsed[i])] = true
		}
		kept = append(kept, parsed[i])
		if edges[p] {
			if ps.Edges == nil {
				ps.Edges = map[int64]time.Time{}
			}
			ps.Edges[p] = parsed[i].At
		}
	}
	added, err := d.write(ctx, e, w, kept, near, nearMention)
	if err != nil {
		return false, err
	}
	st.Read += len(page.Messages)
	st.Written += added
	st.State, st.LastError = kb.HistoryRunning, ""
	if err := d.saveState(ctx, e, w, st); err != nil {
		return false, err
	}
	if h := d.takeHalt(); h != nil {
		return false, h
	}
	return false, d.after(ctx, c)
}

// markGaps writes the omission lines between the chat's windows and below the oldest, counted from the positions
// they leave out. Nothing when nothing of the chat was kept (no chat is made out of omission lines).
func (d *historyDriver) markGaps(ctx context.Context, e *kb.Engine, w historyWork, ps *kb.PositionState, mineSpan, mentionSpan int) error {
	if _, ok := e.Store.Chat(w.id); !ok {
		return nil
	}
	windows := historyWindows(ps.Anchors, mineSpan, mentionSpan)
	var lines []kb.SourceMessage
	for i := 1; i < len(windows); i++ {
		if n := windows[i].lo - windows[i-1].hi - 1; n > 0 {
			// After the older window's newest message, so it sorts between the two.
			if at := historyEdgeAt(ps, windows[i-1], false); !at.IsZero() {
				lines = append(lines, kb.OmissionLine(at, int(n)))
			}
		}
	}
	if len(windows) > 0 && windows[0].lo > 0 {
		// Before the oldest window: the minute before its oldest message.
		if at := historyEdgeAt(ps, windows[0], true); !at.IsZero() {
			lines = append(lines, kb.OmissionLine(at.Truncate(time.Minute).Add(-time.Second), int(windows[0].lo)))
		}
	}
	_, err := d.write(ctx, e, w, lines, nil, nil)
	return err
}

// historyEdgeAt is the time of a window's oldest (low) or newest message: the one read at its edge, else its
// outermost anchor's.
func historyEdgeAt(ps *kb.PositionState, w historyWindow, low bool) time.Time {
	edge := w.hi
	if low {
		edge = w.lo
	}
	if t, ok := ps.Edges[edge]; ok {
		return t
	}
	var at time.Time
	for _, a := range ps.Anchors { // sorted by position
		if a.Pos < w.lo || a.Pos > w.hi {
			continue
		}
		if low {
			return a.At
		}
		at = a.At
	}
	return at
}

// keepAnchorHits writes what the search returned of an unreadable chat: the anchors' own messages.
func (d *historyDriver) keepAnchorHits(ctx context.Context, e *kb.Engine, w historyWork) error {
	cache, err := loadHistoryAnchors(d.data, d.source)
	if err != nil {
		return nil
	}
	cut := e.CutoffFor(w.need.Days)
	var msgs []kb.SourceMessage
	seen := map[string]bool{}
	for _, a := range cache.Anchors {
		if a.Chat != w.chat.ID || a.Message == nil {
			continue
		}
		if _, ok := historyAnchorKind(a, w.need); !ok {
			continue
		}
		m := *a.Message
		if m.At.IsZero() {
			m.At = a.At
		}
		if !m.At.IsZero() && m.At.Before(cut) {
			continue
		}
		m.Mine = m.Mine || a.Mine
		if a.Mention && !historyMention(m) {
			m.Mentioned = true
		}
		// The cache is already one record per chat and position. Keep this second guard for the message id (or
		// its fallback key), so two positions carrying the same source message still write it only once.
		k := historyKey(m)
		if seen[k] {
			continue
		}
		seen[k] = true
		msgs = append(msgs, m)
	}
	saved := d.info.Media
	d.info.Media = false // the chat cannot be read: nor can its images
	_, err = d.write(ctx, e, w, msgs, nil, nil)
	d.info.Media = saved
	return err
}

// probeStart asks for the start of the conversation (one page around position 0) before any uncovered year is read
// backwards, so the years before it began are never streamed through: with a long text retention, every empty year
// would otherwise read the whole chat below its windows down to its first message.
func (d *historyDriver) probeStart(ctx context.Context, e *kb.Engine, w historyWork, st *kb.HistoryState) (bool, error) {
	ps := st.Positions
	page, c, callErr := d.page(ctx, w, connectorwire.HistoryQuery{Around: "0", Limit: 1})
	if handled, done, err := d.answered(ctx, e, w, st, page, c, callErr, func() error { return d.keepAnchorHits(ctx, e, w) }); handled {
		return done, err
	}
	var oldest time.Time
	for _, m := range page.Messages {
		if m.Position == "0" {
			oldest = m.At
			break
		}
		if !m.At.IsZero() && (oldest.IsZero() || m.At.Before(oldest)) && page.AtStart() {
			oldest = m.At
		}
	}
	ps.Start, ps.Probed = oldest, true
	st.Read += len(page.Messages)
	st.State, st.LastError = kb.HistoryRunning, ""
	if err := d.saveState(ctx, e, w, st); err != nil {
		return false, err
	}
	return false, d.after(ctx, c)
}

// historyYearBounds is the year's [start, end) in zone.
func historyYearBounds(y int, zone *time.Location) (time.Time, time.Time) {
	return time.Date(y, 1, 1, 0, 0, 0, 0, zone), time.Date(y+1, 1, 1, 0, 0, 0, 0, zone)
}

// historyStart is where a year's backward read starts: below the newest-reaching range already read around an anchor
// newer than the year ("" the newest page).
func historyStart(ps *kb.PositionState, end time.Time) string {
	best := int64(-1)
	for _, a := range ps.Anchors {
		if a.At.Before(end) {
			continue
		}
		for _, r := range ps.Have {
			if a.Pos >= r[0] && a.Pos <= r[1] && (best < 0 || r[0] < best) {
				best = r[0]
			}
		}
	}
	if best < 0 {
		return ""
	}
	return strconv.FormatInt(best, 10)
}

// stepFallback reads an uncovered year of the chat backwards through the anchor filter (only that year's messages
// go into it), then the next uncovered year; the chat is done when none is left.
func (d *historyDriver) stepFallback(ctx context.Context, e *kb.Engine, w historyWork, st *kb.HistoryState) (bool, error) {
	ps := st.Positions
	zone := e.Store.Zone()
	if ps.Year == 0 && len(ps.Fallback) > 0 && ps.Start.IsZero() && !ps.Probed {
		return d.probeStart(ctx, e, w, st)
	}
	if ps.Year == 0 {
		// Years that end before the conversation began have nothing of it: not read.
		if !ps.Start.IsZero() {
			ps.Fallback = slices.DeleteFunc(ps.Fallback, func(y int) bool {
				_, end := historyYearBounds(y, zone)
				return !end.After(ps.Start)
			})
		}
		if len(ps.Fallback) == 0 {
			st.State = kb.HistoryDone
			return true, d.saveState(ctx, e, w, st)
		}
		ps.Year, ps.Fallback = ps.Fallback[0], ps.Fallback[1:]
		st.Filter = &kb.AnchorFilterState{}
		if st.Cursor == "" {
			_, end := historyYearBounds(ps.Year, zone)
			st.Cursor = historyStart(ps, end)
		}
		if err := d.saveState(ctx, e, w, st); err != nil {
			return false, err
		}
	}
	start, end := historyYearBounds(ps.Year, zone)
	page, c, callErr := d.page(ctx, w, connectorwire.HistoryQuery{Before: st.Cursor})
	if handled, done, err := d.answered(ctx, e, w, st, page, c, callErr, func() error { return d.keepAnchorHits(ctx, e, w) }); handled {
		return done, err
	}
	msgs := page.Messages
	cut := e.CutoffFor(w.need.Days)
	var in []kb.SourceMessage
	older := false
	for _, m := range msgs {
		switch {
		case m.At.Before(start) || m.At.Before(cut):
			older = true
		case m.At.Before(end):
			in = append(in, m)
		}
	}
	atStart := page.AtStart() || page.Older == "" || historyAtZero(msgs) || historyBefore(msgs, cut)
	if !atStart && !older && page.Older == st.Cursor {
		_, done, err := d.outcome(ctx, e, w, st, c, historyChatError, "cursor_stuck", nil)
		return done, err
	}
	sel, _ := Selection(e)
	hsel := sel.HistoryView(d.source)
	mentionPred := func(m kb.SourceMessage) bool {
		return hsel.MentionOwns(w.chat.FiledAs, kb.MessageFactsOf(m))
	}
	yearDone := older || atStart
	out, nearMine, nearMention := d.pick(w, hsel.MineContext(w.chat.FiledAs), hsel.MentionContext(w.chat.FiledAs), mentionPred, st, in, yearDone)
	switch {
	case yearDone: // the year is read; the next one starts from this page again (or nothing is older)
		ps.Year, st.Filter = 0, nil
		if atStart {
			ps.Fallback, st.Cursor = nil, ""
		}
	default:
		st.Cursor = page.Older
	}
	added, err := d.write(ctx, e, w, out, nearMine, nearMention)
	if err != nil {
		return false, err
	}
	st.Read += len(msgs)
	st.Written += added
	st.State, st.LastError = kb.HistoryRunning, ""
	done := ps.Year == 0 && len(ps.Fallback) == 0
	if done {
		st.State = kb.HistoryDone
	}
	if err := d.saveState(ctx, e, w, st); err != nil {
		return false, err
	}
	if h := d.takeHalt(); h != nil {
		return false, h
	}
	return done, d.after(ctx, c)
}
