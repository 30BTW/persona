package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type duePageServer struct {
	mu         sync.Mutex
	paths      []string
	violations []string
	tasks      []task
	pageCount  int
	projects   []project
	srv        *httptest.Server
}

func newDuePageServer(t *testing.T, tasks []task, pageCount int, projects []project) *duePageServer {
	t.Helper()
	f := &duePageServer{tasks: tasks, pageCount: pageCount, projects: projects}
	if f.pageCount == 0 {
		f.pageCount = max(1, (len(tasks)+tasksPerPage-1)/tasksPerPage)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/user":
			_ = json.NewEncoder(w).Encode(user{ID: 1, Username: "reader"})
		case r.URL.Path == "/api/v1/tasks":
			q := r.URL.Query()
			page, err := strconv.Atoi(q.Get("page"))
			var problems []string
			if r.Method != http.MethodGet {
				problems = append(problems, "method="+r.Method)
			}
			if q.Get("per_page") != "50" {
				problems = append(problems, "per_page="+q.Get("per_page"))
			}
			if err != nil || page < 1 {
				problems = append(problems, "page="+q.Get("page"))
			}
			if q.Has("s") {
				if q.Get("s") == "" || len([]rune(q.Get("s"))) > maxQueryChars {
					problems = append(problems, "s="+q.Get("s"))
				}
				if q.Has("filter") || q.Has("sort_by") || q.Has("order_by") {
					problems = append(problems, "s mixed with filter or sort")
				}
				if len(q) != 3 {
					problems = append(problems, fmt.Sprintf("search query keys=%v", q))
				}
			} else {
				if q.Get("filter") != "done = false && assignees = 'reader'" {
					problems = append(problems, "filter="+q.Get("filter"))
				}
				if q.Get("sort_by") != "due_date" || q.Get("order_by") != "asc" {
					problems = append(problems, "sort="+q.Get("sort_by")+"/"+q.Get("order_by"))
				}
				if len(q) != 5 {
					problems = append(problems, fmt.Sprintf("query keys=%v", q))
				}
			}
			if len(problems) > 0 {
				f.mu.Lock()
				f.violations = append(f.violations, problems...)
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			start := (page - 1) * tasksPerPage
			end := min(start+tasksPerPage, len(f.tasks))
			items := []task{}
			if start < len(f.tasks) {
				items = f.tasks[start:end]
			}
			w.Header().Set("X-Pagination-Total", strconv.Itoa(len(f.tasks)))
			w.Header().Set("X-Pagination-Total-Pages", strconv.Itoa(f.pageCount))
			_ = json.NewEncoder(w).Encode(items)
		case strings.HasPrefix(r.URL.Path, "/api/v1/tasks/"):
			q := r.URL.Query()
			if r.Method != http.MethodGet || len(q) != 1 || q.Get("expand") != "comments" {
				f.mu.Lock()
				f.violations = append(f.violations, "invalid detail request "+r.Method+" "+r.URL.RawQuery)
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/"), 10, 64)
			for _, item := range f.tasks {
				if item.ID == id {
					_ = json.NewEncoder(w).Encode(item)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/api/v1/projects":
			q := r.URL.Query()
			page, err := strconv.Atoi(q.Get("page"))
			if r.Method != http.MethodGet || len(q) != 2 || err != nil || page < 1 || q.Get("per_page") != "100" {
				f.mu.Lock()
				f.violations = append(f.violations, "invalid projects request "+r.Method+" "+r.URL.RawQuery)
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			projects := f.projects
			if projects == nil {
				projects = []project{}
			}
			_ = json.NewEncoder(w).Encode(projects)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *duePageServer) app(now time.Time) *app {
	return &app{
		client:   newClient(f.srv.URL, testToken),
		receipts: newWriteStore(""),
		now:      func() time.Time { return now },
	}
}

func (f *duePageServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *duePageServer) takeViolations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.violations...)
	f.violations = nil
	return out
}

func pageTestNow() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

func pageFilterTasks() []task {
	return []task{
		{ID: 1, Identifier: "READ-1", Title: "Overdue yesterday", ProjectID: 7, DueDate: "2026-12-28T09:00:00Z"},
		{ID: 2, Identifier: "READ-2", Title: "Today earlier", ProjectID: 7, DueDate: "2026-12-29T08:00:00Z"},
		{ID: 3, Identifier: "READ-3", Title: "Upcoming soon", ProjectID: 7, DueDate: "2026-12-31T12:00:00Z"},
		{ID: 4, Identifier: "READ-4", Title: "Later beyond week", ProjectID: 8, DueDate: "2027-01-10T00:00:00Z"},
		{ID: 5, Identifier: "READ-5", Title: "Undated", ProjectID: 7, DueDate: "0001-01-01T00:00:00Z"},
	}
}

func decodePageState(t *testing.T, raw string) pageState {
	t.Helper()
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&st); err != nil {
		t.Fatalf("decode state %q: %v", raw, err)
	}
	return st
}

func sectionByTitle(v *wire.View, title string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func findComponent(items []wire.Component, match func(wire.Component) bool) *wire.Component {
	for i := range items {
		if match(items[i]) {
			return &items[i]
		}
	}
	return nil
}

func rowKeys(section *wire.Section) []string {
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func allViewText(v *wire.View) string {
	var b strings.Builder
	b.WriteString(v.Title)
	for _, section := range v.Sections {
		b.WriteString("\n" + section.Title + "\n" + section.Footer)
		for _, item := range section.Items {
			b.WriteString("\n" + item.Title + "\n" + item.Subtitle + "\n" + item.Text + "\n" + item.Detail)
			for _, choice := range item.Choices {
				b.WriteString("\n" + choice.Title + "\n" + choice.Value)
			}
		}
	}
	return b.String()
}

func TestListDueFilterControlsAcrossUIVersionsAndLocales(t *testing.T) {
	f := newDuePageServer(t, pageFilterTasks(), 1, nil)
	a := f.app(pageTestNow())
	loadedWording := map[string]string{"en": "loaded tasks", "zh-Hans": "当前已加载任务", "ja": "読み込み済みタスク"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			v, err := a.page(t.Context(), r, pageState{})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			filter := sectionByTitle(v, tx.dueFilter)
			if filter == nil {
				t.Fatalf("%s v%d missing due filter section", locale, version)
			}
			status := findComponent(filter.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, tx.allDue)
			})
			if status == nil || !strings.Contains(status.Text, loadedWording[locale]) || !strings.Contains(status.Text, "5") {
				t.Fatalf("%s v%d active filter status = %+v", locale, version, filter.Items)
			}
			seg := findComponent(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version >= 2 {
				if seg == nil || seg.Name != "due" || seg.Value != "all" || seg.Action == nil || seg.Action.ID != "due-filter" || len(seg.Choices) != 3 {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				for _, choice := range seg.Choices {
					if utf8.RuneCountInString(choice.Title) > maxSegmentedTitleRunes {
						t.Fatalf("%s v%d choice title too long: %+v", locale, version, choice)
					}
				}
			} else {
				if seg != nil {
					t.Fatalf("%s v%d v1 should not have segmented", locale, version)
				}
				for _, value := range []string{"all", "overdue", "upcoming"} {
					btn := findComponent(filter.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "due-filter:"+value
					})
					if btn == nil || btn.Action.Values["due"] != value {
						t.Fatalf("%s v%d missing button due-filter:%s in %+v", locale, version, value, filter.Items)
					}
				}
			}
			if clear := findComponent(filter.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-due-filter" }); clear != nil {
				t.Fatalf("%s v%d clear button shown for all filter", locale, version)
			}
			taskSection := sectionByTitle(v, tx.tasks)
			if taskSection == nil || len(rowKeys(taskSection)) != 5 {
				t.Fatalf("%s v%d task rows = %+v", locale, version, taskSection)
			}
			firstRow := taskSection.Items[0]
			if version < 4 {
				if firstRow.Action == nil || firstRow.Action.ID != "detail:1" {
					t.Fatalf("%s v%d row action = %+v", locale, version, firstRow.Action)
				}
			} else if firstRow.Action == nil || firstRow.Action.ID != "detail" || firstRow.Action.Values["id"] != "1" {
				t.Fatalf("%s v%d row action = %+v", locale, version, firstRow.Action)
			}
		}
	}

	custom := *textsFor("en")
	custom.upcomingDue = "Very long upcoming label"
	for _, version := range []int{3, 6} {
		sec := dueFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: version}}, &custom, "overdue", 2)
		if sec == nil {
			t.Fatal("custom filter section missing")
		}
		if findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
			t.Fatalf("v%d long titles should fall back to buttons", version)
		}
		wantID := "due-filter"
		if version < 4 {
			wantID = "due-filter:all"
		}
		allBtn := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentButton && c.Title == custom.allDue })
		if allBtn == nil || allBtn.Action == nil || allBtn.Action.ID != wantID {
			t.Fatalf("v%d all button = %+v, want id %s", version, allBtn, wantID)
		}
		clear := findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentButton && c.Title == custom.clearDueFilter })
		if clear == nil || clear.Action == nil || clear.Action.ID != "clear-due-filter" {
			t.Fatalf("v%d clear button = %+v", version, clear)
		}
		v := &wire.View{Sections: []wire.Section{*sec}}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d fallback CheckView: %v", version, err)
		}
	}
}

func TestListDueFilterSelectsLoadedTasksAndClearAction(t *testing.T) {
	f := newDuePageServer(t, pageFilterTasks(), 1, nil)
	a := f.app(pageTestNow())
	base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: base.State, Values: map[string]string{"due": "overdue"}}})
	if err != nil || result.View == nil {
		t.Fatalf("select overdue: %v %+v", err, result)
	}
	if err := wire.CheckView(result.View); err != nil {
		t.Fatal(err)
	}
	if st := decodePageState(t, result.View.State); st.DueFilter != "overdue" {
		t.Fatalf("state due filter = %+v", st)
	}
	tx := textsFor("en")
	filter := sectionByTitle(result.View, tx.dueFilter)
	status := findComponent(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
	if status == nil || !strings.Contains(status.Text, "Overdue") || !strings.Contains(status.Text, "2 matching tasks") || !strings.Contains(status.Text, "loaded tasks") {
		t.Fatalf("active status = %+v", status)
	}
	seg := findComponent(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "overdue" {
		t.Fatalf("segmented = %+v", seg)
	}
	clear := findComponent(filter.Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-due-filter"
	})
	if clear == nil {
		t.Fatalf("missing dedicated clear-due-filter button: %+v", filter.Items)
	}
	taskSection := sectionByTitle(result.View, tx.tasks)
	if keys := rowKeys(taskSection); len(keys) != 2 || keys[0] != "task-1" || keys[1] != "task-2" {
		t.Fatalf("overdue rows = %v", keys)
	}

	upcoming, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: result.View.State, Values: map[string]string{"due": "upcoming"}}})
	if err != nil || upcoming.View == nil {
		t.Fatalf("select upcoming: %v %+v", err, upcoming)
	}
	if keys := rowKeys(sectionByTitle(upcoming.View, tx.tasks)); len(keys) != 1 || keys[0] != "task-3" {
		t.Fatalf("upcoming rows = %v", keys)
	}
	cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "clear-due-filter", State: upcoming.View.State}})
	if err != nil || cleared.View == nil {
		t.Fatalf("clear: %v %+v", err, cleared)
	}
	if st := decodePageState(t, cleared.View.State); st.DueFilter != "" {
		t.Fatalf("state after clear = %+v", st)
	}
	if keys := rowKeys(sectionByTitle(cleared.View, tx.tasks)); len(keys) != 5 {
		t.Fatalf("rows after clear = %v", keys)
	}
	if clear := findComponent(sectionByTitle(cleared.View, tx.dueFilter).Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-due-filter" }); clear != nil {
		t.Fatal("clear button remained after clearing")
	}
	for _, value := range []string{"all", ""} {
		allResult, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: upcoming.View.State, Values: map[string]string{"due": value}}})
		if err != nil || allResult.View == nil || decodePageState(t, allResult.View.State).DueFilter != "" {
			t.Fatalf("select %q via due-filter: %v %+v", value, err, allResult)
		}
	}

	// Older UI versions carry the filter value in the action id.
	baseV3, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	v3, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "due-filter:overdue", State: baseV3.State}})
	if err != nil || v3.View == nil {
		t.Fatalf("v3 colon due filter: %v %+v", err, v3)
	}
	if err := wire.CheckView(v3.View); err != nil {
		t.Fatal(err)
	}
	if keys := rowKeys(sectionByTitle(v3.View, tx.tasks)); len(keys) != 2 {
		t.Fatalf("v3 overdue rows = %v", keys)
	}
	for _, bad := range []string{"due-filter:today", "due-filter:", "due-filter:bogus"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: bad, State: baseV3.State}}); err == nil {
			t.Fatalf("accepted invalid action %q", bad)
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: base.State, Values: map[string]string{"due": "today"}}}); err == nil {
		t.Fatal("accepted today page filter")
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestListDueFilterEmptyStateUsesLoadedTasksWording(t *testing.T) {
	tasks := []task{
		{ID: 1, Identifier: "READ-1", Title: "Future", ProjectID: 7, DueDate: "2027-06-01T00:00:00Z"},
		{ID: 2, Identifier: "READ-2", Title: "Undated", ProjectID: 7, DueDate: "0001-01-01T00:00:00Z"},
	}
	f := newDuePageServer(t, tasks, 1, nil)
	a := f.app(pageTestNow())
	wording := map[string]string{"en": "loaded tasks", "zh-Hans": "当前已加载任务", "ja": "読み込み済みタスク"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 3, 6} {
			base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{})
			if err != nil {
				t.Fatal(err)
			}
			result, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "due-filter:overdue", State: base.State}})
			if err != nil || result.View == nil {
				t.Fatalf("%s v%d select overdue: %v", locale, version, err)
			}
			if err := wire.CheckView(result.View); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			taskSection := sectionByTitle(result.View, tx.tasks)
			empty := findComponent(taskSection.Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
			if empty == nil || empty.Title != tx.noDueMatches || !strings.Contains(empty.Title, wording[locale]) {
				t.Fatalf("%s v%d empty state = %+v, want %q", locale, version, empty, tx.noDueMatches)
			}
			status := findComponent(sectionByTitle(result.View, tx.dueFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if status == nil || !strings.Contains(status.Text, wording[locale]) || !strings.Contains(status.Text, "0") {
				t.Fatalf("%s v%d status = %+v", locale, version, status)
			}
		}
	}
}

func TestDetailAndBackPreserveDueFilterAndStrictModes(t *testing.T) {
	f := newDuePageServer(t, pageFilterTasks(), 1, nil)
	a := f.app(pageTestNow())
	tx := textsFor("en")
	for _, version := range []int{3, 6} {
		base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{})
		if err != nil {
			t.Fatal(err)
		}
		filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "due-filter:overdue", State: base.State}})
		if err != nil || filtered.View == nil {
			t.Fatalf("v%d filter: %v", version, err)
		}
		detailAction := "detail:1"
		values := map[string]string{"id": "1"}
		if version >= 4 {
			detailAction = "detail"
		} else {
			values = nil
		}
		detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: detailAction, State: filtered.View.State, Values: values}})
		if err != nil || detail.View == nil {
			t.Fatalf("v%d detail: %v %+v", version, err, detail)
		}
		if err := wire.CheckView(detail.View); err != nil {
			t.Fatalf("v%d detail CheckView: %v", version, err)
		}
		dst := decodePageState(t, detail.View.State)
		if dst.Mode != "detail" || dst.TaskID != 1 || dst.DueFilter != "overdue" {
			t.Fatalf("v%d detail state = %+v", version, dst)
		}
		back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "back", State: detail.View.State}})
		if err != nil || back.View == nil {
			t.Fatalf("v%d back: %v %+v", version, err, back)
		}
		if err := wire.CheckView(back.View); err != nil {
			t.Fatalf("v%d back CheckView: %v", version, err)
		}
		bst := decodePageState(t, back.View.State)
		if bst.Mode != "" || bst.DueFilter != "overdue" {
			t.Fatalf("v%d state after back = %+v", version, bst)
		}
		if keys := rowKeys(sectionByTitle(back.View, tx.tasks)); len(keys) != 2 || keys[0] != "task-1" || keys[1] != "task-2" {
			t.Fatalf("v%d rows after back = %v", version, keys)
		}
	}

	detailState := ext.EncodeState(pageState{Mode: "detail", TaskID: 1, DueFilter: "overdue"})
	for _, action := range []string{"due-filter:overdue", "due-filter", "clear-due-filter", "more:2", "detail:2", "detail"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: action, State: detailState, Values: map[string]string{"due": "overdue", "id": "2"}}}); err == nil {
			t.Fatalf("detail state accepted list action %q", action)
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "markdown", State: ext.EncodeState(pageState{})}}); err == nil {
		t.Fatal("list state accepted markdown toggle")
	}
	projectsState := ext.EncodeState(pageState{Mode: "projects"})
	for _, action := range []string{"due-filter:overdue", "clear-due-filter", "detail:1", "detail"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: action, State: projectsState, Values: map[string]string{"id": "1"}}}); err == nil {
			t.Fatalf("projects state accepted list action %q", action)
		}
	}
	for _, bad := range []string{"detail:0", "detail:-1", "detail:abc", "detail:", "more:1", "more:abc", "more:"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: bad, State: ext.EncodeState(pageState{})}}); err == nil {
			t.Fatalf("accepted invalid action %q", bad)
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "create:7", State: ext.EncodeState(pageState{})}}); err == nil {
		t.Fatal("list state accepted create colon action")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"f":"today"}`}}); err == nil {
		t.Fatal("state accepted today filter")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"f":"all"}`}}); err == nil {
		t.Fatal("state accepted all filter spelling")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"x":true}`}}); err == nil {
		t.Fatal("list state accepted markdown flag")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"x":true,"m":"projects"}`}}); err == nil {
		t.Fatal("projects state accepted markdown flag")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"x":true,"m":"detail","i":1,"f":"overdue"}`}}); err != nil {
		t.Fatalf("valid detail state rejected: %v", err)
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestMoreButtonFitsNextStateAndFilterDoesNotFalseTruncate(t *testing.T) {
	tasks := make([]task, 51)
	for i := range tasks {
		due := "2027-06-01T00:00:00Z"
		if i < 3 {
			due = "2026-12-28T09:00:00Z"
		}
		tasks[i] = task{ID: int64(i + 1), Identifier: fmt.Sprintf("READ-%d", i+1), Title: fmt.Sprintf("Task %d", i+1), ProjectID: 7, DueDate: due}
	}
	f := newDuePageServer(t, tasks, 2, nil)
	a := f.app(pageTestNow())
	tx := textsFor("en")
	for _, version := range []int{3, 6} {
		base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{})
		if err != nil {
			t.Fatal(err)
		}
		filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "due-filter:overdue", State: base.State}})
		if err != nil || filtered.View == nil {
			t.Fatalf("v%d filter: %v", version, err)
		}
		if err := wire.CheckView(filtered.View); err != nil {
			t.Fatalf("v%d CheckView: %v", version, err)
		}
		taskSection := sectionByTitle(filtered.View, tx.tasks)
		if keys := rowKeys(taskSection); len(keys) != 3 {
			t.Fatalf("v%d filtered rows = %v", version, keys)
		}
		if taskSection.Footer != "" {
			t.Fatalf("v%d filter produced a false truncation footer: %q", version, taskSection.Footer)
		}
		if taskSection.More == nil {
			t.Fatalf("v%d missing More button", version)
		}
		if version < 4 {
			if taskSection.More.Action.ID != "more:2" || taskSection.More.Action.Values["page"] != "2" {
				t.Fatalf("v%d More action = %+v", version, taskSection.More.Action)
			}
		} else if taskSection.More.Action.ID != "more" || taskSection.More.Action.Values["page"] != "2" {
			t.Fatalf("v%d More action = %+v", version, taskSection.More.Action)
		}
		moreAction := taskSection.More.Action.ID
		var moreValues map[string]string
		if version >= 4 {
			moreValues = taskSection.More.Action.Values
		}
		next, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: moreAction, State: filtered.View.State, Values: moreValues}})
		if err != nil || next.View == nil {
			t.Fatalf("v%d more: %v %+v", version, err, next)
		}
		if err := wire.CheckView(next.View); err != nil {
			t.Fatalf("v%d next CheckView: %v", version, err)
		}
		nextSection := sectionByTitle(next.View, tx.tasks)
		if keys := rowKeys(nextSection); len(keys) != 3 || nextSection.More != nil {
			t.Fatalf("v%d page 2 rows=%v more=%+v", version, keys, nextSection.More)
		}
		nst := decodePageState(t, next.View.State)
		if nst.Page != 2 || nst.DueFilter != "overdue" {
			t.Fatalf("v%d next state = %+v", version, nst)
		}
	}
	// An oversized next state must not mount More.
	big := pageState{Page: 1, DueFilter: "overdue", Description: strings.Repeat("x", wire.StateMost)}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, big)
	if err != nil {
		t.Fatal(err)
	}
	if section := sectionByTitle(v, tx.tasks); section == nil || section.More != nil {
		t.Fatalf("oversized next state still mounted More: %+v", section)
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("bounded view state exceeds StateMost: %d", len(v.State))
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("bounded view failed CheckView: %v", err)
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestListAndDetailRedactSplitSecretsInAllFields(t *testing.T) {
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	tasks := []task{{
		ID:          11,
		Identifier:  "READ-" + splitBidi,
		Title:       "Title " + splitZero,
		Description: "Line one " + splitZero + " https://user:secretpass@vikunja.example/x\nLine two " + splitBidi,
		ProjectID:   7,
		DueDate:     "2026-12-28T09:00:00Z",
		Comments: []comment{{
			ID:      1,
			Comment: "Comment " + splitControl + " https://user:secretpass@vikunja.example/y\nsecond " + splitZero,
			Author:  user{Name: "Author " + splitBidi},
		}},
	}}
	projects := []project{{ID: 7, Title: "Project " + splitZero, Identifier: "PRJ-" + splitBidi}}
	f := newDuePageServer(t, tasks, 1, projects)
	a := f.app(pageTestNow())
	for _, version := range []int{1, 3, 6} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}
		list, err := a.page(t.Context(), r, pageState{})
		if err != nil {
			t.Fatal(err)
		}
		detail, err := a.page(t.Context(), r, pageState{Mode: "detail", TaskID: 11})
		if err != nil {
			t.Fatal(err)
		}
		proj, err := a.page(t.Context(), r, pageState{Mode: "projects"})
		if err != nil {
			t.Fatal(err)
		}
		for name, v := range map[string]*wire.View{"list": list, "detail": detail, "projects": proj} {
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("v%d %s CheckView: %v", version, name, err)
			}
			text := allViewText(v)
			var wantPositive []string
			switch name {
			case "list":
				wantPositive = []string{"Title [REDACTED]", "READ-[REDACTED]"}
			case "detail":
				wantPositive = []string{"Title [REDACTED]", "READ-[REDACTED]", "Line one [REDACTED] https://[REDACTED]@vikunja.example/x", "Line two [REDACTED]", "Author [REDACTED]: Comment [REDACTED] https://[REDACTED]@vikunja.example/y"}
			case "projects":
				wantPositive = []string{"Project [REDACTED]", "PRJ-[REDACTED]"}
			}
			for _, want := range wantPositive {
				if !strings.Contains(text, want) {
					t.Fatalf("v%d %s missing positive redaction %q:\n%s", version, name, want, text)
				}
			}
			for _, leaked := range []string{token, splitZero, splitBidi, splitControl, "user:secretpass", "secretpass", "\u200b", "\u202e", "\x00"} {
				if strings.Contains(text, leaked) {
					t.Fatalf("v%d %s leaked %q:\n%s", version, name, leaked, text)
				}
			}
		}
	}
}

func TestDetailBackPreservesQueryPageAndFilter(t *testing.T) {
	tasks := make([]task, 51)
	for i := range tasks {
		due := "2027-06-01T00:00:00Z"
		if i == 50 {
			due = "2026-12-28T09:00:00Z"
		}
		tasks[i] = task{ID: int64(i + 1), Identifier: fmt.Sprintf("READ-%d", i+1), Title: fmt.Sprintf("Task %d", i+1), ProjectID: 7, DueDate: due}
	}
	f := newDuePageServer(t, tasks, 2, nil)
	a := f.app(pageTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}
	start := pageState{Page: 2, Query: "reading", DueFilter: "overdue"}
	v, err := a.page(t.Context(), r, start)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	tx := textsFor("en")
	if keys := rowKeys(sectionByTitle(v, tx.tasks)); len(keys) != 1 || keys[0] != "task-51" {
		t.Fatalf("page 2 rows = %v", keys)
	}
	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "detail:51", State: v.State}})
	if err != nil || detail.View == nil {
		t.Fatalf("detail: %v %+v", err, detail)
	}
	if err := wire.CheckView(detail.View); err != nil {
		t.Fatal(err)
	}
	dst := decodePageState(t, detail.View.State)
	if dst.Mode != "detail" || dst.TaskID != 51 || dst.Query != "reading" || dst.Page != 2 || dst.DueFilter != "overdue" {
		t.Fatalf("detail state = %+v", dst)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "back", State: detail.View.State}})
	if err != nil || back.View == nil {
		t.Fatalf("back: %v %+v", err, back)
	}
	if err := wire.CheckView(back.View); err != nil {
		t.Fatal(err)
	}
	bst := decodePageState(t, back.View.State)
	if bst.Query != "reading" || bst.Page != 2 || bst.DueFilter != "overdue" || bst.Mode != "" {
		t.Fatalf("back state = %+v", bst)
	}
	if keys := rowKeys(sectionByTitle(back.View, tx.tasks)); len(keys) != 1 || keys[0] != "task-51" {
		t.Fatalf("back rows = %v", keys)
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestPageDueFilterTimeZoneDeterminism(t *testing.T) {
	f := newDuePageServer(t, pageFilterTasks(), 1, nil)
	instant := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, filter := range []string{"overdue", "upcoming"} {
		var baseline string
		for _, zone := range []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)} {
			a := &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return instant.In(zone) }}
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{DueFilter: filter})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			text := allViewText(v)
			if baseline == "" {
				baseline = text
			} else if text != baseline {
				t.Fatalf("%s view depends on local zone:\n%s\n---\n%s", filter, baseline, text)
			}
		}
	}
}

func TestReadStateRejectsReencodedOversizedState(t *testing.T) {
	raw := []byte(`{"m":"","b":"` + strings.Repeat("<", 11000) + `"}`)
	if len(raw) > wire.StateMost {
		t.Fatalf("test state raw length %d exceeds StateMost", len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(raw)}}); err == nil {
		t.Fatal("accepted state that re-encodes past StateMost")
	}
	rawLineSep := []byte(`{"m":"","b":"` + strings.Repeat("\u2028", 3600) + `"}`)
	if len(rawLineSep) > wire.StateMost {
		t.Fatalf("line-separator state raw length %d exceeds StateMost", len(rawLineSep))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(rawLineSep)}}); err == nil {
		t.Fatal("accepted state with escaped line separators past StateMost")
	}
	okRaw := []byte(`{"m":"","b":"` + strings.Repeat("a", 11000) + `"}`)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(okRaw)}}); err != nil {
		t.Fatalf("rejected valid near-limit state: %v", err)
	}
}

func TestActionMutationKeepsBoundedState(t *testing.T) {
	tasks := pageFilterTasks()
	f := newDuePageServer(t, tasks, 1, nil)
	a := f.app(pageTestNow())
	// Find a description length of 11000 bytes with enough HTML-escaped
	// characters that the encoded state is at most StateMost but adding the
	// due filter field would exceed it.
	best := -1
	for n := 1000; n <= 1100; n++ {
		desc := strings.Repeat("<", n) + strings.Repeat("a", 11000-n)
		st := pageState{Description: desc}
		raw := ext.EncodeState(st)
		if len(raw) > wire.StateMost {
			continue
		}
		withFilter := st
		withFilter.DueFilter = "overdue"
		if len(ext.EncodeState(withFilter)) > wire.StateMost {
			best = n
			break
		}
	}
	if best < 0 {
		t.Fatal("could not construct near-limit state for mutation test")
	}
	st := pageState{Description: strings.Repeat("<", best) + strings.Repeat("a", 11000-best)}
	rawState := ext.EncodeState(st)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: rawState}}); err != nil {
		t.Fatalf("near-limit state rejected by readState: %v", err)
	}
	result, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: rawState, Values: map[string]string{"due": "overdue"}}})
	if err != nil || result.View == nil {
		t.Fatalf("due-filter on near-limit state: %v %+v", err, result)
	}
	if err := wire.CheckView(result.View); err != nil {
		t.Fatalf("mutated view CheckView: %v", err)
	}
	if len(result.View.State) > wire.StateMost {
		t.Fatalf("mutated state exceeds StateMost: %d", len(result.View.State))
	}
	if decoded := decodePageState(t, result.View.State); decoded.DueFilter != "overdue" {
		t.Fatalf("mutated state lost filter: %+v", decoded)
	}
}
