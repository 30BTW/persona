package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageServer struct {
	mu         sync.Mutex
	paths      []string
	violations []string
	pages      map[string][]task
	next       map[string]string
	details    map[string]task
	projects   []resource
	creates    []map[string]any
	srv        *httptest.Server
}

func newPageServer(t *testing.T, pages map[string][]task, next map[string]string, projects []resource) *pageServer {
	t.Helper()
	f := &pageServer{pages: pages, next: next, projects: projects}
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
		case r.URL.Path == "/tasks" && r.Method == http.MethodPost:
			var in struct {
				Data map[string]any `json:"data"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.mu.Lock()
			f.creates = append(f.creates, in.Data)
			f.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": task{GID: "task-created", Name: "Created", DueOn: "2026-12-31"}})
		case r.URL.Path == "/tasks" && r.Method == http.MethodGet:
			q := r.URL.Query()
			var problems []string
			if validGID(q.Get("workspace")) != nil {
				problems = append(problems, "workspace="+q.Get("workspace"))
			}
			if q.Get("assignee") != "me" || q.Get("completed_since") != "now" || q.Get("limit") != "100" || q.Get("opt_fields") == "" {
				problems = append(problems, "invalid tasks query "+r.URL.RawQuery)
			}
			for key := range q {
				switch key {
				case "workspace", "assignee", "completed_since", "limit", "opt_fields", "offset":
				default:
					problems = append(problems, "unexpected query key "+key)
				}
			}
			if len(problems) > 0 {
				f.mu.Lock()
				f.violations = append(f.violations, problems...)
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			off := q.Get("offset")
			out := page[task]{Data: f.pages[off]}
			if nx := f.next[off]; nx != "" {
				out.NextPage = &nextPage{Offset: nx}
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(r.URL.Path, "/tasks/") && r.Method == http.MethodGet:
			gid := strings.TrimPrefix(r.URL.Path, "/tasks/")
			if item, ok := f.details[gid]; ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": item})
				return
			}
			for _, items := range f.pages {
				for _, item := range items {
					if item.GID == gid {
						_ = json.NewEncoder(w).Encode(map[string]any{"data": item})
						return
					}
				}
			}
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/projects" && r.Method == http.MethodGet:
			q := r.URL.Query()
			if validGID(q.Get("workspace")) != nil || q.Get("archived") != "false" || q.Get("limit") != "100" || q.Get("opt_fields") == "" {
				f.mu.Lock()
				f.violations = append(f.violations, "invalid projects query "+r.URL.RawQuery)
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(page[resource]{Data: f.projects})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *pageServer) app(now time.Time) *app {
	return &app{
		client:   newClient(f.srv.URL, testToken),
		receipts: newWriteStore(""),
		now:      func() time.Time { return now },
	}
}

func (f *pageServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *pageServer) takeViolations() []string {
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
		{GID: "task-1", Name: "Overdue yesterday", Notes: "Keep source context.", DueOn: "2026-12-28", Projects: []resource{{GID: "project-1", Name: "Reading"}}, PermalinkURL: "https://app.asana.com/0/project-1/task-1"},
		{GID: "task-2", Name: "Overdue earlier", DueOn: "2026-12-27", Projects: []resource{{GID: "project-1", Name: "Reading"}}},
		{GID: "task-3", Name: "Today task", DueAt: "2026-12-29T08:00:00.000Z", Projects: []resource{{GID: "project-1", Name: "Reading"}}},
		{GID: "task-4", Name: "Upcoming soon", DueOn: "2026-12-31", Projects: []resource{{GID: "project-2", Name: "Work"}}},
		{GID: "task-5", Name: "Later beyond week", DueOn: "2027-01-10", Projects: []resource{{GID: "project-2", Name: "Work"}}},
		{GID: "task-6", Name: "Undated", Projects: []resource{{GID: "project-1", Name: "Reading"}}},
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
	if section == nil {
		return nil
	}
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func allViewText(v *wire.View) string {
	if v == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(v.Title)
	for _, section := range v.Sections {
		b.WriteString("\n" + section.Title + "\n" + section.Footer)
		for _, item := range section.Items {
			b.WriteString("\n" + item.Title + "\n" + item.Subtitle + "\n" + item.Text + "\n" + item.Detail)
			if item.Action != nil && item.Action.Confirm != "" {
				b.WriteString("\n" + item.Action.Confirm)
			}
			for _, choice := range item.Choices {
				b.WriteString("\n" + choice.Title + "\n" + choice.Value)
			}
		}
	}
	return b.String()
}

func viewComponentCount(v *wire.View) int {
	n := 0
	if v == nil {
		return 0
	}
	for _, section := range v.Sections {
		n += len(section.Items)
	}
	return n
}

func TestListDueFilterControlsAcrossUIVersionsAndLocales(t *testing.T) {
	f := newPageServer(t, map[string][]task{"": pageFilterTasks()}, nil, nil)
	a := f.app(pageTestNow())
	loadedWording := map[string]string{"en": "loaded tasks", "zh-Hans": "当前已加载任务", "ja": "読み込み済みタスク"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			v, err := a.page(t.Context(), r, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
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
			if status == nil || !strings.Contains(status.Text, loadedWording[locale]) || !strings.Contains(status.Text, "6") {
				t.Fatalf("%s v%d active filter status = %+v", locale, version, filter.Items)
			}
			seg := findComponent(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version >= 2 {
				if seg == nil || seg.Name != "due" || seg.Value != "all" || seg.Action == nil || seg.Action.ID != "due-filter" || len(seg.Choices) != 3 {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				for _, choice := range seg.Choices {
					if choice.Value == "" || utf8.RuneCountInString(choice.Title) > maxSegmentedTitleRunes {
						t.Fatalf("%s v%d choice invalid: %+v", locale, version, choice)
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
			if taskSection == nil || len(rowKeys(taskSection)) != 6 {
				t.Fatalf("%s v%d task rows = %+v", locale, version, taskSection)
			}
			firstRow := taskSection.Items[0]
			if version < 4 {
				if firstRow.Action == nil || firstRow.Action.ID != "detail:task-1" {
					t.Fatalf("%s v%d row action = %+v", locale, version, firstRow.Action)
				}
			} else if firstRow.Action == nil || firstRow.Action.ID != "detail" || firstRow.Action.Values["gid"] != "task-1" {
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
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestListDueFilterSelectsLoadedTasksAndClearAction(t *testing.T) {
	f := newPageServer(t, map[string][]task{"": pageFilterTasks()}, nil, nil)
	a := f.app(pageTestNow())
	base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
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
	if keys := rowKeys(sectionByTitle(result.View, tx.tasks)); len(keys) != 2 || keys[0] != "task-task-1" || keys[1] != "task-task-2" {
		t.Fatalf("overdue rows = %v", keys)
	}

	upcoming, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: result.View.State, Values: map[string]string{"due": "upcoming"}}})
	if err != nil || upcoming.View == nil {
		t.Fatalf("select upcoming: %v %+v", err, upcoming)
	}
	if keys := rowKeys(sectionByTitle(upcoming.View, tx.tasks)); len(keys) != 2 || keys[0] != "task-task-3" || keys[1] != "task-task-4" {
		t.Fatalf("upcoming rows = %v", keys)
	}
	cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "clear-due-filter", State: upcoming.View.State}})
	if err != nil || cleared.View == nil {
		t.Fatalf("clear: %v %+v", err, cleared)
	}
	if st := decodePageState(t, cleared.View.State); st.DueFilter != "" {
		t.Fatalf("state after clear = %+v", st)
	}
	if keys := rowKeys(sectionByTitle(cleared.View, tx.tasks)); len(keys) != 6 {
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

	// Segmented controls on UI versions 2 and 3 send the chosen value under the component name.
	for _, version := range []int{2, 3} {
		baseV, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
		if err != nil {
			t.Fatal(err)
		}
		segResult, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "due-filter", State: baseV.State, Values: map[string]string{"due": "overdue"}}})
		if err != nil || segResult.View == nil {
			t.Fatalf("v%d segmented due-filter: %v %+v", version, err, segResult)
		}
		if err := wire.CheckView(segResult.View); err != nil {
			t.Fatalf("v%d segmented CheckView: %v", version, err)
		}
		if st := decodePageState(t, segResult.View.State); st.DueFilter != "overdue" {
			t.Fatalf("v%d segmented state = %+v", version, st)
		}
		if keys := rowKeys(sectionByTitle(segResult.View, tx.tasks)); len(keys) != 2 {
			t.Fatalf("v%d segmented overdue rows = %v", version, keys)
		}
	}

	// Older UI versions carry the filter value in the action id.
	baseV3, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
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
		{GID: "task-1", Name: "Future", Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: "2027-06-01"},
		{GID: "task-2", Name: "Undated", Projects: []resource{{GID: "project-1", Name: "Reading"}}},
	}
	nextTasks := []task{{GID: "task-3", Name: "Next page overdue", Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: "2026-12-28"}}
	f := newPageServer(t, map[string][]task{"": tasks, "off-2": nextTasks}, map[string]string{"": "off-2"}, nil)
	a := f.app(pageTestNow())
	wording := map[string]string{"en": "loaded tasks", "zh-Hans": "当前已加载任务", "ja": "読み込み済みタスク"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 3, 6} {
			base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
			if err != nil {
				t.Fatal(err)
			}
			var result *wire.ActionResult
			if version < 4 {
				result, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "due-filter:overdue", State: base.State}})
			} else {
				result, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, Action: "due-filter", State: base.State, Values: map[string]string{"due": "overdue"}}})
			}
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
			hint := findComponent(taskSection.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText && c.Text == tx.noDueMatchesMorePages })
			if hint == nil {
				t.Fatalf("%s v%d missing unscanned-page hint: %+v", locale, version, taskSection.Items)
			}
			if taskSection.More == nil {
				t.Fatalf("%s v%d missing More for next server page", locale, version)
			}
		}
	}
	// No unscanned page: no more-pages hint and no More.
	single := newPageServer(t, map[string][]task{"": tasks}, nil, nil)
	sa := single.app(pageTestNow())
	v, err := sa.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter:overdue", State: ext.EncodeState(pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})}})
	if err != nil || v.View == nil || wire.CheckView(v.View) != nil {
		t.Fatalf("single page empty filter: %v %+v", err, v)
	}
	tx := textsFor("en")
	taskSection := sectionByTitle(v.View, tx.tasks)
	if findComponent(taskSection.Items, func(c wire.Component) bool { return c.Text == tx.noDueMatchesMorePages }) != nil {
		t.Fatal("no-more-pages list showed unscanned-page hint")
	}
	if taskSection.More != nil {
		t.Fatal("no-more-pages list mounted More")
	}

	// Loaded cap disclosure uses the loaded count and filter never false-truncates.
	capTasks := make([]task, 260)
	for i := range capTasks {
		due := "2027-06-01"
		if i < 3 {
			due = "2026-12-28"
		}
		capTasks[i] = task{GID: fmt.Sprintf("task-%d", i+1), Name: fmt.Sprintf("Task %d", i+1), Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: due}
	}
	capServer := newPageServer(t, map[string][]task{"": capTasks}, nil, nil)
	ca := capServer.app(pageTestNow())
	allView, err := ca.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
	if err != nil || wire.CheckView(allView) != nil {
		t.Fatalf("cap all view: %v", err)
	}
	if findComponent(sectionByTitle(allView, tx.tasks).Items, func(c wire.Component) bool { return c.Text == tx.listTruncated }) == nil {
		t.Fatal("unfiltered loaded cap did not disclose listTruncated")
	}
	filtered, err := ca.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter", State: allView.State, Values: map[string]string{"due": "overdue"}}})
	if err != nil || filtered.View == nil || wire.CheckView(filtered.View) != nil {
		t.Fatalf("cap filtered view: %v", err)
	}
	capSection := sectionByTitle(filtered.View, tx.tasks)
	if keys := rowKeys(capSection); len(keys) != 3 {
		t.Fatalf("filtered cap rows = %v", keys)
	}
	if findComponent(capSection.Items, func(c wire.Component) bool { return c.Text == tx.listTruncated }) != nil {
		t.Fatal("filtered loaded cap reused unfiltered truncation copy")
	}
	wantCap := fmt.Sprintf(tx.filteredTruncated, 250)
	if findComponent(capSection.Items, func(c wire.Component) bool { return c.Text == wantCap }) == nil {
		t.Fatalf("filtered loaded cap disclosure missing %q: %+v", wantCap, capSection.Items)
	}
	smallTasks := make([]task, 50)
	for i := range smallTasks {
		due := "2027-06-01"
		if i < 3 {
			due = "2026-12-28"
		}
		smallTasks[i] = task{GID: fmt.Sprintf("task-%d", i+1), Name: fmt.Sprintf("Task %d", i+1), Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: due}
	}
	smallServer := newPageServer(t, map[string][]task{"": smallTasks}, nil, nil)
	sv, err := smallServer.app(pageTestNow()).action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "due-filter:overdue", State: ext.EncodeState(pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})}})
	if err != nil || sv.View == nil || wire.CheckView(sv.View) != nil {
		t.Fatalf("small filtered view: %v", err)
	}
	smallSection := sectionByTitle(sv.View, tx.tasks)
	if smallSection.Footer != "" || findComponent(smallSection.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText }) != nil {
		t.Fatalf("filter produced a false truncation notice: footer=%q items=%+v", smallSection.Footer, smallSection.Items)
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestDetailAndBackPreserveDueFilterAndStrictModes(t *testing.T) {
	f := newPageServer(t, map[string][]task{"": pageFilterTasks()}, nil, []resource{{GID: "project-1", Name: "Reading"}})
	a := f.app(pageTestNow())
	tx := textsFor("en")
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
		if err != nil {
			t.Fatal(err)
		}
		var filtered *wire.ActionResult
		if version < 4 {
			filtered, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "due-filter:overdue", State: base.State}})
		} else {
			filtered, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "due-filter", State: base.State, Values: map[string]string{"due": "overdue"}}})
		}
		if err != nil || filtered.View == nil {
			t.Fatalf("v%d filter: %v", version, err)
		}
		detailAction := "detail:task-1"
		values := map[string]string{"gid": "task-1"}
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
		if dst.Mode != "detail" || dst.TaskGID != "task-1" || dst.DueFilter != "overdue" {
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
		if bst.Mode != "tasks" || bst.DueFilter != "overdue" {
			t.Fatalf("v%d state after back = %+v", version, bst)
		}
		if keys := rowKeys(sectionByTitle(back.View, tx.tasks)); len(keys) != 2 {
			t.Fatalf("v%d rows after back = %v", version, keys)
		}
		// Create round trip keeps the filter.
		create, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "create", State: back.View.State}})
		if err != nil || create.View == nil || wire.CheckView(create.View) != nil {
			t.Fatalf("v%d create: %v %+v", version, err, create)
		}
		cst := decodePageState(t, create.View.State)
		if cst.Mode != "create" || cst.DueFilter != "overdue" {
			t.Fatalf("v%d create state = %+v", version, cst)
		}
		review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "review-create", State: create.View.State,
			Values: map[string]string{"name": "Draft task", "notes": "", "project_gid": "", "due_on": ""},
		}})
		if err != nil || review.View == nil || wire.CheckView(review.View) != nil {
			t.Fatalf("v%d review: %v %+v", version, err, review)
		}
		if rst := decodePageState(t, review.View.State); rst.Mode != "review-create" || rst.DueFilter != "overdue" {
			t.Fatalf("v%d review state = %+v", version, rst)
		}
		createBack, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "back", State: review.View.State}})
		if err != nil || createBack.View == nil || wire.CheckView(createBack.View) != nil {
			t.Fatalf("v%d create back: %v %+v", version, err, createBack)
		}
		if bst := decodePageState(t, createBack.View.State); bst.Mode != "tasks" || bst.DueFilter != "overdue" {
			t.Fatalf("v%d state after create back = %+v", version, bst)
		}
		if keys := rowKeys(sectionByTitle(createBack.View, tx.tasks)); len(keys) != 2 {
			t.Fatalf("v%d rows after create back = %v", version, keys)
		}
	}

	detailState := ext.EncodeState(pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-1", DueFilter: "overdue"})
	for _, action := range []string{"due-filter:overdue", "due-filter", "clear-due-filter", "more:off-2", "more", "detail:task-2", "detail"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: action, State: detailState, Values: map[string]string{"due": "overdue", "gid": "task-2"}}}); err == nil {
			t.Fatalf("detail state accepted list action %q", action)
		}
	}
	listState := ext.EncodeState(pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "markdown", State: listState}}); err == nil {
		t.Fatal("list state accepted markdown toggle")
	}
	for _, bad := range []string{"detail:../bad", "detail:", "detail:a/b", "more:", "more:same-offset", "create:7"} {
		state := listState
		if bad == "more:same-offset" {
			state = ext.EncodeState(pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", Offset: "same-offset"})
		}
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: bad, State: state}}); err == nil {
			t.Fatalf("accepted invalid action %q", bad)
		}
	}
	workspaceState := ext.EncodeState(pageState{})
	for _, action := range []string{"due-filter:overdue", "clear-due-filter", "detail:task-1", "detail"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: action, State: workspaceState, Values: map[string]string{"gid": "task-1"}}}); err == nil {
			t.Fatalf("workspace state accepted list action %q", action)
		}
	}
	for _, bad := range []string{`{"f":"today"}`, `{"f":"all"}`, `{"x":true}`, `{"x":true,"m":"tasks"}`, `{"f":"overdue"}`} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: bad}}); err == nil {
			t.Fatalf("readState accepted invalid state %s", bad)
		}
	}
	for _, good := range []string{
		`{"f":"overdue","m":"tasks","w":"workspace-1"}`,
		`{"f":"upcoming","m":"detail","w":"workspace-1","t":"task-1"}`,
		`{"x":true,"m":"detail","w":"workspace-1","t":"task-1","f":"overdue"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: good}}); err != nil {
			t.Fatalf("readState rejected valid state %s: %v", good, err)
		}
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestMoreButtonFitsNextStateAndFilterDoesNotFalseTruncate(t *testing.T) {
	tasks := make([]task, 51)
	for i := range tasks {
		due := "2027-06-01"
		if i < 3 {
			due = "2026-12-28"
		}
		tasks[i] = task{GID: fmt.Sprintf("task-%d", i+1), Name: fmt.Sprintf("Task %d", i+1), Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: due}
	}
	page2 := []task{{GID: "task-52", Name: "Task 52", Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: "2026-12-28"}}
	f := newPageServer(t, map[string][]task{"": tasks, "off-2": page2}, map[string]string{"": "off-2"}, nil)
	a := f.app(pageTestNow())
	tx := textsFor("en")
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
		if err != nil {
			t.Fatal(err)
		}
		var filtered *wire.ActionResult
		if version < 4 {
			filtered, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "due-filter:overdue", State: base.State}})
		} else {
			filtered, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "due-filter", State: base.State, Values: map[string]string{"due": "overdue"}}})
		}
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
			if taskSection.More.Action.ID != "more:off-2" || taskSection.More.Action.Values["offset"] != "off-2" {
				t.Fatalf("v%d More action = %+v", version, taskSection.More.Action)
			}
		} else if taskSection.More.Action.ID != "more" || taskSection.More.Action.Values["offset"] != "off-2" {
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
		if keys := rowKeys(nextSection); len(keys) != 1 || keys[0] != "task-task-52" || nextSection.More != nil {
			t.Fatalf("v%d page 2 rows=%v more=%+v", version, keys, nextSection.More)
		}
		nst := decodePageState(t, next.View.State)
		if nst.Offset != "off-2" || nst.DueFilter != "overdue" {
			t.Fatalf("v%d next state = %+v", version, nst)
		}
	}

	// An oversized next state must not mount More; the view state stays bounded.
	longOffset := strings.Repeat("z", 1990)
	bigTasks := []task{{GID: "task-1", Name: "Task 1", Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: "2026-12-28"}}
	bigServer := newPageServer(t, map[string][]task{"": bigTasks}, map[string]string{"": longOffset}, nil)
	big := pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DueFilter: "overdue", Notes: strings.Repeat("<", 2600)}
	v, err := bigServer.app(pageTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, big)
	if err != nil {
		t.Fatal(err)
	}
	if section := sectionByTitle(v, tx.tasks); section == nil || section.More != nil {
		t.Fatalf("oversized next state still mounted More: %+v", section)
	}
	if findComponent(sectionByTitle(v, tx.tasks).Items, func(c wire.Component) bool { return c.Text == tx.nextPageUnavailable }) == nil {
		t.Fatal("oversized next state did not disclose unavailable next page")
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("bounded view state exceeds StateMost: %d", len(v.State))
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("bounded view failed CheckView: %v", err)
	}

	// A state over StateMost degrades through the chain; Push state stays bounded and keeps the filter.
	huge := pageState{
		Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: strings.Repeat("字", 500),
		DueFilter: "overdue", Notes: strings.Repeat("<", 2800),
	}
	pv, err := f.app(pageTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, huge)
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.State) > wire.StateMost {
		t.Fatalf("degraded view state exceeds StateMost: %d", len(pv.State))
	}
	if err := wire.CheckView(pv); err != nil {
		t.Fatalf("degraded view CheckView: %v", err)
	}
	var push *wire.Push
	for _, section := range pv.Sections {
		for _, item := range section.Items {
			if item.Action != nil && item.Action.Push != nil {
				push = item.Action.Push
			}
		}
	}
	if push == nil || push.State == "" || len(push.State) > wire.StateMost {
		t.Fatalf("push state missing or unbounded: %+v", push)
	}
	pst := decodePageState(t, push.State)
	if pst.Mode != "create" || pst.WorkspaceGID != "workspace-1" || pst.DueFilter != "overdue" {
		t.Fatalf("push state lost fields: %+v", pst)
	}
	if dst := decodePageState(t, pv.State); dst.DueFilter != "overdue" || dst.Mode != "tasks" {
		t.Fatalf("degraded view state lost filter: %+v", dst)
	}

	// Detail state with ShowMarkdown that overflows degrades by dropping the flag and section.
	detailNotes := 0
	for n := 2400; n <= 2900; n++ {
		probe := pageState{Mode: "detail", WorkspaceGID: "workspace-1", TaskGID: "task-1", DraftID: "draft-1", ShowMarkdown: true, Notes: strings.Repeat("<", n)}
		probeWithout := probe
		probeWithout.ShowMarkdown = false
		if len(ext.EncodeState(probe)) > wire.StateMost && len(ext.EncodeState(probeWithout)) <= wire.StateMost {
			detailNotes = n
			break
		}
	}
	if detailNotes == 0 {
		t.Fatal("could not construct ShowMarkdown overflow state")
	}
	detailHuge := pageState{
		Mode: "detail", WorkspaceGID: "workspace-1", TaskGID: "task-1", DraftID: "draft-1",
		ShowMarkdown: true, Notes: strings.Repeat("<", detailNotes),
	}
	dv, err := f.app(pageTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, detailHuge)
	if err != nil {
		t.Fatal(err)
	}
	if len(dv.State) > wire.StateMost {
		t.Fatalf("degraded detail state exceeds StateMost: %d", len(dv.State))
	}
	if err := wire.CheckView(dv); err != nil {
		t.Fatalf("degraded detail CheckView: %v", err)
	}
	if sectionByTitle(dv, tx.markdownTitle) != nil {
		t.Fatal("degraded detail still rendered markdown section")
	}
	if dst := decodePageState(t, dv.State); dst.ShowMarkdown || dst.TaskGID != "task-1" || !validDraftID(dst.DraftID) {
		t.Fatalf("degraded detail state wrong: %+v", dst)
	}

	// Long offsets that cannot fit a UI<4 action id show the unavailable notice instead of a broken More.
	longTasks := make([]task, 1)
	longTasks[0] = task{GID: "task-1", Name: "Task 1", Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: "2026-12-28"}
	longServer := newPageServer(t, map[string][]task{"": longTasks}, map[string]string{"": strings.Repeat("q", 200)}, nil)
	lv, err := longServer.app(pageTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
	if err != nil || wire.CheckView(lv) != nil {
		t.Fatalf("long offset v3 view: %v", err)
	}
	ls := sectionByTitle(lv, tx.tasks)
	if ls.More != nil || findComponent(ls.Items, func(c wire.Component) bool { return c.Text == tx.nextPageUnavailable }) == nil {
		t.Fatalf("v3 long offset should disclose unavailable next page: more=%+v items=%+v", ls.More, ls.Items)
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestListAndDetailRedactSplitSecretsInAllFields(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	tasks := []task{{
		GID:          "task-11",
		Name:         "Title " + splitZero,
		Notes:        "Line one " + splitZero + " https://user:secretpass@asana.example/x\nLine two " + splitBidi + " http://proxyuser:proxy\u200bpass@proxy.example:8080",
		DueOn:        "2026-12-28",
		PermalinkURL: "https://user:secretpass@app.asana.com/0/project-1/task-11",
		Projects:     []resource{{GID: "project-1", Name: "Project " + splitControl}},
	}}
	f := newPageServer(t, map[string][]task{"": tasks}, nil, nil)
	a := f.app(pageTestNow())
	for _, version := range []int{1, 3, 6} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}
		list, err := a.page(t.Context(), r, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal"})
		if err != nil {
			t.Fatal(err)
		}
		detail, err := a.page(t.Context(), r, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-11"})
		if err != nil {
			t.Fatal(err)
		}
		for name, v := range map[string]*wire.View{"list": list, "detail": detail} {
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("v%d %s CheckView: %v", version, name, err)
			}
			text := allViewText(v)
			if name == "list" {
				if !strings.Contains(text, "Title [REDACTED]") || !strings.Contains(text, "Project [REDACTED]") {
					t.Fatalf("v%d list missing positive redaction:\n%s", version, text)
				}
			} else {
				for _, want := range []string{"Title [REDACTED]", "Line one [REDACTED] https://[REDACTED]@asana.example/x", "Line two [REDACTED]", "Project [REDACTED]"} {
					if !strings.Contains(text, want) {
						t.Fatalf("v%d detail missing %q:\n%s", version, want, text)
					}
				}
				for _, section := range v.Sections {
					for _, item := range section.Items {
						if item.Type == wire.ComponentLink && (strings.Contains(item.URL, "secretpass") || strings.Contains(item.URL, "user:")) {
							t.Fatalf("v%d detail rendered credential link: %+v", version, item)
						}
					}
				}
			}
			for _, leaked := range []string{token, splitZero, splitBidi, splitControl, "user:secretpass", "secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
				if strings.Contains(text, leaked) {
					t.Fatalf("v%d %s leaked %q:\n%s", version, name, leaked, text)
				}
			}
		}
	}
	// A valid permalink with a token query parameter is cleared instead of rendered.
	linkTasks := []task{{GID: "task-12", Name: "Link task", DueOn: "2026-12-28", PermalinkURL: "https://app.asana.com/0/project-1/task-12?access_token=" + token}}
	linkServer := newPageServer(t, map[string][]task{"": linkTasks}, nil, nil)
	lv, err := linkServer.app(pageTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", TaskGID: "task-12"})
	if err != nil || wire.CheckView(lv) != nil {
		t.Fatalf("link detail: %v", err)
	}
	for _, section := range lv.Sections {
		for _, item := range section.Items {
			if item.Type == wire.ComponentLink {
				t.Fatalf("credentialed query link rendered: %+v", item)
			}
		}
	}
}

func TestPageDueFilterTimeZoneDeterminism(t *testing.T) {
	f := newPageServer(t, map[string][]task{"": pageFilterTasks()}, nil, nil)
	instant := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, filter := range []string{"overdue", "upcoming"} {
		var baseline string
		for _, zone := range []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)} {
			a := &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return instant.In(zone) }}
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DueFilter: filter})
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
	history := make([]string, 7)
	for i := range history {
		history[i] = fmt.Sprintf("off-%d-%s", i, strings.Repeat("a", 1990))
	}
	okState := pageState{Mode: "tasks", WorkspaceGID: "workspace-1", Offset: history[6], History: history[:6]}
	rawOK := ext.EncodeState(okState)
	if len(rawOK) > wire.StateMost {
		t.Fatalf("valid near-limit state length %d exceeds StateMost", len(rawOK))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: rawOK}}); err != nil {
		t.Fatalf("rejected valid near-limit state: %v", err)
	}
}

func TestActionMutationKeepsBoundedState(t *testing.T) {
	f := newPageServer(t, map[string][]task{"": pageFilterTasks()}, nil, nil)
	a := f.app(pageTestNow())
	best := -1
	for n := 2400; n <= 2900; n++ {
		st := pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", Notes: strings.Repeat("<", n)}
		if len(ext.EncodeState(st)) > wire.StateMost {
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
	st := pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", Notes: strings.Repeat("<", best)}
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

func TestMoreButtonRequiresCompleteNextHistoryState(t *testing.T) {
	var st pageState
	found := false
	for length := 1900; length <= maxOffsetBytes; length++ {
		history := make([]string, 7)
		for i := range history {
			history[i] = fmt.Sprintf("h%d", i) + strings.Repeat("a", length-2)
		}
		current := "c" + strings.Repeat("b", length-1)
		cand := pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", Offset: current, History: history}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(cand)}}); err != nil {
			continue
		}
		oldNext := cand
		oldNext.Offset = "off-2"
		if _, err := encodeViewState(oldNext); err != nil {
			continue
		}
		if _, ok := nextPageState(cand, "off-2"); ok {
			continue
		}
		st = cand
		found = true
		break
	}
	if !found {
		t.Fatal("could not construct history overflow state")
	}
	tasks := []task{{GID: "task-1", Name: "Task 1", Projects: []resource{{GID: "project-1", Name: "Reading"}}, DueOn: "2026-12-28"}}
	f := newPageServer(t, map[string][]task{st.Offset: tasks}, map[string]string{st.Offset: "off-2"}, nil)
	v, err := f.app(pageTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	tx := textsFor("en")
	sec := sectionByTitle(v, tx.tasks)
	if sec == nil || sec.More != nil {
		t.Fatalf("incomplete next history state mounted More: %+v", sec)
	}
	if findComponent(sec.Items, func(c wire.Component) bool { return c.Text == tx.nextPageUnavailable }) == nil {
		t.Fatal("incomplete next history state did not disclose unavailable next page")
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("view state exceeds StateMost: %d", len(v.State))
	}
}

func TestBoundStateFallbackUsesRootState(t *testing.T) {
	huge := strings.Repeat("x", wire.StateMost+100)
	for _, mode := range []string{"tasks", "detail", "create", "review-create"} {
		st := pageState{Mode: mode, WorkspaceGID: huge, TaskGID: huge, DraftID: "draft-1", DueFilter: "overdue", ShowMarkdown: mode == "detail", Name: "Draft", Notes: strings.Repeat("n", 500)}
		got, raw := boundStateForView(st)
		if got.Mode != "" || got.WorkspaceGID != "" || got.TaskGID != "" || raw != "{}" {
			t.Fatalf("%s fallback = %+v raw=%q, want root state", mode, got, raw)
		}
		if len(raw) > wire.StateMost {
			t.Fatalf("%s fallback raw exceeds StateMost: %d", mode, len(raw))
		}
		decoded, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
		if err != nil {
			t.Fatalf("%s fallback state rejected by readState: %v", mode, err)
		}
		if decoded.Mode != "" || decoded.WorkspaceGID != "" {
			t.Fatalf("%s fallback decoded = %+v", mode, decoded)
		}
		v := &wire.View{Title: "Root", State: raw, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentEmpty, Title: "root"}}}}}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s fallback view CheckView: %v", mode, err)
		}
	}
	// States that fit keep their mode and required workspace.
	ok, raw := boundStateForView(pageState{Mode: "tasks", WorkspaceGID: "workspace-1", WorkspaceName: "Personal", DueFilter: "overdue"})
	if ok.Mode != "tasks" || ok.WorkspaceGID != "workspace-1" || ok.DueFilter != "overdue" || raw == "{}" {
		t.Fatalf("valid state was degraded: %+v raw=%q", ok, raw)
	}
}
