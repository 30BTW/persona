package kb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

// Replay the original cascade independently of the planner. Each stage
// exhausts the same request before the next stage can begin.
func cascadeReference(e *Engine, query string, limit int, coverage *searchCoverage) searchReport {
	ctx := context.Background()
	ws := words(query)
	report := searchReport{Query: query, Words: ws}
	req := newSearchRequest(ctx, e, "", true, nil)
	run := func(terms []string, mode, reported int, alias *aliasQuery) bool {
		var filter *searchFilter
		switch {
		case alias != nil:
			filter = e.searchFilterAnyContext(ctx, alias.terms)
		case mode == fallbackRelaxedOR:
			filter = e.searchFilterAnyContext(ctx, terms)
		default:
			filter = e.searchFilterContext(ctx, terms)
		}
		req.prepare(filter)
		s := &tieredScan{engine: e, ctx: ctx, req: req, filter: filter, ws: terms, mode: mode, alias: alias, now: e.now(), zone: e.Store.Zone(), limit: limit, entityCap: max(3, limit/8), coverage: coverage, dayRanks: req.dayRanks, folded: req.folded, recording: req.recording, gen: req.gen, buckets: make(map[bucketKey]*searchBucket)}
		for _, files := range [][]*dirEnt{req.order.days, req.order.files, req.order.moments} {
			for _, d := range files {
				if !s.eligible(d.rel) || d.day && !s.dayCanRank(d) {
					continue
				}
				path := d.fullPath(e.Store.Dir)
				if filter != nil && filter.skip(d.rel, statFile(path)) {
					continue
				}
				text, _, ok := e.searchText(path, req.gen, s.recording)
				if ok {
					s.scanText(d.rel, text, true)
				}
			}
		}
		var hits []tieredHit
		for _, b := range s.buckets {
			hits = append(hits, b.hits...)
		}
		if len(hits) == 0 {
			return false
		}
		report.Hits = selectTiered(hits, limit, true)
		report.Words, report.AliasExpanded = terms, alias != nil
		report.Fallback, report.FallbackMode = reported != fallbackNone, reported
		return true
	}
	if run(ws, fallbackNone, fallbackNone, e.aliasQueryFor(ws)) {
		return report
	}
	tokens := scriptTokens(query)
	if len(tokens) > 1 && !slices.Equal(ws, tokens) && run(tokens, fallbackNone, fallbackNone, nil) {
		return report
	}
	prox := tokens
	if len(tokens) < 2 {
		prox = cjkAnchorTerms(tokens)
		if len(prox) > 1 && run(prox, fallbackNone, fallbackProximity, nil) {
			return report
		}
	}
	if len(prox) > 1 && run(prox, fallbackProximity, fallbackProximity, nil) {
		return report
	}
	if relaxed := expandCJKTerms(tokens); len(relaxed) > 1 {
		run(relaxed, fallbackRelaxedOR, fallbackRelaxedOR, nil)
	}
	return report
}

func scanFixture(t testing.TB, n int) *Engine {
	t.Helper()
	e, dir := tierTestEngine(t)
	if err := os.Remove(filepath.Join(dir, "README.md")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	e.SetClock(func() time.Time { return time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC) })
	for i := range n {
		tierWrite(t, dir, fmt.Sprintf("chats/room-%03d/messages/2026-01-01.md", i), "cedar harbor\ncedar hill\n")
	}
	tierWrite(t, dir, "docs/early.json", `{"id":"early","title":"Amber chart","content":"reed ledger","modified_at":"2001-01-01T00:00:00Z"}`)
	tierWrite(t, dir, "chats/room-000/messages/2000-02-01.md", "orchard\nquartz\nreed\n")
	tierWrite(t, dir, "projects/field/summary.md", "cedar harbor\nmap \u6771\u4eac\n\u6d77\u5cb8 and \u8a18\u9332\n")
	tierWrite(t, dir, "moments/posts/001.md", "orchard\n")
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestSinglePassCascadeParity(t *testing.T) {
	e := scanFixture(t, 12)
	for _, indexed := range []bool{false, true} {
		if indexed {
			updateIndex(t, e)
		}
		for _, query := range []string{"cedar harbor", "map\u6771\u4eac", "\u6d77\u5cb8\u8a18\u9332", "orchard quartz", "reed missing", "absent empty", "reed ledger"} {
			for _, limit := range []int{1, 10, 50} {
				a, b := &searchCoverage{maxCount: 500, ids: []string{}}, &searchCoverage{maxCount: 500, ids: []string{}}
				want := cascadeReference(e, query, limit, a)
				got := e.searchTieredCoveredWithScrub(t.Context(), b, query, "", true, limit, nil, nil, true)
				if !reflect.DeepEqual(want, got) || a.total != b.total || !slices.Equal(a.ids, b.ids) {
					t.Fatalf("indexed=%v query=%q limit=%d\nwant %+v %+v\ngot %+v %+v", indexed, query, limit, want, a, got, b)
				}
				if query == "orchard quartz" && (!got.Fallback || len(got.Hits) == 0 || !strings.Contains(got.Hits[0].Path, "2000-02-01")) {
					t.Fatal("old evidence missing", got)
				}
			}
		}
	}
}

func checkSingleRead(t *testing.T, search func()) int {
	t.Helper()
	counts := map[string]int{}
	var mu sync.Mutex
	prior := findReadHook
	findReadHook = func(path string) { mu.Lock(); counts[path]++; mu.Unlock() }
	defer func() { findReadHook = prior }()
	search()
	for path, n := range counts {
		if n > 1 {
			t.Fatalf("read %s %d times", filepath.Base(path), n)
		}
	}
	if len(counts) == 0 {
		t.Fatal("expected a cold read")
	}
	return len(counts)
}

func TestSinglePassReads(t *testing.T) {
	e := scanFixture(t, 80)
	e.SetFindCacheLimits(1, 1)
	const query = "reed\u6771\u4eac"
	want := cascadeReference(e, query, 10, nil)
	old := e.find.reads.Load()
	reads := checkSingleRead(t, func() {
		got := e.searchTieredCoveredWithScrub(t.Context(), nil, query, "", true, 10, nil, nil, true)
		if !reflect.DeepEqual(want, got) {
			t.Fatal(got)
		}
	})
	if int64(reads)*100 > old*40 {
		t.Fatalf("%d vs %d reads", reads, old)
	}
	t.Logf("cascade %d reads, shared pass %d", old, reads)
	// Exercise a failed view admission, a nearby in-memory match, and an
	// oversized disk candidate in the same search.
	tierWrite(t, e.Store.Dir, "docs/rejected.md", strings.Repeat("x", 70<<10)+" orchard")
	tierWrite(t, e.Store.Dir, "docs/overflow.md", strings.Repeat("x", v2MaxBytes+1)+"\nreed")
	for _, q := range []string{"orchard quartz", "reed missing", "nonesuch"} {
		checkSingleRead(t, func() {
			got := e.searchTiered(q, true, 10, nil)
			if q == "orchard quartz" && got.FallbackMode != fallbackProximity {
				t.Fatal(got)
			}
			if q == "reed missing" && !strings.Contains(FormatSearchReport(got), "overflow.md") {
				t.Fatal(got)
			}
		})
	}
}

func TestSinglePassDeadlineReachesAllSources(t *testing.T) {
	e, dir := tierTestEngine(t)
	extra := t.TempDir()
	e.ExtraDirs = []string{extra}
	for i := range 32 {
		for _, pattern := range []string{"chats/room-%02d/messages/2026-01-02.md", "docs/file-%02d.md", "projects/field-%02d/summary.md", "moments/posts/%02d.md"} {
			tierWrite(t, dir, fmt.Sprintf(pattern, i), "cobalt evidence")
		}
		tierWrite(t, extra, fmt.Sprintf("outside-%02d.md", i), "cobalt evidence")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	var reads atomic.Int64
	prior := findReadHook
	findReadHook = func(string) {
		if reads.Add(1) > 10 {
			<-ctx.Done()
		}
	}
	defer func() { findReadHook = prior }()
	text, _, _, _, _, partial, err := e.SearchCoverageContext(ctx, "cobalt evidence", "", true, 100, nil)
	if !errors.Is(err, context.DeadlineExceeded) || partial || text != "" || reads.Load() >= 160 || reads.Load() <= 10 {
		t.Fatalf("interrupted scan text=%q err=%v partial=%v reads=%d", text, err, partial, reads.Load())
	}
	findReadHook = prior
	text, _, _, _, _, partial, err = e.SearchCoverageContext(t.Context(), "cobalt evidence", "", true, 200, nil)
	if err != nil || partial {
		t.Fatalf("retry failed: %v", err)
	}
	for _, prefix := range []string{"chats/", "docs/", "projects/", "moments/", "outside-"} {
		if !strings.Contains(text, prefix) {
			t.Fatalf("missing %s after retry: %s", prefix, text)
		}
	}
}

func TestSearchQueueBudgetAndPriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{Store: &Store{}}
		first, _ := e.beginSearch(t.Context())
		second, _ := e.beginSearch(t.Context())
		defer second()
		if _, err := e.beginSearch(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("queue returned %v", err)
		}
		type grant struct {
			bg        bool
			remaining time.Duration
			release   func()
			err       error
		}
		got := make(chan grant, 2)
		acquire := func(ctx context.Context) {
			scan, release, err := e.beginSearchContext(ctx)
			deadline, _ := scan.Deadline()
			got <- grant{isBackgroundSearch(ctx), time.Until(deadline), release, err}
		}
		go acquire(WithBackgroundSearch(t.Context()))
		synctest.Wait()
		go acquire(t.Context())
		synctest.Wait()
		<-time.After(3 * time.Second)
		first()
		synctest.Wait()
		g := <-got
		if g.bg || g.err != nil || g.remaining != ForegroundSearchBudget {
			t.Fatalf("first grant background=%t remaining=%s err=%v", g.bg, g.remaining, g.err)
		}
		g.release()
		g = <-got
		if !g.bg || g.err != nil {
			t.Fatal("background search failed to resume")
		}
		g.release()
	})
}

func TestSearchCacheScanResistance(t *testing.T) {
	e, dir := tierTestEngine(t)
	for i := range 50 {
		tierWrite(t, dir, fmt.Sprintf("docs/%02d.md", i), "example")
	}
	if err := ageFiles(dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	e.SetFindCacheLimits(4096, 4096)
	read := func(i int) {
		if _, _, ok := e.find.text(filepath.Join(dir, fmt.Sprintf("docs/%02d.md", i)), e.find.begin()); !ok {
			t.Fatal(i)
		}
	}
	for range 2 {
		read(0)
		read(1)
	}
	for i := 2; i < 50; i++ {
		read(i)
	}
	before := e.find.reads.Load()
	read(0)
	read(1)
	if e.find.reads.Load() != before {
		t.Fatal("one scan evicted the hot set")
	}
}

func TestSearchCacheFloorsAndKnownRefund(t *testing.T) {
	budget := newCacheBudget(384 << 20)
	var layers [cacheLayers]cacheCharge
	for i := range layers {
		layers[i].budget = budget
		defer layers[i].resize(0)
	}
	for _, i := range []int{cacheMeta, cacheItems, cacheIndex, cacheDirs, cacheText, cacheKnown} {
		if got := layers[i].reserve(i, budget.limit); got < budget.floor[i] || budget.used.Load() > budget.limit {
			t.Fatalf("layer %d got %d", i, got)
		}
	}
	if layers[cacheKnown].held.Load() < defaultFindKnownCacheBytes/2 || layers[cacheText].held.Load() < findCacheBytes/2 {
		t.Fatal("missing search reservation")
	}
	c := &findCache{}
	old := []fileStat{{path: "old.json"}}
	one := map[string]Entry{"one": {}}
	size := knownCacheBytes(old, one)
	c.knownCharge.budget = &cacheBudget{limit: size + 10}
	c.entries(old, func() map[string]Entry { return one })
	next := []fileStat{{path: "new.json"}}
	current := c.entries(next, func() map[string]Entry { return map[string]Entry{"two": {}, "three": {}} })
	if len(current) != 2 || c.knownCharge.budget.used.Load() != size {
		t.Fatal("incorrect result or partial grant was not refunded")
	}
	c.entries(old, func() map[string]Entry { t.Fatal("lost previous snapshot"); return nil })
	now := time.Now()
	if !c.logKnownRejection(now) || c.logKnownRejection(now.Add(time.Second)) || !c.logKnownRejection(now.Add(6*time.Minute)) {
		t.Fatal("incorrect rejection log window")
	}
}

func BenchmarkKBScan(b *testing.B) {
	for _, query := range []string{"reed missing", "cedar harbor", "reed\u6771\u4eac"} {
		for _, warm := range []bool{false, true} {
			for _, old := range []bool{true, false} {
				label := query
				if strings.ContainsRune(query, '\u6771') {
					label = "mixed_script"
				}
				name := fmt.Sprintf("%s/warm=%t/cascade=%t", label, warm, old)
				b.Run(name, func(b *testing.B) {
					e := scanFixture(b, 96)
					if !warm {
						e.SetFindCacheLimits(1, 1)
					}
					run := func() {
						if old {
							cascadeReference(e, query, 10, nil)
						} else {
							e.searchTieredCoveredWithScrub(b.Context(), nil, query, "", true, 10, nil, nil, true)
						}
					}
					run()
					before := e.find.reads.Load()
					b.ResetTimer()
					for range b.N {
						run()
					}
					b.StopTimer()
					if warm && e.find.reads.Load() != before {
						b.Fatal("warm scan reread files")
					}
					b.ReportMetric(float64(e.find.reads.Load()-before)/float64(b.N), "reads/op")
				})
			}
		}
	}
}

func TestHybridDeadlineKeepsReadRowsPrivate(t *testing.T) {
	e := scanFixture(t, 32)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	var reads atomic.Int64
	prior := findReadHook
	findReadHook = func(string) {
		if reads.Add(1) > 8 {
			<-ctx.Done()
		}
	}
	defer func() { findReadHook = prior }()
	text, _, _, _, _, partial, err := e.SearchCoverageContext(ctx, "cedar harbor", "", true, 20, nil)
	if !errors.Is(err, context.DeadlineExceeded) || partial || text != "" || reads.Load() <= 8 {
		t.Fatalf("interrupted view must discard completed reads: %q %v %v", text, partial, err)
	}
	if e.Store.search.hybrid.slots[0] != nil {
		t.Fatal("incomplete snapshot was published")
	}
}

func TestScanBatchRotatesAcrossBoundary(t *testing.T) {
	var lanes scanLanes
	for i := range lanes.lanes {
		for range 500 {
			lanes.lanes[i] = append(lanes.lanes[i], scanCandidate{position: i})
		}
	}
	seen := 0
	for _, want := range []int{1024, 1024, 452, 0} {
		batch := lanes.next(nil)
		if len(batch) != want {
			t.Fatalf("batch contains %d files, want %d", len(batch), want)
		}
		for _, c := range batch {
			if c.position != seen%len(lanes.lanes) {
				t.Fatalf("source skipped at %d", seen)
			}
			seen++
		}
	}
}

func TestSearchSlowFields(t *testing.T) {
	e := scanFixture(t, 1)
	logs := stage1Logs(e)
	stage1SearchCoverage(e, "cedar", nil)
	line := stage1LogText(logs)
	for _, field := range []string{"disk_reads", "known_rebuilt", "text_grant_bytes", "budget_used", "budget_limit"} {
		if v := slowField(t, line, field); v < 0 || field != "known_rebuilt" && v == 0 {
			t.Fatalf("missing positive %s in %q", field, line)
		}
	}
	if slowField(t, line, "budget_used") > slowField(t, line, "budget_limit") {
		t.Fatal("overcommitted cache")
	}
}

func TestKnownFloorUnderMetadataPressure(t *testing.T) {
	b := newCacheBudget(1 << 20)
	var m metaCache
	m.charge.budget = b
	m.maxBytes.Store(2 << 20)
	for i := range 100 {
		m.put(fmt.Sprintf("chat-%03d", i), metaStamp{}, &Chat{Name: strings.Repeat("a", 16<<10)})
	}
	if m.bytes < b.floor[cacheMeta] || m.bytes >= b.limit {
		t.Fatalf("metadata charge %d", m.bytes)
	}
	c := &findCache{}
	c.knownCharge.budget = b
	c.entries(nil, func() map[string]Entry { return map[string]Entry{"docs/one": {Name: strings.Repeat("b", 100<<10)}} })
	if c.known == nil || b.used.Load() > b.limit || b.used.Load() != m.bytes+c.knownCharge.held.Load() {
		t.Fatal("metadata displaced known entries or lost a charge")
	}
}

func TestRefreshDeltaShortBudgetMarksPartial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), ForegroundSearchBudget)
		defer cancel()
		stats := newSearchRunStats()
		plan := searchPlan{stages: []*tieredScan{{ctx: ctx, stats: stats}}}
		use := directoryUse{revision: 1}
		<-time.After(ForegroundSearchBudget/2 + time.Second)
		plan.refreshDelta(searchOrder{}, &use, map[string]bool{"docs/new.md": true}, 2)
		if ctx.Err() != nil || use.refreshed || use.revision != 1 || !stats.interrupted.Load() {
			t.Fatalf("skipped revision: err=%v refreshed=%v revision=%d interrupted=%v", ctx.Err(), use.refreshed, use.revision, stats.interrupted.Load())
		}
		reason, cause := classifySearchStop(ctx.Err(), stats.interrupted.Load(), 1, false)
		if !kbwire.SearchStopIsIncomplete(reason) || reason != kbwire.SearchStopIncomplete || cause != kbwire.SearchCauseUnknown {
			t.Fatalf("unverified coverage reported as %s/%s", reason, cause)
		}
	})
}
