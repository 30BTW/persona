package cachemonitor

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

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
			m:            metrics{steps: 2, input: 1_000_812_740_194_979, read: 9_007_314_661_754_811},
			wantAtTarget: true,
			wantValue:    "90.0%",
		},
		{
			name:         "just below ninety percent above 2^53",
			m:            metrics{steps: 2, input: 1_000_894_700_678_521, read: 9_008_052_306_106_679},
			wantAtTarget: false,
			wantValue:    "90.0%", // one-decimal rounding shows 90.0% while the exact ratio is below the target
		},
		{
			name:         "exact ninety percent with cache write",
			m:            metrics{steps: 1, input: 50, write: 50, read: 900},
			wantAtTarget: true,
			wantValue:    "90.0%",
		},
		{
			name:         "below ninety percent with cache write",
			m:            metrics{steps: 1, input: 50, write: 51, read: 900},
			wantAtTarget: false,
			wantValue:    "89.9%",
		},
		{
			name:         "all cached at max int64",
			m:            metrics{steps: 1, read: math.MaxInt64},
			wantAtTarget: true,
			wantValue:    "100.0%",
		},
		{
			name:         "none cached at max int64",
			m:            metrics{steps: 1, input: math.MaxInt64},
			wantAtTarget: false,
			wantValue:    "0.0%",
		},
		{
			name:         "one third at max int64",
			m:            metrics{steps: 3, input: math.MaxInt64, write: math.MaxInt64, read: math.MaxInt64},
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
		{steps: 1},
		{steps: 1, input: -1, read: 100},
		{steps: 1, write: -1, read: 100},
		{steps: 1, read: -1},
		{steps: 1, input: math.MinInt64},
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
