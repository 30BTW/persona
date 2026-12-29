package main

import (
	"encoding/json"
	"fmt"
	mrand "math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

type fixedCutoffAssets struct {
	Assets
	base time.Time
}

func (a fixedCutoffAssets) CutoffFor(days int) time.Time {
	return a.base.AddDate(0, 0, -days)
}

func TestSyncPositionsPrunesZeroAtAnchorsUsingCachedMessageTime(t *testing.T) {
	base := time.Now().UTC().Truncate(24 * time.Hour)
	cut := base.AddDate(0, 0, -30)
	oldAt := cut.Add(-time.Hour)
	recentAt := cut.Add(time.Hour)

	t.Run("prunes_expired_position_anchor_with_zero_at", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		w.need.Days = 30
		e := fixedCutoffAssets{Assets: ht.e, base: base}
		oldMsg := history.SourceMessage{ID: "g-100", Position: "100", At: oldAt}
		cache := historyAnchorsCache{Source: testSource, Done: true, Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: "100", Mine: true, Message: &oldMsg},
		}}
		st.Positions.Anchors = []history.PositionAnchor{{Pos: 100, Mine: true}}
		changed, nonNumeric, err := cache.syncPositions(e, w, st, nil)
		if err != nil || nonNumeric {
			t.Fatalf("syncPositions changed=%v nonNumeric=%v err=%v", changed, nonNumeric, err)
		}
		if !changed {
			t.Fatalf("expected changed=true after pruning expired anchor")
		}
		if len(st.Positions.Anchors) != 0 {
			t.Fatalf("expired anchor survived: %+v", st.Positions.Anchors)
		}
	})

	t.Run("drops_expired_cache_hit_with_zero_at", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		w.need.Days = 30
		e := fixedCutoffAssets{Assets: ht.e, base: base}
		oldMsg := history.SourceMessage{ID: "g-100", Position: "100", At: oldAt}
		cache := historyAnchorsCache{Source: testSource, Done: true, Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: "100", Mine: true, Message: &oldMsg},
		}}
		st.Positions = nil
		changed, nonNumeric, err := cache.syncPositions(e, w, st, nil)
		if err != nil || nonNumeric {
			t.Fatalf("syncPositions changed=%v nonNumeric=%v err=%v", changed, nonNumeric, err)
		}
		if !changed {
			t.Fatalf("expected changed=true when creating position state")
		}
		if st.Positions == nil || len(st.Positions.Anchors) != 0 {
			t.Fatalf("expired cache hit was added: %+v", st.Positions)
		}
		if st.State != history.HistoryDone {
			t.Fatalf("state = %q, want done", st.State)
		}
	})

	t.Run("backfills_in_window_position_anchor_with_zero_at", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		w.need.Days = 30
		e := fixedCutoffAssets{Assets: ht.e, base: base}
		recentMsg := history.SourceMessage{ID: "g-100", Position: "100", At: recentAt}
		cache := historyAnchorsCache{Source: testSource, Done: true, Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: "100", Mine: true, Message: &recentMsg},
		}}
		st.Positions.Anchors = []history.PositionAnchor{{Pos: 100, Mine: true}}
		changed, nonNumeric, err := cache.syncPositions(e, w, st, nil)
		if err != nil || nonNumeric {
			t.Fatalf("syncPositions changed=%v nonNumeric=%v err=%v", changed, nonNumeric, err)
		}
		if !changed {
			t.Fatalf("expected changed=true after backfilling anchor time")
		}
		if len(st.Positions.Anchors) != 1 || !st.Positions.Anchors[0].At.Equal(recentAt) {
			t.Fatalf("in-window anchor not backfilled: %+v", st.Positions.Anchors)
		}
	})

	t.Run("backfills_in_window_cache_hit_with_zero_at", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		w.need.Days = 30
		e := fixedCutoffAssets{Assets: ht.e, base: base}
		recentMsg := history.SourceMessage{ID: "g-100", Position: "100", At: recentAt}
		cache := historyAnchorsCache{Source: testSource, Done: true, Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: "100", Mine: true, Message: &recentMsg},
		}}
		st.Positions = nil
		changed, nonNumeric, err := cache.syncPositions(e, w, st, nil)
		if err != nil || nonNumeric {
			t.Fatalf("syncPositions changed=%v nonNumeric=%v err=%v", changed, nonNumeric, err)
		}
		if !changed {
			t.Fatalf("expected changed=true when adding cache hit")
		}
		if st.Positions == nil || len(st.Positions.Anchors) != 1 || !st.Positions.Anchors[0].At.Equal(recentAt) {
			t.Fatalf("in-window cache hit not backfilled: %+v", st.Positions)
		}
	})

	t.Run("keeps_untimed_position_anchor", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		w.need.Days = 30
		e := fixedCutoffAssets{Assets: ht.e, base: base}
		cache := historyAnchorsCache{Source: testSource}
		st.Positions.Anchors = []history.PositionAnchor{{Pos: 100, Mine: true}}
		changed, nonNumeric, err := cache.syncPositions(e, w, st, nil)
		if err != nil || nonNumeric {
			t.Fatalf("syncPositions changed=%v nonNumeric=%v err=%v", changed, nonNumeric, err)
		}
		if changed {
			t.Fatalf("untimed anchor changed state unexpectedly")
		}
		if len(st.Positions.Anchors) != 1 || !st.Positions.Anchors[0].At.IsZero() {
			t.Fatalf("untimed anchor was altered: %+v", st.Positions.Anchors)
		}
	})

	t.Run("keeps_untimed_cache_anchor", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		w.need.Days = 30
		e := fixedCutoffAssets{Assets: ht.e, base: base}
		cache := historyAnchorsCache{Source: testSource, Done: true, Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: "100", Mine: true},
		}}
		st.Positions = nil
		changed, nonNumeric, err := cache.syncPositions(e, w, st, nil)
		if err != nil || nonNumeric {
			t.Fatalf("syncPositions changed=%v nonNumeric=%v err=%v", changed, nonNumeric, err)
		}
		if !changed || st.Positions == nil || len(st.Positions.Anchors) != 1 || !st.Positions.Anchors[0].At.IsZero() {
			t.Fatalf("untimed cache anchor was not kept as untimed: changed=%v ps=%+v", changed, st.Positions)
		}
	})

	t.Run("prunes_expired_reacted_anchor_when_mentions_disabled", func(t *testing.T) {
		ht, w, st := proofFixture(t)
		w.need.Days = 30
		w.need.Mentions = false
		e := fixedCutoffAssets{Assets: ht.e, base: base}
		oldMsg := history.SourceMessage{ID: "g-100", Position: "100", At: oldAt,
			Reactions: []history.SourceReaction{{Key: "ok", Mine: true}}}
		cache := historyAnchorsCache{Source: testSource, Done: true, Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: "100", Mention: true, Message: &oldMsg},
		}}
		st.Positions.Anchors = []history.PositionAnchor{{Pos: 100}}
		changed, nonNumeric, err := cache.syncPositions(e, w, st, nil)
		if err != nil || nonNumeric {
			t.Fatalf("syncPositions changed=%v nonNumeric=%v err=%v", changed, nonNumeric, err)
		}
		if !changed || len(st.Positions.Anchors) != 0 {
			t.Fatalf("expired reacted anchor survived: changed=%v anchors=%+v", changed, st.Positions.Anchors)
		}
	})
}

func TestHistoryNarrowingPrunesZeroAtAnchorsFromCachedMessageTime(t *testing.T) {
	const n = 200
	now := time.Now().UTC().Truncate(24 * time.Hour)
	msgs := historyConv("g", n, now.AddDate(0, 0, -400), 48*time.Hour, 20, 195)
	src := positionalSource("g", msgs, 20, 195)
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)

	widePlan := Need(ht.e.Selection(), testSource, planChat{ID: "g", Kind: "group", FiledAs: testSource})
	st := history.HistoryState{
		Source: testSource, Connector: testSource, SourceID: "g",
		Mode: history.HistoryAnchorMode, State: history.HistoryRunning,
		Plan: &widePlan,
		Positions: &history.PositionState{
			Anchors: []history.PositionAnchor{
				{Pos: 20, Mine: true},
				{Pos: 195, Mine: true},
			},
			Probed: true,
		},
	}
	if err := ht.e.PutHistoryState(archiveID(testSource, "g"), st); err != nil {
		t.Fatal(err)
	}
	cut := ht.e.CutoffFor(30)
	oldMsg, recentMsg := msgs[20], msgs[195]
	cache := &historyAnchorsCache{
		Source: testSource,
		Since:  cut,
		Done:   true,
		Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: "20", Mine: true, Message: &oldMsg},
			{Chat: "g", Position: "195", Mine: true, Message: &recentMsg},
		},
		Years: historyYears(ht.clock.Now(), cut, time.UTC),
	}
	for i := range cache.Years {
		cache.Years[i].Done = true
		cache.Years[i].Hits = 1
		cache.Years[i].Periods = nil
	}
	saveAnchorJournalTestCache(t, ht.data, cache, 0)

	ht.selection(func(s *testSelection) {
		s.History[testSource] = testHistorySelection{BackDays: intPtr(30)}
	})
	ht.run()

	got := ht.state("g")
	if got.Positions == nil {
		t.Fatalf("positions missing: %+v", got)
	}
	if len(got.Positions.Anchors) != 1 || got.Positions.Anchors[0].Pos != 195 {
		t.Fatalf("anchors = %+v, want only position 195", got.Positions.Anchors)
	}
	if !got.Positions.Anchors[0].At.Equal(recentMsg.At) {
		t.Fatalf("position 195 At = %v, want backfilled %v", got.Positions.Anchors[0].At, recentMsg.At)
	}
	for _, q := range src.queries {
		for _, raw := range []string{q.Around, q.Before, q.After} {
			if raw == "" {
				continue
			}
			p, err := strconv.ParseInt(raw, 10, 64)
			if err == nil && p <= 70 {
				t.Fatalf("expired history query issued after Days narrowing: %+v", q)
			}
		}
	}
}

type anchorCutoffSpec struct {
	pos          int64
	hasPS        bool
	psAt         time.Time
	psMine       bool
	hasCache     bool
	cacheAt      time.Time
	hasMsg       bool
	msgAt        time.Time
	cacheMine    bool
	cacheMention bool
}

func (s anchorCutoffSpec) cacheTime() time.Time {
	if !s.hasCache {
		return time.Time{}
	}
	if !s.cacheAt.IsZero() {
		return s.cacheAt
	}
	if s.hasMsg {
		return s.msgAt
	}
	return time.Time{}
}

func (s anchorCutoffSpec) cacheAnchor(chat string) history.HistoryAnchor {
	pos := strconv.FormatInt(s.pos, 10)
	a := history.HistoryAnchor{Chat: chat, Position: pos, At: s.cacheAt, Mine: s.cacheMine, Mention: s.cacheMention}
	if s.hasMsg {
		a.Message = &history.SourceMessage{ID: fmt.Sprintf("%s-%s", chat, pos), Position: pos, At: s.msgAt}
	}
	return a
}

type anchorCutoffExpect struct {
	at   time.Time
	mine bool
}

func anchorCutoffOracle(cur []history.PositionAnchor, specs []anchorCutoffSpec, cut time.Time) map[int64]anchorCutoffExpect {
	cacheByPos := map[int64]anchorCutoffSpec{}
	for _, s := range specs {
		if s.hasCache {
			cacheByPos[s.pos] = s
		}
	}
	out := map[int64]anchorCutoffExpect{}
	for _, a := range cur {
		at := a.At
		if at.IsZero() {
			if s, ok := cacheByPos[a.Pos]; ok {
				at = s.cacheTime()
			}
		}
		if !at.IsZero() && at.Before(cut) {
			continue
		}
		out[a.Pos] = anchorCutoffExpect{at: at, mine: a.Mine}
	}
	for _, s := range specs {
		if !s.hasCache {
			continue
		}
		ct := s.cacheTime()
		if !ct.IsZero() && ct.Before(cut) {
			continue
		}
		hitMine := s.cacheMine || !s.cacheMention
		if prev, ok := out[s.pos]; ok {
			prev.mine = prev.mine || hitMine
			if prev.at.IsZero() && !ct.IsZero() {
				prev.at = ct
			}
			out[s.pos] = prev
			continue
		}
		out[s.pos] = anchorCutoffExpect{at: ct, mine: hitMine}
	}
	return out
}

func anchorCutoffFingerprint(t *testing.T, st *history.HistoryState) string {
	t.Helper()
	raw, err := json.Marshal(st.Positions)
	if err != nil {
		t.Fatal(err)
	}
	kind := "set"
	if st.Positions == nil {
		kind = "nil"
	}
	return st.State + "|" + kind + "|" + string(raw)
}

func assertAnchorCutoffState(t *testing.T, seed uint64, phase string, got []history.PositionAnchor, specs []anchorCutoffSpec, want map[int64]anchorCutoffExpect, cut time.Time) {
	t.Helper()
	cacheTimeByPos := map[int64]time.Time{}
	for _, s := range specs {
		if s.hasCache {
			cacheTimeByPos[s.pos] = s.cacheTime()
		}
	}
	if len(got) != len(want) {
		t.Fatalf("seed=%d %s anchors=%+v want=%+v", seed, phase, got, want)
	}
	seen := map[int64]bool{}
	for _, a := range got {
		if seen[a.Pos] {
			t.Fatalf("seed=%d %s duplicate position %d", seed, phase, a.Pos)
		}
		seen[a.Pos] = true
		expected, ok := want[a.Pos]
		if !ok {
			t.Fatalf("seed=%d %s unexpected anchor %+v (cut=%v)", seed, phase, a, cut)
		}
		if !a.At.Equal(expected.at) {
			t.Fatalf("seed=%d %s pos=%d At=%v want %v", seed, phase, a.Pos, a.At, expected.at)
		}
		if a.Mine != expected.mine {
			t.Fatalf("seed=%d %s pos=%d Mine=%v want %v", seed, phase, a.Pos, a.Mine, expected.mine)
		}
		effective := a.At
		if effective.IsZero() {
			effective = cacheTimeByPos[a.Pos]
		}
		if !effective.IsZero() && effective.Before(cut) {
			t.Fatalf("seed=%d %s expired anchor survived: %+v cut=%v", seed, phase, a, cut)
		}
		if a.At.IsZero() && !cacheTimeByPos[a.Pos].IsZero() {
			t.Fatalf("seed=%d %s cache-backed anchor not backfilled: %+v", seed, phase, a)
		}
	}
	for pos := range want {
		if !seen[pos] {
			t.Fatalf("seed=%d %s missing expected anchor pos=%d", seed, phase, pos)
		}
	}
}

func syncAnchorCutoffPhase(t *testing.T, seed uint64, phase string, e Assets, w historyWork, st *history.HistoryState, cache *historyAnchorsCache, specs []anchorCutoffSpec, days int) (changed, idempotent bool) {
	t.Helper()
	w.need.Days = days
	cut := e.CutoffFor(days)
	before := anchorCutoffFingerprint(t, st)
	want := anchorCutoffOracle(slices.Clone(st.Positions.Anchors), specs, cut)
	changed, nonNumeric, err := cache.syncPositions(e, w, st, nil)
	if err != nil || nonNumeric {
		t.Fatalf("seed=%d %s syncPositions changed=%v nonNumeric=%v err=%v", seed, phase, changed, nonNumeric, err)
	}
	if st.Positions == nil {
		t.Fatalf("seed=%d %s positions are nil", seed, phase)
	}
	after := anchorCutoffFingerprint(t, st)
	if changed != (before != after) {
		t.Fatalf("seed=%d %s changed=%v but stateDiff=%v", seed, phase, changed, before != after)
	}
	assertAnchorCutoffState(t, seed, phase, st.Positions.Anchors, specs, want, cut)
	idemBefore := anchorCutoffFingerprint(t, st)
	ch2, nn2, err := cache.syncPositions(e, w, st, nil)
	if err != nil || nn2 || ch2 {
		t.Fatalf("seed=%d %s second syncPositions changed=%v nonNumeric=%v err=%v", seed, phase, ch2, nn2, err)
	}
	if anchorCutoffFingerprint(t, st) != idemBefore {
		t.Fatalf("seed=%d %s state changed on idempotent sync", seed, phase)
	}
	return changed, true
}

func TestAnchorCutoffZeroAtPruningProperty(t *testing.T) {
	const numSeeds = 48
	var cov struct {
		seeds                        int
		prunedExpiredPositionAnchors int
		prunedExpiredCacheHits       int
		prunedOnNarrow               int
		backfilledPositionAnchors    int
		backfilledCacheHits          int
		keptUntimedAnchors           int
		keptUntimedCacheHits         int
		changedReported              int
		idempotent                   int
		daysNarrowed                 int
		daysWidened                  int
		reAddedOnWiden               int
		randomSpecs                  int
	}

	ht, baseW, _ := proofFixture(t)
	base := time.Now().UTC().Truncate(24 * time.Hour)
	e := fixedCutoffAssets{Assets: ht.e, base: base}

	for seed := uint64(1); seed <= numSeeds; seed++ {
		cov.seeds++
		rng := mrand.New(mrand.NewPCG(seed, seed*0x9e3779b97f4a7c15+31))
		wideDays := 30 + rng.IntN(60)
		narrowDays := 1 + rng.IntN(wideDays-1)
		wideCut := e.CutoffFor(wideDays)
		narrowCut := e.CutoffFor(narrowDays)
		between := wideCut.Add(12 * time.Hour)
		oldAt := wideCut.Add(-24 * time.Hour)
		recentAt := narrowCut.Add(24 * time.Hour)
		if !between.Before(narrowCut) {
			t.Fatalf("seed=%d invalid between time %v cut %v", seed, between, narrowCut)
		}

		used := map[int64]bool{}
		nextPos := func() int64 {
			for {
				p := int64(rng.IntN(1000))
				if !used[p] {
					used[p] = true
					return p
				}
			}
		}
		var specs []anchorCutoffSpec
		// Guaranteed P1 case: zero PositionAnchor.At, cached Message.At before the wide cutoff.
		p := nextPos()
		specs = append(specs, anchorCutoffSpec{pos: p, hasPS: true, psMine: true, hasCache: true, hasMsg: true, msgAt: oldAt, cacheMine: true})
		// Guaranteed expired cache-only hit with zero HistoryAnchor.At.
		p = nextPos()
		specs = append(specs, anchorCutoffSpec{pos: p, hasCache: true, hasMsg: true, msgAt: oldAt, cacheMine: true})
		// Between wide and narrow cutoffs: kept after widening, pruned on narrowing, re-added on widening.
		p = nextPos()
		specs = append(specs, anchorCutoffSpec{pos: p, hasPS: true, psMine: true, hasCache: true, hasMsg: true, msgAt: between, cacheMine: true})
		p = nextPos()
		specs = append(specs, anchorCutoffSpec{pos: p, hasCache: true, hasMsg: true, msgAt: between, cacheMine: true})
		// In-window zero-At anchors that must be backfilled and kept.
		p = nextPos()
		specs = append(specs, anchorCutoffSpec{pos: p, hasPS: true, psMine: true, hasCache: true, hasMsg: true, msgAt: recentAt, cacheMine: true})
		p = nextPos()
		specs = append(specs, anchorCutoffSpec{pos: p, hasCache: true, hasMsg: true, msgAt: recentAt, cacheMine: true})
		// Truly untimed anchors keep the existing contract.
		p = nextPos()
		specs = append(specs, anchorCutoffSpec{pos: p, hasPS: true, psMine: true})
		p = nextPos()
		specs = append(specs, anchorCutoffSpec{pos: p, hasCache: true, cacheMine: true})

		extra := 2 + rng.IntN(6)
		for i := 0; i < extra; i++ {
			p = nextPos()
			s := anchorCutoffSpec{pos: p}
			s.hasPS = rng.IntN(2) == 0
			s.psMine = rng.IntN(2) == 0
			if s.hasPS {
				switch rng.IntN(4) {
				case 0:
				case 1:
					s.psAt = oldAt
				case 2:
					s.psAt = between
				case 3:
					s.psAt = recentAt
				}
			}
			s.hasCache = rng.IntN(2) == 0
			s.cacheMine = rng.IntN(2) == 0
			s.cacheMention = rng.IntN(2) == 0
			if s.hasCache {
				switch rng.IntN(3) {
				case 0:
				case 1, 2:
					s.cacheAt = []time.Time{oldAt, between, recentAt}[rng.IntN(3)]
				}
				s.hasMsg = rng.IntN(2) == 0
				if s.hasMsg {
					switch rng.IntN(4) {
					case 0:
					case 1:
						s.msgAt = oldAt
					case 2:
						s.msgAt = between
					case 3:
						s.msgAt = recentAt
					}
				}
			}
			specs = append(specs, s)
			cov.randomSpecs++
		}

		var ps []history.PositionAnchor
		var cacheAnchors []history.HistoryAnchor
		for _, s := range specs {
			if s.hasPS {
				ps = append(ps, history.PositionAnchor{Pos: s.pos, At: s.psAt, Mine: s.psMine})
			}
			if s.hasCache {
				cacheAnchors = append(cacheAnchors, s.cacheAnchor("g"))
			}
		}
		cache := &historyAnchorsCache{Source: testSource, Done: seed%2 == 0, Anchors: cacheAnchors}
		w := baseW
		w.need.Days = wideDays
		w.need.Mine = true
		w.need.Mentions = true
		w.need.IgnoreBotSenders = false
		st := &history.HistoryState{Source: testSource, State: history.HistoryRunning, Mode: history.HistoryAnchorMode,
			Positions: &history.PositionState{Anchors: ps}}

		changed, idem := syncAnchorCutoffPhase(t, seed, "wide-1", e, w, st, cache, specs, wideDays)
		if changed {
			cov.changedReported++
		}
		if idem {
			cov.idempotent++
		}
		wideByPos := map[int64]history.PositionAnchor{}
		for _, a := range st.Positions.Anchors {
			wideByPos[a.Pos] = a
		}
		for _, s := range specs {
			ct := s.cacheTime()
			if s.hasPS && s.psAt.IsZero() && s.hasCache && !ct.IsZero() {
				if ct.Before(wideCut) {
					if _, ok := wideByPos[s.pos]; ok {
						t.Fatalf("seed=%d expired position anchor pos=%d survived wide sync", seed, s.pos)
					}
					cov.prunedExpiredPositionAnchors++
				} else if a, ok := wideByPos[s.pos]; ok && a.At.Equal(ct) {
					cov.backfilledPositionAnchors++
				}
			}
			if !s.hasPS && s.hasCache && !ct.IsZero() {
				if ct.Before(wideCut) {
					if _, ok := wideByPos[s.pos]; ok {
						t.Fatalf("seed=%d expired cache hit pos=%d was added", seed, s.pos)
					}
					cov.prunedExpiredCacheHits++
				} else if a, ok := wideByPos[s.pos]; ok && a.At.Equal(ct) {
					cov.backfilledCacheHits++
				}
			}
			if s.hasPS && s.psAt.IsZero() && (!s.hasCache || ct.IsZero()) {
				if a, ok := wideByPos[s.pos]; ok && a.At.IsZero() {
					cov.keptUntimedAnchors++
				}
			}
			if !s.hasPS && s.hasCache && ct.IsZero() {
				if a, ok := wideByPos[s.pos]; ok && a.At.IsZero() {
					cov.keptUntimedCacheHits++
				}
			}
		}

		// Narrow Days: anchors between wideCut and narrowCut must be pruned.
		prunable := 0
		for _, a := range st.Positions.Anchors {
			at := a.At
			if at.IsZero() {
				for _, s := range specs {
					if s.hasCache && s.pos == a.Pos {
						at = s.cacheTime()
						break
					}
				}
			}
			if !at.IsZero() && at.Before(narrowCut) {
				prunable++
			}
		}
		changed, idem = syncAnchorCutoffPhase(t, seed, "narrow", e, w, st, cache, specs, narrowDays)
		if changed {
			cov.changedReported++
		}
		if idem {
			cov.idempotent++
		}
		cov.daysNarrowed++
		if prunable > 0 {
			cov.prunedOnNarrow += prunable
		}

		// Widen back: cached in-window anchors must be re-added from the cache.
		changed, idem = syncAnchorCutoffPhase(t, seed, "wide-2", e, w, st, cache, specs, wideDays)
		if changed {
			cov.changedReported++
		}
		if idem {
			cov.idempotent++
		}
		cov.daysWidened++
		finalByPos := map[int64]history.PositionAnchor{}
		for _, a := range st.Positions.Anchors {
			finalByPos[a.Pos] = a
		}
		for _, s := range specs {
			if !s.hasCache {
				continue
			}
			ct := s.cacheTime()
			if ct.IsZero() || ct.Before(wideCut) || !ct.Before(narrowCut) {
				continue
			}
			if a, ok := finalByPos[s.pos]; ok && a.At.Equal(ct) {
				cov.reAddedOnWiden++
			}
		}
	}

	checks := []struct {
		name  string
		count int
		min   int
	}{
		{"seeds", cov.seeds, numSeeds},
		{"prunedExpiredPositionAnchors", cov.prunedExpiredPositionAnchors, numSeeds},
		{"prunedExpiredCacheHits", cov.prunedExpiredCacheHits, numSeeds},
		{"prunedOnNarrow", cov.prunedOnNarrow, numSeeds * 2},
		{"backfilledPositionAnchors", cov.backfilledPositionAnchors, numSeeds},
		{"backfilledCacheHits", cov.backfilledCacheHits, numSeeds},
		{"keptUntimedAnchors", cov.keptUntimedAnchors, numSeeds},
		{"keptUntimedCacheHits", cov.keptUntimedCacheHits, numSeeds},
		{"changedReported", cov.changedReported, numSeeds},
		{"idempotent", cov.idempotent, numSeeds * 3},
		{"daysNarrowed", cov.daysNarrowed, numSeeds},
		{"daysWidened", cov.daysWidened, numSeeds},
		{"reAddedOnWiden", cov.reAddedOnWiden, numSeeds * 2},
		{"randomSpecs", cov.randomSpecs, numSeeds * 2},
	}
	for _, c := range checks {
		if c.count < c.min {
			t.Fatalf("anchor cutoff property anti-vacuity failure: %s hit %d times, want >= %d (full=%+v)",
				c.name, c.count, c.min, cov)
		}
	}
}
