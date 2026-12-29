package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func pageUIRequest(locale string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC"}}
}

func withPageAction(r *ext.UIRequest, action string, st pageState, values map[string]string) *ext.UIRequest {
	r.Action = action
	r.State = ext.EncodeState(st)
	r.Values = values
	return r
}

func decodePageState(t *testing.T, v *wire.View) pageState {
	t.Helper()
	if v == nil || v.State == "" {
		t.Fatal("view carries no state")
	}
	var st pageState
	if err := json.Unmarshal([]byte(v.State), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func findComponent(v *wire.View, match func(wire.Component) bool) *wire.Component {
	if v == nil {
		return nil
	}
	for si := range v.Sections {
		for ii := range v.Sections[si].Items {
			if match(v.Sections[si].Items[ii]) {
				return &v.Sections[si].Items[ii]
			}
		}
	}
	return nil
}

func viewComponentCount(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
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

func viewJSON(t *testing.T, v *wire.View) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func samplePageTasks() []task {
	today, yesterday, tomorrow := labelDates()
	return []task{
		{ID: "t1", Content: "Task one", Labels: []string{"reading", "later"}, Priority: 4, Due: &dueDate{Date: today}, ProjectID: "proj-1", SectionID: "sec-1"},
		{ID: "t2", Content: "Task two", Labels: []string{"reading"}, Priority: 1, Due: &dueDate{Date: tomorrow}},
		{ID: "t3", Content: "Task three", Labels: []string{"later"}, Priority: 3, Due: &dueDate{Date: yesterday}},
		{ID: "t4", Content: "Task four", Labels: []string{"news"}, Priority: 2},
		{ID: "t5", Content: "Task five", Labels: []string{"reading", "news"}, Priority: 4, Due: &dueDate{Date: today}, ProjectID: "proj-1"},
		{ID: "t6", Content: "Task six", Priority: 1},
	}
}

func newSamplePageApp(t *testing.T) (*app, *scriptedTodoist) {
	t.Helper()
	freezeNow(t)
	f := newScriptedTodoist(t, map[string][]task{"": samplePageTasks()}, nil)
	f.setContext([]project{{ID: "proj-1", Name: "Work"}}, []section{{ID: "sec-1", ProjectID: "proj-1", Name: "Planning"}}, nil)
	return f.app(), f
}

func TestListShowsBoundedPopularLabelsAndFiltersLoadedTasks(t *testing.T) {
	a, _ := newSamplePageApp(t)
	r := pageUIRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 3 {
		t.Fatalf("sections = %d, want list, label filter and markdown", len(v.Sections))
	}
	if keys := strings.Join(rowKeys(v.Sections[0]), ","); keys != "task-t1,task-t2,task-t3,task-t4,task-t5,task-t6" {
		t.Fatalf("rows = %s", keys)
	}
	labelSec := v.Sections[1]
	if labelSec.Title != "Filter by label" {
		t.Fatalf("label section title = %q", labelSec.Title)
	}
	seg := findComponent(&wire.View{Sections: []wire.Section{labelSec}}, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Name != "label" || seg.Action == nil || seg.Action.ID != "label" {
		t.Fatalf("segmented label filter missing: %+v", labelSec.Items)
	}
	// Top labels: reading (3), then later (2) and news (2) in name order.
	if len(seg.Choices) != 4 {
		t.Fatalf("choices = %+v", seg.Choices)
	}
	if seg.Choices[0].Value != labelAllValue || seg.Value != labelAllValue || seg.Choices[0].Title != "All labels" {
		t.Fatalf("all-labels choice/value = %+v / %q", seg.Choices[0], seg.Value)
	}
	if seg.Choices[1].Value != "reading" || seg.Choices[2].Value != "later" || seg.Choices[3].Value != "news" {
		t.Fatalf("popular label order = %+v", seg.Choices)
	}
	for _, ch := range seg.Choices {
		if len([]rune(ch.Title)) > 12 {
			t.Fatalf("segmented choice title over 12 runes: %q", ch.Title)
		}
	}

	// Selecting a label filters the loaded list and shows the active label, its
	// matching loaded count and a dedicated clear button.
	act := withPageAction(r, "label", pageState{View: "all"}, map[string]string{"label": "reading"})
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("label action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "task-t1,task-t2,task-t5" {
		t.Fatalf("filtered rows = %s", keys)
	}
	active := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Label: reading")
	})
	if active == nil || !strings.Contains(active.Text, "3 matching loaded tasks") {
		t.Fatalf("active label text missing: %+v", res.View.Sections[1].Items)
	}
	clear := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "Clear label filter"
	})
	if clear == nil || clear.Action == nil || clear.Action.ID != "clear-label" {
		t.Fatalf("clear label button missing: %+v", res.View.Sections[1].Items)
	}
	seg = findComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "reading" {
		t.Fatalf("active segmented value = %+v", seg)
	}
	if st := decodePageState(t, res.View); st.Label != "reading" || st.View != "all" {
		t.Fatalf("state after label action = %+v", st)
	}

	// Case-insensitive direct values work too.
	plain := withPageAction(r, "label", pageState{View: "all"}, map[string]string{"label": "READING"})
	res, err = a.action(t.Context(), plain)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("plain label action: %+v %v", res, err)
	}

	// Clearing restores the whole loaded list.
	clearing := withPageAction(r, "clear-label", pageState{View: "all", Label: "reading"}, nil)
	res, err = a.action(t.Context(), clearing)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 6 {
		t.Fatalf("clear action: %+v %v", res, err)
	}
	if decodePageState(t, res.View).Label != "" {
		t.Fatal("clear action retained the label")
	}

	// The all-labels sentinel and an empty segmented value also clear.
	for _, value := range []string{labelAllValue, ""} {
		act := withPageAction(r, "label", pageState{View: "all", Label: "reading"}, map[string]string{"label": value})
		res, err := a.action(t.Context(), act)
		if err != nil || decodePageState(t, res.View).Label != "" || len(rowKeys(res.View.Sections[0])) != 6 {
			t.Fatalf("sentinel clear %q: %v %+v", value, err, res)
		}
	}

	// Invalid label values are rejected.
	splitSecretLabel := "split-" + testToken[:4] + "\u200b" + testToken[4:]
	for _, bad := range []string{" ", strings.Repeat("t", maxLabelRunes+1), "\u202e\u200e", "\u200b", "[REDACTED]", "secret-" + testToken, splitSecretLabel} {
		act := withPageAction(r, "label", pageState{View: "all"}, map[string]string{"label": bad})
		if _, err := a.action(t.Context(), act); err == nil {
			t.Fatalf("accepted invalid label action %q", bad)
		}
		old := withPageAction(pageUIRequest("en", 1), labelActionPrefix+bad, pageState{View: "all"}, nil)
		if _, err := a.action(t.Context(), old); err == nil {
			t.Fatalf("accepted invalid old-UI label action %q", bad)
		}
	}
}

func TestListLabelFilterSurvivesDetailAndBack(t *testing.T) {
	a, _ := newSamplePageApp(t)
	r := pageUIRequest("en", 6)
	filtered := pageState{View: "all", Label: "reading"}
	v, err := a.page(t.Context(), r, filtered)
	if err != nil || len(rowKeys(v.Sections[0])) != 3 {
		t.Fatalf("filtered list: %v", err)
	}

	detail := withPageAction(r, "detail", filtered, map[string]string{"id": "t1"})
	res, err := a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail action: %v", err)
	}
	st := decodePageState(t, res.View)
	if st.Mode != "detail" || st.TaskID != "t1" || st.Label != "reading" || st.ShowMarkdown {
		t.Fatalf("detail state = %+v", st)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}

	back := withPageAction(r, "back", st, nil)
	res, err = a.action(t.Context(), back)
	if err != nil || res.View == nil {
		t.Fatalf("back action: %v", err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "task-t1,task-t2,task-t5" {
		t.Fatalf("label filter lost after back: %s", keys)
	}
	if findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Label: reading")
	}) == nil {
		t.Fatal("active label missing after back")
	}
	st = decodePageState(t, res.View)
	if st.Label != "reading" || st.Mode != "list" {
		t.Fatalf("state after back = %+v", st)
	}

	// The old-app detail prefix preserves the active label filter too.
	prefixed := withPageAction(pageUIRequest("en", 1), detailActionPrefix+"t2", filtered, nil)
	res, err = a.action(t.Context(), prefixed)
	if err != nil || decodePageState(t, res.View).Label != "reading" || decodePageState(t, res.View).TaskID != "t2" {
		t.Fatalf("prefixed detail action: %v %+v", err, res)
	}

	// Switching view or searching clears the label filter; Load more keeps it.
	for _, tc := range []struct {
		name   string
		action string
		values map[string]string
	}{
		{"view", "view", map[string]string{"view": "today"}},
		{"search", "search", map[string]string{"q": "Task"}},
		{"more", "more", map[string]string{"offset": "1"}},
	} {
		req := withPageAction(r, tc.action, pageState{View: "all", Label: "reading"}, tc.values)
		res, err := a.action(t.Context(), req)
		if err != nil || res.View == nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		st := decodePageState(t, res.View)
		if tc.name == "more" {
			if st.Label != "reading" || st.Pages != 1 {
				t.Fatalf("more state = %+v", st)
			}
		} else if st.Label != "" {
			t.Fatalf("%s retained label: %+v", tc.name, st)
		}
	}

	// Label filtering is rejected outside the list state.
	for _, st := range []pageState{
		{Mode: "detail", TaskID: "t1", CreateID: "d1"},
		{Mode: "create", CreateID: "d1"},
		{Mode: "review", CreateID: "d1"},
	} {
		for _, req := range []*ext.UIRequest{
			withPageAction(pageUIRequest("en", 1), labelActionPrefix+"reading", st, nil),
			withPageAction(pageUIRequest("en", 1), detailActionPrefix+"t2", st, nil),
			withPageAction(pageUIRequest("en", 6), "label", st, map[string]string{"label": "reading"}),
			withPageAction(pageUIRequest("en", 6), "clear-label", st, nil),
			withPageAction(pageUIRequest("en", 6), "markdown", st, nil),
		} {
			if _, err := a.action(t.Context(), req); err == nil {
				t.Fatalf("action %q accepted in mode %q", req.Action, st.Mode)
			}
		}
	}
}

func TestListLabelFilterDegradesSegmentedByUIVersionAndTitleLength(t *testing.T) {
	a, _ := newSamplePageApp(t)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			for _, st := range []pageState{{View: "all"}, {View: "all", Label: "reading"}, {View: "all", Label: "missing"}} {
				r := pageUIRequest(locale, version)
				v, err := a.page(t.Context(), r, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v: CheckView: %v", locale, version, st, err)
				}
				if n := viewComponentCount(v); n > 300 {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				if version < minSegmentedUIVersion {
					if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
						t.Fatalf("%s v%d used segmented below UI version %d", locale, version, minSegmentedUIVersion)
					}
					btn := findComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, labelActionPrefix)
					})
					if btn == nil {
						t.Fatalf("%s v%d missing label buttons: %+v", locale, version, v.Sections)
					}
				} else {
					seg := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
					if seg == nil || seg.Name != "label" {
						t.Fatalf("%s v%d missing segmented label filter", locale, version)
					}
				}
				if st.Label == "missing" {
					tx := textsFor(locale)
					empty := findComponent(v, func(c wire.Component) bool {
						return (c.Type == wire.ComponentEmpty && c.Title == tx.noLabelTasks) ||
							(c.Type == wire.ComponentText && c.Text == tx.noLabelTasks)
					})
					if empty == nil {
						t.Fatalf("%s v%d missing no-label empty state: %+v", locale, version, v.Sections[0].Items)
					}
					if findComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "clear-label"
					}) == nil {
						t.Fatalf("%s v%d clear button missing", locale, version)
					}
				}
			}
		}
	}

	// Labels over 12 runes degrade the segmented control to buttons.
	longA := "documentation-architecture"
	longB := "documentation-operations"
	lf := newScriptedTodoist(t, map[string][]task{"": {
		{ID: "a", Content: "A", Labels: []string{longA}},
		{ID: "b", Content: "B", Labels: []string{longB}},
	}}, nil)
	la := lf.app()
	for _, version := range []int{1, 6} {
		for _, st := range []pageState{{View: "all"}, {View: "all", Label: longA}, {View: "all", Label: "another-long-active-label"}} {
			v, err := la.page(t.Context(), pageUIRequest("en", version), st)
			if err != nil {
				t.Fatalf("v%d %+v: %v", version, st, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("v%d %+v: %v", version, st, err)
			}
			if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
				t.Fatalf("v%d %+v: segmented used for labels over 12 runes", version, st)
			}
			btn := findComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Title == longB && c.Action != nil
			})
			if btn == nil {
				t.Fatalf("v%d %+v: long label button missing: %+v", version, st, v.Sections)
			}
			if version < minActionValuesUIVersion && btn.Action.ID != labelActionPrefix+longB {
				t.Fatalf("v%d long label action id = %q", version, btn.Action.ID)
			}
			if version >= minActionValuesUIVersion && (btn.Action.ID != "label" || btn.Action.Values["label"] != longB) {
				t.Fatalf("v%d long label action = %+v", version, btn.Action)
			}
		}
	}
	v, err := la.page(t.Context(), pageUIRequest("en", 6), pageState{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	btn := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == longA && c.Action != nil
	})
	res, err := la.action(t.Context(), withPageAction(pageUIRequest("en", 6), "label", pageState{View: "all"}, map[string]string{"label": btn.Action.Values["label"]}))
	if err != nil || len(rowKeys(res.View.Sections[0])) != 1 || rowKeys(res.View.Sections[0])[0] != "task-a" {
		t.Fatalf("long label filter: %v %+v", err, res)
	}
}

func TestListLabelButtonsWorkWithoutActionValuesBelowUIVersion4(t *testing.T) {
	a, _ := newSamplePageApp(t)
	r := pageUIRequest("en", 1)
	v, err := a.page(t.Context(), r, pageState{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	btn := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "later" && c.Action != nil
	})
	if btn == nil || btn.Action.ID != labelActionPrefix+"later" {
		t.Fatalf("v1 label button = %+v", btn)
	}
	row := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentRow && c.Key == "task-t1"
	})
	if row == nil || row.Action == nil || row.Action.ID != detailActionPrefix+"t1" {
		t.Fatalf("v1 row action = %+v", row)
	}

	// The hub drops Action.Values before UI version 4, leaving only the action id.
	res, err := a.action(t.Context(), withPageAction(r, btn.Action.ID, pageState{View: "all"}, nil))
	if err != nil || res.View == nil {
		t.Fatalf("v1 button action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "task-t1,task-t3" {
		t.Fatalf("v1 button did not filter by label: %s", keys)
	}
	if decodePageState(t, res.View).Label != "later" {
		t.Fatalf("v1 state = %+v", decodePageState(t, res.View))
	}
	// Switching labels from an active filter works the same way.
	res, err = a.action(t.Context(), withPageAction(r, labelActionPrefix+"reading", decodePageState(t, res.View), nil))
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("v1 switch label: %v", err)
	}
	// Opening a task by its prefixed action keeps the filter and returns on back.
	detailRes, err := a.action(t.Context(), withPageAction(r, detailActionPrefix+"t2", decodePageState(t, res.View), nil))
	if err != nil || detailRes.View == nil {
		t.Fatalf("v1 detail action: %v", err)
	}
	st := decodePageState(t, detailRes.View)
	if st.Mode != "detail" || st.TaskID != "t2" || st.Label != "reading" {
		t.Fatalf("v1 detail state = %+v", st)
	}
	backRes, err := a.action(t.Context(), withPageAction(r, "back", st, nil))
	if err != nil || len(rowKeys(backRes.View.Sections[0])) != 3 {
		t.Fatalf("v1 back: %v", err)
	}
	// Clear uses the dedicated action id and still clears.
	clear := withPageAction(r, "clear-label", decodePageState(t, backRes.View), nil)
	res, err = a.action(t.Context(), clear)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 6 || decodePageState(t, res.View).Label != "" {
		t.Fatalf("v1 clear label: %v", err)
	}
	// Invalid prefixed detail id is rejected.
	if _, err := a.action(t.Context(), withPageAction(r, detailActionPrefix+"../profile", pageState{View: "all"}, nil)); err == nil {
		t.Fatal("detail prefix accepted an invalid task id")
	}
}

func TestListLabelFilterSkipsSecretAndMarkerLabels(t *testing.T) {
	secretLabel := "secret-" + testToken
	splitLabel := "split-" + testToken[:4] + "\u200b" + testToken[4:]
	markerLabel := "[REDACTED]"
	lowerMarker := "[redacted]"
	items := []task{
		{ID: "t1", Content: "Task " + testToken, Labels: []string{secretLabel, "reading"}},
		{ID: "t2", Content: "Task two", Labels: []string{markerLabel, "reading"}},
		{ID: "t3", Content: "Task three", Labels: []string{lowerMarker}},
		{ID: "t4", Content: "Task four", Labels: []string{splitLabel, "reading"}},
		{ID: "t5", Content: "Task five", Labels: []string{"reading"}},
	}
	f := newScriptedTodoist(t, map[string][]task{"": items}, nil)
	a := f.app()
	v, err := a.page(t.Context(), pageUIRequest("en", 6), pageState{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw := viewJSON(t, v)
	if strings.Contains(raw, testToken) || strings.Contains(raw, secretLabel) || strings.Contains(raw, splitLabel) {
		t.Fatalf("list view leaked a secret label:\n%s", raw)
	}
	if !strings.Contains(raw, redactedMarker) {
		t.Fatalf("list view did not redact secret fields:\n%s", raw)
	}
	if st := decodePageState(t, v); st.Label != "" {
		t.Fatalf("list state carried a label filter: %+v", st)
	}
	labelSec := v.Sections[1]
	for _, item := range labelSec.Items {
		for _, field := range []string{item.Title, item.Text, item.Value} {
			if strings.Contains(field, secretLabel) || strings.Contains(field, splitLabel) || strings.Contains(field, markerLabel) || strings.Contains(field, testToken) {
				t.Fatalf("label control leaked secret or marker: %+v", item)
			}
		}
		for _, ch := range item.Choices {
			if strings.Contains(ch.Value, secretLabel) || strings.Contains(ch.Value, splitLabel) || strings.Contains(ch.Value, markerLabel) || strings.Contains(ch.Value, testToken) {
				t.Fatalf("segmented choice leaked secret or marker: %+v", ch)
			}
			if strings.Contains(ch.Title, secretLabel) || strings.Contains(ch.Title, markerLabel) || strings.Contains(ch.Title, testToken) {
				t.Fatalf("segmented choice title leaked secret or marker: %+v", ch)
			}
		}
		if item.Action != nil {
			if strings.Contains(item.Action.ID, secretLabel) || strings.Contains(item.Action.ID, testToken) {
				t.Fatalf("label action leaked secret: %+v", item.Action)
			}
			for _, val := range item.Action.Values {
				if strings.Contains(val, secretLabel) || strings.Contains(val, testToken) || val == markerLabel {
					t.Fatalf("label action value leaked secret or marker: %+v", item.Action)
				}
			}
		}
	}
	seg := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || len(seg.Choices) != 2 || seg.Choices[1].Value != "reading" {
		t.Fatalf("popular labels did not skip secret and marker labels: %+v", labelSec.Items)
	}

	// A secret or marker active label is cleared instead of entering state or controls.
	for _, active := range []string{secretLabel, splitLabel, markerLabel, lowerMarker} {
		v2, err := a.page(t.Context(), pageUIRequest("en", 6), pageState{View: "all", Label: active})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v2); err != nil {
			t.Fatal(err)
		}
		raw2 := viewJSON(t, v2)
		if strings.Contains(raw2, testToken) || strings.Contains(raw2, secretLabel) || strings.Contains(raw2, splitLabel) {
			t.Fatalf("active label %q leaked:\n%s", active, raw2)
		}
		if st := decodePageState(t, v2); st.Label != "" {
			t.Fatalf("active secret label %q kept in state: %+v", active, st)
		}
		for _, s := range v2.Sections {
			if s.Title != textsFor("en").labelFilter {
				continue
			}
			for _, item := range s.Items {
				for _, field := range []string{item.Title, item.Text, item.Value} {
					if isRedactionMarker(field) || strings.Contains(field, secretLabel) || strings.Contains(field, splitLabel) || strings.Contains(field, testToken) {
						t.Fatalf("active label %q entered a label control: %+v", active, item)
					}
				}
				for _, ch := range item.Choices {
					if isRedactionMarker(ch.Value) || isRedactionMarker(ch.Title) {
						t.Fatalf("active label %q entered segmented choices: %+v", active, ch)
					}
				}
				if item.Action != nil {
					for _, val := range item.Action.Values {
						if isRedactionMarker(val) {
							t.Fatalf("active label %q entered an action value: %+v", active, item.Action)
						}
					}
				}
			}
		}
		if len(rowKeys(v2.Sections[0])) != 5 {
			t.Fatalf("active secret label %q filtered rows: %v", active, rowKeys(v2.Sections[0]))
		}
	}
	// A normal label filter still matches through token-aware comparison.
	v3, err := a.page(t.Context(), pageUIRequest("en", 6), pageState{View: "all", Label: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v3); err != nil {
		t.Fatal(err)
	}
	if len(rowKeys(v3.Sections[0])) != 4 {
		t.Fatalf("normal label filter rows = %v", rowKeys(v3.Sections[0]))
	}
}

func TestListFooterTruncationUsesLoadedTotalNotLabelMatches(t *testing.T) {
	freezeNow(t)
	a, _ := newSamplePageApp(t)
	// Five or six loaded tasks narrowed to two by a label is not truncation.
	for _, st := range []pageState{
		{View: "all"},
		{View: "all", Label: "reading"},
		{View: "all", Label: "missing"},
	} {
		v, err := a.page(t.Context(), pageUIRequest("en", 6), st)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if v.Sections[0].Footer != "" {
			t.Fatalf("state %+v falsely reported a truncation footer: %q", st, v.Sections[0].Footer)
		}
		if findComponent(v, func(c wire.Component) bool {
			return c.Type == wire.ComponentText && c.Text == textsFor("en").incomplete
		}) != nil {
			t.Fatalf("state %+v falsely reported incomplete results", st)
		}
		if v.Sections[0].More != nil {
			t.Fatalf("state %+v unexpectedly mounted More", st)
		}
	}

	// 60 today tasks across two real 50-task pages: the filtered view loads both
	// pages, shows the first 50 and mounts More when the next state fits.
	today, _, _ := labelDates()
	var todayTasks []task
	for i := range 60 {
		labels := []string{"other"}
		if i == 0 || i == 50 {
			labels = []string{"reading"}
		}
		todayTasks = append(todayTasks, task{ID: fmt.Sprintf("m%02d", i), Content: "Task", Labels: labels, Due: &dueDate{Date: today}})
	}
	tf := newScriptedTodoist(t, map[string][]task{"": todayTasks[:50], "p2": todayTasks[50:]}, map[string]string{"": "p2"})
	ta := tf.app()
	v, err := ta.page(t.Context(), pageUIRequest("en", 6), pageState{View: "today"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(rowKeys(v.Sections[0])) != 50 || v.Sections[0].More == nil || v.Sections[0].Footer != "" {
		t.Fatalf("filtered view paging: rows=%d more=%+v footer=%q", len(rowKeys(v.Sections[0])), v.Sections[0].More, v.Sections[0].Footer)
	}
	v, err = ta.page(t.Context(), pageUIRequest("en", 6), pageState{View: "today", Label: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(rowKeys(v.Sections[0])) != 1 || rowKeys(v.Sections[0])[0] != "task-m00" || v.Sections[0].More == nil || v.Sections[0].Footer != "" {
		t.Fatalf("label filter changed pagination: rows=%v more=%+v footer=%q",
			rowKeys(v.Sections[0]), v.Sections[0].More, v.Sections[0].Footer)
	}

	// When the complete next state cannot fit StateMost, More is not mounted and
	// the footer uses the loaded valid total (50 shown of 60 loaded), never the
	// label-filtered count (1). This boundary is defensive: state() rejects an
	// oversized Query in normal requests, so the test calls page() directly with
	// the largest Query whose current state fits while the next state does not.
	fitQuery := func(label string) string {
		lo, hi := 0, wire.StateMost
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if len(ext.EncodeState(pageState{View: "today", Label: label, Query: strings.Repeat("q", mid)})) <= wire.StateMost {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		boundary := strings.Repeat("q", lo)
		if len(ext.EncodeState(pageState{View: "today", Label: label, Query: boundary})) > wire.StateMost {
			t.Fatal("test setup: boundary query exceeds StateMost")
		}
		if len(ext.EncodeState(pageState{View: "today", Label: label, Pages: 1, Query: boundary})) <= wire.StateMost {
			t.Fatal("test setup: next state with Pages=1 still fits StateMost")
		}
		return boundary
	}
	wantFooter := "Only the first 50 loaded tasks are shown; narrow the view to see the rest."
	v, err = ta.page(t.Context(), pageUIRequest("en", 6), pageState{View: "today", Query: fitQuery("")})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More mounted although the next state exceeds StateMost")
	}
	if v.Sections[0].Footer != wantFooter || len(rowKeys(v.Sections[0])) != 50 {
		t.Fatalf("footer = %q rows=%d, want %q and 50 rows", v.Sections[0].Footer, len(rowKeys(v.Sections[0])), wantFooter)
	}
	v, err = ta.page(t.Context(), pageUIRequest("en", 6), pageState{View: "today", Label: "reading", Query: fitQuery("reading")})
	if err != nil {
		t.Fatal(err)
	}
	if rows := rowKeys(v.Sections[0]); len(rows) != 1 || rows[0] != "task-m00" {
		t.Fatalf("filtered rows = %v", rows)
	}
	if v.Sections[0].Footer != wantFooter {
		t.Fatalf("label filter changed the truncation footer: %q", v.Sections[0].Footer)
	}

	// All tasks view with More suppressed by state size still discloses that the
	// API cursor has another page.
	lo, hi := 0, wire.StateMost
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if len(ext.EncodeState(pageState{View: "all", Query: strings.Repeat("q", mid)})) <= wire.StateMost {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	allBoundary := strings.Repeat("q", lo)
	v, err = ta.page(t.Context(), pageUIRequest("en", 6), pageState{View: "all", Query: allBoundary})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatal("all view mounted More although next state exceeds StateMost")
	}
	if findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Text == textsFor("en").incomplete
	}) == nil {
		t.Fatal("all view did not disclose incomplete API results when More is unavailable")
	}

	// All tasks view: More advances to the next 50-task window and preserves the
	// label filter; the API cursor ending removes More without a false notice.
	v, err = ta.page(t.Context(), pageUIRequest("en", 6), pageState{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(rowKeys(v.Sections[0])) != 50 || v.Sections[0].More == nil || v.Sections[0].Footer != "" {
		t.Fatalf("all view page 0: rows=%d more=%+v footer=%q", len(rowKeys(v.Sections[0])), v.Sections[0].More, v.Sections[0].Footer)
	}
	if findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Text == textsFor("en").incomplete
	}) != nil {
		t.Fatal("incomplete notice shown while More can still load the remaining page")
	}
	res, err := ta.action(t.Context(), withPageAction(pageUIRequest("en", 6), "more", pageState{View: "all"}, nil))
	if err != nil || res.View == nil {
		t.Fatalf("all view more: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	rows := rowKeys(res.View.Sections[0])
	if len(rows) != 10 || rows[0] != "task-m50" || rows[9] != "task-m59" {
		t.Fatalf("all view page 1 rows = %v", rows)
	}
	if res.View.Sections[0].More != nil || res.View.Sections[0].Footer != "" {
		t.Fatalf("all view last page more=%+v footer=%q", res.View.Sections[0].More, res.View.Sections[0].Footer)
	}
	if st := decodePageState(t, res.View); st.Pages != 1 {
		t.Fatalf("all view more state = %+v", st)
	}
	res, err = ta.action(t.Context(), withPageAction(pageUIRequest("en", 6), "more", pageState{View: "all", Label: "reading"}, nil))
	if err != nil || res.View == nil {
		t.Fatalf("all view filtered more: %v", err)
	}
	if rows := rowKeys(res.View.Sections[0]); len(rows) != 1 || rows[0] != "task-m50" {
		t.Fatalf("all view filtered page 1 rows = %v", rows)
	}
	if st := decodePageState(t, res.View); st.Label != "reading" {
		t.Fatalf("all view more lost label filter: %+v", st)
	}
}

func TestListLongTaskIDsOpenByIndexBelowUIVersion4(t *testing.T) {
	freezeNow(t)
	longID := strings.Repeat("a", 128)
	f := newScriptedTodoist(t, map[string][]task{"": {
		{ID: longID, Content: "Long ID task", Labels: []string{"reading"}},
		{ID: "short-1", Content: "Short ID task", Labels: []string{"other"}},
	}}, nil)
	a := f.app()
	r := pageUIRequest("en", 1)
	v, err := a.page(t.Context(), r, pageState{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	longKey := boundedKey("task-", longID)
	row := findComponent(v, func(c wire.Component) bool { return c.Key == longKey })
	if row == nil || row.Action == nil {
		t.Fatalf("long ID row = %+v", row)
	}
	wantID := fmt.Sprintf("%s0:%s", detailIndexPrefix, shortIDHash(longID))
	if row.Action.ID != wantID {
		t.Fatalf("long ID old-UI action = %q, want %q", row.Action.ID, wantID)
	}
	shortRow := findComponent(v, func(c wire.Component) bool { return c.Key == "task-short-1" })
	if shortRow == nil || shortRow.Action == nil || shortRow.Action.ID != detailActionPrefix+"short-1" {
		t.Fatalf("short ID old-UI action = %+v", shortRow)
	}
	// Clicking the action id alone (old apps drop Action.Values) resolves the task.
	res, err := a.action(t.Context(), withPageAction(r, row.Action.ID, pageState{View: "all"}, nil))
	if err != nil || res.View == nil {
		t.Fatalf("indexed detail action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if st := decodePageState(t, res.View); st.Mode != "detail" || st.TaskID != longID {
		t.Fatalf("indexed detail state = %+v", st)
	}
	// With a label filter active the index resolves within the filtered rows and
	// keeps the filter in state.
	filtered, err := a.page(t.Context(), r, pageState{View: "all", Label: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	row = findComponent(filtered, func(c wire.Component) bool { return c.Key == longKey })
	if row == nil || row.Action == nil || row.Action.ID != wantID {
		t.Fatalf("filtered long ID row = %+v", row)
	}
	res, err = a.action(t.Context(), withPageAction(r, row.Action.ID, pageState{View: "all", Label: "reading"}, nil))
	if err != nil || decodePageState(t, res.View).TaskID != longID || decodePageState(t, res.View).Label != "reading" {
		t.Fatalf("filtered indexed detail: %v %+v", err, res)
	}
	// Tampered hash, out-of-range index and detail mode are rejected.
	for _, action := range []string{
		detailIndexPrefix + "0:00000000",
		detailIndexPrefix + "9:" + shortIDHash(longID),
		detailIndexPrefix + "x:" + shortIDHash(longID),
	} {
		if _, err := a.action(t.Context(), withPageAction(r, action, pageState{View: "all"}, nil)); err == nil {
			t.Fatalf("accepted bad row reference %q", action)
		}
	}
	if _, err := a.action(t.Context(), withPageAction(r, wantID, pageState{Mode: "detail", TaskID: longID, CreateID: "d1"}, nil)); err == nil {
		t.Fatal("indexed detail action accepted in detail mode")
	}
}

func TestPageStateRejectsUnknownModesAndClearsUnsafeLabels(t *testing.T) {
	freezeNow(t)
	a, _ := newSamplePageApp(t)
	// Unknown Mode and View are rejected before any network call.
	for _, state := range []string{
		`{"m":"` + strings.Repeat("<", 16000) + `","v":"all"}`,
		`{"v":"bogus"}`,
		`{"m":"bogus"}`,
	} {
		if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", TZ: "UTC", State: state}}); err == nil {
			t.Fatalf("render accepted invalid state %s", clipText(state, 60))
		}
	}
	secretLabel := "secret-" + testToken
	markerLabel := "[REDACTED]"
	for _, label := range []string{secretLabel, markerLabel} {
		for _, st := range []pageState{
			{Mode: "detail", TaskID: "t1", CreateID: "draft-1", Label: label},
			{Mode: "create", CreateID: "draft-1", Label: label},
			{Mode: "review", CreateID: "draft-1", Create: createArgs{Content: "Task", Priority: 4}, Label: label},
		} {
			r := pageUIRequest("en", 6)
			r.State = ext.EncodeState(st)
			v, err := a.render(t.Context(), r)
			if err != nil {
				t.Fatalf("render %+v: %v", st, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("render %+v CheckView: %v", st, err)
			}
			if got := decodePageState(t, v); got.Label != "" {
				t.Fatalf("mode %q kept unsafe label %q in state: %+v", st.Mode, label, got)
			}
			raw := viewJSON(t, v)
			if strings.Contains(raw, testToken) || strings.Contains(raw, secretLabel) {
				t.Fatalf("mode %q view leaked unsafe label:\n%s", st.Mode, raw)
			}
		}
	}
}

func TestListLabelFilterKeepsAPIIncompleteNotice(t *testing.T) {
	freezeNow(t)
	today, _, _ := labelDates()
	pages := map[string][]task{}
	next := map[string]string{}
	prev := ""
	for i := range 7 {
		key := prev
		if i > 0 {
			key = fmt.Sprintf("p%d", i)
		}
		pages[key] = []task{
			{ID: fmt.Sprintf("r%d", i), Content: "Reading", Labels: []string{"reading"}, Due: &dueDate{Date: today}},
			{ID: fmt.Sprintf("o%d", i), Content: "Other", Labels: []string{"other"}, Due: &dueDate{Date: today}},
		}
		n := fmt.Sprintf("p%d", i+1)
		next[key] = n
		prev = n
	}
	pages["p7"] = []task{{ID: "last", Content: "Last", Labels: []string{"reading"}, Due: &dueDate{Date: today}}}
	delete(next, "p6")
	f := newScriptedTodoist(t, pages, next)
	a := f.app()
	v, err := a.page(t.Context(), pageUIRequest("en", 6), pageState{View: "today", Label: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(rowKeys(v.Sections[0])) != 6 {
		t.Fatalf("filtered rows = %d, want 6", len(rowKeys(v.Sections[0])))
	}
	if findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && c.Text == textsFor("en").incomplete
	}) == nil {
		t.Fatal("API page-limit notice missing when the scan was truncated")
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("unexpected footer: %q", v.Sections[0].Footer)
	}
}

func TestListLabelFilterCaseVariantsAndNoLabels(t *testing.T) {
	items := []task{
		{ID: "a", Content: "A", Labels: []string{"Reading", "later"}},
		{ID: "b", Content: "B", Labels: []string{"reading", "later"}},
	}
	f := newScriptedTodoist(t, map[string][]task{"": items}, nil)
	v, err := f.app().page(t.Context(), pageUIRequest("en", 6), pageState{View: "all", Label: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	seg := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "reading" {
		t.Fatalf("segmented active value = %+v", seg)
	}
	seen := 0
	for _, ch := range seg.Choices {
		if foldJSONKey(ch.Value) == foldJSONKey("reading") {
			seen++
			if ch.Value != "reading" {
				t.Fatalf("choice value = %q, want the active spelling", ch.Value)
			}
		}
	}
	if seen != 1 {
		t.Fatalf("case variants duplicated in segmented choices: %+v", seg.Choices)
	}

	// No labels and no active filter means no label section at all.
	plain := newScriptedTodoist(t, map[string][]task{"": {{ID: "a", Content: "A"}}}, nil)
	v, err = plain.app().page(t.Context(), pageUIRequest("en", 6), pageState{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range v.Sections {
		if s.Title == textsFor("en").labelFilter {
			t.Fatal("untagged list rendered a label filter section")
		}
	}
}

func TestListLabelFilterAndMarkdownConcurrentAccessAreRaceFree(t *testing.T) {
	a, _ := newSamplePageApp(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := range 8 {
				r := pageUIRequest("en", 1+(i+j)%6)
				switch (i + j) % 4 {
				case 0:
					r.State = ext.EncodeState(pageState{View: "all", Label: "reading"})
					if _, err := a.render(ctx, r); err != nil {
						errs <- err
						return
					}
				case 1:
					r.State = ext.EncodeState(pageState{View: "all", ShowMarkdown: true})
					if _, err := a.render(ctx, r); err != nil {
						errs <- err
						return
					}
				case 2:
					r.Action = "label"
					r.Values = map[string]string{"label": "later"}
					r.State = ext.EncodeState(pageState{View: "all"})
					if _, err := a.action(ctx, r); err != nil {
						errs <- err
						return
					}
				case 3:
					r.Action = "markdown"
					r.State = ext.EncodeState(pageState{View: "all", Label: "reading"})
					if _, err := a.action(ctx, r); err != nil {
						errs <- err
						return
					}
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
