package historyadapt

import (
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/sdk/go/textfmt"
)

// historyAnchorPeriod is one searched part of a year. The periods of a year cover [Since, Until] without overlap and
// are newest first. Their cursors belong to that exact window and must never be reused for another window.
type historyAnchorPeriod struct {
	Since      time.Time `json:"since"`
	Until      time.Time `json:"until"`
	Cursor     string    `json:"cursor,omitempty"`
	Done       bool      `json:"done,omitempty"`
	Hits       int       `json:"hits"`
	Partial    bool      `json:"partial,omitempty"`
	CursorPeak int       `json:"cursor_peak,omitempty"`
	Pages      int       `json:"pages,omitempty"`
	MinSeenAt  time.Time `json:"min_seen_at,omitempty,omitzero"`
	MaxSeenAt  time.Time `json:"max_seen_at,omitempty,omitzero"`
	Descending bool      `json:"descending,omitempty"` // certified continuously from the first page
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
	// A rejected window can be replaced even with a tiny cursor. Remember
	// actual splits separately so preventive splits do not cascade forever.
	Split bool `json:"split,omitempty"`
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

// historyLocalAnchorSeed tracks the progress of the fast local-only anchor seed (history.anchors with fill="local").
// It is independent of the remote calendar-year/period anchor search and never marks cache.Done.
type historyLocalAnchorSeed struct {
	Cursor string `json:"cursor,omitempty"`
	Done   bool   `json:"done,omitempty"`
}

// historyAnchorsCache is anchors-<source>.json. The file starts with one full snapshot line (Format 1), followed by
// one delta line per save; the runtime fields below are never persisted.
type historyAnchorsCache struct {
	Format    int                     `json:"format,omitempty"`
	Source    string                  `json:"source"`
	Years     []historyAnchorYear     `json:"years"`
	Anchors   []history.HistoryAnchor `json:"anchors,omitempty"`
	Done      bool                    `json:"done,omitempty"`
	LocalSeed *historyLocalAnchorSeed `json:"local_seed,omitempty"`
	// Since is how far back the years go; a selection that goes further back adds the years before it.
	Since     time.Time `json:"since,omitzero"`
	UpdatedAt time.Time `json:"updated_at"`

	anchorIndex map[historyAnchorKey]int
	// savedYears is the year state already present in the file. Comparing the small year/period slice at each save
	// avoids writing the whole anchor store again.
	savedYears map[int]historyAnchorYear
	// pendingAnchors are the merges received since the last successful save, coalesced by chat and position.
	pendingAnchors     []history.HistoryAnchor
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

	// Bounded in-memory LRU cache state (checkpoint_lru.go). When backingPath is set and the store
	// exceeds maxEntries or maxBytes, Anchors/anchorIndex are released and hot chats stay in lru
	// while evicted chats reload by their indexed byte spans on demand from backingPath.
	backingPath      string
	maxEntries       int
	maxBytes         int64
	lru              *anchorChatLRU
	activeOversized  *anchorChatBucket
	diskSpans        map[string][]anchorDiskSpan
	diskIndexValid   bool
	diskIndexSize    int64
	diskIndexModTime time.Time
	chatSources      map[string]string
	chatOrder        []string
	evicted          bool
	reloadCount      int64
	fullScanReloads  int64
	lastReadErr      error
}

func historyAnchorsPath(data, source string) string {
	return filepath.Join(historyDir(data), "anchors-"+textfmt.SafeID(source)+".json")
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

func sanitizeHistoryAnchor(a *history.HistoryAnchor) {
	if a.Message == nil || len(a.Message.SenderHandles) == 0 {
		return
	}
	m := *a.Message // identity hints are kept in memory only
	m.SenderHandles = nil
	a.Message = &m
}

func mergeHistoryAnchor(dst *history.HistoryAnchor, src history.HistoryAnchor) bool {
	before := *dst
	dst.Mine = dst.Mine || src.Mine
	dst.Mention = dst.Mention || src.Mention
	if dst.At.IsZero() && !src.At.IsZero() {
		dst.At = src.At
	}
	if dst.Source == "" {
		dst.Source = src.Source
	}
	if dst.Message == nil && src.Message != nil {
		sanitizeHistoryAnchor(&src)
		dst.Message = src.Message
	}
	return *dst != before
}

// dedupeAnchors merges repeated keys in place, keeping the first record's order.
func (c *historyAnchorsCache) dedupeAnchors() {
	c.anchorIndex = make(map[historyAnchorKey]int, len(c.Anchors))
	out := make([]history.HistoryAnchor, 0, len(c.Anchors))
	for _, a := range c.Anchors {
		if a.Chat == "" || a.Position == "" {
			out = append(out, a) // not usable as a search anchor; leave untouched rather than deleting user data
			continue
		}
		c.recordChat(a.Chat, a.Source)
		k := historyAnchorKey{chat: a.Chat, position: a.Position}
		if i, ok := c.anchorIndex[k]; ok {
			mergeHistoryAnchor(&out[i], a)
			continue
		}
		c.anchorIndex[k] = len(out)
		out = append(out, a)
	}
	c.Anchors = out
	if c.lru != nil {
		c.lru = newAnchorChatLRU()
		for _, a := range c.Anchors {
			if a.Chat != "" && a.Position != "" {
				c.lru.merge(a)
			}
		}
	}
}

// Only new keys raise hit counts. Queue the merged value once per changed
// key so overlapping pages with identical results add no anchor payload.
func (c *historyAnchorsCache) addAnchor(a history.HistoryAnchor) (added, upgraded bool) {
	if a.Chat == "" || a.Position == "" {
		return false, false
	}
	if c.evicted {
		_, knownChat := c.chatSources[a.Chat]
		c.recordChat(a.Chat, a.Source)
		if c.lru == nil {
			c.lru = newAnchorChatLRU()
		}
		if b := c.lru.get(a.Chat); b != nil {
			var merged history.HistoryAnchor
			merged, added, upgraded = c.lru.merge(a)
			if added || upgraded {
				c.queuePendingAnchor(merged)
			}
			return added, upgraded
		}
		if c.activeOversized != nil && c.activeOversized.chat == a.Chat {
			merged, add, up, _ := c.activeOversized.mergeAnchor(a)
			if add || up {
				c.queuePendingAnchor(merged)
			}
			return add, up
		}
		if !knownChat {
			var merged history.HistoryAnchor
			merged, added, upgraded = c.lru.merge(a)
			if added || upgraded {
				c.queuePendingAnchor(merged)
			}
			return added, upgraded
		}
		// Chat was evicted from the LRU: reload only this chat's indexed disk spans so duplicate
		// hits on overlapping/repeated scans never inflate Hits or emit redundant delta writes.
		if _, err := c.anchorsForChat(a.Chat); err != nil {
			c.lastReadErr = err
			k := historyAnchorKey{chat: a.Chat, position: a.Position}
			if c.pendingAnchorIndex == nil {
				c.pendingAnchorIndex = make(map[historyAnchorKey]int)
			}
			if i, ok := c.pendingAnchorIndex[k]; ok {
				mergeHistoryAnchor(&c.pendingAnchors[i], a)
				return false, false
			}
			sanitizeHistoryAnchor(&a)
			c.pendingAnchorIndex[k] = len(c.pendingAnchors)
			c.pendingAnchors = append(c.pendingAnchors, a)
			return false, false
		}
		if b := c.lru.get(a.Chat); b != nil {
			var merged history.HistoryAnchor
			merged, added, upgraded = c.lru.merge(a)
			if added || upgraded {
				c.queuePendingAnchor(merged)
			}
			return added, upgraded
		}
		if c.activeOversized != nil && c.activeOversized.chat == a.Chat {
			merged, add, up, _ := c.activeOversized.mergeAnchor(a)
			if add || up {
				c.queuePendingAnchor(merged)
			}
			return add, up
		}
		var merged history.HistoryAnchor
		merged, added, upgraded = c.lru.merge(a)
		if added || upgraded {
			c.queuePendingAnchor(merged)
		}
		return added, upgraded
	}
	added, upgraded = c.mergeAnchor(a)
	if added || upgraded {
		k := historyAnchorKey{chat: a.Chat, position: a.Position}
		c.queuePendingAnchor(c.Anchors[c.anchorIndex[k]])
	}
	return added, upgraded
}

// mergeAnchor also serves journal replay, which must not queue another write.
func (c *historyAnchorsCache) mergeAnchor(a history.HistoryAnchor) (added, upgraded bool) {
	if a.Chat == "" || a.Position == "" {
		return false, false
	}
	c.recordChat(a.Chat, a.Source)
	if c.anchorIndex == nil {
		c.dedupeAnchors()
	}
	k := historyAnchorKey{chat: a.Chat, position: a.Position}
	if i, ok := c.anchorIndex[k]; ok {
		upgraded = mergeHistoryAnchor(&c.Anchors[i], a)
		if c.lru != nil {
			c.lru.merge(a)
		}
		return false, upgraded
	}
	sanitizeHistoryAnchor(&a)
	c.anchorIndex[k] = len(c.Anchors)
	c.Anchors = append(c.Anchors, a)
	if c.lru != nil {
		c.lru.merge(a)
	}
	return true, false
}

func (c *historyAnchorsCache) queuePendingAnchor(a history.HistoryAnchor) {
	k := historyAnchorKey{chat: a.Chat, position: a.Position}
	if c.pendingAnchorIndex == nil {
		c.pendingAnchorIndex = make(map[historyAnchorKey]int)
	}
	if i, ok := c.pendingAnchorIndex[k]; ok {
		c.pendingAnchors[i] = a
		return
	}
	c.pendingAnchorIndex[k] = len(c.pendingAnchors)
	c.pendingAnchors = append(c.pendingAnchors, a)
}

func historyAnchorAt(a history.HistoryAnchor) time.Time {
	if !a.At.IsZero() || a.Message == nil {
		return a.At
	}
	return a.Message.At
}

// scanTimes visits the resident records or the raw snapshot and deltas.
// Duplicate keys and missing timestamps are significant to the importer.
func (c *historyAnchorsCache) scanTimes(visit func(history.HistoryAnchor)) error {
	if !c.evicted {
		for _, a := range c.Anchors {
			visit(a)
		}
		return nil
	}
	if c.backingPath != "" {
		_, _, _, err := streamAnchorFile(c.backingPath, func(historyAnchorMeta) {}, func(historyAnchorDelta) {}, func(a history.HistoryAnchor, _ anchorDiskSpan) { visit(a) })
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else if c.lru != nil {
		for _, b := range c.lru.byChat {
			for _, a := range b.anchors {
				visit(a)
			}
		}
	}
	for _, a := range c.pendingAnchors {
		visit(a)
	}
	return nil
}
