package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

var hoursEnd = time.Date(2028, 3, 6, 0, 0, 0, 0, time.UTC) // Monday after a leap day

type messageSlot struct{ day, hour, count int }

func savedActivity(t *testing.T, end time.Time, slots ...messageSlot) reviewData {
	t.Helper()
	d := historyReview(end, "en", 0, 0)
	page := pageForReview(t, d, reviewPageKindRhythm)
	for i := range page.Days {
		clear(page.Days[i].Hours)
	}
	total := 0
	for _, s := range slots {
		page.Days[s.day].Hours[s.hour] += s.count
		total += s.count
	}
	for i, source := range d.Sources {
		if source.Source == reviewSourceAssistant {
			d.Sources[i].Count = total
		}
	}
	summary := pageForReview(t, d, reviewPageKindSummary)
	for i, m := range summary.Measures {
		if recognizes(m.Label, "measure_messages") {
			summary.Measures[i].Value = total
		}
	}
	return d
}

func messageHours(t *testing.T, raw string) hourOptions {
	t.Helper()
	opts, err := readOptions(hoursTool, json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	return opts.hours
}

func TestPersonalHoursCountBoundariesAndReclassification(t *testing.T) {
	d := savedActivity(t, hoursEnd,
		messageSlot{0, 8, 2}, messageSlot{0, 9, 4}, messageSlot{0, 17, 5}, messageSlot{0, 18, 3},
		messageSlot{1, 10, 2}, messageSlot{2, 19, 6}, messageSlot{5, 12, 7})
	opts := messageHours(t, `{"compare_schedule":{"start_hour":10,"end_hour":20},"show_days":true}`)
	point := extractPoint(d)
	actual := classifyWeek(point, opts)
	if actual.quality != measured || actual.total != 29 || actual.active != 4 {
		t.Fatal(actual)
	}
	if actual.primary.inside != 11 || actual.primary.outside != 18 || actual.primary.outsideDays != 3 ||
		actual.primary.peakHour != 12 || actual.primary.peakCount != 7 {
		t.Fatal(actual.primary)
	}
	// Under the later schedule, the four 09:00 messages move out.
	// Three at 18:00 and six at 19:00 move in. Saturday stays outside.
	if actual.alternate.inside != 16 || actual.alternate.outside != 13 || actual.enter != 9 || actual.leave != 4 {
		t.Fatal(actual)
	}
	if actual.days[0].date != "2028-02-28" || actual.days[1].date != "2028-02-29" || actual.days[0].outside != 5 ||
		actual.days[0].otherOutside != 6 || actual.days[5].outside != 7 {
		t.Fatal(actual.days)
	}
	// The validated numerical projection owns its copy of the grid.
	pageForReview(t, d, reviewPageKindRhythm).Days[0].Hours[8] = 500
	if !reflect.DeepEqual(actual, classifyWeek(point, opts)) {
		t.Fatal("grid still references storage")
	}
}

func TestOvernightHoursUseTheStartingWeekdayAcrossBothWeekEdges(t *testing.T) {
	d := savedActivity(t, hoursEnd,
		messageSlot{0, 1, 1}, messageSlot{0, 6, 2}, messageSlot{0, 22, 4}, messageSlot{1, 5, 8},
		messageSlot{1, 6, 16}, messageSlot{5, 1, 32}, messageSlot{6, 21, 64}, messageSlot{6, 22, 128})
	o := messageHours(t, `{"schedule":{"weekdays":[7,1],"start_hour":22,"end_hour":6}}`)
	actual := classifyWeek(extractPoint(d), o)
	if actual.primary.inside != 141 || actual.primary.outside != 114 || actual.primary.outsideDays != 4 ||
		actual.days[0].outside != 2 || actual.days[1].outside != 16 || actual.days[6].outside != 64 {
		t.Fatal(actual)
	}
	all := messageHours(t, `{"schedule":{"start_hour":0,"end_hour":24,"weekdays":[1,2,3,4,5,6,7]}}`)
	w := classifyWeek(extractPoint(d), all)
	if w.primary.outside != 0 || w.primary.inside != 255 || w.primary.peakCount != 0 {
		t.Fatal(w)
	}
}

func TestMessageHoursRequireAnUnambiguousSchedule(t *testing.T) {
	for _, raw := range []string{
		`{"schedule":null}`, `{"schedule":{}}`, `{"schedule":{"start_hour":8}}`, `{"schedule":{"start_hour":8,"end_hour":8}}`,
		`{"schedule":{"start_hour":8.5,"end_hour":20}}`, `{"schedule":{"start_hour":24,"end_hour":8}}`,
		`{"schedule":{"start_hour":8,"end_hour":25}}`, `{"schedule":{"start_hour":0,"end_hour":0}}`,
		`{"schedule":{"start_hour":9,"start_hour":11,"end_hour":18}}`,
		`{"schedule":{"Start_Hour":9,"end_hour":18}}`, `{"schedule":{"start_hour":9,"end_hour":18,"weekdays":[1,1]}}`,
		`{"schedule":{"start_hour":9,"end_hour":18,"weekdays":[]}}`, `{"schedule":{"start_hour":9,"end_hour":18,"weekdays":[0]}}`,
		`{"schedule":{"start_hour":9,"end_hour":18,"weekdays":[1,null]}}`, `{"compare_schedule":{"start_hour":9,"end_hour":18}}`,
		`{"show_days":null}`, `{"show_days":1}`, `{"show_days":true,"show_days":false}`,
		`{"against":"2028-W06"}`, `{"weeks":1}`, `{"show_titles":true}`, `{"show_projects":true}`,
		`{"end_week":"2028-W72"}`, `{"show_days":true}{}`,
	} {
		if _, err := readOptions(hoursTool, json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, tool := range []historyTool{compareTool, projectTool, followupTool, trendsTool} {
		if _, err := readOptions(tool, json.RawMessage(`{"show_days":true}`)); err == nil {
			t.Fatal("leaked options to", tool)
		}
	}
}

func TestMessageHoursCoverageNeverConvertsUnavailableToSilence(t *testing.T) {
	o := messageHours(t, "{}")
	for _, mode := range []string{"zero", "missing", "off", "mismatch", "partial", "short", "negative", "duplicate", "future"} {
		t.Run(mode, func(t *testing.T) {
			d := savedActivity(t, friday)
			page := pageForReview(t, d, reviewPageKindRhythm)
			switch mode {
			case "missing":
				page.Kind = reviewPageKind{}
			case "off", "partial":
				for i, s := range d.Sources {
					if s.Source != reviewSourceAssistant {
						continue
					}
					if mode == "off" {
						d.Sources[i].Used = false
						d.Sources[i].Note = textFor("en", "source_off")
					} else {
						d.Sources[i].Note = textFor("en", "source_incomplete")
					}
				}
			case "mismatch":
				page.Days[1].Hours[3] = 3
			case "short":
				page.Days[2].Hours = []int{0}
			case "negative":
				page.Days[4].Hours[7] = -1
			case "duplicate":
				d.Pages = append(d.Pages, *page)
			case "future":
				d = savedActivity(t, friday, messageSlot{6, 17, 1})
			}
			w := classifyWeek(extractPoint(d), o)
			if mode == "zero" {
				if w.quality != measured || w.total != 0 || w.active != 0 {
					t.Fatal(w)
				}
			} else if w.quality == measured {
				t.Fatal("false zero", w)
			}
		})
	}
}

func TestMessageHoursMedianUsesOnlyComparablePriorPeriods(t *testing.T) {
	d := func(end time.Time, n int) reviewPoint {
		return extractPoint(savedActivity(t, end, messageSlot{0, 1, n}))
	}
	points := []reviewPoint{
		d(friday.AddDate(0, 0, -35), 3),
		d(friday.AddDate(0, 0, -28), 4),
		{id: weekID("2026-W46"), state: "missing"},
		d(friday.AddDate(0, 0, -14).Add(time.Hour), 99),
		d(friday.AddDate(0, 0, -5), 77),
		d(friday, 6),
	}
	report := analyzeHours(points, messageHours(t, "{}"))
	if report.baseline == nil || report.baseline.samples != 2 || report.baseline.median != 3.5 || report.baseline.difference != 2.5 ||
		report.gaps != 1 || report.misaligned != 2 {
		t.Fatal(report)
	}
	points[len(points)-1] = reviewPoint{id: weekID("2026-W49"), state: "failed"}
	if analyzeHours(points, messageHours(t, "{}")).baseline != nil {
		t.Fatal("substituted older week for missing latest")
	}
}

func TestMessageHoursReadThroughHostAndRespectPrivacy(t *testing.T) {
	f := testService(t, friday)
	for i := range 4 {
		d := savedActivity(t, friday.AddDate(0, 0, -i*7), messageSlot{1, 9, 2}, messageSlot{2, 22, 3})
		d.Title = "private review heading"
		d.Pages[0].Script = "hidden summary"
		d.Meeting = &reviewMeeting{State: reviewMeetingStateBooked, TodoID: "private task", At: "2026-12-10T05:00:00Z"}
		if err := f.saveReview(t.Context(), storedReview{reviewData: d}); err != nil {
			t.Fatal(err)
		}
	}
	for _, method := range []string{"models.complete", "activity.read", "appointments.book", "storage.transaction"} {
		f.host.Answer(method, func(json.RawMessage) (any, error) {
			t.Errorf("unexpected call %s", method)
			return nil, errors.New("unrequested source")
		})
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		point := extractPoint(savedActivity(t, friday, messageSlot{1, 9, 2}, messageSlot{2, 22, 3}))
		out := renderHours(lang, []reviewPoint{point}, messageHours(t, `{"show_days":true}`))
		if !strings.Contains(out.Text, textFor(lang, "history_hours_title")) || !strings.Contains(out.Text, "2026-12-04") || strings.ContainsAny(out.Text, "{}") {
			t.Fatal(lang, out.Text)
		}
	}
	out := callHistory(t, f, hoursTool, `{"weeks":4,"show_days":true,"compare_schedule":{"start_hour":22,"end_hour":6}}`)
	for _, v := range []string{"private", "hidden", "{", "}"} {
		if strings.Contains(out.Text, v) {
			t.Fatal("unexpected data", v)
		}
	}
	if len(out.Views) != 0 || !strings.Contains(out.Text, "2026-W49") || !strings.Contains(out.Text, "22:00") || !strings.Contains(out.Text, "17:00") {
		t.Fatal(out)
	}
}

func TestEveryWeekdayAndHourHasOneClassification(t *testing.T) {
	for start := 0; start < 24; start += 3 {
		for end := 1; end <= 24; end += 3 {
			if start == end {
				continue
			}
			input := fmt.Sprintf(`{"schedule":{"start_hour":%d,"end_hour":%d,"weekdays":[1,3,7]}}`, start, end)
			o := messageHours(t, input)
			var slots []messageSlot
			for day := range 7 {
				for hour := range 24 {
					slots = append(slots, messageSlot{day, hour, 1})
				}
			}
			got := classifyWeek(extractPoint(savedActivity(t, hoursEnd, slots...)), o)
			inside := 3 * ((end - start + 24) % 24)
			if start == 0 && end == 24 {
				inside = 3 * 24
			}
			if got.primary.inside != inside || got.primary.outside != 168-inside || got.total != 168 {
				t.Fatalf("%s: %+v", input, got)
			}
		}
	}
}

func TestHoursRetryReplacesTheEntirePreviousGrid(t *testing.T) {
	a := savedActivity(t, friday, messageSlot{0, 20, 3})
	b := savedActivity(t, friday, messageSlot{0, 20, 8})
	source := newHistory(a)
	source.revisions = []string{"before", "after", "after", "after"}
	source.modify = func(read int, d *reviewData) {
		if read == 1 {
			source.data[b.ID] = b
		}
	}
	points, err := loadHistory(t.Context(), source, historyQuery{length: 2})
	if err != nil || len(points) != 2 || source.indexReads != 4 {
		t.Fatal(err, len(points), source.indexReads)
	}
	got := analyzeHours(points, messageHours(t, `{}`))
	if got.gaps != 1 || got.weeks[1].primary.outside != 8 {
		t.Fatal(got)
	}
	source = newHistory(a)
	source.revisions = []string{"a", "b", "c", "d"}
	if result, err := loadHistory(t.Context(), source, historyQuery{length: 2}); !errors.Is(err, errArchiveChanged) || result != nil {
		t.Fatal(result, err)
	}
}

func TestHoursPreserveSavedDatesAcrossNonWholeHourOffsetsAndClockChanges(t *testing.T) {
	kathmandu := time.FixedZone("example", 5*3600+45*60)
	end := time.Date(2028, 3, 3, 17, 30, 0, 0, kathmandu)
	d := savedActivity(t, end, messageSlot{6, 17, 5})
	point := extractPoint(d)
	opts := messageHours(t, `{"schedule":{"start_hour":8,"end_hour":17},"show_days":true}`)
	got := classifyWeek(point, opts)
	if got.primary.outside != 5 || got.days[6].date != "2028-03-03" || got.primary.peakHour != 17 {
		t.Fatal(got)
	}
	for _, locale := range []string{"en", "ja", "zh-Hans"} {
		message := renderHours(locale, []reviewPoint{point}, opts).Text
		if !strings.Contains(message, "17:30") || !strings.Contains(message, textFor(locale, "history_hours_partial_day")) {
			t.Fatal(locale, message)
		}
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 3, 13, 17, 0, 0, 0, ny)
	var points []reviewPoint
	for _, offset := range []int{-14, -7, 0} {
		points = append(points, extractPoint(savedActivity(t, after.AddDate(0, 0, offset), messageSlot{1, 1, 4})))
	}
	report := analyzeHours(points, messageHours(t, `{"schedule":{"start_hour":22,"end_hour":6,"weekdays":[6]}}`))
	if report.baseline == nil || report.baseline.samples != 2 || report.baseline.median != 0 || report.weeks[2].primary.inside != 4 {
		t.Fatal(report)
	}
}

func TestHoursResultIsBoundedAtFullPeriodCount(t *testing.T) {
	opts := messageHours(t, `{"weeks":12,"show_days":true,"compare_schedule":{"start_hour":22,"end_hour":6,"weekdays":[7,6,5,4,3,2,1]}}`)
	var points []reviewPoint
	for i := range maxHistoryWeeks {
		end := friday.AddDate(0, 0, -7*(maxHistoryWeeks-i-1))
		points = append(points, extractPoint(savedActivity(t, end, messageSlot{0, 21, 499999999}, messageSlot{1, 20, 499999999})))
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		result := renderHours(lang, points, opts)
		if len(result.Views) > 0 || len(result.Text) > 16<<10 || strings.ContainsAny(result.Text, "{}") ||
			!strings.Contains(result.Text, "999999998") || !strings.Contains(result.Text, textFor(lang, "history_hours_daily")) {
			t.Fatal(lang, len(result.Text), result.Text)
		}
	}
}

func TestHoursLongestRunAndPeakTiesStayWithinOneWeek(t *testing.T) {
	d := savedActivity(t, hoursEnd, messageSlot{0, 23, 3}, messageSlot{1, 6, 2}, messageSlot{2, 6, 1}, messageSlot{4, 10, 8}, messageSlot{6, 1, 1})
	got := classifyWeek(extractPoint(d), messageHours(t, `{}`))
	if got.primary.longest != 3 || got.primary.peakHour != 6 || got.primary.peakCount != 3 || got.primary.outsideDays != 4 || got.primary.inside != 8 {
		t.Fatal(got)
	}
}
