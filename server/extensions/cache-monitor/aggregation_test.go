package cachemonitor

import (
	"cmp"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestAggregateWindowAndGapBoundaries(t *testing.T) {
	for _, w := range windows {
		windowMs := w.size.Milliseconds()
		entries := []wire.MachineUsageEntry{
			{AgeMs: -1, Input: 1},
			{AgeMs: math.MinInt64, Input: 1},
			{AgeMs: 0, Input: 1},
			{AgeMs: windowMs - 1, Input: 1},
			{AgeMs: windowMs, Input: 1},
			{AgeMs: windowMs + 1, Input: 1},
			{AgeMs: math.MaxInt64, Input: 1},
		}
		got := aggregate(entries, w.size)
		if got.total.steps != 3 {
			t.Fatalf("window %s: steps = %d, want 3", w.id, got.total.steps)
		}
		for i, bucket := range got.gaps {
			if i == 0 && bucket.steps != 3 {
				t.Fatalf("window %s: nil gap entries = %d, want 3", w.id, bucket.steps)
			}
			if i > 0 && bucket.steps != 0 {
				t.Fatalf("window %s: bucket %d unexpectedly has %d steps", w.id, i, bucket.steps)
			}
		}
	}
	if empty := aggregate([]wire.MachineUsageEntry{{AgeMs: 0, Input: 10}}, -time.Hour); empty.total.steps != 0 || len(empty.groups) != 0 || len(empty.engines) != 0 {
		t.Fatalf("negative window should be empty: %+v", empty.total)
	}
	if nilEntries := aggregate(nil, time.Hour); nilEntries.total.steps != 0 || nilEntries.groups == nil || nilEntries.engines == nil {
		t.Fatal("nil entries should return an initialized empty sample")
	}

	gapCases := []struct {
		gap  int64
		want int
	}{
		{0, 1},
		{59_999, 1},
		{60_000, 1},
		{60_001, 2},
		{299_999, 2},
		{300_000, 2},
		{300_001, 3},
		{599_999, 3},
		{600_000, 3},
		{600_001, 4},
		{3_599_999, 4},
		{3_600_000, 4},
		{3_600_001, 5},
		{math.MaxInt64, 5},
	}
	for _, tc := range gapCases {
		if got := gapBucketMs(tc.gap); got != tc.want {
			t.Errorf("gapBucketMs(%d) = %d, want %d", tc.gap, got, tc.want)
		}
		gap := tc.gap
		s := aggregate([]wire.MachineUsageEntry{{AgeMs: 0, GapMs: &gap, Input: 1}}, time.Hour)
		if s.total.steps != 1 || s.gaps[tc.want].steps != 1 {
			t.Errorf("gap %d landed outside bucket %d: %+v", tc.gap, tc.want, s.gaps)
		}
	}
}

func TestColdWakeBoundaries(t *testing.T) {
	zero := int64(0)
	valid := int64(60_000)
	entries := []wire.MachineUsageEntry{
		{Engine: "codex", Model: "gpt-5", AgeMs: 1, Input: coldInput, CacheRead: 0},                               // first step: not cold
		{Engine: "codex", Model: "gpt-5", AgeMs: 2, GapMs: &valid, Input: coldInput - 1, CacheRead: 0},            // just below threshold
		{Engine: "codex", Model: "gpt-5", AgeMs: 3, GapMs: &valid, Input: coldInput, CacheRead: 1},                // cached read
		{Engine: "codex", Model: "gpt-5", AgeMs: 4, GapMs: &zero, Input: coldInput, CacheRead: 0},                 // exact threshold, zero gap
		{Engine: "codex", Model: "gpt-5", AgeMs: 5, GapMs: &valid, Input: coldInput, CacheRead: 0, CacheWrite: 7}, // writes still cold
		{Engine: "agy", Model: "gemini-2.5-pro", AgeMs: 6, GapMs: &valid, Input: coldInput + 10, CacheRead: 0},
	}
	s := aggregate(entries, time.Hour)
	if s.total.steps != 6 || s.total.cold != 3 || s.total.coldInput != u128FromInt64(3*coldInput+10) {
		t.Fatalf("cold totals = %+v, want 3 cold wakes", s.total)
	}
	if s.gaps[0].cold != 0 || s.gaps[1].cold != 3 || s.gaps[1].steps != 5 {
		t.Fatalf("cold buckets = %+v %+v", s.gaps[0], s.gaps[1])
	}
	if s.groups[group{"codex", "gpt-5"}].cold != 2 || s.groups[group{"agy", "gemini-2.5-pro"}].cold != 1 {
		t.Fatalf("cold groups = %+v", s.groups)
	}
}

func TestAggregateRejectsMalformedRecords(t *testing.T) {
	neg := int64(-1)
	minGap := int64(math.MinInt64)
	maxGap := int64(math.MaxInt64)
	valid := []wire.MachineUsageEntry{
		{Engine: "codex", Model: "gpt-5", AgeMs: 10, Input: 10, Output: 20, CacheWrite: 30, CacheRead: 40},
		{Engine: "agy", Model: "gemini-2.5-pro", AgeMs: 20, GapMs: &maxGap, Input: 5},
	}
	bad := []wire.MachineUsageEntry{
		{AgeMs: -1, Input: 100},
		{AgeMs: math.MinInt64, Input: 100},
		{AgeMs: 1000, Input: -1},
		{AgeMs: 1000, Input: math.MinInt64},
		{AgeMs: 1000, Output: -1},
		{AgeMs: 1000, Output: math.MinInt64},
		{AgeMs: 1000, CacheWrite: -1},
		{AgeMs: 1000, CacheWrite: math.MinInt64},
		{AgeMs: 1000, CacheRead: -1},
		{AgeMs: 1000, CacheRead: math.MinInt64},
		{AgeMs: 1000, GapMs: &neg},
		{AgeMs: 1000, GapMs: &minGap},
	}
	for _, entry := range bad {
		s := aggregate([]wire.MachineUsageEntry{entry}, time.Hour)
		if s.total.steps != 0 {
			t.Fatalf("malformed entry %+v was accepted: %+v", entry, s.total)
		}
	}
	all := append(slices.Clone(valid), bad...)
	s := aggregate(all, time.Hour)
	if s.total.steps != 2 || s.total.input != u128FromInt64(15) || s.total.write != u128FromInt64(30) || s.total.read != u128FromInt64(40) {
		t.Fatalf("valid entries mixed with malformed records: %+v", s.total)
	}
}

func TestAddCountSaturationAndHitExtremes(t *testing.T) {
	addCases := []struct {
		a, b, want int64
	}{
		{0, 0, 0},
		{5, 0, 5},
		{5, -1, 5},
		{-5, 3, 3},
		{-5, -3, 0},
		{math.MaxInt64, 1, math.MaxInt64},
		{math.MaxInt64 - 1, 1, math.MaxInt64},
		{math.MaxInt64 - 1, 2, math.MaxInt64},
		{math.MaxInt64, math.MaxInt64, math.MaxInt64},
		{math.MinInt64, math.MaxInt64, math.MaxInt64},
		{math.MaxInt64, math.MinInt64, math.MaxInt64},
	}
	for _, tc := range addCases {
		if got := addCount(tc.a, tc.b); got != tc.want {
			t.Errorf("addCount(%d, %d) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}

	bigGap := int64(60_000)
	s := aggregate([]wire.MachineUsageEntry{
		{Engine: "codex", Model: "gpt-5", AgeMs: 1, GapMs: &bigGap, Input: math.MaxInt64, CacheWrite: math.MaxInt64, CacheRead: math.MaxInt64, Output: math.MaxInt64},
		{Engine: "codex", Model: "gpt-5", AgeMs: 2, GapMs: &bigGap, Input: math.MaxInt64, CacheWrite: math.MaxInt64, CacheRead: math.MaxInt64},
		{Engine: "codex", Model: "gpt-5", AgeMs: 3, GapMs: &bigGap, Input: math.MaxInt64},
	}, time.Hour)
	wantInput := u128FromInt64(math.MaxInt64).addInt64(math.MaxInt64).addInt64(math.MaxInt64)
	wantWriteRead := u128FromInt64(math.MaxInt64).addInt64(math.MaxInt64)
	if s.total.input != wantInput || s.total.write != wantWriteRead || s.total.read != wantWriteRead {
		t.Fatalf("exact 128-bit accumulation = %+v, want input=%+v write/read=%+v", s.total, wantInput, wantWriteRead)
	}
	if s.total.steps != 3 || s.total.cold != 1 || s.total.coldInput != u128FromInt64(math.MaxInt64) {
		t.Fatalf("exact 128-bit counts = %+v", s.total)
	}
	// Exact ratio is 2 / (3 + 2 + 2) = 2/7 ≈ 28.6%, not the saturated 1/3 = 33.3%.
	if got := percent(s.total); got != "28.6%" {
		t.Fatalf("percent(3*MaxInt64 input, 2*MaxInt64 write, 2*MaxInt64 read) = %q, want 28.6%%", got)
	}

	hitCases := []struct {
		m       metrics
		ok      bool
		wantMin float64
		wantMax float64
		wantPct string
	}{
		{metrics{}, false, 0, 0, "\u2014"},
		{metrics{input: u128FromInt64(-1)}, false, 0, 0, "\u2014"},
		{metrics{write: u128FromInt64(math.MinInt64)}, false, 0, 0, "\u2014"},
		{metrics{read: u128FromInt64(-1)}, false, 0, 0, "\u2014"},
		{metrics{input: u128FromInt64(10)}, true, 0, 0, "0.0%"},
		{metrics{read: u128FromInt64(10)}, true, 1, 1, "100.0%"},
		{metrics{input: u128FromInt64(2), read: u128FromInt64(1)}, true, 0.33, 0.34, "33.3%"},
		{metrics{input: u128FromInt64(1), read: u128FromInt64(2)}, true, 0.66, 0.67, "66.7%"},
		{metrics{input: u128FromInt64(math.MaxInt64)}, true, 0, 0, "0.0%"},
		{metrics{read: u128FromInt64(math.MaxInt64)}, true, 1, 1, "100.0%"},
		{metrics{input: u128FromInt64(math.MaxInt64), write: u128FromInt64(math.MaxInt64), read: u128FromInt64(math.MaxInt64)}, true, 0.33, 0.34, "33.3%"},
		{metrics{input: u128{hi: 1}, read: u128{hi: 9}}, true, 0.899, 0.901, "90.0%"},
		{metrics{input: u128{hi: math.MaxUint64, lo: math.MaxUint64}, write: u128{hi: math.MaxUint64, lo: math.MaxUint64}, read: u128{hi: math.MaxUint64, lo: math.MaxUint64}}, true, 0.33, 0.34, "33.3%"},
	}
	for _, tc := range hitCases {
		ratio, ok := tc.m.hit()
		if ok != tc.ok {
			t.Errorf("hit(%+v) ok = %v, want %v", tc.m, ok, tc.ok)
			continue
		}
		if ok && (math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio < tc.wantMin || ratio > tc.wantMax) {
			t.Errorf("hit(%+v) = %v, want finite in [%v, %v]", tc.m, ratio, tc.wantMin, tc.wantMax)
		}
		if got := percent(tc.m); got != tc.wantPct {
			t.Errorf("percent(%+v) = %q, want %q", tc.m, got, tc.wantPct)
		}
	}
}

func u128ToBig(v u128) *big.Int {
	hi := new(big.Int).SetUint64(v.hi)
	hi.Lsh(hi, 64)
	return hi.Add(hi, new(big.Int).SetUint64(v.lo))
}

func bigToU128(v *big.Int) u128 {
	if v.Sign() <= 0 {
		return u128{}
	}
	mask := new(big.Int).SetUint64(math.MaxUint64)
	lo := new(big.Int).And(v, mask).Uint64()
	hiBig := new(big.Int).Rsh(v, 64)
	if hiBig.BitLen() > 64 {
		return u128{hi: math.MaxUint64, lo: math.MaxUint64}
	}
	return u128{hi: hiBig.Uint64(), lo: lo}
}

func TestAtTargetExactComparison(t *testing.T) {
	cases := []metrics{
		{},
		{steps: 1},
		{steps: 1, input: u128FromInt64(10)},
		{steps: 1, read: u128FromInt64(10)},
		{steps: 1, input: u128FromInt64(1), read: u128FromInt64(9)},
		{steps: 1, input: u128FromInt64(1), read: u128FromInt64(8)},
		{steps: 1, input: u128FromInt64(50), write: u128FromInt64(50), read: u128FromInt64(900)},
		{steps: 1, input: u128FromInt64(50), write: u128FromInt64(51), read: u128FromInt64(900)},
		{steps: 2, input: u128FromInt64(1_000_812_740_194_979), read: u128FromInt64(9_007_314_661_754_811)},
		{steps: 2, input: u128FromInt64(1_000_894_700_678_521), read: u128FromInt64(9_008_052_306_106_679)},
		{steps: 1, input: u128FromInt64(math.MaxInt64)},
		{steps: 1, read: u128FromInt64(math.MaxInt64)},
		{steps: 3, input: u128FromInt64(math.MaxInt64), write: u128FromInt64(math.MaxInt64), read: u128FromInt64(math.MaxInt64)},
		{steps: 2, input: u128FromInt64(math.MaxInt64 - 1), read: u128FromInt64(1)},
		{steps: 2000, input: u128{hi: 1}, read: u128{hi: 9}},
		{steps: 2000, input: u128{hi: 1, lo: 1}, read: u128{hi: 9}},
		{steps: 2000, input: u128{hi: 1}, write: u128{lo: 1}, read: u128{hi: 9}},
		{steps: 2000, input: u128{hi: 1}, read: u128{hi: 9, lo: 1}},
		{steps: 1, read: u128{hi: math.MaxUint64, lo: math.MaxUint64}},
		{steps: 3, input: u128{hi: math.MaxUint64, lo: math.MaxUint64}, write: u128{hi: math.MaxUint64, lo: math.MaxUint64}, read: u128{hi: math.MaxUint64, lo: math.MaxUint64}},
	}
	for _, m := range cases {
		want := false
		total := new(big.Int).Add(u128ToBig(m.input), u128ToBig(m.write))
		total.Add(total, u128ToBig(m.read))
		if total.Sign() > 0 {
			lhs := new(big.Int).Mul(u128ToBig(m.read), big.NewInt(10))
			rhs := new(big.Int).Mul(total, big.NewInt(9))
			want = lhs.Cmp(rhs) >= 0
		}
		if got := m.atTarget(); got != want {
			t.Errorf("atTarget(%+v) = %v, want %v", m, got, want)
		}
	}
}

func TestAggregateNormalizationAndOrdering(t *testing.T) {
	entries := []wire.MachineUsageEntry{
		{Engine: "codex", Model: "gpt-5", AgeMs: 1, Input: 10},
		{Engine: " codex ", Model: " gpt-5 ", AgeMs: 2, Input: 10},
		{Engine: "codex", Model: "other", AgeMs: 3, Input: 10},
		{Engine: "codex", Model: "   ", AgeMs: 4, Input: 10},
		{Engine: "codex", Model: "", AgeMs: 5, Input: 10},
		{Engine: "agy", Model: "gemini-2.5-pro", AgeMs: 6, Input: 10},
		{Engine: "  ", Model: " ", AgeMs: 7, Input: 10},
		{Engine: "beta", Model: "a", AgeMs: 8, Input: 10},
		{Engine: "beta", Model: "b", AgeMs: 9, Input: 10},
		{Engine: "beta", Model: "a", AgeMs: 10, Input: 10},
	}
	s := aggregate(entries, time.Hour)
	if s.total.steps != 10 {
		t.Fatalf("steps = %d, want 10", s.total.steps)
	}
	if s.groups[group{"codex", "gpt-5"}].steps != 2 {
		t.Fatalf("trimmed engine/model did not merge: %+v", s.groups)
	}
	if s.groups[group{"codex", "other"}].steps != 3 {
		t.Fatalf("blank/other models did not merge: %+v", s.groups)
	}
	if s.groups[group{"", "other"}].steps != 1 || s.engines[""] == nil {
		t.Fatalf("blank engine/model not normalized: %+v", s.groups)
	}
	if engineLabel("") != "\u2014" {
		t.Fatalf("engineLabel empty = %q", engineLabel(""))
	}

	got := sortedGroups(s)
	want := []group{
		{"", "other"},
		{"agy", "gemini-2.5-pro"},
		{"beta", "a"},
		{"beta", "b"},
		{"codex", "other"},
		{"codex", "gpt-5"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("sortedGroups = %+v, want %+v", got, want)
	}
	if again := sortedGroups(s); !slices.Equal(again, want) {
		t.Fatalf("sortedGroups not deterministic: %+v", again)
	}

	names, clipped := selectEngines(s, 0)
	if names != nil || !clipped {
		t.Fatalf("selectEngines limit 0 = (%v, %v), want (nil, true)", names, clipped)
	}
	allNames, clipped := selectEngines(s, 10)
	if clipped || !slices.Equal(allNames, []string{"", "agy", "beta", "codex"}) {
		t.Fatalf("selectEngines all = (%v, %v)", allNames, clipped)
	}
	top, clipped := selectEngines(s, 2)
	if !clipped || !slices.Equal(top, []string{"beta", "codex"}) {
		t.Fatalf("selectEngines top 2 = (%v, %v), want beta and codex sorted", top, clipped)
	}
	top, clipped = selectEngines(s, 3)
	if !clipped || !slices.Equal(top, []string{"", "beta", "codex"}) {
		t.Fatalf("selectEngines top 3 tie-break = (%v, %v)", top, clipped)
	}
}

type oracleMetrics struct {
	steps, input, write, read, cold, coldInput *big.Int
}

func newOracleMetrics() *oracleMetrics {
	return &oracleMetrics{
		steps: new(big.Int), input: new(big.Int), write: new(big.Int),
		read: new(big.Int), cold: new(big.Int), coldInput: new(big.Int),
	}
}

func (o *oracleMetrics) add(entry wire.MachineUsageEntry, cold bool) {
	o.steps.Add(o.steps, big.NewInt(1))
	o.input.Add(o.input, big.NewInt(entry.Input))
	o.write.Add(o.write, big.NewInt(entry.CacheWrite))
	o.read.Add(o.read, big.NewInt(entry.CacheRead))
	if cold {
		o.cold.Add(o.cold, big.NewInt(1))
		o.coldInput.Add(o.coldInput, big.NewInt(entry.Input))
	}
}

func clampBig(v *big.Int) int64 {
	if v.Cmp(big.NewInt(math.MaxInt64)) > 0 {
		return math.MaxInt64
	}
	return v.Int64()
}

func (o *oracleMetrics) metrics() metrics {
	return metrics{
		steps:     clampBig(o.steps),
		cold:      clampBig(o.cold),
		input:     bigToU128(o.input),
		write:     bigToU128(o.write),
		read:      bigToU128(o.read),
		coldInput: bigToU128(o.coldInput),
	}
}

type oracleSample struct {
	total   *oracleMetrics
	gaps    [6]*oracleMetrics
	engines map[string]*struct {
		total *oracleMetrics
		gaps  [6]*oracleMetrics
	}
	groups map[group]*oracleMetrics
}

func newOracleSample() *oracleSample {
	o := &oracleSample{
		total: newOracleMetrics(),
		engines: map[string]*struct {
			total *oracleMetrics
			gaps  [6]*oracleMetrics
		}{},
		groups: map[group]*oracleMetrics{},
	}
	for i := range o.gaps {
		o.gaps[i] = newOracleMetrics()
	}
	return o
}

func oracleAggregate(entries []wire.MachineUsageEntry, window time.Duration) *oracleSample {
	out := newOracleSample()
	windowMs := window.Milliseconds()
	if windowMs < 0 {
		return out
	}
	for _, entry := range entries {
		if entry.AgeMs < 0 || entry.AgeMs > windowMs {
			continue
		}
		if entry.Input < 0 || entry.Output < 0 || entry.CacheWrite < 0 || entry.CacheRead < 0 {
			continue
		}
		if entry.GapMs != nil && *entry.GapMs < 0 {
			continue
		}
		bucket := 0
		if entry.GapMs != nil {
			g := *entry.GapMs
			switch {
			case g <= 60_000:
				bucket = 1
			case g <= 300_000:
				bucket = 2
			case g <= 600_000:
				bucket = 3
			case g <= 3_600_000:
				bucket = 4
			default:
				bucket = 5
			}
		}
		cold := entry.GapMs != nil && entry.CacheRead == 0 && entry.Input >= coldInput
		engine := strings.TrimSpace(string(entry.Engine))
		model := strings.TrimSpace(string(entry.Model))
		if model == "" {
			model = string(wire.MachineUsageModelOther)
		}
		out.total.add(entry, cold)
		out.gaps[bucket].add(entry, cold)
		em := out.engines[engine]
		if em == nil {
			em = &struct {
				total *oracleMetrics
				gaps  [6]*oracleMetrics
			}{total: newOracleMetrics()}
			for i := range em.gaps {
				em.gaps[i] = newOracleMetrics()
			}
			out.engines[engine] = em
		}
		em.total.add(entry, cold)
		em.gaps[bucket].add(entry, cold)
		key := group{engine, model}
		gm := out.groups[key]
		if gm == nil {
			gm = newOracleMetrics()
			out.groups[key] = gm
		}
		gm.add(entry, cold)
	}
	return out
}

func compareSampleToOracle(t *testing.T, got sample, want *oracleSample) {
	t.Helper()
	if got.total != want.total.metrics() {
		t.Fatalf("total = %+v, oracle %+v", got.total, want.total.metrics())
	}
	for i := range got.gaps {
		if got.gaps[i] != want.gaps[i].metrics() {
			t.Fatalf("gap bucket %d = %+v, oracle %+v", i, got.gaps[i], want.gaps[i].metrics())
		}
	}
	if len(got.engines) != len(want.engines) {
		t.Fatalf("engine count = %d, oracle %d", len(got.engines), len(want.engines))
	}
	for engine, w := range want.engines {
		g := got.engines[engine]
		if g == nil {
			t.Fatalf("missing engine %q", engine)
		}
		if g.total != w.total.metrics() {
			t.Fatalf("engine %q total = %+v, oracle %+v", engine, g.total, w.total.metrics())
		}
		for i := range g.gaps {
			if g.gaps[i] != w.gaps[i].metrics() {
				t.Fatalf("engine %q gap %d = %+v, oracle %+v", engine, i, g.gaps[i], w.gaps[i].metrics())
			}
		}
	}
	if len(got.groups) != len(want.groups) {
		t.Fatalf("group count = %d, oracle %d", len(got.groups), len(want.groups))
	}
	for key, w := range want.groups {
		g, ok := got.groups[key]
		if !ok {
			t.Fatalf("missing group %+v", key)
		}
		if g != w.metrics() {
			t.Fatalf("group %+v = %+v, oracle %+v", key, g, w.metrics())
		}
	}
}

func TestAggregateSeededProperty(t *testing.T) {
	const seeds = 16
	const trialsPerSeed = 24
	var validEntries, invalidEntries, coldEntries, maxInt64Entries, minInt64Rejected int
	var bucketCounts [6]int
	var engineObservations, groupObservations, clippedSelections, fullSelections, emptySelections int
	for seed := 1; seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(uint64(seed)*0x9e3779b97f4a7c15, uint64(seed)^0x243f6a8885a308d3))
		for trial := 0; trial < trialsPerSeed; trial++ {
			w := windows[rng.IntN(len(windows))]
			windowMs := w.size.Milliseconds()
			n := 1 + rng.IntN(50)
			entries := make([]wire.MachineUsageEntry, 0, n)
			for i := 0; i < n; i++ {
				var engine wire.MachineUsageEngine
				switch rng.IntN(5) {
				case 0:
					engine = ""
				case 1:
					engine = wire.MachineUsageEngine(" codex ")
				case 2:
					engine = wire.MachineUsageEngine(fmt.Sprintf("eng-%02d", rng.IntN(8)))
				default:
					engine = wire.MachineUsageEngine(fmt.Sprintf("e-%d", rng.IntN(4)))
				}
				var model wire.MachineUsageModel
				switch rng.IntN(5) {
				case 0:
					model = ""
				case 1:
					model = wire.MachineUsageModelOther
				case 2:
					model = wire.MachineUsageModel("  gpt-5  ")
				default:
					model = wire.MachineUsageModel(fmt.Sprintf("m-%02d", rng.IntN(6)))
				}
				var age int64
				switch rng.IntN(8) {
				case 0:
					age = 0
				case 1:
					age = windowMs
				case 2:
					age = windowMs + 1
				case 3:
					age = -1
				case 4:
					age = math.MinInt64
				case 5:
					age = math.MaxInt64
				default:
					age = rng.Int64N(windowMs + 1)
				}
				var gap *int64
				switch rng.IntN(8) {
				case 0:
				case 1:
					g := int64(0)
					gap = &g
				case 2:
					g := int64(60_000)
					gap = &g
				case 3:
					g := int64(300_000)
					gap = &g
				case 4:
					g := int64(600_000)
					gap = &g
				case 5:
					g := int64(3_600_000)
					gap = &g
				case 6:
					g := int64(3_600_001)
					gap = &g
				default:
					g := rng.Int64N(7_200_000)
					gap = &g
				}
				tokens := func() int64 {
					switch rng.IntN(10) {
					case 0:
						return 0
					case 1:
						return coldInput - 1
					case 2:
						return coldInput
					case 3:
						return coldInput + 1
					case 4:
						return math.MaxInt64
					case 5:
						return math.MinInt64
					case 6:
						return -1 - rng.Int64N(1000)
					case 7:
						return rng.Int64N(1_000_000)
					default:
						return rng.Int64N(100)
					}
				}
				entry := wire.MachineUsageEntry{
					Engine: engine, Model: model, AgeMs: age, GapMs: gap,
					Input: tokens(), Output: tokens(), CacheWrite: tokens(), CacheRead: tokens(),
				}
				if i == 0 {
					entry.AgeMs = 0
					entry.GapMs = nil
					entry.Input = 1
					entry.Output = 0
					entry.CacheWrite = 0
					entry.CacheRead = 0
				}
				entries = append(entries, entry)
			}
			got := aggregate(entries, w.size)
			compareSampleToOracle(t, got, oracleAggregate(entries, w.size))

			// Recompute observation counters from the produced sample so the
			// anti-vacuity gate reflects actual outputs, not just inputs.
			validCount := int(got.total.steps)
			if validCount == 0 {
				t.Fatalf("seed %d trial %d produced no valid entries", seed, trial)
			}
			validEntries += validCount
			invalidEntries += len(entries) - validCount
			coldEntries += int(got.total.cold)
			for _, entry := range entries {
				valid := entry.AgeMs >= 0 && entry.AgeMs <= windowMs &&
					entry.Input >= 0 && entry.Output >= 0 && entry.CacheWrite >= 0 && entry.CacheRead >= 0 &&
					(entry.GapMs == nil || *entry.GapMs >= 0)
				hasMax := entry.AgeMs == math.MaxInt64 || entry.Input == math.MaxInt64 ||
					entry.Output == math.MaxInt64 || entry.CacheWrite == math.MaxInt64 || entry.CacheRead == math.MaxInt64 ||
					(entry.GapMs != nil && *entry.GapMs == math.MaxInt64)
				hasMin := entry.AgeMs == math.MinInt64 || entry.Input == math.MinInt64 ||
					entry.Output == math.MinInt64 || entry.CacheWrite == math.MinInt64 || entry.CacheRead == math.MinInt64 ||
					(entry.GapMs != nil && *entry.GapMs == math.MinInt64)
				if valid && hasMax {
					maxInt64Entries++
				}
				if !valid && hasMin {
					minInt64Rejected++
				}
			}
			for i := range got.gaps {
				if got.gaps[i].steps > 0 {
					bucketCounts[i]++
				}
			}
			engineObservations += len(got.engines)
			groupObservations += len(got.groups)

			keys := make([]group, 0, len(got.groups))
			for g := range got.groups {
				keys = append(keys, g)
			}
			slices.SortFunc(keys, func(a, b group) int {
				if byEngine := cmp.Compare(a.engine, b.engine); byEngine != 0 {
					return byEngine
				}
				if bySteps := cmp.Compare(got.groups[b].steps, got.groups[a].steps); bySteps != 0 {
					return bySteps
				}
				return cmp.Compare(a.model, b.model)
			})
			if !slices.Equal(sortedGroups(got), keys) {
				t.Fatalf("seed %d trial %d: sortedGroups mismatch", seed, trial)
			}

			names := slices.Sorted(mapsKeys(got.engines))
			limit := rng.IntN(len(names)+4) - 1
			selected, clipped := selectEngines(got, limit)
			switch {
			case limit <= 0:
				emptySelections++
				if selected != nil || !clipped {
					t.Fatalf("seed %d trial %d: selectEngines(%d) = (%v, %v)", seed, trial, limit, selected, clipped)
				}
			case len(names) <= limit:
				fullSelections++
				if clipped || !slices.Equal(selected, names) {
					t.Fatalf("seed %d trial %d: selectEngines(%d) = (%v, %v), want all %v", seed, trial, limit, selected, clipped, names)
				}
			default:
				clippedSelections++
				if !clipped || len(selected) != limit {
					t.Fatalf("seed %d trial %d: selectEngines(%d) = (%v, %v)", seed, trial, limit, selected, clipped)
				}
				if !slices.IsSorted(selected) {
					t.Fatalf("seed %d trial %d: selected engines not sorted: %v", seed, trial, selected)
				}
			}
		}
	}
	if validEntries == 0 || invalidEntries == 0 || coldEntries == 0 || maxInt64Entries == 0 || minInt64Rejected == 0 {
		t.Fatalf("vacuous aggregate property: valid=%d invalid=%d cold=%d max=%d min=%d",
			validEntries, invalidEntries, coldEntries, maxInt64Entries, minInt64Rejected)
	}
	for i, count := range bucketCounts {
		if count == 0 {
			t.Fatalf("vacuous aggregate property: bucket %d never observed", i)
		}
	}
	if engineObservations == 0 || groupObservations == 0 || clippedSelections == 0 || fullSelections == 0 || emptySelections == 0 {
		t.Fatalf("vacuous selection coverage: engines=%d groups=%d clipped=%d full=%d empty=%d",
			engineObservations, groupObservations, clippedSelections, fullSelections, emptySelections)
	}
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func TestAggregateConcurrentUse(t *testing.T) {
	gap := int64(60_000)
	entries := make([]wire.MachineUsageEntry, 0, 240)
	for i := 0; i < 240; i++ {
		entries = append(entries, wire.MachineUsageEntry{
			Engine:     wire.MachineUsageEngine(fmt.Sprintf("eng-%02d", i%12)),
			Model:      wire.MachineUsageModel(fmt.Sprintf("mod-%02d", i%17)),
			AgeMs:      int64(i) * 1000,
			GapMs:      &gap,
			Input:      int64(i * 100),
			CacheWrite: int64(i * 7),
			CacheRead:  int64(i * 900),
			Output:     int64(i * 3),
		})
	}
	want := aggregate(entries, 24*time.Hour)
	wantGroups := sortedGroups(want)
	wantNames, wantClipped := selectEngines(want, 5)
	words := labels(messages["en"])
	wantSummary := summary(words, want.total)
	wantPercent := percent(want.total)

	const workers = 8
	const iterations = 60
	var wg sync.WaitGroup
	errCh := make(chan string, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				got := aggregate(entries, 24*time.Hour)
				if !reflect.DeepEqual(got, want) {
					errCh <- "aggregate changed under concurrent reads"
					return
				}
				if !slices.Equal(sortedGroups(got), wantGroups) {
					errCh <- "sortedGroups changed under concurrent reads"
					return
				}
				names, clipped := selectEngines(got, 5)
				if clipped != wantClipped || !slices.Equal(names, wantNames) {
					errCh <- "selectEngines changed under concurrent reads"
					return
				}
				if percent(got.total) != wantPercent || !reflect.DeepEqual(summary(words, got.total), wantSummary) {
					errCh <- "summary changed under concurrent reads"
					return
				}
			}
		}()
	}
	waitForWorkers(t, &wg)
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
}
