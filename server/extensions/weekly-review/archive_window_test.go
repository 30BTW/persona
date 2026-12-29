package weeklyreview

import (
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func civilWeekReview(end time.Time, loc *time.Location) reviewData {
	from, to, id, _ := windowAt(end, loc)
	inputs := facts{assistantOn: true}
	for day := range windowDays {
		date := civilDate(from).AddDate(0, 0, day).Format(time.DateOnly)
		inputs.messages = append(inputs.messages, wire.ActivityHour{Date: date, Hour: 9, Count: day + 1})
	}
	pages, sources := pagesOf("en", loc, from, to, inputs)
	return reviewData{ID: id, State: reviewStateReady, Version: 1, From: stamp(from, loc), To: stamp(to, loc), Title: "Week", UpdatedAt: stamp(to, loc), Pages: pages, Sources: sources}
}

// A review whose seven-day window starts on a midnight DST gap begins at 01:00 local.
// It is a real window produced by windowAt and must stay valid for saved and prepared reads.
func TestMidnightDSTWindowStartsRemainValid(t *testing.T) {
	zones := []string{"America/Havana", "America/Santiago", "Asia/Beirut", "Africa/Cairo", "America/Asuncion", "Atlantic/Azores", "America/Coyhaique", "America/Scoresbysund"}
	checked := 0
	for _, name := range zones {
		loc, err := time.LoadLocation(name)
		must(t, err)
		for year := 2024; year <= 2028; year++ {
			for month := time.January; month <= time.December; month++ {
				for day := 1; day <= 31; day++ {
					civil := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
					if civil.Month() != month {
						break
					}
					ds := dayStart(year, month, day, loc)
					if ds.Hour() == 0 && ds.Day() == day {
						continue
					}
					checked++
					end := time.Date(year, month, day, 17, 0, 0, 0, loc).AddDate(0, 0, 6)
					from, to, id, _ := windowAt(end, loc)
					if from.In(loc).Hour() != 1 {
						t.Fatalf("%s %04d-%02d-%02d: window starts at %s", name, year, month, day, from.Format(time.RFC3339))
					}
					rev := civilWeekReview(end, loc)
					if rev.ID != id {
						t.Fatalf("%s window id %s, want %s", name, rev.ID, id)
					}
					win, ok := savedWindow(rev)
					if !ok {
						t.Fatalf("%s window %s..%s rejected by savedWindow", name, rev.From, rev.To)
					}
					if !win.first.Equal(civil) || !win.last.Equal(civil.AddDate(0, 0, windowDays-1)) || win.cutoff != 17*60 {
						t.Fatalf("%s savedWindow = %+v", name, win)
					}
					gotFrom, gotTo, moved, ok := preparedWindow(rev, loc)
					if !ok || moved || !gotFrom.Equal(from) || !gotTo.Equal(to) {
						t.Fatalf("%s preparedWindow = (%s, %s, moved=%v, ok=%v), want (%s, %s, false, true)",
							name, gotFrom.Format(time.RFC3339), gotTo.Format(time.RFC3339), moved, ok, from.Format(time.RFC3339), to.Format(time.RFC3339))
					}
					rhythm := pageOf(rev.Pages, reviewPageKindRhythm)
					if len(rhythm.Days) != windowDays {
						t.Fatalf("%s rhythm days = %d, want %d", name, len(rhythm.Days), windowDays)
					}
					total := 0
					for i, d := range rhythm.Days {
						wantDate := civil.AddDate(0, 0, i).Format(time.DateOnly)
						if d.Date != wantDate {
							t.Fatalf("%s rhythm day %d = %s, want %s", name, i, d.Date, wantDate)
						}
						total += d.Hours[9]
					}
					if total != 28 {
						t.Fatalf("%s total messages = %d, want 28", name, total)
					}
				}
			}
		}
	}
	if checked < 20 {
		t.Fatalf("too few midnight DST starts checked: %d", checked)
	}
}

func TestSavedWindowAcceptsOnlyDayBoundaries(t *testing.T) {
	for _, tc := range []struct {
		id       reviewID
		from, to string
		want     bool
	}{
		{weekID("2026-W49"), "2026-11-28T00:00:00Z", "2026-12-04T17:00:00Z", true},
		{weekID("2026-W49"), "2026-11-27T00:00:00Z", "2026-12-04T00:00:00Z", true},
		{weekID("2026-W11"), "2026-03-08T01:00:00-04:00", "2026-03-14T17:00:00-04:00", true},
		{weekID("2026-W11"), "2026-03-08T00:00:00-04:00", "2026-03-14T17:00:00-04:00", true},
		{weekID("2026-W11"), "2026-03-08T02:00:00-04:00", "2026-03-14T17:00:00-04:00", false},
		{weekID("2026-W11"), "2026-03-08T01:30:00-04:00", "2026-03-14T17:00:00-04:00", false},
		{weekID("2026-W49"), "2026-11-28T00:01:00Z", "2026-12-04T17:00:00Z", false},
		{weekID("2026-W49"), "2026-11-28T00:00:00Z", "2026-12-04T17:00:01Z", false},
		{weekID("2026-W49"), "2026-11-29T00:00:00Z", "2026-12-04T17:00:00Z", false},
		{weekID("2026-W50"), "2026-11-28T00:00:00Z", "2026-12-04T17:00:00Z", false},
	} {
		rev := sampleReview()
		rev.ID, rev.From, rev.To = tc.id, tc.from, tc.to
		if _, ok := savedWindow(rev); ok != tc.want {
			t.Errorf("%s %s..%s: savedWindow ok=%v, want %v", tc.id, tc.from, tc.to, ok, tc.want)
		}
	}
}
