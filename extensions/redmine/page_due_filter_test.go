package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func findComponent(items []wire.Component, pred func(wire.Component) bool) *wire.Component {
	for i := range items {
		if pred(items[i]) {
			return &items[i]
		}
	}
	return nil
}

func sectionByTitle(v *wire.View, title string) *wire.Section {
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

func rowKeys(section wire.Section) []string {
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func checkNoRawPlaceholder(t *testing.T, locale string, version int, s string) {
	t.Helper()
	if strings.Contains(s, "%!") || strings.Contains(s, "%s") || strings.Contains(s, "%d") || strings.Contains(s, "%v") {
		t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
	}
}

func decodePageState(t *testing.T, raw string) pageState {
	t.Helper()
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
	if err != nil {
		t.Fatalf("decode state %q: %v", raw, err)
	}
	return st
}

func filterIssues() []issue {
	return []issue{
		{ID: 1, Subject: "Overdue one", DueDate: "2026-12-27", Project: namedResource{ID: 7, Name: "Reading"}},
		{ID: 2, Subject: "Overdue two", DueDate: "2026-12-28", Project: namedResource{ID: 7, Name: "Reading"}},
		{ID: 3, Subject: "Due today", DueDate: "2026-12-29", Project: namedResource{ID: 7, Name: "Reading"}},
		{ID: 4, Subject: "Upcoming tomorrow", DueDate: "2026-12-30", Project: namedResource{ID: 7, Name: "Reading"}},
		{ID: 5, Subject: "Upcoming boundary", DueDate: "2027-01-05", Project: namedResource{ID: 7, Name: "Reading"}},
		{ID: 6, Subject: "Beyond window", DueDate: "2027-01-06", Project: namedResource{ID: 7, Name: "Reading"}},
		{ID: 7, Subject: "Undated", Project: namedResource{ID: 7, Name: "Reading"}},
		{ID: 8, Subject: "Invalid date", DueDate: "bad", Project: namedResource{ID: 7, Name: "Reading"}},
	}
}

func newFilterServer(t *testing.T, total int) *dueServer {
	t.Helper()
	items := filterIssues()
	return newDueServer(t, func(offset int) issuePage {
		end := min(offset+50, len(items))
		if offset >= len(items) {
			return duePage(offset, total)
		}
		return duePage(offset, total, items[offset:end]...)
	})
}

func applyDueFilter(t *testing.T, a *app, locale string, version int, base *wire.View, filter string) *wire.ActionResult {
	t.Helper()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, State: base.State}}
	if version < minSegmentedUIVersion {
		r.Action = dueFilterActionPrefix + filter
	} else {
		r.Action = "due-filter"
		r.Values = map[string]string{"due": filter}
	}
	res, err := a.action(t.Context(), r)
	if err != nil || res == nil || res.View == nil {
		t.Fatalf("%s v%d filter %s: err=%v res=%+v", locale, version, filter, err, res)
	}
	return res
}

func TestListDueFilterControlsAcrossUIVersionsAndLocales(t *testing.T) {
	f := newFilterServer(t, 8)
	a := f.app(dueTestNow())
	loadedWording := map[string]string{"en": "loaded issues", "zh-Hans": "当前已加载工作项", "ja": "読み込み済み課題"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 6} {
			base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}})
			if err != nil {
				t.Fatalf("%s v%d list: %v", locale, version, err)
			}
			if err := wire.CheckView(base); err != nil {
				t.Fatalf("%s v%d list CheckView: %v", locale, version, err)
			}
			if n := viewItemCount(base); n > wire.ItemsMost {
				t.Fatalf("%s v%d list has %d components", locale, version, n)
			}
			if keys := rowKeys(base.Sections[0]); strings.Join(keys, ",") != "issue-1,issue-2,issue-3,issue-4,issue-5,issue-6,issue-7,issue-8" {
				t.Fatalf("%s v%d rows = %v", locale, version, keys)
			}
			filter := sectionByTitle(base, tx.dueFilter)
			if filter == nil {
				t.Fatalf("%s v%d missing filter section", locale, version)
			}
			status := findComponent(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if status == nil || !strings.Contains(status.Text, loadedWording[locale]) || !strings.Contains(status.Text, "8") {
				t.Fatalf("%s v%d filter status = %+v", locale, version, status)
			}
			seg := findComponent(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version >= 2 {
				if seg == nil {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				if seg.Value != "all" || seg.Name != "due" || len(seg.Choices) != 3 {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				for i, choice := range seg.Choices {
					want := []string{"all", "overdue", "upcoming"}[i]
					if choice.Value != want || len([]rune(choice.Title)) > maxSegmentedTitleRunes || strings.TrimSpace(choice.Title) == "" {
						t.Fatalf("%s v%d choice %d = %+v", locale, version, i, choice)
					}
				}
				if seg.Action == nil || seg.Action.ID != "due-filter" {
					t.Fatalf("%s v%d segmented action = %+v", locale, version, seg.Action)
				}
			} else if seg != nil {
				t.Fatalf("%s v%d rendered segmented control", locale, version)
			}
			if version < 2 {
				for _, value := range []string{"all", "overdue", "upcoming"} {
					btn := findComponent(filter.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.Values["due"] == value
					})
					if btn == nil || btn.Action.ID != dueFilterActionPrefix+value {
						t.Fatalf("%s v%d missing button %s: %+v", locale, version, value, btn)
					}
				}
			}
			if findComponent(filter.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-due-filter"
			}) != nil {
				t.Fatalf("%s v%d clear button shown for all filter", locale, version)
			}

			overdue := applyDueFilter(t, a, locale, version, base, "overdue")
			if err := wire.CheckView(overdue.View); err != nil {
				t.Fatalf("%s v%d overdue CheckView: %v", locale, version, err)
			}
			if keys := rowKeys(overdue.View.Sections[0]); strings.Join(keys, ",") != "issue-1,issue-2" {
				t.Fatalf("%s v%d overdue rows = %v", locale, version, keys)
			}
			st := decodePageState(t, overdue.View.State)
			if st.DueFilter != "overdue" {
				t.Fatalf("%s v%d overdue state = %+v", locale, version, st)
			}
			ff := sectionByTitle(overdue.View, tx.dueFilter)
			if ff == nil {
				t.Fatalf("%s v%d missing filtered section", locale, version)
			}
			fstatus := findComponent(ff.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if fstatus == nil || !strings.Contains(fstatus.Text, tx.overdueDue) || !strings.Contains(fstatus.Text, "2") {
				t.Fatalf("%s v%d filtered status = %+v", locale, version, fstatus)
			}
			clear := findComponent(ff.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-due-filter"
			})
			if clear == nil || clear.Title != tx.clearDueFilter {
				t.Fatalf("%s v%d missing clear-due-filter button: %+v", locale, version, clear)
			}
			if version >= 2 {
				fseg := findComponent(ff.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if fseg == nil || fseg.Value != "overdue" {
					t.Fatalf("%s v%d segmented after filter = %+v", locale, version, fseg)
				}
			}

			upcoming := applyDueFilter(t, a, locale, version, base, "upcoming")
			if err := wire.CheckView(upcoming.View); err != nil {
				t.Fatalf("%s v%d upcoming CheckView: %v", locale, version, err)
			}
			if keys := rowKeys(upcoming.View.Sections[0]); strings.Join(keys, ",") != "issue-3,issue-4,issue-5" {
				t.Fatalf("%s v%d upcoming rows = %v", locale, version, keys)
			}
			uf := sectionByTitle(upcoming.View, tx.dueFilter)
			if uf == nil {
				t.Fatalf("%s v%d missing upcoming filter section", locale, version)
			}
			ustatus := findComponent(uf.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			if ustatus == nil || !strings.Contains(ustatus.Text, tx.upcomingDue) || !strings.Contains(ustatus.Text, "3") {
				t.Fatalf("%s v%d upcoming status = %+v", locale, version, ustatus)
			}

			cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: version, Action: "clear-due-filter", State: upcoming.View.State,
			}})
			if err != nil || cleared.View == nil {
				t.Fatalf("%s v%d clear: %v %+v", locale, version, err, cleared)
			}
			if err := wire.CheckView(cleared.View); err != nil {
				t.Fatalf("%s v%d clear CheckView: %v", locale, version, err)
			}
			if keys := rowKeys(cleared.View.Sections[0]); strings.Join(keys, ",") != "issue-1,issue-2,issue-3,issue-4,issue-5,issue-6,issue-7,issue-8" {
				t.Fatalf("%s v%d cleared rows = %v", locale, version, keys)
			}
			if st := decodePageState(t, cleared.View.State); st.DueFilter != "" {
				t.Fatalf("%s v%d cleared state = %+v", locale, version, st)
			}
			for _, section := range cleared.View.Sections {
				checkNoRawPlaceholder(t, locale, version, section.Title)
				for _, item := range section.Items {
					checkNoRawPlaceholder(t, locale, version, item.Title)
					checkNoRawPlaceholder(t, locale, version, item.Text)
					checkNoRawPlaceholder(t, locale, version, item.Subtitle)
				}
			}
		}
	}
	if violations := f.takeViolations(); len(violations) > 0 {
		t.Fatalf("query violations: %v", violations)
	}
}

func TestDueFilterFallsBackToButtonsForLongTitles(t *testing.T) {
	tx := *textsFor("en")
	tx.upcomingDue = "Upcoming issues in the next seven days"
	for _, version := range []int{2, 3, 4, 6} {
		sec := dueFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: version}}, &tx, "", 8)
		if sec == nil {
			t.Fatalf("v%d nil filter section", version)
		}
		if findComponent(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
			t.Fatalf("v%d rendered segmented with long titles", version)
		}
		for _, value := range []string{"all", "overdue", "upcoming"} {
			btn := findComponent(sec.Items, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil && c.Action.Values["due"] == value
			})
			if btn == nil {
				t.Fatalf("v%d long-title buttons missing value %s", version, value)
			}
			wantID := "due-filter"
			if version < 4 {
				wantID = dueFilterActionPrefix + value
			}
			if btn.Action.ID != wantID {
				t.Fatalf("v%d long-title button %s action = %q, want %q", version, value, btn.Action.ID, wantID)
			}
		}
	}
}

func TestListDueFilterSelectsLoadedIssuesAndClearAction(t *testing.T) {
	f := newFilterServer(t, 8)
	a := f.app(dueTestNow())
	base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	overdue := applyDueFilter(t, a, "en", 6, base, "overdue")
	if keys := rowKeys(overdue.View.Sections[0]); strings.Join(keys, ",") != "issue-1,issue-2" {
		t.Fatalf("overdue rows = %v", keys)
	}
	for _, item := range overdue.View.Sections[0].Items {
		if item.Key == "issue-3" || item.Key == "issue-4" || item.Key == "issue-5" || item.Key == "issue-6" {
			t.Fatalf("non-overdue issue matched overdue filter: %+v", item)
		}
	}
	upcoming := applyDueFilter(t, a, "en", 6, base, "upcoming")
	if keys := rowKeys(upcoming.View.Sections[0]); strings.Join(keys, ",") != "issue-3,issue-4,issue-5" {
		t.Fatalf("upcoming rows = %v", keys)
	}
	cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "clear-due-filter", State: overdue.View.State,
	}})
	if err != nil || cleared.View == nil {
		t.Fatalf("clear: %v %+v", err, cleared)
	}
	if keys := rowKeys(cleared.View.Sections[0]); len(keys) != 8 {
		t.Fatalf("cleared rows = %v", keys)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "due-filter", State: base.State, Values: map[string]string{"due": "today"},
	}}); err == nil {
		t.Fatal("due-filter accepted unsupported today filter")
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 3, Action: "due-filter:later", State: base.State,
	}}); err == nil {
		t.Fatal("due-filter accepted invalid colon suffix")
	}
}

func TestListDueFilterEmptyStateUsesLoadedIssuesWording(t *testing.T) {
	undated := issue{ID: 9, Subject: "Undated", Project: namedResource{ID: 7, Name: "Reading"}}
	srv := newDueServer(t, func(offset int) issuePage {
		if offset == 0 {
			return duePage(0, 100, undated)
		}
		return duePage(offset, 100)
	})
	a := srv.app(dueTestNow())
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{DueFilter: "overdue"})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
		empty := findComponent(v.Sections[0].Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
		if empty == nil || empty.Title != tx.noDueMatches {
			t.Fatalf("%s empty = %+v, want %q", locale, empty, tx.noDueMatches)
		}
		text := findComponent(v.Sections[0].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentText && strings.Contains(c.Text, tx.noDueMatchesMore)
		})
		if text == nil {
			t.Fatalf("%s missing more-pages wording: %+v", locale, v.Sections[0].Items)
		}
		if v.Sections[0].More == nil {
			t.Fatalf("%s missing More with a next page", locale)
		}
		for _, unwanted := range []string{tx.issuesCapped, tx.issuesCappedMore} {
			prefix := strings.Split(unwanted, "%")[0]
			if prefix != "" && strings.Contains(allViewText(v), prefix) {
				t.Fatalf("%s falsely reported truncation: %q", locale, prefix)
			}
		}
	}
	noNext := newDueServer(t, func(offset int) issuePage {
		if offset == 0 {
			return duePage(0, 1, undated)
		}
		return duePage(offset, 1)
	})
	v, err := noNext.app(dueTestNow()).page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{DueFilter: "overdue"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	tx := textsFor("en")
	if findComponent(v.Sections[0].Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, tx.noDueMatchesMore)
	}) != nil {
		t.Fatalf("no-next empty view claimed more pages: %+v", v.Sections[0].Items)
	}
	if v.Sections[0].More != nil {
		t.Fatalf("no-next empty view mounted More: %+v", v.Sections[0].More)
	}
}

func TestDetailAndBackPreserveDueFilterAndStrictModes(t *testing.T) {
	f := newFilterServer(t, 8)
	a := f.app(dueTestNow())
	for _, version := range []int{1, 3, 6} {
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatalf("v%d base: %v", version, err)
		}
		filtered := applyDueFilter(t, a, "en", version, base, "overdue")
		row := filtered.View.Sections[0].Items[0]
		if row.Action == nil {
			t.Fatalf("v%d row action missing", version)
		}
		detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: filtered.View.State, Action: row.Action.ID, Values: row.Action.Values,
		}})
		if err != nil || detail.View == nil {
			t.Fatalf("v%d detail: %v %+v", version, err, detail)
		}
		if err := wire.CheckView(detail.View); err != nil {
			t.Fatalf("v%d detail CheckView: %v", version, err)
		}
		dst := decodePageState(t, detail.View.State)
		if dst.Mode != "detail" || dst.IssueID != 1 || dst.DueFilter != "overdue" {
			t.Fatalf("v%d detail state = %+v", version, dst)
		}
		if version < 4 {
			if !strings.HasPrefix(row.Action.ID, detailActionPrefix) {
				t.Fatalf("v%d detail action id = %q", version, row.Action.ID)
			}
		} else if row.Action.ID != "detail" {
			t.Fatalf("v%d detail action id = %q", version, row.Action.ID)
		}
		back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: detail.View.State, Action: "back",
		}})
		if err != nil || back.View == nil {
			t.Fatalf("v%d back: %v %+v", version, err, back)
		}
		if keys := rowKeys(back.View.Sections[0]); strings.Join(keys, ",") != "issue-1,issue-2" {
			t.Fatalf("v%d back rows = %v", version, keys)
		}
		if st := decodePageState(t, back.View.State); st.DueFilter != "overdue" {
			t.Fatalf("v%d back state = %+v", version, st)
		}

		createBtn := findComponent(back.View.Sections[1].Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "projects"
		})
		if createBtn == nil || createBtn.Action.Push == nil {
			t.Fatalf("v%d create push missing: %+v", version, createBtn)
		}
		pst := decodePageState(t, createBtn.Action.Push.State)
		if pst.Mode != "projects" || pst.DueFilter != "overdue" {
			t.Fatalf("v%d projects push state = %+v", version, pst)
		}
		projects, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: back.View.State, Action: "projects", Values: createBtn.Action.Values,
		}})
		if err != nil || projects.View == nil {
			t.Fatalf("v%d projects: %v %+v", version, err, projects)
		}
		if err := wire.CheckView(projects.View); err != nil {
			t.Fatalf("v%d projects CheckView: %v", version, err)
		}
		if st := decodePageState(t, projects.View.State); st.Mode != "projects" || st.DueFilter != "overdue" {
			t.Fatalf("v%d projects state = %+v", version, st)
		}
		projectRow := projects.View.Sections[0].Items[0]
		if projectRow.Action == nil || projectRow.Action.Push == nil {
			t.Fatalf("v%d project row push missing: %+v", version, projectRow)
		}
		cst := decodePageState(t, projectRow.Action.Push.State)
		if cst.Mode != "create" || cst.ProjectID != 7 || cst.DueFilter != "overdue" || cst.DraftID == "" {
			t.Fatalf("v%d create push state = %+v", version, cst)
		}
		createView, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: projectRow.Action.Push.State,
		}})
		if err != nil || createView == nil {
			t.Fatalf("v%d create render: %v", version, err)
		}
		if err := wire.CheckView(createView); err != nil {
			t.Fatalf("v%d create CheckView: %v", version, err)
		}
		backFromCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, State: createView.State, Action: "back",
		}})
		if err != nil || backFromCreate.View == nil {
			t.Fatalf("v%d back from create: %v", version, err)
		}
		if keys := rowKeys(backFromCreate.View.Sections[0]); strings.Join(keys, ",") != "issue-1,issue-2" {
			t.Fatalf("v%d back from create rows = %v", version, keys)
		}
		if st := decodePageState(t, backFromCreate.View.State); st.DueFilter != "overdue" {
			t.Fatalf("v%d back from create state = %+v", version, st)
		}
	}

	for _, bad := range []string{
		`{"m":"detail","i":42,"f":"today"}`,
		`{"m":"detail","i":42,"x":true,"f":"bogus"}`,
		`{"f":"overdue","x":true}`,
		`{"m":"create","p":7,"x":true}`,
		`{"m":"detail"}`,
		`{"m":"detail","i":-1}`,
		`{"m":"create","p":0}`,
		`{"m":"review-create","p":7,"a":"sub"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: bad}}); err == nil {
			t.Fatalf("readState accepted invalid state %s", bad)
		}
	}
	if st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"m":"detail","i":42,"o":50,"f":"overdue","x":true}`}}); err != nil || st.DueFilter != "overdue" || !st.ShowMarkdown || st.Offset != 50 {
		t.Fatalf("readState rejected valid detail state: %+v %v", st, err)
	}
}

func TestMoreButtonFitsNextStateAndFilterDoesNotFalseTruncate(t *testing.T) {
	for _, version := range []int{3, 6} {
		items := make([]issue, 60)
		for i := range items {
			due := "2027-02-01"
			if i == 0 {
				due = "2026-12-28"
			}
			items[i] = issue{ID: int64(i + 1), Subject: fmt.Sprintf("Issue %d", i+1), DueDate: due, Project: namedResource{ID: 7, Name: "Reading"}}
		}
		f := newDueServer(t, func(offset int) issuePage {
			end := min(offset+50, len(items))
			if offset >= len(items) {
				return duePage(offset, len(items))
			}
			return duePage(offset, len(items), items[offset:end]...)
		})
		a := f.app(dueTestNow())
		base, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatalf("v%d base: %v", version, err)
		}
		if err := wire.CheckView(base); err != nil {
			t.Fatalf("v%d CheckView: %v", version, err)
		}
		sec := base.Sections[0]
		if keys := rowKeys(sec); len(keys) != 50 {
			t.Fatalf("v%d base rows = %d", version, len(keys))
		}
		if sec.More == nil {
			t.Fatalf("v%d missing More", version)
		}
		if version < 4 {
			if sec.More.Action.ID != moreActionPrefix+"50" || sec.More.Action.Values["offset"] != "50" {
				t.Fatalf("v%d More action = %+v", version, sec.More.Action)
			}
		} else if sec.More.Action.ID != "more" || sec.More.Action.Values["offset"] != "50" {
			t.Fatalf("v%d More action = %+v", version, sec.More.Action)
		}
		moreReq := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, State: base.State, Action: sec.More.Action.ID, Values: sec.More.Action.Values}}
		next, err := a.action(t.Context(), moreReq)
		if err != nil || next.View == nil {
			t.Fatalf("v%d more: %v %+v", version, err, next)
		}
		if err := wire.CheckView(next.View); err != nil {
			t.Fatalf("v%d next CheckView: %v", version, err)
		}
		if keys := rowKeys(next.View.Sections[0]); len(keys) != 60 || next.View.Sections[0].More != nil {
			t.Fatalf("v%d page2 rows=%d more=%+v", version, len(keys), next.View.Sections[0].More)
		}

		filtered := applyDueFilter(t, a, "en", version, base, "overdue")
		if keys := rowKeys(filtered.View.Sections[0]); strings.Join(keys, ",") != "issue-1" {
			t.Fatalf("v%d filtered rows = %v", version, keys)
		}
		if len(filtered.View.Sections[1].Items) != 1 || filtered.View.Sections[1].Items[0].Type != wire.ComponentButton {
			t.Fatalf("v%d filter produced a false truncation notice: %+v", version, filtered.View.Sections[1].Items)
		}
		if filtered.View.Sections[0].More == nil {
			t.Fatalf("v%d filtered view missing More", version)
		}
	}

	// Loaded cap: 250 of 500 loaded; sparse filtered list discloses both cap and empty filter honestly.
	f500 := newDueServer(t, func(offset int) issuePage {
		total := 500
		n := min(50, total-offset)
		if n < 0 {
			n = 0
		}
		items := make([]issue, n)
		for i := range items {
			id := int64(offset + i + 1)
			items[i] = issue{ID: id, Subject: fmt.Sprintf("Issue %d", id), DueDate: "2027-03-01", Project: namedResource{ID: 7, Name: "Reading"}}
		}
		return duePage(offset, total, items...)
	})
	a := f500.app(dueTestNow())
	allView, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Offset: 200})}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(allView); err != nil {
		t.Fatal(err)
	}
	if got := len(rowKeys(allView.Sections[0])); got != maxViewRecords {
		t.Fatalf("loaded rows = %d, want %d", got, maxViewRecords)
	}
	filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: allView.State, Action: "due-filter", Values: map[string]string{"due": "overdue"},
	}})
	if err != nil || filtered.View == nil {
		t.Fatalf("cap filtered: %v %+v", err, filtered)
	}
	if err := wire.CheckView(filtered.View); err != nil {
		t.Fatal(err)
	}
	if keys := rowKeys(filtered.View.Sections[0]); len(keys) != 0 {
		t.Fatalf("sparse filtered rows = %v, want 0", keys)
	}
	text := allViewText(filtered.View)
	if !strings.Contains(text, "250") || !strings.Contains(text, "500") {
		t.Fatalf("loaded cap filter notice missing:\n%s", text)
	}
	if !strings.Contains(text, textsFor("en").noDueMatches) {
		t.Fatalf("sparse empty wording missing:\n%s", text)
	}
}

func TestBoundStateFallbackUsesRootState(t *testing.T) {
	huge := strings.Repeat("x", 20000)
	t.Run("detail drops only irrelevant stale fields", func(t *testing.T) {
		st, raw := boundStateForView(pageState{Mode: "detail", IssueID: 42, Offset: 50, DueFilter: "overdue", ShowMarkdown: true, Subject: huge, Description: huge, ProjectID: 7, DraftID: "draft-1"})
		if len(raw) > wire.StateMost {
			t.Fatalf("detail degradation raw=%d", len(raw))
		}
		if st.Mode != "detail" || st.IssueID != 42 || st.DueFilter != "overdue" || !st.ShowMarkdown || st.Offset != 50 {
			t.Fatalf("detail degradation = %+v", st)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("degraded detail state rejected: %v", err)
		}
	})
	t.Run("over-limit create and review-create fall back to root state", func(t *testing.T) {
		create, raw := boundStateForView(pageState{Mode: "create", ProjectID: 7, DraftID: "draft-1", Subject: huge, Description: huge})
		if create != (pageState{}) || raw != ext.EncodeState(pageState{}) {
			t.Fatalf("over-limit create fallback = %+v raw=%q, want root", create, raw)
		}
		review, raw := boundStateForView(pageState{Mode: "review-create", ProjectID: 7, DraftID: "draft-1", Subject: huge, Description: huge})
		if review != (pageState{}) || raw != ext.EncodeState(pageState{}) {
			t.Fatalf("over-limit review-create fallback = %+v raw=%q, want root", review, raw)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("root fallback rejected: %v", err)
		}
	})
	t.Run("create degradation never silently drops core draft fields", func(t *testing.T) {
		st, raw := boundStateForView(pageState{Mode: "create", ProjectID: 7, ProjectName: "Reading", DraftID: "draft-1", Subject: "Keep subject", Description: "Keep description", DueFilter: strings.Repeat("f", 20000), Offset: 50})
		if len(raw) > wire.StateMost {
			t.Fatalf("create degradation raw=%d", len(raw))
		}
		if st.Mode != "create" || st.ProjectID != 7 || st.DraftID != "draft-1" || st.Subject != "Keep subject" || st.Description != "Keep description" {
			t.Fatalf("create degradation lost core payload: %+v", st)
		}
		if st.DueFilter != "" {
			t.Fatalf("create degradation kept oversized due filter: %+v", st)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("degraded create state rejected: %v", err)
		}
	})
	t.Run("create degradation drops display-only project name before core payload", func(t *testing.T) {
		st, raw := boundStateForView(pageState{Mode: "create", ProjectID: 7, ProjectName: strings.Repeat("p", 20000), DraftID: "draft-1", Subject: "Keep subject", Description: "Keep description"})
		if len(raw) > wire.StateMost {
			t.Fatalf("create project-name degradation raw=%d", len(raw))
		}
		if st.Mode != "create" || st.ProjectID != 7 || st.DraftID != "draft-1" || st.Subject != "Keep subject" || st.Description != "Keep description" || st.ProjectName != "" {
			t.Fatalf("create project-name degradation = %+v", st)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("degraded create state rejected: %v", err)
		}
	})
	t.Run("review-create degradation keeps draft payload", func(t *testing.T) {
		st, raw := boundStateForView(pageState{Mode: "review-create", ProjectID: 7, ProjectName: "Reading", DraftID: "draft-1", Subject: "Keep subject", Description: "Keep description", DueFilter: strings.Repeat("f", 20000)})
		if len(raw) > wire.StateMost {
			t.Fatalf("review-create degradation raw=%d", len(raw))
		}
		if st.Mode != "review-create" || st.ProjectID != 7 || st.DraftID != "draft-1" || st.Subject != "Keep subject" || st.Description != "Keep description" {
			t.Fatalf("review-create degradation lost draft payload: %+v", st)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("degraded review-create state rejected: %v", err)
		}
	})
	t.Run("unsafe states fall back to root", func(t *testing.T) {
		for _, bad := range []pageState{
			{Mode: "detail"},
			{Mode: "create"},
			{Mode: "review-create", ProjectID: 7, DraftID: "draft-1"},
			{Mode: "unknown"},
		} {
			got, raw := boundStateForView(bad)
			if got != (pageState{}) || raw != ext.EncodeState(pageState{}) {
				t.Fatalf("unsafe state %+v fallback = %+v raw=%q, want root", bad, got, raw)
			}
			if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
				t.Fatalf("root fallback rejected: %v", err)
			}
		}
	})
	t.Run("create render with huge core state falls back safely", func(t *testing.T) {
		f := newFakeRedmine(t)
		a := f.app()
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "create", ProjectID: 7, ProjectName: "Reading", DraftID: "draft-1", Subject: huge, Description: huge})
		if err != nil || v == nil {
			t.Fatalf("create render with huge state: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("create degraded view CheckView: %v", err)
		}
		if len(v.State) > wire.StateMost {
			t.Fatalf("create degraded state exceeds StateMost: %d", len(v.State))
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}); err != nil {
			t.Fatalf("create degraded state rejected: %v", err)
		}
	})
	t.Run("detail render with stale huge fields keeps bounded state", func(t *testing.T) {
		f := newFakeRedmine(t)
		a := f.app()
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6,
			State: ext.EncodeState(pageState{Mode: "detail", IssueID: 42, DueFilter: "overdue", ShowMarkdown: true}),
		}})
		if err != nil || v == nil {
			t.Fatalf("detail render: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if st := decodePageState(t, v.State); st.Mode != "detail" || st.IssueID != 42 || st.DueFilter != "overdue" || !st.ShowMarkdown {
			t.Fatalf("detail state = %+v", st)
		}
	})
}

func TestReviewCreateBoundsOptionalFieldsBeforeRejectingDraft(t *testing.T) {
	f := newFakeRedmine(t)
	a := f.app()
	description := strings.Repeat("文", 5000)
	base := pageState{Mode: "create", ProjectID: 7, ProjectName: strings.Repeat("项", maxProjectNameChars), DraftID: "draft-1", DueFilter: "overdue"}
	full := base
	full.Mode = "review-create"
	full.Subject = "Keep subject"
	full.Description = description
	if len(ext.EncodeState(stateForMode(full))) <= wire.StateMost {
		t.Fatalf("test fixture must exceed StateMost before degradation: %d", len(ext.EncodeState(stateForMode(full))))
	}
	if len(ext.EncodeState(stateForMode(pageState{Mode: "review-create", ProjectID: 7, DraftID: "draft-1", Subject: "Keep subject", Description: description, DueFilter: "overdue"}))) > wire.StateMost {
		t.Fatal("core draft without ProjectName should fit StateMost")
	}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create",
		State:  ext.EncodeState(base),
		Values: map[string]string{"subject": "Keep subject", "description": description},
	}})
	if err != nil || res == nil || res.View == nil {
		t.Fatalf("review-create rejected a draft with trimmable optional fields: %v %+v", err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatalf("review-create degraded view CheckView: %v", err)
	}
	st := decodePageState(t, res.View.State)
	if st.Mode != "review-create" || st.ProjectID != 7 || st.DraftID != "draft-1" || st.Subject != "Keep subject" || st.Description != description {
		t.Fatalf("review-create degraded state lost core draft: %+v", st)
	}
	if st.ProjectName != "" {
		t.Fatalf("review-create degraded state kept oversized project name: len=%d", len(st.ProjectName))
	}
	// A core draft that still exceeds StateMost after trimming optional fields is refused.
	_, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-create",
		State:  ext.EncodeState(pageState{Mode: "create", ProjectID: 7, DraftID: "draft-1"}),
		Values: map[string]string{"subject": "Big draft", "description": strings.Repeat("文", 6000)},
	}})
	if err == nil || !strings.Contains(err.Error(), "exceeds page state limit") {
		t.Fatalf("oversized core draft error = %v, want page state limit error", err)
	}
}

func TestReadStateRejectsOversizedCoreCreateState(t *testing.T) {
	raw, _ := json.Marshal(pageState{Mode: "review-create", ProjectID: 7, DraftID: "draft-1", Subject: "ok", Description: strings.Repeat("文", 6000)})
	if len(raw) <= wire.StateMost {
		t.Fatalf("test state unexpectedly small: %d", len(raw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(raw)}}); err == nil {
		t.Fatal("readState accepted oversized review-create state")
	}
}
