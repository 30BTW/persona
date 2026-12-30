package historyadapt

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Keep the checkpoint in memory. The wire and the engine see the same
// position list as a resumed chat, including every read and publication.
type scaleArchive struct {
	assistantwire.KBHistoryAssets
	t     *testing.T
	state history.HistoryState
	count int
}

func (a *scaleArchive) HistoryState(string) (history.HistoryState, bool, error) {
	return a.state, true, nil
}
func (a *scaleArchive) HasArchive(string) bool { return a.count != 0 }
func (a *scaleArchive) CommitPage(ctx context.Context, q assistantwire.KBHistoryCommit) error {
	if q.SaveSource != nil {
		return a.KBHistoryAssets.CommitPage(ctx, q)
	}
	a.count += len(q.Messages)
	a.state = q.Next
	a.state.Written = a.count
	if len(q.Messages) > 0 && !slices.Equal(a.state.Positions.Have, [][2]int64{{int64(100000 - a.count), 99999}}) {
		a.t.Fatal("non-contiguous page", a.count, a.state.Positions.Have)
	}
	return nil
}

func largePositionFixture(t *testing.T) (*pair, *scaleArchive) {
	t.Helper()
	const count = 100000
	c := &pairChat{id: "a", kind: "group"}
	p := newPairFeeds(t, t.TempDir(), 0, 0, &pairFeed{chats: []*pairChat{c}, searches: true, limit: 200})
	p.h.config.Sources[0].PageLimit = 200
	p.horizon(t, 1)
	ps := &history.PositionState{}
	for i := range count {
		c.rows = append(c.rows, pairRow{pos: int64(i), mine: true, at: p.now})
		ps.Anchors = append(ps.Anchors, history.PositionAnchor{Pos: int64(i), Mine: true, At: p.now})
	}
	a := &scaleArchive{t: t, KBHistoryAssets: p.h.assets}
	need := a.Selection().Need("source0", history.HistoryChat{ID: "a", Kind: "group"})
	a.state = history.HistoryState{Source: "source0", SourceID: "a", Connector: "source0", Mode: history.HistoryAnchorMode, Plan: &need, Positions: ps, State: history.HistoryRunning, UpdatedAt: p.now}
	cut := a.CutoffFor(1)
	cache := &historyAnchorsCache{Source: "source0", Since: cut, Done: true, Years: []historyAnchorYear{{Year: p.now.Year(), Since: cut, Until: p.now, Done: true, Hits: count}}}
	if err := saveHistoryAnchors(p.dir, "source0", cache, p.now); err != nil {
		t.Fatal(err)
	}
	p.h.hook = func(_ int, q history.HistoryQuery, v *history.HistoryPage) error {
		if q.Limit < 1 || q.Limit > 200 || q.Chat != "a" || q.After != "" {
			t.Fatal(q)
		}
		end := count - a.count
		if q.Before != "" && q.Before != strconv.Itoa(end) || q.Around != "" && q.Around != strconv.Itoa(end-1) {
			t.Fatal(q, end)
		}
		v.Messages = nil
		for _, r := range c.rows[max(0, end-q.Limit):end] {
			v.Messages = append(v.Messages, c.message(r))
		}
		return nil
	}
	return p, a
}

func TestHundredThousandPositions(t *testing.T) {
	const count = 100000
	p, a := largePositionFixture(t)
	p.h.assets = a
	p.accelerate(t)
	st := a.state
	if !st.Finished() || st.Read != count || st.Written != count || a.count != count || !slices.Equal(st.Positions.Have, [][2]int64{{0, count - 1}}) || p.h.searched != 0 {
		t.Fatalf("read=%d written=%d state=%s searched=%d", st.Read, st.Written, st.State, p.h.searched)
	}
	if p.ops["checkpoint"] > p.h.pages+30 {
		t.Fatal("repeated full checkpoint", p.ops)
	}
	t.Logf("positions=%d reads=%d slices=%d", count, p.h.pages, p.ops["checkpoint"])
}

// Use real receipts and durable position checkpoints on both sides of a
// lost reply. Reopening must require neither another search nor a reread.
func TestEngineBridgeLargeCheckpointRestart(t *testing.T) {
	p, fixture := largePositionFixture(t)
	if err := seedHistory(t, p.h.assets.DataDir(), "source0-a", fixture.state); err != nil {
		t.Fatal(err)
	}
	cfg := &p.h.config.Sources[0]
	cfg.QuietPeriodsPerDay = &history.KBRange{}
	cfg.IntervalSeconds = &history.KBRange{.000001, .000001}
	for n := 1; n <= 2; n++ {
		ctx, cancel := context.WithCancel(t.Context())
		disk := &lostAnswer{KBHistoryAssets: p.h.assets, cancel: cancel}
		p.h.assets = disk
		_, dispatch := New(p.h)
		prog := &smokeProgram{pairProgram: runProgram(t)}
		err := dispatch(ctx, prog, nil)
		cancel()
		if disk.cancel != nil || prog.peak > frameLimit || p.h.pages != n || p.h.searched != 0 {
			t.Fatal("missing publication", err, prog.peak, p.h.pages, p.h.searched)
		}
		p.open(t)
		st := p.state(t, "a")
		if st.Read <= fixture.count || st.Written != st.Read || st.Positions == nil || len(st.Positions.Anchors) != 100000 || !slices.Equal(st.Positions.Have, [][2]int64{{int64(100000 - st.Read), 99999}}) {
			t.Fatal(st.Read, st.Written)
		}
		fixture.count = st.Read
		p.kept(t, "a", pairSpan(int64(100000-st.Read), 99999))
		t.Logf("reopened after page %d, archived=%d exchanges=%d peak=%d", n, st.Written, prog.calls, prog.peak)
	}
}

func TestLatePositionRestart(t *testing.T) {
	p, a := largePositionFixture(t)
	a.count = 99600
	a.state.Written, a.state.Read = a.count, a.count
	ps := a.state.Positions
	ps.Have = [][2]int64{{400, 99999}}
	ps.Edges = map[int64]time.Time{}
	for i := int64(400); i < 100000; i++ {
		ps.Edges[i] = p.now.In(pairZone).Truncate(time.Second).Add(123456789 * time.Nanosecond)
	}
	if err := seedHistory(t, p.dir, "source0-a", a.state); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		p.open(t)
		peak, err := p.observe(t, &controls{host: p.h, instance: "late"}, func(r *session, op engineOp, _ any) bool {
			return op.Op == "commit" && p.state(t, "a").Written > a.count
		})
		st := p.state(t, "a")
		t.Log("restart", i, "written", st.Written, "peak", peak)
		if err != nil || peak <= 4<<20 || peak > 16<<20 || st.Written <= a.count || st.Read != st.Written || p.h.pages != i || p.h.searched != 0 {
			t.Fatal(err, st.Written, p.h.pages, p.h.searched)
		}
		a.count = st.Written
	}
}

func TestOversizeCheckpointStopsOnce(t *testing.T) {
	p, h := directHistory(t, 1, "a")
	ps := &history.PositionState{Edges: map[int64]time.Time{}}
	for i := range 450000 {
		ps.Edges[int64(i)] = p.now.In(pairZone).Truncate(time.Second).Add(123456789 * time.Nanosecond)
	}
	if err := seedHistory(t, p.dir, "source0-a", history.HistoryState{Source: "source0", SourceID: "a", Connector: "source0", Positions: ps, State: history.HistoryRunning}); err != nil {
		t.Fatal(err)
	}
	_, run := New(h)
	slot := runProgram(t)
	err := run(t.Context(), slot, nil)
	_, stop := h.assets.ReadStop()
	if !errors.Is(err, errFrame) || !stop || h.notices != 1 || h.pages != 0 {
		t.Fatal(err, stop, h.notices, h.pages)
	}
	_ = run(t.Context(), slot, nil)
	if h.notices != 1 || h.pages != 0 {
		t.Fatal(h.notices, h.pages)
	}
}
