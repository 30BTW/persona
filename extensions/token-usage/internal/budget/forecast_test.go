package budget

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func usageState(date string, tokens int64) *store.State {
	return &store.State{Format: 1, Days: []store.Day{{
		Date:    date,
		Machine: "m-a",
		Buckets: []store.Bucket{{Model: "alpha", Input: tokens}},
	}}}
}

func ptrInt64(v int64) *int64 { return &v }

func parseExhaustion(t *testing.T, s Status) time.Time {
	t.Helper()
	if s.ProjectedExhaustionAt == "" {
		t.Fatal("projected_exhaustion_at is empty")
	}
	at, err := time.Parse(time.RFC3339, s.ProjectedExhaustionAt)
	if err != nil {
		t.Fatalf("projected_exhaustion_at %q: %v", s.ProjectedExhaustionAt, err)
	}
	return at
}

func TestForecastStatusTransitions(t *testing.T) {
	day := time.Date(2026, 11, 13, 0, 0, 0, 0, loc)
	at := func(h, m, s, ns int) time.Time {
		return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute +
			time.Duration(s)*time.Second + time.Duration(ns))
	}
	nextDay := time.Date(2026, 11, 14, 0, 0, 0, 0, loc)
	for _, tc := range []struct {
		name        string
		span        string
		limit, used int64
		now         time.Time
		date        string
		wantStatus  string
		wantRatio   float64
		wantTPH     *int64
		wantProj    *int64
		wantExhaust string
		wantResets  string
	}{
		{"before observation window with no usage", Daily, 1000, 0, at(0, 10, 0, 0), "2026-11-13", PaceInsufficientData, 10.0 / 1440.0, nil, nil, "", "2026-11-14"},
		{"before observation window with usage", Daily, 1000, 200, at(0, 10, 0, 0), "2026-11-13", PaceInsufficientData, 10.0 / 1440.0, nil, nil, "", "2026-11-14"},
		{"before observation window already over limit", Daily, 1000, 1000, at(0, 10, 0, 0), "2026-11-13", PaceExceeded, 10.0 / 1440.0, nil, nil, "", "2026-11-14"},
		{"at observation window boundary forecasts", Daily, 1000, 200, at(0, 30, 0, 0), "2026-11-13", PaceAtRisk, 0.5 / 24, ptrInt64(400), ptrInt64(9600), "2026-11-13T02:30:00+08:00", "2026-11-14"},
		{"on track", Daily, 1000, 400, at(12, 0, 0, 0), "2026-11-13", PaceOnTrack, 0.5, ptrInt64(34), ptrInt64(800), "", "2026-11-14"},
		{"projected exactly at limit is on track", Daily, 1000, 500, at(12, 0, 0, 0), "2026-11-13", PaceOnTrack, 0.5, ptrInt64(42), ptrInt64(1000), "", "2026-11-14"},
		{"used exactly at limit is exceeded", Daily, 1000, 1000, at(12, 0, 0, 0), "2026-11-13", PaceExceeded, 0.5, nil, nil, "", "2026-11-14"},
		{"zero usage after window is on track with zero", Daily, 1000, 0, at(12, 0, 0, 0), "2026-11-13", PaceOnTrack, 0.5, ptrInt64(0), ptrInt64(0), "", "2026-11-14"},
		{"period start with zero usage", Daily, 1000, 0, at(0, 0, 0, 0), "2026-11-13", PaceInsufficientData, 0, nil, nil, "", "2026-11-14"},
		{"period start already over limit", Daily, 1000, 1500, at(0, 0, 0, 0), "2026-11-13", PaceExceeded, 0, nil, nil, "", "2026-11-14"},
		{"period end rolls into the next day", Daily, 1000, 0, nextDay, "2026-11-14", PaceInsufficientData, 0, nil, nil, "", "2026-11-15"},
		{"weekly before observation window", Weekly, 1000, 100, time.Date(2026, 11, 9, 5, 59, 0, 0, loc), "2026-11-09", PaceInsufficientData, 359.0 / 10080.0, nil, nil, "", "2026-11-16"},
		{"weekly at observation window boundary", Weekly, 5000, 100, time.Date(2026, 11, 9, 6, 0, 0, 0, loc), "2026-11-09", PaceOnTrack, 6.0 / 168.0, ptrInt64(17), ptrInt64(2800), "", "2026-11-16"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Budget{Span: tc.span, Limit: tc.limit}.status(usageState(tc.date, tc.used), tc.now, loc)
			if s.PaceStatus != tc.wantStatus {
				t.Fatalf("pace_status = %q, want %q (%+v)", s.PaceStatus, tc.wantStatus, s)
			}
			if s.PeriodElapsedRatio == nil {
				t.Fatal("period_elapsed_ratio is nil")
			}
			if got := *s.PeriodElapsedRatio; math.Abs(got-tc.wantRatio) > 1e-9 {
				t.Fatalf("period_elapsed_ratio = %v, want %v", got, tc.wantRatio)
			}
			if tc.wantTPH == nil {
				if s.TokensPerHour != nil {
					t.Fatalf("tokens_per_hour = %d, want omitted", *s.TokensPerHour)
				}
			} else if s.TokensPerHour == nil || *s.TokensPerHour != *tc.wantTPH {
				t.Fatalf("tokens_per_hour = %v, want %d", s.TokensPerHour, *tc.wantTPH)
			}
			if tc.wantProj == nil {
				if s.ProjectedTotal != nil {
					t.Fatalf("projected_total = %d, want omitted", *s.ProjectedTotal)
				}
			} else if s.ProjectedTotal == nil || *s.ProjectedTotal != *tc.wantProj {
				t.Fatalf("projected_total = %v, want %d", s.ProjectedTotal, *tc.wantProj)
			}
			if s.ProjectedExhaustionAt != tc.wantExhaust {
				t.Fatalf("projected_exhaustion_at = %q, want %q", s.ProjectedExhaustionAt, tc.wantExhaust)
			}
			if s.ResetsOn != tc.wantResets {
				t.Fatalf("resets_on = %q, want %q", s.ResetsOn, tc.wantResets)
			}
		})
	}
}

// The weekly boundary case above checks the 6-hour minimum; fix its expected ratio here so a wrong denominator cannot
// hide behind a zero value.
func TestForecastWeeklyObservationBoundaryRatio(t *testing.T) {
	now := time.Date(2026, 11, 9, 6, 0, 0, 0, loc) // Monday 06:00, exactly six hours into the week
	s := Budget{Span: Weekly, Limit: 5000}.status(usageState("2026-11-09", 100), now, loc)
	if s.PaceStatus != PaceOnTrack {
		t.Fatalf("pace_status = %q, want %q", s.PaceStatus, PaceOnTrack)
	}
	if s.PeriodElapsedRatio == nil || math.Abs(*s.PeriodElapsedRatio-6.0/168.0) > 1e-9 {
		t.Fatalf("period_elapsed_ratio = %v, want %v", s.PeriodElapsedRatio, 6.0/168.0)
	}
	// 100 tokens in 6 hours is 16.67/hour, rounded up to 17; projected to 168 hours is 2800.
	if s.TokensPerHour == nil || *s.TokensPerHour != 17 {
		t.Fatalf("tokens_per_hour = %v, want 17", s.TokensPerHour)
	}
	if s.ProjectedTotal == nil || *s.ProjectedTotal != 2800 {
		t.Fatalf("projected_total = %v, want 2800", s.ProjectedTotal)
	}
	if s.ProjectedExhaustionAt != "" {
		t.Fatalf("on_track has exhaustion time %q", s.ProjectedExhaustionAt)
	}
}

func TestForecastExhaustionClampsStrictlyInsidePeriod(t *testing.T) {
	day := time.Date(2026, 11, 13, 0, 0, 0, 0, loc)
	end := day.Add(24 * time.Hour)
	for _, tc := range []struct {
		name  string
		now   time.Time
		limit int64
		used  int64
	}{
		{"one second before reset", end.Add(-time.Second), 1_000_000_000_000_000, 999_999_999_999_999},
		{"half a second before reset", end.Add(-500 * time.Millisecond), 1_000_000_000_000_000, 999_999_999_999_999},
		{"with sub-second now", day.Add(12*time.Hour + 123456789*time.Nanosecond), 1000, 999},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Budget{Span: Daily, Limit: tc.limit}.status(usageState("2026-11-13", tc.used), tc.now, loc)
			if s.PaceStatus != PaceAtRisk {
				t.Fatalf("pace_status = %q, want %q (%+v)", s.PaceStatus, PaceAtRisk, s)
			}
			if s.ProjectedTotal == nil || *s.ProjectedTotal <= tc.limit {
				t.Fatalf("projected_total = %v, want > %d", s.ProjectedTotal, tc.limit)
			}
			at := parseExhaustion(t, s)
			if !at.After(tc.now) {
				t.Fatalf("projected_exhaustion_at %v is not after now %v", at, tc.now)
			}
			if !at.Before(end) {
				t.Fatalf("projected_exhaustion_at %v is not before period end %v", at, end)
			}
		})
	}
}

func TestForecastFinalNanosecondOmitsProjection(t *testing.T) {
	day := time.Date(2026, 11, 13, 0, 0, 0, 0, loc)
	end := day.Add(24 * time.Hour)

	// One nanosecond before reset with a huge limit: the exact projection crosses the limit, but no
	// nanosecond-resolution time lies strictly inside (now, end), so the forecast is withheld instead of
	// reporting at_risk without an exhaustion time.
	limit := int64(1_000_000_000_000_000)
	s := Budget{Span: Daily, Limit: limit}.status(usageState("2026-11-13", limit-1), end.Add(-time.Nanosecond), loc)
	if s.PaceStatus != PaceInsufficientData {
		t.Fatalf("pace_status = %q, want %q (%+v)", s.PaceStatus, PaceInsufficientData, s)
	}
	if s.TokensPerHour != nil || s.ProjectedTotal != nil || s.ProjectedExhaustionAt != "" {
		t.Fatalf("final-nanosecond forecast kept projection fields: %+v", s)
	}
	if s.PeriodElapsedRatio == nil || *s.PeriodElapsedRatio <= 0.999999 {
		t.Fatalf("period_elapsed_ratio = %v, want close to 1", s.PeriodElapsedRatio)
	}
	if s.Balance == nil || s.Remaining != 1 || s.OverBy != 0 {
		t.Fatalf("balance = %+v, want remaining 1", s.Balance)
	}

	// Two nanoseconds before reset still has a representable instant strictly inside (now, end).
	s = Budget{Span: Daily, Limit: limit}.status(usageState("2026-11-13", limit-1), end.Add(-2*time.Nanosecond), loc)
	if s.PaceStatus != PaceAtRisk {
		t.Fatalf("two nanoseconds before reset: pace_status = %q, want %q", s.PaceStatus, PaceAtRisk)
	}
	at := parseExhaustion(t, s)
	now := end.Add(-2 * time.Nanosecond)
	if !at.After(now) || !at.Before(end) {
		t.Fatalf("exhaustion %v outside (now %v, end %v)", at, now, end)
	}

	// Small usage one nanosecond before reset stays on track with its ordinary projection.
	s = Budget{Span: Daily, Limit: 1000}.status(usageState("2026-11-13", 1), end.Add(-time.Nanosecond), loc)
	if s.PaceStatus != PaceOnTrack || s.ProjectedTotal == nil || *s.ProjectedTotal != 2 {
		t.Fatalf("small usage at final nanosecond: %+v", s)
	}
}

func TestForecastLargeCountsDoNotWrap(t *testing.T) {
	day := time.Date(2026, 11, 13, 0, 0, 0, 0, loc)
	noon := day.Add(12 * time.Hour)
	half := int64(math.MaxInt64 / 2)

	// Half of MaxInt64 at noon doubles to MaxInt64-1, exactly within a MaxInt64 limit.
	s := Budget{Span: Daily, Limit: math.MaxInt64}.status(usageState("2026-11-13", half), noon, loc)
	if s.PaceStatus != PaceOnTrack {
		t.Fatalf("pace_status = %q, want %q (%+v)", s.PaceStatus, PaceOnTrack, s)
	}
	if s.ProjectedTotal == nil || *s.ProjectedTotal != math.MaxInt64-1 {
		t.Fatalf("projected_total = %v, want %d", s.ProjectedTotal, int64(math.MaxInt64-1))
	}
	if s.TokensPerHour == nil || *s.TokensPerHour <= 0 || *s.TokensPerHour != 384307168202282326 {
		t.Fatalf("tokens_per_hour = %v, want 384307168202282326", s.TokensPerHour)
	}

	// The same usage against a slightly smaller limit is at risk without wrapping.
	s = Budget{Span: Daily, Limit: math.MaxInt64 - 1000}.status(usageState("2026-11-13", half), noon, loc)
	if s.PaceStatus != PaceAtRisk {
		t.Fatalf("pace_status = %q, want %q (%+v)", s.PaceStatus, PaceAtRisk, s)
	}
	if s.ProjectedTotal == nil || *s.ProjectedTotal != math.MaxInt64-1 {
		t.Fatalf("projected_total = %v, want %d", s.ProjectedTotal, int64(math.MaxInt64-1))
	}
	at := parseExhaustion(t, s)
	if !at.After(noon) || !at.Before(day.Add(24*time.Hour)) {
		t.Fatalf("projected_exhaustion_at %v outside (noon, end)", at)
	}

	// A projection past MaxInt64 saturates in the reported total but is still at_risk, even at a MaxInt64 limit.
	s = Budget{Span: Daily, Limit: math.MaxInt64}.status(usageState("2026-11-13", 5_000_000_000_000_000_000), day.Add(30*time.Minute), loc)
	if s.PaceStatus != PaceAtRisk {
		t.Fatalf("saturated pace_status = %q, want %q", s.PaceStatus, PaceAtRisk)
	}
	if s.ProjectedTotal == nil || *s.ProjectedTotal != math.MaxInt64 {
		t.Fatalf("projected_total = %v, want saturated MaxInt64", s.ProjectedTotal)
	}
	if s.TokensPerHour == nil || *s.TokensPerHour != math.MaxInt64 {
		t.Fatalf("tokens_per_hour = %v, want saturated MaxInt64", s.TokensPerHour)
	}
	at = parseExhaustion(t, s)
	if !at.After(day.Add(30*time.Minute)) || !at.Before(day.Add(24*time.Hour)) {
		t.Fatalf("saturated at_risk exhaustion %v outside (now, end)", at)
	}

	// Exactly MaxInt64 tokens is exceeded without wrapping.
	s = Budget{Span: Daily, Limit: math.MaxInt64}.status(usageState("2026-11-13", math.MaxInt64), noon, loc)
	if s.PaceStatus != PaceExceeded {
		t.Fatalf("pace_status = %q, want %q", s.PaceStatus, PaceExceeded)
	}
	if s.ProjectedTotal != nil || s.TokensPerHour != nil || s.ProjectedExhaustionAt != "" {
		t.Fatalf("exceeded budget kept forecast fields: %+v", s)
	}
}

func TestForecastMaxInt64LimitComparesExactProjection(t *testing.T) {
	day := time.Date(2026, 11, 13, 0, 0, 0, 0, loc)
	now := day.Add(30 * time.Minute)
	used := int64(math.MaxInt64 / 4)
	s := Budget{Span: Daily, Limit: math.MaxInt64}.status(usageState("2026-11-13", used), now, loc)
	if s.PaceStatus != PaceAtRisk {
		t.Fatalf("pace_status = %q, want %q (%+v)", s.PaceStatus, PaceAtRisk, s)
	}
	if s.ProjectedTotal == nil || *s.ProjectedTotal != math.MaxInt64 {
		t.Fatalf("projected_total = %v, want saturated MaxInt64", s.ProjectedTotal)
	}
	if s.TokensPerHour == nil || *s.TokensPerHour != 2*used {
		t.Fatalf("tokens_per_hour = %v, want %d", s.TokensPerHour, 2*used)
	}
	if s.Balance == nil || s.Remaining != math.MaxInt64-used || s.OverBy != 0 {
		t.Fatalf("balance = %+v, want remaining %d", s.Balance, int64(math.MaxInt64-used))
	}
	at := parseExhaustion(t, s)
	// 30 minutes with a quarter of MaxInt64 used exhausts at start + 30m * MaxInt64/used, about 02:00:00.000000002.
	want := day.Add(2 * time.Hour)
	if d := at.Sub(want); d < -time.Second || d > time.Second {
		t.Fatalf("projected_exhaustion_at = %v, want within 1s of %v", at, want)
	}
	if !at.After(now) || !at.Before(day.Add(24*time.Hour)) {
		t.Fatalf("projected_exhaustion_at %v outside (now, end)", at)
	}
}

func TestForecastOmitsUnreliableUsage(t *testing.T) {
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, loc)
	overflow := &store.State{Format: 1, Days: []store.Day{{
		Date:    "2026-11-13",
		Machine: "m-a",
		Buckets: []store.Bucket{
			{Model: "alpha", Input: math.MaxInt64},
			{Model: "alpha", Input: 1},
		},
	}}}
	negative := &store.State{Format: 1, Days: []store.Day{{
		Date:    "2026-11-13",
		Machine: "m-a",
		Buckets: []store.Bucket{{Model: "alpha", Input: -1}},
	}}}
	for name, st := range map[string]*store.State{"overflow": overflow, "negative": negative} {
		t.Run(name, func(t *testing.T) {
			s := Budget{Span: Daily, Limit: 1000}.status(st, now, loc)
			if s.Balance != nil {
				t.Fatalf("unreliable usage reported a balance: %+v", s.Balance)
			}
			if s.PaceStatus != "" || s.PeriodElapsedRatio != nil || s.TokensPerHour != nil ||
				s.ProjectedTotal != nil || s.ProjectedExhaustionAt != "" {
				t.Fatalf("unreliable usage kept forecast fields: %+v", s)
			}
		})
	}
}

func TestForecastJSONContractAndBudgetFileCompatibility(t *testing.T) {
	day := time.Date(2026, 11, 13, 0, 0, 0, 0, loc)
	status := func(limit, used int64, now time.Time) map[string]any {
		t.Helper()
		s := Budget{Span: Daily, Limit: limit}.status(usageState("2026-11-13", used), now, loc)
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	exceeded := status(1000, 1200, day.Add(12*time.Hour))
	for _, key := range []string{"budget", "used", "ratio", "resets_on", "remaining", "over_by", "pace_status", "period_elapsed_ratio"} {
		if _, ok := exceeded[key]; !ok {
			t.Errorf("exceeded status missing legacy or pace key %q: %v", key, exceeded)
		}
	}
	for _, key := range []string{"tokens_per_hour", "projected_total", "projected_exhaustion_at"} {
		if _, ok := exceeded[key]; ok {
			t.Errorf("exceeded status should omit %q: %v", key, exceeded)
		}
	}

	insufficient := status(1000, 100, day.Add(10*time.Minute))
	if _, ok := insufficient["pace_status"]; !ok || insufficient["pace_status"] != PaceInsufficientData {
		t.Fatalf("insufficient status = %v", insufficient)
	}
	if _, ok := insufficient["period_elapsed_ratio"]; !ok {
		t.Fatalf("insufficient status missing period_elapsed_ratio: %v", insufficient)
	}
	for _, key := range []string{"tokens_per_hour", "projected_total", "projected_exhaustion_at"} {
		if _, ok := insufficient[key]; ok {
			t.Errorf("insufficient status should omit %q: %v", key, insufficient)
		}
	}

	onTrack := status(1000, 400, day.Add(12*time.Hour))
	if onTrack["pace_status"] != PaceOnTrack || onTrack["tokens_per_hour"] == nil || onTrack["projected_total"] == nil {
		t.Fatalf("on_track status = %v", onTrack)
	}
	if _, ok := onTrack["projected_exhaustion_at"]; ok {
		t.Errorf("on_track status should omit projected_exhaustion_at: %v", onTrack)
	}

	atRisk := status(1000, 900, day.Add(12*time.Hour))
	if atRisk["pace_status"] != PaceAtRisk || atRisk["projected_exhaustion_at"] == nil || atRisk["projected_total"] == nil {
		t.Fatalf("at_risk status = %v", atRisk)
	}

	// A period-start ratio of zero is still reported, not dropped by omitempty.
	zeroRatio := status(1000, 0, day)
	if _, ok := zeroRatio["period_elapsed_ratio"]; !ok {
		t.Fatalf("period_elapsed_ratio was omitted at zero: %v", zeroRatio)
	}

	// budgets.json keeps only the limit and span; reading statuses never rewrites the file.
	dir := t.TempDir()
	f := Open(dir)
	if err := f.Set(Budget{Span: Daily, Model: "alpha", Limit: 1000}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(before, &saved); err != nil {
		t.Fatal(err)
	}
	for key := range saved {
		if key != "format" && key != "budgets" && key != "sent" {
			t.Errorf("budgets.json gained unexpected key %q", key)
		}
	}
	budgets := saved["budgets"].([]any)
	budgetRow := budgets[0].(map[string]any)
	for key := range budgetRow {
		if key != "model" && key != "span" && key != "limit" {
			t.Errorf("budget entry gained unexpected key %q", key)
		}
	}
	if _, err := f.Statuses(usageState("2026-11-13", 900), day.Add(12*time.Hour), loc); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("reading statuses changed budgets.json:\nbefore %s\nafter %s", before, after)
	}
}
