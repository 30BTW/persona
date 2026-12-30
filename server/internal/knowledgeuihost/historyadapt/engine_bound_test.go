package historyadapt

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestEngineBridgeHotLimit(t *testing.T) {
	p, h := directHistory(t, 30, "a")
	h.limit = 200
	var limits []int
	h.hook = func(i int, q history.HistoryQuery, page *history.HistoryPage) error {
		limits = append(limits, q.Limit)
		if i == 1 {
			h.config.Sources[0].PageLimit = 5
		} else if i == 4 {
			h.config.Sources[0].PageLimit = 0
		}
		return nil
	}
	_, dispatch := New(h.pairSource)
	err := dispatch(t.Context(), runProgram(t), nil)
	if err != nil || !slices.Equal(limits, []int{10, 5, 5, 5, 200}) {
		t.Fatalf("live limits=%v, %v", limits, err)
	}
	p.kept(t, "a", pairSpan(0, 29))
}

type lostChat struct {
	*pairSource
	refresh int
}

func (h *lostChat) HistoryAnchors(ctx context.Context, source string, q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
	if q.Chat == "" {
		return h.pairSource.HistoryAnchors(ctx, source, q)
	}
	h.refresh++
	return history.HistoryAnchors{}, nil
}
func TestHistoryUnreadableRequiresFreshSearchHit(t *testing.T) { testScopedRefresh(t, false) }
func TestEngineBridgeAuthorityRefresh(t *testing.T)            { testScopedRefresh(t, true) }
func testScopedRefresh(t *testing.T, alter bool) {
	start := time.Now().UTC().Add(-224 * time.Hour).Truncate(time.Hour)
	c := &pairChat{id: "g", kind: "group"}
	for i := range 200 {
		c.rows = append(c.rows, pairRow{pos: int64(i), at: start.Add(time.Duration(i) * time.Hour), mine: i == 100})
	}
	c.hits = []pairHit{{pos: 100, at: c.rows[100].at, mine: true, body: true}}
	p := newPairFeeds(t, t.TempDir(), 50, 0, &pairFeed{chats: []*pairChat{c}, searches: true, limit: 200})
	h := &lostChat{pairSource: p.h}
	cfg := &h.config.Sources[0]
	cfg.PageLimit = 10
	cfg.QuietPeriodsPerDay = &history.KBRange{0, 0}
	cfg.IntervalSeconds = &history.KBRange{.000001, .000001}
	h.hook = func(_ int, _ history.HistoryQuery, pg *history.HistoryPage) error {
		*pg = history.HistoryPage{Unreadable: true}
		return nil
	}
	var checked bool
	prog := interceptProgram{runProgram(t), func(op *engineOp) {
		if op.Op != "anchors" {
			return
		}
		var req struct {
			Source string
			Query  history.HistoryAnchorsQuery
		}
		if err := unpack(op.Args, &req); err != nil {
			t.Fatal(err)
		}
		q := &req.Query
		if q.Chat == "" {
			return
		}
		if !q.Since.Equal(c.rows[100].at) || !q.Until.Equal(c.rows[100].at.Add(time.Second)) || q.Cursor != "" {
			t.Fatal("wrong target", q)
		}
		checked = true
		if alter {
			q.Since = q.Since.Add(-time.Hour)
			op.Args, _ = json.Marshal(req)
		}
	}}
	_, dispatch := New(h)
	err := dispatch(t.Context(), prog, nil)
	if !checked {
		t.Fatalf("no scoped search: err=%v searches=%d pages=%d logs=%v", err, h.searched, h.pages, h.logs)
	}
	if alter {
		if err == nil || h.refresh != 0 {
			t.Fatalf("expanded lookup escaped: calls=%d err=%v", h.refresh, err)
		}
	} else if err != nil || h.refresh != 1 || p.state(t, "g").State != history.HistoryUnreadable {
		t.Fatalf("calls=%d, err=%v", h.refresh, err)
	}
	p.kept(t, "g", nil)
}

func TestRefreshWithinCutoff(t *testing.T) {
	for _, valid := range []bool{true, false} {
		c := &pairChat{id: "a", kind: "group"}
		p := newPairFeeds(t, t.TempDir(), 2, 2, &pairFeed{chats: []*pairChat{c}, searches: true, limit: 5})
		p.horizon(t, 7)
		h := p.h
		cut := h.assets.CutoffFor(7)
		at := p.now.Add(-24 * time.Hour)
		ps := &history.PositionState{}
		var hits []history.HistoryAnchor
		for i, ts := range []time.Time{cut.Add(-time.Hour), at} {
			if !valid && i == 1 {
				break
			}
			pos := int64(3 + i*14)
			c.rows = append(c.rows, pairRow{pos: pos, at: ts, mine: true})
			c.hits = append(c.hits, pairHit{pos: pos, at: ts, mine: true, body: true})
			ps.Anchors = append(ps.Anchors, history.PositionAnchor{Pos: pos, At: ts, Mine: true})
			hits = append(hits, history.HistoryAnchor{Chat: "a", Position: strconv.FormatInt(pos, 10), At: ts, Mine: true})
		}
		data, _ := json.Marshal(map[string]any{"source": "source0", "since": cut, "done": true, "anchors": hits, "years": []any{map[string]any{"since": cut, "year": p.now.Year(), "until": p.now, "hits": len(hits), "done": true}}})
		if err := os.WriteFile(filepath.Join(p.dir, "history", "anchors-source0.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		need := h.assets.Selection().Need("source0", history.HistoryChat{ID: "a", Kind: "group"})
		st := history.HistoryState{Source: "source0", SourceID: "a", Connector: "source0", Plan: &need, Positions: ps, State: history.HistoryRunning, Mode: history.HistoryAnchorMode}
		store, err := kb.NewStore(p.dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PutHistoryState("source0-a", st); err != nil {
			t.Fatal(err)
		}
		store.CloseArchive()
		h.config.Sources[0].IntervalSeconds = &history.KBRange{.000001, .000001}
		h.config.Sources[0].QuietPeriodsPerDay = &history.KBRange{}
		h.hook = func(_ int, _ history.HistoryQuery, pg *history.HistoryPage) error {
			*pg = history.HistoryPage{Unreadable: true}
			return nil
		}
		var queries []history.HistoryAnchorsQuery
		h.refuse = func(q history.HistoryAnchorsQuery) error { queries = append(queries, q); return nil }
		p.accelerate(t)
		rows, _ := p.archived(t)
		t.Log("valid", valid, "queries", queries, "pages", h.pages, "rows", rows, "state", p.state(t, "a").State)
		if valid {
			if len(queries) != 1 || queries[0].Chat != "a" || !queries[0].Since.Equal(at) || !queries[0].Until.Equal(at.Add(time.Second)) {
				t.Fatal("wrong target", queries)
			}
			p.kept(t, "a", []int64{17})
		} else if len(queries) != 0 || len(rows["a"]) != 0 {
			t.Fatal("expired refresh")
		}
		cache, err := loadHistoryAnchors(p.dir, "source0")
		if err != nil || len(cache.Anchors) != len(hits) {
			t.Fatal("lost original hits", err)
		}
	}
}
