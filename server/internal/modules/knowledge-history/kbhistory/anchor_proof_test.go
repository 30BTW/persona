package kbhistory

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func proofFixture(t *testing.T) (*historyTest, historyWork, *kbwire.HistoryState) {
	t.Helper()
	msgs := historyConv("g", 200, recentStart(200, time.Hour), time.Hour, 100)
	src := positionalSource("g", msgs, 100)
	ht := newHistoryTest(t, src)
	plan := ht.plan(true, nil)
	sel := ht.e.Selection()
	chat := *chatOf(plan, "g")
	w := historyWork{chat: chat, id: archiveID(testSource, "g"), need: Need(sel, testSource, chat)}
	ht.d.source, ht.d.info = testSource, src.info
	ht.d.remotePacer = newHistoryPacer(PaceFor(ht.cfg.Sources[0]), ht.d.rng, time.UTC, ht.clock.Now(), time.Time{})
	st := &kbwire.HistoryState{Source: testSource, State: kbwire.HistoryRunning, Mode: kbwire.HistoryAnchor, Plan: &w.need,
		Positions: &kbwire.PositionState{Anchors: []kbwire.PositionAnchor{{Pos: 100, Mine: true, At: msgs[100].At}}}}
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
			ht.src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				if q.Around != "100" {
					t.Fatalf("query %+v", q)
				}
				page := connectorwire.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenLo: tc.lo, ProvenHi: tc.hi}
				if tc.name == "legacy_empty" {
					page = connectorwire.HistoryPage{}
				}
				if tc.name == "cursors_only" {
					page = connectorwire.HistoryPage{Older: "80", Newer: "120", More: true}
				}
				return page, nil, true
			}
			_, err := ht.d.stepPositional(context.Background(), ht.e, w, st)
			if err != nil {
				t.Fatal(err)
			}
			got := ht.state("g")
			if got.Finished() || !slices.Equal(got.Positions.Have, tc.want) || got.Positions.WindowsDone || got.Written != 0 {
				t.Fatalf("state %+v, positions %+v", got, got.Positions)
			}
			if tc.want == nil && (got.State != kbwire.HistoryDeferred || got.DeferredReason != "history_around_incomplete") || tc.want != nil && got.State != kbwire.HistoryRunning {
				t.Fatalf("state %+v", got)
			}
		})
	}
}

func TestHistoryAroundProofRequiresNewCoverage(t *testing.T) {
	page := connectorwire.HistoryPage{Deferred: true, DeferredReason: "history_around_incomplete", ProvenLo: proofBound(0), ProvenHi: proofBound(0)}
	q := connectorwire.HistoryQuery{Around: "0"}
	if lo, hi, ok := provedAround(page, q, nil, 0, 20); !ok || lo != 0 || hi != 0 {
		t.Fatal("position zero is valid")
	}
	if _, _, ok := provedAround(page, q, [][2]int64{{0, 0}}, 0, 20); ok {
		t.Fatal("accepted duplicate proof")
	}
	page.Messages = []kbwire.SourceMessage{{ID: "unexpected"}}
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
		ht.src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
			page := connectorwire.HistoryPage{Deferred: true, DeferredReason: "history_cursor_unknown"}
			if after && q.After == "100" {
				page.Newer = "120"
			} else if !after && q.Before == "100" {
				page.More, page.Older = true, "80"
			} else {
				t.Fatalf("query %+v", q)
			}
			return page, nil, true
		}
		done, err := ht.d.stepPositional(context.Background(), ht.e, w, st)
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
			if _, err := ht.d.write(ctx, ht.e, w, ht.src.convs["g"][100:101], nil, nil); err != nil {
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
				st.Filter = &kbwire.AnchorFilterState{Ring: []kbwire.SourceMessage{{Text: "buffered"}}}
			}
			oldHave := slices.Clone(ps.Have)
			ht.src.hook = func(_ int, _ connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				return connectorwire.HistoryPage{Deferred: true, DeferredReason: "visibility_excluded"}, nil, true
			}
			_, err := ht.d.stepPositional(ctx, ht.e, w, st)
			if err != nil || ht.src.pages != 1 || st.State != kbwire.HistoryDeferred || st.Finished() || !slices.Equal(oldHave, ps.Have) || ht.text("g") != before {
				t.Fatalf("state %+v, calls %v: %v", st, ht.src.calls, err)
			}
		})
	}
}

func TestHistoryVisibilityRequeueRechecks(t *testing.T) {
	for _, mode := range []string{"manual", "fill"} {
		t.Run(mode, func(t *testing.T) {
			ht, _, _ := proofFixture(t)
			ht.src.info.HistoryFill = "local"
			ht.src.hook = func(n int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				if n == 1 {
					return connectorwire.HistoryPage{Deferred: true, DeferredReason: "visibility_excluded", Unreadable: true, Retry: true, More: true, Older: "1"}, nil, true
				}
				if q.Around != "" || q.Before != "" || q.After != "" {
					t.Fatalf("used an unverified position: %+v", q)
				}
				return connectorwire.HistoryPage{Unreadable: true}, nil, true
			}
			ht.run()
			ht.run()
			if ht.src.pages != 1 || ht.state("g").State != kbwire.HistoryDeferred || ht.text("g") != "" {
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
				if n, err := requeueDeferredChats(ht.e, testSource, plan, sel, ht.clock.Now()); err != nil || n != 1 {
					t.Fatalf("requeued %d: %v", n, err)
				}
			}
			ht.run()
			if ht.src.pages != 2 || ht.text("g") != "" || ht.state("g").State != kbwire.HistoryUnreadable {
				t.Fatalf("requeue leaked or skipped a check: %+v", ht.state("g"))
			}
		})
	}
}

func TestHistoryUnreadableRequiresFreshSearchHit(t *testing.T) {
	ht, _, _ := proofFixture(t)
	delete(ht.src.convs, "g")
	checked := false
	ht.src.anchorHook = func(q connectorwire.HistoryAnchorsQuery) (connectorwire.HistoryAnchors, error, bool) {
		if q.Chat == "" {
			return connectorwire.HistoryAnchors{}, nil, false
		}
		if q.Chat != "g" {
			t.Fatalf("scope %+v", q)
		}
		checked = true
		return connectorwire.HistoryAnchors{}, nil, true
	}
	ht.run()
	if !checked || ht.state("g").State != kbwire.HistoryUnreadable || ht.text("g") != "" {
		t.Fatal("cached result was trusted")
	}
}

func TestHistoryDeferredRetryCannotFlushCachedHits(t *testing.T) {
	ht, _, _ := proofFixture(t)
	ht.src.hook = func(n int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
		if n == 1 {
			return retryPage(2), nil, true
		}
		if q != ht.src.queries[0] {
			t.Fatal("changed retry query")
		}
		return connectorwire.HistoryPage{Unreadable: true}, nil, true
	}
	ht.run()
	if ht.src.pages != 2 || ht.text("g") != "" || ht.state("g").State != kbwire.HistoryUnreadable {
		t.Fatal("cached search hit escaped on retry")
	}
}

func TestHistoryReleaseOnlyInvalidatesExcludedCheckpoint(t *testing.T) {
	for _, reason := range []string{"local_gap", "stalled:incomplete", "visibility_excluded"} {
		t.Run(reason, func(t *testing.T) {
			filter := &kbwire.AnchorFilterState{Ring: []kbwire.SourceMessage{{Text: "buffered"}}}
			positions := &kbwire.PositionState{Have: [][2]int64{{45, 59}}}
			st := kbwire.HistoryState{State: kbwire.HistoryDeferred, DeferredReason: reason, Cursor: "45", Filter: filter, Positions: positions}
			releaseDeferred(&st)
			if st.State != kbwire.HistoryRunning || st.DeferredReason != "" {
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
	for _, state := range []string{kbwire.HistoryDeferred, kbwire.HistoryUnreadable} {
		t.Run(state, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			buffered := ht.src.convs["g"][101]
			buffered.Mentioned = true
			st.Cursor, st.State, st.DeferredReason, st.Deferred = "101", kbwire.HistoryDeferred, "local_gap", 1
			st.Filter = &kbwire.AnchorFilterState{Ring: []kbwire.SourceMessage{buffered}}
			st.Positions = nil
			releaseDeferred(st)
			ht.src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				if q.Before != "101" {
					t.Fatalf("lost resume cursor: %+v", q)
				}
				if state == kbwire.HistoryDeferred {
					return connectorwire.HistoryPage{Deferred: true, DeferredReason: "visibility_excluded"}, nil, true
				}
				return connectorwire.HistoryPage{Unreadable: true}, nil, true
			}
			if _, err := ht.d.stepBackwards(context.Background(), ht.e, w, st); err != nil {
				t.Fatal(err)
			}
			saved := ht.state("g")
			if saved.State != state || saved.Cursor != "101" || saved.Filter == nil || len(saved.Filter.Ring) != 1 ||
				saved.Filter.Ring[0].ID != buffered.ID || saved.Written != 0 || ht.text("g") != "" {
				t.Fatalf("denied page consumed buffered context: %+v", saved)
			}
			if state == kbwire.HistoryDeferred && saved.DeferredReason != "visibility_excluded" {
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
			ht.src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				if q.Before != tc.before || q.After != tc.after {
					t.Fatalf("query %+v", q)
				}
				page := connectorwire.HistoryPage{Messages: ht.src.convs["g"][tc.pos : tc.pos+1]}
				if tc.pos != 100 {
					page.More, page.Older, page.Newer = true, "1", "199"
				}
				return page, nil, true
			}
			_, err := ht.d.stepPositional(context.Background(), ht.e, w, st)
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
			w.need = Need(sel, testSource, w.chat)
			ht.src.hook = func(_ int, q connectorwire.HistoryQuery) (connectorwire.HistoryPage, error, bool) {
				if q.Around != "100" {
					t.Fatalf("query %+v", q)
				}
				return connectorwire.HistoryPage{Messages: ht.src.convs["g"][110:111],
					ProvenLo: proofBound(tc.lo), ProvenHi: proofBound(tc.hi)}, nil, true
			}
			_, err := ht.d.stepPositional(context.Background(), ht.e, w, st)
			if err != nil || !slices.Equal(st.Positions.Have, tc.want) {
				t.Fatalf("coverage %v, want %v: %v", st.Positions.Have, tc.want, err)
			}
		})
	}
}
