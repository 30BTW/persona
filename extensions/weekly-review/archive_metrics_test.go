package main

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Exercise the real review builder. Keep every record synthetic and leave
// only the deliberate repeated labels shared across windows.
func historyReview(end time.Time, lang string, done, stuck int) reviewData {
	start, to, id, _ := windowAt(end, end.Location())
	in := facts{todosOn: true, assistantOn: true}
	for i := range done {
		in.todos = append(in.todos, todo{ID: fmt.Sprintf("done-%02d", i), Title: fmt.Sprintf("Finished %02d", i), Project: fmt.Sprintf("Project %d", i),
			Created: start.Add(time.Minute), Updated: start.Add(time.Hour), Closed: start.Add(2 * time.Hour)})
	}
	for i := range stuck {
		in.todos = append(in.todos, todo{ID: fmt.Sprintf("open-%02d", i), Title: fmt.Sprintf("Unresolved %02d", i), Project: "Shared work",
			Created: start.AddDate(0, 0, -2), Updated: start.AddDate(0, 0, -1)})
	}
	for day := range windowDays {
		d := start.AddDate(0, 0, day)
		in.messages = append(in.messages, wire.ActivityHour{Date: d.Format(time.DateOnly), Hour: 9, Count: day + 1})
	}
	pages, sources := pagesOf(lang, end.Location(), start, to, in)
	return reviewData{ID: id, From: stamp(start, end.Location()), To: stamp(to, end.Location()), Version: 1, State: reviewStateReady,
		Title: "Review heading", UpdatedAt: stamp(to, end.Location()), Pages: pages, Sources: sources}
}

func pageForReview(t *testing.T, d reviewData, kind reviewPageKind) *reviewPage {
	t.Helper()
	for i := range d.Pages {
		if d.Pages[i].Kind == kind {
			return &d.Pages[i]
		}
	}
	t.Fatalf("missing %s", kind.String())
	return nil
}

func TestHistoryWeekBoundaries(t *testing.T) {
	ids, err := weeksEnding(weekID("2027-W02"), 4)
	if err != nil || !slices.Equal(ids, []reviewID{weekID("2026-W52"), weekID("2026-W53"), weekID("2027-W01"), weekID("2027-W02")}) {
		t.Fatal(ids, err)
	}
	for _, input := range []string{"not-a-week", "2027-W53", "2027-W00", "2027-W54", "0001-W01", "2027-W1"} {
		if _, err := weeksEnding(weekID(input), 2); !errors.Is(err, errBadPeriod) {
			t.Errorf("%s accepted: %v", input, err)
		}
	}
	midnight := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)
	data := historyReview(midnight, "en", 0, 0)
	w, valid := savedWindow(data)
	if !valid || w.id.String() != "2026-W53" || w.cutoff != 1440 || w.last.Format(time.DateOnly) != "2027-01-03" {
		t.Fatal(w)
	}
	data.ID = weekID("2027-W01")
	if _, ok := savedWindow(data); ok {
		t.Fatal("accepted a window in another week")
	}
	invalid := historyReview(friday, "en", 0, 0)
	invalid.From = invalid.To
	if extractPoint(invalid).state != "invalid" {
		t.Fatal("empty interval")
	}
}

func TestHistoryCompareWindowsAcrossDSTAndOverlaps(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	last := time.Date(2026, 3, 13, 17, 0, 0, 0, zone)
	for _, tc := range []struct {
		start time.Time
		want  comparability
	}{
		{last.AddDate(0, 0, -7), aligned},
		{last.AddDate(0, 0, -14), aligned},
		{last.AddDate(0, 0, -7).Add(-time.Hour), differentSchedule},
		{last.AddDate(0, 0, -8), differentSchedule},
		{last.AddDate(0, 0, -5), overlappingWindow},
	} {
		earlier := extractPoint(historyReview(tc.start, "zh-Hans", 1, 0))
		later := extractPoint(historyReview(last, "ja", 4, 1))
		got := comparePoints(earlier, later)
		if got.alignment != tc.want {
			t.Errorf("%v = %v", tc, got.alignment)
		}
		if tc.want == aligned {
			if got.differences[completed] != 3 || got.differences[stalled] != 1 {
				t.Fatal(got)
			}
		} else if len(got.differences) != 0 {
			t.Fatal("reported a misleading difference")
		}
	}
	if compareWindows(weekWindow{}, weekWindow{}) != unavailableWindow {
		t.Fatal("missing window")
	}
}

func TestHistoryReadsTheExistingCountsAndDisplayLimits(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		d := historyReview(friday, lang, 16, 11)
		p := extractPoint(d)
		if p.state != "ready" || p.hidden != 3 || len(p.visible) != stuckItems {
			t.Fatalf("%s: %+v", lang, p)
		}
		want := map[measureName]int{completed: 16, opened: 16, workedOn: 16, stalled: 11, ownerMessages: 28, activeDays: 7, weekendMessages: 3}
		for key, n := range want {
			if m := p.value(key); m != observed(n) {
				t.Errorf("%s %s = %v, want %d", lang, key, m, n)
			}
		}
		if p.peak == nil || p.peak.start != 7 || p.peak.count != 28 {
			t.Fatal(p.peak)
		}
		// Language changes and order do not swap the meaning of summary metrics.
		page := pageForReview(t, d, reviewPageKindSummary)
		slices.Reverse(page.Measures)
		after := extractPoint(d)
		if !reflect.DeepEqual(p.measures, after.measures) {
			t.Fatal("measure order affected interpretation")
		}
	}
}

func TestZeroCoverageAndInconsistentArchiveData(t *testing.T) {
	empty := historyReview(friday, "en", 0, 0)
	if p := extractPoint(empty); p.value(completed) != observed(0) || p.value(stalled) != observed(0) {
		t.Fatal("measured zero became missing")
	}
	for _, tc := range []struct {
		label   string
		quality coverage
	}{
		{"source_off", switchedOff}, {"source_incomplete", incomplete}, {"source_failed", unavailable},
	} {
		d := historyReview(friday, "en", 0, 0)
		d.Sources[0] = reviewSourceUse{Source: reviewSourceTodos, Note: textFor("ja", tc.label)}
		p := extractPoint(d)
		if p.value(completed) != omitted(tc.quality) || !p.value(ownerMessages).known() {
			t.Fatalf("%s: %+v", tc.label, p)
		}
	}
	cases := []struct {
		name   string
		bad    measureName
		change func(*reviewData)
	}{
		{"legacy missing sources", completed, func(d *reviewData) { d.Sources = nil }},
		{"duplicate source", stalled, func(d *reviewData) { d.Sources = append(d.Sources, d.Sources[0]) }},
		{"unknown label", opened, func(d *reviewData) { pageForReview(t, *d, reviewPageKindSummary).Measures[1].Label = "Future" }},
		{"contradictory counts", completed, func(d *reviewData) { pageForReview(t, *d, reviewPageKindSummary).Measures[0].Value++ }},
		{"negative more", stalled, func(d *reviewData) { pageForReview(t, *d, reviewPageKindStuck).More = -1 }},
		{"wrong effort unit", workedOn, func(d *reviewData) { pageForReview(t, *d, reviewPageKindEffort).Measures[0].Unit = reviewUnitMessages }},
		{"bad hour", activeDays, func(d *reviewData) { pageForReview(t, *d, reviewPageKindRhythm).Days[1].Hours[1] = -1 }},
		{"short row", weekendMessages, func(d *reviewData) { pageForReview(t, *d, reviewPageKindRhythm).Days[1].Hours = []int{1} }},
		{"wrong day", activeDays, func(d *reviewData) { pageForReview(t, *d, reviewPageKindRhythm).Days[1].Date = "2024-01-01" }},
		{"after cutoff", activeDays, func(d *reviewData) {
			day := pageForReview(t, *d, reviewPageKindRhythm).Days[6]
			day.Hours[9], day.Hours[18] = 0, 7
		}},
		{"duplicate rhythm", activeDays, func(d *reviewData) { d.Pages = append(d.Pages, *pageForReview(t, *d, reviewPageKindRhythm)) }},
		{"wrong total", ownerMessages, func(d *reviewData) { d.Sources[1].Count = 1 }},
		{"oversized total", ownerMessages, func(d *reviewData) { d.Sources[1].Count = maxCount + 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := historyReview(friday, "en", 2, 2)
			tc.change(&d)
			if got := extractPoint(d).value(tc.bad); got.known() {
				t.Fatal("unreliable measurement was accepted", got)
			}
		})
	}
}

func TestHistoryBaselineOmitsGapsWithoutConvertingThemToZeroes(t *testing.T) {
	first := extractPoint(historyReview(friday.AddDate(0, 0, -28), "zh-Hans", 3, 1))
	gap := reviewPoint{id: weekID("2026-W46"), state: "missing"}
	second := extractPoint(historyReview(friday.AddDate(0, 0, -14), "ja", 6, 3))
	misaligned := extractPoint(historyReview(friday.AddDate(0, 0, -8), "en", 100, 4))
	last := extractPoint(historyReview(friday, "en", 0, 2))
	points := []reviewPoint{first, gap, second, misaligned, last}
	got, ok := priorBaseline(points, completed)
	if !ok || got.samples != 2 || got.min != 3 || got.max != 6 || got.median != 4.5 || got.difference != -4.5 {
		t.Fatal(got)
	}
	summary := describeHistory(points)
	if summary.ready != 4 || summary.unavailable != 1 || summary.unaligned != 1 || summary.coverage[completed] != 4 {
		t.Fatal(summary)
	}
	if _, ok := priorBaseline([]reviewPoint{first, gap, last}, completed); ok {
		t.Fatal("need two comparable prior weeks")
	}
	if _, ok := priorBaseline([]reviewPoint{first, last, gap}, completed); ok {
		t.Fatal("missing latest cannot show a change")
	}
	if change := comparePoints(first, last); change.differences[completed] != -3 {
		t.Fatal(change)
	}
}

func TestRepeatedLabelsAreEvidenceOnlyForWhatWasVisible(t *testing.T) {
	d := historyReview(friday.AddDate(0, 0, -7), "en", 0, 5)
	page := pageForReview(t, d, reviewPageKindStuck)
	page.Items[2] = page.Items[1]
	page.Items[3].Project = "Different project"
	page.Items[4].Text = "Line\nBreak"
	p := extractPoint(d)
	q := extractPoint(historyReview(friday, "en", 0, 12))
	result := recurringLabels([]reviewPoint{p, q})
	if !result.partial || result.ambiguous != 1 || len(result.recurring) != 1 || result.recurring[0].label.title != "Unresolved 00" {
		t.Fatalf("%+v", result)
	}
	if got := recurringLabels([]reviewPoint{p, {state: "missing"}}); !got.partial || len(got.recurring) != 0 {
		t.Fatal(got)
	}
}

func TestRhythmOfRejectsPostCutoffAfterFallbackWhilePreservingRepeatedHours(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatal(err)
	}

	makeReview := func(end time.Time, loc *time.Location, lastDayHour int) reviewData {
		from, to, id, _ := windowAt(end, loc)
		inputs := facts{
			assistantOn: true,
			messages: []wire.ActivityHour{
				{Date: from.In(loc).Format(time.DateOnly), Hour: 9, Count: 3},
				{Date: to.Add(-time.Nanosecond).In(loc).Format(time.DateOnly), Hour: 0, Count: 4},
			},
		}
		pages, sources := pagesOf("en", loc, from, to, inputs)
		rev := reviewData{
			ID: id, State: reviewStateReady, Version: 1,
			From: stamp(from, loc), To: stamp(to, loc),
			Title: "Week", UpdatedAt: stamp(to, loc),
			Pages: pages, Sources: sources,
		}
		// Move the final-day count onto lastDayHour while keeping totals aligned so
		// rhythmOf's cutoff guard is the sole discriminator.
		day := &pageForReview(t, rev, reviewPageKindRhythm).Days[windowDays-1]
		day.Hours[0] = 0
		day.Hours[lastDayHour] = 4
		return rev
	}

	rejectCases := []struct {
		name string
		end  time.Time
		loc  *time.Location
		hour int
	}{
		{"NY 17:00 EST rejects Hour=17", time.Date(2026, 11, 1, 17, 0, 0, 0, ny), ny, 17},
		{"NY 17:30 EST rejects Hour=18", time.Date(2026, 11, 1, 17, 30, 0, 0, ny), ny, 18},
		{"NY repeated 01:00 EST rejects Hour=2", time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC).In(ny), ny, 2},
		{"Havana repeated 00:00 CST rejects Hour=1", time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC).In(havana), havana, 1},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			rev := makeReview(tc.end, tc.loc, tc.hour)
			point := extractPoint(rev)
			if point.value(activeDays).known() || point.value(weekendMessages).known() || point.hours != nil {
				t.Fatalf("rhythmOf accepted post-cutoff hour %d for %s..%s: active=%v hours=%v", tc.hour, rev.From, rev.To, point.value(activeDays), point.hours != nil)
			}
		})
	}

	acceptCases := []struct {
		name string
		end  time.Time
		loc  *time.Location
		hour int
	}{
		{"NY repeated 01:00 EST preserves Hour=1", time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC).In(ny), ny, 1},
		{"Havana repeated 00:00 CST preserves Hour=0", time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC).In(havana), havana, 0},
	}
	for _, tc := range acceptCases {
		t.Run(tc.name, func(t *testing.T) {
			rev := makeReview(tc.end, tc.loc, tc.hour)
			point := extractPoint(rev)
			if point.state != "ready" || point.value(activeDays) != observed(2) || point.hours == nil || point.hours[windowDays-1][tc.hour] != 4 {
				t.Fatalf("rhythmOf rejected valid repeated hour %d for %s..%s: state=%s active=%v hours=%v", tc.hour, rev.From, rev.To, point.state, point.value(activeDays), point.hours)
			}
			// Matching location agrees with fixed-offset extraction.
			inLoc := extractPointIn(rev, tc.loc)
			if inLoc.state != "ready" || inLoc.value(activeDays) != observed(2) || inLoc.hours == nil || inLoc.hours[windowDays-1][tc.hour] != 4 {
				t.Fatalf("extractPointIn rejected valid repeated hour %d in %s: %+v", tc.hour, tc.loc, inLoc)
			}
		})
	}

	// When the matching location is supplied (as in live archive tool calls),
	// non-repeated overnight hours after the fall-back day/hour are also rejected
	// via activityWindowBounds, while a mismatched travel zone falls back safely.
	for _, tc := range []struct {
		name string
		end  time.Time
		hour int
	}{
		{"NY Sunday 02:00 EST rejects Hour=2 in NY", time.Date(2026, 11, 1, 2, 0, 0, 0, ny), 2},
		{"NY Monday 01:00 EST rejects Hour=1 in NY", time.Date(2026, 11, 2, 1, 0, 0, 0, ny), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rev := makeReview(tc.end, ny, tc.hour)
			point := extractPointIn(rev, ny)
			if point.value(activeDays).known() || point.hours != nil {
				t.Fatalf("extractPointIn(%s) accepted post-cutoff hour %d for %s..%s", ny, tc.hour, rev.From, rev.To)
			}
		})
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	nyRepeated := makeReview(time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC).In(ny), ny, 1)
	if point := extractPointIn(nyRepeated, tokyo); point.state != "ready" || point.hours == nil || point.hours[windowDays-1][1] != 4 {
		t.Fatalf("mismatched travel zone broke saved NY repeated hour: %+v", point)
	}

	// End-to-end loadHistoryIn wires location through archive reads.
	mondayBad := makeReview(time.Date(2026, 11, 2, 1, 0, 0, 0, ny), ny, 1)
	source := newHistory(mondayBad)
	points, err := loadHistoryIn(t.Context(), source, ny, historyQuery{end: mondayBad.ID, length: 2})
	if err != nil || len(points) != 2 || points[1].value(activeDays).known() || points[1].hours != nil {
		t.Fatalf("loadHistoryIn(%s) accepted post-cutoff Monday 01:00 hour: err=%v points=%+v", ny, err, points)
	}
}
