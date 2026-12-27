package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func weeklyFixture() seriesRequest {
	return seriesRequest{seriesRules: seriesRules{
		People: []participant{{Zone: "Europe/Paris"}, {Zone: "America/New_York"}},
		From:   "2028-03-06", At: "15:00", Count: 5,
	}}
}

func seriesRun(t *testing.T, name string, q seriesRequest, now time.Time) (seriesReport, error) {
	t.Helper()
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	return calculateSeries(t.Context(), name, raw, now)
}

func seriesPlan(t *testing.T, q seriesRequest) seriesReport {
	t.Helper()
	got, err := seriesRun(t, seriesTool, q, instant(t, "2028-01-01T00:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestOrganizerClockStaysFixedWhenTwoRegionsChangeOnDifferentDates(t *testing.T) {
	got := seriesPlan(t, weeklyFixture())
	if len(got.Dates) != 5 || got.Exact != 5 || got.Alternatives != 0 || got.Unresolved != 0 || len(got.Preview) != 64 ||
		got.Minutes != 30 || got.Interval != 1 || got.Calendar != "" {
		t.Fatal(got)
	}
	for i, d := range got.Dates {
		if d.Clock != "unique" || len(d.Requested) != 1 || d.Alternative != nil {
			t.Fatal(d)
		}
		slot := d.Requested[0]
		if !slot.Selectable || slot.Start.Hour() != []int{14, 14, 14, 13, 13}[i] || slot.End.Sub(slot.Start) != 30*time.Minute ||
			slot.Local[0].Start.Format("15:04") != "15:00" || slot.Local[1].Start.Hour() != []int{9, 10, 10, 9, 9}[i] ||
			slot.Local[1].Shift != []int{0, 60, 0, -60, 0}[i] || slot.Local[0].Shift != 0 {
			t.Errorf("date %d: %+v", i, d)
		}
		if slot.Local[1].Shift != 0 && d.ComparedTo != got.Dates[i-1].Date {
			t.Error(d)
		}
	}
}

func TestSeriesSkippedMinuteAndRepeatedHourPreserveAbsoluteInstants(t *testing.T) {
	q := weeklyFixture()
	q.People = []participant{{Zone: "America/New_York", Hours: allWeek("00:00", "24:00")}, {Zone: "UTC", Hours: allWeek("00:00", "24:00")}}
	q.From, q.At, q.Count = "2028-03-05", "02:30", 3
	got := seriesPlan(t, q)
	if d := got.Dates[1]; d.Clock != "gap" || len(d.Requested) != 0 || d.Alternative != nil || got.Unresolved != 1 {
		t.Fatal(got)
	}
	q.Flex = 30
	got = seriesPlan(t, q)
	alt := got.Dates[1].Alternative
	if got.Exact != 2 || got.Alternatives != 1 || got.Unresolved != 0 || alt == nil || alt.Move != 30 ||
		alt.Local[0].Start.Format(time.RFC3339) != "2028-03-12T03:00:00-04:00" || !alt.Selectable {
		t.Fatal(got)
	}
	q.From, q.At, q.Minutes = "2028-10-29", "01:15", 60
	fold := seriesPlan(t, q)
	d := fold.Dates[1]
	if d.Clock != "repeated" || len(d.Requested) != 2 || fold.Exact != 3 || d.Alternative != nil {
		t.Fatal(fold)
	}
	first, second := d.Requested[0], d.Requested[1]
	if !first.Selectable || !second.Selectable || second.Start.Sub(first.Start) != time.Hour ||
		first.Local[0].Start.Format("15:04-07:00") != "01:15-04:00" || first.Local[0].End.Format("15:04-07:00") != "01:15-05:00" ||
		!first.End.Equal(second.Start) || fold.Dates[2].ComparedTo != fold.Dates[0].Date || fold.Dates[2].Requested[0].Local[1].Shift != 60 {
		t.Fatal(d, fold.Dates[2])
	}
	q.People[1].Busy = []busyPeriod{{Start: "2028-11-05T05:45:00Z", End: "2028-11-05T06:15:00Z"}}
	d = seriesPlan(t, q).Dates[1]
	if d.Requested[0].Selectable || !d.Requested[1].Selectable || d.Alternative != nil ||
		d.Requested[0].Local[1].Reason != "busy" || d.Requested[0].Local[1].Conflict == nil || d.Requested[0].Local[1].Conflict.Minute() != 45 {
		t.Fatal(d)
	}
}

func TestSeriesExceptionsUseNearestStartAndNeverMoveAnUnblockedDate(t *testing.T) {
	q := weeklyFixture()
	q.Interval, q.Count, q.Flex, q.At = 2, 4, 90, "15:00"
	q.People[1].Busy = []busyPeriod{{Start: "2028-03-06T14:15:00Z", End: "2028-03-06T14:30:00Z"}}
	q.People[0].DaysOff = []string{"2028-03-20"}
	got := seriesPlan(t, q)
	if got.Exact != 2 || got.Alternatives != 1 || got.Unresolved != 1 {
		t.Fatal(got)
	}
	first := got.Dates[0]
	if first.Requested[0].Selectable || first.Requested[0].Local[1].Reason != "busy" ||
		first.Alternative == nil || first.Alternative.Move != 30 || first.Alternative.Start.Hour() != 14 || first.Alternative.Start.Minute() != 30 {
		t.Fatal(first)
	}
	if d := got.Dates[1]; d.Date != "2028-03-20" || d.Requested[0].Local[0].Reason != "day_off" || d.Alternative != nil {
		t.Fatal(d)
	}
	if d := got.Dates[2]; d.Date != "2028-04-03" || !d.Requested[0].Selectable || d.Alternative != nil {
		t.Fatal(d)
	}

	q.Flex = 15
	if limited := seriesPlan(t, q); limited.Alternatives != 0 || limited.Unresolved != 2 {
		t.Fatal(limited)
	}
	q.Flex = 90
	q.People[1].Busy = nil
	later, err := seriesRun(t, seriesTool, q, instant(t, "2028-03-06T14:01:00Z"))
	if err != nil || !later.Dates[0].Requested[0].Past || later.Dates[0].Alternative != nil || later.Unresolved != 2 {
		t.Fatal(later, err)
	}
}

func TestAlternativeUsesWallDistanceThenSharedMarginThenEarlierInstant(t *testing.T) {
	q := weeklyFixture()
	q.Minutes, q.Flex, q.At, q.Count = 15, 45, "12:00", 2
	q.People = []participant{{Zone: "UTC"}, {Zone: "UTC", Busy: []busyPeriod{{Start: "2028-03-06T12:00:00Z", End: "2028-03-06T12:15:00Z"}}}}
	// Both nearest slots touch the busy interval. They have identical
	// margins for the other participant, so the earlier one wins.
	alt := seriesPlan(t, q).Dates[0].Alternative
	if alt == nil || alt.Move != -15 {
		t.Fatal(alt)
	}
	q.People[0].Hours = []window{{Start: "11:40", End: "17:00"}}
	alt = seriesPlan(t, q).Dates[0].Alternative
	if alt == nil || alt.Move != 15 {
		t.Fatal(alt)
	}
	q.People = []participant{{Zone: "UTC", Hours: allWeek("00:00", "24:00")}, {Zone: "UTC", Hours: allWeek("00:00", "24:00"),
		Busy: []busyPeriod{{Start: "2028-03-06T00:00:00Z", End: "2028-03-06T01:00:00Z"}}}}
	q.At = "00:00"
	if day := seriesPlan(t, q).Dates[0]; day.Alternative != nil {
		t.Fatal("suggested previous date", day)
	}
}

func TestSeriesCountsCalendarDatesEvenAcrossAWholeMissingDay(t *testing.T) {
	q := weeklyFixture()
	q.From, q.At, q.Count, q.Flex = "2011-12-23", "10:00", 3, 180
	q.People = []participant{{Zone: "Pacific/Apia", Hours: allWeek("00:00", "24:00")}, {Zone: "UTC", Hours: allWeek("00:00", "24:00")}}
	got, err := seriesRun(t, seriesTool, q, instant(t, "2011-12-01T00:00:00Z"))
	if err != nil || got.Unresolved != 1 || got.Exact != 2 || got.Dates[1].Clock != "gap" || got.Dates[1].Date != "2011-12-30" ||
		got.Dates[1].Alternative != nil || got.Dates[2].Date != "2012-01-06" || got.Dates[2].Requested[0].Local[1].Shift != -1440 {
		t.Fatal(got, err)
	}
}

func TestSeriesNoAvailableDateHasNoExportPreview(t *testing.T) {
	q := weeklyFixture()
	q.At = "00:00"
	q.Flex = 180
	if got := seriesPlan(t, q); got.Exact != 0 || got.Alternatives != 0 || got.Unresolved != q.Count || got.Preview != "" {
		t.Fatal(got)
	}
}

func TestSeriesRefusesInvalidInputsAndStopsOnCancellation(t *testing.T) {
	q := weeklyFixture()
	raw, _ := json.Marshal(q)
	good := string(raw)
	for _, bad := range []string{
		good + good,
		good + " null",
		strings.Replace(good, `"count":5`, `"count":1`, 1),
		strings.Replace(good, `"count":5`, `"count":13`, 1),
		strings.Replace(good, `"count":5`, `"count":2,"count":5`, 1),
		strings.Replace(good, `"count":5`, `"COUNT":5`, 1),
		strings.Replace(good, "15:00", "24:00", 1),
		strings.Replace(good, "2028-03-06", "9998-12-20", 1),
		strings.Replace(good, "2028-03-06", "2028-02-30", 1),
		strings.Replace(good, "Europe/Paris", "Local", 1),
		strings.Repeat(" ", maxArguments) + good,
	} {
		if got, err := calculateSeries(t.Context(), seriesTool, []byte(bad), time.Time{}); err == nil || got.Preview != "" {
			t.Error("accepted invalid series", bad[:min(80, len(bad))])
		}
	}
	for _, extra := range []string{`"from":null`, `"interval_weeks":5`, `"interval_weeks":0`, `"flex_minutes":14`, `"flex_minutes":195`,
		`"flex_minutes":-15`, `"duration_minutes":null`, `"duration_minutes":241`, `"duration_minutes":0`, `"starts":[]`, `"preview":""`, `"title":""`, `"step_minutes":15`} {
		input := good[:len(good)-1] + "," + extra + "}"
		if _, err := parseSeries(seriesTool, []byte(input)); err == nil {
			t.Error(extra)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := calculateSeries(ctx, seriesTool, raw, time.Time{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestBiweeklyOvernightShiftCrossesLocalMidnightAndRespectsDayOff(t *testing.T) {
	q := weeklyFixture()
	q.From, q.At, q.Count, q.Interval, q.Minutes = "2028-03-06", "23:50", 2, 2, 45
	q.People = []participant{
		{Zone: "UTC", Hours: []window{{Start: "22:30", End: "01:00", Weekdays: []int{1}}}, DaysOff: []string{"2028-03-07"}},
		{Zone: "Asia/Kathmandu", Hours: []window{{Start: "05:30", End: "07:00", Weekdays: []int{2}}}},
	}
	got := seriesPlan(t, q)
	first, second := got.Dates[0].Requested[0], got.Dates[1].Requested[0]
	if got.Exact != 1 || got.Unresolved != 1 || first.Selectable || first.Local[0].Reason != "day_off" || first.Local[0].Conflict == nil ||
		first.Local[0].Conflict.Format(time.RFC3339) != "2028-03-07T00:00:00Z" || first.Local[1].Reason != "" ||
		!second.Selectable || second.Local[1].Start.Format(time.RFC3339) != "2028-03-21T05:35:00+05:45" ||
		second.Local[1].End.Format("15:04") != "06:20" {
		t.Fatal(got)
	}
}
