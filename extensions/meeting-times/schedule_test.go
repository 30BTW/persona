package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestScheduleValidationRejectsAliasesAndAmbiguousTimes(t *testing.T) {
	now := instant(t, "2028-01-01T00:00:00Z")
	const common = `"participants":[{"zone":"UTC"},{"zone":"Europe/Paris"}]`
	const date = `"from":"2028-02-28"`
	for _, bad := range []string{
		"", "[]", "null", "{}", `{"from":"2028-02-28","participants":[]}`,
		"{" + common + "," + date + "} {}", "{" + common + "," + date + `,"from":"2028-03-01"}`,
		"{" + common + "," + date + `,"days":0}`, "{" + common + "," + date + `,"days":15}`,
		"{" + common + "," + date + `,"days":1.5}`, "{" + common + "," + date + `,"step_minutes":45}`,
		"{" + common + "," + date + `,"limit":6}`, "{" + common + "," + date + `,"duration_minutes":0}`,
		"{" + common + "," + date + `,"limit":null}`, "{" + common + "," + date + `,"title":"secret"}`,
		"{" + common + "," + date + `,"start":"2028-02-28T10:00:00Z"}`,
		"{" + common + `,"from":"2028-02-30"}`, "{" + common + `,"from":"2028-02-28","unknown":2}`,
	} {
		if _, err := calculate(t.Context(), findTool, []byte(bad), now); err == nil {
			t.Error("accepted bad search", bad)
		}
	}
	for _, p := range []string{
		`{"Zone":"UTC"}`, `{"zone":"UTC","zone":"Asia/Tokyo"}`, `{"zone":"Local"}`,
		`{"zone":"../location"}`, `{"zone":"CST"}`, `{"zone":"right/UTC"}`, `{"zone":"UTC","label":"\u202eprivate"}`,
		`{"zone":"UTC","hours":[]}`, `{"zone":"UTC","hours":null}`, `{"zone":"UTC","hours":[null]}`,
		`{"zone":"UTC","hours":[{"start":"9:00","end":"15:00"}]}`,
		`{"zone":"UTC","hours":[{"start":"10:00","end":"10:00"}]}`,
		`{"zone":"UTC","hours":[{"start":"24:00","end":"01:00"}]}`,
		`{"zone":"UTC","hours":[{"start":"09:00","end":"17:00","weekdays":[7,7]}]}`,
		`{"zone":"UTC","hours":[{"start":"09:00","end":"17:00","weekdays":[]}]}`,
		`{"zone":"UTC","days_off":["2028-02-29","2028-02-29"]}`,
		`{"zone":"UTC","days_off":["2027-02-29"]}`,
		`{"zone":"UTC","busy":[{"start":"2028-02-28T13:00:00+01:00","end":"2028-02-28T12:00:00Z"}]}`,
		`{"zone":"UTC","busy":[{"start":"2028-02-28T09:00:00Z","end":"2028-02-28T10:00:00Z","title":"secret"}]}`,
	} {
		raw := fmt.Sprintf(`{"participants":[{"zone":"UTC"},%s],"from":"2028-02-28"}`, p)
		if _, err := calculate(t.Context(), findTool, []byte(raw), now); err == nil {
			t.Error("accepted bad schedule", p)
		}
	}
	for _, s := range []string{"2028-02-28T10:00:00", "2028-02-28", "2028-02-28T10:00:00+17:00", "2028-02-28T09:00:30Z", "2028-02-29T08:00:00+01:60"} {
		raw := fmt.Sprintf(`{%s,"start":%q}`, common, s)
		if _, err := calculate(t.Context(), checkTool, []byte(raw), now); !errors.Is(err, errInstant) {
			t.Error(s, err)
		}
	}
}

func TestCalendarRequiresAnUnchangedFutureChoice(t *testing.T) {
	now := instant(t, "2028-02-28T06:00:00Z")
	q := request{Start: "2028-02-28T12:30:00Z", Minutes: 45, People: []participant{{Zone: "UTC"}, {Zone: "Europe/Berlin"}}}
	r := readPlan(t, checkTool, q, now)
	if !r.Checked.Fits || r.Checked.Preview == "" {
		t.Fatal(r)
	}
	q.Title, q.Preview = "Check in", r.Checked.Preview
	for _, kind := range []string{"title", "instant", "duration", "off", "hours", "zone", "label", "passed", "token"} {
		t.Run(kind, func(t *testing.T) {
			candidate := q
			candidate.People = append([]participant(nil), q.People...)
			clock := now
			switch kind {
			case "title":
				candidate.Title = "Intro\r\nATTENDEE:other"
			case "instant":
				candidate.Start = "2028-02-28T12:45:00Z"
			case "duration":
				candidate.Minutes = 40
			case "off":
				candidate.People[1].DaysOff = []string{"2028-02-29"}
			case "hours":
				candidate.People[1].Hours = allWeek("07:00", "23:00")
			case "zone":
				candidate.People[1].Zone = "Europe/Paris"
			case "label":
				candidate.People[0].Label = "Other"
			case "passed":
				clock = instant(t, "2028-02-28T12:30:01Z")
			case "token":
				candidate.Preview = strings.Repeat("0", 64)
			}
			raw, _ := json.Marshal(candidate)
			if got, err := calculate(t.Context(), calendarTool, raw, clock); err == nil || got.Calendar != "" {
				t.Fatal("exported unreviewed selection", kind)
			}
		})
	}
	q.Title, q.Preview = "", ""
	history := readPlan(t, checkTool, q, instant(t, "2028-03-01T00:00:00Z"))
	if !history.Checked.Past || history.Checked.Preview != "" {
		t.Fatal("past time produced a preview")
	}
}

func TestIndexedAvailabilityMatchesEveryMinuteInAnIndependentDay(t *testing.T) {
	q := participant{Zone: "UTC",
		Hours: []window{{Start: "08:30", End: "12:10"}, {Start: "12:00", End: "16:45"}},
		Busy: []busyPeriod{
			{Start: "2028-02-28T09:20:00Z", End: "2028-02-28T09:50:00Z"},
			{Start: "2028-02-28T09:40:00Z", End: "2028-02-28T10:25:00Z"},
			{Start: "2028-02-28T14:05:00Z", End: "2028-02-28T14:06:00Z"},
		},
	}
	s, err := compile(q)
	if err != nil {
		t.Fatal(err)
	}
	day := instant(t, "2028-02-28T00:00:00Z")
	grid, err := indexSchedule(context.Background(), s, day, 1440+maxMinutes)
	if err != nil {
		t.Fatal(err)
	}
	free := func(m int) bool {
		return m >= 510 && m < 1005 && !(m >= 560 && m < 625) && m != 845
	}
	for _, length := range []int{1, 15, 37, 90, 240} {
		for start := 0; start < 1440; start++ {
			firstBlocked := -1
			for i := start; i < start+length; i++ {
				if !free(i) {
					firstBlocked = i
					break
				}
			}
			got := grid.check(start, length)
			if firstBlocked >= 0 {
				if got.reason == available || got.conflict != firstBlocked {
					t.Fatal(length, start, got)
				}
				continue
			}
			margin := 0
			for margin < marginLimit && free(start-margin-1) && free(start+length+margin) {
				margin++
			}
			if got.reason != available || got.margin != margin {
				t.Fatal("wrong margin", length, start, margin, got)
			}
		}
	}
}

func TestSkippedCivilDateAndOvernightDayOff(t *testing.T) {
	now := instant(t, "2011-12-01T00:00:00Z")
	q := request{People: []participant{
		{Zone: "Pacific/Apia", Hours: allWeek("00:00", "24:00")},
		{Zone: "UTC", Hours: allWeek("00:00", "24:00")},
	}, From: "2011-12-30", Days: 1}
	skipped := readPlan(t, findTool, q, now)
	if skipped.Considered != 0 || skipped.Closest != nil {
		t.Fatal("nonexistent local date offered a start", skipped)
	}
	q = request{People: []participant{
		{Zone: "UTC", Hours: allWeek("21:00", "03:00"), DaysOff: []string{"2028-02-29"}},
		{Zone: "UTC", Hours: allWeek("00:00", "24:00")},
	}, Start: "2028-02-28T23:30:00Z", Minutes: 60}
	r := readPlan(t, checkTool, q, now)
	row := r.Checked.Local[0]
	if row.Reason != "day_off" || row.Conflict == nil || row.Conflict.Format(time.DateOnly) != "2028-02-29" ||
		row.Conflict.Hour() != 0 || row.Conflict.Minute() != 0 {
		t.Fatal(row)
	}
}
