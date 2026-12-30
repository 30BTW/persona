package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"pgregory.net/rapid"
)

func TestRestrictUnfinishedSearch(t *testing.T) {
	now := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	start := time.Date(2025, 3, 2, 0, 0, 0, 0, time.UTC)
	cut := time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC)
	d, rec := newAnchorPeriodDriver(t, func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
		return history.HistoryAnchors{}, nil
	})
	c := seedIndex(&historyAnchorsCache{Source: testSource, Years: historyYears(now, start, time.UTC), Since: start}, nil)
	c.index.(*testIndex).dir = d.io.(*testIO).ht.data
	y := &c.Years[0]
	y.Cursor = "annual"
	y.Periods[0].Cursor = "obsolete"
	c.restrict(cut, time.UTC)
	if len(c.Years) != 1 || y.Cursor != "" || len(y.Periods) != 10 || !y.Since.Equal(cut) || !c.Since.Equal(cut) {
		t.Fatal(c)
	}
	for day := 0; day < 10; day++ {
		bound := cut.AddDate(0, 0, day)
		c.restrict(bound, time.UTC)
		p := &y.Periods[day]
		if p.Done || p.Since.Before(bound) || p.Cursor != "" {
			t.Fatal(day, p)
		}
		if err := d.stepAnchors(t.Context(), &historyAnchorSearch{cache: c, zone: time.UTC}); err != nil {
			t.Fatal(err)
		}
		if len(rec.queries) != day+1 {
			t.Fatal(day, rec.queries)
		}
		q := rec.queries[day]
		month := time.Date(2026, time.December-time.Month(day), 1, 0, 0, 0, 0, time.UTC)
		if month.Before(bound) {
			month = bound
		}
		if !q.Since.Equal(month) || q.Cursor != "" || !p.Done || c.Done != (day == 9) {
			t.Fatal(day, q, c.Done)
		}
	}
	if !c.covers(cut.AddDate(0, 0, 9)) || c.covers(start) {
		t.Fatal("invalid search coverage")
	}
	c.reach(now, start, time.UTC)
	if c.Done || len(c.Years) != 2 || !c.Years[1].Since.Equal(start) || c.Years[0].Periods[11].Done {
		t.Fatal("widening missed removed range", c)
	}
}

func TestRestrictKeepsExactWindow(t *testing.T) {
	now := time.Date(2026, 12, 29, 14, 0, 0, 0, time.UTC)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	c := historyAnchorsCache{Years: historyYears(now, start, time.UTC), Since: start}
	ps := c.Years[0].Periods
	ps[0].Cursor = "current"
	ps[1].Cursor = "next"
	ps[1].Partial = true
	ps[1].Hits = 2
	ps[1].Pages = 3
	ps[5].Done = true
	before, _ := json.Marshal(c)
	c.restrict(ps[4].Since, time.UTC)
	after, _ := json.Marshal(c)
	if !bytes.Equal(before, after) {
		t.Fatal("changed an authorized checkpoint")
	}
	cut := ps[1].Since.Add(24 * time.Hour)
	c.restrict(cut, time.UTC)
	ps = c.Years[0].Periods
	if len(ps) != 3 || ps[0].Cursor != "current" || ps[1] != (historyAnchorPeriod{Since: cut, Until: ps[1].Until}) || !ps[2].Done {
		t.Fatal(ps)
	}
}

func TestRestrictSearchProperty(t *testing.T) {
	test := t
	rapid.Check(t, func(t *rapid.T) {
		start := time.Date(2024, 8, 1, 0, 0, 0, 0, time.UTC)
		now := start.AddDate(2, 4, 0)
		cut := start.AddDate(0, 0, rapid.IntRange(0, 850).Draw(t, "days"))
		hits := []history.HistoryAnchor{{Chat: "hit-a", At: start, Position: "1", Mine: true}, {Chat: "hit-b", At: now, Position: "2", Mention: true}}
		c := seedIndex(&historyAnchorsCache{Source: testSource, Years: historyYears(now, start, time.UTC), Since: start}, hits)
		var incomplete []historyAnchorPeriod
		for i := range c.Years {
			y := &c.Years[i]
			for j := range y.Periods {
				p := &y.Periods[j]
				p.Done = rapid.Bool().Draw(t, "done")
				if !p.Done {
					p.Cursor = "page"
					incomplete = append(incomplete, *p)
				}
			}
			aggregateHistoryAnchorYear(y)
		}
		c.restrict(cut, time.UTC)
		c.reach(now, cut, time.UTC)
		if !slices.Equal(c.index.(*testIndex).Anchors, hits) || !slices.Equal(c.chatOrder, []string{"hit-a", "hit-b"}) {
			t.Fatal("lost previously found chats")
		}
		d, rec := newAnchorPeriodDriver(test, func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
			return history.HistoryAnchors{}, nil
		})
		if err := gatherTestAnchors(test.Context(), d, c); err != nil {
			t.Fatal(err)
		}
		for _, q := range rec.queries {
			if q.Since.Before(cut) {
				t.Fatal("unauthorized read", cut, q)
			}
		}
		for _, p := range incomplete {
			if !p.Until.After(cut) {
				continue
			}
			since := p.Since
			if since.Before(cut) {
				since = cut
			}
			if !slices.ContainsFunc(rec.queries, func(q history.HistoryAnchorsQuery) bool {
				return q.Since.Equal(since) && q.Until.Equal(p.Until) && (since.Equal(p.Since) || q.Cursor == "")
			}) {
				t.Fatal("coverage without a request", since, p.Until, cut)
			}
		}
		if !c.covers(cut) {
			t.Fatal("authorized period unfinished", cut)
		}

	})
}
func TestRestrictPreparedYearCursor(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start.AddDate(0, 11, 7)
	c := historyAnchorsCache{Years: historyYears(now, start, time.UTC), Since: start}
	y := &c.Years[0]
	y.Periods = []historyAnchorPeriod{{Since: y.Since, Until: y.Until, Cursor: "year", Hits: 8, Partial: true}}
	cut := start.AddDate(0, 1, 2)
	c.restrict(cut, time.UTC)
	if !slices.Equal(y.Periods, historyAnchorMonths(cut, now, time.UTC)) || y.Hits != 0 || !y.Since.Equal(cut) {
		t.Fatal(y)
	}
}
