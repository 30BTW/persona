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

type focusClickUp struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	pages map[int][]task
	byID  map[string]task
}

func newFocusClickUp(t *testing.T, pages map[int][]task) *focusClickUp {
	t.Helper()
	f := &focusClickUp{pages: pages, byID: map[string]task{}}
	for _, batch := range pages {
		for _, item := range batch {
			f.byID[item.ID] = item
		}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"user": user{ID: 42, Username: "reader"}})
		case r.URL.Path == "/team":
			_ = json.NewEncoder(w).Encode(teamPage{Teams: []team{{ID: "team-1", Name: "Personal"}}})
		case r.URL.Path == "/team/team-1/space":
			_ = json.NewEncoder(w).Encode(map[string]any{"spaces": []map[string]string{{"id": "space-1", "name": "Knowledge"}}})
		case r.URL.Path == "/space/space-1/list":
			_ = json.NewEncoder(w).Encode(listPage{Lists: []taskList{{ID: "list-1", Name: "Reading"}}})
		case r.URL.Path == "/team/team-1/task":
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			_ = json.NewEncoder(w).Encode(taskPage{Tasks: f.pages[page]})
		case strings.HasPrefix(r.URL.Path, "/task/"):
			id := strings.TrimPrefix(r.URL.Path, "/task/")
			item, ok := f.byID[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(item)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newFocusClickUpTasks(t *testing.T, tasks ...task) *focusClickUp {
	return newFocusClickUp(t, map[int][]task{0: tasks})
}

func (f *focusClickUp) app(now time.Time) *app {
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

func focusFilterTasks() []task {
	return []task{
		dueTestItem("overdue-open", "Overdue open", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "open"),
		dueTestItem("overdue-closed", "Overdue closed", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "closed"),
		dueTestItem("overdue-done", "Overdue done", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "done"),
		dueTestItem("today-open", "Today open", "list-1", "Reading", dueTestDueMS(0, 9, 0), "open"),
		dueTestItem("upcoming-open", "Upcoming open", "list-1", "Reading", dueTestDueMS(3, 9, 0), "open"),
		dueTestItem("later-open", "Later open", "list-1", "Reading", dueTestDueMS(10, 9, 0), "open"),
		dueTestItem("undated-open", "Undated open", "list-1", "Reading", "", "open"),
	}
}

func TestTaskListDueFilterAcrossLocalesVersionsAndActions(t *testing.T) {
	clickupClearProxyEnv(t)
	f := newFocusClickUpTasks(t, focusFilterTasks()...)
	a := f.app(dueTestNow())
	baseState := pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC"}}
			v, err := a.page(t.Context(), r, baseState)
			if err != nil {
				t.Fatalf("%s v%d tasks: %v", locale, version, err)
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
			// Row actions use colon-suffixed ids before UI version 4.
			row := v.Sections[0].Items[0]
			if row.Action == nil {
				t.Fatalf("%s v%d row missing action", locale, version)
			}
			if version < minActionValuesUIVersion {
				if row.Action.ID != "detail:overdue-open" {
					t.Fatalf("%s v%d row action = %q, want detail:overdue-open", locale, version, row.Action.ID)
				}
			} else if row.Action.ID != "detail" || row.Action.Values["id"] != "overdue-open" {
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
			if keys := focusRowKeys(&filtered.View.Sections[0]); strings.Join(keys, ",") != "task-overdue-open" {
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
			if keys := focusRowKeys(&upcoming.View.Sections[0]); strings.Join(keys, ",") != "task-today-open,task-upcoming-open" {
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
	tx.allDue = "All tasks with any due date"
	tx.overdueDue = "Overdue tasks only please"
	tx.upcomingDue = "Upcoming tasks soon"
	for _, tc := range []struct {
		version  int
		wantID   string
		segments bool
	}{
		{1, "due-filter:all", false},
		{2, "due-filter:all", false},
		{3, "due-filter:all", false},
		{4, "due-filter", false},
		{6, "due-filter", false},
	} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: tc.version}}
		sec := dueFilterSection(r, &tx, "", 5)
		if got := focusFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }); (got != nil) != tc.segments {
			t.Fatalf("v%d segmented = %v, want %v", tc.version, got != nil, tc.segments)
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
	clickupClearProxyEnv(t)
	f := newFocusClickUpTasks(t, focusFilterTasks()...)
	a := f.app(dueTestNow())
	tx := textsFor("en")

	tasksView, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", DueFilter: "overdue"})
	if err != nil {
		t.Fatal(err)
	}
	if keys := focusRowKeys(&tasksView.Sections[0]); strings.Join(keys, ",") != "task-overdue-open" {
		t.Fatalf("filtered rows = %v", keys)
	}
	// Detail row action carries the value for new apps.
	row := tasksView.Sections[0].Items[0]
	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: row.Action.ID, State: tasksView.State, Values: row.Action.Values}})
	if err != nil || detail.View == nil {
		t.Fatalf("detail: %v %+v", err, detail)
	}
	if st := focusDecodeState(t, detail.View.State); st.Mode != "detail" || st.TeamID != "team-1" || st.TaskID != "overdue-open" || st.DueFilter != "overdue" {
		t.Fatalf("detail state = %+v", st)
	}
	editBtn := focusFind(detail.View.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "edit" })
	if editBtn == nil || editBtn.Action.Push == nil {
		t.Fatalf("edit push missing: %+v", detail.View.Sections[0].Items)
	}
	if push := focusDecodeState(t, editBtn.Action.Push.State); push.Mode != "edit" || push.TaskID != "overdue-open" || push.DueFilter != "overdue" {
		t.Fatalf("edit push state = %+v", push)
	}
	backFromEdit, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "back", State: editBtn.Action.Push.State}})
	if err != nil || backFromEdit.View == nil {
		t.Fatalf("back from edit: %v %+v", err, backFromEdit)
	}
	if st := focusDecodeState(t, backFromEdit.View.State); st.Mode != "tasks" || st.DueFilter != "overdue" {
		t.Fatalf("back from edit state = %+v", st)
	}
	if keys := focusRowKeys(&backFromEdit.View.Sections[0]); strings.Join(keys, ",") != "task-overdue-open" {
		t.Fatalf("back from edit rows = %v", keys)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "back", State: detail.View.State}})
	if err != nil || back.View == nil {
		t.Fatalf("back from detail: %v %+v", err, back)
	}
	if st := focusDecodeState(t, back.View.State); st.Mode != "tasks" || st.DueFilter != "overdue" {
		t.Fatalf("back from detail state = %+v", st)
	}
	if keys := focusRowKeys(&back.View.Sections[0]); strings.Join(keys, ",") != "task-overdue-open" {
		t.Fatalf("back from detail rows = %v", keys)
	}

	// Create flow keeps the filter through spaces, lists, create and back.
	upcomingTasks, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}, pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", DueFilter: "upcoming"})
	if err != nil {
		t.Fatal(err)
	}
	createBtn := focusFind(upcomingTasks.Sections[len(upcomingTasks.Sections)-1].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "spaces" })
	if createBtn == nil || createBtn.Action.Push == nil {
		t.Fatalf("create push missing: %+v", upcomingTasks.Sections)
	}
	if push := focusDecodeState(t, createBtn.Action.Push.State); push.Mode != "spaces" || push.TeamID != "team-1" || push.DueFilter != "upcoming" {
		t.Fatalf("create push state = %+v", push)
	}
	spaces, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "spaces", State: upcomingTasks.State}})
	if err != nil || spaces.View == nil {
		t.Fatalf("spaces: %v %+v", err, spaces)
	}
	if st := focusDecodeState(t, spaces.View.State); st.Mode != "spaces" || st.DueFilter != "upcoming" {
		t.Fatalf("spaces state = %+v", st)
	}
	spaceRow := focusFind(spaces.View.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "lists" })
	if spaceRow == nil {
		t.Fatalf("spaces row missing")
	}
	lists, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "lists", State: spaces.View.State, Values: spaceRow.Action.Values}})
	if err != nil || lists.View == nil {
		t.Fatalf("lists: %v %+v", err, lists)
	}
	if st := focusDecodeState(t, lists.View.State); st.Mode != "lists" || st.DueFilter != "upcoming" {
		t.Fatalf("lists state = %+v", st)
	}
	listRow := focusFind(lists.View.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "create" })
	if listRow == nil {
		t.Fatalf("lists row missing")
	}
	create, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "create", State: lists.View.State, Values: listRow.Action.Values}})
	if err != nil || create.View == nil {
		t.Fatalf("create: %v %+v", err, create)
	}
	if st := focusDecodeState(t, create.View.State); st.Mode != "create" || st.TeamID != "team-1" || st.ListID != "list-1" || st.DueFilter != "upcoming" || !validDraftID(st.DraftID) {
		t.Fatalf("create state = %+v", st)
	}
	backFromCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "back", State: create.View.State}})
	if err != nil || backFromCreate.View == nil {
		t.Fatalf("back from create: %v %+v", err, backFromCreate)
	}
	if st := focusDecodeState(t, backFromCreate.View.State); st.Mode != "tasks" || st.DueFilter != "upcoming" {
		t.Fatalf("back from create state = %+v", st)
	}
	if keys := focusRowKeys(&backFromCreate.View.Sections[0]); strings.Join(keys, ",") != "task-today-open,task-upcoming-open" {
		t.Fatalf("back from create rows = %v", keys)
	}
	_ = tx

	// Old app detail action id keeps the filter too.
	oldTasks, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC"}}, pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", DueFilter: "overdue"})
	if err != nil {
		t.Fatal(err)
	}
	oldRow := oldTasks.Sections[0].Items[0]
	if oldRow.Action == nil || oldRow.Action.ID != "detail:overdue-open" {
		t.Fatalf("old row action = %+v", oldRow.Action)
	}
	oldDetail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC", Action: oldRow.Action.ID, State: oldTasks.State}})
	if err != nil || oldDetail.View == nil {
		t.Fatalf("old detail: %v %+v", err, oldDetail)
	}
	if st := focusDecodeState(t, oldDetail.View.State); st.DueFilter != "overdue" || st.TaskID != "overdue-open" {
		t.Fatalf("old detail state = %+v", st)
	}
}

func TestDueFilterActionErrors(t *testing.T) {
	clickupClearProxyEnv(t)
	f := newFocusClickUpTasks(t, focusFilterTasks()...)
	a := f.app(dueTestNow())
	tasksState := ext.EncodeState(pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal"})
	spacesState := ext.EncodeState(pageState{Mode: "spaces", TeamID: "team-1", TeamName: "Personal"})
	detailState := ext.EncodeState(pageState{Mode: "detail", TeamID: "team-1", TaskID: "overdue-open"})
	cases := []struct {
		action string
		state  string
		values map[string]string
	}{
		{"due-filter", spacesState, map[string]string{"due": "overdue"}},
		{"due-filter", tasksState, map[string]string{"due": "later"}},
		{"due-filter:later", tasksState, nil},
		{"clear-due-filter", spacesState, nil},
		{"detail:bad/id", tasksState, nil},
		{"detail:overdue-open", spacesState, nil},
		{"more:0", tasksState, nil},
		{"more:2", tasksState, nil},
		{"more:abc", tasksState, nil},
		{"markdown", tasksState, nil},
		{"markdown", spacesState, nil},
		{"more", tasksState, map[string]string{"page": "9"}},
		{"detail", detailState, map[string]string{"id": "task-1"}},
		{"more", detailState, map[string]string{"page": "1"}},
		{"more:1", detailState, nil},
		{"more", spacesState, map[string]string{"page": "1"}},
	}
	for _, tc := range cases {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: tc.action, State: tc.state, Values: tc.values}}); err == nil {
			t.Errorf("action %q state %s values %v was accepted", tc.action, tc.state, tc.values)
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "markdown", State: detailState}}); err != nil {
		t.Errorf("valid markdown toggle failed: %v", err)
	}
}

func TestStateDegradationPreservesIdentityAndFallbackRoot(t *testing.T) {
	clickupClearProxyEnv(t)
	f := newFocusClickUpTasks(t, focusFilterTasks()...)
	a := f.app(dueTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}

	tasksHuge := pageState{Mode: "tasks", TeamID: "team-1", TeamName: strings.Repeat("N", wire.StateMost), DueFilter: "overdue"}
	bound, raw := boundStateForView(tasksHuge)
	if len(raw) > wire.StateMost || bound.Mode != "tasks" || bound.TeamID != "team-1" || bound.TeamName != "" {
		t.Fatalf("tasks degraded = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded tasks state rejected: %v", err)
	}
	nextTasks, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(nextTasks) != nil {
		t.Fatalf("next tasks page: %v %v", err, wire.CheckView(nextTasks))
	}

	detailHuge := pageState{Mode: "detail", TeamID: "team-1", TeamName: strings.Repeat("N", wire.StateMost), TaskID: "overdue-open", DueFilter: "overdue", ShowMarkdown: true}
	bound, raw = boundStateForView(detailHuge)
	if len(raw) > wire.StateMost || bound.Mode != "detail" || bound.TeamID != "team-1" || bound.TaskID != "overdue-open" || bound.TeamName != "" || bound.ShowMarkdown {
		t.Fatalf("detail degraded = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded detail state rejected: %v", err)
	}
	nextDetail, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(nextDetail) != nil {
		t.Fatalf("next detail page: %v %v", err, wire.CheckView(nextDetail))
	}

	createHuge := pageState{Mode: "create", TeamID: "team-1", ListID: "list-1", DraftID: "draft-1", Name: "Draft", Description: strings.Repeat("详", 30000)}
	bound, raw = boundStateForView(createHuge)
	if raw != "{}" || bound.Mode != "" || bound.Description != "" {
		t.Fatalf("oversized create draft = %+v raw=%q, want root state", bound, raw)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("fallback create state rejected: %v", err)
	}
	createView, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(createView) != nil {
		t.Fatalf("next root page after create fallback: %v %v", err, wire.CheckView(createView))
	}

	reviewCreateDisplay := pageState{Mode: "review-create", TeamID: "team-1", ListID: "list-1", DraftID: "draft-1", Name: "Keep title", Description: "Keep body", TeamName: strings.Repeat("N", wire.StateMost)}
	bound, raw = boundStateForView(reviewCreateDisplay)
	if len(raw) > wire.StateMost || bound.Mode != "review-create" || bound.Name != "Keep title" || bound.Description != "Keep body" || bound.TeamName != "" {
		t.Fatalf("review-create display degradation = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded review-create state rejected: %v", err)
	}
	reviewCreateView, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(reviewCreateView) != nil {
		t.Fatalf("review-create view: %v %v", err, wire.CheckView(reviewCreateView))
	}
	reviewCreateHuge := pageState{Mode: "review-create", TeamID: "team-1", ListID: "list-1", DraftID: "draft-1", Name: strings.Repeat("题", 500), Description: strings.Repeat("详", 30000)}
	if _, raw := boundStateForView(reviewCreateHuge); raw != "{}" {
		t.Fatalf("oversized review-create core = %q, want {}", raw)
	}

	reviewEditDisplay := pageState{Mode: "review-edit", TeamID: "team-1", TaskID: "task-1", DraftID: "draft-1", Status: "in progress", TeamName: strings.Repeat("N", wire.StateMost)}
	bound, raw = boundStateForView(reviewEditDisplay)
	if len(raw) > wire.StateMost || bound.Mode != "review-edit" || bound.Status != "in progress" || bound.TeamName != "" {
		t.Fatalf("review-edit display degradation = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded review-edit state rejected: %v", err)
	}
	reviewEditView, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(reviewEditView) != nil {
		t.Fatalf("review-edit view: %v %v", err, wire.CheckView(reviewEditView))
	}
	reviewEditHuge := pageState{Mode: "review-edit", TeamID: "team-1", TaskID: "task-1", DraftID: "draft-1", Status: strings.Repeat("s", wire.StateMost)}
	if _, raw := boundStateForView(reviewEditHuge); raw != "{}" {
		t.Fatalf("oversized review-edit core = %q, want {}", raw)
	}

	listsHuge := pageState{Mode: "lists", TeamID: "team-1", SpaceID: "space-1", SpaceName: strings.Repeat("N", wire.StateMost)}
	bound, raw = boundStateForView(listsHuge)
	if len(raw) > wire.StateMost || bound.Mode != "lists" || bound.TeamID != "team-1" || bound.SpaceID != "space-1" || bound.SpaceName != "" {
		t.Fatalf("lists degraded = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded lists state rejected: %v", err)
	}
	listsView, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(listsView) != nil {
		t.Fatalf("next lists page: %v %v", err, wire.CheckView(listsView))
	}

	reviewHuge := pageState{Mode: "review-edit", TeamID: "team-1", TaskID: "task-1", DraftID: "draft-1", Status: "done", TeamName: strings.Repeat("N", wire.StateMost)}
	bound, raw = boundStateForView(reviewHuge)
	if len(raw) > wire.StateMost || bound.Mode != "review-edit" || bound.TeamID != "team-1" || bound.TaskID != "task-1" || bound.DraftID != "draft-1" || bound.Status != "done" {
		t.Fatalf("review-edit degraded = %+v raw=%d", bound, len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
		t.Fatalf("degraded review-edit state rejected: %v", err)
	}
	reviewView, err := a.page(t.Context(), r, bound)
	if err != nil || wire.CheckView(reviewView) != nil {
		t.Fatalf("next review-edit page: %v %v", err, wire.CheckView(reviewView))
	}

	// States missing a mode's required identity never fall back to a bad state.
	for name, raw := range map[string]string{
		"detail missing identity": encodeStateForView(pageState{Mode: "detail", TeamName: strings.Repeat("N", wire.StateMost)}),
		"tasks missing team":      encodeStateForView(pageState{Mode: "tasks"}),
		"lists missing space":     encodeStateForView(pageState{Mode: "lists", TeamID: "team-1"}),
		"create missing list":     encodeStateForView(pageState{Mode: "create", TeamID: "team-1", DraftID: "d1"}),
		"edit missing task":       encodeStateForView(pageState{Mode: "edit", DraftID: "d1"}),
	} {
		if raw != "{}" {
			t.Fatalf("%s state = %q, want {}", name, raw)
		}
	}

	// When even the minimal identity state cannot fit, the view falls back to
	// the empty root state instead of an invalid state missing its identity.
	hugeRoot, err := encodeStateBoundedForTest(pageState{Mode: "detail", TeamID: strings.Repeat("t", wire.StateMost), TaskID: strings.Repeat("i", wire.StateMost)})
	if err == nil {
		t.Fatalf("expected minimal oversized identity to fail, got %q", hugeRoot)
	}
	fallback := detailViewWithToken(r, pageState{Mode: "detail", TeamID: strings.Repeat("t", wire.StateMost), TaskID: "overdue-open"}, focusFilterTasks()[0], "")
	if err := wire.CheckView(fallback); err != nil {
		t.Fatalf("fallback detail CheckView: %v", err)
	}
	if fallback.State != "{}" {
		t.Fatalf("fallback state = %q, want {}", fallback.State)
	}
	fallbackState := focusDecodeState(t, fallback.State)
	if fallbackState.Mode != "" || fallbackState.TeamID != "" || fallbackState.TaskID != "" {
		t.Fatalf("fallback state decoded = %+v", fallbackState)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: fallback.State}}); err != nil {
		t.Fatalf("empty root fallback rejected by readState: %v", err)
	}
	if got := encodeStateForView(pageState{Mode: "tasks", TeamID: strings.Repeat("t", wire.StateMost)}); got != "{}" {
		t.Fatalf("tasks fallback state = %q, want {}", got)
	}
	if got := encodeStateForView(pageState{Mode: "detail", TeamID: strings.Repeat("t", wire.StateMost), TaskID: strings.Repeat("i", wire.StateMost)}); got != "{}" {
		t.Fatalf("detail fallback state = %q, want {}", got)
	}

	// Push states are bounded as well.
	detailPushView := detailViewWithToken(r, pageState{Mode: "detail", TeamID: "team-1", TeamName: strings.Repeat("N", wire.StateMost), TaskID: "overdue-open"}, focusFilterTasks()[0], "")
	if err := wire.CheckView(detailPushView); err != nil {
		t.Fatalf("detail push CheckView: %v", err)
	}
	editBtn := focusFind(detailPushView.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "edit" })
	if editBtn == nil || editBtn.Action.Push == nil || len(editBtn.Action.Push.State) > wire.StateMost {
		t.Fatalf("edit push state = %+v", editBtn)
	}
	if push := focusDecodeState(t, editBtn.Action.Push.State); push.Mode != "edit" || push.TeamID != "team-1" || push.TaskID != "overdue-open" {
		t.Fatalf("edit push state decoded = %+v", push)
	}
}

func encodeStateBoundedForTest(st pageState) (string, error) {
	bound, raw := boundStateForView(st)
	if bound.Mode == "" && bound.TeamID == "" && bound.TaskID == "" && raw == "{}" {
		// Distinguish a real fallback from a state that genuinely fit as root.
		if _, err := encodeViewState(st); err != nil {
			return "", err
		}
	}
	return raw, nil
}

func TestReadStateRejectsInvalidFilterAndMarkdownState(t *testing.T) {
	for _, raw := range []string{
		`{"m":"tasks","t":"team-1","f":"all"}`,
		`{"m":"tasks","t":"team-1","x":true}`,
		`{"m":"detail","t":"team-1","i":"task-1","f":"later"}`,
		strings.Repeat("x", wire.StateMost+1),
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
			t.Errorf("readState accepted invalid state %q", raw[:min(len(raw), 80)])
		}
	}
	for _, raw := range []string{
		`{"m":"tasks","t":"team-1","f":"overdue"}`,
		`{"m":"detail","t":"team-1","i":"task-1","x":true}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Errorf("readState rejected valid state %q: %v", raw, err)
		}
	}
}

func TestOldUINavigationColonActionIDs(t *testing.T) {
	clickupClearProxyEnv(t)
	f := newFocusClickUpTasks(t, focusFilterTasks()...)
	a := f.app(dueTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC"}}
	teams, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(teams); err != nil {
		t.Fatal(err)
	}
	teamRow := teams.Sections[0].Items[0]
	if teamRow.Action == nil || teamRow.Action.ID != "team:team-1" {
		t.Fatalf("old team row action = %+v", teamRow.Action)
	}
	tasks, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC", Action: teamRow.Action.ID, State: teams.State}})
	if err != nil || tasks.View == nil {
		t.Fatalf("old team action: %v %+v", err, tasks)
	}
	if err := wire.CheckView(tasks.View); err != nil {
		t.Fatal(err)
	}
	if st := focusDecodeState(t, tasks.View.State); st.Mode != "tasks" || st.TeamID != "team-1" {
		t.Fatalf("old team state = %+v", st)
	}
	spaces, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC", Action: "spaces", State: tasks.View.State}})
	if err != nil || spaces.View == nil {
		t.Fatalf("old spaces action: %v %+v", err, spaces)
	}
	spaceRow := spaces.View.Sections[0].Items[0]
	if spaceRow.Action == nil || spaceRow.Action.ID != "lists:space-1" {
		t.Fatalf("old space row action = %+v", spaceRow.Action)
	}
	lists, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC", Action: spaceRow.Action.ID, State: spaces.View.State}})
	if err != nil || lists.View == nil {
		t.Fatalf("old lists action: %v %+v", err, lists)
	}
	if err := wire.CheckView(lists.View); err != nil {
		t.Fatal(err)
	}
	if st := focusDecodeState(t, lists.View.State); st.Mode != "lists" || st.SpaceID != "space-1" {
		t.Fatalf("old lists state = %+v", st)
	}
	listRow := lists.View.Sections[0].Items[0]
	if listRow.Action == nil || listRow.Action.ID != "create:list-1" {
		t.Fatalf("old list row action = %+v", listRow.Action)
	}
	create, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC", Action: listRow.Action.ID, State: lists.View.State}})
	if err != nil || create.View == nil {
		t.Fatalf("old create action: %v %+v", err, create)
	}
	if err := wire.CheckView(create.View); err != nil {
		t.Fatal(err)
	}
	if st := focusDecodeState(t, create.View.State); st.Mode != "create" || st.ListID != "list-1" || !validDraftID(st.DraftID) {
		t.Fatalf("old create state = %+v", st)
	}
}

func TestMoreMountedOnlyWhenNextStateFits(t *testing.T) {
	clickupClearProxyEnv(t)
	page0 := make([]task, taskBatch)
	for i := range page0 {
		page0[i] = dueTestItem(fmt.Sprintf("t-%03d", i), "Task", "list-1", "Reading", dueTestDueMS(10, 9, 0), "open")
	}
	extra := dueTestItem("t-extra", "Extra", "list-1", "Reading", dueTestDueMS(10, 9, 0), "open")
	f := newFocusClickUp(t, map[int][]task{0: page0, 1: {extra}})
	a := f.app(dueTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}

	// A state that fits exactly at the wire limit has no room for the next
	// page field, so Load more must not be mounted.
	var tight pageState
	for k := 1; k < wire.StateMost; k++ {
		cand := pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", Description: strings.Repeat("D", k)}
		raw, err := encodeViewState(cand)
		if err != nil {
			continue
		}
		next := cand
		next.Page = 1
		if len(raw) <= wire.StateMost {
			if _, err := encodeViewState(next); err != nil {
				tight = cand
				break
			}
		}
	}
	if tight.Mode == "" {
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

	normal, err := a.page(t.Context(), r, pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(normal); err != nil {
		t.Fatal(err)
	}
	if normal.Sections[0].More == nil {
		t.Fatal("More missing when next state fits")
	}
	if normal.Sections[0].More.Action.ID != "more" || normal.Sections[0].More.Action.Values["page"] != "1" {
		t.Fatalf("new app more action = %+v", normal.Sections[0].More.Action)
	}
	old, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC"}}, pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal"})
	if err != nil {
		t.Fatal(err)
	}
	if old.Sections[0].More == nil || old.Sections[0].More.Action.ID != "more:1" {
		t.Fatalf("old app more action = %+v", old.Sections[0].More)
	}
	oldMore, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC", Action: "more:1", State: old.State}})
	if err != nil || oldMore.View == nil || len(oldMore.View.Sections[0].Items) != taskBatch+1 || oldMore.View.Sections[0].More != nil {
		t.Fatalf("old more action: %v %+v", err, oldMore)
	}
}

func TestSparseZeroMatchAndLoadingCapHonest(t *testing.T) {
	clickupClearProxyEnv(t)
	tx := textsFor("en")
	later := make([]task, taskBatch)
	for i := range later {
		later[i] = dueTestItem(fmt.Sprintf("later-%03d", i), "Later", "list-1", "Reading", dueTestDueMS(10, 9, 0), "open")
	}
	sparse := newFocusClickUp(t, map[int][]task{0: later, 1: {dueTestItem("late-overdue", "Late overdue", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "open")}})
	a := sparse.app(dueTestNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC"}}
	st := pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", DueFilter: "overdue"}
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
	if strings.Contains(text, tx.limited) || strings.Contains(text, "Only the first") {
		t.Fatalf("sparse zero match falsely reported truncation:\n%s", text)
	}
	if v.Sections[0].More == nil {
		t.Fatalf("sparse zero match missing More: %+v", v.Sections[0].More)
	}
	more, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: v.Sections[0].More.Action.ID, State: v.State, Values: v.Sections[0].More.Action.Values}})
	if err != nil || more.View == nil {
		t.Fatalf("more: %v %+v", err, more)
	}
	if keys := focusRowKeys(&more.View.Sections[0]); strings.Join(keys, ",") != "task-late-overdue" {
		t.Fatalf("rows after more = %v", keys)
	}
	if more.View.Sections[0].More != nil {
		t.Fatal("last page still offered more")
	}

	// Loading cap: filtered view reports the loaded count honestly.
	capPages := map[int][]task{}
	for p := 0; p < 10; p++ {
		batch := make([]task, taskBatch)
		for i := range batch {
			batch[i] = dueTestItem(fmt.Sprintf("p%d-%03d", p, i), "Later", "list-1", "Reading", dueTestDueMS(10, 9, 0), "open")
		}
		capPages[p] = batch
	}
	capped := newFocusClickUp(t, capPages).app(dueTestNow())
	cv, err := capped.page(t.Context(), r, pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", Page: 4, DueFilter: "overdue"})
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
	if !strings.Contains(ctext, fmt.Sprintf(tx.filteredTruncated, 200)) {
		t.Fatalf("filtered cap disclosure missing:\n%s", ctext)
	}
	if strings.Contains(ctext, tx.noDueMatchesMorePages) {
		t.Fatalf("capped filtered view claimed more loadable pages:\n%s", ctext)
	}
	nf, err := capped.page(t.Context(), r, pageState{Mode: "tasks", TeamID: "team-1", TeamName: "Personal", Page: 4})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(nf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(focusAllText(nf), tx.limited) {
		t.Fatalf("unfiltered cap disclosure missing:\n%s", focusAllText(nf))
	}

	// Zero match with no more pages has no hint or truncation.
	short := newFocusClickUp(t, map[int][]task{0: later[:10]}).app(dueTestNow())
	sv, err := short.page(t.Context(), r, st)
	if err != nil {
		t.Fatal(err)
	}
	stext := focusAllText(sv)
	if !strings.Contains(stext, tx.noDueMatches) || strings.Contains(stext, tx.noDueMatchesMorePages) || strings.Contains(stext, tx.filteredTruncated[:10]) {
		t.Fatalf("short zero match disclosure wrong:\n%s", stext)
	}
	if sv.Sections[0].More != nil {
		t.Fatal("short zero match offered more")
	}

	// A partial match is not reported as truncation.
	partial := make([]task, 10)
	for i := range partial {
		partial[i] = later[i]
	}
	partial[0] = dueTestItem("partial-overdue", "Partial overdue", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "open")
	pv, err := newFocusClickUpTasks(t, partial...).app(dueTestNow()).page(t.Context(), r, st)
	if err != nil {
		t.Fatal(err)
	}
	if keys := focusRowKeys(&pv.Sections[0]); strings.Join(keys, ",") != "task-partial-overdue" {
		t.Fatalf("partial rows = %v", keys)
	}
	ptext := focusAllText(pv)
	if strings.Contains(ptext, tx.filteredTruncated[:10]) || strings.Contains(ptext, tx.limited) {
		t.Fatalf("partial match falsely reported truncation:\n%s", ptext)
	}
	if active := focusFind(focusSection(pv, tx.dueFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentText }); active == nil || !strings.Contains(active.Text, "1") {
		t.Fatalf("partial active text = %+v", active)
	}
	if utf8.RuneCountInString(tx.upcomingDue) > maxSegmentedTitleRunes {
		t.Fatal("segmented title too long")
	}
}
