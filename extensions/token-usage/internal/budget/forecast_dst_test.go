package budget

import (
	"math"
	"testing"
	"time"
	_ "time/tzdata"
)

func mustLoadLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return l
}

func TestForecastRealCalendarPeriodLengths(t *testing.T) {
	ny := mustLoadLocation(t, "America/New_York")
	shanghai := mustLoadLocation(t, "Asia/Shanghai")
	havana := mustLoadLocation(t, "America/Havana")
	lordHowe := mustLoadLocation(t, "Australia/Lord_Howe")
	apia := mustLoadLocation(t, "Pacific/Apia")
	for _, tc := range []struct {
		name         string
		loc          *time.Location
		span         string
		now          time.Time
		wantLen      time.Duration
		wantElapsed  time.Duration
		wantFrom     string
		wantResetsOn string
	}{
		{
			"New York spring-forward day is 23 hours", ny, Daily,
			time.Date(2024, 3, 10, 12, 0, 0, 0, ny), 23 * time.Hour, 11 * time.Hour, "2024-03-10", "2024-03-11",
		},
		{
			"New York fall-back day is 25 hours", ny, Daily,
			time.Date(2024, 11, 3, 12, 0, 0, 0, ny), 25 * time.Hour, 13 * time.Hour, "2024-11-03", "2024-11-04",
		},
		{
			"New York week crossing spring-forward is 167 hours", ny, Weekly,
			time.Date(2024, 3, 8, 12, 0, 0, 0, ny), 167 * time.Hour, 108 * time.Hour, "2024-03-04", "2024-03-11",
		},
		{
			"New York week crossing fall-back is 169 hours", ny, Weekly,
			time.Date(2024, 11, 1, 12, 0, 0, 0, ny), 169 * time.Hour, 108 * time.Hour, "2024-10-28", "2024-11-04",
		},
		{
			"New York week after fall-back elapsed includes the extra hour", ny, Weekly,
			time.Date(2024, 11, 3, 12, 0, 0, 0, ny), 169 * time.Hour, 157 * time.Hour, "2024-10-28", "2024-11-04",
		},
		{
			"Shanghai has no daylight saving", shanghai, Daily,
			time.Date(2024, 3, 10, 12, 0, 0, 0, shanghai), 24 * time.Hour, 12 * time.Hour, "2024-03-10", "2024-03-11",
		},
		{
			"Shanghai week is 168 hours", shanghai, Weekly,
			time.Date(2024, 11, 3, 12, 0, 0, 0, shanghai), 168 * time.Hour, 156 * time.Hour, "2024-10-28", "2024-11-04",
		},
		{
			"UTC day is 24 hours", time.UTC, Daily,
			time.Date(2024, 3, 10, 12, 0, 0, 0, time.UTC), 24 * time.Hour, 12 * time.Hour, "2024-03-10", "2024-03-11",
		},
		{
			"UTC week is 168 hours", time.UTC, Weekly,
			time.Date(2024, 11, 3, 12, 0, 0, 0, time.UTC), 168 * time.Hour, 156 * time.Hour, "2024-10-28", "2024-11-04",
		},
		{
			"Havana skipped midnight starts at the clock jump", havana, Daily,
			time.Date(2024, 3, 10, 12, 0, 0, 0, havana), 23 * time.Hour, 11 * time.Hour, "2024-03-10", "2024-03-11",
		},
		{
			"Havana repeated midnight ends 25 hours later", havana, Daily,
			time.Date(2024, 11, 3, 12, 0, 0, 0, havana), 25 * time.Hour, 13 * time.Hour, "2024-11-03", "2024-11-04",
		},
		{
			"Lord Howe half-hour shift makes a 23.5 hour day", lordHowe, Daily,
			time.Date(2024, 10, 6, 12, 0, 0, 0, lordHowe), 23*time.Hour + 30*time.Minute, 11*time.Hour + 30*time.Minute, "2024-10-06", "2024-10-07",
		},
		{
			"Apia skipped date ends the day at the clock jump", apia, Daily,
			time.Date(2011, 12, 29, 12, 0, 0, 0, apia), 24 * time.Hour, 12 * time.Hour, "2011-12-29", "2011-12-31",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := periodFor(tc.now, tc.loc, tc.span)
			if got := w.end.Sub(w.start); got != tc.wantLen {
				t.Fatalf("period length = %v, want %v (start %v, end %v)", got, tc.wantLen, w.start, w.end)
			}
			if got := tc.now.Sub(w.start); got != tc.wantElapsed {
				t.Fatalf("elapsed = %v, want %v (start %v)", got, tc.wantElapsed, w.start)
			}
			if w.from != tc.wantFrom || w.resetsOn != tc.wantResetsOn {
				t.Fatalf("window labels = %q..%q, want %q..%q", w.from, w.resetsOn, tc.wantFrom, tc.wantResetsOn)
			}
			// The start instant must be the first instant of its local date.
			sy, sm, sd := w.start.In(tc.loc).Date()
			py, pm, pd := w.start.Add(-time.Nanosecond).In(tc.loc).Date()
			if time.Date(sy, sm, sd, 0, 0, 0, 0, time.UTC).After(tc.now) {
				t.Fatalf("start %v is after now %v", w.start, tc.now)
			}
			if time.Date(py, pm, pd, 0, 0, 0, 0, time.UTC).Equal(time.Date(sy, sm, sd, 0, 0, 0, 0, time.UTC)) {
				t.Fatalf("start %v is not the first instant of its local date", w.start)
			}
		})
	}
}

func TestForecastUsesRealCalendarDayLengths(t *testing.T) {
	ny := mustLoadLocation(t, "America/New_York")
	shanghai := mustLoadLocation(t, "Asia/Shanghai")

	t.Run("New York spring-forward day", func(t *testing.T) {
		now := time.Date(2024, 3, 10, 12, 0, 0, 0, ny)
		w := periodFor(now, ny, Daily)
		s := Budget{Span: Daily, Limit: 1000}.status(usageState("2024-03-10", 500), now, ny)
		if s.PaceStatus != PaceAtRisk {
			t.Fatalf("pace_status = %q, want %q (%+v)", s.PaceStatus, PaceAtRisk, s)
		}
		if s.PeriodElapsedRatio == nil || math.Abs(*s.PeriodElapsedRatio-11.0/23.0) > 1e-12 {
			t.Fatalf("period_elapsed_ratio = %v, want %v", s.PeriodElapsedRatio, 11.0/23.0)
		}
		if s.TokensPerHour == nil || *s.TokensPerHour != 46 {
			t.Fatalf("tokens_per_hour = %v, want 46", s.TokensPerHour)
		}
		if s.ProjectedTotal == nil || *s.ProjectedTotal != 1046 {
			t.Fatalf("projected_total = %v, want 1046 (23-hour period)", s.ProjectedTotal)
		}
		if s.ProjectedExhaustionAt != "2024-03-10T23:00:00-04:00" {
			t.Fatalf("projected_exhaustion_at = %q, want 2024-03-10T23:00:00-04:00", s.ProjectedExhaustionAt)
		}
		at := parseExhaustion(t, s)
		if !at.After(now) || !at.Before(w.end) {
			t.Fatalf("exhaustion %v outside (now %v, end %v)", at, now, w.end)
		}
	})

	t.Run("New York fall-back day", func(t *testing.T) {
		now := time.Date(2024, 11, 3, 12, 0, 0, 0, ny)
		w := periodFor(now, ny, Daily)
		onTrack := Budget{Span: Daily, Limit: 1000}.status(usageState("2024-11-03", 500), now, ny)
		if onTrack.PaceStatus != PaceOnTrack {
			t.Fatalf("pace_status = %q, want %q (%+v)", onTrack.PaceStatus, PaceOnTrack, onTrack)
		}
		if onTrack.PeriodElapsedRatio == nil || math.Abs(*onTrack.PeriodElapsedRatio-13.0/25.0) > 1e-12 {
			t.Fatalf("period_elapsed_ratio = %v, want %v", onTrack.PeriodElapsedRatio, 13.0/25.0)
		}
		if onTrack.TokensPerHour == nil || *onTrack.TokensPerHour != 39 {
			t.Fatalf("tokens_per_hour = %v, want 39", onTrack.TokensPerHour)
		}
		if onTrack.ProjectedTotal == nil || *onTrack.ProjectedTotal != 962 {
			t.Fatalf("projected_total = %v, want 962 (25-hour period)", onTrack.ProjectedTotal)
		}
		if onTrack.ProjectedExhaustionAt != "" {
			t.Fatalf("on_track has exhaustion time %q", onTrack.ProjectedExhaustionAt)
		}

		atRisk := Budget{Span: Daily, Limit: 1000}.status(usageState("2024-11-03", 600), now, ny)
		if atRisk.PaceStatus != PaceAtRisk {
			t.Fatalf("pace_status = %q, want %q (%+v)", atRisk.PaceStatus, PaceAtRisk, atRisk)
		}
		if atRisk.ProjectedTotal == nil || *atRisk.ProjectedTotal != 1154 {
			t.Fatalf("projected_total = %v, want 1154", atRisk.ProjectedTotal)
		}
		if atRisk.ProjectedExhaustionAt != "2024-11-03T20:40:00-05:00" {
			t.Fatalf("projected_exhaustion_at = %q, want 2024-11-03T20:40:00-05:00", atRisk.ProjectedExhaustionAt)
		}
		at := parseExhaustion(t, atRisk)
		if !at.After(now) || !at.Before(w.end) {
			t.Fatalf("exhaustion %v outside (now %v, end %v)", at, now, w.end)
		}
	})

	t.Run("New York week crossing spring-forward", func(t *testing.T) {
		now := time.Date(2024, 3, 8, 12, 0, 0, 0, ny)
		w := periodFor(now, ny, Weekly)
		s := Budget{Span: Weekly, Limit: 1000}.status(usageState("2024-03-08", 650), now, ny)
		if s.PaceStatus != PaceAtRisk {
			t.Fatalf("pace_status = %q, want %q (%+v)", s.PaceStatus, PaceAtRisk, s)
		}
		if s.PeriodElapsedRatio == nil || math.Abs(*s.PeriodElapsedRatio-108.0/167.0) > 1e-12 {
			t.Fatalf("period_elapsed_ratio = %v, want %v", s.PeriodElapsedRatio, 108.0/167.0)
		}
		if s.TokensPerHour == nil || *s.TokensPerHour != 7 {
			t.Fatalf("tokens_per_hour = %v, want 7", s.TokensPerHour)
		}
		// 650 * 167 / 108 rounds up to 1006; a hard-coded 168-hour week would give 1012.
		if s.ProjectedTotal == nil || *s.ProjectedTotal != 1006 {
			t.Fatalf("projected_total = %v, want 1006 (167-hour week)", s.ProjectedTotal)
		}
		at := parseExhaustion(t, s)
		want := time.Date(2024, 3, 11, 3, 9, 13, 846153846, time.UTC)
		if d := at.Sub(want); d < -time.Second || d > time.Second {
			t.Fatalf("exhaustion = %v, want within 1s of %v", at, want)
		}
		if !at.After(now) || !at.Before(w.end) {
			t.Fatalf("exhaustion %v outside (now %v, end %v)", at, now, w.end)
		}
	})

	t.Run("New York week crossing fall-back", func(t *testing.T) {
		now := time.Date(2024, 11, 1, 12, 0, 0, 0, ny)
		w := periodFor(now, ny, Weekly)
		s := Budget{Span: Weekly, Limit: 1000}.status(usageState("2024-11-01", 640), now, ny)
		if s.PaceStatus != PaceAtRisk {
			t.Fatalf("pace_status = %q, want %q (%+v)", s.PaceStatus, PaceAtRisk, s)
		}
		if s.PeriodElapsedRatio == nil || math.Abs(*s.PeriodElapsedRatio-108.0/169.0) > 1e-12 {
			t.Fatalf("period_elapsed_ratio = %v, want %v", s.PeriodElapsedRatio, 108.0/169.0)
		}
		if s.TokensPerHour == nil || *s.TokensPerHour != 6 {
			t.Fatalf("tokens_per_hour = %v, want 6", s.TokensPerHour)
		}
		// 640 * 169 / 108 rounds up to 1002; a hard-coded 168-hour week would wrongly say on_track (996).
		if s.ProjectedTotal == nil || *s.ProjectedTotal != 1002 {
			t.Fatalf("projected_total = %v, want 1002 (169-hour week)", s.ProjectedTotal)
		}
		if s.ProjectedExhaustionAt != "2024-11-03T23:45:00-05:00" {
			t.Fatalf("projected_exhaustion_at = %q, want 2024-11-03T23:45:00-05:00", s.ProjectedExhaustionAt)
		}
		at := parseExhaustion(t, s)
		if !at.After(now) || !at.Before(w.end) {
			t.Fatalf("exhaustion %v outside (now %v, end %v)", at, now, w.end)
		}
	})

	t.Run("Apia skipped date keeps a real day length and forecast", func(t *testing.T) {
		apia := mustLoadLocation(t, "Pacific/Apia")
		now := time.Date(2011, 12, 29, 12, 0, 0, 0, apia)
		w := periodFor(now, apia, Daily)
		if got := w.end.Sub(w.start); got != 24*time.Hour {
			t.Fatalf("day length across the skipped date = %v, want 24h", got)
		}
		if w.resetsOn != "2011-12-31" {
			t.Fatalf("resets_on = %q, want 2011-12-31", w.resetsOn)
		}
		s := Budget{Span: Daily, Limit: 1000}.status(usageState("2011-12-29", 600), now, apia)
		if s.PaceStatus != PaceAtRisk || s.ProjectedTotal == nil || *s.ProjectedTotal != 1200 {
			t.Fatalf("status = %+v, want at_risk projected 1200", s)
		}
		if s.PeriodElapsedRatio == nil || *s.PeriodElapsedRatio != 0.5 {
			t.Fatalf("period_elapsed_ratio = %v, want 0.5", s.PeriodElapsedRatio)
		}
		if s.ProjectedExhaustionAt != "2011-12-29T20:00:00-10:00" {
			t.Fatalf("projected_exhaustion_at = %q, want 2011-12-29T20:00:00-10:00", s.ProjectedExhaustionAt)
		}
		at := parseExhaustion(t, s)
		if !at.After(now) || !at.Before(w.end) {
			t.Fatalf("exhaustion %v outside (now %v, end %v)", at, now, w.end)
		}
	})

	t.Run("Shanghai and UTC keep 24-hour and 168-hour periods", func(t *testing.T) {
		for _, tc := range []struct {
			loc      *time.Location
			wantZone string
		}{{shanghai, "2024-03-10T20:00:00+08:00"}, {time.UTC, "2024-03-10T20:00:00Z"}} {
			now := time.Date(2024, 3, 10, 12, 0, 0, 0, tc.loc)
			s := Budget{Span: Daily, Limit: 1000}.status(usageState("2024-03-10", 600), now, tc.loc)
			if s.PaceStatus != PaceAtRisk || s.ProjectedTotal == nil || *s.ProjectedTotal != 1200 {
				t.Fatalf("%s: status = %+v, want at_risk projected 1200", tc.loc, s)
			}
			if s.PeriodElapsedRatio == nil || *s.PeriodElapsedRatio != 0.5 {
				t.Fatalf("%s: period_elapsed_ratio = %v, want 0.5", tc.loc, s.PeriodElapsedRatio)
			}
			if s.ProjectedExhaustionAt != tc.wantZone {
				t.Fatalf("%s: projected_exhaustion_at = %q, want %q", tc.loc, s.ProjectedExhaustionAt, tc.wantZone)
			}
			week := periodFor(now, tc.loc, Weekly)
			if got := week.end.Sub(week.start); got != 168*time.Hour {
				t.Fatalf("%s: week length = %v, want 168h", tc.loc, got)
			}
		}
	})

	t.Run("period boundaries follow the real calendar", func(t *testing.T) {
		start := time.Date(2024, 3, 10, 0, 0, 0, 0, ny)
		s := Budget{Span: Daily, Limit: 1000}.status(usageState("2024-03-10", 0), start, ny)
		if s.PaceStatus != PaceInsufficientData || s.PeriodElapsedRatio == nil || *s.PeriodElapsedRatio != 0 {
			t.Fatalf("at spring start: %+v", s)
		}
		end := time.Date(2024, 3, 11, 0, 0, 0, 0, ny)
		s = Budget{Span: Daily, Limit: 1000}.status(usageState("2024-03-11", 0), end, ny)
		if s.PaceStatus != PaceInsufficientData || s.PeriodElapsedRatio == nil || *s.PeriodElapsedRatio != 0 || s.ResetsOn != "2024-03-12" {
			t.Fatalf("at spring end: %+v", s)
		}
		// One second before the 167-hour week resets, the elapsed ratio is measured against 167 hours.
		weekEnd := time.Date(2024, 3, 11, 0, 0, 0, 0, ny)
		before := weekEnd.Add(-time.Second)
		s = Budget{Span: Weekly, Limit: 1000}.status(usageState("2024-03-10", 1), before, ny)
		want := (167*time.Hour - time.Second).Seconds() / (167 * time.Hour).Seconds()
		if s.PeriodElapsedRatio == nil || math.Abs(*s.PeriodElapsedRatio-want) > 1e-12 {
			t.Fatalf("one second before week reset: ratio = %v, want %v", s.PeriodElapsedRatio, want)
		}
		if s.PaceStatus != PaceOnTrack || s.ProjectedTotal == nil || *s.ProjectedTotal != 2 {
			t.Fatalf("one second before week reset: %+v", s)
		}
	})
}
