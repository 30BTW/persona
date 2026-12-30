package historyadapt

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// Use the same calendar and cut as the release fixture.
type cutoffAssets struct{ assistantwire.KBHistoryAssets }

func (a cutoffAssets) CutoffFor(days int) time.Time {
	return time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -days)
}

type cutoffFeed struct{ *pairSource }

func (h cutoffFeed) Location(context.Context) *time.Location { return time.UTC }

func TestEngineBridgeSavedPeriodAfterMidnight(t *testing.T) {
	cut := cutoffAssets{}.CutoffFor(1)
	since, end := cut.Add(-24*time.Hour), cut.Add(14*time.Hour)
	p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{searches: true, chats: []*pairChat{datedChat("a", "group", true)}})
	h := cutoffFeed{p.h}
	h.name = "chat"
	a := cutoffAssets{h.assets}
	h.assets = a
	days := 1
	p.sel.History = map[string]kb.HistorySelection{"chat": {BackDays: &days}}
	cfg := &h.config.Sources[0]
	cfg.Name = "chat"
	cfg.PageLimit = 10
	cfg.QuietPeriodsPerDay = &history.KBRange{0, 0}
	cfg.IntervalSeconds = &history.KBRange{.000001, .000001}
	plan, _, err := a.LoadPlan("chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Regenerate([]history.HistoryChat{{ID: "a", Kind: "group"}}, p.now); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Approve(p.now); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.Handoff(t.Context(), "chat", "owner", false, plan.ApprovedAt(), a.HistoryRevision()); err != nil || !ok {
		t.Fatal("handoff", err)
	}
	path := historyAnchorsPath(p.dir, "chat")
	pg := historyAnchorPeriod{Since: since, Until: end, Cursor: "next-page", Hits: 1, Pages: 1}
	yr := historyAnchorYear{Year: end.Year(), Since: since, Until: end, Hits: 1, Periods: []historyAnchorPeriod{pg}}
	initial := &historyAnchorsCache{Since: since, Source: "chat", Years: []historyAnchorYear{yr, {Year: end.Year() - 1, Since: since.AddDate(-1, 0, 0), Until: since.AddDate(-1, 1, 0), Cursor: "expired"}}}
	initial.addAnchor(history.HistoryAnchor{Chat: "a", Position: "1", At: end.Add(-time.Minute), Mine: true})
	initial.Since = initial.Years[1].Since
	if err := saveHistoryAnchors(p.dir, "chat", initial, end); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	h.hook = func(_ int, _ history.HistoryQuery, page *history.HistoryPage) error {
		*page = history.HistoryPage{Unreadable: true, CachedAnchorsAllowed: true}
		return nil
	}
	h.refuse = func(q history.HistoryAnchorsQuery) error {
		if !q.Since.Equal(cut) || !q.Until.Equal(end) || q.Cursor != "" {
			t.Fatalf("search outside grant or with old cursor: %+v", q)
		}
		return nil
	}
	for i := 1; i <= 2; i++ {
		_, dispatch := New(h)
		if err := dispatch(t.Context(), runProgram(t), nil); err != nil {
			t.Fatal(err)
		}
		cache, err := loadHistoryAnchors(p.dir, "chat")
		if err != nil || !cache.Done || len(cache.Years) != 1 || len(cache.Anchors) != 1 || cache.Anchors[0].Position != "1" || h.searched != 1 || !cache.Since.Equal(cut) || !cache.Years[0].Since.Equal(cut) || cache.Years[0].Hits != 1 {
			t.Fatal("restart", i, "searches", h.searched, cache, err)
		}
		t.Logf("start=%d allowed searches=%d hits=%d done=%t", i, h.searched, len(cache.Anchors), cache.Done)
	}
}

// Start from an approved three-day plan with an unfinished search. A one-day
// edit needs no new grant. Expanding again must find the older hit.
func TestEngineBridgeNarrowAndWiden(t *testing.T) {
	c := &pairChat{id: "g", kind: "group"}
	p := newPairFeeds(t, t.TempDir(), 0, 0, &pairFeed{searches: true, chats: []*pairChat{c}})
	p.horizon(t, 3)
	a := p.h.assets
	cut := a.CutoffFor(1)
	earlier := a.CutoffFor(3)
	for i, at := range []time.Time{cut.Add(-time.Hour), cut.Add(time.Hour)} {
		c.rows = append(c.rows, pairRow{pos: int64(i + 1), at: at, mine: true})
		c.hits = append(c.hits, pairHit{pos: int64(i + 1), at: at, mine: true})
	}
	y := historyAnchorYear{Year: p.now.In(pairZone).Year(), Since: earlier, Until: p.now, Periods: []historyAnchorPeriod{{Since: earlier, Until: p.now, Cursor: "old-window", Partial: true, Hits: 1}}}
	saved := &historyAnchorsCache{Source: "source0", Years: []historyAnchorYear{y}, Since: earlier}
	saved.addAnchor(history.HistoryAnchor{Chat: "g", At: c.rows[1].at, Position: "2", Mine: true})
	if err := saveHistoryAnchors(p.dir, "source0", saved, p.now); err != nil {
		t.Fatal(err)
	}
	p.sel.History["source0"] = kb.HistorySelection{BackDays: new(1)}
	var minimum time.Time
	p.h.refuse = func(q history.HistoryAnchorsQuery) error {
		if q.Cursor != "" || q.Since.Before(cut) {
			t.Fatal("escaped grant", q)
		}
		if minimum.IsZero() || q.Since.Before(minimum) {
			minimum = q.Since
		}
		return nil
	}
	p.accelerate(t)
	check := func(want int, bound time.Time) {
		t.Helper()
		cache, err := loadHistoryAnchors(p.dir, "source0")
		if err != nil || !cache.Done || len(cache.Anchors) != want || !cache.Since.Equal(bound) || !minimum.Equal(bound) {
			t.Fatal("index", minimum, cache, err)
		}
	}
	check(1, cut)
	p.kept(t, "g", []int64{2})
	minimum = time.Time{}
	cut = earlier
	p.horizon(t, 3)
	p.accelerate(t)
	check(2, earlier)
	p.kept(t, "g", []int64{1, 2})
}

// Stop at the first authorized search, before there is a result to append.
// Even the original journal bytes must survive an already valid cursor.
func TestEngineBridgeKeepsAuthorizedCursor(t *testing.T) {
	t.Run("period", func(t *testing.T) { checkAuthorizedCursor(t, false) })
	t.Run("annual", func(t *testing.T) { checkAuthorizedCursor(t, true) })
}

func checkAuthorizedCursor(t *testing.T, annual bool) {
	p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{searches: true, chats: []*pairChat{{id: "g", kind: "group"}}})
	p.horizon(t, 1)
	cut := p.h.assets.CutoffFor(1).UTC()
	end := cut.Add(6 * time.Hour)
	pg := historyAnchorPeriod{Since: cut, Until: end, Cursor: "opaque-page", Pages: 1}
	y := historyAnchorYear{Year: cut.In(pairZone).Year(), Since: cut, Until: end, Periods: []historyAnchorPeriod{pg}}
	if annual {
		y.Cursor, y.Periods = pg.Cursor, nil
	}
	c := &historyAnchorsCache{Source: "source0", Since: cut, Years: []historyAnchorYear{y}}
	if err := saveHistoryAnchors(p.dir, "source0", c, p.now); err != nil {
		t.Fatal(err)
	}
	file := historyAnchorsPath(p.dir, "source0")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.h.refuse = func(q history.HistoryAnchorsQuery) error {
		if q.Cursor != pg.Cursor || !q.Since.Equal(cut) || !q.Until.Equal(end) {
			t.Fatal(q)
		}
		cancel()
		return context.Canceled
	}
	cfg := &p.h.config.Sources[0]
	cfg.QuietPeriodsPerDay = &history.KBRange{}
	cfg.IntervalSeconds = &history.KBRange{.000001, .000001}
	_, dispatch := New(p.h)
	prog := &smokeProgram{pairProgram: runProgram(t), forbidden: []string{pg.Cursor}}
	err = dispatch(ctx, prog, nil)
	after, readErr := os.ReadFile(file)
	if p.h.searched != 1 || readErr != nil || !bytes.Equal(before, after) {
		t.Fatalf("requests=%d changed=%t read=%v dispatch=%v", p.h.searched, !bytes.Equal(before, after), readErr, err)
	}
}
