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

// A scheduled midnight review (or manual 01:00 review) ending on a midnight DST spring-forward
// instant (00:00 -> 01:00) spans the preceding seven civil days with cutoff 1440. Preparation
// and saved window reads must all succeed.
func TestMidnightDSTWindowEndsRemainPreparable(t *testing.T) {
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
					// Confirm dueIn for midnight on this weekday lands on ds.
					weekday := (int(civil.Weekday())+6)%7 + 1
					due := dueIn(ds.Add(5*time.Minute), loc, weekday, 0)
					if !due.Equal(ds) {
						t.Fatalf("%s %04d-%02d-%02d: dueIn=%s want %s", name, year, month, day, due.Format(time.RFC3339), ds.Format(time.RFC3339))
					}
					rev := civilWeekReview(due, loc)
					w, ok := savedWindow(rev)
					if !ok || w.cutoff != 1440 || !w.last.Equal(civil.AddDate(0, 0, -1)) {
						t.Fatalf("%s %s..%s: savedWindow ok=%v w=%+v", name, rev.From, rev.To, ok, w)
					}
					pFrom, pTo, moved, pOK := preparedWindow(rev, loc)
					if !pOK || moved || !pFrom.Equal(w.from) || !pTo.Equal(w.to) {
						t.Fatalf("%s %s..%s: preparedWindow ok=%v moved=%v from=%s to=%s", name, rev.From, rev.To, pOK, moved, pFrom, pTo)
					}
					rhythm := pageOf(rev.Pages, reviewPageKindRhythm)
					if len(rhythm.Days) != windowDays {
						t.Fatalf("%s rhythm days = %d, want %d", name, len(rhythm.Days), windowDays)
					}
					total := 0
					for i, d := range rhythm.Days {
						wantDate := w.first.AddDate(0, 0, i).Format(time.DateOnly)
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
		t.Fatalf("too few midnight DST ends checked: %d", checked)
	}

	// End-to-end schedule + prepare on Havana Sunday 00:00 DST gap must produce a ready review.
	havana, err := time.LoadLocation("America/Havana")
	must(t, err)
	now := time.Date(2026, 3, 8, 1, 5, 0, 0, havana)
	fixture := testService(t, now)
	ctx := t.Context()
	settings := defaultSettings()
	settings.Enabled = true
	settings.Weekday = 7
	settings.Time = "00:00"
	settings.Sources = reviewSettingsSources{Assistant: true}
	must(t, fixture.save(ctx, settingKey, settings, ""))
	must(t, fixture.schedule(ctx))
	must(t, fixture.prepareWaiting(ctx))
	record, err := fixture.review(ctx, weekID("2026-W10"))
	must(t, err)
	if record.State != reviewStateReady || record.From != "2026-03-01T00:00:00-05:00" || record.To != "2026-03-08T01:00:00-04:00" {
		t.Fatalf("scheduled midnight-DST review failed: state=%s problem=%q from=%s to=%s", record.State, record.Problem, record.From, record.To)
	}
}

func TestSavedWindowRejectsInvalidMidnightDSTEndShapes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		id       reviewID
		from, to string
		want     bool
	}{
		{"valid havana midnight dst end", weekID("2026-W10"), "2026-03-01T00:00:00-05:00", "2026-03-08T01:00:00-04:00", true},
		{"valid havana midnight fallback end", weekID("2026-W44"), "2026-10-26T00:00:00-04:00", "2026-11-01T00:00:00-05:00", true},
		{"same offset 7d+1h is 8 days", weekID("2026-W10"), "2026-03-01T00:00:00Z", "2026-03-08T01:00:00Z", false},
		{"same offset 6d midnight is 6 days", weekID("2026-W44"), "2026-10-26T00:00:00-05:00", "2026-11-01T00:00:00-05:00", false},
		{"wrong direction 6d midnight", weekID("2026-W44"), "2026-10-26T00:00:00-05:00", "2026-11-01T00:00:00-04:00", false},
		{"from 01:00 with 6d midnight fallback", weekID("2026-W44"), "2026-10-26T01:00:00-04:00", "2026-11-01T00:00:00-05:00", false},
		{"offset jumped wrong direction", weekID("2026-W10"), "2026-03-01T00:00:00-04:00", "2026-03-08T01:00:00-05:00", false},
		{"arbitrary offset jump +8h", weekID("2026-W10"), "2026-03-01T00:00:00-05:00", "2026-03-08T01:00:00+03:00", false},
		{"both ends at 01:00", weekID("2026-W10"), "2026-03-01T01:00:00-05:00", "2026-03-08T01:00:00-04:00", false},
		{"end at 01:01 with +1h offset", weekID("2026-W10"), "2026-03-01T00:00:00-05:00", "2026-03-08T01:01:00-04:00", false},
		{"end at 02:00 with +1h offset", weekID("2026-W10"), "2026-03-01T00:00:00-05:00", "2026-03-08T02:00:00-04:00", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rev := sampleReview()
			rev.ID, rev.From, rev.To = tc.id, tc.from, tc.to
			if _, ok := savedWindow(rev); ok != tc.want {
				t.Fatalf("savedWindow(%s %s..%s) = %v, want %v", tc.id, tc.from, tc.to, ok, tc.want)
			}
		})
	}
}
