package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func planeFocusNow() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

func planeFocusItems() []workItem {
	items := []workItem{
		planeDueTestItem("overdue-high", "Overdue high", 1, "high", "2026-12-28"),
		planeDueTestItem("overdue-completed", "Overdue completed", 2, "urgent", "2026-12-27"),
		planeDueTestItem("today-urgent", "Today urgent", 3, "urgent", "2026-12-29"),
		planeDueTestItem("future-medium", "Future medium", 4, "medium", "2027-01-10"),
		planeDueTestItem("undated-none", "Undated none", 5, "none", ""),
		planeDueTestItem("overdue-low", "Overdue low", 6, "low", "2026-12-20"),
	}
	items[1].State.Group = "completed"
	return items
}

func planeFocusSection(v *wire.View, title string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func planeFocusFind(items []wire.Component, match func(wire.Component) bool) *wire.Component {
	for i := range items {
		if match(items[i]) {
			return &items[i]
		}
	}
	return nil
}

func planeFocusRowKeys(section *wire.Section) []string {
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

func planeFocusDecodeState(t *testing.T, raw string) pageState {
	t.Helper()
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&st); err != nil {
		t.Fatalf("decode state %q: %v", raw, err)
	}
	return st
}

func planeFocusAllText(v *wire.View) string {
	var b strings.Builder
	b.WriteString(v.Title)
	for _, section := range v.Sections {
		b.WriteString("\n" + section.Title + "\n" + section.Footer)
		for _, item := range section.Items {
			b.WriteString("\n" + item.Title + "\n" + item.Subtitle + "\n" + item.Text + "\n" + item.Detail + "\n" + item.Label + "\n" + item.Value)
			for _, choice := range item.Choices {
				b.WriteString("\n" + choice.Title + "\n" + choice.Value)
			}
		}
	}
	return b.String()
}

func TestPlaneFocusFilterControlsAcrossUIVersionsAndLocales(t *testing.T) {
	planeClearProxyEnv(t)
	f := newPlaneDueTestServer(t, map[int][]workItem{1: planeFocusItems()}, 1)
	a := f.app(planeFocusNow())
	loadedWording := map[string]string{"en": "loaded work items", "zh-Hans": "当前已加载工作项", "ja": "読み込み済み作業項目"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for version := 1; version <= 6; version++ {
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
			v, err := a.page(t.Context(), r, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ"})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			filter := planeFocusSection(v, tx.focusFilter)
			if filter == nil {
				t.Fatalf("%s v%d missing focus filter section", locale, version)
			}
			status := planeFocusFind(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
			wantStatus := fmt.Sprintf(tx.activeFocusFilter, tx.focusAll, 6)
			if status == nil || status.Text != wantStatus || !strings.Contains(status.Text, loadedWording[locale]) {
				t.Fatalf("%s v%d active filter status = %+v, want %q", locale, version, status, wantStatus)
			}
			seg := planeFocusFind(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version >= 2 {
				if seg == nil || seg.Name != "focus" || seg.Value != "all" || seg.Action == nil || seg.Action.ID != "focus-filter" || len(seg.Choices) != 3 {
					t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
				}
				if seg.Choices[0].Value != "all" || seg.Choices[1].Value != "high" || seg.Choices[2].Value != "overdue" {
					t.Fatalf("%s v%d segmented choices = %+v", locale, version, seg.Choices)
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
				for _, value := range []string{"all", "high", "overdue"} {
					btn := planeFocusFind(filter.Items, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "focus-filter:"+value
					})
					if btn == nil || btn.Action.Values["focus"] != value {
						t.Fatalf("%s v%d missing button focus-filter:%s in %+v", locale, version, value, filter.Items)
					}
				}
			}
			if clear := planeFocusFind(filter.Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-focus-filter" }); clear != nil {
				t.Fatalf("%s v%d clear button shown for all filter", locale, version)
			}
			rows := v.Sections[0]
			if keys := planeFocusRowKeys(&rows); len(keys) != 6 {
				t.Fatalf("%s v%d rows = %v", locale, version, keys)
			}
			first := rows.Items[0]
			if version < 4 {
				if first.Action == nil || first.Action.ID != "detail:overdue-high" {
					t.Fatalf("%s v%d row action = %+v", locale, version, first.Action)
				}
			} else if first.Action == nil || first.Action.ID != "detail" || first.Action.Values["id"] != "overdue-high" {
				t.Fatalf("%s v%d row action = %+v", locale, version, first.Action)
			}
		}
	}

	custom := *textsFor("en")
	custom.focusHigh = "Very long urgent label"
	for _, version := range []int{3, 6} {
		sec := focusFilterSection(&ext.UIRequest{UIParams: wire.UIParams{UIVersion: version}}, &custom, "overdue", 2)
		if sec == nil {
			t.Fatal("custom filter section missing")
		}
		if planeFocusFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
			t.Fatalf("v%d long titles should fall back to buttons", version)
		}
		wantID := "focus-filter"
		if version < 4 {
			wantID = "focus-filter:all"
		}
		allBtn := planeFocusFind(sec.Items, func(c wire.Component) bool { return c.Type == wire.ComponentButton && c.Title == custom.focusAll })
		if allBtn == nil || allBtn.Action == nil || allBtn.Action.ID != wantID {
			t.Fatalf("v%d all button = %+v, want id %s", version, allBtn, wantID)
		}
		clear := planeFocusFind(sec.Items, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Title == custom.clearFocusFilter
		})
		if clear == nil || clear.Action == nil || clear.Action.ID != "clear-focus-filter" {
			t.Fatalf("v%d clear button = %+v", version, clear)
		}
		if err := wire.CheckView(&wire.View{Sections: []wire.Section{*sec}}); err != nil {
			t.Fatalf("v%d fallback CheckView: %v", version, err)
		}
	}
}

func TestPlaneFocusFilterSelectsLoadedItemsAndClearAction(t *testing.T) {
	planeClearProxyEnv(t)
	f := newPlaneDueTestServer(t, map[int][]workItem{1: planeFocusItems()}, 1)
	a := f.app(planeFocusNow())
	tx := textsFor("en")
	base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: base.State, Values: map[string]string{"focus": "high"}}})
	if err != nil || result.View == nil {
		t.Fatalf("select high: %v %+v", err, result)
	}
	if err := wire.CheckView(result.View); err != nil {
		t.Fatal(err)
	}
	if st := planeFocusDecodeState(t, result.View.State); st.FocusFilter != "high" {
		t.Fatalf("state focus filter = %+v", st)
	}
	filter := planeFocusSection(result.View, tx.focusFilter)
	status := planeFocusFind(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
	if status == nil || status.Text != fmt.Sprintf(tx.activeFocusFilter, tx.focusHigh, 3) || !strings.Contains(status.Text, "loaded work items") {
		t.Fatalf("active status = %+v", status)
	}
	seg := planeFocusFind(filter.Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "high" {
		t.Fatalf("segmented = %+v", seg)
	}
	clear := planeFocusFind(filter.Items, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-focus-filter"
	})
	if clear == nil {
		t.Fatalf("missing dedicated clear-focus-filter button: %+v", filter.Items)
	}
	if keys := planeFocusRowKeys(&result.View.Sections[0]); len(keys) != 3 || keys[0] != "item-1" || keys[1] != "item-2" || keys[2] != "item-3" {
		t.Fatalf("high rows = %v", keys)
	}

	overdue, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: result.View.State, Values: map[string]string{"focus": "overdue"}}})
	if err != nil || overdue.View == nil {
		t.Fatalf("select overdue: %v %+v", err, overdue)
	}
	if keys := planeFocusRowKeys(&overdue.View.Sections[0]); len(keys) != 2 || keys[0] != "item-1" || keys[1] != "item-6" {
		t.Fatalf("overdue rows = %v", keys)
	}
	cleared, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "clear-focus-filter", State: overdue.View.State}})
	if err != nil || cleared.View == nil {
		t.Fatalf("clear: %v %+v", err, cleared)
	}
	if st := planeFocusDecodeState(t, cleared.View.State); st.FocusFilter != "" {
		t.Fatalf("state after clear = %+v", st)
	}
	if keys := planeFocusRowKeys(&cleared.View.Sections[0]); len(keys) != 6 {
		t.Fatalf("rows after clear = %v", keys)
	}
	if clear := planeFocusFind(planeFocusSection(cleared.View, tx.focusFilter).Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-focus-filter" }); clear != nil {
		t.Fatal("clear button remained after clearing")
	}
	for _, value := range []string{"all", ""} {
		allResult, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: overdue.View.State, Values: map[string]string{"focus": value}}})
		if err != nil || allResult.View == nil || planeFocusDecodeState(t, allResult.View.State).FocusFilter != "" {
			t.Fatalf("select %q via focus-filter: %v %+v", value, err, allResult)
		}
	}

	baseV3, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ"})
	if err != nil {
		t.Fatal(err)
	}
	v3, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "focus-filter:overdue", State: baseV3.State}})
	if err != nil || v3.View == nil {
		t.Fatalf("v3 colon focus filter: %v %+v", err, v3)
	}
	if err := wire.CheckView(v3.View); err != nil {
		t.Fatal(err)
	}
	if keys := planeFocusRowKeys(&v3.View.Sections[0]); len(keys) != 2 || keys[0] != "item-1" || keys[1] != "item-6" {
		t.Fatalf("v3 overdue rows = %v", keys)
	}
	for _, bad := range []string{"focus-filter:today", "focus-filter:", "focus-filter:bogus"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: bad, State: baseV3.State}}); err == nil {
			t.Fatalf("accepted invalid action %q", bad)
		}
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: base.State, Values: map[string]string{"focus": "today"}}}); err == nil {
		t.Fatal("accepted today page filter")
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
}

func TestPlaneFocusFilterPreservedAcrossDetailCreateAndStrictModes(t *testing.T) {
	planeClearProxyEnv(t)
	f := newPlaneDueTestServer(t, map[int][]workItem{1: planeFocusItems()}, 1)
	a := f.app(planeFocusNow())
	tx := textsFor("en")
	for _, version := range []int{3, 6} {
		base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ"})
		if err != nil {
			t.Fatal(err)
		}
		filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "focus-filter:overdue", State: base.State}})
		if err != nil || filtered.View == nil {
			t.Fatalf("v%d filter: %v", version, err)
		}
		detailAction := "detail:overdue-high"
		values := map[string]string{"id": "overdue-high"}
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
		dst := planeFocusDecodeState(t, detail.View.State)
		if dst.Mode != "detail" || dst.WorkItemID != "overdue-high" || dst.FocusFilter != "overdue" {
			t.Fatalf("v%d detail state = %+v", version, dst)
		}
		back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "back", State: detail.View.State}})
		if err != nil || back.View == nil {
			t.Fatalf("v%d back: %v %+v", version, err, back)
		}
		if err := wire.CheckView(back.View); err != nil {
			t.Fatalf("v%d back CheckView: %v", version, err)
		}
		bst := planeFocusDecodeState(t, back.View.State)
		if bst.Mode != "items" || bst.FocusFilter != "overdue" {
			t.Fatalf("v%d state after back = %+v", version, bst)
		}
		if keys := planeFocusRowKeys(&back.View.Sections[0]); len(keys) != 2 || keys[0] != "item-1" || keys[1] != "item-6" {
			t.Fatalf("v%d rows after back = %v", version, keys)
		}
		create, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "create", State: filtered.View.State}})
		if err != nil || create.View == nil {
			t.Fatalf("v%d create: %v %+v", version, err, create)
		}
		if err := wire.CheckView(create.View); err != nil {
			t.Fatalf("v%d create CheckView: %v", version, err)
		}
		cst := planeFocusDecodeState(t, create.View.State)
		if cst.Mode != "create" || cst.FocusFilter != "overdue" {
			t.Fatalf("v%d create state = %+v", version, cst)
		}
		backCreate, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "back", State: create.View.State}})
		if err != nil || backCreate.View == nil {
			t.Fatalf("v%d back from create: %v %+v", version, err, backCreate)
		}
		if keys := planeFocusRowKeys(&backCreate.View.Sections[0]); len(keys) != 2 || keys[0] != "item-1" || keys[1] != "item-6" {
			t.Fatalf("v%d rows after create back = %v", version, keys)
		}
		review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "review-create", State: create.View.State, Values: map[string]string{"name": "Draft item", "description": "Body", "priority": "high", "target_date": "2026-12-31"}}})
		if err != nil || review.View == nil {
			t.Fatalf("v%d review-create: %v %+v", version, err, review)
		}
		if rst := planeFocusDecodeState(t, review.View.State); rst.FocusFilter != "overdue" || rst.Mode != "review-create" {
			t.Fatalf("v%d review-create state = %+v", version, rst)
		}
		backToForm, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: version, Action: "create", State: review.View.State}})
		if err != nil || backToForm.View == nil {
			t.Fatalf("v%d review back to form: %v %+v", version, err, backToForm)
		}
		if fst := planeFocusDecodeState(t, backToForm.View.State); fst.Mode != "create" || fst.FocusFilter != "overdue" {
			t.Fatalf("v%d form state = %+v", version, fst)
		}
		if keys := planeFocusRowKeys(&backCreate.View.Sections[0]); len(keys) != 2 {
			t.Fatalf("v%d rows after create back = %v", version, keys)
		}
	}

	detailState := ext.EncodeState(pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: "item-1", FocusFilter: "overdue"})
	for _, action := range []string{"focus-filter:overdue", "focus-filter", "clear-focus-filter", "more:50:1:0", "more", "detail:item-2", "detail"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: action, State: detailState, Values: map[string]string{"focus": "overdue", "id": "item-2", "cursor": "50:1:0"}}}); err == nil {
			t.Fatalf("detail state accepted list action %q", action)
		}
	}
	projectsState := ext.EncodeState(pageState{})
	for _, action := range []string{"focus-filter:overdue", "clear-focus-filter", "detail:item-1", "detail"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: action, State: projectsState, Values: map[string]string{"id": "item-1"}}}); err == nil {
			t.Fatalf("projects state accepted list action %q", action)
		}
	}
	itemsState := ext.EncodeState(pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading"})
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "markdown", State: itemsState}}); err == nil {
		t.Fatal("list state accepted markdown toggle")
	}
	for _, bad := range []string{"detail:", "detail:..", "detail:a/b", "more:", "more:bad", "more:50:1:2", "more:abc:1:0"} {
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: bad, State: itemsState}}); err == nil {
			t.Fatalf("accepted invalid action %q", bad)
		}
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"f":"all"}`}}); err == nil {
		t.Fatal("state accepted all filter spelling")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"f":"today"}`}}); err == nil {
		t.Fatal("state accepted today filter")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"x":true}`}}); err == nil {
		t.Fatal("list state accepted markdown flag")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"x":true,"m":"items"}`}}); err == nil {
		t.Fatal("items state accepted markdown flag")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"x":true,"m":"detail","p":"project-1","i":"item-1","f":"overdue"}`}}); err != nil {
		t.Fatalf("valid detail state rejected: %v", err)
	}
	oversizedRaw := []byte(`{"m":"","b":"` + strings.Repeat("<", 11000) + `"}`)
	if len(oversizedRaw) > wire.StateMost {
		t.Fatalf("test state raw length %d exceeds StateMost", len(oversizedRaw))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(oversizedRaw)}}); err == nil {
		t.Fatal("accepted state that re-encodes past StateMost")
	}
	rawLineSep := []byte(`{"m":"","b":"` + strings.Repeat("\u2028", 3600) + `"}`)
	if len(rawLineSep) > wire.StateMost {
		t.Fatalf("line-separator state raw length %d exceeds StateMost", len(rawLineSep))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(rawLineSep)}}); err == nil {
		t.Fatal("accepted state with escaped line separators past StateMost")
	}
	okRaw := []byte(`{"m":"","b":"` + strings.Repeat("a", 10000) + `"}`)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(okRaw)}}); err != nil {
		t.Fatalf("rejected valid near-limit state: %v", err)
	}
	_ = tx
}

func TestPlaneFocusFilterEmptyStateAndSparseZeroMatchHonesty(t *testing.T) {
	planeClearProxyEnv(t)
	var first []workItem
	for i := 1; i <= 50; i++ {
		first = append(first, planeDueTestItem(fmt.Sprintf("item-%d", i), fmt.Sprintf("Future %d", i), int64(i), "low", "2027-06-01"))
	}
	page2 := []workItem{planeDueTestItem("item-51", "Overdue on page two", 51, "high", "2026-12-28")}
	f := newPlaneDueTestServer(t, map[int][]workItem{1: first, 2: page2}, 2)
	a := f.app(planeFocusNow())
	tx := textsFor("en")
	base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ"})
	if err != nil {
		t.Fatal(err)
	}
	if rows := base.Sections[0]; len(planeFocusRowKeys(&rows)) != 50 || rows.More == nil {
		t.Fatalf("initial view rows=%d more=%+v", len(planeFocusRowKeys(&rows)), rows.More)
	}
	filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: base.State, Values: map[string]string{"focus": "overdue"}}})
	if err != nil || filtered.View == nil {
		t.Fatalf("filter overdue: %v %+v", err, filtered)
	}
	if err := wire.CheckView(filtered.View); err != nil {
		t.Fatal(err)
	}
	section := &filtered.View.Sections[0]
	if len(planeFocusRowKeys(section)) != 0 {
		t.Fatalf("unexpected rows on page one: %v", planeFocusRowKeys(section))
	}
	empty := planeFocusFind(section.Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
	if empty == nil || empty.Title != tx.noFocusMatchesMore || !strings.Contains(empty.Title, "loaded work items") || !strings.Contains(empty.Title, "More work items remain") {
		t.Fatalf("sparse zero-match empty = %+v", empty)
	}
	if section.More == nil {
		t.Fatal("sparse zero-match view lost More")
	}
	if section.Footer != "" {
		t.Fatalf("filter produced a false truncation footer: %q", section.Footer)
	}
	v3Base, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ"})
	if err != nil {
		t.Fatal(err)
	}
	v3Filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "focus-filter:overdue", State: v3Base.State}})
	if err != nil || v3Filtered.View == nil {
		t.Fatalf("v3 sparse filter: %v %+v", err, v3Filtered)
	}
	v3Section := &v3Filtered.View.Sections[0]
	if v3Section.More == nil || v3Section.More.Action.ID != "more:50:1:0" || v3Section.More.Action.Values["cursor"] != "50:1:0" {
		t.Fatalf("v3 More action = %+v", v3Section.More)
	}
	v3Next, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "more:50:1:0", State: v3Filtered.View.State}})
	if err != nil || v3Next.View == nil {
		t.Fatalf("v3 colon more: %v %+v", err, v3Next)
	}
	if err := wire.CheckView(v3Next.View); err != nil {
		t.Fatal(err)
	}
	if keys := planeFocusRowKeys(&v3Next.View.Sections[0]); len(keys) != 1 || keys[0] != "item-51" {
		t.Fatalf("v3 page two rows = %v", keys)
	}
	moreResult, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "more", State: filtered.View.State, Values: section.More.Action.Values}})
	if err != nil || moreResult.View == nil {
		t.Fatalf("more: %v %+v", err, moreResult)
	}
	if err := wire.CheckView(moreResult.View); err != nil {
		t.Fatal(err)
	}
	if keys := planeFocusRowKeys(&moreResult.View.Sections[0]); len(keys) != 1 || keys[0] != "item-51" {
		t.Fatalf("page two rows = %v", keys)
	}
	if st := planeFocusDecodeState(t, moreResult.View.State); st.FocusFilter != "overdue" || st.Cursor != "50:1:0" {
		t.Fatalf("page two state = %+v", st)
	}

	// Cap hit: loaded total is reported honestly while the filter itself does
	// not create truncation.
	allFuture := make([]workItem, 500)
	for i := range allFuture {
		allFuture[i] = planeDueTestItem(fmt.Sprintf("item-%d", i+1), fmt.Sprintf("Future %d", i+1), int64(i+1), "low", "2027-06-01")
	}
	capPages := map[int][]workItem{}
	for p := 0; p < 10; p++ {
		capPages[p+1] = allFuture[p*50 : min((p+1)*50, len(allFuture))]
	}
	cf := newPlaneDueTestServer(t, capPages, 10)
	ca := cf.app(planeFocusNow())
	capState := pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", Cursor: "50:5:0", History: []string{"", "50:1:0", "50:2:0", "50:3:0", "50:4:0"}, FocusFilter: "overdue"}
	cv, err := ca.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, capState)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(cv); err != nil {
		t.Fatal(err)
	}
	cs := &cv.Sections[0]
	if len(planeFocusRowKeys(cs)) != 0 || cs.More != nil {
		t.Fatalf("cap view rows=%v more=%+v", planeFocusRowKeys(cs), cs.More)
	}
	capEmpty := planeFocusFind(cs.Items, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
	if capEmpty == nil || capEmpty.Title != tx.noFocusMatches {
		t.Fatalf("cap empty = %+v", capEmpty)
	}
	wantFooter := fmt.Sprintf(tx.workItemsTruncated, 250)
	if cs.Footer != wantFooter || !strings.Contains(cs.Footer, "250") {
		t.Fatalf("cap footer = %q, want %q", cs.Footer, wantFooter)
	}

	small := newPlaneDueTestServer(t, map[int][]workItem{1: planeFocusItems()}, 1)
	sa := small.app(planeFocusNow())
	sv, err := sa.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", FocusFilter: "high"})
	if err != nil {
		t.Fatal(err)
	}
	if sv.Sections[0].Footer != "" {
		t.Fatalf("filter produced false truncation footer on complete list: %q", sv.Sections[0].Footer)
	}
	if len(planeFocusRowKeys(&sv.Sections[0])) != 3 {
		t.Fatalf("high filter rows = %v", planeFocusRowKeys(&sv.Sections[0]))
	}
}

func TestPlaneFocusFilterStateOverflowDegradesSafely(t *testing.T) {
	planeClearProxyEnv(t)
	f := newPlaneDueTestServer(t, map[int][]workItem{1: planeFocusItems()}, 1)
	a := f.app(planeFocusNow())

	best := -1
	for n := 1000; n <= 1300; n++ {
		desc := strings.Repeat("<", n) + strings.Repeat("a", 10000-n)
		st := pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", Description: desc}
		raw := ext.EncodeState(st)
		if len(raw) > wire.StateMost {
			continue
		}
		withFilter := st
		withFilter.FocusFilter = "overdue"
		if len(ext.EncodeState(withFilter)) > wire.StateMost {
			best = n
			break
		}
	}
	if best < 0 {
		t.Fatal("could not construct near-limit state for mutation test")
	}
	st := pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", Description: strings.Repeat("<", best) + strings.Repeat("a", 10000-best)}
	rawState := ext.EncodeState(st)
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: rawState}}); err != nil {
		t.Fatalf("near-limit state rejected by readState: %v", err)
	}
	result, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "focus-filter", State: rawState, Values: map[string]string{"focus": "overdue"}}})
	if err != nil || result.View == nil {
		t.Fatalf("focus-filter on near-limit state: %v %+v", err, result)
	}
	if err := wire.CheckView(result.View); err != nil {
		t.Fatalf("mutated view CheckView: %v", err)
	}
	if len(result.View.State) > wire.StateMost {
		t.Fatalf("mutated state exceeds StateMost: %d", len(result.View.State))
	}
	if decoded := planeFocusDecodeState(t, result.View.State); decoded.FocusFilter != "overdue" {
		t.Fatalf("mutated state lost filter: %+v", decoded)
	}

	var many []workItem
	for i := 1; i <= 51; i++ {
		many = append(many, planeDueTestItem(fmt.Sprintf("item-%d", i), fmt.Sprintf("Item %d", i), int64(i), "high", "2026-12-29"))
	}
	mf := newPlaneDueTestServer(t, map[int][]workItem{1: many[:50], 2: many[50:]}, 2)
	ma := mf.app(planeFocusNow())
	big, err := ma.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Description: strings.Repeat("x", wire.StateMost)})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(big); err != nil {
		t.Fatalf("oversized state view CheckView: %v", err)
	}
	if len(big.State) > wire.StateMost {
		t.Fatalf("oversized state view exceeds StateMost: %d", len(big.State))
	}
	if big.Sections[0].More != nil {
		t.Fatalf("oversized next state still mounted More: %+v", big.Sections[0].More)
	}

	// Detail view with ShowMarkdown near the state limit must still render.
	detailState := pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: "overdue-high", Description: strings.Repeat("x", wire.StateMost), ShowMarkdown: true}
	mdv, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, detailState)
	if err != nil {
		t.Fatalf("detail ShowMarkdown overflow: %v", err)
	}
	if err := wire.CheckView(mdv); err != nil {
		t.Fatalf("detail ShowMarkdown overflow CheckView: %v", err)
	}
	if len(mdv.State) > wire.StateMost {
		t.Fatalf("detail state exceeds StateMost: %d", len(mdv.State))
	}
	if mdvState := planeFocusDecodeState(t, mdv.State); !mdvState.ShowMarkdown || mdvState.Mode != "detail" {
		t.Fatalf("detail state lost ShowMarkdown: %+v", mdvState)
	}
	if planeFocusSection(mdv, textsFor("en").markdownTitle) == nil {
		t.Fatal("detail view lost Markdown section after state degradation")
	}

	// Push state overflow degrades to a bounded state or no Push.
	editItem := planeFocusItems()[0]
	hugeDetail := detailViewWithToken(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", ProjectID: "project-1", ProjectName: strings.Repeat("N", wire.StateMost), WorkItemID: editItem.ID}, editItem, "", "")
	if err := wire.CheckView(hugeDetail); err != nil {
		t.Fatalf("huge project name detail CheckView: %v", err)
	}
	editBtn := planeFocusFind(hugeDetail.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "edit" })
	if editBtn == nil || editBtn.Action.Push == nil || len(editBtn.Action.Push.State) > wire.StateMost {
		t.Fatalf("edit push state not bounded: %+v", editBtn)
	}
	hugeProjectDetail := detailViewWithToken(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "detail", ProjectID: strings.Repeat("p", wire.StateMost), WorkItemID: "item-1"}, editItem, "", "")
	if err := wire.CheckView(hugeProjectDetail); err != nil {
		t.Fatalf("huge project id detail CheckView: %v", err)
	}
	if len(hugeProjectDetail.State) > wire.StateMost {
		t.Fatalf("huge project id detail state exceeds StateMost: %d", len(hugeProjectDetail.State))
	}
	editBtn = planeFocusFind(hugeProjectDetail.Sections[0].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "edit" })
	if editBtn == nil || editBtn.Action.Push != nil {
		t.Fatalf("unbounded edit push was not dropped: %+v", editBtn)
	}

	createViewOverflow, err := ma.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: strings.Repeat("N", wire.StateMost), Identifier: "READ"})
	if err != nil {
		t.Fatalf("huge project name items: %v", err)
	}
	if err := wire.CheckView(createViewOverflow); err != nil {
		t.Fatalf("huge project name items CheckView: %v", err)
	}
	if len(createViewOverflow.State) > wire.StateMost {
		t.Fatalf("huge project name items state exceeds StateMost: %d", len(createViewOverflow.State))
	}
	createBtn := planeFocusFind(createViewOverflow.Sections[2].Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "create" })
	if createBtn == nil || createBtn.Action.Push == nil || len(createBtn.Action.Push.State) > wire.StateMost {
		t.Fatalf("create push state not bounded: %+v", createBtn)
	}
}

func TestPlaneFocusFilterTimeZoneDeterminism(t *testing.T) {
	planeClearProxyEnv(t)
	f := newPlaneDueTestServer(t, map[int][]workItem{1: planeFocusItems()}, 1)
	instant := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, filter := range []string{"high", "overdue"} {
		var baseline string
		for _, zone := range []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)} {
			a := &app{client: newClient(f.srv.URL, testToken), workspace: "personal", receipts: newWriteStore(""), now: func() time.Time { return instant.In(zone) }}
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", FocusFilter: filter})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			text := planeFocusAllText(v)
			if baseline == "" {
				baseline = text
			} else if text != baseline {
				t.Fatalf("%s view depends on local zone:\n%s\n---\n%s", filter, baseline, text)
			}
		}
	}
}

func TestPlaneFocusFilterPropertyBoundedAndConsistent(t *testing.T) {
	planeClearProxyEnv(t)
	coverage := map[string]int{}
	note := func(key string) { coverage[key]++ }
	filters := []string{"", "high", "overdue"}
	locales := []string{"en", "zh-Hans", "ja"}
	for seed := range 16 {
		rng := rand.New(rand.NewPCG(uint64(seed*65537+7), uint64(seed*31337+11)))
		now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
		total := 8 + rng.IntN(60)
		filter := filters[seed%3]
		if seed%5 == 0 {
			filter = "overdue"
		}
		version := 1 + seed%6
		locale := locales[seed%3]
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		items := make([]workItem, 0, total+1)
		items = append(items, workItem{ID: "completed-overdue", Name: "Completed overdue", SequenceID: 900, Priority: "urgent", TargetDate: today.AddDate(0, 0, -1).Format("2006-01-02"), State: entityRef{ID: "s-done", Name: "Done", Group: "completed"}})
		for i := range total {
			item := workItem{
				ID:         fmt.Sprintf("item-%d", i+1),
				Name:       fmt.Sprintf("Item %d 任务", i+1),
				SequenceID: int64(i + 1),
				State:      entityRef{ID: "s-start", Name: "Started", Group: "started"},
			}
			item.Priority = []string{"urgent", "high", "medium", "low", "none", "", "weird"}[rng.IntN(7)]
			if seed%5 == 0 {
				item.TargetDate = today.AddDate(0, 0, 30+rng.IntN(200)).Format("2006-01-02")
			} else {
				switch rng.IntN(6) {
				case 0:
					item.TargetDate = today.AddDate(0, 0, -1-rng.IntN(5)).Format("2006-01-02")
				case 1:
					item.TargetDate = today.Format("2006-01-02")
				case 2:
					item.TargetDate = today.AddDate(0, 0, 1+rng.IntN(10)).Format("2006-01-02")
				case 3:
					item.TargetDate = ""
				default:
					item.TargetDate = today.AddDate(0, 0, 20+rng.IntN(100)).Format("2006-01-02")
				}
			}
			items = append(items, item)
		}
		pages := map[int][]workItem{}
		for start := 0; start < len(items); start += 50 {
			pages[start/50+1] = items[start:min(start+50, len(items))]
		}
		pageCount := len(pages)
		f := newPlaneDueTestServer(t, pages, pageCount)
		a := f.app(now)
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", FocusFilter: filter})
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("seed %d CheckView: %v", seed, err)
		}
		if len(v.State) > wire.StateMost {
			t.Fatalf("seed %d state exceeds StateMost: %d", seed, len(v.State))
		}
		propMatch := func(item workItem) bool {
			switch filter {
			case "":
				return true
			case "high":
				p := strings.ToLower(strings.TrimSpace(item.Priority))
				return p == "urgent" || p == "high"
			case "overdue":
				if strings.EqualFold(strings.TrimSpace(item.State.Group), "completed") {
					return false
				}
				raw := strings.TrimSpace(item.TargetDate)
				if len(raw) != 10 {
					return false
				}
				parsed, err := time.Parse("2006-01-02", raw)
				if err != nil || parsed.Year() <= 1 {
					return false
				}
				return parsed.UTC().Before(today)
			default:
				return false
			}
		}
		var expectedKeys []string
		loaded := items[:min(len(items), 50)]
		for _, item := range loaded {
			if !propMatch(item) {
				continue
			}
			if item.SequenceID > 0 {
				expectedKeys = append(expectedKeys, fmt.Sprintf("item-%d", item.SequenceID))
			} else {
				expectedKeys = append(expectedKeys, boundedKey("item-", item.ID))
			}
		}
		gotKeys := planeFocusRowKeys(&v.Sections[0])
		if len(gotKeys) != len(expectedKeys) {
			t.Fatalf("seed %d rows = %d, want %d", seed, len(gotKeys), len(expectedKeys))
		}
		for i := range gotKeys {
			if gotKeys[i] != expectedKeys[i] {
				t.Fatalf("seed %d row %d = %q, want %q", seed, i, gotKeys[i], expectedKeys[i])
			}
		}
		tx := textsFor(locale)
		status := planeFocusFind(planeFocusSection(v, tx.focusFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentText })
		if status == nil || !strings.Contains(status.Text, fmt.Sprintf("%d", len(expectedKeys))) {
			t.Fatalf("seed %d status = %+v", seed, status)
		}
		seg := planeFocusFind(planeFocusSection(v, tx.focusFilter).Items, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
		if version >= 2 && seg == nil {
			t.Fatalf("seed %d missing segmented on v%d", seed, version)
		}
		if version < 2 && seg != nil {
			t.Fatalf("seed %d v1 has segmented", seed)
		}
		clear := planeFocusFind(planeFocusSection(v, tx.focusFilter).Items, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-focus-filter" })
		if (filter != "" && clear == nil) || (filter == "" && clear != nil) {
			t.Fatalf("seed %d clear button mismatch for filter %q", seed, filter)
		}
		if filter == "overdue" {
			note("filter_overdue")
			for _, key := range gotKeys {
				if key == "item-900" {
					t.Fatalf("seed %d completed overdue item was not excluded", seed)
				}
			}
			for _, key := range expectedKeys {
				if key == "item-900" {
					t.Fatalf("seed %d oracle included completed overdue item", seed)
				}
			}
			note("completed_overdue_excluded")
		} else if filter == "high" {
			note("filter_high")
		} else {
			note("filter_all")
		}
		if len(expectedKeys) == 0 {
			note("matched_zero")
		} else {
			note("matched_positive")
		}
		note(fmt.Sprintf("version_%d", version))
		note("locale_" + locale)
	}
	for _, key := range []string{
		"filter_all", "filter_high", "filter_overdue", "matched_zero", "matched_positive",
		"completed_overdue_excluded", "version_1", "version_2", "version_3", "version_4", "version_5", "version_6",
		"locale_en", "locale_zh-Hans", "locale_ja",
	} {
		if coverage[key] == 0 {
			t.Fatalf("focus filter property coverage missed %q: %v", key, coverage)
		}
	}
}

func TestPlaneProjectActionKeepsOlderUIVersionsWorking(t *testing.T) {
	planeClearProxyEnv(t)
	f := newPlaneDueTestServer(t, map[int][]workItem{1: planeFocusItems()}, 1)
	f.projects = []project{{ID: "project-1", Name: "Reading", Identifier: "READ"}}
	a := f.app(planeFocusNow())
	v3, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v3); err != nil {
		t.Fatal(err)
	}
	row := v3.Sections[0].Items[0]
	if row.Action == nil || row.Action.ID != "project:project-1" {
		t.Fatalf("v3 project row action = %+v", row.Action)
	}
	opened, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: row.Action.ID, State: v3.State}})
	if err != nil || opened.View == nil {
		t.Fatalf("v3 project colon action: %v %+v", err, opened)
	}
	if err := wire.CheckView(opened.View); err != nil {
		t.Fatal(err)
	}
	st := planeFocusDecodeState(t, opened.View.State)
	if st.Mode != "items" || st.ProjectID != "project-1" || st.ProjectName != "project-1" {
		t.Fatalf("v3 project state = %+v", st)
	}
	if keys := planeFocusRowKeys(&opened.View.Sections[0]); len(keys) != 6 {
		t.Fatalf("v3 project rows = %v", keys)
	}
	openedWithValues, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "project:project-1", State: v3.State, Values: map[string]string{"name": "Reading", "identifier": "READ"}}})
	if err != nil || openedWithValues.View == nil {
		t.Fatalf("v3 project colon action with values: %v", err)
	}
	if st := planeFocusDecodeState(t, openedWithValues.View.State); st.ProjectName != "Reading" || st.Identifier != "READ" {
		t.Fatalf("v3 project state with values = %+v", st)
	}
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, Action: "project:bad/id", State: v3.State}}); err == nil {
		t.Fatal("accepted invalid project colon action")
	}
	v6, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if row := v6.Sections[0].Items[0]; row.Action == nil || row.Action.ID != "project" || row.Action.Values["id"] != "project-1" {
		t.Fatalf("v6 project row action = %+v", row.Action)
	}
}

func TestPlaneListCapMidBatchReportsLoadedTotal(t *testing.T) {
	planeClearProxyEnv(t)
	pages := map[int][]workItem{}
	seq := int64(0)
	for p := 1; p <= 5; p++ {
		for i := 0; i < 48; i++ {
			seq++
			pages[p] = append(pages[p], planeDueTestItem(fmt.Sprintf("item-%d", seq), fmt.Sprintf("Item %d", seq), seq, "high", "2026-12-29"))
		}
	}
	for i := 0; i < 50; i++ {
		seq++
		pages[6] = append(pages[6], planeDueTestItem(fmt.Sprintf("item-%d", seq), fmt.Sprintf("Item %d", seq), seq, "high", "2026-12-29"))
	}
	f := newPlaneDueTestServer(t, pages, 6)
	a := f.app(planeFocusNow())
	st := pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", Cursor: "50:5:0", History: []string{"", "50:1:0", "50:2:0", "50:3:0", "50:4:0"}}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	sec := &v.Sections[0]
	if len(planeFocusRowKeys(sec)) != 250 || sec.More != nil {
		t.Fatalf("mid-batch cap rows=%d more=%+v", len(planeFocusRowKeys(sec)), sec.More)
	}
	wantFooter := fmt.Sprintf(textsFor("en").workItemsTruncated, 250)
	if sec.Footer != wantFooter {
		t.Fatalf("mid-batch cap footer = %q, want %q", sec.Footer, wantFooter)
	}
}

func TestPlaneInvisibleOnlyNamesStayRenderable(t *testing.T) {
	planeClearProxyEnv(t)
	invisible := planeDueTestItem("invisible", "\u200d", 7, "high", "2026-12-29")
	invisible.DescriptionStripped = "Body"
	visible := planeDueTestItem("visible", "Visible", 8, "high", "2026-12-29")
	f := newPlaneDueTestServer(t, map[int][]workItem{1: {invisible, visible}}, 1)
	f.projects = []project{{ID: "project-1", Name: "\u200d", Identifier: "BAD"}, {ID: "project-2", Name: "Reading", Identifier: "READ"}}
	a := f.app(planeFocusNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	list, err := a.page(t.Context(), r, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ"})
	if err != nil {
		t.Fatalf("list with invisible-only name: %v", err)
	}
	if err := wire.CheckView(list); err != nil {
		t.Fatalf("list with invisible-only name CheckView: %v", err)
	}
	if keys := planeFocusRowKeys(&list.Sections[0]); len(keys) != 1 || keys[0] != "item-8" {
		t.Fatalf("invisible-only item rows = %v", keys)
	}
	projects, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatalf("projects with invisible-only name: %v", err)
	}
	if err := wire.CheckView(projects); err != nil {
		t.Fatalf("projects with invisible-only name CheckView: %v", err)
	}
	if len(projects.Sections[0].Items) != 1 || projects.Sections[0].Items[0].Title != "Reading" {
		t.Fatalf("invisible-only project rows = %+v", projects.Sections[0].Items)
	}
	detail, err := a.page(t.Context(), r, pageState{Mode: "detail", ProjectID: "project-1", WorkItemID: "invisible"})
	if err != nil {
		t.Fatalf("detail with invisible-only name: %v", err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatalf("detail with invisible-only name CheckView: %v", err)
	}
	if detail.Title != "#7" {
		t.Fatalf("detail title = %q, want #7", detail.Title)
	}
	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "review-create", State: ext.EncodeState(pageState{Mode: "create", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", DraftID: "d-inv"}), Values: map[string]string{"name": "\u200d", "description": "Body", "priority": "high"}}})
	if err != nil || review.View == nil {
		t.Fatalf("review-create invisible name: %v %+v", err, review)
	}
	if err := wire.CheckView(review.View); err != nil {
		t.Fatalf("review-create invisible name CheckView: %v", err)
	}
	if st := planeFocusDecodeState(t, review.View.State); st.Name != "\u200d" {
		t.Fatalf("invisible draft name altered: %q", st.Name)
	}
}

func TestPlaneFocusFilterExcludesCompletedAndCancelledOverdue(t *testing.T) {
	planeClearProxyEnv(t)
	items := []workItem{
		planeDueTestItem("open-overdue", "Open overdue", 1, "high", "2026-12-28"),
		planeDueTestItem("done-overdue", "Done overdue", 2, "high", "2026-12-28"),
		planeDueTestItem("cancel-overdue", "Cancel overdue", 3, "high", "2026-12-28"),
		planeDueTestItem("open-today", "Open today", 4, "high", "2026-12-29"),
	}
	items[1].State.Group = "completed"
	items[2].State.Group = "cancelled"
	f := newPlaneDueTestServer(t, map[int][]workItem{1: items}, 1)
	a := f.app(planeFocusNow())
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "items", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", FocusFilter: "overdue"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if keys := planeFocusRowKeys(&v.Sections[0]); len(keys) != 1 || keys[0] != "item-1" {
		t.Fatalf("overdue rows = %v, want only open overdue item", keys)
	}
}

func TestPlaneStateDegradationPreservesProjectIdentity(t *testing.T) {
	planeClearProxyEnv(t)
	f := newPlaneDueTestServer(t, map[int][]workItem{1: planeFocusItems()}, 1)
	a := f.app(planeFocusNow())
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	itemsView, err := a.page(t.Context(), r, pageState{Mode: "items", ProjectID: "project-1", ProjectName: strings.Repeat("N", wire.StateMost), Identifier: "READ", FocusFilter: "overdue"})
	if err != nil {
		t.Fatalf("items huge project name: %v", err)
	}
	if err := wire.CheckView(itemsView); err != nil {
		t.Fatalf("items huge project name CheckView: %v", err)
	}
	if len(itemsView.State) > wire.StateMost {
		t.Fatalf("items state exceeds StateMost: %d", len(itemsView.State))
	}
	itemsState := planeFocusDecodeState(t, itemsView.State)
	if itemsState.Mode != "items" || itemsState.ProjectID != "project-1" {
		t.Fatalf("items degraded state lost identity: %+v", itemsState)
	}
	if itemsState.ProjectName != "" || itemsState.FocusFilter != "" {
		t.Fatalf("items degraded state kept oversized optional fields: %+v", itemsState)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: itemsView.State}}); err != nil {
		t.Fatalf("degraded items state rejected by readState: %v", err)
	}
	nextItems, err := a.page(t.Context(), r, itemsState)
	if err != nil || wire.CheckView(nextItems) != nil {
		t.Fatalf("next items request after degradation: %v %v", err, wire.CheckView(nextItems))
	}

	detailBase := pageState{Mode: "detail", ProjectID: "project-1", ProjectName: strings.Repeat("N", wire.StateMost), Identifier: "READ", WorkItemID: "overdue-high", FocusFilter: "high", ShowMarkdown: true}
	rawDetail, err := encodeStateBounded(detailBase)
	if err != nil {
		t.Fatalf("encodeStateBounded detail: %v", err)
	}
	detailState := planeFocusDecodeState(t, rawDetail)
	if detailState.Mode != "detail" || detailState.ProjectID != "project-1" || detailState.WorkItemID != "overdue-high" {
		t.Fatalf("detail degraded state lost identity: %+v", detailState)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: rawDetail}}); err != nil {
		t.Fatalf("degraded detail state rejected by readState: %v", err)
	}
	nextDetail, err := a.page(t.Context(), r, detailState)
	if err != nil || wire.CheckView(nextDetail) != nil {
		t.Fatalf("next detail request after degradation: %v %v", err, wire.CheckView(nextDetail))
	}

	rawItems, err := encodeStateBounded(pageState{Mode: "items", ProjectID: "project-1", ProjectName: strings.Repeat("N", wire.StateMost), Identifier: "READ", History: []string{strings.Repeat("h", wire.StateMost)}, Cursor: strings.Repeat("c", wire.StateMost), FocusFilter: "overdue"})
	if err != nil {
		t.Fatalf("encodeStateBounded items hierarchy: %v", err)
	}
	hierItems := planeFocusDecodeState(t, rawItems)
	if hierItems.Mode != "items" || hierItems.ProjectID != "project-1" || len(hierItems.History) != 0 || hierItems.Cursor != "" || hierItems.FocusFilter != "" || hierItems.ProjectName != "" {
		t.Fatalf("items hierarchy wrong: %+v", hierItems)
	}
	rawHistory := pageState{Mode: "detail", ProjectID: "project-1", ProjectName: "Reading", Identifier: "READ", WorkItemID: "overdue-high", FocusFilter: "high", ShowMarkdown: true, History: []string{strings.Repeat("h", wire.StateMost)}}
	encodedHistory, err := encodeStateBounded(rawHistory)
	if err != nil {
		t.Fatalf("encodeStateBounded detail history: %v", err)
	}
	hierDetail := planeFocusDecodeState(t, encodedHistory)
	if hierDetail.ProjectID != "project-1" || hierDetail.WorkItemID != "overdue-high" || len(hierDetail.History) != 0 || !hierDetail.ShowMarkdown || hierDetail.FocusFilter != "high" {
		t.Fatalf("detail history drop wrong: %+v", hierDetail)
	}

	// When even the minimal identity state cannot fit, the view falls back to
	// the empty root state instead of an invalid state missing ProjectID.
	hugeRoot, err := encodeStateBounded(pageState{Mode: "detail", ProjectID: strings.Repeat("p", wire.StateMost), WorkItemID: "item-1"})
	if err == nil {
		t.Fatalf("expected minimal oversized identity to fail, got %q", hugeRoot)
	}
	fallback := detailViewWithToken(r, pageState{Mode: "detail", ProjectID: strings.Repeat("p", wire.StateMost), WorkItemID: "overdue-high"}, planeFocusItems()[0], "", "")
	if err := wire.CheckView(fallback); err != nil {
		t.Fatalf("fallback detail CheckView: %v", err)
	}
	if fallback.State != "{}" {
		t.Fatalf("fallback state = %q, want {}", fallback.State)
	}
	fallbackState := planeFocusDecodeState(t, fallback.State)
	if fallbackState.Mode != "" || fallbackState.ProjectID != "" || fallbackState.WorkItemID != "" || len(fallbackState.History) != 0 {
		t.Fatalf("fallback state decoded = %+v", fallbackState)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: fallback.State}}); err != nil {
		t.Fatalf("empty root fallback rejected by readState: %v", err)
	}
	rootView, err := a.page(t.Context(), r, fallbackState)
	if err != nil || wire.CheckView(rootView) != nil {
		t.Fatalf("root page after fallback: %v %v", err, wire.CheckView(rootView))
	}
}
