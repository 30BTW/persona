package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func proofFixture(t *testing.T) (*historyTest, historyWork, *history.HistoryState) {
	t.Helper()
	msgs := historyConv("g", 200, recentStart(200, time.Hour), time.Hour, 100)
	src := positionalSource("g", msgs, 100)
	ht := newHistoryTest(t, src)
	plan := ht.plan(true, nil)
	sel := ht.e.Selection()
	chat := *chatOf(plan, "g")
	w := historyWork{chat: chat, id: archiveID(testSource, "g"), need: sel.Need(testSource, chat)}
	ht.d.source, ht.d.info = testSource, src.info
	ht.d.remotePacer = newHistoryPacer(PaceFor(ht.cfg.Sources[0]), ht.d.rng, time.UTC, ht.clock.Now(), time.Time{})
	st := &history.HistoryState{Source: testSource, State: history.HistoryRunning, Mode: history.HistoryAnchorMode, Plan: &w.need,
		Positions: &history.PositionState{Anchors: []history.PositionAnchor{{Pos: 100, Mine: true, At: msgs[100].At}}}}
	return ht, w, st
}

func proofBound(n int64) *int64 { return &n }

func TestHistoryAroundProof(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lo, hi *int64
		want   [][2]int64
	}{
		{"narrow", proofBound(93), proofBound(107), [][2]int64{{93, 107}}},
		{"clip_left", proofBound(0), proofBound(102), [][2]int64{{50, 102}}},
		{"clip_right", proofBound(99), proofBound(999), [][2]int64{{99, 150}}},
		{"singleton", proofBound(100), proofBound(100), [][2]int64{{100, 100}}},
		{"missing", nil, nil, nil},
		{"missing_low", nil, proofBound(101), nil},
		{"missing_high", proofBound(90), nil, nil},
		{"inverted", proofBound(110), proofBound(90), nil},
		{"negative", proofBound(-1), proofBound(150), nil},
		{"misses_anchor", proofBound(50), proofBound(99), nil},
		{"outside", proofBound(200), proofBound(201), nil},
		{"legacy_empty", nil, nil, nil},
		{"cursors_only", nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Around != "100" {
					t.Fatalf("query %+v", q)
				}
				page := history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenLo: tc.lo, ProvenHi: tc.hi}
				if tc.name == "legacy_empty" {
					page = history.HistoryPage{}
				}
				if tc.name == "cursors_only" {
					page = history.HistoryPage{Older: "80", Newer: "120", More: true}
				}
				return page, nil, true
			}
			_, err := ht.d.stepPositionalMode(context.Background(), ht.e, w, st, false)
			if err != nil {
				t.Fatal(err)
			}
			got := ht.state("g")
			if got.Finished() || !slices.Equal(got.Positions.Have, tc.want) || got.Positions.WindowsDone || got.Written != 0 {
				t.Fatalf("state %+v, positions %+v", got, got.Positions)
			}
			if tc.want == nil && (got.State != history.HistoryDeferred || got.DeferredReason != "history_around_incomplete") || tc.want != nil && got.State != history.HistoryRunning {
				t.Fatalf("state %+v", got)
			}
		})
	}
}

func TestHistoryAroundProofRequiresNewCoverage(t *testing.T) {
	page := history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenLo: proofBound(0), ProvenHi: proofBound(0)}
	q := history.HistoryQuery{Around: "0"}
	if lo, hi, ok := provedAround(page, q, nil, 0, 20); !ok || lo != 0 || hi != 0 {
		t.Fatal("position zero is valid")
	}
	if _, _, ok := provedAround(page, q, [][2]int64{{0, 0}}, 0, 20); ok {
		t.Fatal("accepted duplicate proof")
	}
	page.Messages = []history.SourceMessage{{ID: "unexpected"}}
	if _, _, ok := provedAround(page, q, nil, 0, 20); ok {
		t.Fatal("a nonempty page cannot certify a deleted interval")
	}
}

func TestHistoryDirectionalEmptyCoverage(t *testing.T) {
	for _, after := range []bool{false, true} {
		ht, w, st := proofFixture(t)
		st.Positions.Have = [][2]int64{{100, 100}}
		want := [][2]int64{{100, 120}}
		if !after {
			st.Positions.Have = [][2]int64{{100, 150}}
			want = [][2]int64{{80, 150}}
		}
		ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
			page := history.HistoryPage{Deferred: true, DeferredReason: "history_cursor_unknown"}
			if after && q.After == "100" {
				page.Newer = "120"
			} else if !after && q.Before == "100" {
				page.More, page.Older = true, "80"
			} else {
				t.Fatalf("query %+v", q)
			}
			return page, nil, true
		}
		done, err := ht.d.stepPositionalMode(context.Background(), ht.e, w, st, false)
		if err != nil || done || !slices.Equal(st.Positions.Have, want) {
			t.Fatalf("coverage %v, done %v: %v", st.Positions.Have, done, err)
		}
	}
}

func TestHistoryVisibilityExclusionAtEveryAnchorStep(t *testing.T) {
	for _, phase := range []string{"around", "finish", "probe", "fallback"} {
		t.Run(phase, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			ctx := context.Background()
			// Seed an existing archive. Neither an omission line nor a deletion is allowed.
			if _, err := ht.e.WriteHistory(ctx, ht.d.read(w), ht.src.convs["g"][100:101], history.KBHistoryWindow{}); err != nil {
				t.Fatal(err)
			}
			before := ht.text("g")
			if before == "" {
				t.Fatal("missing existing archive")
			}
			ps := st.Positions
			switch phase {
			case "finish":
				ps.Have = [][2]int64{{50, 150}}
			case "probe":
				ps.WindowsDone = true
				ps.Fallback = []int{ht.clock.Now().Year()}
			case "fallback":
				ps.WindowsDone = true
				ps.Year = ht.clock.Now().Year()
				st.Cursor = "75"
				st.Filter = &history.AnchorFilterState{Ring: []history.SourceMessage{{Text: "buffered"}}}
			}
			oldHave := slices.Clone(ps.Have)
			ht.src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
				return history.HistoryPage{Deferred: true, DeferredReason: "visibility_excluded"}, nil, true
			}
			_, err := ht.d.stepPositionalMode(ctx, ht.e, w, st, false)
			if err != nil || ht.src.pages != 1 || st.State != history.HistoryDeferred || st.Finished() || !slices.Equal(oldHave, ps.Have) || ht.text("g") != before {
				t.Fatalf("state %+v, calls %v: %v", st, ht.src.calls, err)
			}
		})
	}
}

func TestHistoryVisibilityRequeueRechecks(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"manual", "fill"} {
		t.Run(mode, func(t *testing.T) {
			ht, _, _ := proofFixture(t)
			ht.src.info.HistoryFill = "local"
			ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if n == 1 {
					return history.HistoryPage{Deferred: true, DeferredReason: "visibility_excluded", Unreadable: true, Retry: true, More: true, Older: "1"}, nil, true
				}
				if q.Around != "" || q.Before != "" || q.After != "" {
					t.Fatalf("used an unverified position: %+v", q)
				}
				return history.HistoryPage{Unreadable: true}, nil, true
			}
			ht.run()
			ht.run()
			if ht.src.pages != 1 || ht.state("g").State != history.HistoryDeferred || ht.text("g") != "" {
				t.Fatal("exclusion did not hold")
			}
			if mode == "fill" {
				ht.src.info.HistoryFill = "ephemeral"
			} else {
				plan, _, err := ht.e.LoadPlan(testSource)
				if err != nil {
					t.Fatal(err)
				}
				sel := ht.e.Selection()
				if n, err := releaseDeferredChats(t.Context(), ht.e, testSource, plan, sel, ht.clock.Now(), nil); err != nil || len(n) != 1 {
					t.Fatalf("requeued %v: %v", n, err)
				}
			}
			ht.run()
			if ht.src.pages != 2 || ht.text("g") != "" || ht.state("g").State != history.HistoryUnreadable {
				t.Fatalf("requeue leaked or skipped a check: %+v", ht.state("g"))
			}
		})
	}
}

func TestHistoryUnreadableRequiresFreshSearchHit(t *testing.T) {
	t.Parallel()
	ht, _, _ := proofFixture(t)
	delete(ht.src.convs, "g")
	checked := false
	ht.src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		if q.Chat == "" {
			return history.HistoryAnchors{}, nil, false
		}
		if q.Chat != "g" {
			t.Fatalf("scope %+v", q)
		}
		checked = true
		return history.HistoryAnchors{}, nil, true
	}
	ht.run()
	if !checked || ht.state("g").State != history.HistoryUnreadable || ht.text("g") != "" {
		t.Fatal("cached result was trusted")
	}
}

func TestHistoryDeferredRetryCannotFlushCachedHits(t *testing.T) {
	t.Parallel()
	ht, _, _ := proofFixture(t)
	ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if n == 1 {
			return retryPage(2), nil, true
		}
		if q != ht.src.queries[0] {
			t.Fatal("changed retry query")
		}
		return history.HistoryPage{Unreadable: true}, nil, true
	}
	ht.run()
	if ht.src.pages != 2 || ht.text("g") != "" || ht.state("g").State != history.HistoryUnreadable {
		t.Fatal("cached search hit escaped on retry")
	}
}

func TestHistoryReleaseOnlyInvalidatesExcludedCheckpoint(t *testing.T) {
	for _, reason := range []string{"local_gap", "stalled:incomplete", "visibility_excluded"} {
		t.Run(reason, func(t *testing.T) {
			filter := &history.AnchorFilterState{Ring: []history.SourceMessage{{Text: "buffered"}}}
			positions := &history.PositionState{Have: [][2]int64{{45, 59}}}
			st := history.HistoryState{State: history.HistoryDeferred, DeferredReason: reason, Cursor: "45", Filter: filter, Positions: positions}
			releaseDeferred(&st)
			if st.State != history.HistoryRunning || st.DeferredReason != "" {
				t.Fatalf("release failed: %+v", st)
			}
			if reason == "visibility_excluded" {
				if st.Cursor != "" || st.Positions != nil || st.Filter == nil || len(st.Filter.Ring) != 0 {
					t.Fatal("excluded checkpoint survived release")
				}
			} else if st.Cursor != "45" || st.Positions != positions || st.Filter != filter || len(st.Filter.Ring) != 1 || st.Filter.Ring[0].Text != "buffered" {
				t.Fatal("ordinary deferral lost its checkpoint")
			}
		})
	}
}

func TestHistoryLocalGapRechecksBeforeFilterFlush(t *testing.T) {
	for _, state := range []string{history.HistoryDeferred, history.HistoryUnreadable} {
		t.Run(state, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			buffered := ht.src.convs["g"][101]
			buffered.Mentioned = true
			st.Cursor, st.State, st.DeferredReason, st.Deferred = "101", history.HistoryDeferred, "local_gap", 1
			st.Filter = &history.AnchorFilterState{Ring: []history.SourceMessage{buffered}}
			st.Positions = nil
			releaseDeferred(st)
			ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Before != "101" {
					t.Fatalf("lost resume cursor: %+v", q)
				}
				if state == history.HistoryDeferred {
					return history.HistoryPage{Deferred: true, DeferredReason: "visibility_excluded"}, nil, true
				}
				return history.HistoryPage{Unreadable: true}, nil, true
			}
			if _, err := ht.d.stepBackwards(context.Background(), ht.e, w, st); err != nil {
				t.Fatal(err)
			}
			saved := ht.state("g")
			if saved.State != state || saved.Cursor != "101" || saved.Filter == nil || len(saved.Filter.Ring) != 1 ||
				saved.Filter.Ring[0].ID != buffered.ID || saved.Written != 0 || ht.text("g") != "" {
				t.Fatalf("denied page consumed buffered context: %+v", saved)
			}
			if state == history.HistoryDeferred && saved.DeferredReason != "visibility_excluded" {
				t.Fatal("lost visibility exclusion")
			}
		})
	}
}

func TestHistoryDirectionalNonemptyCoverage(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after string
		pos           int
		want          [2]int64
	}{
		{"before_skips_gap", "100", "", 40, [2]int64{50, 150}},
		{"before_inside", "100", "", 80, [2]int64{80, 150}},
		{"before_at_cursor", "100", "", 100, [2]int64{100, 150}},
		{"after_skips_gap", "", "100", 160, [2]int64{100, 150}},
		{"after_inside", "", "100", 120, [2]int64{100, 120}},
		{"after_at_cursor", "", "100", 100, [2]int64{100, 100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			st.Positions.Have = [][2]int64{{100, 150}}
			if tc.after != "" {
				st.Positions.Have = [][2]int64{{100, 100}}
			}
			ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Before != tc.before || q.After != tc.after {
					t.Fatalf("query %+v", q)
				}
				page := history.HistoryPage{Messages: ht.src.convs["g"][tc.pos : tc.pos+1]}
				if tc.pos != 100 {
					page.More, page.Older, page.Newer = true, "1", "199"
				}
				return page, nil, true
			}
			_, err := ht.d.stepPositionalMode(context.Background(), ht.e, w, st, false)
			if err != nil || !slices.Equal(st.Positions.Have, [][2]int64{tc.want}) {
				t.Fatalf("coverage %v, want %v: %v", st.Positions.Have, tc.want, err)
			}
		})
	}
}

func TestHistoryNonemptyAroundProof(t *testing.T) {
	for _, tc := range []struct {
		name   string
		span   int
		lo, hi int64
		want   [][2]int64
	}{
		{"missing_mention", 0, 99, 101, [][2]int64{{100, 100}}},
		{"clip_left", 5, 90, 102, [][2]int64{{95, 102}}},
		{"clip_right", 5, 98, 110, [][2]int64{{98, 105}}},
		{"negative", 5, -1, 101, nil},
		{"misses_center", 5, 101, 105, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			st.Positions.Anchors[0].Mine = false
			ht.selection(func(s *testSelection) {
				s.Messages = *historyMessages(t, intPtr(50), intPtr(tc.span), false)
			})
			ht.plan(true, nil)
			sel := ht.e.Selection()
			w.need = sel.Need(testSource, w.chat)
			ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Around != "100" {
					t.Fatalf("query %+v", q)
				}
				return history.HistoryPage{Messages: ht.src.convs["g"][110:111],
					ProvenLo: proofBound(tc.lo), ProvenHi: proofBound(tc.hi)}, nil, true
			}
			_, err := ht.d.stepPositionalMode(context.Background(), ht.e, w, st, false)
			if err != nil || !slices.Equal(st.Positions.Have, tc.want) {
				t.Fatalf("coverage %v, want %v: %v", st.Positions.Have, tc.want, err)
			}
		})
	}
}

func TestPositionalGapLimits(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		have                  [][2]int64
		around, after, before string
		limit                 int
	}{
		{"window", nil, "100", "", "", 10},
		{"after", [][2]int64{{50, 149}}, "", "149", "", 10},
		{"before", [][2]int64{{51, 150}}, "", "", "51", 10},
		{"center", [][2]int64{{50, 99}, {101, 150}}, "100", "", "", 1},
		{"proof", [][2]int64{{50, 99}, {101, 150}}, "100", "", "", 1},
		{"unproved", [][2]int64{{50, 99}, {101, 150}}, "100", "", "", 1},
		{"visibility", [][2]int64{{50, 150}}, "100", "", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			st.Positions.Have = slices.Clone(tc.have)
			ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Limit != tc.limit || q.Around != tc.around || q.After != tc.after || q.Before != tc.before {
					t.Fatalf("unexpected query %+v", q)
				}
				switch tc.name {
				case "center":
					return history.HistoryPage{Messages: ht.src.convs["g"][100:101]}, nil, true
				case "proof":
					return history.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete",
						ProvenLo: proofBound(0), ProvenHi: proofBound(200)}, nil, true
				case "unproved", "visibility":
					return history.HistoryPage{}, nil, true
				}
				return history.HistoryPage{}, nil, false
			}
			if _, err := ht.d.stepPositionalMode(context.Background(), ht.e, w, st, false); err != nil {
				t.Fatal(err)
			}
			if ht.src.pages != 1 {
				t.Fatalf("expected one read, got %d", ht.src.pages)
			}
			switch tc.name {
			case "proof", "center":
				if st.State != history.HistoryRunning || !slices.Equal(st.Positions.Have, [][2]int64{{50, 150}}) {
					t.Fatalf("center not covered correctly: %+v, %+v", st, st.Positions)
				}
			case "unproved", "visibility":
				if st.State != history.HistoryDeferred || st.DeferredReason != "history_around_incomplete" || !slices.Equal(st.Positions.Have, tc.have) || st.Positions.WindowsDone {
					t.Fatalf("empty response changed coverage or completed the window: %+v, %+v", st, st.Positions)
				}
			}
		})
	}
}

// The server fixture with the same name checks journal parsing, eviction
// and indexed lookups. Feed those per-chat results to the original engine.
func TestHistoryAnchorsSummaryMatchesFullUnlistedAndCompletion(t *testing.T) {
	ht, w, st := proofFixture(t)
	plan := ht.plan(true, nil)
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	summary := &historyAnchorsCache{Source: testSource, Done: true, Since: since, Years: []historyAnchorYear{{Year: 2026, Since: since, Done: true}},
		chatOrder:   []string{"g", "unlisted-empty-first", "unlisted-other", "unlisted-delta"},
		chatSources: map[string]string{"g": testSource, "unlisted-empty-first": "", "unlisted-other": "other-archive", "unlisted-delta": testSource}}
	if !summary.covers(since) {
		t.Fatal("missing coverage")
	}
	gotSummaryUnlisted := summary.unlistedChats(plan)
	if len(gotSummaryUnlisted) != 3 ||
		gotSummaryUnlisted[0] != (history.HistoryChat{ID: "unlisted-empty-first", Kind: Unlisted, Source: ""}) ||
		gotSummaryUnlisted[1] != (history.HistoryChat{ID: "unlisted-other", Kind: Unlisted, Source: "other-archive"}) ||
		gotSummaryUnlisted[2] != (history.HistoryChat{ID: "unlisted-delta", Kind: Unlisted, Source: ""}) {
		t.Fatalf("unexpected unlisted chats: %+v", gotSummaryUnlisted)
	}

	m := ht.src.convs["g"][100]
	m.Mine = true
	evictYear := m.At.UTC().Year()
	evictSince := time.Date(evictYear, 1, 1, 0, 0, 0, 0, time.UTC)
	evictUntil := time.Date(evictYear, 12, 31, 23, 59, 59, 0, time.UTC)
	bounded := seedIndex(&historyAnchorsCache{
		Source: testSource,
		Since:  evictSince,
		Done:   true,
		Years: []historyAnchorYear{{
			Year: evictYear, Since: evictSince, Until: evictUntil, Done: true,
			Periods: []historyAnchorPeriod{{Since: evictSince, Until: evictUntil, Done: true, Hits: 3}},
		}},
	}, []history.HistoryAnchor{
		{Chat: "g", Position: m.Position, At: m.At, Mine: true, Message: &m},
		{Chat: "other-1", Position: "1", At: m.At, Mine: true},
		{Chat: "other-2", Position: "2", At: m.At, Mine: true},
	})
	st.Positions = nil
	changed, nonNumeric, err := bounded.syncPositions(ht.e, w, st, nil)
	if err != nil || !changed || nonNumeric || st.Positions == nil || len(st.Positions.Anchors) != 1 || st.Positions.Anchors[0].Pos != 100 {
		t.Fatalf("syncPositions on evicted cache: changed=%v nonNumeric=%v err=%v ps=%+v", changed, nonNumeric, err, st.Positions)
	}
	w.cache = bounded
	page := history.HistoryPage{Unreadable: true, CachedAnchorsAllowed: true}
	if err := ht.d.unreadableHits(context.Background(), ht.e, w, st, page); err != nil {
		t.Fatalf("unreadableHits on evicted cache: %v", err)
	}
	if err := ht.d.saveState(t.Context(), ht.e, w, st); err != nil {
		t.Fatal(err)
	}
	if got := ht.kept("g"); len(got) != 1 {
		t.Fatalf("unreadableHits kept %v on evicted cache, want 1 message", got)
	}
}
