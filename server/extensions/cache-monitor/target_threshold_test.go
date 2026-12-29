package cachemonitor

import (
	"encoding/json"
	"math"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// TestTargetThresholdExactBoundary verifies that the 90% target badge and tone
// compare the exact ratio read/(input+write+read) against 9/10 rather than a
// rounded floating-point ratio, including totals above 2^53 where converting
// int64 counters to float64 can cross the threshold.
func TestTargetThresholdExactBoundary(t *testing.T) {
	words := labels(messages["en"])
	cases := []struct {
		name         string
		m            metrics
		wantAtTarget bool
		wantValue    string
	}{
		{
			name:         "exact ninety percent above 2^53",
			m:            metrics{steps: 2, input: u128FromInt64(1_000_812_740_194_979), read: u128FromInt64(9_007_314_661_754_811)},
			wantAtTarget: true,
			wantValue:    "90.0%",
		},
		{
			name:         "just below ninety percent above 2^53",
			m:            metrics{steps: 2, input: u128FromInt64(1_000_894_700_678_521), read: u128FromInt64(9_008_052_306_106_679)},
			wantAtTarget: false,
			wantValue:    "90.0%", // one-decimal rounding shows 90.0% while the exact ratio is below the target
		},
		{
			name:         "exact ninety percent with cache write",
			m:            metrics{steps: 1, input: u128FromInt64(50), write: u128FromInt64(50), read: u128FromInt64(900)},
			wantAtTarget: true,
			wantValue:    "90.0%",
		},
		{
			name:         "below ninety percent with cache write",
			m:            metrics{steps: 1, input: u128FromInt64(50), write: u128FromInt64(51), read: u128FromInt64(900)},
			wantAtTarget: false,
			wantValue:    "89.9%",
		},
		{
			name:         "all cached at max int64",
			m:            metrics{steps: 1, read: u128FromInt64(math.MaxInt64)},
			wantAtTarget: true,
			wantValue:    "100.0%",
		},
		{
			name:         "none cached at max int64",
			m:            metrics{steps: 1, input: u128FromInt64(math.MaxInt64)},
			wantAtTarget: false,
			wantValue:    "0.0%",
		},
		{
			name:         "one third at max int64",
			m:            metrics{steps: 3, input: u128FromInt64(math.MaxInt64), write: u128FromInt64(math.MaxInt64), read: u128FromInt64(math.MaxInt64)},
			wantAtTarget: false,
			wantValue:    "33.3%",
		},
		{
			name:         "exact ninety percent above max uint64",
			m:            metrics{steps: 2000, input: u128{hi: 1}, read: u128{hi: 9}},
			wantAtTarget: true,
			wantValue:    "90.0%",
		},
		{
			name:         "just below ninety percent above max uint64",
			m:            metrics{steps: 2000, input: u128{hi: 1, lo: 1}, read: u128{hi: 9}},
			wantAtTarget: false,
			wantValue:    "90.0%",
		},
		{
			name:         "all cached at max uint128",
			m:            metrics{steps: 1, read: u128{hi: math.MaxUint64, lo: math.MaxUint64}},
			wantAtTarget: true,
			wantValue:    "100.0%",
		},
		{
			name:         "one third at max uint128",
			m:            metrics{steps: 3, input: u128{hi: math.MaxUint64, lo: math.MaxUint64}, write: u128{hi: math.MaxUint64, lo: math.MaxUint64}, read: u128{hi: math.MaxUint64, lo: math.MaxUint64}},
			wantAtTarget: false,
			wantValue:    "33.3%",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Sanity: the floating-point ratio disagrees with the exact ratio
			// for the large boundary cases, which is what this fix guards.
			sum := summary(words, tc.m)
			if len(sum.Items) != 3 {
				t.Fatalf("summary(%+v) items = %d, want 3", tc.m, len(sum.Items))
			}
			wantTone := wire.TonePositive
			wantBadge := words["at_target"]
			if !tc.wantAtTarget {
				wantTone = wire.ToneDanger
				wantBadge = words["below_target"]
			}
			if sum.Items[0].Tone != wantTone {
				t.Fatalf("summary(%+v) metric tone = %q, want %q", tc.m, sum.Items[0].Tone, wantTone)
			}
			if sum.Items[0].Value != tc.wantValue {
				t.Fatalf("summary(%+v) metric value = %q, want %q", tc.m, sum.Items[0].Value, tc.wantValue)
			}
			row := sum.Items[2]
			if row.Badge == nil || row.Badge.Text != wantBadge || row.Badge.Tone != wantTone {
				t.Fatalf("summary(%+v) target badge = %+v, want text %q tone %q", tc.m, row.Badge, wantBadge, wantTone)
			}
			prog := progress(words, "engine", tc.m)
			if prog.Type != wire.ComponentProgress || prog.Ratio == nil {
				t.Fatalf("progress(%+v) = %+v, want progress component", tc.m, prog)
			}
			if prog.Tone != wantTone {
				t.Fatalf("progress(%+v) tone = %q, want %q", tc.m, prog.Tone, wantTone)
			}
			if !strings.Contains(prog.Detail, tc.wantValue) {
				t.Fatalf("progress(%+v) detail = %q, want it to include %q", tc.m, prog.Detail, tc.wantValue)
			}
		})
	}
}

func TestTargetThresholdNoDenominator(t *testing.T) {
	words := labels(messages["en"])
	for _, m := range []metrics{
		{},
		{steps: 1},
		{steps: 1, input: u128FromInt64(-1)},
		{steps: 1, write: u128FromInt64(-1)},
		{steps: 1, read: u128FromInt64(-1)},
		{steps: 1, input: u128FromInt64(math.MinInt64)},
	} {
		sum := summary(words, m)
		if len(sum.Items) != 2 {
			t.Fatalf("summary(%+v) items = %d, want 2 without a target row", m, len(sum.Items))
		}
		prog := progress(words, "engine", m)
		if prog.Type != wire.ComponentMetric || prog.Value != "\u2014" || prog.Tone != "" {
			t.Fatalf("progress(%+v) = %+v, want metric dash without tone", m, prog)
		}
	}
}

func TestTargetThresholdThroughSnapshot(t *testing.T) {
	const limit = int64(1<<53 - 1)
	words := labels(messages["en"])
	cases := []struct {
		name      string
		entries   []wire.MachineUsageEntry
		wantTone  string
		wantBadge string
	}{
		{
			name: "exact ninety",
			entries: []wire.MachineUsageEntry{
				{Engine: "codex", Model: "gpt-5", AgeMs: 1000, Input: 1_000_812_740_194_979, CacheRead: limit},
				{Engine: "codex", Model: "gpt-5", AgeMs: 2000, CacheRead: 9_007_314_661_754_811 - limit},
			},
			wantTone:  wire.TonePositive,
			wantBadge: words["at_target"],
		},
		{
			name: "just below ninety",
			entries: []wire.MachineUsageEntry{
				{Engine: "codex", Model: "gpt-5", AgeMs: 1000, Input: 1_000_894_700_678_521, CacheRead: limit},
				{Engine: "codex", Model: "gpt-5", AgeMs: 2000, CacheRead: 9_008_052_306_106_679 - limit},
			},
			wantTone:  wire.ToneDanger,
			wantBadge: words["below_target"],
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, e := range tc.entries {
				if e.Input < 0 || e.Input > limit || e.CacheRead < 0 || e.CacheRead > limit {
					t.Fatalf("fixture entry outside the hub's per-field contract: %+v", e)
				}
			}
			snapshot := &wire.MachineUsageSnapshot{Entries: tc.entries}
			v := view(wire.UIParams{Contribution: PageID, Locale: "en"}, snapshot, "")
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("marshal view: %v", err)
			}
			if err := wire.CheckViewJSON(raw); err != nil {
				t.Fatalf("CheckViewJSON: %v", err)
			}
			if len(v.Sections) < 2 || len(v.Sections[0].Items) != 3 {
				t.Fatalf("unexpected page shape: %+v", v.Sections)
			}
			if v.Sections[0].Items[0].Tone != tc.wantTone {
				t.Fatalf("metric tone = %q, want %q", v.Sections[0].Items[0].Tone, tc.wantTone)
			}
			if v.Sections[0].Items[0].Value != "90.0%" {
				t.Fatalf("metric value = %q, want rounded 90.0%%", v.Sections[0].Items[0].Value)
			}
			badge := v.Sections[0].Items[2].Badge
			if badge == nil || badge.Text != tc.wantBadge || badge.Tone != tc.wantTone {
				t.Fatalf("target badge = %+v, want %q/%q", badge, tc.wantBadge, tc.wantTone)
			}
			foundProgress := false
			for _, item := range v.Sections[1].Items {
				if item.Type == wire.ComponentProgress && item.Label == "codex" {
					foundProgress = true
					if item.Tone != tc.wantTone {
						t.Fatalf("engine progress tone = %q, want %q", item.Tone, tc.wantTone)
					}
				}
			}
			if !foundProgress {
				t.Fatal("engine progress component not rendered")
			}
		})
	}
}

func TestExact128BitAggregationAboveMaxInt64(t *testing.T) {
	const (
		schemaFieldMax = int64(1<<53 - 1)
		entryCount     = 2000
		perInput       = int64(1_000_000_000_000_000) // 1e15 <= 2^53-1
		perRead        = int64(9_000_000_000_000_000) // 9e15 <= 2^53-1; 2000*9e15 = 1.8e19 > MaxInt64
	)
	if perInput > schemaFieldMax || perRead > schemaFieldMax {
		t.Fatal("fixture exceeds machines.schema.json per-field limit")
	}
	words := labels(messages["en"])

	t.Run("exact ninety percent above MaxInt64 stays on track with accurate chart display", func(t *testing.T) {
		entries := make([]wire.MachineUsageEntry, entryCount)
		for i := range entries {
			entries[i] = wire.MachineUsageEntry{
				Engine:    wire.MachineUsageEngineCodex,
				Model:     wire.MachineUsageModelGpt5,
				AgeMs:     int64(i + 1),
				Input:     perInput,
				CacheRead: perRead,
			}
		}
		v := view(wire.UIParams{Contribution: PageID, Locale: "en"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, v)
		if got := v.Sections[0].Items[0].Value; got != "90.0%" {
			t.Fatalf("summary hit rate = %q, want 90.0%% (saturation would skew to 82.2%%)", got)
		}
		if got := v.Sections[0].Items[0].Tone; got != wire.TonePositive {
			t.Fatalf("summary tone = %q, want %q", got, wire.TonePositive)
		}
		if badge := v.Sections[0].Items[2].Badge; badge == nil || badge.Text != words["at_target"] || badge.Tone != wire.TonePositive {
			t.Fatalf("target badge = %+v, want %q/%q", badge, words["at_target"], wire.TonePositive)
		}
		chart := v.Sections[1].Items[0]
		if chart.Type != wire.ComponentChart || len(chart.Series) != 3 {
			t.Fatalf("unexpected chart component: %+v", chart)
		}
		if got := chart.Series[0].Points[0].Display; got != "2000000T" {
			t.Fatalf("fresh input display = %q, want 2000000T", got)
		}
		if got := chart.Series[2].Points[0].Display; got != "18000000T" {
			t.Fatalf("cache read display = %q, want 18000000T", got)
		}
	})

	t.Run("just below ninety percent above MaxInt64 reports below target", func(t *testing.T) {
		entries := make([]wire.MachineUsageEntry, entryCount)
		for i := range entries {
			entries[i] = wire.MachineUsageEntry{
				Engine:    wire.MachineUsageEngineCodex,
				Model:     wire.MachineUsageModelGpt5,
				AgeMs:     int64(i + 1),
				Input:     perInput,
				CacheRead: perRead,
			}
		}
		entries[0].Input++ // 1 token above exact 10% uncached share
		v := view(wire.UIParams{Contribution: PageID, Locale: "en"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, v)
		if got := v.Sections[0].Items[0].Tone; got != wire.ToneDanger {
			t.Fatalf("summary tone = %q, want %q", got, wire.ToneDanger)
		}
		if badge := v.Sections[0].Items[2].Badge; badge == nil || badge.Text != words["below_target"] || badge.Tone != wire.ToneDanger {
			t.Fatalf("target badge = %+v, want %q/%q", badge, words["below_target"], wire.ToneDanger)
		}
	})

	t.Run("input-heavy snapshot above MaxInt64 is not inflated by saturation", func(t *testing.T) {
		entries := make([]wire.MachineUsageEntry, entryCount)
		for i := range entries {
			entries[i] = wire.MachineUsageEntry{
				Engine:    wire.MachineUsageEngineAgy,
				Model:     wire.MachineUsageModelGemini25Pro,
				AgeMs:     int64(i + 1),
				Input:     perRead,  // 1.8e19 > MaxInt64
				CacheRead: perInput, // 2e18
			}
		}
		v := view(wire.UIParams{Contribution: PageID, Locale: "en"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, v)
		if got := v.Sections[0].Items[0].Value; got != "10.0%" {
			t.Fatalf("summary hit rate = %q, want 10.0%% (saturation would inflate to 17.8%%)", got)
		}
		if got := v.Sections[0].Items[0].Tone; got != wire.ToneDanger {
			t.Fatalf("summary tone = %q, want %q", got, wire.ToneDanger)
		}
	})

	t.Run("cold-wake input total above MaxInt64 renders accurately in detail table", func(t *testing.T) {
		gap := int64(60_000)
		entries := make([]wire.MachineUsageEntry, entryCount)
		for i := range entries {
			entries[i] = wire.MachineUsageEntry{
				Engine:    wire.MachineUsageEngineCodex,
				Model:     wire.MachineUsageModelGpt5,
				AgeMs:     int64(i + 1),
				GapMs:     &gap,
				Input:     perRead, // 2000 * 9e15 = 1.8e19
				CacheRead: 0,
			}
		}
		detail := view(wire.UIParams{Contribution: PageID, Locale: "en", State: "24h:detail"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, detail)
		row := detail.Sections[1].Items[0].Rows[0]
		if row[2] != "2000" || row[3] != "18000000T" {
			t.Fatalf("cold wake row = %v, want [codex gpt-5 2000 18000000T]", row)
		}
	})
}

func TestU128AtTargetAndFormattingProperty(t *testing.T) {
	const (
		seeds         = 16
		trialsPerSeed = 64
	)
	var atTargetTrue, atTargetFalse, hiLimbUsed, carryObserved int
	for seed := 1; seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(uint64(seed)*0x9e3779b97f4a7c15, uint64(seed)^0xbf58476d1ce4e5b9))
		for trial := 0; trial < trialsPerSeed; trial++ {
			var m metrics
			switch trial % 4 {
			case 0:
				baseHi := uint64(1 + rng.IntN(100))
				baseLo := rng.Uint64()
				m.input = u128{hi: baseHi, lo: baseLo}
				nine := new(big.Int).Mul(u128ToBig(m.input), big.NewInt(9))
				m.read = bigToU128(nine)
				if trial%8 == 4 {
					m.write = u128{lo: 1}
				}
			case 1:
				m.input = u128{hi: rng.Uint64(), lo: rng.Uint64()}
				m.write = u128{hi: rng.Uint64(), lo: rng.Uint64()}
				m.read = u128{hi: rng.Uint64(), lo: rng.Uint64()}
			case 2:
				m.input = u128{hi: 0, lo: math.MaxUint64 - uint64(rng.IntN(16))}
				m.write = u128{hi: 0, lo: uint64(rng.IntN(32))}
				m.read = u128{hi: 9, lo: math.MaxUint64 - uint64(rng.IntN(16))}
			default:
				extreme := []u128{
					{},
					{lo: 1},
					{hi: 0, lo: math.MaxInt64},
					{hi: 0, lo: math.MaxUint64},
					{hi: 1, lo: 0},
					{hi: math.MaxUint64, lo: math.MaxUint64},
				}
				m.input = extreme[rng.IntN(len(extreme))]
				m.write = extreme[rng.IntN(len(extreme))]
				m.read = extreme[rng.IntN(len(extreme))]
			}

			total := new(big.Int).Add(u128ToBig(m.input), u128ToBig(m.write))
			total.Add(total, u128ToBig(m.read))
			want := false
			if total.Sign() > 0 {
				lhs := new(big.Int).Mul(u128ToBig(m.read), big.NewInt(10))
				rhs := new(big.Int).Mul(total, big.NewInt(9))
				want = lhs.Cmp(rhs) >= 0
			}
			got := m.atTarget()
			if got != want {
				t.Fatalf("seed %d trial %d: atTarget(%+v) = %v, want %v", seed, trial, m, got, want)
			}
			if got {
				atTargetTrue++
			} else {
				atTargetFalse++
			}
			if m.input.hi > 0 || m.write.hi > 0 || m.read.hi > 0 {
				hiLimbUsed++
			}
			if total.BitLen() > 128 {
				carryObserved++
			}

			if ratio, ok := m.hit(); ok {
				if math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio < 0 || ratio > 1 {
					t.Fatalf("seed %d trial %d: hit(%+v) = %v out of [0,1]", seed, trial, m, ratio)
				}
			} else if total.Sign() > 0 {
				t.Fatalf("seed %d trial %d: hit(%+v) returned !ok for positive total", seed, trial, m)
			}

			for _, val := range []u128{m.input, m.write, m.read} {
				formatted := tokenCountU128(val)
				if formatted == "" || utf8.RuneCountInString(formatted) > chartLabelMost || !utf8.ValidString(formatted) {
					t.Fatalf("tokenCountU128(%+v) = %q invalid for chart display", val, formatted)
				}
				if strings.ContainsAny(strings.ToLower(formatted), "e+naninf-") {
					t.Fatalf("tokenCountU128(%+v) = %q has non-decimal format", val, formatted)
				}
			}
		}
	}
	if atTargetTrue == 0 || atTargetFalse == 0 || hiLimbUsed == 0 || carryObserved == 0 {
		t.Fatalf("vacuous u128 property: true=%d false=%d hi=%d carry=%d", atTargetTrue, atTargetFalse, hiLimbUsed, carryObserved)
	}

	for _, n := range []int64{0, 1, 999, 1000, 1250, 999_499, 999_500, 999_500_000, 999_500_000_000, math.MaxInt64} {
		if got, want := tokenCountU128(u128FromInt64(n)), tokenCount(n); got != want {
			t.Fatalf("tokenCountU128(%d) = %q, want %q", n, got, want)
		}
	}
}
