package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestListTimeFilterSegmentedAndButtonsByUIVersion(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			f := newListFake(t, map[string]notionList[notionPage]{"": {Results: sampleTimedPages()}})
			a := f.app()
			a.now = fixedTestNow()
			for _, tc := range []struct {
				filter string
				want   []string
			}{
				{"", []string{"page-page-recent", "page-page-week", "page-page-month", "page-page-old", "page-page-bad"}},
				{"7d", []string{"page-page-recent", "page-page-week"}},
				{"30d", []string{"page-page-recent", "page-page-week", "page-page-month"}},
			} {
				v, err := a.page(t.Context(), uiRequest(locale, version), pageState{TimeFilter: tc.filter})
				if err != nil {
					t.Fatalf("%s v%d filter %q: %v", locale, version, tc.filter, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d filter %q: CheckView: %v", locale, version, tc.filter, err)
				}
				if got := strings.Join(rowKeys(v.Sections[0]), ","); got != strings.Join(tc.want, ",") {
					t.Fatalf("%s v%d filter %q rows = %s, want %v", locale, version, tc.filter, got, tc.want)
				}
				if v.Sections[0].Title != fmt.Sprintf(tx.results, len(tc.want)) {
					t.Fatalf("%s v%d filter %q title = %q", locale, version, tc.filter, v.Sections[0].Title)
				}
				if len(v.Sections) != 2 || v.Sections[1].Title != tx.timeFilter {
					t.Fatalf("%s v%d filter %q time filter section missing: %+v", locale, version, tc.filter, v.Sections)
				}
				seg := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if version >= minSegmentedUIVersion {
					if seg == nil || seg.Name != "time" || seg.Action == nil || seg.Action.ID != timeFilterActionID || len(seg.Choices) != 3 {
						t.Fatalf("%s v%d segmented = %+v", locale, version, seg)
					}
					for _, ch := range seg.Choices {
						if utf8.RuneCountInString(ch.Title) > maxSegmentedChoiceRunes {
							t.Fatalf("%s v%d choice title over 12 runes: %q", locale, version, ch.Title)
						}
					}
					wantValue := timeFilterAllValue
					if tc.filter != "" {
						wantValue = tc.filter
					}
					if seg.Value != wantValue {
						t.Fatalf("%s v%d segmented value = %q, want %q", locale, version, seg.Value, wantValue)
					}
				} else if seg != nil {
					t.Fatalf("%s v%d used segmented below UI version %d", locale, version, minSegmentedUIVersion)
				}
				if version < minSegmentedUIVersion {
					for _, value := range []string{timeFilterAllValue, "7d", "30d"} {
						btn := findComponent(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == timeFilterActionPrefix+value
						})
						if btn == nil {
							t.Fatalf("%s v%d missing button for %s: %+v", locale, version, value, v.Sections[1].Items)
						}
					}
				}
				clear := findComponent(v, func(c wire.Component) bool {
					return c.Action != nil && c.Action.ID == timeFilterClearAction
				})
				if tc.filter == "" {
					if clear != nil {
						t.Fatalf("%s v%d showed clear action without active filter", locale, version)
					}
					continue
				}
				if clear == nil || clear.Type != wire.ComponentButton || clear.Title != tx.clearTimeFilter {
					t.Fatalf("%s v%d clear button = %+v", locale, version, clear)
				}
				active := findComponent(v, func(c wire.Component) bool {
					return c.Type == wire.ComponentText && strings.Contains(c.Text, pageMarker[locale])
				})
				if active == nil {
					t.Fatalf("%s v%d active filter status missing: %+v", locale, version, v.Sections[1].Items)
				}
				label := tx.allTime
				if tc.filter == "7d" {
					label = tx.last7Days
				} else if tc.filter == "30d" {
					label = tx.last30Days
				}
				if !strings.Contains(active.Text, label) || !strings.Contains(active.Text, fmt.Sprintf("%d", len(tc.want))) {
					t.Fatalf("%s v%d active status = %q, want label %q and count %d", locale, version, active.Text, label, len(tc.want))
				}
			}
		}
	}
}

func TestListTimeFilterFallsBackToButtonsWhenTitleExceedsTwelve(t *testing.T) {
	custom := *textsFor("en")
	custom.last7Days = "Last seven days"
	v := &wire.View{Sections: []wire.Section{listTimeFilterSection(uiRequest("en", 6), &custom, "", 0)}}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if seg := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }); seg != nil {
		t.Fatalf("long option title still used segmented: %+v", seg)
	}
	for _, value := range []string{timeFilterAllValue, "7d", "30d"} {
		btn := findComponent(v, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == timeFilterActionPrefix+value
		})
		if btn == nil {
			t.Fatalf("fallback button missing for %s: %+v", value, v.Sections[0].Items)
		}
	}

	short := &wire.View{Sections: []wire.Section{listTimeFilterSection(uiRequest("en", 6), textsFor("en"), "7d", 2)}}
	if err := wire.CheckView(short); err != nil {
		t.Fatal(err)
	}
	seg := findComponent(short, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "7d" {
		t.Fatalf("short option titles did not use segmented: %+v", seg)
	}

	old := &wire.View{Sections: []wire.Section{listTimeFilterSection(uiRequest("en", 1), textsFor("en"), "", 0)}}
	if err := wire.CheckView(old); err != nil {
		t.Fatal(err)
	}
	if findComponent(old, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
		t.Fatal("UI version 1 used segmented control")
	}
}

func TestListTimeFilterActionsAndStateTransitions(t *testing.T) {
	f := newListFake(t, map[string]notionList[notionPage]{
		"":   {Results: sampleTimedPages()},
		"c1": {Results: sampleTimedPages()[:1]},
	})
	a := f.app()
	a.now = fixedTestNow()

	r := withAction(uiRequest("en", 6), timeFilterActionID, pageState{})
	r.Values = map[string]string{"time": "7d"}
	res, err := a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("segmented time filter: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rowKeys(res.View.Sections[0]), ","); got != "page-page-recent,page-page-week" {
		t.Fatalf("7d rows = %s", got)
	}
	st := decodeActionState(t, res.View)
	if st.TimeFilter != "7d" || st.Mode != "list" {
		t.Fatalf("state after 7d = %+v", st)
	}

	r = withAction(uiRequest("en", 6), timeFilterActionID, st)
	r.Values = map[string]string{"time": "30d"}
	res, err = a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("switch 30d: %v", err)
	}
	if got := strings.Join(rowKeys(res.View.Sections[0]), ","); got != "page-page-recent,page-page-week,page-page-month" {
		t.Fatalf("30d rows = %s", got)
	}
	st = decodeActionState(t, res.View)
	if st.TimeFilter != "30d" {
		t.Fatalf("state after 30d = %+v", st)
	}

	// The segmented All choice selects the all filter value.
	r = withAction(uiRequest("en", 6), timeFilterActionID, st)
	r.Values = map[string]string{"time": timeFilterAllValue}
	res, err = a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("all choice: %v", err)
	}
	if len(rowKeys(res.View.Sections[0])) != 5 || decodeActionState(t, res.View).TimeFilter != "" {
		t.Fatalf("all choice did not clear: %+v", res.View.Sections[0])
	}

	// Clearing uses the dedicated clear-time-filter action and resets the cursor.
	f.reset()
	r = withAction(uiRequest("en", 6), timeFilterClearAction, pageState{Mode: "list", Cursor: "c1", TimeFilter: "7d"})
	res, err = a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("clear-time-filter: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if st := decodeActionState(t, res.View); st.TimeFilter != "" || st.Cursor != "" {
		t.Fatalf("clear state = %+v", st)
	}
	if calls := f.searchCalls(); len(calls) != 1 || calls[0]["start_cursor"] != nil {
		t.Fatalf("clear did not reset cursor: %+v", calls)
	}
	if len(rowKeys(res.View.Sections[0])) != 5 {
		t.Fatalf("clear rows = %d, want 5", len(rowKeys(res.View.Sections[0])))
	}

	// Invalid segmented values are rejected without a request.
	f.reset()
	for _, bad := range []string{"", " 7d", "7d ", "1y", "ALL", "\u202e7d"} {
		r = withAction(uiRequest("en", 6), timeFilterActionID, pageState{Mode: "list", TimeFilter: "7d"})
		r.Values = map[string]string{"time": bad}
		if _, err := a.action(t.Context(), r); err == nil {
			t.Fatalf("accepted invalid segmented time value %q", bad)
		}
	}
	if len(f.searchCalls()) != 0 {
		t.Fatal("invalid segmented time value reached API")
	}

	// Colon-suffixed actions keep working on old apps that drop Action.Values.
	r = withAction(uiRequest("en", 1), timeFilterActionPrefix+"7d", pageState{Mode: "list"})
	res, err = a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("v1 time-filter:7d: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if st := decodeActionState(t, res.View); st.TimeFilter != "7d" || len(rowKeys(res.View.Sections[0])) != 2 {
		t.Fatalf("v1 time-filter:7d state/rows = %+v", st)
	}
	r = withAction(uiRequest("en", 1), timeFilterActionPrefix+timeFilterAllValue, st)
	res, err = a.action(t.Context(), r)
	if err != nil || decodeActionState(t, res.View).TimeFilter != "" {
		t.Fatalf("v1 time-filter:all: %v", err)
	}
	for _, bad := range []string{timeFilterActionPrefix, timeFilterActionPrefix + " 7d", timeFilterActionPrefix + "1y", timeFilterActionPrefix + "7d\u202e"} {
		if _, err := a.action(t.Context(), withAction(uiRequest("en", 1), bad, pageState{Mode: "list"})); err == nil {
			t.Fatalf("accepted invalid prefixed action %q", bad)
		}
	}
	r = withAction(uiRequest("en", 1), timeFilterActionPrefix+"7d", pageState{Mode: "list"})
	r.Values = map[string]string{"time": "30d"}
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("accepted conflicting time-filter action values")
	}

	// Filter actions are only valid in the list state.
	nonList := []pageState{
		{Mode: "detail", PageID: "page-recent"},
		{Mode: "create", DraftID: "d1"},
		{Mode: "append", PageID: "page-recent", DraftID: "d1"},
		{Mode: "review", DraftID: "d1", ParentID: "page-recent", Title: "Title"},
		{Mode: "review-append", PageID: "page-recent", DraftID: "d1", Kind: "paragraph", Content: "Body"},
	}
	for _, st := range nonList {
		for _, action := range []string{timeFilterActionID, timeFilterActionPrefix + "7d", timeFilterClearAction} {
			r := withAction(uiRequest("en", 6), action, st)
			r.Values = map[string]string{"time": "7d"}
			if _, err := a.action(t.Context(), r); err == nil {
				t.Fatalf("action %q accepted in state %+v", action, st)
			}
		}
	}
}

func TestListDetailCreateAppendPreserveTimeFilter(t *testing.T) {
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: sampleTimedPages()}})
	f.setPage("page-recent", testPage("page-recent", "Recent note", "2026-12-28T00:00:00Z", "https://www.notion.so/recent"))
	f.setBlocks("page-recent", notionList[block]{Results: []block{textBlock("b1", "paragraph", "Hello")}})
	a := f.app()
	a.now = fixedTestNow()

	// v6 plain detail action preserves the active filter into detail and back.
	r := withAction(uiRequest("en", 6), "detail", pageState{Mode: "list", TimeFilter: "7d"})
	r.Values = map[string]string{"id": "page-recent"}
	res, err := a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("detail action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st := decodeActionState(t, res.View)
	if st.Mode != "detail" || st.PageID != "page-recent" || st.TimeFilter != "7d" {
		t.Fatalf("detail state = %+v", st)
	}
	r = withAction(uiRequest("en", 6), "back", st)
	res, err = a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("back from detail: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rowKeys(res.View.Sections[0]), ","); got != "page-page-recent,page-page-week" {
		t.Fatalf("back from detail rows = %s", got)
	}
	if decodeActionState(t, res.View).TimeFilter != "7d" {
		t.Fatalf("back from detail lost filter: %+v", decodeActionState(t, res.View))
	}

	// v1 list rows use colon-suffixed detail action IDs.
	v1, err := a.page(t.Context(), uiRequest("en", 1), pageState{Mode: "list", TimeFilter: "30d"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v1); err != nil {
		t.Fatal(err)
	}
	row := findComponent(v1, func(c wire.Component) bool { return c.Type == wire.ComponentRow })
	if row == nil || row.Action == nil || row.Action.ID != "detail:page-recent" || row.Action.Values["id"] != "page-recent" {
		t.Fatalf("v1 row action = %+v", row)
	}
	r = withAction(uiRequest("en", 1), row.Action.ID, pageState{Mode: "list", TimeFilter: "30d"})
	res, err = a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("v1 detail:<id>: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st = decodeActionState(t, res.View)
	if st.Mode != "detail" || st.PageID != "page-recent" || st.TimeFilter != "30d" {
		t.Fatalf("v1 detail state = %+v", st)
	}

	// Colon-suffixed detail is rejected outside the list state and for invalid IDs.
	for _, badState := range []pageState{
		{Mode: "detail", PageID: "page-recent"},
		{Mode: "create", DraftID: "d1"},
		{Mode: "append", PageID: "page-recent", DraftID: "d1"},
	} {
		if _, err := a.action(t.Context(), withAction(uiRequest("en", 1), "detail:page-recent", badState)); err == nil {
			t.Fatalf("detail:<id> accepted in state %+v", badState)
		}
	}
	for _, bad := range []string{"detail:", "detail:..", "detail:page id", "detail:page\u202erecent"} {
		if _, err := a.action(t.Context(), withAction(uiRequest("en", 1), bad, pageState{Mode: "list"})); err == nil {
			t.Fatalf("accepted invalid detail action %q", bad)
		}
	}
	r = withAction(uiRequest("en", 1), "detail:page-recent", pageState{Mode: "list"})
	r.Values = map[string]string{"id": "page-week"}
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("accepted conflicting detail action values")
	}

	// Create keeps the filter in its pushed state, its view state and after back.
	listV, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "list", TimeFilter: "7d"})
	if err != nil {
		t.Fatal(err)
	}
	createBtn := findComponent(listV, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "create"
	})
	if createBtn == nil || createBtn.Action.Push == nil {
		t.Fatalf("create button missing push: %+v", createBtn)
	}
	pushState, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: createBtn.Action.Push.State}})
	if err != nil || pushState.TimeFilter != "7d" || pushState.Mode != "create" {
		t.Fatalf("create push state = %+v, err=%v", pushState, err)
	}
	r = withAction(uiRequest("en", 6), "create", pageState{Mode: "list", TimeFilter: "7d"})
	res, err = a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("create action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st = decodeActionState(t, res.View)
	if st.Mode != "create" || st.TimeFilter != "7d" {
		t.Fatalf("create state = %+v", st)
	}
	res, err = a.action(t.Context(), withAction(uiRequest("en", 6), "back", st))
	if err != nil || res.View == nil || decodeActionState(t, res.View).TimeFilter != "7d" {
		t.Fatalf("back from create lost filter: %v %+v", err, res)
	}

	// Append keeps the filter in its pushed state, its view state, review-append and after back.
	detailV, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", PageID: "page-recent", TimeFilter: "7d"})
	if err != nil {
		t.Fatal(err)
	}
	appendBtn := findComponent(detailV, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "append"
	})
	if appendBtn == nil || appendBtn.Action.Push == nil {
		t.Fatalf("append button missing push: %+v", appendBtn)
	}
	pushState, err = readState(&ext.UIRequest{UIParams: wire.UIParams{State: appendBtn.Action.Push.State}})
	if err != nil || pushState.TimeFilter != "7d" || pushState.Mode != "append" {
		t.Fatalf("append push state = %+v, err=%v", pushState, err)
	}
	r = withAction(uiRequest("en", 6), "append", pageState{Mode: "detail", PageID: "page-recent", TimeFilter: "7d"})
	res, err = a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("append action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st = decodeActionState(t, res.View)
	if st.Mode != "append" || st.PageID != "page-recent" || st.TimeFilter != "7d" {
		t.Fatalf("append state = %+v", st)
	}
	r = withAction(uiRequest("en", 6), "review-append", st)
	r.Values = map[string]string{"kind": "paragraph", "text": "note"}
	res, err = a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("review-append: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st = decodeActionState(t, res.View)
	if st.Mode != "review-append" || st.TimeFilter != "7d" {
		t.Fatalf("review-append state = %+v", st)
	}
	res, err = a.action(t.Context(), withAction(uiRequest("en", 6), "back", st))
	if err != nil || res.View == nil || decodeActionState(t, res.View).TimeFilter != "7d" {
		t.Fatalf("back from review-append lost filter: %v %+v", err, res)
	}

	// Review-create keeps the filter too.
	r = withAction(uiRequest("en", 6), "review-create", pageState{Mode: "create", DraftID: "d1", TimeFilter: "7d"})
	r.Values = map[string]string{"parent_id": "page-recent", "title": "New", "content": "Body"}
	res, err = a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("review-create: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st = decodeActionState(t, res.View)
	if st.Mode != "review" || st.TimeFilter != "7d" {
		t.Fatalf("review-create state = %+v", st)
	}
	res, err = a.action(t.Context(), withAction(uiRequest("en", 6), "back", st))
	if err != nil || res.View == nil || decodeActionState(t, res.View).TimeFilter != "7d" {
		t.Fatalf("back from review lost filter: %v %+v", err, res)
	}
}

func TestListMoreOnlyWhenCompleteNextStateFits(t *testing.T) {
	// Helper boundary: exactly StateMost fits, one byte more does not.
	found := false
	for qLen := wire.StateMost - 200; qLen <= wire.StateMost+200; qLen++ {
		enc, _ := listNextState(pageState{Mode: "list", Query: strings.Repeat("a", qLen), TimeFilter: "7d"}, "cursor")
		if len(enc) == wire.StateMost {
			if _, ok := listNextState(pageState{Mode: "list", Query: strings.Repeat("a", qLen), TimeFilter: "7d"}, "cursor"); !ok {
				t.Fatal("exact StateMost next state was rejected")
			}
			encOver, okOver := listNextState(pageState{Mode: "list", Query: strings.Repeat("a", qLen+1), TimeFilter: "7d"}, "cursor")
			if okOver || len(encOver) <= wire.StateMost {
				t.Fatalf("oversized next state accepted: len=%d ok=%v", len(encOver), okOver)
			}
			found = true
			break
		}
	}
	if !found {
		t.Fatal("test setup could not construct an exact StateMost next state")
	}
	if _, ok := listNextState(pageState{Mode: "list", Query: strings.Repeat("q", wire.StateMost), TimeFilter: "30d"}, "cursor"); ok {
		t.Fatal("oversized query state accepted")
	}

	// Normal next state carries query, cursor and active filter and mounts More.
	f := newListFake(t, map[string]notionList[notionPage]{
		"":   {Results: sampleTimedPages()[:2], HasMore: true, NextCursor: ptrString("c1")},
		"c1": {Results: sampleTimedPages()[2:]},
	})
	a := f.app()
	a.now = fixedTestNow()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{TimeFilter: "7d"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More == nil {
		t.Fatal("More missing for a next state that fits")
	}
	nextState := decodeActionState(t, v)
	if nextState.TimeFilter != "7d" || nextState.Cursor != "c1" || len(v.State) > wire.StateMost {
		t.Fatalf("next state = %+v len=%d", nextState, len(v.State))
	}
	if len(rowKeys(v.Sections[0])) != 2 {
		t.Fatalf("filtered first page rows = %d, want 2", len(rowKeys(v.Sections[0])))
	}
	if findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "[…]")
	}) != nil {
		t.Fatal("filtered list page falsely marked as truncated")
	}

	r := withAction(uiRequest("en", 6), "more", nextState)
	res, err := a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("more action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	calls := f.searchCalls()
	if len(calls) != 2 || calls[1]["start_cursor"] != "c1" {
		t.Fatalf("more requests = %+v", calls)
	}
	if st := decodeActionState(t, res.View); st.TimeFilter != "7d" {
		t.Fatalf("more lost filter: %+v", st)
	}
	if len(rowKeys(res.View.Sections[0])) != 0 || res.View.Sections[0].More != nil {
		t.Fatalf("second page filtered rows/more = %d/%+v", len(rowKeys(res.View.Sections[0])), res.View.Sections[0].More)
	}
	empty := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentEmpty && c.Title == textsFor("en").noTimeFilterPages
	})
	if empty == nil {
		t.Fatalf("filtered empty state missing: %+v", res.View.Sections[0].Items)
	}

	// A filtered page with zero matches still mounts More when the server has more.
	f2 := newListFake(t, map[string]notionList[notionPage]{
		"": {Results: []notionPage{testPage("page-old", "Old", "2026-10-01T00:00:00Z", "https://www.notion.so/old")}, HasMore: true, NextCursor: ptrString("c1")},
	})
	a2 := f2.app()
	a2.now = fixedTestNow()
	v2, err := a2.page(t.Context(), uiRequest("en", 6), pageState{TimeFilter: "7d"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v2); err != nil {
		t.Fatal(err)
	}
	if len(rowKeys(v2.Sections[0])) != 0 || v2.Sections[0].More == nil || v2.Sections[0].Title != fmt.Sprintf(textsFor("en").results, 0) {
		t.Fatalf("zero-match page with more pages = %+v", v2.Sections[0])
	}
	if findComponent(v2, func(c wire.Component) bool {
		return c.Type == wire.ComponentEmpty && c.Title == textsFor("en").noTimeFilterPages
	}) == nil {
		t.Fatal("zero-match page missing current-page empty state")
	}
}

func TestListAndDetailNormalizeThenRedactAndOmitCredentialURLs(t *testing.T) {
	splitTitle := "Note " + testSecret[:8] + "\u200b" + testSecret[8:] + "\u202e"
	credPage := notionPage{
		ID: "page-cred", Object: "page",
		URL:            "https://user:pass@www.notion.so/cred",
		LastEditedTime: "2026-12-28T00:00:00Z",
		Properties:     map[string]json.RawMessage{"title": mustRawJSON(map[string]any{"title": []map[string]string{{"plain_text": splitTitle}}})},
	}
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: []notionPage{
		credPage,
		testPage("page-safe", "Safe", "2026-12-28T00:00:00Z", "https://www.notion.so/safe"),
	}}})
	f.setPage("page-cred", credPage)
	f.setBlocks("page-cred", notionList[block]{Results: []block{
		textBlock("b1", "paragraph", "Body "+testSecret[:8]+"\u200b"+testSecret[8:]+"\u202e"),
	}})
	a := f.app()
	a.now = fixedTestNow()

	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	row := findComponent(v, func(c wire.Component) bool { return c.Key == "page-page-cred" })
	if row == nil || strings.Contains(row.Title, "ntn_") || strings.Contains(row.Title, testSecret) || strings.ContainsAny(row.Title, "\u200b\u202e") || !strings.Contains(row.Title, "[REDACTED]") {
		t.Fatalf("list row title not normalized and redacted: %+v", row)
	}

	detail, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6,
		State: ext.EncodeState(pageState{Mode: "detail", PageID: "page-cred", ShowMarkdown: true}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	if findComponent(detail, func(c wire.Component) bool { return c.Type == wire.ComponentLink }) != nil {
		t.Fatal("credentialed page URL rendered a link component")
	}
	checkViewNoLeak(t, detail, testSecret, "ntn_", "\u200b", "\u202e", "user:pass")
	if !strings.Contains(detail.Title, "[REDACTED]") {
		t.Fatalf("detail title not redacted: %q", detail.Title)
	}
	if mdSec := findComponent(detail, func(c wire.Component) bool { return c.Type == wire.ComponentCode }); mdSec == nil || strings.Contains(mdSec.Text, testSecret) || strings.ContainsAny(mdSec.Text, "\u200b\u202e") {
		t.Fatalf("markdown export not redacted: %+v", mdSec)
	}
}

func mustRawJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func checkViewNoLeak(t *testing.T, v *wire.View, leaks ...string) {
	t.Helper()
	check := func(s string) {
		for _, leak := range leaks {
			if strings.Contains(s, leak) {
				t.Fatalf("view leaked %q in %q", leak, s)
			}
		}
	}
	check(v.Title)
	check(v.State)
	for _, s := range v.Sections {
		check(s.Title)
		check(s.Footer)
		for _, item := range s.Items {
			check(item.Title)
			check(item.Text)
			check(item.Subtitle)
			check(item.Detail)
			check(item.URL)
			for _, ch := range item.Choices {
				check(ch.Title)
				check(ch.Value)
			}
		}
	}
}

func TestPageTimeFilterConcurrentRenderAndActionsRaceFree(t *testing.T) {
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: sampleTimedPages()}})
	page := testPage("page-recent", "Recent note", "2026-12-28T00:00:00Z", "https://www.notion.so/recent")
	f.setPage("page-recent", page)
	f.setBlocks("page-recent", notionList[block]{Results: []block{textBlock("b1", "paragraph", "Hello")}})
	a := f.app()
	a.now = fixedTestNow()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				switch g % 4 {
				case 0:
					v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{TimeFilter: "7d"})}})
					if err != nil {
						t.Errorf("render list: %v", err)
					} else if err := wire.CheckView(v); err != nil {
						t.Errorf("list CheckView: %v", err)
					}
				case 1:
					r := withAction(uiRequest("en", 6), timeFilterActionID, pageState{Mode: "list"})
					r.Values = map[string]string{"time": "30d"}
					if _, err := a.action(t.Context(), r); err != nil {
						t.Errorf("time filter action: %v", err)
					}
				case 2:
					v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 4, State: ext.EncodeState(pageState{Mode: "detail", PageID: "page-recent", TimeFilter: "7d", ShowMarkdown: true})}})
					if err != nil {
						t.Errorf("render detail: %v", err)
					} else if err := wire.CheckView(v); err != nil {
						t.Errorf("detail CheckView: %v", err)
					}
				case 3:
					if _, err := a.action(t.Context(), withAction(uiRequest("en", 6), timeFilterClearAction, pageState{Mode: "list", TimeFilter: "7d"})); err != nil {
						t.Errorf("clear action: %v", err)
					}
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestReadStateRejectsInvalidTimeFilter(t *testing.T) {
	for _, bad := range []string{"1y", "7", "30", "7D", "all", "\u202e7d"} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "list", TimeFilter: bad})}}); err == nil {
			t.Fatalf("readState accepted invalid time filter %q", bad)
		}
	}
	for _, good := range []string{"", "7d", "30d"} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "list", TimeFilter: good})}}); err != nil {
			t.Fatalf("readState rejected valid time filter %q: %v", good, err)
		}
	}
}

func TestListTimeFilterBoundaryAndNonUTCLocation(t *testing.T) {
	nowUTC := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	items := []notionPage{
		testPage("p-7d-after", "A", nowUTC.Add(-7*24*time.Hour+time.Second).Format(time.RFC3339), "https://www.notion.so/a"),
		testPage("p-7d-exact", "B", nowUTC.Add(-7*24*time.Hour).Format(time.RFC3339), "https://www.notion.so/b"),
		testPage("p-7d-before", "C", nowUTC.Add(-7*24*time.Hour-time.Second).Format(time.RFC3339), "https://www.notion.so/c"),
		testPage("p-30d-after", "D", nowUTC.Add(-30*24*time.Hour+time.Second).Format(time.RFC3339), "https://www.notion.so/d"),
		testPage("p-30d-exact", "E", nowUTC.Add(-30*24*time.Hour).Format(time.RFC3339), "https://www.notion.so/e"),
		testPage("p-bad", "F", "not-a-time", "https://www.notion.so/f"),
	}
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: items}})
	a := f.app()
	for _, loc := range []*time.Location{time.UTC, time.FixedZone("behind", -7*3600), time.FixedZone("ahead", 9*3600)} {
		locNow := nowUTC.In(loc)
		a.now = func() time.Time { return locNow }
		for _, tc := range []struct {
			filter string
			want   []string
		}{
			{"7d", []string{"page-p-7d-after"}},
			{"30d", []string{"page-p-7d-after", "page-p-7d-exact", "page-p-7d-before", "page-p-30d-after"}},
		} {
			v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "list", TimeFilter: tc.filter})
			if err != nil {
				t.Fatalf("%s %s: %v", loc, tc.filter, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s %s CheckView: %v", loc, tc.filter, err)
			}
			if got := strings.Join(rowKeys(v.Sections[0]), ","); got != strings.Join(tc.want, ",") {
				t.Fatalf("%s %s rows = %s, want %v", loc, tc.filter, got, tc.want)
			}
		}
	}
}

func TestListDetailActionIDStaysWithinSchemaForLongPageIDs(t *testing.T) {
	longID := strings.Repeat("p", 128)
	shortPage := testPage("page-short", "Short", "2026-12-28T00:00:00Z", "https://www.notion.so/short")
	longPage := testPage(longID, "Long", "2026-12-28T00:00:00Z", "https://www.notion.so/long")
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: []notionPage{shortPage, longPage}}})
	a := f.app()
	a.now = fixedTestNow()
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		v, err := a.page(t.Context(), uiRequest("en", version), pageState{Mode: "list"})
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d CheckView: %v", version, err)
		}
		rows := 0
		for _, row := range v.Sections[0].Items {
			if row.Type != wire.ComponentRow {
				continue
			}
			rows++
			if row.Action == nil {
				t.Fatalf("v%d row action missing: %+v", version, row)
			}
			if len(row.Action.ID) > 128 || utf8.RuneCountInString(row.Action.ID) > 128 {
				t.Fatalf("v%d action id too long: %d", version, len(row.Action.ID))
			}
			if version >= 3 {
				if row.Action.Push == nil {
					t.Fatalf("v%d row push missing: %+v", version, row)
				}
				pushed, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: row.Action.Push.State}})
				if err != nil || pushed.Mode != "detail" || pushed.PageID == "" {
					t.Fatalf("v%d pushed state = %+v err=%v", version, pushed, err)
				}
			} else if row.Action.Push != nil {
				t.Fatalf("v%d row should not carry push state before UI version 3: %+v", version, row)
			}
			if version < 4 {
				if row.Key == boundedKey("page-", longID) {
					if row.Action.ID != "detail" {
						t.Fatalf("v%d long id action id = %q, want bounded fallback", version, row.Action.ID)
					}
				} else if row.Key == "page-page-short" && row.Action.ID != "detail:page-short" {
					t.Fatalf("v%d short id action id = %q", version, row.Action.ID)
				}
			}
		}
		if rows != 2 {
			t.Fatalf("v%d rows = %d, want 2", version, rows)
		}
	}
}

func TestListMoreDetailPushBackReturnsSamePage(t *testing.T) {
	first := sampleTimedPages()[:2]
	rest := sampleTimedPages()[2:]
	f := newListFake(t, map[string]notionList[notionPage]{
		"":   {Results: first, HasMore: true, NextCursor: ptrString("c1")},
		"c1": {Results: rest},
	})
	f.setPage("page-recent", first[0])
	f.setBlocks("page-recent", notionList[block]{Results: []block{textBlock("b1", "paragraph", "Hello")}})
	a := f.app()
	a.now = fixedTestNow()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{TimeFilter: "7d"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More == nil {
		t.Fatal("More missing")
	}
	if st := decodeActionState(t, v); st.Cursor != "c1" || st.TimeFilter != "7d" {
		t.Fatalf("view state = %+v", st)
	}
	row := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentRow && c.Key == "page-page-recent"
	})
	if row == nil || row.Action == nil || row.Action.Push == nil {
		t.Fatalf("row push missing: %+v", row)
	}
	pushed, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: row.Action.Push.State}})
	if err != nil || pushed.Mode != "detail" || pushed.PageID != "page-recent" || pushed.Cursor != "" || pushed.TimeFilter != "7d" {
		t.Fatalf("row push state = %+v err=%v", pushed, err)
	}
	detail, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: row.Action.Push.State}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(detail); err != nil {
		t.Fatal(err)
	}
	res, err := a.action(t.Context(), withAction(uiRequest("en", 6), "back", decodeActionState(t, detail)))
	if err != nil || res.View == nil {
		t.Fatalf("back from pushed detail: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if st := decodeActionState(t, res.View); st.Mode != "list" || st.TimeFilter != "7d" {
		t.Fatalf("back state = %+v", st)
	}
	if got := strings.Join(rowKeys(res.View.Sections[0]), ","); got != "page-page-recent,page-page-week" {
		t.Fatalf("back rows = %s", got)
	}
	calls := f.searchCalls()
	if calls[len(calls)-1]["start_cursor"] != nil {
		t.Fatalf("back fetched the next cursor: %+v", calls[len(calls)-1])
	}

	res, err = a.action(t.Context(), withAction(uiRequest("en", 6), "more", decodeActionState(t, v)))
	if err != nil || res.View == nil {
		t.Fatalf("more action: %v", err)
	}
	calls = f.searchCalls()
	if calls[len(calls)-1]["start_cursor"] != "c1" {
		t.Fatalf("more did not follow c1: %+v", calls[len(calls)-1])
	}
}

func TestListQueryPropagationAndSearchPreservesTimeFilter(t *testing.T) {
	f := newListFake(t, map[string]notionList[notionPage]{"": {Results: sampleTimedPages()}})
	a := f.app()
	a.now = fixedTestNow()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "list", Query: "weekly", TimeFilter: "7d"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	calls := f.searchCalls()
	if len(calls) != 1 || calls[0]["query"] != "weekly" {
		t.Fatalf("list query request = %+v", calls)
	}
	if got := strings.Join(rowKeys(v.Sections[0]), ","); got != "page-page-recent,page-page-week" {
		t.Fatalf("filtered query rows = %s", got)
	}
	st := decodeActionState(t, v)
	if st.Query != "weekly" || st.TimeFilter != "7d" {
		t.Fatalf("list state = %+v", st)
	}

	f.reset()
	r := withAction(uiRequest("en", 6), "search", pageState{Mode: "list", TimeFilter: "7d"})
	r.Values = map[string]string{"q": "weekly"}
	res, err := a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("search action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	calls = f.searchCalls()
	if len(calls) != 1 || calls[0]["query"] != "weekly" {
		t.Fatalf("search request = %+v", calls)
	}
	if st := decodeActionState(t, res.View); st.Query != "weekly" || st.TimeFilter != "7d" {
		t.Fatalf("search state = %+v", st)
	}
	if got := strings.Join(rowKeys(res.View.Sections[0]), ","); got != "page-page-recent,page-page-week" {
		t.Fatalf("search rows = %s", got)
	}
}
