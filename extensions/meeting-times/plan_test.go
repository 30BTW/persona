package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func instant(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func readPlan(t *testing.T, kind string, q request, now time.Time) report {
	t.Helper()
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	result, err := calculate(t.Context(), kind, raw, now)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func allWeek(start, end string) []window {
	return []window{{Start: start, End: end, Weekdays: []int{1, 2, 3, 4, 5, 6, 7}}}
}

func TestSearchKeepsOneInstantAcrossLocalDatesAndRanksFairly(t *testing.T) {
	q := request{From: "2028-02-28", Days: 3, Minutes: 60, Step: 30, Limit: 3, People: []participant{
		{Zone: "America/Los_Angeles", Hours: allWeek("14:00", "20:00")},
		{Zone: "Asia/Tokyo", Hours: allWeek("08:00", "14:00")},
	}}
	now := instant(t, "2028-02-28T00:00:00Z")
	got := readPlan(t, findTool, q, now)
	// The overlap is 15:00–20:00 Pacific. Its one-hour center has
	// two hours free on both sides for everyone.
	if got.Matches != 27 || len(got.Choices) != 3 || got.Organizer != "America/Los_Angeles" ||
		got.From != "2028-02-28" || got.Through != "2028-03-01" || got.Closest != nil {
		t.Fatalf("incorrect organizer window: %+v", got)
	}
	first := got.Choices[0]
	if !first.Fits || first.Margin != 120 || len(first.Preview) != 64 || len(first.Local) != 2 ||
		first.Local[0].Start.Format(time.RFC3339) != "2028-02-28T17:00:00-08:00" ||
		first.Local[1].Start.Format(time.RFC3339) != "2028-02-29T10:00:00+09:00" {
		t.Fatalf("unfair start or conversion: %+v", first)
	}
	for i, choice := range got.Choices {
		if choice.Local[0].Start.Day() != []int{28, 29, 1}[i] || !choice.Start.Equal(choice.Local[1].Start) ||
			choice.End.Sub(choice.Start) != time.Hour || choice.Local[1].Margin != 120 {
			t.Errorf("incorrect local choice: %+v", choice)
		}
	}
	if !reflect.DeepEqual(got, readPlan(t, findTool, q, now)) {
		t.Fatal("identical request changed result")
	}
}

func TestSearchHonorsActualDayOffAndPriorStartingWeekdayForOvernightShifts(t *testing.T) {
	q := request{Start: "2028-02-29T00:30:00Z", Minutes: 30, People: []participant{
		{Zone: "UTC", Hours: []window{{Start: "22:00", End: "02:00", Weekdays: []int{1}}}},
		{Zone: "Asia/Kolkata", Hours: allWeek("06:00", "09:00")},
	}}
	now := instant(t, "2028-02-01T12:00:00Z")
	first := readPlan(t, checkTool, q, now).Checked
	if first == nil || !first.Fits || first.Local[1].Start.Format("15:04") != "06:00" || first.Margin != 0 {
		t.Fatal(first)
	}
	q.People[0].DaysOff = []string{"2028-02-29"}
	off := readPlan(t, checkTool, q, now).Checked
	if off.Fits || off.Preview != "" || off.Local[0].Reason != "day_off" || !off.Local[1].Available {
		t.Fatal(off)
	}
	q.People[0].DaysOff = nil
	q.Start = "2028-03-01T00:30:00Z"
	outside := readPlan(t, checkTool, q, now).Checked
	if outside.Fits || outside.Local[0].Reason != "outside_hours" {
		t.Fatal(outside)
	}
}

func TestBusyIntervalsUseHalfOpenBoundariesAndTheFirstConflictingMinute(t *testing.T) {
	now := instant(t, "2028-02-28T01:00:00Z")
	people := []participant{
		{Zone: "UTC", Busy: []busyPeriod{{Start: "2028-02-28T14:30:00+02:00", End: "2028-02-28T15:30:00+02:00"}}},
		{Zone: "Europe/London", Hours: []window{{Start: "09:00", End: "12:00"}, {Start: "12:00", End: "17:00"}}},
	}
	for _, tc := range []struct {
		start    string
		fits     bool
		conflict string
	}{
		{"11:30", true, ""}, {"11:31", false, "12:30"}, {"12:30", false, "12:30"}, {"13:29", false, "13:29"}, {"13:30", true, ""},
	} {
		q := request{People: people, Start: "2028-02-28T" + tc.start + ":00Z", Minutes: 60}
		choice := readPlan(t, checkTool, q, now).Checked
		if choice.Fits != tc.fits || !choice.Local[1].Available {
			t.Fatal(tc, choice)
		}
		if !tc.fits && (choice.Local[0].Reason != "busy" || choice.Local[0].Conflict == nil || choice.Local[0].Conflict.Format("15:04") != tc.conflict) {
			t.Fatal("missed partial overlap", tc, choice)
		}
	}
}

func TestNoOverlapIsExplainedButNeverExportable(t *testing.T) {
	q := request{People: []participant{{Zone: "Asia/Tokyo"}, {Zone: "America/New_York"}}, From: "2028-02-28", Days: 1}
	r := readPlan(t, findTool, q, instant(t, "2028-02-27T00:00:00Z"))
	if r.Matches != 0 || len(r.Choices) != 0 || r.Closest == nil || r.Closest.Fits || r.Closest.Preview != "" ||
		r.Considered != 48 || len(r.Coverage) != 2 {
		t.Fatal(r)
	}
	for _, person := range r.Coverage {
		if person.Available+person.Outside+person.Busy+person.Off != r.Considered || person.Available == 0 || person.Outside == 0 {
			t.Fatal(person)
		}
	}
	q.From = "2028-02-20"
	elapsed := readPlan(t, findTool, q, instant(t, "2028-02-27T00:00:00Z"))
	if elapsed.Considered != 0 || elapsed.Closest != nil || elapsed.Matches != 0 {
		t.Fatal("invented future options", elapsed)
	}
}

func TestSearchClockChangesHaveRealElapsedDurations(t *testing.T) {
	now := instant(t, "2028-01-01T00:00:00Z")
	everyone := []participant{{Zone: "America/New_York", Hours: allWeek("00:00", "24:00")}, {Zone: "UTC", Hours: allWeek("00:00", "24:00")}}
	for _, tc := range []struct {
		date  string
		hours int
	}{
		{"2028-03-12", 23}, {"2028-11-05", 25},
	} {
		q := request{People: everyone, From: tc.date, Days: 1, Minutes: 60, Step: 60, Limit: 5}
		r := readPlan(t, findTool, q, now)
		if r.Matches != tc.hours || r.Considered != tc.hours || len(r.Choices) != 5 {
			t.Fatal(tc, r)
		}
		for _, choice := range r.Choices {
			if choice.End.Sub(choice.Start) != time.Hour {
				t.Fatal(choice)
			}
		}
	}
	fold := readPlan(t, checkTool, request{People: everyone, Start: "2028-11-05T01:15:00-04:00", Minutes: 60}, now).Checked
	if !fold.Fits || fold.Local[0].End.Format("15:04-07:00") != "01:15-05:00" {
		t.Fatal(fold)
	}
	spring := readPlan(t, checkTool, request{People: everyone, Start: "2028-03-12T01:45:00-05:00", Minutes: 30}, now).Checked
	if spring.Local[0].End.Format("15:04-07:00") != "03:15-04:00" {
		t.Fatal(spring)
	}
}

func TestMeetingCandidatesNeverOverlapEachOther(t *testing.T) {
	q := request{People: []participant{{Zone: "Asia/Kathmandu"}, {Zone: "Asia/Kolkata"}}, From: "2028-02-28", Days: 1, Step: 15, Minutes: 90, Limit: 5}
	r := readPlan(t, findTool, q, instant(t, "2028-02-28T00:00:00Z"))
	if len(r.Choices) < 3 || r.Matches <= len(r.Choices) {
		t.Fatal(r)
	}
	for i, x := range r.Choices {
		if x.Local[0].Start.Minute()%15 != 0 || !x.Fits || x.Preview == "" {
			t.Fatal(x)
		}
		for _, y := range r.Choices[:i] {
			if x.Start.Before(y.End) && y.Start.Before(x.End) {
				t.Fatal("overlapping choices", x, y)
			}
		}
	}
}

func TestSearchStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	people := []participant{{Zone: "UTC"}, {Zone: "Europe/Paris"}}
	q := request{People: slices.Clone(people), From: "2028-02-28", Days: 14}
	raw, _ := json.Marshal(q)
	if _, err := calculate(ctx, findTool, raw, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := calculate(t.Context(), findTool, []byte(strings.Repeat("x", maxArguments+1)), time.Now()); err == nil {
		t.Fatal("accepted oversized input")
	}
}
