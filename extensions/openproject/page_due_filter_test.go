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

type focusOpenProject struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	pages map[int][]workPackage
	byID  map[int64]workPackage
	next  map[int]bool
}

func newFocusOpenProject(t *testing.T, pages map[int][]workPackage) *focusOpenProject {
	t.Helper()
	f := &focusOpenProject{pages: pages, byID: map[int64]workPackage{}}
	for _, batch := range pages {
		for _, item := range batch {
			f.byID[item.ID] = item
		}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/hal+json")
		switch {
		case r.URL.Path == "/api/v3/users/me":
			_ = json.NewEncoder(w).Encode(currentUser{ID: 42, Name: "Reader", Login: "reader"})
		case r.URL.Path == "/api/v3/work_packages":
			page, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			elements := f.pages[page]
			var out collection[workPackage]
			out.Embedded.Elements = elements
			out.Total, out.Count, out.PageSize, out.Offset = len(elements), len(elements), workPackagePageSize, page
			hasNext := len(elements) == workPackagePageSize
			if f.next != nil {
				if v, ok := f.next[page]; ok {
					hasNext = v
				}
			}
			if hasNext {
				out.Links.NextByOffset = link{Href: "/api/v3/work_packages?offset=" + strconv.Itoa(page+1)}
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(r.URL.Path, "/api/v3/work_packages/"):
			id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/v3/work_packages/"), 10, 64)
			item, ok := f.byID[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(item)
		case r.URL.Path == "/api/v3/projects":
			items := []project{{ID: 7, Name: "Reading", Identifier: "reading", Active: true, Links: struct {
				Self link `json:"self"`
			}{Self: link{Href: "/api/v3/projects/7"}}}}
			var out collection[project]
			out.Embedded.Elements = items
			out.Total, out.Count = 1, 1
			_ = json.NewEncoder(w).Encode(out)
		case r.URL.Path == "/api/v3/types":
			items := []workType{{ID: 1, Name: "Task", IsDefault: true, IsMilestone: false, Links: struct {
				Self link `json:"self"`
			}{Self: link{Href: "/api/v3/types/1"}}}}
			var out collection[workType]
			out.Embedded.Elements = items
			out.Total, out.Count = 1, 1
			_ = json.NewEncoder(w).Encode(out)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newFocusOpenProjectItems(t *testing.T, items ...workPackage) *focusOpenProject {
	return newFocusOpenProject(t, map[int][]workPackage{1: items})
}

func (f *focusOpenProject) app(now time.Time) *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return now }}
}

func focusDecodeState(t *testing.T, raw string) pageState {
	t.Helper()
	var st pageState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("decode state %q: %v", raw, err)
	}
	return st
}

func focusSection(v *wire.View, title string) *wire.Section {
	if v == nil {
		return nil
	}
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func focusFind(items []wire.Component, pred func(wire.Component) bool) *wire.Component {
	for i := range items {
		if pred(items[i]) {
			return &items[i]
		}
	}
	return nil
}

func focusRowKeys(section *wire.Section) []string {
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

func focusAllText(v *wire.View) string {
	var b strings.Builder
	for _, section := range v.Sections {
		b.WriteString(section.Title + "\n")
		b.WriteString(section.Footer + "\n")
		for _, item := range section.Items {
			b.WriteString(item.Title + "\n" + item.Text + "\n" + item.Subtitle + "\n" + item.Detail + "\n")
			for _, choice := range item.Choices {
				b.WriteString(choice.Title + "\n")
			}
		}
	}
	return b.String()
}

func focusComponentCount(v *wire.View) int {
	n := 0
	for _, section := range v.Sections {
		n += len(section.Items)
	}
	return n
}

func focusFilterWorkPackages() []workPackage {
	return []workPackage{
		dueTestItem(1, "Overdue open", "/api/v3/projects/7", "Reading", "New", dueTestDay(-1)),
		dueTestItem(2, "Overdue closed", "/api/v3/projects/7", "Reading", "Closed", dueTestDay(-1)),
		dueTestItem(3, "Overdue done", "/api/v3/projects/7", "Reading", "Done", dueTestDay(-1)),
		dueTestItem(4, "Today open", "/api/v3/projects/7", "Reading", "New", dueTestDay(0)),
		dueTestItem(5, "Upcoming open", "/api/v3/projects/7", "Reading", "New", dueTestDay(3)),
		dueTestItem(6, "Later open", "/api/v3/projects/7", "Reading", "New", dueTestDay(10)),
		dueTestItem(7, "Undated open", "/api/v3/projects/7", "Reading", "New", ""),
	}
}

func TestWorkPackageListDueFilterAcrossLocalesVersionsAndActions(t *testing.T) {
	openprojectClearProxyEnv(t)
	f := newFocusOpenProjectItems(t, focusFilterWorkPackages()...)
	a := f.app(dueTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC"}}
			v, err := a.page(t.Context(), r, pageState{})
			if err != nil {
				t.Fatalf("%s v%d list: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			if n := focusComponentCount(v); n > wire.ItemsMost {
				t.Fatalf("%s v%d components = %d", locale, version, n)
			}
			if keys := focusRowKeys(&v.Sections[0]); len(keys) != 7 {
				t.Fatalf("%s v%d all rows = %v", locale, version, keys)
			}
			sec := focusSection(v, tx.dueFilter)
			if sec == nil {
				t.Fatalf("%s v%d missing filter section", locale, version)
			}
			active := focusFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if active == nil || !strings.Contains(active.Text, tx.allDue) || !strings.Contains(active.Text, "7") {
				t.Fatalf("%s v%d active text = %+v", locale, version, active)
			}
			if version >= minSegmentedUIVersion {
				seg := focusFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if seg == nil || seg.Name != "due" || seg.Action == nil || seg.Action.ID != "due-filter" || seg.Value != "all" {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				if len(seg.Choices) != 3 || seg.Choices[0].Value != "all" || seg.Choices[1].Value != "overdue" || seg.Choices[2].Value != "upcoming" {
					t.Fatalf("%s v%d choices = %+v", locale, version, seg.Choices)
				}
				if seg.Choices[0].Title != tx.allDue || seg.Choices[1].Title != tx.overdueDue || seg.Choices[2].Title != tx.upcomingDue {
					t.Fatalf("%s v%d choice titles = %+v", locale, version, seg.Choices)
				}
				if focusFind(sec.Items, func(c wire.Component) bool {
					return c.Action != nil && strings.HasPrefix(c.Action.ID, dueFilterActionPrefix)
				}) != nil {
					t.Fatalf("%s v%d segmented page still has colon filter buttons", locale, version)
				}
			} else {
				if focusFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
					t.Fatalf("%s v%d old app got segmented", locale, version)
				}
				for _, want := range []struct{ id, value string }{
					{"due-filter:all", "all"},
					{"due-filter:overdue", "overdue"},
					{"due-filter:upcoming", "upcoming"},
				} {
					btn := focusFind(sec.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == want.id
					})
					if btn == nil || btn.Action.Values["due"] != want.value {
						t.Fatalf("%s v%d missing button %s: %+v", locale, version, want.id, sec.Items)
					}
				}
			}
			if focusFind(sec.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-due-filter" }) != nil {
				t.Fatalf("%s v%d clear button shown without active filter", locale, version)
			}
			row := v.Sections[0].Items[0]
			if row.Action == nil {
				t.Fatalf("%s v%d row missing action", locale, version)
			}
			if version < minActionValuesUIVersion {
				if row.Action.ID != "detail:1" {
					t.Fatalf("%s v%d row action = %q, want detail:1", locale, version, row.Action.ID)
				}
			} else if row.Action.ID != "detail" || row.Action.Values["id"] != "1" {
				t.Fatalf("%s v%d row action = %+v", locale, version, row.Action)
			}

			var filtered *wire.ActionResult
			if version < minActionValuesUIVersion {
				filtered, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC", Action: "due-filter:overdue", State: v.State}})
			} else {
				filtered, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC", Action: "due-filter", State: v.State, Values: map[string]string{"due": "overdue"}}})
			}
			if err != nil || filtered.View == nil {
				t.Fatalf("%s v%d overdue filter: %v %+v", locale, version, err, filtered)
			}
			if err := wire.CheckView(filtered.View); err != nil {
				t.Fatalf("%s v%d overdue CheckView: %v", locale, version, err)
			}
			if keys := focusRowKeys(&filtered.View.Sections[0]); strings.Join(keys, ",") != "work-1" {
				t.Fatalf("%s v%d overdue rows = %v", locale, version, keys)
			}
			if st := focusDecodeState(t, filtered.View.State); st.DueFilter != "overdue" {
				t.Fatalf("%s v%d state = %+v", locale, version, st)
			}
			fsec := focusSection(filtered.View, tx.dueFilter)
			active = focusFind(fsec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if active == nil || !strings.Contains(active.Text, tx.overdueDue) || !strings.Contains(active.Text, "1") {
				t.Fatalf("%s v%d overdue active text = %+v", locale, version, active)
			}
			if focusFind(fsec.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-due-filter" }) == nil {
				t.Fatalf("%s v%d clear button missing", locale, version)
			}
			if version >= minSegmentedUIVersion {
				seg := focusFind(fsec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if seg == nil || seg.Value != "overdue" {
					t.Fatalf("%s v%d active segmented = %+v", locale, version, seg)
				}
			}

			upcomingAction := "due-filter"
			if version < minActionValuesUIVersion {
				upcomingAction = "due-filter:upcoming"
			}
			upcoming, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC", Action: upcomingAction, State: filtered.View.State, Values: map[string]string{"due": "upcoming"}}})
			if err != nil || upcoming.View == nil {
				t.Fatalf("%s v%d upcoming filter: %v %+v", locale, version, err, upcoming)
			}
			if keys := focusRowKeys(&upcoming.View.Sections[0]); strings.Join(keys, ",") != "work-4,work-5" {
				t.Fatalf("%s v%d upcoming rows = %v", locale, version, keys)
			}
			cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC", Action: "clear-due-filter", State: upcoming.View.State}})
			if err != nil || cleared.View == nil {
				t.Fatalf("%s v%d clear: %v %+v", locale, version, err, cleared)
			}
			if err := wire.CheckView(cleared.View); err != nil {
				t.Fatalf("%s v%d clear CheckView: %v", locale, version, err)
			}
			if keys := focusRowKeys(&cleared.View.Sections[0]); len(keys) != 7 {
				t.Fatalf("%s v%d cleared rows = %v", locale, version, keys)
			}
			if st := focusDecodeState(t, cleared.View.State); st.DueFilter != "" {
				t.Fatalf("%s v%d clear state = %+v", locale, version, st)
			}
			if focusFind(focusSection(cleared.View, tx.dueFilter).Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-due-filter" }) != nil {
				t.Fatalf("%s v%d clear button remained after clear", locale, version)
			}
		}
	}
}

func TestDueFilterLongTitlesUseButtonsAndColonActionIDs(t *testing.T) {
	tx := *textsFor("en")
	tx.allDue = "All work packages with any due date"
	tx.overdueDue = "Overdue work packages only please"
	tx.upcomingDue = "Upcoming work packages soon"
	for _, tc := range []struct {
		version int
		wantID  string
	}{
		{1, "due-filter:all"},
		{2, "due-filter:all"},
		{3, "due-filter:all"},
		{4, "due-filter"},
		{6, "due-filter"},
	} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: tc.version}}
		sec := dueFilterSection(r, &tx, "", 5)
		if got := focusFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }); got != nil {
			t.Fatalf("v%d long titles must use buttons, got segmented %+v", tc.version, got)
		}
		btn := focusFind(sec.Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.Values["due"] == "all"
		})
		if btn == nil || btn.Action.ID != tc.wantID {
			t.Fatalf("v%d all button = %+v, want id %q", tc.version, btn, tc.wantID)
		}
	}
	short := textsFor("en")
	for _, tc := range []struct {
		version  int
		segments bool
	}{{1, false}, {2, true}, {3, true}, {4, true}, {6, true}} {
		sec := dueFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: tc.version}}, short, "", 0)
		if got := focusFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }); (got != nil) != tc.segments {
			t.Fatalf("short v%d segmented = %v, want %v", tc.version, got != nil, tc.segments)
		}
	}
}

func TestDueFilterPreservedAcrossDetailCreateAndBack(t *testing.T) {
	openprojectClearProxyEnv(t)
	f := newFocusOpenProjectItems(t, focusFilterWorkPackages()...)
	a := f.app(dueTestNow())

	listView, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{DueFilter: "overdue"})
	if err != nil {
		t.Fatal(err)
	}
	if keys := focusRowKeys(&listView.Sections[0]); strings.Join(keys, ",") != "work-1" {
		t.Fatalf("filtered rows = %v", keys)
	}
	row := listView.Sections[0].Items[0]
	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: row.Action.ID, State: listView.State, Values: row.Action.Values}})
	if err != nil || detail.View == nil {
		t.Fatalf("detail: %v %+v", err, detail)
	}
	if err := wire.CheckView(detail.View); err != nil {
		t.Fatal(err)
	}
	if st := focusDecodeState(t, detail.View.State); st.Mode != "detail" || st.WorkID != 1 || st.DueFilter != "overdue" {
		t.Fatalf("detail state = %+v", st)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "back", State: detail.View.State}})
	if err != nil || back.View == nil {
		t.Fatalf("back from detail: %v %+v", err, back)
	}
	if st := focusDecodeState(t, back.View.State); st.Mode != "" || st.DueFilter != "overdue" {
		t.Fatalf("back from detail state = %+v", st)
	}
	if keys := focusRowKeys(&back.View.Sections[0]); strings.Join(keys, ",") != "work-1" {
		t.Fatalf("back from detail rows = %v", keys)
	}

	upcomingView, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{DueFilter: "upcoming"})
	if err != nil {
		t.Fatal(err)
	}
	createBtn := focusFind(upcomingView.Sections[len(upcomingView.Sections)-1].Items, func(c wire.Component) bool {
		return c.Action != nil && c.Action.ID == "projects"
	})
	if createBtn == nil || createBtn.Action.Push == nil {
		t.Fatalf("create push missing: %+v", upcomingView.Sections)
	}
	if push := focusDecodeState(t, createBtn.Action.Push.State); push.Mode != "projects" || push.DueFilter != "upcoming" {
		t.Fatalf("projects push state = %+v", push)
	}
	projects, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "projects", State: upcomingView.State}})
	if err != nil || projects.View == nil {
		t.Fatalf("projects: %v %+v", err, projects)
	}
	if err := wire.CheckView(projects.View); err != nil {
		t.Fatal(err)
	}
	if st := focusDecodeState(t, projects.View.State); st.Mode != "projects" || st.DueFilter != "upcoming" {
		t.Fatalf("projects state = %+v", st)
	}
	projRow := focusFind(projects.View.Sections[0].Items, func(c wire.Component) bool {
		return c.Action != nil && c.Action.ID == "create"
	})
	if projRow == nil {
		t.Fatalf("project row missing: %+v", projects.View.Sections[0].Items)
	}
	create, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "create", State: projects.View.State, Values: projRow.Action.Values}})
	if err != nil || create.View == nil {
		t.Fatalf("create: %v %+v", err, create)
	}
	if st := focusDecodeState(t, create.View.State); st.Mode != "create" || st.ProjectHref != "/api/v3/projects/7" || st.TypeHref != "/api/v3/types/1" || st.DueFilter != "upcoming" || st.DraftID == "" {
		t.Fatalf("create state = %+v", st)
	}
	backCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "back", State: create.View.State}})
	if err != nil || backCreate.View == nil {
		t.Fatalf("back from create: %v %+v", err, backCreate)
	}
	if st := focusDecodeState(t, backCreate.View.State); st.Mode != "" || st.DueFilter != "upcoming" {
		t.Fatalf("back from create state = %+v", st)
	}
	if keys := focusRowKeys(&backCreate.View.Sections[0]); strings.Join(keys, ",") != "work-4,work-5" {
		t.Fatalf("back from create rows = %v", keys)
	}

	oldList, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC"}}, pageState{DueFilter: "overdue"})
	if err != nil {
		t.Fatal(err)
	}
	oldRow := oldList.Sections[0].Items[0]
	if oldRow.Action == nil || oldRow.Action.ID != "detail:1" {
		t.Fatalf("old row action = %+v", oldRow.Action)
	}
	oldDetail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC", Action: oldRow.Action.ID, State: oldList.State}})
	if err != nil || oldDetail.View == nil {
		t.Fatalf("old detail: %v %+v", err, oldDetail)
	}
	if st := focusDecodeState(t, oldDetail.View.State); st.DueFilter != "overdue" || st.WorkID != 1 {
		t.Fatalf("old detail state = %+v", st)
	}
	oldProjects, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC"}}, pageState{Mode: "projects", DueFilter: "upcoming"})
	if err != nil {
		t.Fatal(err)
	}
	oldProjectRow := oldProjects.Sections[0].Items[0]
	if oldProjectRow.Action == nil || oldProjectRow.Action.ID != "create:7:1" {
		t.Fatalf("old project row action = %+v", oldProjectRow.Action)
	}
	oldCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC", Action: oldProjectRow.Action.ID, State: oldProjects.State}})
	if err != nil || oldCreate.View == nil {
		t.Fatalf("old create action: %v %+v", err, oldCreate)
	}
	if st := focusDecodeState(t, oldCreate.View.State); st.Mode != "create" || st.ProjectHref != "/api/v3/projects/7" || st.TypeHref != "/api/v3/types/1" || st.DueFilter != "upcoming" || st.DraftID == "" {
		t.Fatalf("old create state = %+v", st)
	}
}

func TestDueFilterActionErrors(t *testing.T) {
	openprojectClearProxyEnv(t)
	f := newFocusOpenProjectItems(t, focusFilterWorkPackages()...)
	a := f.app(dueTestNow())
	listState := ext.EncodeState(pageState{})
	detailState := ext.EncodeState(pageState{Mode: "detail", WorkID: 1})
	projectsState := ext.EncodeState(pageState{Mode: "projects"})
	cases := []struct {
		action string
		state  string
		values map[string]string
	}{
		{"due-filter", detailState, map[string]string{"due": "overdue"}},
		{"due-filter", listState, map[string]string{"due": "later"}},
		{"due-filter:later", listState, nil},
		{"clear-due-filter", detailState, nil},
		{"detail:bad", listState, nil},
		{"detail:0", listState, nil},
		{"detail:1", detailState, nil},
		{"detail", detailState, map[string]string{"id": "1"}},
		{"more:0", listState, nil},
		{"more:3", listState, nil},
		{"more:abc", listState, nil},
		{"more", detailState, map[string]string{"offset": "1"}},
		{"more:1", detailState, nil},
		{"markdown", listState, nil},
		{"markdown", projectsState, nil},
	}
	for _, tc := range cases {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: tc.action, State: tc.state, Values: tc.values}}); err == nil {
			t.Errorf("action %q state %s values %v was accepted", tc.action, tc.state, tc.values)
		}
	}
	// Base more action with a value uses the next page; detail markdown toggles.
	more, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "more", State: listState, Values: map[string]string{"offset": "2"}}})
	if err != nil || more.View == nil {
		t.Fatalf("valid more action failed: %v %+v", err, more)
	}
	if st := focusDecodeState(t, more.View.State); st.Offset != 2 {
		t.Fatalf("more state = %+v", st)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "markdown", State: detailState}}); err != nil {
		t.Errorf("valid markdown toggle failed: %v", err)
	}
}

func TestStateDegradationPreservesCorePayloadAndFallbackRoot(t *testing.T) {
	openprojectClearProxyEnv(t)
	f := newFocusOpenProjectItems(t, focusFilterWorkPackages()...)
	a := f.app(dueTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}

	// A state whose optional display field overflows still degrades and
	// preserves navigation and identity.
	detailHuge := pageState{Mode: "detail", WorkID: 1, ProjectName: strings.Repeat("N", maxSubjectChars), DueFilter: "overdue", ShowMarkdown: true, Description: strings.Repeat("D", wire.StateMost)}
	bound, raw := boundStateForView(detailHuge)
	if len(raw) > wire.StateMost || bound.Mode != "detail" || bound.WorkID != 1 {
		t.Fatalf("detail degraded = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded detail state rejected: %v", err)
	}
	detailView, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(detailView) != nil {
		t.Fatalf("next detail page: %v %v", err, wire.CheckView(detailView))
	}

	// Navigation fields are trimmed in order before falling back.
	navHuge := pageState{Mode: "", Offset: 2, Next: 3, DueFilter: "overdue", ProjectName: strings.Repeat("N", wire.StateMost)}
	bound, raw = boundStateForView(navHuge)
	if len(raw) > wire.StateMost {
		t.Fatalf("list degraded raw=%d", len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded list state rejected: %v", err)
	}
	if bound.Mode != "" {
		t.Fatalf("list degraded mode = %q", bound.Mode)
	}
	listView, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(listView) != nil {
		t.Fatalf("next list page: %v %v", err, wire.CheckView(listView))
	}

	// Create and review-create keep the core pending write payload when only
	// display or navigation fields overflow.
	createDisplay := pageState{Mode: "create", ProjectHref: "/api/v3/projects/7", ProjectName: strings.Repeat("字", maxSubjectChars), TypeHref: "/api/v3/types/1", TypeName: strings.Repeat("字", maxSubjectChars), DraftID: "draft-1", Description: strings.Repeat("D", 15000), DueFilter: "overdue", Next: 3, Offset: 2}
	bound, raw = boundStateForView(createDisplay)
	if len(raw) > wire.StateMost || bound.Mode != "create" || bound.ProjectHref != "/api/v3/projects/7" || bound.TypeHref != "/api/v3/types/1" || bound.DraftID != "draft-1" || bound.Description != createDisplay.Description || bound.ProjectName != "" || bound.TypeName != "" {
		t.Fatalf("create display degradation = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded create state rejected: %v", err)
	}
	createView, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(createView) != nil {
		t.Fatalf("create view after degradation: %v %v", err, wire.CheckView(createView))
	}

	reviewCreateDisplay := pageState{Mode: "review-create", ProjectHref: "/api/v3/projects/7", ProjectName: strings.Repeat("字", maxSubjectChars), TypeHref: "/api/v3/types/1", TypeName: strings.Repeat("字", maxSubjectChars), DraftID: "draft-1", Subject: "Keep title", Description: strings.Repeat("D", 15000), StartDate: "2026-11-10", DueDate: "2026-11-30", DueFilter: "overdue"}
	bound, raw = boundStateForView(reviewCreateDisplay)
	if len(raw) > wire.StateMost || bound.Mode != "review-create" || bound.Subject != "Keep title" || bound.Description != reviewCreateDisplay.Description || bound.ProjectHref != "/api/v3/projects/7" || bound.TypeHref != "/api/v3/types/1" || bound.DraftID != "draft-1" || bound.StartDate != "2026-11-10" || bound.DueDate != "2026-11-30" {
		t.Fatalf("review-create display degradation = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded review-create state rejected: %v", err)
	}
	reviewView, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(reviewView) != nil {
		t.Fatalf("review-create view: %v %v", err, wire.CheckView(reviewView))
	}

	// A core payload that still exceeds StateMost falls back to the empty root
	// state rather than silently dropping the user's pending fields.
	reviewHugeCore := pageState{Mode: "review-create", ProjectHref: "/api/v3/projects/7", TypeHref: "/api/v3/types/1", DraftID: "draft-1", Subject: strings.Repeat("题", maxSubjectChars), Description: strings.Repeat("详", 30000)}
	if bound, raw := boundStateForView(reviewHugeCore); raw != "{}" || bound != (pageState{}) {
		t.Fatalf("oversized review core = %+v raw=%q, want root state", bound, raw)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: "{}"}}); err != nil {
		t.Fatalf("root fallback state rejected: %v", err)
	}
	rootView, err := a.page(t.Context(), r, pageState{})
	if err != nil || wire.CheckView(rootView) != nil {
		t.Fatalf("root page after fallback: %v %v", err, wire.CheckView(rootView))
	}

	// Missing mode identity never falls back to an invalid state.
	for name, st := range map[string]pageState{
		"detail missing id":    {Mode: "detail", DueFilter: "overdue"},
		"create missing type":  {Mode: "create", ProjectHref: "/api/v3/projects/7", DraftID: "d1"},
		"create missing draft": {Mode: "create", ProjectHref: "/api/v3/projects/7", TypeHref: "/api/v3/types/1"},
		"review missing links": {Mode: "review-create", DraftID: "d1", Subject: "x"},
	} {
		if _, raw := boundStateForView(st); raw != "{}" {
			t.Fatalf("%s state = %q, want {}", name, raw)
		}
	}
}

func TestReadStateRejectsInvalidFilterAndMarkdownState(t *testing.T) {
	for _, raw := range []string{
		`{"m":"","f":"all"}`,
		`{"m":"","x":true}`,
		`{"m":"detail","i":42,"f":"later"}`,
		`{"m":"create","x":true}`,
		`{"m":"","o":1,"g":99}`,
		strings.Repeat("x", wire.StateMost+1),
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
			t.Errorf("readState accepted invalid state %q", raw[:min(len(raw), 80)])
		}
	}
	for _, raw := range []string{
		`{"m":"","f":"overdue"}`,
		`{"m":"detail","i":42,"x":true}`,
		`{"m":"","o":1,"g":2}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Errorf("readState rejected valid state %q: %v", raw, err)
		}
	}
}

func TestMoreMountedOnlyWhenNextStateFits(t *testing.T) {
	openprojectClearProxyEnv(t)
	page1 := make([]workPackage, workPackagePageSize)
	for i := range page1 {
		page1[i] = dueTestItem(int64(i+1), "Work package", "/api/v3/projects/7", "Reading", "New", dueTestDay(10))
	}
	extra := dueTestItem(1001, "Extra", "/api/v3/projects/7", "Reading", "New", dueTestDay(10))
	f := newFocusOpenProject(t, map[int][]workPackage{1: page1, 2: {extra}})
	a := f.app(dueTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}

	// Find a state that fits while its next page state does not: the full
	// state is trimmed to its description, which sits just under the limit.
	var tight pageState
	for k := 1; k < wire.StateMost; k++ {
		cand := pageState{Description: strings.Repeat("D", k)}
		if _, err := encodeViewState(cand); err != nil {
			continue
		}
		cur := cand
		cur.Next = 2
		raw, err := encodeViewState(cur)
		if err != nil {
			continue
		}
		next := cur
		next.Offset, next.Next = 2, 3
		if _, err := encodeViewState(next); err != nil {
			tight = cand
			_ = raw
			break
		}
	}
	if tight.Description == "" {
		t.Fatal("could not find a state that fits while its next page state does not")
	}
	v, err := a.page(t.Context(), r, tight)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatalf("More mounted with oversized next state: %+v", v.Sections[0].More)
	}

	normal, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(normal); err != nil {
		t.Fatal(err)
	}
	if normal.Sections[0].More == nil {
		t.Fatal("More missing when next state fits")
	}
	if normal.Sections[0].More.Action.ID != "more" || normal.Sections[0].More.Action.Values["offset"] != "2" {
		t.Fatalf("new app more action = %+v", normal.Sections[0].More.Action)
	}
	old, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC"}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if old.Sections[0].More == nil || old.Sections[0].More.Action.ID != "more:2" {
		t.Fatalf("old app more action = %+v", old.Sections[0].More)
	}
	oldMore, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC", Action: "more:2", State: old.State}})
	if err != nil || oldMore.View == nil || len(focusRowKeys(&oldMore.View.Sections[0])) != workPackagePageSize+1 || oldMore.View.Sections[0].More != nil {
		t.Fatalf("old more action: %v %+v", err, oldMore)
	}
}

func TestSparseZeroMatchAndLoadingCapHonest(t *testing.T) {
	openprojectClearProxyEnv(t)
	tx := textsFor("en")
	later := make([]workPackage, workPackagePageSize)
	for i := range later {
		later[i] = dueTestItem(int64(i+1), "Later", "/api/v3/projects/7", "Reading", "New", dueTestDay(10))
	}
	sparse := newFocusOpenProject(t, map[int][]workPackage{1: later, 2: {dueTestItem(1001, "Late overdue", "/api/v3/projects/7", "Reading", "New", dueTestDay(-1))}})
	a := sparse.app(dueTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}
	st := pageState{DueFilter: "overdue"}
	v, err := a.page(t.Context(), r, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(focusRowKeys(&v.Sections[0])) != 0 {
		t.Fatalf("sparse filtered rows = %v", focusRowKeys(&v.Sections[0]))
	}
	text := focusAllText(v)
	if !strings.Contains(text, tx.noDueMatches) || !strings.Contains(text, tx.noDueMatchesMorePages) {
		t.Fatalf("sparse zero match disclosure missing:\n%s", text)
	}
	if strings.Contains(text, "Showing only the first") || strings.Contains(text, "Only the first") {
		t.Fatalf("sparse zero match falsely reported truncation:\n%s", text)
	}
	if v.Sections[0].More == nil {
		t.Fatalf("sparse zero match missing More: %+v", v.Sections[0].More)
	}
	more, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: v.Sections[0].More.Action.ID, State: v.State, Values: v.Sections[0].More.Action.Values}})
	if err != nil || more.View == nil {
		t.Fatalf("more: %v %+v", err, more)
	}
	if keys := focusRowKeys(&more.View.Sections[0]); strings.Join(keys, ",") != "work-1001" {
		t.Fatalf("rows after more = %v", keys)
	}
	if more.View.Sections[0].More != nil {
		t.Fatal("last page still offered more")
	}

	capPages := map[int][]workPackage{}
	for p := 1; p <= 5; p++ {
		batch := make([]workPackage, workPackagePageSize)
		for i := range batch {
			batch[i] = dueTestItem(int64((p-1)*workPackagePageSize+i+1), "Later", "/api/v3/projects/7", "Reading", "New", dueTestDay(10))
		}
		capPages[p] = batch
	}
	capped := newFocusOpenProject(t, capPages).app(dueTestNow())
	cv, err := capped.page(t.Context(), r, pageState{Offset: 5, DueFilter: "overdue"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(cv); err != nil {
		t.Fatal(err)
	}
	if cv.Sections[0].More != nil {
		t.Fatal("capped filtered view offered more")
	}
	ctext := focusAllText(cv)
	if !strings.Contains(ctext, fmt.Sprintf(tx.filteredTruncated, 250)) {
		t.Fatalf("filtered cap disclosure missing:\n%s", ctext)
	}
	if strings.Contains(ctext, tx.noDueMatchesMorePages) {
		t.Fatalf("capped filtered view claimed more loadable pages:\n%s", ctext)
	}
	nf, err := capped.page(t.Context(), r, pageState{Offset: 5})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(nf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(focusAllText(nf), fmt.Sprintf(tx.listTruncated, 250)) {
		t.Fatalf("unfiltered cap disclosure missing:\n%s", focusAllText(nf))
	}

	short := newFocusOpenProject(t, map[int][]workPackage{1: later[:10]}).app(dueTestNow())
	sv, err := short.page(t.Context(), r, st)
	if err != nil {
		t.Fatal(err)
	}
	stext := focusAllText(sv)
	if !strings.Contains(stext, tx.noDueMatches) || strings.Contains(stext, tx.noDueMatchesMorePages) || strings.Contains(stext, fmt.Sprintf(tx.filteredTruncated, 10)) {
		t.Fatalf("short zero match disclosure wrong:\n%s", stext)
	}
	if sv.Sections[0].More != nil {
		t.Fatal("short zero match offered more")
	}

	partial := make([]workPackage, 10)
	for i := range partial {
		partial[i] = dueTestItem(int64(i+1), "Later", "/api/v3/projects/7", "Reading", "New", dueTestDay(10))
	}
	partial[0] = dueTestItem(1, "Partial overdue", "/api/v3/projects/7", "Reading", "New", dueTestDay(-1))
	pv, err := newFocusOpenProjectItems(t, partial...).app(dueTestNow()).page(t.Context(), r, st)
	if err != nil {
		t.Fatal(err)
	}
	if keys := focusRowKeys(&pv.Sections[0]); strings.Join(keys, ",") != "work-1" {
		t.Fatalf("partial rows = %v", keys)
	}
	ptext := focusAllText(pv)
	if strings.Contains(ptext, fmt.Sprintf(tx.filteredTruncated, 10)) || strings.Contains(ptext, "Showing only the first") {
		t.Fatalf("partial match falsely reported truncation:\n%s", ptext)
	}
	if active := focusFind(focusSection(pv, tx.dueFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentText }); active == nil || !strings.Contains(active.Text, "1") {
		t.Fatalf("partial active text = %+v", active)
	}
	if utf8.RuneCountInString(tx.upcomingDue) > maxSegmentedTitleRunes {
		t.Fatal("segmented title too long")
	}
}
