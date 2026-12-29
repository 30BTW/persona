package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func entryForFeed(id, feedID int64, feedTitle, title string) entry {
	item := entry{ID: id, Title: title, Status: "unread", PublishedAt: "2026-11-10T10:00:00Z", Author: "Author"}
	item.Feed.ID = feedID
	item.Feed.Title = feedTitle
	return item
}

func renderPage(t *testing.T, a *app, locale string, ui int, st pageState) *wire.View {
	t.Helper()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui}}
	v, err := a.page(t.Context(), r, st)
	if err != nil {
		t.Fatalf("%s ui=%d: %v", locale, ui, err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("%s ui=%d: CheckView: %v", locale, ui, err)
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("%s ui=%d: state too large: %d", locale, ui, len(v.State))
	}
	return v
}

func findComponent(v *wire.View, typ string) (wire.Component, bool) {
	for _, s := range v.Sections {
		for _, item := range s.Items {
			if item.Type == typ {
				return item, true
			}
		}
	}
	return wire.Component{}, false
}

func sectionByTitle(v *wire.View, title string) (wire.Section, bool) {
	for _, s := range v.Sections {
		if s.Title == title {
			return s, true
		}
	}
	return wire.Section{}, false
}

func countViewComponents(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

func actionOnView(t *testing.T, a *app, locale string, ui int, view *wire.View, action string, values map[string]string) *wire.ActionResult {
	t.Helper()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: ui, Action: action, Values: values, State: view.State}}
	res, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatalf("%s ui=%d action %q: %v", locale, ui, action, err)
	}
	if res.View != nil {
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("%s ui=%d action %q: CheckView: %v", locale, ui, action, err)
		}
	}
	return res
}

func popularTestServer(t *testing.T) *feedTestServer {
	f := newFeedTestServer(t)
	f.entries = []entry{
		entryForFeed(10, 1, "Alpha", "A1"),
		entryForFeed(11, 1, "Alpha", "A2"),
		entryForFeed(12, 1, "Alpha", "A3"),
		entryForFeed(13, 1, "Alpha", "A4"),
		entryForFeed(14, 1, "Alpha", "A5"),
		entryForFeed(20, 2, "Beta", "B1"),
		entryForFeed(21, 2, "Beta", "B2"),
		entryForFeed(22, 2, "Beta", "B3"),
		entryForFeed(30, 3, "Gamma", "G1"),
		entryForFeed(31, 3, "Gamma", "G2"),
		entryForFeed(40, 4, "Delta", "D1"),
		entryForFeed(50, 5, "Epsilon", "E1"),
	}
	return f
}

func TestPagePopularFeedFilterSegmentedClearAndDetailState(t *testing.T) {
	f := popularTestServer(t)
	a := f.app()
	view := renderPage(t, a, "en", 6, pageState{View: "unread"})
	if view.Sections[0].Title != "12 entries" || len(view.Sections[0].Items) != 12 {
		t.Fatalf("initial list = %q %d", view.Sections[0].Title, len(view.Sections[0].Items))
	}
	tools, ok := sectionByTitle(view, textsFor("en").feedTools)
	if !ok {
		t.Fatal("missing feed tools section")
	}
	seg, ok := findComponent(view, wire.ComponentSegmented)
	if !ok || seg.Name != "feed" || seg.Value != "all" || len(seg.Choices) != 5 {
		t.Fatalf("segmented filter = %+v ok=%v", seg, ok)
	}
	if seg.Choices[0].Value != "all" || seg.Choices[0].Title != "All" {
		t.Fatalf("first choice = %+v", seg.Choices[0])
	}
	wantIDs := []string{"1", "2", "3", "4"}
	for i, id := range wantIDs {
		if seg.Choices[i+1].Value != id {
			t.Fatalf("choice %d = %+v want value %s", i+1, seg.Choices[i+1], id)
		}
	}
	if len(tools.Items) != 2 {
		t.Fatalf("tools items = %+v", tools.Items)
	}

	filtered := actionOnView(t, a, "en", 6, view, "feed", map[string]string{"feed": "1"})
	if filtered.View == nil || filtered.View.Sections[0].Title != "5 entries" || len(filtered.View.Sections[0].Items) != 5 {
		t.Fatalf("filtered view = %+v", filtered.View)
	}
	for _, item := range filtered.View.Sections[0].Items {
		if !strings.HasPrefix(item.Key, "entry-1") {
			t.Fatalf("filtered list kept non-feed entry %q", item.Key)
		}
	}
	seg2, _ := findComponent(filtered.View, wire.ComponentSegmented)
	if seg2.Value != "1" {
		t.Fatalf("segmented active value = %q want 1", seg2.Value)
	}
	activeFound, clearFound := false, false
	for _, item := range filtered.View.Sections[1].Items {
		if item.Type == wire.ComponentText && strings.Contains(item.Text, "Alpha") && strings.Contains(item.Text, "5") {
			activeFound = true
		}
		if item.Type == wire.ComponentButton && item.Action != nil && item.Action.ID == "feed_clear" {
			clearFound = true
		}
	}
	if !activeFound || !clearFound {
		t.Fatalf("active filter status or clear button missing: %+v", filtered.View.Sections[1].Items)
	}

	cleared := actionOnView(t, a, "en", 6, filtered.View, "feed_clear", nil)
	if cleared.View == nil || cleared.View.Sections[0].Title != "12 entries" {
		t.Fatalf("cleared view = %+v", cleared.View)
	}
	seg3, _ := findComponent(cleared.View, wire.ComponentSegmented)
	if seg3.Value != "all" {
		t.Fatalf("cleared segmented value = %q", seg3.Value)
	}

	suffixOnly := actionOnView(t, a, "en", 6, view, "feed:2", nil)
	if suffixOnly.View == nil || suffixOnly.View.Sections[0].Title != "3 entries" {
		t.Fatalf("colon suffix filter view = %+v", suffixOnly.View)
	}
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: suffixOnly.View.State}}).DecodeState(&st); err != nil || st.FeedID != 2 {
		t.Fatalf("suffix state = %+v err=%v", st, err)
	}

	detail := actionOnView(t, a, "en", 6, suffixOnly.View, "detail", map[string]string{"id": "21"})
	if detail.View == nil || detail.View.Title != "B2" {
		t.Fatalf("detail view = %+v", detail.View)
	}
	st = pageState{}
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: detail.View.State}}).DecodeState(&st); err != nil {
		t.Fatalf("detail state decode: %v", err)
	}
	if st.Mode != "detail" || st.EntryID != 21 || st.FeedID != 2 {
		t.Fatalf("detail state lost filter: %+v", st)
	}
	back := actionOnView(t, a, "en", 6, detail.View, "back", nil)
	if back.View == nil || back.View.Sections[0].Title != "3 entries" {
		t.Fatalf("back view lost filter: %+v", back.View)
	}
	st = pageState{}
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: back.View.State}}).DecodeState(&st); err != nil || st.FeedID != 2 || st.Mode != "" {
		t.Fatalf("back state = %+v err=%v", st, err)
	}
	seg4, _ := findComponent(back.View, wire.ComponentSegmented)
	if seg4.Value != "2" {
		t.Fatalf("back segmented value = %q", seg4.Value)
	}
}

func TestPageFeedFilterRejectsInvalidActions(t *testing.T) {
	f := popularTestServer(t)
	a := f.app()
	view := renderPage(t, a, "en", 6, pageState{View: "unread"})
	cases := []struct {
		action string
		values map[string]string
	}{
		{"feed", nil},
		{"feed", map[string]string{"feed": ""}},
		{"feed", map[string]string{"feed": "0"}},
		{"feed", map[string]string{"feed": "-1"}},
		{"feed", map[string]string{"feed": "abc"}},
		{"feed:0", nil},
		{"feed:-2", nil},
		{"feed:abc", nil},
		{"feed:", nil},
		{"feed:+1", nil},
		{"feed:01", nil},
		{"feed:all", nil},
		{"feed: 1", nil},
		{"feed:2", map[string]string{"feed": "1"}},
	}
	for _, tc := range cases {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: tc.action, Values: tc.values, State: view.State}}
		_, err := a.action(t.Context(), r)
		if err == nil {
			t.Fatalf("accepted invalid feed action %q %v", tc.action, tc.values)
		}
		if strings.Contains(err.Error(), "unknown page action") || !strings.Contains(err.Error(), "invalid") {
			t.Fatalf("action %q %v failed for wrong reason: %v", tc.action, tc.values, err)
		}
	}
	for _, action := range []string{"feed:1", "feed_clear", "opml"} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: action, State: ext.EncodeState(pageState{Mode: "detail", EntryID: 11, DraftID: "draft-1"})}}
		if _, err := a.action(t.Context(), r); err == nil {
			t.Fatalf("%s action accepted in detail mode", action)
		}
	}
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "detail:11", Values: map[string]string{"id": "12"}, State: view.State}}
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("detail action accepted mismatched id")
	}
}

func TestPageFeedFilterFallbackRowsAndSegmentedLengthLimit(t *testing.T) {
	f := newFeedTestServer(t)
	f.entries = []entry{
		entryForFeed(1, 1, "1234567890123", "Long A"),
		entryForFeed(2, 2, "123456789012", "Short B"),
	}
	a := f.app()
	for ui := 1; ui <= 6; ui++ {
		view := renderPage(t, a, "en", ui, pageState{View: "unread"})
		seg, hasSeg := findComponent(view, wire.ComponentSegmented)
		if ui >= 2 {
			if hasSeg {
				t.Fatalf("ui=%d used segmented with a 13-rune label: %+v", ui, seg)
			}
		} else if hasSeg {
			t.Fatalf("ui=%d used segmented below UI version 2", ui)
		}
		rows := []wire.Component{}
		for _, item := range view.Sections[1].Items {
			if item.Type == wire.ComponentRow {
				rows = append(rows, item)
			}
		}
		if len(rows) != 2 || rows[0].Action == nil || rows[0].Action.ID != "feed:2" || rows[1].Action == nil || rows[1].Action.ID != "feed:1" {
			t.Fatalf("ui=%d fallback rows = %+v", ui, rows)
		}
		for _, row := range rows {
			if ui >= 4 && (row.Action.Values == nil || row.Action.Values["feed"] == "") {
				t.Fatalf("ui=%d row missing values: %+v", ui, row)
			}
			if ui < 4 && len(row.Action.Values) != 0 {
				t.Fatalf("ui=%d row should not rely on Action.Values: %+v", ui, row)
			}
		}
		clicked := actionOnView(t, a, "en", ui, view, "feed:1", nil)
		if clicked.View == nil || clicked.View.Sections[0].Title != "1 entries" {
			t.Fatalf("ui=%d colon action failed: %+v", ui, clicked.View)
		}
	}

	f.mu.Lock()
	f.entries = []entry{
		entryForFeed(1, 1, "123456789012", "Twelve A"),
		entryForFeed(2, 2, "B", "Short B"),
	}
	f.mu.Unlock()
	for ui := 1; ui <= 6; ui++ {
		view := renderPage(t, a, "en", ui, pageState{View: "unread"})
		_, hasSeg := findComponent(view, wire.ComponentSegmented)
		if ui >= 2 && !hasSeg {
			t.Fatalf("ui=%d did not use segmented for 12-rune labels", ui)
		}
		if ui == 1 && hasSeg {
			t.Fatalf("ui=1 used segmented")
		}
	}
}

func TestPageStateEncodingFallsBackWithinLimit(t *testing.T) {
	normal := pageState{View: "starred", Query: "topic", Offset: 50, FeedID: 7, OPML: true}
	raw := encodeState(normal)
	var decoded pageState
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil || decoded != normal {
		t.Fatalf("normal state roundtrip = %+v err=%v raw=%s", decoded, err, raw)
	}

	huge := pageState{View: "search", Query: strings.Repeat("q", 30000), FeedID: 3, OPML: true}
	raw = encodeState(huge)
	if len(raw) > wire.StateMost {
		t.Fatalf("oversized query state length = %d", len(raw))
	}
	decoded = pageState{}
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("degraded state invalid JSON: %v", err)
	}
	if decoded.Query != "" || decoded.View != "unread" || decoded.FeedID != 3 || !decoded.OPML {
		t.Fatalf("unexpected degraded state: %+v", decoded)
	}

	mixed := pageState{View: "unread", Query: strings.Repeat("q", 20000), DraftID: strings.Repeat("d", 20000), FeedID: 5, OPML: true, Mode: "detail", EntryID: 42, Offset: 100}
	raw = encodeState(mixed)
	if len(raw) > wire.StateMost {
		t.Fatalf("mixed oversized state length = %d", len(raw))
	}
	decoded = pageState{}
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("mixed degraded state invalid JSON: %v", err)
	}
	if decoded.Query != "" || decoded.FeedID != 0 || decoded.OPML || decoded.DraftID != "" || decoded.Mode != "detail" || decoded.EntryID != 42 {
		t.Fatalf("unexpected progressive degradation: %+v", decoded)
	}

	r := &ext.UIRequest{UIParams: wire.UIParams{State: `{"pad":"` + strings.Repeat("x", wire.StateMost) + `"}`}}
	if _, err := readState(r); err == nil {
		t.Fatal("readState accepted valid JSON state over the wire limit")
	}
	for _, st := range []pageState{
		{FeedID: -1},
		{View: "other"},
		{Mode: "other"},
		{Offset: maxStateOffset + 1},
	} {
		r := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(st)}}
		if _, err := readState(r); err == nil {
			t.Fatalf("readState accepted invalid state %+v", st)
		}
	}
}

func TestPageLowUIVersionsRenderCompatibleComponents(t *testing.T) {
	f := newFeedTestServer(t)
	f.feeds = []feed{
		syntheticFeed(1, "Alpha", "Tech", "https://alpha.example.com", "https://alpha.example.com/rss", 0, 0, 0, false),
		syntheticFeed(2, "Beta", "Tech", "https://beta.example.com", "https://beta.example.com/rss", 0, 0, 0, false),
	}
	for i := 1; i <= 250; i++ {
		feedID := int64(1)
		title := "Alpha"
		if i > 130 {
			feedID = 2
			title = "Beta"
		}
		f.entries = append(f.entries, entryForFeed(int64(i), feedID, title, fmt.Sprintf("Entry %d", i)))
	}
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for ui := 1; ui <= 6; ui++ {
			view := renderPage(t, a, locale, ui, pageState{View: "unread", Offset: 200, OPML: true})
			if len(view.Sections[0].Items) != 250 {
				t.Fatalf("%s ui=%d rows = %d", locale, ui, len(view.Sections[0].Items))
			}
			if got := countViewComponents(view); got > wire.ItemsMost {
				t.Fatalf("%s ui=%d components = %d > %d", locale, ui, got, wire.ItemsMost)
			}
			_, hasSeg := findComponent(view, wire.ComponentSegmented)
			_, hasCode := findComponent(view, wire.ComponentCode)
			_, hasEmpty := findComponent(view, wire.ComponentEmpty)
			if ui < 2 && hasSeg {
				t.Fatalf("%s ui=%d has segmented", locale, ui)
			}
			if ui >= 2 && !hasSeg {
				t.Fatalf("%s ui=%d missing segmented", locale, ui)
			}
			if ui < 4 && hasCode {
				t.Fatalf("%s ui=%d has code component", locale, ui)
			}
			if ui >= 4 && !hasCode {
				t.Fatalf("%s ui=%d missing code component", locale, ui)
			}
			if hasEmpty {
				t.Fatalf("%s ui=%d unexpected empty component with rows", locale, ui)
			}
			xmlComp, ok := findComponent(view, wire.ComponentText)
			if !ok {
				t.Fatalf("%s ui=%d missing text components", locale, ui)
			}
			_ = xmlComp

			filtered := renderPage(t, a, locale, ui, pageState{View: "unread", Offset: 200, OPML: true, FeedID: 1})
			if len(filtered.Sections[0].Items) != 130 {
				t.Fatalf("%s ui=%d filtered rows = %d", locale, ui, len(filtered.Sections[0].Items))
			}
			if got := countViewComponents(filtered); got > wire.ItemsMost {
				t.Fatalf("%s ui=%d filtered components = %d", locale, ui, got)
			}

			missing := renderPage(t, a, locale, ui, pageState{View: "unread", FeedID: 999})
			emptyItem, hasEmptyItem := findComponent(missing, wire.ComponentEmpty)
			textItem, hasTextItem := findComponent(missing, wire.ComponentText)
			if ui >= 3 {
				if !hasEmptyItem {
					t.Fatalf("%s ui=%d missing empty component for missing feed", locale, ui)
				}
			} else {
				if hasEmptyItem {
					t.Fatalf("%s ui=%d used empty component below UI version 3", locale, ui)
				}
				if !hasTextItem || !strings.Contains(textItem.Text, textsFor(locale).noEntries) {
					t.Fatalf("%s ui=%d missing text fallback empty state: %+v", locale, ui, textItem)
				}
			}
			_ = emptyItem
			if got := countViewComponents(missing); got > wire.ItemsMost {
				t.Fatalf("%s ui=%d missing-feed components = %d", locale, ui, got)
			}
		}
	}
}

func TestPageRowDetailActionWorksAcrossUIVersions(t *testing.T) {
	f := popularTestServer(t)
	a := f.app()
	for ui := 1; ui <= 6; ui++ {
		view := renderPage(t, a, "en", ui, pageState{View: "unread", FeedID: 2})
		var row *wire.Component
		for i := range view.Sections[0].Items {
			if strings.HasPrefix(view.Sections[0].Items[i].Key, "entry-") {
				row = &view.Sections[0].Items[i]
				break
			}
		}
		if row == nil || row.Action == nil || row.Action.ID != "detail:20" {
			t.Fatalf("ui=%d row action = %+v", ui, row)
		}
		values := map[string]string(nil)
		if ui >= 4 {
			values = row.Action.Values
		}
		detail := actionOnView(t, a, "en", ui, view, row.Action.ID, values)
		if detail.View == nil || detail.View.Title != "B1" {
			t.Fatalf("ui=%d detail view = %+v", ui, detail.View)
		}
		back := actionOnView(t, a, "en", ui, detail.View, "back", nil)
		if back.View == nil || back.View.Sections[0].Title != "3 entries" {
			t.Fatalf("ui=%d back lost filter: %+v", ui, back.View)
		}
		var st pageState
		if err := (&ext.UIRequest{UIParams: wire.UIParams{State: back.View.State}}).DecodeState(&st); err != nil || st.FeedID != 2 {
			t.Fatalf("ui=%d back state = %+v err=%v", ui, st, err)
		}
	}
}

func TestPageActiveFeedOutsidePopularFallsBack(t *testing.T) {
	f := popularTestServer(t)
	a := f.app()
	view := renderPage(t, a, "en", 6, pageState{View: "unread", FeedID: 5})
	if _, hasSeg := findComponent(view, wire.ComponentSegmented); hasSeg {
		t.Fatal("segmented used when active feed is outside the full popular set")
	}
	if view.Sections[0].Title != "1 entries" || len(view.Sections[0].Items) != 1 {
		t.Fatalf("filtered list = %q %d", view.Sections[0].Title, len(view.Sections[0].Items))
	}
	tools := view.Sections[1]
	rows, active, clear := 0, false, false
	for _, item := range tools.Items {
		switch item.Type {
		case wire.ComponentRow:
			rows++
		case wire.ComponentText:
			if strings.Contains(item.Text, "Epsilon") && strings.Contains(item.Text, "1") {
				active = true
			}
		case wire.ComponentButton:
			if item.Action != nil && item.Action.ID == "feed_clear" {
				clear = true
			}
		}
	}
	if rows != maxPopularFeeds || !active || !clear {
		t.Fatalf("fallback tools rows=%d active=%v clear=%v items=%+v", rows, active, clear, tools.Items)
	}
}

func TestPageNavigationActionsPreserveFilterAndOPML(t *testing.T) {
	f := newFeedTestServer(t)
	f.feeds = []feed{syntheticFeed(1, "Alpha", "Tech", "https://alpha.example.com", "https://alpha.example.com/rss", 0, 0, 0, false)}
	for i := 1; i <= 60; i++ {
		f.entries = append(f.entries, entryForFeed(int64(i), 1, "Alpha", fmt.Sprintf("Entry %d", i)))
	}
	a := f.app()
	view := renderPage(t, a, "en", 6, pageState{View: "unread", FeedID: 1, OPML: true})
	decode := func(v *wire.View) pageState {
		var st pageState
		if err := (&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}).DecodeState(&st); err != nil {
			t.Fatalf("decode state: %v", err)
		}
		return st
	}
	searched := actionOnView(t, a, "en", 6, view, "search", map[string]string{"q": "Entry 1"})
	st := decode(searched.View)
	if st.View != "search" || st.FeedID != 1 || !st.OPML || st.Query != "Entry 1" {
		t.Fatalf("search state = %+v", st)
	}
	switched := actionOnView(t, a, "en", 6, searched.View, "view", map[string]string{"view": "starred"})
	st = decode(switched.View)
	if st.View != "starred" || st.FeedID != 1 || !st.OPML || st.Query != "" {
		t.Fatalf("view state = %+v", st)
	}
	closed := actionOnView(t, a, "en", 6, switched.View, "opml", nil)
	st = decode(closed.View)
	if st.OPML || st.FeedID != 1 || st.View != "starred" {
		t.Fatalf("opml toggle state = %+v", st)
	}
	more := actionOnView(t, a, "en", 6, closed.View, "more", nil)
	st = decode(more.View)
	if st.Offset != 50 || st.FeedID != 1 || st.OPML || st.View != "starred" {
		t.Fatalf("more state = %+v", st)
	}
}

func TestPageRedactsTokenInOPMLFilterAndDetail(t *testing.T) {
	f := newFeedTestServer(t)
	item := sampleEntry()
	item.Title = "Entry " + testToken
	item.Author = "Author " + testToken
	item.Feed.Title = "Feed " + testToken
	item.Content = "<p>Body " + testToken + "</p>"
	item.URL = "https://articles.example.com/" + testToken
	f.entries = []entry{item}
	f.byFeed = map[int64][]entry{7: {item}}
	f.feeds = []feed{syntheticFeed(7, "Feed "+testToken, "Cat "+testToken, "https://notes.example.com", "https://notes.example.com/rss", 1, 0, 0, false)}
	a := f.app()
	for _, ui := range []int{1, 3, 6} {
		view := renderPage(t, a, "en", ui, pageState{View: "unread", OPML: true, FeedID: 7})
		raw, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), testToken) {
			t.Fatalf("ui=%d list view leaked token: %s", ui, raw)
		}
		if !strings.Contains(string(raw), "[REDACTED]") {
			t.Fatalf("ui=%d list view did not mark redaction: %s", ui, raw)
		}
		detail := renderPage(t, a, "en", ui, pageState{Mode: "detail", EntryID: 42, DraftID: "draft-1", FeedID: 7})
		raw, err = json.Marshal(detail)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), testToken) || !strings.Contains(string(raw), "[REDACTED]") {
			t.Fatalf("ui=%d detail view redaction wrong: %s", ui, raw)
		}
	}
}

func TestPopularFeedExtractionBoundsAndOrder(t *testing.T) {
	entries := []entry{
		entryForFeed(1, 0, "No ID", "skip"),
		entryForFeed(2, 1, "", ""),
		entryForFeed(3, 1, "Zeta", "a"),
		entryForFeed(4, 1, "Zeta", "b"),
		entryForFeed(5, 2, "alpha", "c"),
		entryForFeed(6, 2, "alpha", "d"),
		entryForFeed(7, 3, "Beta", "e"),
		entryForFeed(8, 4, "Gamma", "f"),
		entryForFeed(9, 5, "Delta", "g"),
	}
	got := popularFeedsFromEntries(entries)
	if len(got) != maxPopularFeeds {
		t.Fatalf("popular len = %d want %d: %+v", len(got), maxPopularFeeds, got)
	}
	wantIDs := []int64{2, 1, 3, 5}
	for i, id := range wantIDs {
		if got[i].ID != id {
			t.Fatalf("popular[%d] = %+v want ID %d (all=%+v)", i, got[i], id, got)
		}
	}
	if got[0].Title != "alpha" || got[0].Count != 2 {
		t.Fatalf("popular[0] = %+v", got[0])
	}
	if got[1].Title != "Zeta" || got[1].Count != 2 {
		t.Fatalf("popular[1] = %+v", got[1])
	}
	filtered := filterEntriesByFeed(entries, 2)
	if len(filtered) != 2 {
		t.Fatalf("filterEntriesByFeed len = %d", len(filtered))
	}
	if all := filterEntriesByFeed(entries, 0); len(all) != len(entries) {
		t.Fatalf("zero feed filter changed entries: %d", len(all))
	}
}
