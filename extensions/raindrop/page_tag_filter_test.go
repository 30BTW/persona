package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func sampleTaggedBookmarks() []raindrop {
	return []raindrop{
		makeTagRaindrop(1, "One", []string{"reading", "later"}, false, "https://example.com/1"),
		makeTagRaindrop(2, "Two", []string{"reading"}, true, "https://example.com/2"),
		makeTagRaindrop(3, "Three", []string{"later"}, false, "https://example.com/3"),
		makeTagRaindrop(4, "Four", []string{"news"}, false, "https://example.com/4"),
		makeTagRaindrop(5, "Five", []string{"reading", "news"}, true, "https://example.com/5"),
		makeTagRaindrop(6, "Six", nil, false, "https://example.com/6"),
	}
}

func TestListShowsBoundedPopularTagsAndFiltersCurrentList(t *testing.T) {
	clearProxyEnv(t)
	if clearTagActionID != "clear-tag" || tagAllValue != "__raindrop_all_tags__ " {
		t.Fatalf("wire action ids changed: clear=%q all=%q", clearTagActionID, tagAllValue)
	}
	f := newTagFakeServer(t)
	items := sampleTaggedBookmarks()
	f.setPages(0, items)
	a := f.app(tagTestToken)

	v, err := a.render(t.Context(), uiReq("en", 6))
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 2 {
		t.Fatalf("sections = %d, want list and tag filter", len(v.Sections))
	}
	if len(rowKeys(v.Sections[0])) != 6 {
		t.Fatalf("list rows = %d, want 6", len(rowKeys(v.Sections[0])))
	}
	tagSec := v.Sections[1]
	if tagSec.Title != "Filter by tag" {
		t.Fatalf("tag section title = %q", tagSec.Title)
	}
	seg := findComp(&wire.View{Sections: []wire.Section{tagSec}}, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Name != "tag" || seg.Action == nil || seg.Action.ID != "tag" {
		t.Fatalf("segmented tag filter missing: %+v", tagSec.Items)
	}
	if len(seg.Choices) != 4 {
		t.Fatalf("choices = %+v, want all tags plus reading, later, news", seg.Choices)
	}
	if seg.Choices[0].Value != "__raindrop_all_tags__ " || seg.Value != "__raindrop_all_tags__ " {
		t.Fatalf("all-tags choice/value = %+v / %q", seg.Choices[0], seg.Value)
	}
	if len(seg.Choices) > maxQuickTags+1 {
		t.Fatalf("popular tags not bounded: %d choices", len(seg.Choices))
	}
	for _, ch := range seg.Choices {
		if utf8.RuneCountInString(ch.Title) > 12 {
			t.Fatalf("segmented choice title over 12 runes: %q", ch.Title)
		}
	}

	// Selecting a tag filters the current list and shows the active tag, its
	// match count and a dedicated clear button.
	act := withAction(uiReq("en", 6), "tag", pageState{Mode: "list"}, map[string]string{"tag": "reading"})
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("tag action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if res.View.Sections[0].Title != "3 bookmarks" {
		t.Fatalf("filtered title = %q", res.View.Sections[0].Title)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-1,bookmark-2,bookmark-5" {
		t.Fatalf("filtered rows = %s", keys)
	}
	active := findComp(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Tag: reading")
	})
	if active == nil || !strings.Contains(active.Text, "3 matching loaded bookmarks") {
		t.Fatalf("active tag text missing: %+v", res.View.Sections[1].Items)
	}
	clear := findComp(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "Clear tag filter"
	})
	if clear == nil || clear.Action == nil || clear.Action.ID != "clear-tag" {
		t.Fatalf("clear tag button missing or not dedicated: %+v", res.View.Sections[1].Items)
	}
	seg = findComp(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "reading" {
		t.Fatalf("active segmented value = %+v", seg)
	}
	st := decodeViewState(t, res.View)
	if st.Tag != "reading" || st.Mode != "list" {
		t.Fatalf("state after tag action = %+v", st)
	}

	// Direct values match case-insensitively.
	plain := withAction(uiReq("en", 6), "tag", pageState{Mode: "list"}, map[string]string{"tag": "READING"})
	res, err = a.action(t.Context(), plain)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("plain tag action: %+v %v", res, err)
	}
	if !strings.Contains(findComp(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Tag: READING")
	}).Text, "3 matching loaded bookmarks") {
		t.Fatalf("case-insensitive active tag missing: %+v", res.View.Sections[1].Items)
	}

	// The dedicated clear-tag action restores the whole list.
	clearing := withAction(uiReq("en", 6), "clear-tag", pageState{Mode: "list", Tag: "reading"}, nil)
	res, err = a.action(t.Context(), clearing)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 6 {
		t.Fatalf("clear action: %+v %v", res, err)
	}
	if decodeViewState(t, res.View).Tag != "" {
		t.Fatal("clear action retained the tag")
	}
	if findComp(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "Clear tag filter"
	}) != nil {
		t.Fatal("clear button shown without an active tag")
	}

	// The all-tags sentinel on the segmented action also clears the filter.
	all := withAction(uiReq("en", 6), "tag", pageState{Mode: "list", Tag: "reading"}, map[string]string{"tag": "__raindrop_all_tags__ "})
	res, err = a.action(t.Context(), all)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 6 || decodeViewState(t, res.View).Tag != "" {
		t.Fatalf("all-tags action: %+v %v", res, err)
	}

	// Old apps carry the tag in a colon-suffixed action id.
	legacy := withAction(uiReq("en", 3), "tag:reading", pageState{Mode: "list"}, nil)
	res, err = a.action(t.Context(), legacy)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 || decodeViewState(t, res.View).Tag != "reading" {
		t.Fatalf("colon-suffixed tag action: %+v %v", res, err)
	}

	// Invalid tag values and mismatched values are rejected.
	for _, req := range []*ext.UIRequest{
		withAction(uiReq("en", 6), "tag", pageState{Mode: "list"}, map[string]string{"tag": " "}),
		withAction(uiReq("en", 6), "tag", pageState{Mode: "list"}, map[string]string{"tag": strings.Repeat("t", maxTagRunes+1)}),
		withAction(uiReq("en", 6), "tag", pageState{Mode: "list"}, map[string]string{"tag": "\u202e\u200e"}),
		withAction(uiReq("en", 6), "tag", pageState{Mode: "list"}, map[string]string{"tag": "#"}),
		withAction(uiReq("en", 6), "tag:", pageState{Mode: "list"}, nil),
		withAction(uiReq("en", 6), "tag:"+strings.Repeat("t", maxTagRunes+1), pageState{Mode: "list"}, nil),
		withAction(uiReq("en", 6), "tag:reading", pageState{Mode: "list"}, map[string]string{"tag": "news"}),
		withAction(uiReq("en", 6), "tag", pageState{Mode: "list"}, map[string]string{"tag": ""}),
		withAction(uiReq("en", 6), "tag", pageState{Mode: "list"}, nil),
	} {
		if _, err := a.action(t.Context(), req); err == nil {
			t.Fatalf("accepted invalid tag action %q with values %v", req.Action, req.Values)
		}
	}

	// Tag actions are only valid in the list view.
	for _, st := range []pageState{
		{Mode: "detail", Bookmark: 1, DraftID: "d"},
		{Mode: "form", DraftID: "d"},
		{Mode: "review", DraftID: "d"},
	} {
		for _, req := range []*ext.UIRequest{
			withAction(uiReq("en", 6), "tag", st, map[string]string{"tag": "reading"}),
			withAction(uiReq("en", 6), "tag:reading", st, nil),
			withAction(uiReq("en", 6), "clear-tag", st, nil),
		} {
			if _, err := a.action(t.Context(), req); err == nil {
				t.Fatalf("action %q accepted in mode %q", req.Action, st.Mode)
			}
		}
	}
}

func TestListTagFilterSurvivesDetailAndBack(t *testing.T) {
	clearProxyEnv(t)
	f := newTagFakeServer(t)
	f.setPages(0, sampleTaggedBookmarks())
	f.setDetail(makeTagRaindrop(1, "One", []string{"reading", "later"}, false, "https://example.com/1"))
	f.setDetail(makeTagRaindrop(2, "Two", []string{"reading"}, true, "https://example.com/2"))
	a := f.app(tagTestToken)

	filtered := pageState{Mode: "list", Tag: "reading"}
	v, err := a.page(t.Context(), uiReq("en", 6), filtered)
	if err != nil || len(rowKeys(v.Sections[0])) != 3 {
		t.Fatalf("filtered list: %v", err)
	}

	detail := withAction(uiReq("en", 6), "detail", filtered, map[string]string{"id": "1"})
	res, err := a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st := decodeViewState(t, res.View)
	if st.Mode != "detail" || st.Bookmark != 1 || st.Tag != "reading" || st.ShowMarkdown {
		t.Fatalf("detail state = %+v", st)
	}

	back := withAction(uiReq("en", 6), "back", st, nil)
	res, err = a.action(t.Context(), back)
	if err != nil || res.View == nil {
		t.Fatalf("back action: %v", err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-1,bookmark-2,bookmark-5" {
		t.Fatalf("tag filter lost after back: %s", keys)
	}
	if findComp(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Tag: reading")
	}) == nil {
		t.Fatal("active tag missing after back")
	}
	st = decodeViewState(t, res.View)
	if st.Tag != "reading" || st.Mode != "list" {
		t.Fatalf("state after back = %+v", st)
	}

	// Old apps open the detail page through a colon-suffixed action id and
	// keep the active filter through back.
	legacyDetail := withAction(uiReq("en", 3), "detail:1", filtered, nil)
	res, err = a.action(t.Context(), legacyDetail)
	if err != nil || res.View == nil {
		t.Fatalf("legacy detail action: %v", err)
	}
	if st = decodeViewState(t, res.View); st.Mode != "detail" || st.Bookmark != 1 || st.Tag != "reading" {
		t.Fatalf("legacy detail state = %+v", st)
	}
	legacyBack := withAction(uiReq("en", 3), "back", st, nil)
	res, err = a.action(t.Context(), legacyBack)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("legacy back: %v", err)
	}
	legacySeg := findComp(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if legacySeg == nil || legacySeg.Value != "reading" {
		t.Fatalf("UI version 3 segmented filter = %+v", legacySeg)
	}

	// Switching search or collection clears the tag filter.
	for _, tc := range []struct {
		action string
		values map[string]string
	}{
		{"search", map[string]string{"q": "Article"}},
		{"collection", map[string]string{"collection": "-1"}},
	} {
		req := withAction(uiReq("en", 6), tc.action, pageState{Mode: "list", Tag: "reading"}, tc.values)
		res, err := a.action(t.Context(), req)
		if err != nil || res.View == nil {
			t.Fatalf("%s: %v", tc.action, err)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("%s CheckView: %v", tc.action, err)
		}
		if st := decodeViewState(t, res.View); st.Tag != "" {
			t.Fatalf("%s retained tag: %+v", tc.action, st)
		}
	}

	// Entering detail resets the Markdown toggle.
	entered := withAction(uiReq("en", 6), "detail", pageState{Mode: "list", Tag: "reading", ShowMarkdown: true}, map[string]string{"id": "1"})
	res, err = a.action(t.Context(), entered)
	if err != nil || decodeViewState(t, res.View).ShowMarkdown {
		t.Fatalf("detail did not reset ShowMarkdown: %+v %v", res, err)
	}

	// Detail actions are rejected outside the list view or with bad IDs.
	for _, req := range []*ext.UIRequest{
		withAction(uiReq("en", 6), "detail", pageState{Mode: "detail", Bookmark: 1, DraftID: "d"}, map[string]string{"id": "2"}),
		withAction(uiReq("en", 6), "detail:2", pageState{Mode: "detail", Bookmark: 1, DraftID: "d"}, nil),
		withAction(uiReq("en", 6), "detail", pageState{Mode: "list"}, map[string]string{"id": "0"}),
		withAction(uiReq("en", 6), "detail", pageState{Mode: "list"}, map[string]string{"id": "abc"}),
		withAction(uiReq("en", 6), "detail:abc", pageState{Mode: "list"}, nil),
		withAction(uiReq("en", 6), "detail:-1", pageState{Mode: "list"}, nil),
		withAction(uiReq("en", 6), "detail:1", pageState{Mode: "list"}, map[string]string{"id": "2"}),
	} {
		if _, err := a.action(t.Context(), req); err == nil {
			t.Fatalf("accepted invalid detail action %q with %v", req.Action, req.Values)
		}
	}

	// Load more keeps the active tag filter.
	page0 := make([]raindrop, 50)
	page1 := make([]raindrop, 50)
	for i := range page0 {
		page0[i] = makeTagRaindrop(int64(i+1), fmt.Sprintf("P0 %d", i), []string{"reading"}, false, "https://example.com/p0")
		page1[i] = makeTagRaindrop(int64(51+i), fmt.Sprintf("P1 %d", i), []string{"reading"}, false, "https://example.com/p1")
	}
	f.setPages(0, page0, page1)
	f.setCount(0, 100)
	more := withAction(uiReq("en", 6), "more", pageState{Mode: "list", Tag: "reading"}, nil)
	res, err = a.action(t.Context(), more)
	if err != nil || res.View == nil {
		t.Fatalf("more with tag filter: %v", err)
	}
	if st := decodeViewState(t, res.View); st.Tag != "reading" || st.Pages != 1 {
		t.Fatalf("more state = %+v", st)
	}
	if n := len(rowKeys(res.View.Sections[0])); n != 100 {
		t.Fatalf("rows after more = %d, want 100", n)
	}
}

func TestListTagFilterDegradesSegmentedByVersionAndTitleLength(t *testing.T) {
	clearProxyEnv(t)
	f := newTagFakeServer(t)
	f.setPages(0, sampleTaggedBookmarks())
	a := f.app(tagTestToken)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			for _, st := range []pageState{
				{Mode: "list"},
				{Mode: "list", Tag: "reading"},
				{Mode: "list", Tag: "missing"},
			} {
				v, err := a.page(t.Context(), uiReq(locale, version), st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v: CheckView: %v", locale, version, st, err)
				}
				if n := viewComponentCount(v); n > 300 {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				if len(v.State) > wire.StateMost {
					t.Fatalf("%s v%d %+v: state too large", locale, version, st)
				}
				seg := findComp(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if version < minSegmentedUIVersion {
					if seg != nil {
						t.Fatalf("%s v%d used segmented below UI version 2", locale, version)
					}
					btn := findComp(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, tagActionPrefix)
					})
					if btn == nil {
						t.Fatalf("%s v%d missing tag buttons: %+v", locale, version, v.Sections)
					}
					for _, item := range v.Sections[1].Items {
						if item.Action != nil && len([]rune(item.Action.ID)) > 128 {
							t.Fatalf("%s v%d action id over 128 runes", locale, version)
						}
					}
				} else if seg == nil || seg.Name != "tag" {
					t.Fatalf("%s v%d missing segmented tag filter", locale, version)
				}
				if version < minEmptyUIVersion {
					if findComp(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
						t.Fatalf("%s v%d used empty component below UI version 3", locale, version)
					}
				}
				if st.Tag == "missing" {
					empty := findComp(v, func(c wire.Component) bool {
						return (c.Type == wire.ComponentEmpty && c.Title == tx.noTagBookmarks) ||
							(c.Type == wire.ComponentText && c.Text == tx.noTagBookmarks)
					})
					if empty == nil {
						t.Fatalf("%s v%d no-tag empty state missing: %+v", locale, version, v.Sections)
					}
				}
			}
		}
	}

	// An empty library falls back to text below UI version 3 and uses the
	// empty component on version 3 and newer.
	emptyFake := newTagFakeServer(t)
	emptyFake.setPages(0, []raindrop{})
	emptyApp := emptyFake.app(tagTestToken)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 6} {
			v, err := emptyApp.page(t.Context(), uiReq(locale, version), pageState{Mode: "list"})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			empty := findComp(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty })
			text := findComp(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && c.Text == tx.none && c.Style == wire.TextStyleSecondary
			})
			if version < minEmptyUIVersion {
				if empty != nil || text == nil {
					t.Fatalf("%s v%d empty fallback wrong: empty=%v text=%v", locale, version, empty, text)
				}
			} else if empty == nil || empty.Title != tx.none || text != nil {
				t.Fatalf("%s v%d empty component wrong: %+v", locale, version, empty)
			}
			if len(v.Sections) != 1 {
				t.Fatalf("%s v%d empty library showed a tag section", locale, version)
			}
		}
	}

	// Long tag titles force the button fallback even on modern UI versions.
	longTag := "this-tag-is-way-too-long"
	longFake := newTagFakeServer(t)
	longFake.setPages(0, []raindrop{
		makeTagRaindrop(1, "Long", []string{longTag, "short"}, false, "https://example.com/long"),
		makeTagRaindrop(2, "Short", []string{"short"}, false, "https://example.com/short"),
	})
	longApp := longFake.app(tagTestToken)
	for _, version := range []int{2, 6} {
		v, err := longApp.page(t.Context(), uiReq("en", version), pageState{Mode: "list"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d long tag CheckView: %v", version, err)
		}
		if findComp(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
			t.Fatalf("v%d used segmented with a long tag title", version)
		}
		btn := findComp(v, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Title == longTag
		})
		if btn == nil || btn.Action == nil || btn.Action.ID != tagActionPrefix+longTag ||
			utf8.RuneCountInString(btn.Action.ID) > 128 || btn.Action.Values["tag"] != longTag {
			t.Fatalf("v%d long tag button = %+v", version, btn)
		}
	}
	activeLong, err := longApp.page(t.Context(), uiReq("en", 6), pageState{Mode: "list", Tag: longTag})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(activeLong); err != nil {
		t.Fatal(err)
	}
	if findComp(activeLong, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
		t.Fatal("segmented used for an active long tag")
	}
	if findComp(activeLong, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "Clear tag filter"
	}) == nil {
		t.Fatal("clear-tag button missing for an active long tag")
	}

	// Display copy is redacted before it reaches tag controls and active text.
	secret := "rd_visible_secret_token"
	redFake := newTagFakeServer(t)
	redFake.setPages(0, []raindrop{
		makeTagRaindrop(1, "Secret", []string{secret, "reading"}, false, "https://example.com/secret"),
		makeTagRaindrop(2, "Plain", []string{"reading"}, false, "https://example.com/plain"),
	})
	redApp := redFake.app(secret)
	v, err := redApp.page(t.Context(), uiReq("en", 6), pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("rendered view leaked the secret tag:\n%s", raw)
	}
	segRed := findComp(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if segRed == nil || strings.Contains(choiceTitles(*segRed), "[REDACTED]") || choiceTitles(*segRed) != "All tags|reading" {
		t.Fatalf("secret tag entered the quick filter: %+v", v.Sections[1].Items)
	}
	tagRaw, _ := json.Marshal(v.Sections[1])
	if strings.Contains(string(tagRaw), "[REDACTED]") || strings.Contains(string(tagRaw), secret) {
		t.Fatalf("tag section rendered a redacted quick tag: %s", tagRaw)
	}
	// A crafted state carrying the secret is cleared before rendering so the
	// view, its controls and its encoded state never echo the raw secret.
	crafted, err := redApp.page(t.Context(), uiReq("en", 6), pageState{Mode: "list", Tag: secret})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(crafted); err != nil {
		t.Fatal(err)
	}
	rawCrafted, _ := json.Marshal(crafted)
	if strings.Contains(string(rawCrafted), secret) {
		t.Fatalf("crafted secret tag leaked into view:\n%s", rawCrafted)
	}
	if findComp(crafted, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "matching loaded bookmarks")
	}) != nil {
		t.Fatal("secret tag filter was not cleared")
	}
	for _, section := range crafted.Sections {
		for _, item := range section.Items {
			if strings.Contains(item.Title, secret) || strings.Contains(item.Text, secret) || strings.Contains(choiceTitles(item), secret) {
				t.Fatalf("component leaked the secret: %+v", item)
			}
		}
	}
	// The render and action paths reject a state or action carrying the secret.
	if _, err := redApp.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "list", Tag: secret}),
	}}); err == nil {
		t.Fatal("render accepted a secret tag in page state")
	}
	if _, err := redApp.action(t.Context(), withAction(uiReq("en", 6), "tag", pageState{Mode: "list"}, map[string]string{"tag": secret})); err == nil {
		t.Fatal("tag action accepted the secret")
	}
	if _, err := redApp.action(t.Context(), withAction(uiReq("en", 6), "tag:"+secret, pageState{Mode: "list"}, nil)); err == nil {
		t.Fatal("colon tag action accepted the secret")
	}

	// Detail rows use a colon-suffixed action id below UI version 4 and action
	// values on version 4 and newer.
	v1, err := a.page(t.Context(), uiReq("en", 3), pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	row := findComp(v1, func(c wire.Component) bool { return c.Type == wire.ComponentRow })
	if row == nil || row.Action == nil || row.Action.ID != "detail:1" || utf8.RuneCountInString(row.Action.ID) > 128 {
		t.Fatalf("legacy row action = %+v", row)
	}
	v6, err := a.page(t.Context(), uiReq("en", 6), pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	row = findComp(v6, func(c wire.Component) bool { return c.Type == wire.ComponentRow })
	if row == nil || row.Action == nil || row.Action.ID != "detail" || row.Action.Values["id"] != "1" {
		t.Fatalf("modern row action = %+v", row)
	}
}

func choiceTitles(c wire.Component) string {
	var parts []string
	for _, ch := range c.Choices {
		parts = append(parts, ch.Title)
	}
	return strings.Join(parts, "|")
}

func TestEncodeStateDegradesAndMoreHonorsFullStateLimit(t *testing.T) {
	clearProxyEnv(t)
	normal := pageState{Collection: 12, Query: "go", Pages: 2, Mode: "list", Tag: "reading", ShowMarkdown: true}
	if got, want := encodeState(normal), ext.EncodeState(normal); got != want {
		t.Fatalf("encodeState changed a fitting state: %q vs %q", got, want)
	}

	huge := pageState{Mode: "review", DraftID: "draft-1", Tag: "reading", ShowMarkdown: true,
		Save: saveArgs{URL: "https://example.com/x", Note: strings.Repeat("字", 7000)}}
	encoded := encodeState(huge)
	if len(encoded) > wire.StateMost || encoded == "" {
		t.Fatalf("encoded huge state has %d bytes", len(encoded))
	}
	var decoded pageState
	if err := json.Unmarshal([]byte(encoded), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Tag != "" || decoded.ShowMarkdown || decoded.Save.Note != "" {
		t.Fatalf("huge state did not degrade safely: %+v", decoded)
	}
	if decoded.Mode != "review" || decoded.DraftID != "draft-1" {
		t.Fatalf("huge state lost its draft identity: %+v", decoded)
	}
	if _, err := (&app{}).readState(&ext.UIRequest{UIParams: wire.UIParams{State: encoded}}); err != nil {
		t.Fatalf("degraded state rejected by readState: %v", err)
	}
	hugeQuery := pageState{Mode: "list", Query: strings.Repeat("q", 20000), Tag: "reading"}
	if got := encodeState(hugeQuery); len(got) > wire.StateMost {
		t.Fatalf("huge query state has %d bytes", len(got))
	}

	// Build a list state that fits exactly while the same state with the next
	// page number does not, then verify More is neither mounted nor applied.
	makeState := func(noteLen int) pageState {
		return pageState{Mode: "list", Save: saveArgs{URL: "https://example.com/x", Note: strings.Repeat("x", noteLen)}}
	}
	lo, hi := 0, 20000
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if stateFits(makeState(mid)) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	st := makeState(lo)
	next := st
	next.Pages = 1
	if !stateFits(st) || stateFits(next) {
		t.Fatalf("boundary state: fits=%v nextFits=%v size=%d", stateFits(st), stateFits(next), len(ext.EncodeState(st)))
	}
	degradedNext := encodeState(next)
	if len(degradedNext) > wire.StateMost {
		t.Fatalf("degraded next state has %d bytes", len(degradedNext))
	}
	var degraded pageState
	if err := json.Unmarshal([]byte(degradedNext), &degraded); err != nil {
		t.Fatal(err)
	}
	if degraded.Pages != 0 {
		t.Fatalf("degraded next state kept pagination: %+v", degraded)
	}

	f := newTagFakeServer(t)
	f.setPages(0, pageOf50(1, []string{"reading"}), pageOf50(51, []string{"reading"}))
	f.setCount(0, 1000)
	a := f.app(tagTestToken)

	v, err := a.page(t.Context(), uiReq("en", 6), st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More mounted although the next pagination state exceeds the state limit")
	}
	if len(v.State) > wire.StateMost {
		t.Fatalf("view state has %d bytes", len(v.State))
	}

	more := &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more", State: ext.EncodeState(st),
	}}
	if _, err := a.action(t.Context(), more); err == nil {
		t.Fatal("more action updated state past the state limit")
	}

	smaller := makeState(max(0, lo-200))
	nextSmaller := smaller
	nextSmaller.Pages = 1
	if !stateFits(nextSmaller) {
		t.Fatal("smaller state should fit with pagination")
	}
	v, err = a.page(t.Context(), uiReq("en", 6), smaller)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More == nil {
		t.Fatal("More missing when the next pagination state fits")
	}
	more.State = ext.EncodeState(smaller)
	res, err := a.action(t.Context(), more)
	if err != nil || res.View == nil {
		t.Fatalf("more on fitting state: %v", err)
	}
	if st := decodeViewState(t, res.View); st.Pages != 1 {
		t.Fatalf("more state = %+v", st)
	}
}

func TestListPopularTagsCappedAtFour(t *testing.T) {
	clearProxyEnv(t)
	f := newTagFakeServer(t)
	f.setPages(0, []raindrop{
		makeTagRaindrop(1, "One", []string{"alpha"}, false, "https://example.com/1"),
		makeTagRaindrop(2, "Two", []string{"alpha", "beta"}, false, "https://example.com/2"),
		makeTagRaindrop(3, "Three", []string{"alpha", "beta", "gamma"}, false, "https://example.com/3"),
		makeTagRaindrop(4, "Four", []string{"delta"}, false, "https://example.com/4"),
		makeTagRaindrop(5, "Five", []string{"epsilon"}, false, "https://example.com/5"),
		makeTagRaindrop(6, "Six", []string{"zeta"}, false, "https://example.com/6"),
	})
	a := f.app(tagTestToken)
	want := []string{"alpha", "beta", "delta", "epsilon"}

	v6, err := a.page(t.Context(), uiReq("en", 6), pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v6); err != nil {
		t.Fatal(err)
	}
	seg := findComp(v6, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || len(seg.Choices) != maxQuickTags+1 {
		t.Fatalf("segmented choices = %+v", seg)
	}
	for i, tag := range want {
		if seg.Choices[i+1].Title != tag {
			t.Fatalf("choice %d = %q, want %q (%+v)", i+1, seg.Choices[i+1].Title, tag, seg.Choices)
		}
	}
	for _, excluded := range []string{"gamma", "zeta"} {
		if strings.Contains(choiceTitles(*seg), excluded) {
			t.Fatalf("choice list included %q beyond the top four: %+v", excluded, seg.Choices)
		}
	}

	v1, err := a.page(t.Context(), uiReq("en", 1), pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v1); err != nil {
		t.Fatal(err)
	}
	var buttons []string
	for _, item := range v1.Sections[1].Items {
		if item.Type == wire.ComponentButton && item.Action != nil && strings.HasPrefix(item.Action.ID, tagActionPrefix) {
			buttons = append(buttons, item.Title)
		}
	}
	if len(buttons) != maxQuickTags || strings.Join(buttons, ",") != strings.Join(want, ",") {
		t.Fatalf("popular tag buttons = %v, want %v", buttons, want)
	}
}

func TestBookmarkTitleFallbackClearsCredentialURLs(t *testing.T) {
	clearProxyEnv(t)
	a := &app{}
	item := raindrop{ID: 9, Title: "", Link: "https://user:pass@example.com/private", Domain: "example.com"}
	v := a.detailView(uiReq("en", 6), pageState{Mode: "detail", Bookmark: 9, DraftID: "d"}, item)
	if v.Title != "example.com" {
		t.Fatalf("detail title = %q, want domain fallback", v.Title)
	}
	row := bookmarkRowFor(uiReq("en", 6), item, "")
	if row.Title != "example.com" || strings.Contains(row.Title, "private") || strings.Contains(row.Title, "user:pass") {
		t.Fatalf("row title = %q, want cleared credential URL fallback", row.Title)
	}
	if got := bookmarkTitleRedacted(raindrop{ID: 10, Title: "", Link: "https://example.com/safe", Domain: "example.com"}, ""); got != "https://example.com/safe" {
		t.Fatalf("safe link fallback = %q", got)
	}
	if got := bookmarkTitleRedacted(raindrop{ID: 11, Title: "", Link: "http://example.com/plain", Domain: "example.com"}, ""); got != "example.com" {
		t.Fatalf("http fallback = %q", got)
	}
}

func TestFilteredListFooterDoesNotReportTagFilterAsTruncation(t *testing.T) {
	clearProxyEnv(t)
	f := newTagFakeServer(t)
	f.setPages(0, []raindrop{
		makeTagRaindrop(1, "One", []string{"reading"}, false, "https://example.com/1"),
		makeTagRaindrop(2, "Two", []string{"reading"}, false, "https://example.com/2"),
		makeTagRaindrop(3, "Three", []string{"reading"}, false, "https://example.com/3"),
		makeTagRaindrop(4, "Four", []string{"other"}, false, "https://example.com/4"),
		makeTagRaindrop(5, "Five", []string{"other"}, false, "https://example.com/5"),
	})
	a := f.app(tagTestToken)
	v, err := a.page(t.Context(), uiReq("en", 6), pageState{Mode: "list", Tag: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if n := len(rowKeys(v.Sections[0])); n != 3 {
		t.Fatalf("rows = %d, want 3", n)
	}
	if v.Sections[0].Title != "3 bookmarks" {
		t.Fatalf("title = %q", v.Sections[0].Title)
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("tag filtering was misreported as truncation: %q", v.Sections[0].Footer)
	}

	// At the hard page cap the footer reports the loaded valid count, never the
	// filtered row count.
	pages := make([][]raindrop, 4)
	id := int64(1)
	for p := range 4 {
		pages[p] = make([]raindrop, 50)
		for i := range pages[p] {
			tags := []string{"other"}
			if id <= 3 {
				tags = []string{"reading"}
			}
			pages[p][i] = makeTagRaindrop(id, fmt.Sprintf("Item %d", id), tags, false, "https://example.com/i")
			id++
		}
	}
	f.setPages(0, pages...)
	f.setCount(0, 300)
	v, err = a.page(t.Context(), uiReq("en", 6), pageState{Mode: "list", Pages: 3, Tag: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if n := len(rowKeys(v.Sections[0])); n != 3 {
		t.Fatalf("rows = %d, want 3", n)
	}
	want := fmt.Sprintf(textsFor("en").listTruncated, 200)
	if v.Sections[0].Footer != want {
		t.Fatalf("footer = %q, want %q", v.Sections[0].Footer, want)
	}
}

func TestPopularTagFilterSkipsSecretTags(t *testing.T) {
	clearProxyEnv(t)
	secret := "rd_quick_secret_token"
	f := newTagFakeServer(t)
	f.setPages(0, []raindrop{
		makeTagRaindrop(1, "One", []string{secret, "reading"}, false, "https://example.com/1"),
		makeTagRaindrop(2, "Two", []string{strings.ToUpper(secret), "later"}, false, "https://example.com/2"),
		makeTagRaindrop(3, "Three", []string{"reading"}, true, "https://example.com/3"),
		makeTagRaindrop(4, "Four", []string{"safe"}, false, "https://example.com/4"),
	})
	a := f.app(secret)
	for _, version := range []int{1, 6} {
		v, err := a.page(t.Context(), uiReq("en", version), pageState{Mode: "list"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		raw, _ := json.Marshal(v)
		for _, leaked := range []string{secret, strings.ToUpper(secret)} {
			if strings.Contains(string(raw), leaked) {
				t.Fatalf("v%d quick filter view leaked %q:\n%s", version, leaked, raw)
			}
		}
		tagRaw, _ := json.Marshal(v.Sections[1])
		if strings.Contains(string(tagRaw), "[REDACTED]") {
			t.Fatalf("v%d quick filter rendered a redacted tag: %s", version, tagRaw)
		}
		if strings.Contains(v.State, "[REDACTED]") {
			t.Fatalf("v%d state rendered a redacted tag: %s", version, v.State)
		}
		if version == 6 {
			seg := findComp(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if seg == nil || choiceTitles(*seg) != "All tags|reading|later|safe" {
				t.Fatalf("quick filter choices = %+v", seg)
			}
		} else {
			var titles []string
			for _, item := range v.Sections[1].Items {
				if item.Type == wire.ComponentButton && item.Action != nil && strings.HasPrefix(item.Action.ID, tagActionPrefix) {
					titles = append(titles, item.Title)
				}
			}
			if strings.Join(titles, ",") != "reading,later,safe" {
				t.Fatalf("quick filter buttons = %v", titles)
			}
		}
	}

	// A library whose only tags are secret renders no tag filter section.
	onlyFake := newTagFakeServer(t)
	onlyFake.setPages(0, []raindrop{makeTagRaindrop(1, "Only", []string{secret}, false, "https://example.com/only")})
	only, err := onlyFake.app(secret).page(t.Context(), uiReq("en", 6), pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(only); err != nil {
		t.Fatal(err)
	}
	if len(only.Sections) != 1 {
		t.Fatalf("secret-only tag section rendered: %+v", only.Sections)
	}
	rawOnly, _ := json.Marshal(only)
	if strings.Contains(string(rawOnly), secret) || strings.Contains(only.State, "[REDACTED]") {
		t.Fatalf("secret-only view leaked the tag:\n%s", rawOnly)
	}

	// A literal redaction marker tag is also skipped from quick filters, and a
	// crafted marker tag state is rejected.
	literalFake := newTagFakeServer(t)
	literalFake.setPages(0, []raindrop{
		makeTagRaindrop(1, "Lit", []string{"[REDACTED]", "visible"}, false, "https://example.com/lit"),
	})
	lit, err := literalFake.app(tagTestToken).page(t.Context(), uiReq("en", 6), pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(lit); err != nil {
		t.Fatal(err)
	}
	litTagRaw, _ := json.Marshal(lit.Sections[1])
	if strings.Contains(string(litTagRaw), "[REDACTED]") {
		t.Fatalf("literal marker tag rendered as quick filter: %s", litTagRaw)
	}
	litSeg := findComp(lit, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if litSeg == nil || choiceTitles(*litSeg) != "All tags|visible" {
		t.Fatalf("literal marker choices = %+v", litSeg)
	}
	if _, err := literalFake.app(tagTestToken).render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{Mode: "list", Tag: "[REDACTED]"}),
	}}); err == nil {
		t.Fatal("render accepted the redaction marker as a tag filter")
	}
}
