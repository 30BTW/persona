package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func calendarText(content string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\n" + strings.ReplaceAll(content, "\n", "\r\n") + "\r\nEND:VCALENDAR\r\n"
}

func busyFixture(content string) busyInput {
	return busyInput{Zone: "America/New_York", From: "2028-03-12", Days: 1, Calendar: calendarText(content)}
}

func readBusyFixture(t *testing.T, q busyInput) busyReport {
	t.Helper()
	raw, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	report, err := convertBusy(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestBusyCalendarCombinesConcreteEventsWithoutReturningPrivateData(t *testing.T) {
	q := busyFixture(`BEGIN:VEVENT
UID:private-1
SUMMARY:Secret meeting
LOCATION:Private room
ATTENDEE;CN="Name: shared; access":mailto:guest@example.com
DTSTART;TZID=America/New_York:20280312T013000
DURATION:PT1H
DESCRIPTION:Private notes
 and continuation
BEGIN:VALARM
TRIGGER:-PT15M
ACTION:DISPLAY
DESCRIPTION:Private alarm
END:VALARM
END:VEVENT
BEGIN:VEVENT
UID:private-2
DTSTART:20280312T032500
DTEND:20280312T040001
END:VEVENT
BEGIN:VEVENT
UID:private-3
STATUS:CANCELLED
DTSTART:20280312T150000Z
DTEND:20280312T163000Z
END:VEVENT
BEGIN:VEVENT
TRANSP:TRANSPARENT
DTSTART:20280312T163000Z
DTEND:20280312T183000Z
END:VEVENT
BEGIN:VEVENT
DTSTART:20280312T120000
END:VEVENT
BEGIN:VEVENT
DTSTART:20280311T235000
DTEND:20280312T001000
END:VEVENT
BEGIN:VEVENT
DTSTART:20280313T000000
DTEND:20280313T010000
END:VEVENT`)
	got := readBusyFixture(t, q)
	if got.Events != 7 || got.Canceled != 1 || got.Transparent != 1 || got.Instants != 1 || got.Floating != 4 ||
		got.Clipped != 1 || got.Outside != 1 || got.Rounded != 1 || got.WindowMinutes != 23*60 || got.BusyMinutes != 101 ||
		got.Participant == nil || len(got.Participant.Busy) != 2 || got.Participant.Zone != q.Zone {
		t.Fatal(got)
	}
	want := []busyPeriod{{Start: "2028-03-12T05:00:00Z", End: "2028-03-12T05:10:00Z"}, {Start: "2028-03-12T06:30:00Z", End: "2028-03-12T08:01:00Z"}}
	if !slices.Equal(got.Participant.Busy, want) {
		t.Fatal(got.Participant.Busy)
	}
	data, _ := json.Marshal(got)
	for _, s := range []string{"Private", "private", "Secret", "guest", "ATTENDEE", "VALARM", "DESCRIPTION", "example.com"} {
		if strings.Contains(string(data), s) {
			t.Error("source text escaped the conversion", s)
		}
	}
}

func TestPublishedPeriodsMergeAcrossFoldedLinesButFreePeriodsDoNotCancelBusy(t *testing.T) {
	q := busyFixture(`METHOD:REPLY
BEGIN:VFREEBUSY
UID:source-a
DTSTART:20280312T050000Z
DTEND:20280312T150000Z
FREEBUSY:20280312T080000Z/20280312T090000Z,
 20280312T090000Z/PT1H
FREEBUSY;FBTYPE=FREE:20280312T074500Z/20280312T100000Z
FREEBUSY;FBTYPE=BUSY-TENTATIVE:20280312T101000Z/PT30M
END:VFREEBUSY
BEGIN:VFREEBUSY
UID:source-b
DTSTART:20280312T140000Z
DTEND:20280313T040000Z
FREEBUSY;FBTYPE=BUSY-UNAVAILABLE:20280312T221500Z/20280312T225500Z
END:VFREEBUSY`)
	got := readBusyFixture(t, q)
	if got.FreeBusy != 2 || got.Periods != 5 || got.Free != 1 || got.PublishedMinutes != 1380 || got.WindowMinutes != 1380 ||
		got.BusyMinutes != 190 || got.ReservedMinutes != 190 || got.AddedMinutes != 0 || got.Segments != 3 || got.Participant == nil {
		t.Fatal(got)
	}
	q.Join = 10
	joined := readBusyFixture(t, q)
	if joined.BusyMinutes != 190 || joined.ReservedMinutes != 200 || joined.AddedMinutes != 10 || joined.Segments != 2 ||
		joined.Participant == nil || joined.Participant.Busy[0].End != "2028-03-12T10:40:00Z" {
		t.Fatal(joined)
	}
}

func TestAllDayEventsUseExclusiveEndsAndRealLocalDayLengths(t *testing.T) {
	for _, tc := range []struct {
		from, until string
		minutes     int
	}{
		{"2028-03-11", "20280313", 47 * 60}, {"2028-11-04", "20281106", 49 * 60},
	} {
		d := strings.ReplaceAll(tc.from, "-", "")
		for _, end := range []string{"DTEND;VALUE=DATE:" + tc.until, "DURATION:P2D"} {
			q := busyFixture("BEGIN:VEVENT\nDTSTART;VALUE=DATE:" + d + "\n" + end + "\nEND:VEVENT")
			q.From, q.Days = tc.from, 3
			got := readBusyFixture(t, q)
			if got.AllDay != 1 || got.BusyMinutes != tc.minutes || got.WindowMinutes != tc.minutes+1440 || got.Participant == nil || len(got.Participant.Busy) != 1 {
				t.Fatal(got)
			}
		}
	}
	q := busyFixture("BEGIN:VEVENT\nDTSTART;VALUE=DATE:20280312\nEND:VEVENT")
	if got := readBusyFixture(t, q); got.BusyMinutes != 23*60 {
		t.Fatal(got)
	}
}

func TestNeverTruncatesABusyParticipantAtSixteenIntervals(t *testing.T) {
	var blocks []string
	for i := range 17 {
		blocks = append(blocks, fmt.Sprintf("BEGIN:VEVENT\nDTSTART:20280312T%02d0000Z\nDURATION:PT55M\nEND:VEVENT", i+5))
	}
	q := busyFixture(strings.Join(blocks, "\n"))
	got := readBusyFixture(t, q)
	if !got.TooMany || got.Participant != nil || got.Segments != 17 || got.BusyMinutes != 935 {
		t.Fatal(got)
	}
	q.Join = 4
	if still := readBusyFixture(t, q); !still.TooMany || still.Participant != nil {
		t.Fatal(still)
	}
	q.Join = 5
	merged := readBusyFixture(t, q)
	if merged.Participant == nil || len(merged.Participant.Busy) != 1 || merged.BusyMinutes != 935 || merged.AddedMinutes != 80 || merged.ReservedMinutes != 1015 {
		t.Fatal(merged)
	}
}

func TestCalendarDayAndElapsedDayAreDistinctAroundAClockChange(t *testing.T) {
	for _, tc := range []struct {
		duration string
		want     int
	}{
		{"P1D", 23 * 60}, {"PT24H", 24 * 60}, {"P1DT30M", 23*60 + 30},
	} {
		q := busyFixture("BEGIN:VEVENT\nDTSTART;TZID=America/New_York:20280311T130000\nDURATION:" + tc.duration + "\nEND:VEVENT")
		q.From, q.Days = "2028-03-11", 2
		if got := readBusyFixture(t, q); got.BusyMinutes != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestPartialFreeBusyWindowsStayVisibleEvenWhenNoTimerIsBusy(t *testing.T) {
	q := busyFixture("BEGIN:VFREEBUSY\nDTSTART:20280312T123000Z\nDTEND:20280312T143000Z\nFREEBUSY;FBTYPE=FREE:20280312T123000Z/PT2H\nEND:VFREEBUSY")
	got := readBusyFixture(t, q)
	if got.WindowMinutes != 1380 || got.PublishedMinutes != 120 || !got.PartialPublication || got.BusyMinutes != 0 || got.Segments != 0 || got.Free != 1 ||
		got.Participant == nil || len(got.Participant.Busy) != 0 {
		t.Fatal(got)
	}
	q.Calendar = calendarText("BEGIN:VFREEBUSY\nFREEBUSY;FBTYPE=X-RESERVED:20280312T130000Z/PT1H\nEND:VFREEBUSY")
	got = readBusyFixture(t, q)
	if got.PublishedMinutes != 0 || got.BusyMinutes != 60 {
		t.Fatal(got)
	}
}

func TestRejectUnresolvedCalendarDataWithoutReturningPartialIntervals(t *testing.T) {
	good := "BEGIN:VEVENT\nDTSTART:20280312T100000Z\nDURATION:PT10M\nEND:VEVENT\n"
	for _, tc := range []struct {
		event string
		want  error
	}{
		{"DTSTART:20280312T023000\nDURATION:PT10M", errBusyClock},
		{"DTSTART;TZID=America/New_York:20281105T011500\nDURATION:PT30M", errBusyClock},
		{"DTSTART;TZID=Custom/Private:20280312T170000\nDURATION:PT30M", errZone},
		{"DTSTART;TZID=Local:20280312T170000\nDURATION:PT30M", errZone},
		{"DTSTART:20280312T123000Z\nRRULE:FREQ=WEEKLY", errBusySeries},
		{"DTSTART:20280312T123000Z\nRDATE:20280313T123000Z", errBusySeries},
		{"DTSTART:20280312T123000Z\nRECURRENCE-ID:20280312T100000Z", errBusySeries},
		{"DTSTART:20280312T123000Z\nEXDATE:20280313T100000Z", errBusySeries},
		{"DTSTART:20280312T123000Z\nDURATION:-PT1H", errBusyFormat},
		{"DTSTART:20280312T123000Z\nDURATION:PT1M1H", errBusyFormat},
		{"DTSTART:20280312T123000Z\nDURATION:PT1H1H", errBusyFormat},
		{"DTSTART:20280312T123000Z\nDURATION:PT0S", errBusyFormat},
		{"DTSTART:20280312T123000Z\nDURATION:P1DT", errBusyFormat},
		{"DTSTART:20280312T123000Z\nDURATION:PT999999H", errBusyLimit},
		{"DTSTART:20280312T100000Z\nDTEND:20280312T090000Z", errBusyFormat},
		{"DTSTART;VALUE=DATE:20280312\nDTEND:20280313T050000Z", errBusyFormat},
		{"DTSTART;VALUE=DATE:20280312\nDURATION:PT24H", errBusyFormat},
		{"DTSTART:20280312T100000Z\nDTEND:20280312T120000Z\nDURATION:PT2H", errBusyFormat},
		{"DTSTART:20280312T100000Z\nDTSTART:20280312T110000Z", errBusyFormat},
		{"DTSTART;TZID=UTC:20280312T100000Z", errBusyFormat},
		{"DTSTART;VALUE=DATE;value=DATE:20280312", errBusyFormat},
		{"DTSTART;ENCODING=BASE64:20280312T100000Z", errBusyFormat},
		{"DTSTART:20280312T100000Z\nSTATUS:UNKNOWN", errBusyFormat},
		{"DTSTART:20280312T100000Z\nTRANSP:UNKNOWN", errBusyFormat},
		{"DTSTART:20280312T240000Z", errBusyFormat},
		{"DTEND:20280312T093000Z", errBusyFormat},
	} {
		q := busyFixture(good + "BEGIN:VEVENT\n" + tc.event + "\nEND:VEVENT")
		raw, _ := json.Marshal(q)
		if got, err := convertBusy(t.Context(), raw); !errors.Is(err, tc.want) || got.Participant != nil || got.Events != 0 {
			t.Errorf("%s: %v %+v", tc.event, err, got)
		}
	}
	for _, text := range []string{
		"METHOD:REQUEST\nBEGIN:VFREEBUSY\nDTSTART:20280312T100000Z\nDTEND:20280312T110000Z\nEND:VFREEBUSY",
		"BEGIN:VFREEBUSY\nFREEBUSY:20280312T100000Z/20280312T090000Z\nEND:VFREEBUSY",
		"BEGIN:VFREEBUSY\nFREEBUSY:20280312T100000/PT2H\nEND:VFREEBUSY",
		"BEGIN:VFREEBUSY\nFREEBUSY:20280312T100000Z/PT2H,\nEND:VFREEBUSY",
		"BEGIN:VFREEBUSY\nDTSTART:20280312T100000Z\nEND:VFREEBUSY",
		"BEGIN:VFREEBUSY\nDTSTART:20280312T100000Z\nDTEND:20280312T110000Z\nFREEBUSY:20280312T093000Z/PT1H\nEND:VFREEBUSY",
		"BEGIN:VEVENT\nDTSTART:20280312T100000Z\nEND:VFREEBUSY",
		"BEGIN:VEVENT\nBEGIN:VEVENT\nEND:VEVENT\nEND:VEVENT",
		"BEGIN:VEVENT\nUID:an-id\nSTATUS:CANCELLED\nEND:VEVENT\nBEGIN:VEVENT\nUID:an-id\nSTATUS:CANCELLED\nEND:VEVENT",
		"BEGIN:VTODO\nSUMMARY:Ignored\nEND:VTODO",
		"BEGIN:VEVENT\nSUMMARY:" + strings.Repeat("x", 8193) + "\nEND:VEVENT",
		"BEGIN:VEVENT\nDTSTART:20280312T123000Z\nBEGIN:VALARM\nEND:VEVENT",
		"BEGIN:VEVENT\nSUMMARY;CN=\"open:bad\nEND:VEVENT",
		strings.Repeat(good, 129),
	} {
		raw, _ := json.Marshal(busyFixture(text))
		if got, err := convertBusy(t.Context(), raw); err == nil || got.Participant != nil {
			t.Error("accepted invalid calendar", text[:min(60, len(text))])
		}
	}
	valid, _ := json.Marshal(busyFixture(good))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := convertBusy(ctx, valid); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCalendarScopeAndBusyMergingAreStrict(t *testing.T) {
	for _, extra := range []string{
		`"days":0`, `"days":15`, `"join_gap_minutes":-1`, `"join_gap_minutes":61`, `"url":"https://example.com/calendar"`,
		`"zone":"UTC"`, `"days":1,"days":2`, `"participants":[]`, `"From":"2028-03-13"`, `"days":null`,
	} {
		raw := fmt.Sprintf(`{"from":"2028-03-01","zone":"UTC","icalendar":%q,%s}`,
			calendarText("BEGIN:VEVENT\nDTSTART:20280301T120000Z\nDURATION:PT30M\nEND:VEVENT"), extra)
		if result, err := convertBusy(t.Context(), []byte(raw)); err == nil || result.Participant != nil {
			t.Error(extra)
		}
	}
	q := busyFixture(`BEGIN:VTIMEZONE
TZID:America/New_York
BEGIN:DAYLIGHT
RRULE:FREQ=YEARLY;BYMONTH=3
END:DAYLIGHT
END:VTIMEZONE
BEGIN:VEVENT
dtstart;tzid="America/New_York":20280312T122500
dtend:20280312T173000Z
END:VEVENT
BEGIN:VEVENT
DTSTART:20280312T170000Z
DURATION:PT10M
END:VEVENT
BEGIN:VEVENT
DTSTART:20280312T173030Z
DURATION:PT10S
END:VEVENT`)
	got := readBusyFixture(t, q)
	if got.Segments != 1 || got.BusyMinutes != 66 || got.Rounded != 1 || got.Join != 0 || got.AddedMinutes != 0 {
		t.Fatal(got)
	}
}

func TestBusyLimitsStopBeforeAcceptingAPartialCalendar(t *testing.T) {
	content := strings.Repeat("FREEBUSY:20280312T100000Z/PT1M\n", maxPublishedPeriods+1)
	for _, raw := range []string{
		calendarText("BEGIN:VFREEBUSY\n" + content + "END:VFREEBUSY"),
		calendarText("BEGIN:VEVENT\nSUMMARY:" + strings.Repeat("a\n b", maxBusyBytes/16) + "\nEND:VEVENT"),
		calendarText("BEGIN:VEVENT\nDTSTART:20280312T010000\n" + strings.Repeat("X-V:1\n", 4096) + "END:VEVENT"),
	} {
		input, _ := json.Marshal(busyInput{Zone: "UTC", From: "2028-03-11", Calendar: raw})
		if got, err := convertBusy(t.Context(), input); !errors.Is(err, errBusyLimit) || got.Participant != nil {
			t.Fatal(got, err)
		}
	}
}
