package kbhistory

// Anchor persistence is a compact snapshot line followed by append-only delta lines:
//
//	{"format":1,"source":"...","years":[...],"anchors":[...],...}\n
//	{"v":1,"updated_at":"...","years":[...],"anchors":[...]}\n
//	...
//
// A page save writes only the years whose small cursor/period state changed and the anchor merges from that page.
// When the delta area reaches historyAnchorCompactAfter, the next save atomically replaces the file with one fresh
// snapshot. A process or machine failure can leave a partial final line; loading ignores the unreadable tail without
// touching the file and asks the next writer to compact, because loading also happens before the import lock is held.
// The previous whole-file JSON (Format 0) is read as-is and rewritten once as a snapshot by the first save; there is
// no second write path afterwards.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

const (
	historyAnchorFormat       = 1
	historyAnchorDeltaVersion = 1
	// historyAnchorCompactAfter bounds the delta area, and therefore replay work and the bytes appended between
	// full snapshots. It is independent of the total number of anchors.
	historyAnchorCompactAfter int64 = 8 << 20
)

// historyAnchorDelta is one save's changes. Years are complete year/period records, keyed by Year on replay, so a
// cursor, hit count, split or completion flag is restored exactly. Anchors are merge operations, the same operation
// addAnchor applies in memory. Done and Since are small enough to repeat in every record.
type historyAnchorDelta struct {
	V         int                     `json:"v"`
	UpdatedAt time.Time               `json:"updated_at"`
	Done      bool                    `json:"done,omitempty"`
	Since     time.Time               `json:"since,omitzero"`
	LocalSeed *historyLocalAnchorSeed `json:"local_seed,omitempty"`
	Years     []historyAnchorYear     `json:"years,omitempty"`
	Anchors   []history.HistoryAnchor `json:"anchors,omitempty"`
}

func (c *historyAnchorsCache) compactThreshold() int64 {
	if c.compactAfter > 0 {
		return c.compactAfter
	}
	return historyAnchorCompactAfter
}

func unsupportedAnchorFormat(path string, format int) error {
	return fmt.Errorf("%s: unsupported anchor format %d", filepath.Base(path), format)
}

// readHistoryAnchors reads either the append log or a legacy whole-file JSON document. Legacy detection is based on
// the first line: only a Format 1 snapshot line starts the append representation.
func readHistoryAnchors(path, source string) (*historyAnchorsCache, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		c := &historyAnchorsCache{Source: source, Format: historyAnchorFormat, needsCompact: true}
		c.dedupeAnchors()
		return c, nil
	}
	if err != nil {
		return nil, err
	}

	firstEnd := len(raw)
	if i := bytes.IndexByte(raw, '\n'); i >= 0 {
		firstEnd = i
	}
	var probe historyAnchorsCache
	if err := json.Unmarshal(raw[:firstEnd], &probe); err == nil {
		if probe.Format > historyAnchorFormat {
			return nil, unsupportedAnchorFormat(path, probe.Format)
		}
		if probe.Format == historyAnchorFormat {
			return readHistoryAnchorLog(path, raw, firstEnd, probe)
		}
	}

	// The old format is a complete, usually indented JSON document. Accept it only through this read entry; the
	// first save after loading performs the one-time snapshot rewrite.
	c := &historyAnchorsCache{}
	if err := json.Unmarshal(raw, c); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if c.Format > historyAnchorFormat {
		return nil, unsupportedAnchorFormat(path, c.Format)
	}
	c.Format = historyAnchorFormat
	c.needsCompact = true
	c.deltaBytes = 0
	// Older files and overlapping rescans can hold the same hit more than once. Build the key index up front so
	// every later writer (including keepAnchorHits for an unreadable chat) sees one record per chat and position.
	c.dedupeAnchors()
	return c, nil
}

func readHistoryAnchorLog(path string, raw []byte, firstEnd int, c historyAnchorsCache) (*historyAnchorsCache, error) {
	c.dedupeAnchors()
	baseEnd := firstEnd
	if baseEnd < len(raw) {
		baseEnd++ // the newline after the snapshot line
	}
	valid := baseEnd
	offset := baseEnd
	for offset < len(raw) {
		rel := bytes.IndexByte(raw[offset:], '\n')
		var line []byte
		var next int
		if rel >= 0 {
			end := offset + rel
			line = raw[offset:end]
			next = end + 1
		} else {
			line = raw[offset:]
			next = len(raw)
		}
		if len(bytes.TrimSpace(line)) > 0 {
			var d historyAnchorDelta
			if err := json.Unmarshal(line, &d); err != nil {
				// A partial final write ends at the last complete line. The same recovery is safe for a damaged
				// middle line: dropping later deltas only makes the next scan repeat pages and merge their anchors
				// again; no year state is advanced without its record.
				break
			}
			if d.V != historyAnchorDeltaVersion {
				return nil, fmt.Errorf("%s: unsupported anchor delta version %d", filepath.Base(path), d.V)
			}
			c.applyDelta(d)
		}
		valid = next
		offset = next
	}

	if valid < len(raw) {
		// Never truncate here: this read also happens before the run lock is taken, while another process may be
		// appending. The next save holds the writer lock and atomically compacts the accepted state instead.
		c.needsCompact = true
	} else if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		// The final JSON record was complete but has no newline. Accept its state, but do not append the terminator
		// without the lock; the next save compacts rather than appending behind an unterminated line.
		c.needsCompact = true
	}
	c.deltaBytes = int64(max(0, valid-baseEnd))
	c.needsCompact = c.needsCompact || c.deltaBytes >= c.compactThreshold()
	return &c, nil
}

func (c *historyAnchorsCache) applyDelta(d historyAnchorDelta) {
	c.Done = d.Done
	c.Since = d.Since
	c.UpdatedAt = d.UpdatedAt
	if d.LocalSeed != nil {
		cp := *d.LocalSeed
		c.LocalSeed = &cp
	}
	for _, y := range d.Years {
		i := slices.IndexFunc(c.Years, func(old historyAnchorYear) bool { return old.Year == y.Year })
		if i >= 0 {
			c.Years[i] = y
		} else {
			c.Years = append(c.Years, y)
		}
	}
	sort.SliceStable(c.Years, func(i, j int) bool { return c.Years[i].Year > c.Years[j].Year })
	if c.anchorIndex == nil {
		c.dedupeAnchors()
	}
	for _, a := range d.Anchors {
		c.mergeAnchor(a)
	}
}

func cloneHistoryAnchorYears(years []historyAnchorYear) map[int]historyAnchorYear {
	out := make(map[int]historyAnchorYear, len(years))
	for _, y := range years {
		y.Periods = append([]historyAnchorPeriod(nil), y.Periods...)
		out[y.Year] = y
	}
	return out
}

func historyAnchorPeriodEqual(a, b historyAnchorPeriod) bool {
	return a.CursorPeak == b.CursorPeak && a.Pages == b.Pages && a.Descending == b.Descending &&
		a.MinSeenAt.Equal(b.MinSeenAt) && a.MaxSeenAt.Equal(b.MaxSeenAt) &&
		a.Cursor == b.Cursor && a.Done == b.Done && a.Hits == b.Hits && a.Partial == b.Partial &&
		a.Since.Equal(b.Since) && a.Until.Equal(b.Until)
}

func historyAnchorYearEqual(a, b historyAnchorYear) bool {
	if a.Split != b.Split || a.Year != b.Year || a.Cursor != b.Cursor || a.Done != b.Done || a.Hits != b.Hits ||
		a.Partial != b.Partial || !a.Since.Equal(b.Since) || !a.Until.Equal(b.Until) ||
		len(a.Periods) != len(b.Periods) {
		return false
	}
	for i := range a.Periods {
		if !historyAnchorPeriodEqual(a.Periods[i], b.Periods[i]) {
			return false
		}
	}
	return true
}

func (c *historyAnchorsCache) changedYears() []historyAnchorYear {
	var out []historyAnchorYear
	for _, y := range c.Years {
		old, ok := c.savedYears[y.Year]
		if !ok || !historyAnchorYearEqual(old, y) {
			out = append(out, y)
		}
	}
	return out
}

func (c *historyAnchorsCache) clearPending() {
	c.pendingAnchors = nil
	c.pendingAnchorIndex = make(map[historyAnchorKey]int)
}

func appendSynced(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	n, werr := f.Write(raw)
	if werr == nil && n != len(raw) {
		werr = io.ErrShortWrite
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

func saveHistoryAnchors(data, source string, c *historyAnchorsCache, now time.Time) error {
	c.UpdatedAt = now.UTC()
	path := historyAnchorsPath(data, source)
	if c.savedYears == nil {
		// A cache built in memory rather than loaded has no baseline; its first save must create the snapshot.
		c.needsCompact = true
	}
	if c.needsCompact || c.deltaBytes >= c.compactThreshold() {
		return compactHistoryAnchors(path, c)
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return compactHistoryAnchors(path, c)
		}
		return err
	}

	var seed *historyLocalAnchorSeed
	if c.LocalSeed != nil {
		cp := *c.LocalSeed
		seed = &cp
	}
	d := historyAnchorDelta{
		V:         historyAnchorDeltaVersion,
		UpdatedAt: c.UpdatedAt,
		Done:      c.Done,
		Since:     c.Since,
		LocalSeed: seed,
		Years:     c.changedYears(),
		Anchors:   c.pendingAnchors,
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(Dir(data), 0o700); err != nil {
		return err
	}
	if err := appendSynced(path, raw); err != nil {
		// The append may have left a partial line. A retry in this process must replace the whole log rather than
		// append behind a damaged record; load performs the same truncation after a restart.
		c.needsCompact = true
		return err
	}

	n := int64(len(raw))
	c.writeBytes += n
	c.appendBytes += n
	c.maxAppendBytes = max(c.maxAppendBytes, n)
	c.deltaBytes += n
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.clearPending()
	c.needsCompact = c.deltaBytes >= c.compactThreshold()
	return nil
}

func compactHistoryAnchors(path string, c *historyAnchorsCache) error {
	c.Format = historyAnchorFormat
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic(path, raw); err != nil {
		return err
	}
	n := int64(len(raw))
	c.writeBytes += n
	c.fullBytes += n
	c.fullWrites++
	c.deltaBytes = 0
	c.needsCompact = false
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.clearPending()
	return nil
}
