package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func callSeriesTool(t *testing.T, h *exttest.Host, tool string, q seriesRequest) (seriesReport, error) {
	t.Helper()
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	var result wire.MCPToolCallResult
	if err := h.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: wire.MCPToolName(tool), Args: wire.MCPToolArguments(raw)}, &result); err != nil {
		return seriesReport{}, err
	}
	var got seriesReport
	if err := json.Unmarshal([]byte(result.Text), &got); err != nil {
		t.Fatal(err)
	}
	return got, nil
}

func seriesUIDs(calendar string) []string {
	var ids []string
	for _, line := range strings.Split(calendar, "\r\n") {
		if strings.HasPrefix(line, "UID:") {
			ids = append(ids, line)
		}
	}
	return ids
}

func TestHostExportsReviewedSubsetWithStablePrivateIdentities(t *testing.T) {
	now := instant(t, "2028-01-01T12:34:56Z")
	h := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(func() time.Time { return now })))
	q := weeklyFixture()
	q.People[0].Label = "Group at home"
	q.People[1].Label = "Group away"
	q.People[1].Busy = []busyPeriod{{Start: "2028-03-06T14:00:00Z", End: "2028-03-06T14:15:00Z"}}
	q.Flex = 60
	plan, err := callSeriesTool(t, h, seriesTool, q)
	if err != nil || plan.Alternatives != 1 || plan.Exact != 4 || plan.Calendar != "" || plan.Dates[0].Alternative == nil {
		t.Fatal(plan, err)
	}
	q.Preview = plan.Preview
	q.Title = "Project, lunch; walk" + strings.Repeat("🌍", 20)
	q.Starts = []string{"2028-03-27T15:00:00+02:00", "2028-03-06T14:15:00Z"}
	// Explicit defaults in the second call carry the same constraints.
	q.Minutes, q.Interval = 30, 1
	q.People[0].Hours = []window{{Start: "09:00", End: "17:00", Weekdays: []int{1, 2, 3, 4, 5}}}
	q.People[1].Hours = []window{{Start: "09:00", End: "17:00"}}
	saved, err := callSeriesTool(t, h, seriesCalendarTool, q)
	if err != nil || len(saved.Exported) != 2 || !saved.Exported[0].Equal(plan.Dates[0].Alternative.Start) ||
		!saved.Exported[1].Equal(plan.Dates[3].Requested[0].Start) || saved.Preview != plan.Preview {
		t.Fatal(saved, err)
	}
	for _, line := range strings.Split(saved.Calendar, "\r\n") {
		if len(line) > 75 || !utf8.ValidString(line) {
			t.Fatal(line)
		}
	}
	data := strings.ReplaceAll(saved.Calendar, "\r\n ", "")
	for _, line := range []string{"BEGIN:VEVENT", "END:VEVENT", "CLASS:PRIVATE", "DTSTAMP:20280101T123456Z",
		`SUMMARY:Project\, lunch\; walk` + strings.Repeat("🌍", 20)} {
		if strings.Count(data, line) != 2 {
			t.Fatal("missing", line, data)
		}
	}
	for _, line := range []string{"BEGIN:VCALENDAR", "DTSTART:20280306T141500Z", "DTEND:20280306T144500Z",
		"DTSTART:20280327T130000Z", "DTEND:20280327T133000Z", "END:VCALENDAR"} {
		if strings.Count(data, line) != 1 {
			t.Fatal("incorrect count", line, data)
		}
	}
	for _, s := range []string{"Group", "America/", "Europe/", "ATTENDEE", "ORGANIZER", "VALARM", "RRULE", "METHOD:", "20280313T", "20280320T", "20280403T"} {
		if strings.Contains(data, s) {
			t.Error("unexpected calendar content", s)
		}
	}
	ids := seriesUIDs(saved.Calendar)
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatal(ids)
	}
	q.Starts = q.Starts[:1]
	one, err := callSeriesTool(t, h, seriesCalendarTool, q)
	if err != nil || !slices.Equal(seriesUIDs(one.Calendar), ids[1:]) {
		t.Fatal(one, err)
	}
}

func TestSeriesExportRejectsEntireMixedSelectionOnAnyMismatch(t *testing.T) {
	q := weeklyFixture()
	q.People[0].DaysOff = []string{"2028-03-13"}
	q.Title = "Planning"
	preview := weeklyFixture()
	preview.People = q.People
	q.Preview = seriesPlan(t, preview).Preview
	q.Starts = []string{"2028-03-06T14:00:00Z", "2028-03-27T13:00:00Z"}
	for _, kind := range []string{"duplicate", "same_instant", "closed", "other_date", "not_offered", "off", "empty", "removed", "injection",
		"different_interval", "different_flex", "label", "window", "later", "at_start", "token", "duration", "participants"} {
		t.Run(kind, func(t *testing.T) {
			candidate := q
			candidate.People = slices.Clone(q.People)
			candidate.Starts = slices.Clone(q.Starts)
			now := instant(t, "2028-01-01T00:00:00Z")
			switch kind {
			case "duplicate":
				candidate.Starts[1] = candidate.Starts[0]
			case "same_instant":
				candidate.Starts[1] = "2028-03-06T15:00:00+01:00"
			case "closed":
				candidate.Starts[1] = "2028-03-13T14:00:00Z"
			case "other_date":
				candidate.Starts[1] = "2028-03-07T14:00:00Z"
			case "not_offered":
				candidate.Starts[1] = "2028-03-27T13:15:00Z"
			case "off":
				candidate.People[1].DaysOff = []string{"2028-05-01"}
			case "empty":
				candidate.Starts = nil
			case "removed":
				candidate.Preview = ""
			case "injection":
				candidate.Title = "Intro\r\nATTENDEE:other"
			case "different_interval":
				candidate.Interval = 2
			case "different_flex":
				candidate.Flex = 60
			case "label":
				candidate.People[1].Label = "Elsewhere"
			case "window":
				candidate.People[1].Hours = []window{{Start: "08:00", End: "18:00"}}
			case "later":
				now = instant(t, "2028-03-06T14:00:01Z")
			case "at_start":
				now = instant(t, "2028-03-06T14:00:00Z")
			case "token":
				candidate.Preview = strings.Repeat("0", 64)
			case "duration":
				candidate.Minutes = 31
			case "participants":
				slices.Reverse(candidate.People)
			}
			if got, err := seriesRun(t, seriesCalendarTool, candidate, now); !errors.Is(err, errSeriesSelection) || got.Calendar != "" || len(got.Exported) != 0 {
				t.Fatal(got, err)
			}
		})
	}
}

func TestFoldRequiresChoosingOneInstantOnThatDate(t *testing.T) {
	q := weeklyFixture()
	q.People = []participant{{Zone: "America/New_York", Hours: allWeek("00:00", "24:00")}, {Zone: "UTC", Hours: allWeek("00:00", "24:00")}}
	q.From, q.At, q.Count = "2028-10-29", "01:15", 2
	q.Preview = seriesPlan(t, q).Preview
	q.Starts = []string{"2028-11-05T01:15:00-04:00", "2028-11-05T01:15:00-05:00"}
	q.Title = "Reading club"
	now := instant(t, "2028-01-01T00:00:00Z")
	if got, err := seriesRun(t, seriesCalendarTool, q, now); !errors.Is(err, errSeriesSelection) || got.Calendar != "" {
		t.Fatal(got, err)
	}
	q.Starts = q.Starts[1:]
	got, err := seriesRun(t, seriesCalendarTool, q, now)
	if err != nil || !strings.Contains(got.Calendar, "DTSTART:20281105T061500Z") || strings.Contains(got.Calendar, "DTSTART:20281105T051500Z") {
		t.Fatal(got, err)
	}
}

func TestSeriesErrorsAreLocalizedWithoutEchoingPrivateArguments(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		h := exttest.StartWith(t, manifest, exttest.Serve(t, program(time.Now)), func(p *wire.InitializeParams) { p.Hub.Locale = locale })
		bytes, err := messages.ReadFile("locales/" + locale + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var labels map[string]string
		if err := json.Unmarshal(bytes, &labels); err != nil {
			t.Fatal(err)
		}
		q := weeklyFixture()
		q.People[1].Label = "Private schedule"
		for _, name := range []string{seriesTool, seriesCalendarTool} {
			want, code := errSeries, "invalid_params"
			if name == seriesTool {
				q.At = "invalid"
			} else {
				q.At = "15:00"
				want, code = errSeriesSelection, "conflict"
			}
			_, err := callSeriesTool(t, h, name, q)
			var failure *ext.Error
			if !errors.As(err, &failure) || failure.Message != labels[want.Error()] || failure.Code != code || strings.Contains(err.Error(), "Private schedule") {
				t.Fatal(locale, name, err)
			}
		}
	}
}

func TestSeriesFullSizeStaysWithinHostOutputLimit(t *testing.T) {
	now := instant(t, "2028-01-01T00:00:00Z")
	h := exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program(func() time.Time { return now })))
	q := weeklyFixture()
	q.Count, q.Flex, q.At = 12, 30, "10:00"
	q.People = nil
	first := instant(t, "2028-03-06T10:00:00Z")
	loc, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	for range maxPeople {
		person := participant{Zone: "Europe/London", Label: strings.Repeat("&", 32)}
		for j := range q.Count {
			at := first.AddDate(0, 0, 7*j)
			_, offset := at.In(loc).Zone()
			start := at.Add(-time.Duration(offset) * time.Second)
			person.Busy = append(person.Busy, busyPeriod{Start: start.Format(time.RFC3339), End: start.Add(15 * time.Minute).Format(time.RFC3339)})
		}
		q.People = append(q.People, person)
	}
	got, err := callSeriesTool(t, h, seriesTool, q)
	if err != nil || got.Alternatives != q.Count {
		t.Fatal(got, err)
	}
	q.Title, q.Preview = strings.Repeat("&", 100), got.Preview
	for _, day := range got.Dates {
		if day.Alternative == nil {
			t.Fatal(day)
		}
		q.Starts = append(q.Starts, day.Alternative.Start.Format(time.RFC3339))
	}
	exported, err := callSeriesTool(t, h, seriesCalendarTool, q)
	if err != nil || len(exported.Exported) != q.Count || strings.Count(exported.Calendar, "BEGIN:VEVENT") != q.Count {
		t.Fatal(err, len(exported.Exported))
	}
}
