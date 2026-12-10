package weeklyreview

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// windowDays is how far a review looks back.
const windowDays = 7

// scheduledLate is how long after its weekly moment a scheduled review may still start (the manager was down or
// asleep): later than that, that week has no scheduled review, as a daily routine missed by too much is skipped.
const scheduledLate = 12 * time.Hour

func zoneOrUTC(loc *time.Location) *time.Location {
	if loc == nil {
		return time.UTC
	}
	return loc
}

// windowAt is the window of a review whose look back ends at end, in the owner's zone loc: seven whole calendar days,
// from midnight six days before the window's last day to end (to the minute), so a review prepared on Friday afternoon
// covers Saturday to Friday, today's work included. The last day is the day of the window's last instant: one prepared
// exactly at midnight ends with the day before. The id and number are that last day's ISO week.
func windowAt(end time.Time, loc *time.Location) (from, to time.Time, id assistantwire.WeeklyReviewID, week int) {
	loc = zoneOrUTC(loc)
	to = end.In(loc).Truncate(time.Minute)
	last := to.Add(-time.Nanosecond)
	from = time.Date(last.Year(), last.Month(), last.Day()-(windowDays-1), 0, 0, 0, 0, loc)
	year, week := last.ISOWeek()
	return from, to, assistantwire.WeeklyReviewID(fmt.Sprintf("%04d-W%02d", year, week)), week
}

// dueIn is the scheduled moment of the ISO week now falls in, in loc: weekday (1 Monday … 7 Sunday) at minutes after
// midnight.
func dueIn(now time.Time, loc *time.Location, weekday, minutes int) time.Time {
	loc = zoneOrUTC(loc)
	local := now.In(loc)
	back := (int(local.Weekday()) + 6) % 7 // days since Monday
	monday := time.Date(local.Year(), local.Month(), local.Day()-back, 0, 0, 0, 0, loc)
	day := monday.AddDate(0, 0, weekday-1)
	return time.Date(day.Year(), day.Month(), day.Day(), minutes/60, minutes%60, 0, 0, loc)
}

// stamp is a moment as the wire carries it: RFC 3339 in the owner's zone.
func stamp(t time.Time, loc *time.Location) string { return t.In(zoneOrUTC(loc)).Format(time.RFC3339) }
