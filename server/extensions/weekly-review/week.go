package weeklyreview

import (
	"fmt"
	"time"
)

const windowDays = 7

const scheduledLate = 12 * time.Hour

// location is the zone the manager names. While the user's zone is unset or invalid, the manager omits Hub.Timezone
// (extmgr userWireTZName); an empty or unloadable name reads UTC, the hub's zone, while "Local" from an older manager
// still loads the process's local zone.
func location(name string) *time.Location {
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}

func zoneOrUTC(loc *time.Location) *time.Location {
	if loc == nil {
		return time.UTC
	}
	return loc
}

// dayStart returns the earliest valid instant on the local civil date (year, month, day) in loc.
// In zones where DST springs forward at midnight (such as America/Havana or America/Santiago),
// time.Date at 00:00 can resolve backwards into the previous civil day at 23:00; advancing to the
// zone transition yields the true first instant of the target civil date.
func dayStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	loc = zoneOrUTC(loc)
	civil := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	y, m, d := civil.Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if start.Year() != y || start.Month() != m || start.Day() != d {
		if _, end := start.ZoneBounds(); !end.IsZero() {
			if next := end.In(loc); next.Year() == y && next.Month() == m && next.Day() == d {
				return next
			}
		}
	}
	return start
}

// civilDate carries a timestamp's calendar components at UTC midnight. Keeping
// the civil date in UTC makes AddDate perform plain calendar arithmetic that is
// unaffected by a zone DST transition; callers resolve a real local instant with
// dayStart when the value is later placed back in the zone.
func civilDate(at time.Time) time.Time {
	return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
}

type weekWindow struct {
	from, to    time.Time
	first, last time.Time // civil dates normalized to midnight UTC for calendar arithmetic only
	cutoff      int       // minutes into the final date, including 1440 at midnight
}

func isoWeek(at time.Time) reviewID {
	year, w := at.ISOWeek()
	return weekID(fmt.Sprintf("%04d-W%02d", year, w))
}

// Keep the offsets in the stored timestamps. Reinterpreting saved data in
// today's home zone could move a review to the following day or ISO year.
// A midnight spring-forward gap starts the civil day at 01:00 local instead
// of 00:00, so the first instant may be 01:00, and a week ending at that
// spring-forward transition closes the preceding civil day at cutoff 1440.
// Conversely, a week ending at the repeated 00:00 of a midnight fall-back
// closes the first hour of that seventh civil day with cutoff 0.
func savedWindow(data reviewData) (weekWindow, bool) {
	from, fromErr := time.Parse(time.RFC3339, data.From)
	to, toErr := time.Parse(time.RFC3339, data.To)
	if fromErr != nil || toErr != nil || !to.After(from) || from.Hour() > 1 || from.Minute() != 0 ||
		from.Second() != 0 || from.Nanosecond() != 0 || to.Second() != 0 || to.Nanosecond() != 0 {
		return weekWindow{}, false
	}
	first := civilDate(from)
	last := civilDate(to.Add(-time.Nanosecond))
	cutoff := to.Hour()*60 + to.Minute()
	_, fromOffset := from.Zone()
	_, toOffset := to.Zone()
	if cutoff == 0 {
		if from.Hour() == 0 && first.AddDate(0, 0, windowDays-2).Equal(last) && fromOffset-toOffset == 3600 {
			last = civilDate(to)
		} else {
			cutoff = 1440
		}
	} else if from.Hour() == 0 && to.Hour() == 1 && to.Minute() == 0 && first.AddDate(0, 0, windowDays).Equal(last) && toOffset-fromOffset == 3600 {
		last = last.AddDate(0, 0, -1)
		cutoff = 1440
	}
	if !first.AddDate(0, 0, windowDays-1).Equal(last) || isoWeek(last) != data.ID {
		return weekWindow{}, false
	}
	return weekWindow{from: from, to: to, first: first, last: last, cutoff: cutoff}, true
}

func windowAt(end time.Time, loc *time.Location) (from, to time.Time, id reviewID, week int) {
	loc = zoneOrUTC(loc)
	to = end.In(loc).Truncate(time.Minute)
	last := to.Add(-time.Nanosecond)
	from = dayStart(last.Year(), last.Month(), last.Day()-(windowDays-1), loc)
	year, week := last.ISOWeek()
	return from, to, weekID(fmt.Sprintf("%04d-W%02d", year, week)), week
}

// preparedWindow resolves the stored review window for preparation in the current home
// zone. The stored timestamps keep the offsets they were created with, so a review begun
// before a zone change is rebuilt from its end instant in loc: its start moves to the
// local day boundary and its timestamps are rewritten to match. A window whose ISO week
// changed or whose timestamps do not describe a seven-day week cannot be prepared.
func preparedWindow(data reviewData, loc *time.Location) (from, to time.Time, moved, ok bool) {
	stored, valid := savedWindow(data)
	if !valid {
		return time.Time{}, time.Time{}, false, false
	}
	loc = zoneOrUTC(loc)
	from, to = stored.from.In(loc), stored.to.In(loc)
	expectedFrom, expectedTo, expectedID, _ := windowAt(to, loc)
	if !expectedTo.Equal(to) || expectedID != data.ID || expectedFrom.In(loc).Hour() > 1 {
		return time.Time{}, time.Time{}, false, false
	}
	first := civilDate(expectedFrom.In(loc))
	last := civilDate(expectedTo.Add(-time.Nanosecond).In(loc))
	cutoff := expectedTo.In(loc).Hour()*60 + expectedTo.In(loc).Minute()
	if civilDate(expectedTo.In(loc)).After(last) {
		cutoff = 1440
	}
	if expectedFrom.Equal(from) && first.Equal(stored.first) && last.Equal(stored.last) && cutoff == stored.cutoff {
		return from, to, false, true
	}
	return expectedFrom, expectedTo, true, true
}

func dueIn(now time.Time, loc *time.Location, weekday, minutes int) time.Time {
	loc = zoneOrUTC(loc)
	local := now.In(loc)
	back := (int(local.Weekday()) + 6) % 7
	day := civilDate(local).AddDate(0, 0, -back+weekday-1)
	due := time.Date(day.Year(), day.Month(), day.Day(), minutes/60, minutes%60, 0, 0, loc)
	if due.Year() != day.Year() || due.Month() != day.Month() || due.Day() != day.Day() || due.Hour()*60+due.Minute() != minutes {
		start, end := due.ZoneBounds()
		for _, bound := range []time.Time{end, start} {
			if !bound.IsZero() {
				if next := bound.In(loc); next.Year() == day.Year() && next.Month() == day.Month() && next.Day() == day.Day() {
					return next
				}
			}
		}
		return dayStart(day.Year(), day.Month(), day.Day(), loc)
	}
	return due
}

func stamp(at time.Time, loc *time.Location) string {
	return at.In(zoneOrUTC(loc)).Format(time.RFC3339)
}
