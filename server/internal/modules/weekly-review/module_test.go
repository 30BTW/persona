package weeklyreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestManifestMatchesRegistration(t *testing.T) {
	info := Module{}.Info()
	if info.ID != "weekly-review" || info.Feature != "module.weekly-review" || info.API != modapi.API {
		t.Fatalf("manifest %+v", info)
	}
	h := &fakeHost{info: info}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	var routes []string
	for p := range h.routes {
		routes = append(routes, p)
	}
	slices.Sort(routes)
	want := slices.Clone(info.HubRoutes)
	slices.Sort(want)
	if !slices.Equal(routes, want) {
		t.Fatalf("registered routes %v, manifest %v", routes, want)
	}
	if len(h.settings) != 1 || h.settings[0].Key != info.Settings[0] || !slices.Equal(h.jobs, info.BackgroundJobs) {
		t.Fatalf("settings %v jobs %v, manifest %v %v", h.settings, h.jobs, info.Settings, info.BackgroundJobs)
	}
	// Without a port (a registration-only host) every route answers 503 rather than failing.
	for pattern, handle := range h.routes {
		method, path, _ := strings.Cut(pattern, " ")
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, strings.ReplaceAll(path, "{id}", "2026-W49"), strings.NewReader(`{}`))
		handle(rec, req)
		if rec.Code != http.StatusServiceUnavailable && rec.Code != http.StatusBadRequest {
			t.Errorf("%s without a port: %d", pattern, rec.Code)
		}
	}
}

func TestSettings(t *testing.T) {
	def := settingsOf(nil)
	all := assistantwire.WeeklyReviewSettingsSources{Todos: true, Assistant: true, Conversations: true, Agents: true, Chats: true, Knowledge: true}
	if def.Enabled || def.Weekday != 5 || def.Time != "17:00" || def.Sources != all || def.Call != assistantwire.WeeklyReviewCallModeRing {
		t.Fatalf("defaults %+v", def)
	}
	ok := `{"enabled":true,"weekday":1,"time":"09:30","sources":{"todos":true,"assistant":false,"conversations":false,"agents":true,"chats":false,"knowledge":false}}`
	stored, err := settingCheck(json.RawMessage(ok))
	if err != nil {
		t.Fatal(err)
	}
	if got := settingsOf(stored); !got.Enabled || got.Weekday != 1 || got.Time != "09:30" || got.Sources.Assistant {
		t.Fatalf("stored %s read %+v", stored, got)
	}
	const k = "ja:assistant-settings_tool."
	if got := settingDescribe(echoPrompts{})(stored, "ja"); got != k+"weekly_review_line{call="+k+"weekly_review_call_ring,sources="+
		k+"weekly_review_source_todos+"+k+"weekly_review_source_agents,state="+k+"weekly_review_on,time=09:30,weekday="+k+"weekly_review_weekday_1}" {
		t.Fatalf("describe %q", got)
	}
	// An older client sends the sources it knows: the others keep what is stored (or their default). A newer one's
	// source this module does not know is ignored.
	older, err := parseSettings(json.RawMessage(`{"enabled":true,"weekday":1,"time":"09:30","sources":{"todos":false,"assistant":true}}`), settingsOf(stored))
	if err != nil || older.Sources.Todos || !older.Sources.Assistant || older.Sources.Conversations || !older.Sources.Agents {
		t.Fatalf("older client %+v %v", older.Sources, err)
	}
	if newer, err := settingCheck(json.RawMessage(`{"enabled":true,"weekday":1,"time":"09:30","sources":{"todos":true,"mail":false}}`)); err != nil ||
		settingsOf(newer).Sources != all {
		t.Fatalf("newer client %s %v", newer, err)
	}
	// The meeting rings by default (#19127). It is kept only when it does not, so a module from before it, which
	// refuses a field it does not know, still reads what is stored; a client that does not send it keeps what is.
	if strictFields(stored, []string{"enabled", "weekday", "time", "sources"}) != nil {
		t.Fatalf("ring kept as a field an older module refuses: %s", stored)
	}
	notify, err := settingCheck(json.RawMessage(`{"enabled":true,"weekday":1,"time":"09:30","call":"notify","sources":{"todos":true}}`))
	if err != nil || settingsOf(notify).Call != assistantwire.WeeklyReviewCallModeNotify {
		t.Fatalf("notify %s %v", notify, err)
	}
	if kept, err := parseSettings(json.RawMessage(`{"enabled":false,"weekday":1,"time":"09:30","sources":{"todos":true}}`), settingsOf(notify)); err != nil ||
		kept.Call != assistantwire.WeeklyReviewCallModeNotify || kept.Enabled {
		t.Fatalf("a client without call %+v %v", kept, err)
	}
	if v, err := settingCheck(json.RawMessage("null")); err != nil || v != nil {
		t.Fatalf("null: %s %v", v, err)
	}
	for name, raw := range map[string]string{
		"a field missing":       `{"enabled":true,"weekday":1,"time":"09:30"}`,
		"a field too many":      `{"enabled":true,"weekday":1,"time":"09:30","sources":{"todos":true,"assistant":true},"x":1}`,
		"sources not an object": `{"enabled":true,"weekday":1,"time":"09:30","sources":[true]}`,
		"a source not a switch": `{"enabled":true,"weekday":1,"time":"09:30","sources":{"todos":"yes"}}`,
		"weekday 0":             `{"enabled":true,"weekday":0,"time":"09:30","sources":{"todos":true,"assistant":true}}`,
		"weekday 8":             `{"enabled":true,"weekday":8,"time":"09:30","sources":{"todos":true,"assistant":true}}`,
		"time 24:00":            `{"enabled":true,"weekday":1,"time":"24:00","sources":{"todos":true,"assistant":true}}`,
		"time without a zero":   `{"enabled":true,"weekday":1,"time":"9:30","sources":{"todos":true,"assistant":true}}`,
		"enabled as a string":   `{"enabled":"yes","weekday":1,"time":"09:30","sources":{"todos":true,"assistant":true}}`,
		"an unknown call":       `{"enabled":true,"weekday":1,"time":"09:30","call":"video","sources":{"todos":true}}`,
		"call not a string":     `{"enabled":true,"weekday":1,"time":"09:30","call":true,"sources":{"todos":true}}`,
		"call null":             `{"enabled":true,"weekday":1,"time":"09:30","call":null,"sources":{"todos":true}}`,
		"not an object":         `[1]`,
	} {
		if _, err := settingCheck(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: accepted %s", name, raw)
		}
	}
	// What no longer reads is the defaults, never a half value.
	if got := settingsOf(json.RawMessage(`{"enabled":true}`)); got != defaultSettings() {
		t.Fatalf("unreadable stored value read as %+v", got)
	}
}

func TestWindowAndDue(t *testing.T) {
	shanghai, _ := time.LoadLocation("Asia/Shanghai")
	ny, _ := time.LoadLocation("America/New_York")
	// Friday 2026-12-04 17:00 in Shanghai is in ISO week 49: the window is Saturday 00:00 to then, seven dates.
	end := time.Date(2026, 12, 4, 17, 0, 30, 0, shanghai)
	from, to, id, week := windowAt(end, shanghai)
	if id != "2026-W49" || week != 49 || !to.Equal(time.Date(2026, 12, 4, 17, 0, 0, 0, shanghai)) ||
		!from.Equal(time.Date(2026, 11, 28, 0, 0, 0, 0, shanghai)) {
		t.Fatalf("window %v–%v %s %d", from, to, id, week)
	}
	// Prepared exactly at midnight, the window ends with the day before: Monday 00:00 closes the week before it.
	from, _, id, _ = windowAt(time.Date(2026, 12, 7, 0, 0, 0, 0, shanghai), shanghai)
	if id != "2026-W49" || !from.Equal(time.Date(2026, 11, 30, 0, 0, 0, 0, shanghai)) {
		t.Fatalf("at midnight: from %v, %s", from, id)
	}
	// The first days of January can be the last ISO week of the year before.
	if _, _, id, _ := windowAt(time.Date(2027, 1, 1, 12, 0, 0, 0, shanghai), shanghai); id != "2026-W53" {
		t.Fatalf("new year's day: %s", id)
	}
	// Across a daylight-saving change the window still starts at midnight, six dates before the last.
	from, to, _, _ = windowAt(time.Date(2026, 11, 6, 12, 0, 0, 0, ny), ny)
	if !from.Equal(time.Date(2026, 10, 31, 0, 0, 0, 0, ny)) || to.Sub(from) != 6*24*time.Hour+13*time.Hour {
		t.Fatalf("across the change: %v to %v (%v)", from, to, to.Sub(from))
	}
	// The due moment of a week, from any day of it.
	for _, now := range []time.Time{
		time.Date(2026, 11, 30, 0, 0, 0, 0, shanghai),  // Monday
		time.Date(2026, 12, 6, 23, 59, 0, 0, shanghai), // Sunday
	} {
		if got := dueIn(now, shanghai, 5, 17*60); !got.Equal(time.Date(2026, 12, 4, 17, 0, 0, 0, shanghai)) {
			t.Fatalf("due from %v: %v", now, got)
		}
	}
	if got := dueIn(time.Date(2026, 12, 2, 8, 0, 0, 0, shanghai), shanghai, 7, 23*60+30); !got.Equal(time.Date(2026, 12, 6, 23, 30, 0, 0, shanghai)) {
		t.Fatalf("Sunday due: %v", got)
	}
}

// weekFacts is a week of to-dos and messages around the window ending Friday 2026-12-04 17:00 in Shanghai.
func weekFacts(loc *time.Location) (from, to time.Time, f facts) {
	to = time.Date(2026, 12, 4, 17, 0, 0, 0, loc)
	from = to.AddDate(0, 0, -7)
	at := func(day, hour int) time.Time { return time.Date(2026, 11, day, hour, 0, 0, 0, loc) }
	dec := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, loc) }
	todo := func(id, title, project string, state modapi.WeeklyReviewTodoState, created, updated, closed time.Time) modapi.WeeklyReviewTodo {
		return modapi.WeeklyReviewTodo{ID: wireids.TodoID(id), Title: title, Project: project, State: state,
			Created: created, Updated: updated, Closed: closed}
	}
	f = facts{todosOn: true, assistantOn: true, todos: []modapi.WeeklyReviewTodo{
		todo("a", "Ship the sign-in redesign", "app", modapi.WeeklyReviewTodoDone, at(20, 9), dec(2, 15), dec(2, 15)),
		todo("b", "Write release notes", "app", modapi.WeeklyReviewTodoDone, dec(1, 10), dec(3, 10), dec(3, 10)),
		todo("c", "Old finished thing", "app", modapi.WeeklyReviewTodoDone, at(1, 9), at(10, 9), at(10, 9)),
		todo("d", "Cancelled this week", "billing", modapi.WeeklyReviewTodoCancelled, at(25, 9), dec(1, 9), dec(1, 9)),
		todo("e", "Review the billing proposal", "billing", modapi.WeeklyReviewTodoOpen, at(20, 9), at(28, 9), time.Time{}),
		todo("f", "Fresh open one", "", modapi.WeeklyReviewTodoOpen, dec(4, 9), dec(4, 9), time.Time{}),
		todo("g", "Very old open one", "", modapi.WeeklyReviewTodoOpen, at(1, 9), at(2, 9), time.Time{}),
	}, messages: []time.Time{dec(1, 9), dec(1, 10), dec(2, 10), dec(2, 11), dec(3, 22), at(27, 16)}}
	return from, to, f
}

func pageOf(pages []assistantwire.WeeklyReviewPage, kind assistantwire.WeeklyReviewPageKind) assistantwire.WeeklyReviewPage {
	for _, p := range pages {
		if p.Kind == kind {
			return p
		}
	}
	return assistantwire.WeeklyReviewPage{}
}

func TestPages(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	from, to, f := weekFacts(loc)
	pages, uses := pagesOf(i18n.En, loc, from, to, f)
	var kinds []assistantwire.WeeklyReviewPageKind
	for _, p := range pages {
		kinds = append(kinds, p.Kind)
	}
	if want := []assistantwire.WeeklyReviewPageKind{"summary", "done", "stuck", "effort", "rhythm", "sources"}; !slices.Equal(kinds, want) {
		t.Fatalf("pages %v", kinds)
	}
	summary := pageOf(pages, "summary")
	// Done in the window: a and b (c closed long before, d cancelled). New: b, d's creation is before? d was made
	// Nov 25 (outside), b Dec 1 and f Dec 4 (inside).
	if summary.Lead != "2 done, 2 new." || len(summary.Measures) != 3 || summary.Measures[2].Value != 5 ||
		summary.Measures[2].Unit != assistantwire.WeeklyReviewUnitMessages {
		t.Fatalf("summary %+v", summary)
	}
	done := pageOf(pages, "done")
	if len(done.Items) != 2 || done.Items[0].Text != "Write release notes" || done.Items[0].At != "2026-12-03T10:00:00+08:00" {
		t.Fatalf("done %+v", done)
	}
	stuck := pageOf(pages, "stuck")
	if stuck.Lead != "2 open to-dos have not changed in three days or more." || len(stuck.Items) != 2 ||
		stuck.Items[0].Text != "Very old open one" || stuck.Items[1].Detail != "Unchanged for 6 days" {
		t.Fatalf("stuck %+v", stuck)
	}
	effort := pageOf(pages, "effort")
	// Worked on: a, b (app), d (billing), f (no project); e changed Nov 28, inside the window (billing).
	if len(effort.Measures) != 3 || effort.Measures[0].Label != "app" || effort.Measures[0].Value != 2 ||
		effort.Measures[1].Label != "billing" || effort.Measures[2].Label != "No project" ||
		effort.Lead != "app took the most: 40% of the to-dos worked on." {
		t.Fatalf("effort %+v", effort)
	}
	rhythm := pageOf(pages, "rhythm")
	if len(rhythm.Days) != 8 || rhythm.Days[0].Date != "2026-11-27" ||
		rhythm.Days[4].Hours[9] != 1 || rhythm.Lead != "5 messages to Persona, most between 09:00 and 12:00." {
		t.Fatalf("rhythm %+v", rhythm)
	}
	// The message before the window is not counted (Nov 27 16:00 is before 17:00).
	if rhythm.Days[0].Hours[16] != 0 {
		t.Fatalf("first day %v", rhythm.Days[0].Hours)
	}
	if len(uses) != 6 || !uses[0].Used || uses[0].Count != 7 || !uses[1].Used || uses[1].Count != 5 || uses[2].Used || uses[5].Used {
		t.Fatalf("uses %+v", uses)
	}
	if sources := pageOf(pages, "sources"); sources.Lead != "From 2026-11-27 17:00 to 2026-12-04 17:00." || len(sources.Items) != 6 {
		t.Fatalf("sources %+v", sources)
	}
}

func TestPagesFollowTheSources(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	from, to, f := weekFacts(loc)

	off := f
	off.assistantOn, off.messages = false, nil
	pages, uses := pagesOf(i18n.En, loc, from, to, off)
	if pageOf(pages, "rhythm").Kind != "" || len(pageOf(pages, "summary").Measures) != 2 || uses[1].Used ||
		uses[1].Note != "Switched off in the review's settings" || pageOf(pages, "sources").Items[1].Detail != uses[1].Note {
		t.Fatalf("assistant off: %+v %+v", pages, uses)
	}

	failed := f
	failed.todos, failed.todosErr = nil, errors.New("store down")
	pages, uses = pagesOf(i18n.En, loc, from, to, failed)
	for _, kind := range []assistantwire.WeeklyReviewPageKind{"done", "stuck", "effort"} {
		if pageOf(pages, kind).Kind != "" {
			t.Errorf("%s page from to-dos that failed", kind)
		}
	}
	if uses[0].Used || uses[0].Note != "Could not be read this time" || pageOf(pages, "summary").Lead != "You wrote to Persona 5 times this week." {
		t.Fatalf("to-dos failed: %+v %+v", pageOf(pages, "summary"), uses)
	}
	if failed.nothingRead() {
		t.Fatal("the messages were read")
	}
	failed.messagesErr = errors.New("down too")
	if !failed.nothingRead() {
		t.Fatal("nothing was read")
	}
	none := facts{}
	if none.nothingRead() {
		t.Fatal("every source off is not a failure")
	}
	pages, _ = pagesOf(i18n.ZhHans, loc, from, to, none)
	if len(pages) != 2 || pages[0].Lead != "没有可回顾的内容：所有来源都关了。" {
		t.Fatalf("everything off: %+v", pages)
	}
}

func TestEffortFoldsTheRest(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	to := time.Date(2026, 12, 4, 17, 0, 0, 0, loc)
	from := to.AddDate(0, 0, -7)
	var f facts
	f.todosOn = true
	for i, name := range []string{"p1", "p1", "p2", "p3", "p4", "p5", "p6", "p7"} {
		f.todos = append(f.todos, modapi.WeeklyReviewTodo{ID: wireids.TodoID(rune('a' + i)), Title: "t", Project: name,
			State: modapi.WeeklyReviewTodoOpen, Created: to.Add(-time.Hour), Updated: to.Add(-time.Hour)})
	}
	effort := pageOf(func() []assistantwire.WeeklyReviewPage { p, _ := pagesOf(i18n.En, loc, from, to, f); return p }(), "effort")
	if len(effort.Measures) != effortBars || effort.Measures[0].Label != "p1" || effort.Measures[effortBars-1].Label != "Other projects" ||
		effort.Measures[effortBars-1].Value != 2 {
		t.Fatalf("effort %+v", effort.Measures)
	}
}

// service is a module service on a fake port at a fixed clock.
func serviceAt(t *testing.T, now time.Time) (*service, *fakePort) {
	port := newFakePort(t)
	s := newService(port, t.Logf)
	s.now = func() time.Time { return now }
	return s, port
}

func TestBeginAndPrepare(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 4, 17, 0, 0, 0, loc)
	s, port := serviceAt(t, now)
	_, _, f := weekFacts(loc)
	port.todos, port.messages = f.todos, f.messages
	// The to-dos and message times only (the digests are TestDigests').
	port.setting = json.RawMessage(`{"enabled":false,"weekday":5,"time":"17:00","sources":{"todos":true,"assistant":true,"conversations":false,"agents":false,"chats":false,"knowledge":false}}`)

	r, err := s.begin(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != assistantwire.WeeklyReviewStatePreparing || r.Version != 1 || r.Title != "Week 49 review" || r.ID != "2026-W49" {
		t.Fatalf("begun %+v", r)
	}
	// Asked again while preparing: the same review, no new version.
	if again, _ := s.begin(ctx, now); again.Version != 1 {
		t.Fatalf("again %+v", again)
	}
	s.prepareWaiting(ctx)
	got, found, err := s.records().review(ctx, "2026-W49")
	if err != nil || !found || got.State != assistantwire.WeeklyReviewStateReady || len(got.Pages) != 6 || got.Version != 1 {
		t.Fatalf("prepared %+v %v %v", got, found, err)
	}
	idx, _ := s.records().list(ctx)
	if len(idx.Reviews) != 1 || idx.Reviews[0].State != assistantwire.WeeklyReviewStateReady {
		t.Fatalf("index %+v", idx)
	}
	// Prepared again: a new version of the same week.
	if r, _ := s.begin(ctx, now); r.Version != 2 || r.State != assistantwire.WeeklyReviewStatePreparing {
		t.Fatalf("second %+v", r)
	}

	// Every source failing is a failed review, saying why.
	port.todosErr, port.messagesErr, port.readErr = errors.New("down"), errors.New("down"), errors.New("down")
	s.prepareWaiting(ctx)
	got, _, _ = s.records().review(ctx, "2026-W49")
	if got.State != assistantwire.WeeklyReviewStateFailed || got.Problem == "" || got.Pages != nil {
		t.Fatalf("failed %+v", got)
	}
}

type interruptedPreparationPort struct {
	*fakePort
	cancel context.CancelFunc
}

func (p interruptedPreparationPort) Todos(ctx context.Context) ([]modapi.WeeklyReviewTodo, error) {
	p.cancel()
	return nil, ctx.Err()
}

func TestCancelledPreparationResumesTheSameReview(t *testing.T) {
	s, port := serviceAt(t, time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC))
	r, err := s.begin(t.Context(), s.now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.port = interruptedPreparationPort{port, cancel}
	s.prepareWaiting(ctx)
	if next := read(t, s, r.ID); next.State != assistantwire.WeeklyReviewStatePreparing || next.Version != r.Version {
		t.Fatalf("cancellation changed the stored review: %+v", next)
	}
	s.port = port
	s.prepareWaiting(t.Context())
	if next := read(t, s, r.ID); next.State != assistantwire.WeeklyReviewStateReady || next.Version != r.Version {
		t.Fatalf("preparation did not resume the same review: %+v", next)
	}
}

func TestPrepareKeepsANewerVersion(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 4, 17, 0, 0, 0, loc)
	s, port := serviceAt(t, now)
	if _, err := s.begin(ctx, now); err != nil {
		t.Fatal(err)
	}
	// While version 1 is put together, the owner's new request replaces it with version 2 (preparing).
	r, _, _ := s.records().review(ctx, "2026-W49")
	r.Version = 2
	raw, _ := json.Marshal(r)
	port.rows[modapi.WeeklyReviewRecordKey("2026-W49")] = raw
	stale := s
	stale.prepare(ctx, "2026-W49")
	if got, _, _ := s.records().review(ctx, "2026-W49"); got.State != assistantwire.WeeklyReviewStateReady || got.Version != 2 {
		t.Fatalf("got %+v", got)
	}
}

func TestIndexKeepsTheNewest(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	start := time.Date(2026, 1, 9, 17, 0, 0, 0, loc)
	s, port := serviceAt(t, start)
	for i := range keptReviews + 2 {
		at := start.AddDate(0, 0, 7*i)
		if _, err := s.begin(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	idx, _ := s.records().list(ctx)
	if len(idx.Reviews) != keptReviews || idx.Reviews[0].ID != "2026-W29" || idx.Reviews[keptReviews-1].ID != "2026-W04" {
		t.Fatalf("index %d %s…%s", len(idx.Reviews), idx.Reviews[0].ID, idx.Reviews[len(idx.Reviews)-1].ID)
	}
	if string(port.rows[modapi.WeeklyReviewRecordKey("2026-W02")]) != "null" || port.rows[modapi.WeeklyReviewRecordKey("2026-W04")] == nil {
		t.Fatalf("the oldest records: W02 %s, W04 %d bytes", port.rows[modapi.WeeklyReviewRecordKey("2026-W02")], len(port.rows[modapi.WeeklyReviewRecordKey("2026-W04")]))
	}
}

func TestSchedule(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	due := time.Date(2026, 12, 4, 17, 0, 0, 0, loc)
	on := json.RawMessage(`{"enabled":true,"weekday":5,"time":"17:00","sources":{"todos":true,"assistant":true}}`)

	for name, c := range map[string]struct {
		setting json.RawMessage
		now     time.Time
		begins  bool
	}{
		"off":                {nil, due.Add(time.Minute), false},
		"before its moment":  {on, due.Add(-time.Minute), false},
		"at its moment":      {on, due, true},
		"within 12 hours":    {on, due.Add(11 * time.Hour), true},
		"more than 12 hours": {on, due.Add(13 * time.Hour), false},
	} {
		t.Run(name, func(t *testing.T) {
			s, port := serviceAt(t, c.now)
			port.setting = c.setting
			s.schedule(ctx)
			r, found, _ := s.records().review(ctx, "2026-W49")
			if found != c.begins {
				t.Fatalf("begun %v: %+v", found, r)
			}
			if !c.begins {
				return
			}
			// The window ends at the moment, not at the tick that noticed it.
			if r.To != "2026-12-04T17:00:00+08:00" {
				t.Fatalf("window ends %s", r.To)
			}
			s.prepareWaiting(ctx)
			s.schedule(ctx) // once a week
			if r, _, _ := s.records().review(ctx, "2026-W49"); r.Version != 1 {
				t.Fatalf("scheduled twice: %+v", r)
			}
		})
	}

	// A review the owner prepared after the moment stands as the week's.
	s, port := serviceAt(t, due.Add(time.Hour))
	port.setting = on
	if _, err := s.begin(ctx, due.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	s.prepareWaiting(ctx)
	s.schedule(ctx)
	if r, _, _ := s.records().review(ctx, "2026-W49"); r.Version != 1 {
		t.Fatalf("scheduled over the owner's: %+v", r)
	}
	if week, _ := s.records().scheduled(ctx); week != "2026-W49" {
		t.Fatalf("scheduled week %q", week)
	}
}

func TestScheduleSundayRolloverIntoMonday(t *testing.T) {
	ctx := context.Background()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	sundayEvening := json.RawMessage(`{"enabled":true,"weekday":7,"time":"20:00","sources":{"todos":true,"assistant":true}}`)
	sundayLateNight := json.RawMessage(`{"enabled":true,"weekday":7,"time":"23:30","sources":{"todos":true,"assistant":true}}`)

	for name, c := range map[string]struct {
		setting json.RawMessage
		now     time.Time
		wantID  assistantwire.WeeklyReviewID
		wantTo  string
		begins  bool
	}{
		"before Sunday moment": {
			setting: sundayEvening,
			now:     time.Date(2026, 12, 6, 19, 59, 0, 0, loc),
			wantID:  "2026-W49",
			begins:  false,
		},
		"Monday within 12h late window": {
			setting: sundayEvening,
			now:     time.Date(2026, 12, 7, 1, 0, 0, 0, loc),
			wantID:  "2026-W49",
			wantTo:  "2026-12-06T20:00:00+08:00",
			begins:  true,
		},
		"Monday at 12h late cutoff": {
			setting: sundayEvening,
			now:     time.Date(2026, 12, 7, 8, 0, 0, 0, loc),
			wantID:  "2026-W49",
			wantTo:  "2026-12-06T20:00:00+08:00",
			begins:  true,
		},
		"Monday past 12h late window": {
			setting: sundayEvening,
			now:     time.Date(2026, 12, 7, 8, 1, 0, 0, loc),
			wantID:  "2026-W49",
			begins:  false,
		},
		"ISO year rollover into Monday": {
			setting: sundayLateNight,
			now:     time.Date(2027, 1, 4, 0, 30, 0, 0, loc),
			wantID:  "2026-W53",
			wantTo:  "2027-01-03T23:30:00+08:00",
			begins:  true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, port := serviceAt(t, c.now)
			port.setting = c.setting
			s.schedule(ctx)
			r, found, _ := s.records().review(ctx, c.wantID)
			if found != c.begins {
				t.Fatalf("begun %v, want %v: %+v", found, c.begins, r)
			}
			if !c.begins {
				return
			}
			if r.To != c.wantTo {
				t.Fatalf("window ends %s, want %s", r.To, c.wantTo)
			}
			s.prepareWaiting(ctx)
			s.schedule(ctx)
			if r, _, _ := s.records().review(ctx, c.wantID); r.Version != 1 {
				t.Fatalf("scheduled twice across Monday rollover: %+v", r)
			}
		})
	}

	// Already scheduled on Sunday: ticking again on Monday morning must not re-schedule.
	now := time.Date(2026, 12, 6, 20, 0, 0, 0, loc)
	s, port := serviceAt(t, now)
	port.setting = sundayEvening
	s.now = func() time.Time { return now }
	s.schedule(ctx)
	s.prepareWaiting(ctx)
	now = time.Date(2026, 12, 7, 1, 0, 0, 0, loc)
	s.schedule(ctx)
	if r, found, _ := s.records().review(ctx, "2026-W49"); !found || r.Version != 1 {
		t.Fatalf("after Monday tick: found=%v %+v", found, r)
	}
}

func TestRoutes(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 4, 17, 0, 0, 0, loc)
	s, port := serviceAt(t, now)
	do := func(handle http.HandlerFunc, method, path, body, role string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if id := strings.TrimPrefix(path, "/api/v1/weekly-reviews/"); id != path {
			req.SetPathValue("id", id)
		}
		if role != "" {
			req.Header.Set(assistantwire.RoleHeader, role)
		}
		rec := httptest.NewRecorder()
		handle(rec, req)
		return rec
	}

	if rec := do(s.startRoute, "POST", "/api/v1/weekly-reviews", "", "watch"); rec.Code != http.StatusForbidden {
		t.Fatalf("watch may not start one: %d", rec.Code)
	}
	rec := do(s.startRoute, "POST", "/api/v1/weekly-reviews", "", "full")
	var started assistantwire.WeeklyReview
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &started) != nil || started.State != assistantwire.WeeklyReviewStatePreparing {
		t.Fatalf("start %d %s", rec.Code, rec.Body)
	}
	select {
	case <-s.wake:
	default:
		t.Fatal("the loop was not woken")
	}
	if rec := do(s.getRoute, "GET", "/api/v1/weekly-reviews/2026-W49", "", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"preparing"`) {
		t.Fatalf("get %d %s", rec.Code, rec.Body)
	}
	for _, id := range []string{"2026-W48", "../index", "index"} {
		if rec := do(s.getRoute, "GET", "/api/v1/weekly-reviews/"+id, "", ""); rec.Code != http.StatusNotFound {
			t.Fatalf("get %s: %d", id, rec.Code)
		}
	}

	if rec := do(s.settingsRoute, "GET", "/api/v1/weekly-review/settings", "", ""); rec.Code != 200 ||
		strings.TrimSpace(rec.Body.String()) != `{"enabled":false,"weekday":5,"time":"17:00","sources":{"todos":true,"assistant":true,"conversations":true,"agents":true,"chats":true,"knowledge":true},"call":"ring"}` {
		t.Fatalf("settings %d %s", rec.Code, rec.Body)
	}
	if rec := do(s.putSettingsRoute, "PUT", "/api/v1/weekly-review/settings", `{"enabled":true}`, "full"); rec.Code != http.StatusBadRequest || port.setting != nil {
		t.Fatalf("half a value: %d %s", rec.Code, port.setting)
	}
	if rec := do(s.putSettingsRoute, "PUT", "/api/v1/weekly-review/settings", `null`, "full"); rec.Code != http.StatusBadRequest {
		t.Fatalf("null: %d", rec.Code)
	}
	body := `{"enabled":true,"weekday":1,"time":"09:00","sources":{"todos":true,"assistant":false}}`
	if rec := do(s.putSettingsRoute, "PUT", "/api/v1/weekly-review/settings", body, "watch"); rec.Code != http.StatusForbidden {
		t.Fatalf("watch put: %d", rec.Code)
	}
	// An older client's two switches: the others keep their value.
	if rec := do(s.putSettingsRoute, "PUT", "/api/v1/weekly-review/settings", body, "full"); rec.Code != 200 ||
		strings.TrimSpace(rec.Body.String()) != `{"enabled":true,"weekday":1,"time":"09:00","sources":{"todos":true,"assistant":false,"conversations":true,"agents":true,"chats":true,"knowledge":true},"call":"ring"}` {
		t.Fatalf("put %d %s", rec.Code, rec.Body)
	}
	if got := settingsOf(port.setting); !got.Enabled || got.Sources.Assistant {
		t.Fatalf("stored %s", port.setting)
	}
	chatsOff := `{"enabled":true,"weekday":1,"time":"09:00","sources":{"chats":false}}`
	if rec := do(s.putSettingsRoute, "PUT", "/api/v1/weekly-review/settings", chatsOff, "full"); rec.Code != 200 {
		t.Fatalf("put chats off %d %s", rec.Code, rec.Body)
	}
	if got := settingsOf(port.setting).Sources; got.Assistant || got.Chats || !got.Todos || !got.Knowledge {
		t.Fatalf("stored after chats off %+v", got)
	}
	// Notifications only for the meeting (#19127); a client that does not know the switch keeps it.
	if rec := do(s.putSettingsRoute, "PUT", "/api/v1/weekly-review/settings", `{"enabled":true,"weekday":1,"time":"09:00","call":"notify","sources":{}}`, "full"); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), `"call":"notify"`) {
		t.Fatalf("put notify %d %s", rec.Code, rec.Body)
	}
	if rec := do(s.putSettingsRoute, "PUT", "/api/v1/weekly-review/settings", chatsOff, "full"); rec.Code != 200 ||
		settingsOf(port.setting).Call != assistantwire.WeeklyReviewCallModeNotify {
		t.Fatalf("an older client's put %d %s, stored %s", rec.Code, rec.Body, port.setting)
	}

}

func TestEveryKeyIsTranslated(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	from, to, f := weekFacts(loc)
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		pages, _ := pagesOf(l, loc, from, to, f)
		raw, _ := json.Marshal(pages)
		if strings.Contains(string(raw), "weekly-review.") {
			t.Fatalf("%s: an untranslated key in %s", l, raw)
		}
		if title := i18n.T(l, "weekly-review.title", i18n.Args{"week": 49}); !strings.Contains(title, "49") {
			t.Fatalf("%s title %q", l, title)
		}
	}
}

func TestSettingsNullsWeekBoundsAndStoreWhitespace(t *testing.T) {
	base := defaultSettings()
	for _, bad := range []string{
		`{"enabled":null,"weekday":5,"time":"17:00","sources":{"todos":true}}`,
		`{"enabled":true,"weekday":5,"time":"17:00","sources":{"todos":null}}`,
		`{"enabled":true,"weekday":5,"time":"17:00","sources":{"todos":true}}{"extra":1}`,
	} {
		if _, err := parseSettings(json.RawMessage(bad), base); err == nil {
			t.Fatalf("parseSettings(%s) succeeded, want error", bad)
		}
	}

	// Review keys accept ISO weeks 01 through 53. A missing time zone defaults to UTC.
	for _, invalidID := range []string{"2026-W00", "2026-W54", "2026-W99"} {
		if modapi.ValidWeeklyReviewID(assistantwire.WeeklyReviewID(invalidID)) {
			t.Fatalf("accepted an out-of-range ISO week %q", invalidID)
		}
	}
	for _, validID := range []string{"2026-W01", "2026-W49", "2026-W53"} {
		if !modapi.ValidWeeklyReviewID(assistantwire.WeeklyReviewID(validID)) {
			t.Fatalf("rejected a valid ISO week %q", validID)
		}
	}
	nowUTC := time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC)
	if _, _, id, wk := windowAt(nowUTC, nil); id != "2026-W49" || wk != 49 {
		t.Fatalf("windowAt nil loc = (%s, %d), want (2026-W49, 49)", id, wk)
	}
	if due := dueIn(nowUTC, nil, 5, 17*60); !due.Equal(nowUTC) {
		t.Fatalf("dueIn nil loc = %v, want %v", due, nowUTC)
	}
	if s := stamp(nowUTC, nil); s != "2026-12-04T17:00:00Z" {
		t.Fatalf("stamp nil loc = %q, want 2026-12-04T17:00:00Z", s)
	}

	// Whitespace-padded "null" records from JSON/JSONB storage are treated as absent rather than zero-value found.
	ctx := context.Background()
	svc, port := serviceAt(t, nowUTC)
	port.rows[modapi.WeeklyReviewRecordKey("2026-W02")] = json.RawMessage(" null \n")
	if got, found, err := svc.records().review(ctx, "2026-W02"); err != nil || found {
		t.Fatalf("whitespace-padded null review = (%+v, %v, %v), want found=false, err=nil", got, found, err)
	}
	port.rows[modapi.WeeklyReviewIndexKey] = json.RawMessage(" null \n")
	if idx, err := svc.records().list(ctx); err != nil || len(idx.Reviews) != 0 {
		t.Fatalf("whitespace-padded null index = (%+v, %v), want empty list", idx, err)
	}
	port.rows[scheduleKey] = json.RawMessage(" null \n")
	if wk, err := svc.records().scheduled(ctx); err != nil || wk != "" {
		t.Fatalf("whitespace-padded null schedule = (%q, %v), want empty", wk, err)
	}
}

// echoPrompts echoes what a setting's line asks the host's catalog for: the language, the key and the arguments in
// key order (the words themselves: assistant/settings's TestModuleSettingCardLinesInTheOwnersLanguage).
type echoPrompts struct{ modapi.PromptPort }

func (echoPrompts) Translate(lang, key string, args map[string]any) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(args)) {
		parts = append(parts, k+"="+fmt.Sprint(args[k]))
	}
	if len(parts) == 0 {
		return lang + ":" + key
	}
	return lang + ":" + key + "{" + strings.Join(parts, ",") + "}"
}
