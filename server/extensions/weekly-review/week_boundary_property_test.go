package weeklyreview

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func testZones(t *testing.T) []*time.Location {
	t.Helper()
	names := []string{
		"America/Havana", "America/Santiago", "Africa/Cairo", "Asia/Beirut",
		"America/New_York", "Europe/Berlin", "Australia/Sydney", "UTC", "Asia/Tokyo",
	}
	zones := make([]*time.Location, 0, len(names))
	for _, name := range names {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatalf("load zone %s: %v", name, err)
		}
		zones = append(zones, loc)
	}
	return zones
}

// isoWeekday converts time.Weekday to ISO 1=Monday..7=Sunday, the convention dueIn takes.
func isoWeekday(d time.Weekday) int {
	if d == time.Sunday {
		return 7
	}
	return int(d)
}

// TestWeekBoundaryAcrossSpringForward pins the fixed counterexamples for the
// midnight-DST week arithmetic: a Sunday spring-forward must not resolve to
// Saturday, and the review window still spans seven civil dates.
func TestWeekBoundaryAcrossSpringForward(t *testing.T) {
	santiago, _ := time.LoadLocation("America/Santiago")
	havana, _ := time.LoadLocation("America/Havana")

	// Wednesday before the Sunday 2026-09-06 spring-forward in Santiago: Sunday 17:00 stays on Sunday.
	wed := time.Date(2026, 9, 2, 12, 0, 0, 0, santiago)
	due := dueIn(wed, santiago, 7, 17*60)
	if want := time.Date(2026, 9, 6, 17, 0, 0, 0, santiago); !due.Equal(want) {
		t.Fatalf("Sunday due = %s, want %s", due.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	// At midnight on the skipped night the first valid instant is 01:00, still Sunday.
	sunMorning := time.Date(2026, 9, 6, 10, 0, 0, 0, santiago)
	if got := dueIn(sunMorning, santiago, 7, 0).Format(time.RFC3339); got != "2026-09-06T01:00:00-03:00" {
		t.Fatalf("midnight gap due = %q, want 2026-09-06T01:00:00-03:00", got)
	}

	// Havana window ending Saturday 2026-03-14 17:00 starts on the spring-forward Monday 2026-03-08.
	end := time.Date(2026, 3, 14, 17, 0, 0, 0, havana)
	from, to, id, _ := windowAt(end, havana)
	if from.Format(time.RFC3339) != "2026-03-08T01:00:00-04:00" || to.Format(time.RFC3339) != "2026-03-14T17:00:00-04:00" {
		t.Fatalf("window from=%s to=%s", from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	if id.String() != "2026-W11" {
		t.Fatalf("window id=%q want 2026-W11", id.String())
	}
	dates := civilDatesBetween(from, to.Add(-time.Nanosecond))
	if len(dates) != 7 {
		t.Fatalf("window covers %d civil dates %v, want 7", len(dates), dates)
	}
	if dates[0].Weekday() != time.Sunday || dates[6].Weekday() != time.Saturday {
		t.Fatalf("window boundaries %v..%v are not Sunday..Saturday", dates[0], dates[6])
	}
}

// civilDatesBetween returns the distinct UTC civil dates from first through last.
func civilDatesBetween(first, last time.Time) []time.Time {
	first = civilDate(first)
	last = civilDate(last)
	var dates []time.Time
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		dates = append(dates, d)
	}
	return dates
}

// TestWeekBoundaryRapidDSTArithmetic checks dayStart/civilDate/windowAt/dueIn
// invariants over bounded instants and zones that include midnight DST jumps.
func TestWeekBoundaryRapidDSTArithmetic(t *testing.T) {
	zones := testZones(t)
	rapid.Check(t, func(rt *rapid.T) {
		loc := rapid.SampledFrom(zones).Draw(rt, "zone")
		dayOffset := rapid.IntRange(0, 2190).Draw(rt, "day_offset")
		hour := rapid.IntRange(0, 23).Draw(rt, "hour")
		minute := rapid.IntRange(0, 59).Draw(rt, "minute")
		weekday := rapid.IntRange(1, 7).Draw(rt, "weekday")
		minutesOfDay := rapid.IntRange(0, 24*60-1).Draw(rt, "minutes_of_day")

		base := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
		now := base.AddDate(0, 0, dayOffset).Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute).In(loc)
		y, m, d := now.Date()

		// civilDate preserves the local calendar date as UTC midnight.
		cd := civilDate(now)
		cy, cm, cdDay := cd.Date()
		if cy != y || cm != m || cdDay != d || cd.Hour() != 0 || cd.Minute() != 0 {
			rt.Fatalf("civilDate(%s) = %s", now.Format(time.RFC3339), cd.Format(time.RFC3339))
		}

		// dayStart is the earliest valid instant of that civil date in the zone.
		start := dayStart(y, m, d, loc)
		sy, sm, sd := start.In(loc).Date()
		if sy != y || sm != m || sd != d {
			rt.Fatalf("dayStart(%04d-%02d-%02d) = %s resolves to %s", y, m, d, start.Format(time.RFC3339), start.In(loc).Format(time.RFC3339))
		}
		prev := start.Add(-time.Second).In(loc)
		py, pm, pd := prev.Date()
		if py == y && pm == m && pd == d {
			rt.Fatalf("dayStart %s is not the first instant of %04d-%02d-%02d (previous second still same date)", start.Format(time.RFC3339), y, m, d)
		}

		// windowAt returns the seven civil dates ending at the truncated end (the review week is a trailing
		// 7-day window), while its id is the ISO week of its last instant.
		from, to, id, isoWeek := windowAt(now, loc)
		last := to.Add(-time.Nanosecond)
		ly, lm, ld := last.In(loc).Date()
		lastISOYear, lastISOWeek := last.ISOWeek()
		if isoWeek != lastISOWeek {
			rt.Fatalf("returned week %d != ISO week %d", isoWeek, lastISOWeek)
		}
		if id.String() != fmt.Sprintf("%04d-W%02d", lastISOYear, lastISOWeek) {
			rt.Fatalf("id %q does not match %04d-W%02d", id.String(), lastISOYear, lastISOWeek)
		}
		if !from.Equal(dayStart(ly, lm, ld-(windowDays-1), loc)) {
			rt.Fatalf("window from %s is not dayStart %d days before ending %s", from.Format(time.RFC3339), windowDays-1, last.Format(time.RFC3339))
		}
		dates := civilDatesBetween(from, last)
		if len(dates) != windowDays {
			rt.Fatalf("window has %d civil dates, want %d: %v", len(dates), windowDays, dates)
		}
		wantLast := civilDate(last)
		if !dates[len(dates)-1].Equal(wantLast) {
			rt.Fatalf("window ends %s, want %s", dates[len(dates)-1].Format(time.RFC3339), wantLast.Format(time.RFC3339))
		}
		for i := 1; i < len(dates); i++ {
			if !dates[i].Equal(dates[i-1].AddDate(0, 0, 1)) {
				rt.Fatalf("window dates not consecutive: %v", dates)
			}
		}

		// dueIn resolves the requested ISO weekday within the same Monday-based week as now.
		due := dueIn(now, loc, weekday, minutesOfDay)
		if isoWeekday(due.In(loc).Weekday()) != weekday {
			rt.Fatalf("due %s weekday %d != %d", due.Format(time.RFC3339), isoWeekday(due.In(loc).Weekday()), weekday)
		}
		nowISOYear, nowISOWeek := now.ISOWeek()
		dueISOYear, dueISOWeek := due.In(loc).ISOWeek()
		if dueISOYear != nowISOYear || dueISOWeek != nowISOWeek {
			rt.Fatalf("due %s falls in week %04d-W%02d, want %04d-W%02d", due.Format(time.RFC3339), dueISOYear, dueISOWeek, nowISOYear, nowISOWeek)
		}
		dueStart := dayStart(due.Year(), due.Month(), due.Day(), loc)
		if due.Before(dueStart) {
			rt.Fatalf("due %s precedes its own day start %s", due.Format(time.RFC3339), dueStart.Format(time.RFC3339))
		}
		// The schedule's previous-week fallback (dayStart(now-7d)) lands seven civil days earlier.
		prevWeek := dayStart(y, m, d-7, loc)
		prevDue := dueIn(prevWeek, loc, weekday, minutesOfDay)
		if delta := civilDate(prevDue).Sub(civilDate(due)); delta != -7*24*time.Hour {
			rt.Fatalf("previous-week due date delta %v, want -7d (due=%s prev=%s)", delta, due.Format(time.RFC3339), prevDue.Format(time.RFC3339))
		}
	})
}
