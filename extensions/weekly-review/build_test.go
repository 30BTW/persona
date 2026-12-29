package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWindowAndDue(test *testing.T) {
	shanghai, _ := time.LoadLocation("Asia/Shanghai")
	ny, _ := time.LoadLocation("America/New_York")

	end := time.Date(2026, 12, 4, 17, 0, 30, 0, shanghai)
	from, to, id, week := windowAt(end, shanghai)
	if id.String() != "2026-W49" || week != 49 || !to.Equal(time.Date(2026, 12, 4, 17, 0, 0, 0, shanghai)) ||
		!from.Equal(time.Date(2026, 11, 28, 0, 0, 0, 0, shanghai)) {
		test.Fatalf("window %v–%v %s %d", from, to, id, week)
	}

	from, _, id, _ = windowAt(time.Date(2026, 12, 7, 0, 0, 0, 0, shanghai), shanghai)
	if id.String() != "2026-W49" || !from.Equal(time.Date(2026, 11, 30, 0, 0, 0, 0, shanghai)) {
		test.Fatalf("at midnight: from %v, %s", from, id)
	}

	if _, _, id, _ := windowAt(time.Date(2027, 1, 1, 12, 0, 0, 0, shanghai), shanghai); id.String() != "2026-W53" {
		test.Fatalf("new year's day: %s", id)
	}

	from, to, _, _ = windowAt(time.Date(2026, 11, 6, 12, 0, 0, 0, ny), ny)
	if !from.Equal(time.Date(2026, 10, 31, 0, 0, 0, 0, ny)) || to.Sub(from) != 6*24*time.Hour+13*time.Hour {
		test.Fatalf("across the change: %v to %v (%v)", from, to, to.Sub(from))
	}

	for _, now := range []time.Time{
		time.Date(2026, 11, 30, 0, 0, 0, 0, shanghai),
		time.Date(2026, 12, 6, 23, 59, 0, 0, shanghai),
	} {
		if got := dueIn(now, shanghai, 5, 17*60); !got.Equal(time.Date(2026, 12, 4, 17, 0, 0, 0, shanghai)) {
			test.Fatalf("due from %v: %v", now, got)
		}
	}
	if got := dueIn(time.Date(2026, 12, 2, 8, 0, 0, 0, shanghai), shanghai, 7, 23*60+30); !got.Equal(time.Date(2026, 12, 6, 23, 30, 0, 0, shanghai)) {
		test.Fatalf("Sunday due: %v", got)
	}
}

func weekFacts(loc *time.Location) (from, to time.Time, inputs facts) {
	to = time.Date(2026, 12, 4, 17, 0, 0, 0, loc)
	from = to.AddDate(0, 0, -7)
	at := func(day, hour int) time.Time { return time.Date(2026, 11, day, hour, 0, 0, 0, loc) }
	dec := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, loc) }
	makeTodo := func(id, title, project string, cancelled bool, created, updated, closed time.Time) todo {
		return todo{ID: id, Title: title, Project: project, Cancelled: cancelled,
			Created: created, Updated: updated, Closed: closed}
	}
	inputs = facts{todosOn: true, assistantOn: true, todos: []todo{
		makeTodo("a", "Ship the sign-in redesign", "app", false, at(20, 9), dec(2, 15), dec(2, 15)),
		makeTodo("b", "Write release notes", "app", false, dec(1, 10), dec(3, 10), dec(3, 10)),
		makeTodo("c", "Old finished thing", "app", false, at(1, 9), at(10, 9), at(10, 9)),
		makeTodo("d", "Cancelled this week", "billing", true, at(25, 9), dec(1, 9), dec(1, 9)),
		makeTodo("e", "Review the billing proposal", "billing", false, at(20, 9), at(28, 9), time.Time{}),
		makeTodo("f", "Fresh open one", "", false, dec(4, 9), dec(4, 9), time.Time{}),
		makeTodo("g", "Very old open one", "", false, at(1, 9), at(2, 9), time.Time{}),
	}, messages: []wire.ActivityHour{{Date: "2026-12-01", Hour: 9, Count: 1}, {Date: "2026-12-01", Hour: 10, Count: 1}, {Date: "2026-12-02", Hour: 10, Count: 1}, {Date: "2026-12-02", Hour: 11, Count: 1}, {Date: "2026-12-03", Hour: 22, Count: 1}}}
	return from, to, inputs
}

func pageOf(pages []reviewPage, kind reviewPageKind) reviewPage {
	for _, page := range pages {
		if page.Kind == kind {
			return page
		}
	}
	return reviewPage{}
}

func TestPages(test *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	from, to, inputs := weekFacts(loc)
	pages, uses := pagesOf("en", loc, from, to, inputs)
	var kinds []reviewPageKind
	for _, page := range pages {
		kinds = append(kinds, page.Kind)
	}
	if want := []reviewPageKind{reviewPageKindSummary, reviewPageKindDone, reviewPageKindStuck, reviewPageKindEffort, reviewPageKindRhythm, reviewPageKindSources}; !slices.Equal(kinds, want) {
		test.Fatalf("pages %v", kinds)
	}
	summary := pageOf(pages, reviewPageKindSummary)

	if summary.Lead != "2 done, 2 new." || len(summary.Measures) != 3 || summary.Measures[2].Value != 5 ||
		summary.Measures[2].Unit != reviewUnitMessages {
		test.Fatalf("summary %+v", summary)
	}
	done := pageOf(pages, reviewPageKindDone)
	if len(done.Items) != 2 || done.Items[0].Text != "Write release notes" || done.Items[0].At != "2026-12-03T10:00:00+08:00" {
		test.Fatalf("done %+v", done)
	}
	stuck := pageOf(pages, reviewPageKindStuck)
	if stuck.Lead != "2 open to-dos have not changed in three days or more." || len(stuck.Items) != 2 ||
		stuck.Items[0].Text != "Very old open one" || stuck.Items[1].Detail != "Unchanged for 6 days" {
		test.Fatalf("stuck %+v", stuck)
	}
	effort := pageOf(pages, reviewPageKindEffort)

	if len(effort.Measures) != 3 || effort.Measures[0].Label != "app" || effort.Measures[0].Value != 2 ||
		effort.Measures[1].Label != "billing" || effort.Measures[2].Label != "No project" ||
		effort.Lead != "app took the most: 40% of the to-dos worked on." {
		test.Fatalf("effort %+v", effort)
	}
	rhythm := pageOf(pages, reviewPageKindRhythm)
	if len(rhythm.Days) != 8 || rhythm.Days[0].Date != "2026-11-27" ||
		rhythm.Days[4].Hours[9] != 1 || rhythm.Lead != "5 messages to Persona, most between 09:00 and 12:00." {
		test.Fatalf("rhythm %+v", rhythm)
	}

	if rhythm.Days[0].Hours[16] != 0 {
		test.Fatalf("first day %v", rhythm.Days[0].Hours)
	}
	if len(uses) != 6 || !uses[0].Used || uses[0].Count != 7 || !uses[1].Used || uses[1].Count != 5 || uses[2].Used || uses[5].Used {
		test.Fatalf("uses %+v", uses)
	}
	if sources := pageOf(pages, reviewPageKindSources); sources.Lead != "From 2026-11-27 17:00 to 2026-12-04 17:00." || len(sources.Items) != 6 {
		test.Fatalf("sources %+v", sources)
	}
}

func TestPagesFollowTheSources(test *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	from, to, inputs := weekFacts(loc)

	off := inputs
	off.assistantOn, off.messages = false, nil
	pages, uses := pagesOf("en", loc, from, to, off)
	if pageOf(pages, reviewPageKindRhythm).Kind != (reviewPageKind{}) || len(pageOf(pages, reviewPageKindSummary).Measures) != 2 || uses[1].Used ||
		uses[1].Note != "Switched off in the review's settings" || pageOf(pages, reviewPageKindSources).Items[1].Detail != uses[1].Note {
		test.Fatalf("assistant off: %+v %+v", pages, uses)
	}

	failed := inputs
	failed.todos, failed.todosErr = nil, errors.New("store down")
	pages, uses = pagesOf("en", loc, from, to, failed)
	for _, kind := range []reviewPageKind{reviewPageKindDone, reviewPageKindStuck, reviewPageKindEffort} {
		if pageOf(pages, kind).Kind != (reviewPageKind{}) {
			test.Errorf("%s page from to-dos that failed", kind)
		}
	}
	if uses[0].Used || uses[0].Note != "Could not be read this time" || pageOf(pages, reviewPageKindSummary).Lead != "You wrote to Persona 5 times this week." {
		test.Fatalf("to-dos failed: %+v %+v", pageOf(pages, reviewPageKindSummary), uses)
	}
	if failed.nothingRead() {
		test.Fatal("the messages were read")
	}
	failed.messagesErr = errors.New("down too")
	if !failed.nothingRead() {
		test.Fatal("nothing was read")
	}
	none := facts{}
	if none.nothingRead() {
		test.Fatal("every source off is not a failure")
	}
	pages, _ = pagesOf("zh-Hans", loc, from, to, none)
	if len(pages) != 2 || pages[0].Lead != messages["zh-Hans"]["lead_summary_empty"] {
		test.Fatalf("everything off: %+v", pages)
	}
}

func TestEffortFoldsTheRest(test *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	to := time.Date(2026, 12, 4, 17, 0, 0, 0, loc)
	from := to.AddDate(0, 0, -7)
	var inputs facts
	inputs.todosOn = true
	for index, name := range []string{"p1", "p1", "p2", "p3", "p4", "p5", "p6", "p7"} {
		inputs.todos = append(inputs.todos, todo{ID: string(rune('a' + index)), Title: "t", Project: name,
			Created: to.Add(-time.Hour), Updated: to.Add(-time.Hour)})
	}
	effort := pageOf(func() []reviewPage { page, _ := pagesOf("en", loc, from, to, inputs); return page }(), reviewPageKindEffort)
	if len(effort.Measures) != effortBars || effort.Measures[0].Label != "p1" || effort.Measures[effortBars-1].Label != "Other projects" ||
		effort.Measures[effortBars-1].Value != 2 {
		test.Fatalf("effort %+v", effort.Measures)
	}
}

const digestNarrative = "```json\n" + `{"highlights":[{"text":"Sign-in redesign shipped","detail":"Tests pass"},{"text":"  "},{"text":"Billing proposal drafted"}],` +
	`"next":[{"text":"Send the billing proposal"}],` +
	`"scripts":{"summary":"Here is your week.","highlights":"Two things stood out.","next":"Start with billing.","sources":"This is what I read.","later":"not a page"}}` + "\n```"

func TestReadNarrative(test *testing.T) {
	result, ok := readNarrative(digestNarrative)
	if !ok || len(result.Highlights) != 3 || result.Scripts["next"] != "Start with billing." {
		test.Fatalf("fenced %+v %v", result, ok)
	}
	for _, bad := range []string{"", "no JSON here", "{}", `{"highlights": "one"}`, "} backwards {"} {
		if _, ok := readNarrative(bad); ok {
			test.Errorf("%q read", bad)
		}
	}
	many := narrative{Scripts: map[string]string{"summary": strings.Repeat("x", scriptMax+10)}}
	for range highlightsMax + 3 {
		many.Highlights = append(many.Highlights, narrativeItem{Text: "a"})
	}
	pages := withNarrative("en", []reviewPage{{Kind: reviewPageKindSummary}, {Kind: reviewPageKindSources}}, many)
	if len(pages) != 3 || len(pages[1].Items) != highlightsMax || len(pages[0].Script) != scriptMax {
		test.Fatalf("bounds %+v", pages)
	}
	if got := clip("☀☀☀", 4); got != "☀" {
		test.Fatalf("clip %q", got)
	}
}

func TestMeetingBrief(test *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	review := reviewData{ID: weekID("2026-W49"), Title: "Week 49 review", From: "2026-11-28T00:00:00+08:00", To: "2026-12-04T17:00:00+08:00",
		Pages: []reviewPage{
			{Kind: reviewPageKindSummary, Title: "The week in numbers", Lead: "12 done, 8 new.",
				Script: "You finished twelve to-dos this week and added eight."},
			{Kind: reviewPageKindStuck, Title: "Stuck", Script: "One thing has not moved.",
				Items: []reviewItem{{Text: "Review the billing proposal", Detail: "Unchanged for 6 days"}}},
		}}

	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		got := brief(language(lang), "", loc, review)
		file := filepath.Join("testdata", "brief."+lang+".golden")
		want, err := os.ReadFile(file)
		if err != nil {
			test.Fatal(err)
		}
		if got != string(want) {
			test.Fatalf("%s changed", file)
		}
	}

	long := review
	long.Pages = nil
	for range 40 {
		long.Pages = append(long.Pages, reviewPage{Title: "Page", Script: strings.Repeat("x", 1000)})
	}
	if got := brief(language("en"), "", loc, long); len(got) > briefMax+2000 || !strings.Contains(got, "## Page") {
		test.Fatalf("long brief: %d bytes", len(got))
	}

	if got := brief(language("en"), "Nova", loc, review); !strings.Contains(got, "Nova is on a phone call") || strings.Contains(got, "Persona is") {
		test.Fatalf("named brief:\n%s", got)
	}
	named := testService(test, time.Date(2026, 12, 5, 10, 0, 0, 0, loc))
	answer(named.host, "style.resolve", func(wire.StylePlace) (wire.StyleResolution, error) {
		return wire.StyleResolution{Level: wire.StyleLevelNone, AssistantName: "Nova"}, nil
	})
	answer(named.host, "model.complete", func(input wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		if !strings.Contains(input.System, "You write what Nova says") {
			test.Error("missing assistant name")
		}
		return modelAnswer(digestNarrative), nil
	})
	if len(named.narrate(test.Context(), "en", review.Pages, nil)) <= len(review.Pages) {
		test.Error("missing narrative")
	}
}

func TestMidnightDSTWindowDueAndRhythm(test *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	must(test, err)
	santiago, err := time.LoadLocation("America/Santiago")
	must(test, err)
	cairo, err := time.LoadLocation("Africa/Cairo")
	must(test, err)

	// Sunday 2026-09-06 in America/Santiago springs forward 00:00 -> 01:00.
	// dueIn must land on Sunday, never Saturday 24h early.
	if got := dueIn(time.Date(2026, 9, 2, 12, 0, 0, 0, santiago), santiago, 7, 17*60); !got.Equal(time.Date(2026, 9, 6, 17, 0, 0, 0, santiago)) {
		test.Fatalf("Santiago Sunday 17:00 due = %s, want 2026-09-06T17:00:00-03:00", got.Format(time.RFC3339))
	}
	if got := dueIn(time.Date(2026, 9, 6, 10, 0, 0, 0, santiago), santiago, 7, 0); got.Format(time.RFC3339) != "2026-09-06T01:00:00-03:00" {
		test.Fatalf("Santiago Sunday 00:00 due = %s, want 2026-09-06T01:00:00-03:00", got.Format(time.RFC3339))
	}
	if got := dueIn(time.Date(2026, 3, 8, 12, 0, 0, 0, havana), havana, 7, 20*60); !got.Equal(time.Date(2026, 3, 8, 20, 0, 0, 0, havana)) {
		test.Fatalf("Havana Sunday 20:00 due = %s, want 2026-03-08T20:00:00-04:00", got.Format(time.RFC3339))
	}

	// windowAt starting on Havana's spring-forward day (2026-03-08) must not roll back to 2026-03-07 23:00.
	from, to, id, _ := windowAt(time.Date(2026, 3, 14, 17, 0, 0, 0, havana), havana)
	if from.Format(time.RFC3339) != "2026-03-08T01:00:00-04:00" || to.Format(time.RFC3339) != "2026-03-14T17:00:00-04:00" || id.String() != "2026-W11" {
		test.Fatalf("Havana window starting on DST day: from=%s to=%s id=%s", from.Format(time.RFC3339), to.Format(time.RFC3339), id)
	}
	// Cairo spring-forward day (2026-04-24) starts at 01:00+03:00.
	from, _, _, _ = windowAt(time.Date(2026, 4, 30, 17, 0, 0, 0, cairo), cairo)
	if from.Format(time.RFC3339) != "2026-04-24T01:00:00+03:00" {
		test.Fatalf("Cairo window starting on DST day: from=%s", from.Format(time.RFC3339))
	}

	// Window crossing Havana's 2026-03-08 spring-forward: rhythmPage must list all 7 unique civil days
	// without duplicating 2026-03-07 or dropping 2026-03-13, and must remain archive-consistent.
	end := time.Date(2026, 3, 13, 17, 0, 0, 0, havana)
	from, to, id, _ = windowAt(end, havana)
	inputs := facts{
		assistantOn: true,
		messages: []wire.ActivityHour{
			{Date: "2026-03-07", Hour: 10, Count: 2},
			{Date: "2026-03-08", Hour: 11, Count: 3},
			{Date: "2026-03-13", Hour: 16, Count: 4},
		},
	}
	pages, uses := pagesOf("en", havana, from, to, inputs)
	rhythm := pageOf(pages, reviewPageKindRhythm)
	wantDates := []string{"2026-03-07", "2026-03-08", "2026-03-09", "2026-03-10", "2026-03-11", "2026-03-12", "2026-03-13"}
	gotDates := make([]string, len(rhythm.Days))
	for i, d := range rhythm.Days {
		gotDates[i] = d.Date
	}
	if !slices.Equal(gotDates, wantDates) {
		test.Fatalf("rhythm dates = %v, want %v", gotDates, wantDates)
	}
	if rhythm.Days[6].Hours[16] != 4 {
		test.Fatalf("final day messages lost: %+v", rhythm.Days[6])
	}
	point := extractPoint(reviewData{
		ID: id, State: reviewStateReady, Version: 1,
		From: stamp(from, havana), To: stamp(to, havana), UpdatedAt: stamp(to, havana),
		Pages: pages, Sources: uses,
	})
	if point.value(activeDays) != observed(3) || point.value(weekendMessages) != observed(5) {
		test.Fatalf("archive rejected midnight-DST rhythm: %+v", point.measures)
	}
}

func TestActivityHoursRejectOutOfRangeAndOutOfWindowPeak(test *testing.T) {
	loc := time.UTC
	from, to, _, _ := windowAt(friday, loc)

	// Invalid hours and negative counts must never panic or corrupt totals.
	inputs := facts{
		assistantOn: true,
		messages: []wire.ActivityHour{
			{Date: "2026-12-01", Hour: -1, Count: 5},
			{Date: "2026-12-01", Hour: 24, Count: 5},
			{Date: "2026-12-01", Hour: 10, Count: -3},
			{Date: "2026-12-01", Hour: 14, Count: 2},
		},
	}
	pages, uses := pagesOf("en", loc, from, to, inputs)
	if uses[1].Count != 2 {
		test.Fatalf("message count = %d, want 2", uses[1].Count)
	}
	rhythm := pageOf(pages, reviewPageKindRhythm)
	if rhythm.Days[3].Hours[14] != 2 || !strings.Contains(rhythm.Lead, "2 messages") {
		test.Fatalf("rhythm = %+v", rhythm)
	}

	// Messages whose dates fall outside the window must not produce a bogus 00:00-03:00 peak.
	outside := facts{
		assistantOn: true,
		messages:    []wire.ActivityHour{{Date: "2026-12-06", Hour: 15, Count: 4}},
	}
	pages, _ = pagesOf("en", loc, from, to, outside)
	rhythm = pageOf(pages, reviewPageKindRhythm)
	if rhythm.Lead != textFor("en", "lead_rhythm_none") {
		test.Fatalf("out-of-window rhythm lead = %q, want %q", rhythm.Lead, textFor("en", "lead_rhythm_none"))
	}
}

func TestZeroTimestampTodosDoNotOverflowStuckAge(test *testing.T) {
	loc := time.UTC
	from, to, _, _ := windowAt(friday, loc)
	inputs := facts{
		todosOn: true,
		todos: []todo{
			{ID: "no-ts", Title: "Missing both timestamps"},
			{ID: "fresh-no-upd", Title: "Fresh item without updated_at", Created: to.Add(-time.Hour)},
			{ID: "old-no-upd", Title: "Old item without updated_at", Created: to.Add(-5 * 24 * time.Hour)},
			{ID: "cancelled-zero", Title: "Cancelled without closed_at", Cancelled: true, Created: to.Add(-10 * 24 * time.Hour), Updated: to.Add(-10 * 24 * time.Hour)},
		},
	}
	pages, _ := pagesOf("en", loc, from, to, inputs)
	stuck := pageOf(pages, reviewPageKindStuck)
	if len(stuck.Items) != 1 || stuck.Items[0].Text != "Old item without updated_at" || stuck.Items[0].Detail != "Unchanged for 5 days" {
		test.Fatalf("stuck page = %+v", stuck)
	}
}

func TestPartialDigestReadFailureMarksSourcesIncomplete(test *testing.T) {
	loc := time.UTC
	from, to, _, _ := windowAt(friday, loc)
	inputs := facts{
		content:   contentOn{conversations: true, knowledge: true},
		digests:   []digest{{Date: "2026-11-28", Words: 3, Lines: 1}},
		digestErr: errors.New("read what the owner wrote to Persona: activity_unavailable"),
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		pages, uses := pagesOf(lang, loc, from, to, inputs)
		wantNote := textFor(lang, "source_incomplete")
		sources := pageOf(pages, reviewPageKindSources)
		for _, idx := range []int{2, 5} {
			if !uses[idx].Used || uses[idx].Note != wantNote || sources.Items[idx].Detail != wantNote {
				test.Errorf("%s source[%d]: use=%+v item=%+v, want note %q", lang, idx, uses[idx], sources.Items[idx], wantNote)
			}
		}
		if uses[3].Used || uses[3].Note != textFor(lang, "source_off") {
			test.Errorf("%s disabled source affected: %+v", lang, uses[3])
		}
	}
}

func TestDueInAdvancesPastSpringForwardGaps(test *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	must(test, err)
	berlin, err := time.LoadLocation("Europe/Berlin")
	must(test, err)
	lordHowe, err := time.LoadLocation("Australia/Lord_Howe")
	must(test, err)

	// America/New_York springs forward 02:00 -> 03:00 on Sunday 2026-03-08.
	// A 02:30 schedule must advance to 03:00 EDT, never fire an hour early at 01:30 EST.
	if got := dueIn(time.Date(2026, 3, 8, 1, 35, 0, 0, ny), ny, 7, 2*60+30); got.Format(time.RFC3339) != "2026-03-08T03:00:00-04:00" {
		test.Fatalf("NY 02:30 gap due = %s, want 2026-03-08T03:00:00-04:00", got.Format(time.RFC3339))
	}
	// Europe/Berlin springs forward 02:00 -> 03:00 on Sunday 2026-03-29.
	if got := dueIn(time.Date(2026, 3, 29, 1, 30, 0, 0, berlin), berlin, 7, 2*60+15); got.Format(time.RFC3339) != "2026-03-29T03:00:00+02:00" {
		test.Fatalf("Berlin 02:15 gap due = %s, want 2026-03-29T03:00:00+02:00", got.Format(time.RFC3339))
	}
	// Australia/Lord_Howe springs forward 02:00 -> 02:30 on Sunday 2026-10-04.
	if got := dueIn(time.Date(2026, 10, 4, 1, 50, 0, 0, lordHowe), lordHowe, 7, 2*60+15); got.Format(time.RFC3339) != "2026-10-04T02:30:00+11:00" {
		test.Fatalf("Lord Howe 02:15 gap due = %s, want 2026-10-04T02:30:00+11:00", got.Format(time.RFC3339))
	}
	// Fall-back repeated hour (2026-11-01 01:30 in NY) stays at 01:30.
	if got := dueIn(time.Date(2026, 11, 1, 12, 0, 0, 0, ny), ny, 7, 1*60+30); got.Hour() != 1 || got.Minute() != 30 {
		test.Fatalf("NY fall-back 01:30 due = %s", got.Format(time.RFC3339))
	}
}

func TestActivityHoursWindowConsistencyAndOutOfWindowRejection(test *testing.T) {
	loc := time.UTC
	from, to, id, _ := windowAt(friday, loc) // 2026-11-28T00:00Z .. 2026-12-04T17:00Z

	// 1) pagesOf must keep summary, sources, and rhythm grid consistent and drop post-cutoff/out-of-window hours.
	inputs := facts{
		assistantOn: true,
		messages: []wire.ActivityHour{
			{Date: "2026-12-01", Hour: 10, Count: 3},
			{Date: "2026-12-04", Hour: 16, Count: 2},
			{Date: "2026-12-04", Hour: 17, Count: 4}, // at/after 17:00 cutoff
			{Date: "2026-12-05", Hour: 1, Count: 6},  // outside window
		},
	}
	pages, uses := pagesOf("en", loc, from, to, inputs)
	summary := pageOf(pages, reviewPageKindSummary)
	rhythm := pageOf(pages, reviewPageKindRhythm)
	if uses[1].Count != 5 || len(summary.Measures) != 1 || summary.Measures[0].Value != 5 {
		test.Fatalf("summary/sources included out-of-window hours: summary=%+v use=%+v", summary, uses[1])
	}
	if rhythm.Days[6].Hours[17] != 0 || !strings.Contains(rhythm.Lead, "5 messages") {
		test.Fatalf("rhythm included post-cutoff hour: %+v", rhythm)
	}
	point := extractPoint(reviewData{
		ID: id, State: reviewStateReady, Version: 1,
		From: stamp(from, loc), To: stamp(to, loc), UpdatedAt: stamp(to, loc),
		Pages: pages, Sources: uses,
	})
	if point.value(ownerMessages) != observed(5) || point.value(activeDays) != observed(2) || point.hours == nil {
		test.Fatalf("archive rejected filtered review: %+v", point.measures)
	}

	// 2) gather must reject timezone-shifted out-of-window activity hours as incomplete instead of saving shifted data.
	for _, tc := range []struct {
		name  string
		hours []wire.ActivityHour
	}{
		{"future date from zone drift", []wire.ActivityHour{{Date: "2026-12-05", Hour: 0, Count: 2}}},
		{"final day post-cutoff hour", []wire.ActivityHour{{Date: "2026-12-04", Hour: 17, Count: 1}}},
	} {
		test.Run(tc.name, func(t *testing.T) {
			fixture := testService(t, friday)
			answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
				res := activityResult(query)
				res.Hours = tc.hours
				return res, nil
			})
			got := fixture.gather(t.Context(), reviewSettingsSources{Assistant: true}, from, to)
			if !errors.Is(got.messagesErr, errIncompleteActivity) || len(got.messages) != 0 {
				t.Fatalf("gather accepted out-of-window activity: err=%v hours=%+v", got.messagesErr, got.messages)
			}
		})
	}
}

func TestRepeatedFallbackDSTHourPreservedInBuildGatherAndArchive(t *testing.T) {
	cases := []struct {
		name           string
		zone           string
		firstInstant   func(*time.Location) time.Time
		repeatedHour   int
		postCutoffHour int
	}{
		{
			name: "America/New_York second 01:00",
			zone: "America/New_York",
			// 2026-11-01T01:00:00-04:00 (05:00Z) + 1h = 2026-11-01T01:00:00-05:00 (06:00Z).
			firstInstant:   func(loc *time.Location) time.Time { return time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC).In(loc) },
			repeatedHour:   1,
			postCutoffHour: 2,
		},
		{
			name: "America/Santiago second 23:00",
			zone: "America/Santiago",
			// 2026-04-04T23:00:00-03:00 (2026-04-05T02:00Z) + 1h = 2026-04-04T23:00:00-04:00 (2026-04-05T03:00Z).
			firstInstant:   func(loc *time.Location) time.Time { return time.Date(2026, 4, 5, 3, 0, 0, 0, time.UTC).In(loc) },
			repeatedHour:   23,
			postCutoffHour: -1,
		},
		{
			name: "America/Havana second 00:00",
			zone: "America/Havana",
			// 2026-11-01T00:00:00-04:00 (04:00Z) + 1h = 2026-11-01T00:00:00-05:00 (05:00Z).
			firstInstant:   func(loc *time.Location) time.Time { return time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC).In(loc) },
			repeatedHour:   0,
			postCutoffHour: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			must(t, err)
			end := tc.firstInstant(loc)
			from, to, id, _ := windowAt(end, loc)
			lastDate := to.Add(-time.Nanosecond).In(loc).Format(time.DateOnly)
			validHours := []wire.ActivityHour{
				{Date: from.In(loc).Format(time.DateOnly), Hour: 9, Count: 3},
				{Date: lastDate, Hour: tc.repeatedHour, Count: 5},
			}

			// filterWindowMessages and gather must accept the repeated first occurrence as in-window.
			kept, outOfWindow := filterWindowMessages(loc, from, to, validHours)
			if outOfWindow || messageCount(kept) != 8 {
				t.Fatalf("filterWindowMessages dropped repeated DST hour: out=%v kept=%+v", outOfWindow, kept)
			}

			fixture := testService(t, end)
			answer(fixture.host, "activity.read", func(query wire.ActivityReadParams) (wire.ActivityReadResult, error) {
				res := activityResult(query)
				res.Hours = validHours
				return res, nil
			})
			got := fixture.gather(t.Context(), reviewSettingsSources{Assistant: true}, from, to)
			if got.messagesErr != nil || messageCount(got.messages) != 8 {
				t.Fatalf("gather rejected repeated DST hour: err=%v hours=%+v", got.messagesErr, got.messages)
			}

			// Built review must stay consistent through preparedWindow, savedWindow, and extractPoint.
			pages, sources := pagesOf("en", loc, from, to, got)
			rev := reviewData{
				ID: id, State: reviewStateReady, Version: 1,
				From: stamp(from, loc), To: stamp(to, loc),
				Title: "Week", UpdatedAt: stamp(to, loc),
				Pages: pages, Sources: sources,
			}
			pFrom, pTo, moved, pOK := preparedWindow(rev, loc)
			if !pOK || moved || !pFrom.Equal(from) || !pTo.Equal(to) {
				t.Fatalf("preparedWindow failed: ok=%v moved=%v from=%s to=%s", pOK, moved, pFrom, pTo)
			}
			point := extractPoint(rev)
			if point.state != "ready" || point.value(ownerMessages) != observed(8) || point.value(activeDays) != observed(2) || point.hours == nil {
				t.Fatalf("extractPoint failed for repeated DST hour: state=%s msgs=%v active=%v hours=%v", point.state, point.value(ownerMessages), point.value(activeDays), point.hours != nil)
			}
			if point.hours[windowDays-1][tc.repeatedHour] != 5 {
				t.Fatalf("missing repeated DST hour count in archive grid: %+v", point.hours[windowDays-1])
			}

			// Post-cutoff hour on the same final day must still be rejected.
			if tc.postCutoffHour >= 0 {
				bad := append(append([]wire.ActivityHour(nil), validHours...), wire.ActivityHour{Date: lastDate, Hour: tc.postCutoffHour, Count: 1})
				if _, badOut := filterWindowMessages(loc, from, to, bad); !badOut {
					t.Fatalf("expected post-cutoff hour %d to be flagged out-of-window", tc.postCutoffHour)
				}
			}
		})
	}

	// First occurrence of the fall-back hour (before the clock turns back) still excludes Hour=1.
	ny, err := time.LoadLocation("America/New_York")
	must(t, err)
	firstOne := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC).In(ny) // 01:00-04:00 (EDT)
	from, to, _, _ := windowAt(firstOne, ny)
	if _, out := filterWindowMessages(ny, from, to, []wire.ActivityHour{{Date: "2026-11-01", Hour: 1, Count: 1}}); !out {
		t.Fatal("first 01:00-04:00 boundary should still reject Hour=1")
	}
}
