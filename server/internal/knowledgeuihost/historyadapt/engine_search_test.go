package historyadapt

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type searchCalendar struct {
	assistantwire.KBHistoryAssets
	since time.Time
}

func (a searchCalendar) CutoffFor(int) time.Time { return a.since }

type recordedSearch struct {
	cutoffFeed
	reply func(history.HistoryAnchorsQuery) (history.HistoryAnchors, error)
}

func (h recordedSearch) HistoryAnchors(_ context.Context, _ string, q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
	h.searched++
	return h.reply(q)
}

// Drive the original search fixtures through the executable. Only the
// connector, calendar and cache capacity are supplied by the test.
func searchJournal(t *testing.T, data string, year historyAnchorYear, loaded *historyAnchorsCache, reply func(history.HistoryAnchorsQuery) (history.HistoryAnchors, error), observe func(*historyAnchorsCache, engineOp) bool) error {
	t.Helper()
	var chats []*pairChat
	var list []history.HistoryChat
	for _, name := range []string{"old", "g", "other", "c-0", "c-1", "c-2", "c-3", "c-4"} {
		chats = append(chats, &pairChat{id: name, kind: "group"})
		list = append(list, history.HistoryChat{ID: name, Kind: "group"})
	}
	p := newPairFeeds(t, data, 0, 0, &pairFeed{chats: chats, searches: true})
	p.now = year.Until
	h := recordedSearch{cutoffFeed{p.h}, reply}
	h.config.Sources[0].Name = testSource
	h.name = testSource
	h.assets = searchCalendar{h.assets, year.Since}
	plan, _, err := h.assets.LoadPlan(testSource)
	if err != nil {
		t.Fatal(err)
	}
	if err = plan.Regenerate(list, p.now); err != nil {
		t.Fatal(err)
	}
	if _, err = plan.Approve(p.now); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.assets.Handoff(t.Context(), testSource, "owner", false, plan.ApprovedAt(), h.assets.HistoryRevision()); err != nil || !ok {
		t.Fatal(err)
	}
	h.hook = func(_ int, _ history.HistoryQuery, pg *history.HistoryPage) error {
		*pg = history.HistoryPage{Deferred: true, DeferredReason: "local_gap"}
		return nil
	}
	_, err = p.observe(t, &controls{host: h, instance: "search"}, func(r *session, op engineOp, _ any) bool {
		if len(r.order) == 0 {
			return false
		}
		g := r.sources[r.order[0]]
		if op.Op == "openIndex" && loaded != nil {
			g.index.store = loaded
		}
		if g.index == nil || !g.index.full {
			return false
		}
		return observe(g.index.store, op)
	})
	return err
}

func TestHistoryAnchorDedupeAndYearAggregate(t *testing.T) {
	data := t.TempDir()
	at := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	msg := history.SourceMessage{ID: "m-1", Position: "42", At: at, Mine: true}
	writeLegacyAnchorCache(t, data, &historyAnchorsCache{Source: testSource, Anchors: []history.HistoryAnchor{
		{Chat: "g", Position: "42", At: at, Mine: true, Message: &msg},
		{Chat: "g", Position: "42", At: at, Mention: true},
		{Chat: "g", Position: "42", At: at, Mine: true},
		{Chat: "other", Position: "7", At: at, Mine: true},
	}})
	c, err := loadHistoryAnchors(data, testSource)
	if err != nil || len(c.Anchors) != 2 {
		t.Fatal(c, err)
	}
	if a := c.Anchors[0]; a.Chat != "g" || !a.Mine || !a.Mention || a.Message == nil || a.Message.ID != "m-1" {
		t.Fatal(a)
	}
	if added, upgraded := c.addAnchor(history.HistoryAnchor{Chat: "g", Position: "42", At: at, Mention: true}); added || upgraded || len(c.Anchors) != 2 {
		t.Fatal("duplicate")
	}
	since, end := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	c.Years = []historyAnchorYear{{Year: 2026, Since: since, Until: end, Periods: []historyAnchorPeriod{{Since: since, Until: end}}}}
	c.Since = since
	if err := saveHistoryAnchors(data, testSource, c, end); err != nil {
		t.Fatal(err)
	}
	rescanJournal(t, data, c)
}

func rescanJournal(t *testing.T, data string, c *historyAnchorsCache) {
	t.Helper()
	done := false
	err := searchJournal(t, data, c.Years[0], c, func(history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
		return history.HistoryAnchors{}, nil
	}, func(cur *historyAnchorsCache, op engineOp) bool {
		if op.Op == "saveIndex" && cur.Years[0].Hits > 0 {
			done = true
			return true
		}
		return false
	})
	if err != nil || !done || c.Years[0].Hits != len(c.Anchors) && !c.evicted || c.Years[0].Hits != c.Years[0].Periods[0].Hits {
		t.Fatal(err, done, c.Years)
	}
}

func searchLog(t *testing.T, op engineOp) (logLine, bool) {
	var line logLine
	if op.Op != "log" {
		return line, false
	}
	if err := json.Unmarshal(op.Args, &line); err != nil {
		t.Fatal(err)
	}
	return line, line.Method == "history_anchors"
}
