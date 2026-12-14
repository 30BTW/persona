package kbhistory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestHistoryAnchorMonthsClipToZoneAndYear(t *testing.T) {
	zone := time.FixedZone("UTC+8", 8*60*60)
	since := time.Date(2026, 1, 15, 0, 0, 0, 0, zone)
	until := time.Date(2026, 3, 10, 12, 0, 0, 0, zone)
	got := historyAnchorMonths(since, until, zone)
	want := []struct {
		since time.Time
		until time.Time
	}{
		{time.Date(2026, 3, 1, 0, 0, 0, 0, zone), until},
		{time.Date(2026, 2, 1, 0, 0, 0, 0, zone), time.Date(2026, 2, 28, 23, 59, 59, 0, zone)},
		{since, time.Date(2026, 1, 31, 23, 59, 59, 0, zone)},
	}
	if len(got) != len(want) {
		t.Fatalf("months = %+v, want %d", got, len(want))
	}
	for i := range want {
		if !got[i].Since.Equal(want[i].since) || !got[i].Until.Equal(want[i].until) {
			t.Fatalf("period %d = [%s, %s], want [%s, %s]", i, got[i].Since, got[i].Until, want[i].since, want[i].until)
		}
		if got[i].Cursor != "" || got[i].Done || got[i].Partial || got[i].Hits != 0 {
			t.Fatalf("new period %d has progress: %+v", i, got[i])
		}
	}

	crossYear := historyAnchorMonths(
		time.Date(2025, 12, 20, 0, 0, 0, 0, zone),
		time.Date(2026, 1, 5, 0, 0, 0, 0, zone), zone)
	if len(crossYear) != 2 || crossYear[0].Since.In(zone).Month() != time.January || crossYear[1].Since.In(zone).Month() != time.December {
		t.Fatalf("cross-year months not newest first: %+v", crossYear)
	}

	// A cutoff inside a month is preserved by historyYears as that year's lower bound.
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cut := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	years := historyYears(now, cut, time.UTC)
	if len(years) != 1 || len(years[0].Periods) != 2 {
		t.Fatalf("history years = %+v", years)
	}
	last := years[0].Periods[len(years[0].Periods)-1]
	if !last.Since.Equal(cut) {
		t.Fatalf("oldest period starts %s, want cutoff %s", last.Since, cut)
	}

	cache := &historyAnchorsCache{}
	cache.reach(now, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.UTC)
	cache.Years[0].Periods = nil // an older bucket being widened
	cache.reach(now, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), time.UTC)
	if got := cache.Years[0].Periods; len(got) != 2 || !got[1].Since.Equal(time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("widened year did not get clipped monthly periods: %+v", got)
	}
}

func TestSplitHistoryAnchorWindowShape(t *testing.T) {
	zone := time.UTC
	year := historyAnchorPeriod{
		Since: time.Date(2026, 1, 1, 0, 0, 0, 0, zone),
		Until: time.Date(2026, 12, 31, 23, 59, 59, 0, zone),
	}
	months := splitHistoryAnchorWindow(year, zone)
	if len(months) != 12 {
		t.Fatalf("year split into %d periods, want 12", len(months))
	}
	if months[0].Since.Month() != time.December || months[11].Since.Month() != time.January {
		t.Fatalf("year months are not newest first: %+v", months)
	}

	month := historyAnchorPeriod{
		Since: time.Date(2026, 3, 1, 0, 0, 0, 0, zone),
		Until: time.Date(2026, 3, 31, 23, 59, 59, 0, zone),
	}
	halves := splitHistoryAnchorWindow(month, zone)
	if len(halves) != 2 {
		t.Fatalf("month split into %d periods, want 2", len(halves))
	}
	if !halves[0].Since.After(halves[1].Since) || !halves[0].Until.Equal(month.Until) || !halves[1].Since.Equal(month.Since) {
		t.Fatalf("bad halves: %+v", halves)
	}
	if !halves[0].Since.Equal(halves[1].Until.Add(time.Second)) {
		t.Fatalf("bisect boundary is not mid+1s: %+v", halves)
	}
	// March has 2,678,399 seconds in these inclusive bounds (an odd count). The midpoint used to land at .500 and
	// the +1s child started at .500, leaving a whole-second message in the gap. Both edges must be whole seconds
	// and the integer-second boundary must belong to exactly one child.
	if halves[1].Until.Nanosecond() != 0 || halves[0].Since.Nanosecond() != 0 {
		t.Fatalf("bisect edges are not whole seconds: old until=%s new since=%s", halves[1].Until, halves[0].Since)
	}
	boundary := time.Date(2026, 3, 16, 12, 0, 0, 0, zone)
	inNew := !boundary.Before(halves[0].Since) && !boundary.After(halves[0].Until)
	inOld := !boundary.Before(halves[1].Since) && !boundary.After(halves[1].Until)
	if inNew == inOld {
		t.Fatalf("boundary %s covered by new=%v old=%v, want exactly one (halves %+v)", boundary, inNew, inOld, halves)
	}

	day := historyAnchorPeriod{Since: month.Since, Until: month.Since.Add(24 * time.Hour)}
	if canSplitHistoryAnchorWindow(day) {
		t.Fatal("a 24-hour window must be the split floor")
	}
	dayPlus := historyAnchorPeriod{Since: month.Since, Until: month.Since.Add(24*time.Hour + time.Second)}
	if !canSplitHistoryAnchorWindow(dayPlus) {
		t.Fatal("a window wider than 24 hours must be splittable")
	}
}

func writeLegacyAnchorCache(t *testing.T, data string, c *historyAnchorsCache) {
	t.Helper()
	if err := writeJSONFile(historyAnchorsPath(data, testSource), c); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryAnchorsLegacyPeriodCompatibility(t *testing.T) {
	zone := time.UTC
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, zone)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, zone)

	t.Run("completed year stays completed", func(t *testing.T) {
		data := t.TempDir()
		writeLegacyAnchorCache(t, data, &historyAnchorsCache{Source: testSource, Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true, Hits: 9,
		}}})
		c, err := loadHistoryAnchors(data, testSource)
		if err != nil {
			t.Fatal(err)
		}
		y := &c.Years[0]
		c.prepareHistoryAnchorPeriods(y, zone)
		if !y.Done || y.Hits != 9 || len(y.Periods) != 0 || y.Cursor != "" {
			t.Fatalf("completed legacy year changed: %+v", y)
		}
	})

	t.Run("old writer finished the whole year", func(t *testing.T) {
		data := t.TempDir()
		writeLegacyAnchorCache(t, data, &historyAnchorsCache{Source: testSource, Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Done: true, Cursor: "old-writer-cursor", Hits: 5, Partial: true,
			Periods: []historyAnchorPeriod{{Since: since, Until: until}, {Since: since, Until: until}},
		}}})
		c, err := loadHistoryAnchors(data, testSource)
		if err != nil {
			t.Fatal(err)
		}
		y := &c.Years[0]
		c.prepareHistoryAnchorPeriods(y, zone)
		if !y.Done || !y.Partial || y.Hits != 5 || y.Cursor != "" {
			t.Fatalf("old writer completion was lost: %+v", y)
		}
		for _, p := range y.Periods {
			if !p.Done {
				t.Fatalf("stale period reopened a completed year: %+v", p)
			}
		}
	})

	t.Run("unfinished without cursor expands to months", func(t *testing.T) {
		data := t.TempDir()
		writeLegacyAnchorCache(t, data, &historyAnchorsCache{Source: testSource, Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until,
		}}})
		c, err := loadHistoryAnchors(data, testSource)
		if err != nil {
			t.Fatal(err)
		}
		y := &c.Years[0]
		c.prepareHistoryAnchorPeriods(y, zone)
		if len(y.Periods) != 12 || y.Cursor != "" || y.Done {
			t.Fatalf("cursorless year not expanded: %+v", y)
		}
		if y.Periods[0].Since.Month() != time.December || y.Periods[11].Since.Month() != time.January {
			t.Fatalf("months newest first: %+v", y.Periods)
		}
	})

	t.Run("unfinished with cursor is inherited whole", func(t *testing.T) {
		data := t.TempDir()
		writeLegacyAnchorCache(t, data, &historyAnchorsCache{Source: testSource, Years: []historyAnchorYear{{
			Year: 2026, Since: since, Until: until, Cursor: "legacy-cursor", Hits: 7, Partial: true,
		}}})
		c, err := loadHistoryAnchors(data, testSource)
		if err != nil {
			t.Fatal(err)
		}
		y := &c.Years[0]
		c.prepareHistoryAnchorPeriods(y, zone)
		if len(y.Periods) != 1 {
			t.Fatalf("legacy cursor must become one period, got %+v", y.Periods)
		}
		p := y.Periods[0]
		if p.Cursor != "legacy-cursor" || p.Hits != 7 || !p.Partial || !p.Since.Equal(since) || !p.Until.Equal(until) {
			t.Fatalf("inherited period lost progress: %+v", p)
		}
		if y.Cursor != "" || y.Hits != 7 || !y.Partial || y.Done {
			t.Fatalf("year aggregate not updated: %+v", y)
		}
	})
}

type anchorQueryRecorder struct {
	queries []connectorwire.HistoryAnchorsQuery
}

func newAnchorPeriodDriver(t *testing.T, answer func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error)) (*historyDriver, *anchorQueryRecorder) {
	t.Helper()
	rec := &anchorQueryRecorder{}
	src := &fakeHistory{
		info: assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true},
		anchorHook: func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
			rec.queries = append(rec.queries, q)
			a, err := answer(q)
			return a, err, true
		},
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil) // the gate before every call needs an approved plan
	d := ht.d
	d.source = testSource
	d.zone = time.UTC
	pace := historyProfile(historyProfileStandard)
	pace.Interval = assistantwire.KBRange{0, 0}
	pace.Batch = assistantwire.KBRange{100000, 100000}
	pace.Rest = assistantwire.KBRange{0, 0}
	pace.LongRestEvery = assistantwire.KBRange{0, 0}
	d.remotePacer = newHistoryPacer(pace, d.rng, time.UTC, ht.clock.Now(), time.Time{})
	d.remotePacer.batchLeft = 1_000_000
	return d, rec
}

func gatherTestAnchors(ctx context.Context, d *historyDriver, cache *historyAnchorsCache) error {
	search := &historyAnchorSearch{cache: cache, zone: time.UTC}
	for !cache.Done {
		if err := d.stepAnchors(ctx, search); err != nil {
			return err
		}
	}
	return nil
}

func gatherOneTestYear(t *testing.T, d *historyDriver, y historyAnchorYear) (*historyAnchorsCache, error) {
	t.Helper()
	c := &historyAnchorsCache{Source: testSource, Years: []historyAnchorYear{y}}
	err := gatherTestAnchors(context.Background(), d, c)
	return c, err
}

func poisonedCursor() string {
	return strings.Repeat("c", maxAnchorCursorBytes+1)
}

func TestHistoryAnchorsPoisonedLegacyCursorSelfHealsBeforeRequest(t *testing.T) {
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	d, rec := newAnchorPeriodDriver(t, func(connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error) {
		return connectorwire.HistoryAnchors{}, nil
	})
	y := historyAnchorYear{Year: 2026, Since: since, Until: until, Cursor: poisonedCursor(), Hits: 3}
	c, err := gatherOneTestYear(t, d, y)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.queries) != 12 {
		t.Fatalf("%d requests for 12 months: %+v", len(rec.queries), rec.queries)
	}
	for i, q := range rec.queries {
		if q.Cursor != "" {
			t.Fatalf("request %d carried the poisoned or reused cursor of %d bytes", i, len(q.Cursor))
		}
		if q.Since.Before(since) || q.Until.After(until) || q.Until.Before(q.Since) {
			t.Fatalf("request %d outside the year: %+v", i, q)
		}
	}
	got := &c.Years[0]
	if !got.Done || got.Partial || got.Cursor != "" || len(got.Periods) != 12 {
		t.Fatalf("year did not finish in months: %+v", got)
	}
	for _, p := range got.Periods {
		if !p.Done || p.Cursor != "" {
			t.Fatalf("period not cleanly done: %+v", p)
		}
	}
}

func TestHistoryAnchorsAdaptiveSplitAtOversizedCursorAndRejections(t *testing.T) {
	since := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 4, 9, 23, 59, 59, 0, time.UTC) // 40 days: bisect rather than month-first
	hitAt := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	hit := connectorwire.HistoryAnchor{Chat: "g", Position: "10", At: hitAt, Mine: true}

	tests := []struct {
		name    string
		answer  func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error)
		hits    int
		partial bool
	}{
		{
			name: "oversized next cursor",
			answer: func(connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error) {
				return connectorwire.HistoryAnchors{Anchors: []connectorwire.HistoryAnchor{hit}, More: true, Next: poisonedCursor()}, nil
			},
			hits:    1,
			partial: true,
		},
		{
			name: "cursor too large rejection",
			answer: func(connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error) {
				return connectorwire.HistoryAnchors{}, &rpc.Error{Code: "cursor_too_large"}
			},
			partial: true,
		},
		{
			name: "invalid input rejection",
			answer: func(connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error) {
				return connectorwire.HistoryAnchors{}, &rpc.Error{Code: "invalid_input"}
			},
			partial: true,
		},
		{
			name: "bad request rejection",
			answer: func(connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error) {
				return connectorwire.HistoryAnchors{}, &rpc.Error{Code: "bad_request"}
			},
			partial: true,
		},
		{
			name: "legacy missing code on continuation pages",
			answer: func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error) {
				if q.Cursor == "" {
					// The first page succeeds, then its continuation is rejected without a stable code.
					return connectorwire.HistoryAnchors{More: true, Next: "page-2"}, nil
				}
				return connectorwire.HistoryAnchors{}, &rpc.Error{Code: "error"}
			},
			partial: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, rec := newAnchorPeriodDriver(t, tc.answer)
			y := historyAnchorYear{Year: 2026, Since: since, Until: until, Periods: []historyAnchorPeriod{{Since: since, Until: until}}}
			c, err := gatherOneTestYear(t, d, y)
			if err != nil {
				t.Fatal(err)
			}
			got := &c.Years[0]
			if !got.Done || got.Partial != tc.partial || got.Cursor != "" {
				t.Fatalf("year done=%v partial=%v, want partial=%v: %+v", got.Done, got.Partial, tc.partial, got)
			}
			if len(got.Periods) < 2 {
				t.Fatalf("window was not split: %+v", got)
			}
			totalHits := 0
			for _, p := range got.Periods {
				if !p.Done || p.Cursor != "" || p.Partial != tc.partial {
					t.Fatalf("period done=%v partial=%v cursor=%d, want partial=%v: %+v", p.Done, p.Partial, len(p.Cursor), tc.partial, p)
				}
				if tc.partial && canSplitHistoryAnchorWindow(p) {
					t.Fatalf("period wider than the 24h floor: %+v", p)
				}
				totalHits += p.Hits
			}
			if totalHits != got.Hits {
				t.Fatalf("period hits %d != year hits %d", totalHits, got.Hits)
			}
			if got.Hits != tc.hits || len(c.Anchors) != tc.hits {
				t.Fatalf("hits year=%d periods=%d anchors=%d, want %d", got.Hits, totalHits, len(c.Anchors), tc.hits)
			}
			if len(rec.queries) < len(got.Periods) {
				t.Fatalf("%d calls for %d leaves", len(rec.queries), len(got.Periods))
			}
			for _, q := range rec.queries {
				if len(q.Cursor) > maxAnchorCursorBytes {
					t.Fatalf("sent a %d-byte cursor", len(q.Cursor))
				}
				if q.Since.Before(since) || q.Until.After(until) || q.Until.Before(q.Since) {
					t.Fatalf("query outside parent: %+v", q)
				}
			}
			if uncovered := c.uncovered(); len(uncovered) != 1 || uncovered[0] != 2026 {
				t.Fatalf("uncovered = %v, want [2026]", uncovered)
			}
		})
	}
}

func TestHistoryAnchorAuthAndTransientErrorsNeverSplit(t *testing.T) {
	for _, code := range []string{"unauthorized", "forbidden", "permission_denied", "not_found", "gone",
		"rate_limited", "too_many_requests", "timeout", "connection_closed"} {
		_, got := Classify(&rpc.Error{Code: code})
		if historyAnchorRequestRefused[got] {
			t.Fatalf("%s classified as a splittable request rejection", code)
		}
		if got == "error" {
			t.Fatalf("%s unexpectedly lost its code", code)
		}
	}

	since := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	until := since.Add(40 * 24 * time.Hour)
	t.Run("unauthorized stops after one request", func(t *testing.T) {
		d, rec := newAnchorPeriodDriver(t, func(connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error) {
			return connectorwire.HistoryAnchors{}, &rpc.Error{Code: "unauthorized"}
		})
		y := historyAnchorYear{Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until, Cursor: "continue"}}}
		c, err := gatherOneTestYear(t, d, y)
		var h *Halt
		if !errors.As(err, &h) || !h.stop {
			t.Fatalf("err = %v, want a stopping Halt", err)
		}
		if len(rec.queries) != 1 || len(c.Years[0].Periods) != 1 {
			t.Fatalf("auth error split the window: calls=%d periods=%+v", len(rec.queries), c.Years[0].Periods)
		}
	})

	t.Run("forbidden keeps the old partial handling without splitting", func(t *testing.T) {
		d, rec := newAnchorPeriodDriver(t, func(connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error) {
			return connectorwire.HistoryAnchors{}, &rpc.Error{Code: "forbidden"}
		})
		y := historyAnchorYear{Year: 2026, Since: since, Until: until,
			Periods: []historyAnchorPeriod{{Since: since, Until: until}}}
		c, err := gatherOneTestYear(t, d, y)
		if err != nil {
			t.Fatal(err)
		}
		if len(rec.queries) != 1 || len(c.Years[0].Periods) != 1 || !c.Years[0].Partial {
			t.Fatalf("forbidden changed handling: calls=%d year=%+v", len(rec.queries), c.Years[0])
		}
	})
}

func TestHistoryAnchorDedupeAndYearAggregate(t *testing.T) {
	data := t.TempDir()
	at := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	msg := kbwire.SourceMessage{ID: "m-1", Position: "42", At: at, Mine: true}
	writeLegacyAnchorCache(t, data, &historyAnchorsCache{Source: testSource, Anchors: []connectorwire.HistoryAnchor{
		{Chat: "g", Position: "42", At: at, Mine: true, Message: &msg},
		{Chat: "g", Position: "42", At: at, Mention: true},
		{Chat: "g", Position: "42", At: at, Mine: true},
		{Chat: "other", Position: "7", At: at, Mine: true},
	}})
	c, err := loadHistoryAnchors(data, testSource)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Anchors) != 2 {
		t.Fatalf("anchors = %+v, want 2 unique keys", c.Anchors)
	}
	var merged *connectorwire.HistoryAnchor
	for i := range c.Anchors {
		if c.Anchors[i].Chat == "g" {
			merged = &c.Anchors[i]
		}
	}
	if merged == nil || !merged.Mine || !merged.Mention || merged.Message == nil {
		t.Fatalf("mine/mention information not merged: %+v", merged)
	}
	if added := c.addAnchor(connectorwire.HistoryAnchor{Chat: "g", Position: "42", At: at, Mention: true}); added {
		t.Fatal("duplicate anchor was appended")
	}
	if len(c.Anchors) != 2 {
		t.Fatalf("duplicate add changed anchors: %+v", c.Anchors)
	}

	c.Years = []historyAnchorYear{{Year: 2026, Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Until: time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC),
		Periods: []historyAnchorPeriod{{Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			Until: time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)}}}}
	y := &c.Years[0]
	c.recountYearHits(y, true)
	if y.Hits != 2 || y.Periods[0].Hits != 2 {
		t.Fatalf("recount hits year=%d period=%d, want 2", y.Hits, y.Periods[0].Hits)
	}
	y.Periods[0].Done = true
	aggregateHistoryAnchorYear(y)
	if len(c.uncovered()) != 0 {
		t.Fatalf("a covered year with hits is uncovered: %+v", y)
	}
	y.Periods[0].Partial = true
	aggregateHistoryAnchorYear(y)
	if uncovered := c.uncovered(); len(uncovered) != 1 || uncovered[0] != 2026 {
		t.Fatalf("partial year uncovered = %v", uncovered)
	}
	y.Periods[0].Partial = false
	y.Periods[0].Hits = 0
	aggregateHistoryAnchorYear(y)
	if uncovered := c.uncovered(); len(uncovered) != 1 || uncovered[0] != 2026 {
		t.Fatalf("empty year uncovered = %v", uncovered)
	}
}

func TestHistoryUnreadableChatWritesDuplicateSearchHitsOnce(t *testing.T) {
	msgs := historyConv("gone", 200, recentStart(200, time.Hour), time.Hour)
	m := msgs[120]
	src := &fakeHistory{
		info:  assistantwire.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true},
		convs: map[string][]kbwire.SourceMessage{}, // unreadable
		anchors: map[int][]connectorwire.HistoryAnchor{
			m.At.Year(): {
				{Chat: "gone", Position: m.Position, At: m.At, Mine: true, Message: &m},
				{Chat: "gone", Position: m.Position, At: m.At, Mention: true, Message: &m},
				// A different position carrying the same source message id must not write it twice either.
				{Chat: "gone", Position: "121", At: m.At, Mine: true, Message: &m},
			},
		},
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	ht.run()
	p, _, _ := ht.e.LoadPlan(testSource)
	if p == nil || chatOf(p, "gone") == nil {
		t.Fatalf("unlisted chat not added: %+v", p)
	}
	ht.approve(p)
	ht.run()
	if got := ht.kept("gone"); len(got) != 1 || got[0] != 120 {
		t.Fatalf("kept %v, want one copy of 120", got)
	}
	if st := ht.state("gone"); st.State != kbwire.HistoryUnreadable {
		t.Fatalf("state = %+v, want unreadable", st)
	}
}
