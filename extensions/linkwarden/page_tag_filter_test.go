package main

import (
	"context"
	"encoding/base64"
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

type tagPageFixture struct {
	links []link
	next  int64
}

type taggedLinkwarden struct {
	srv         *httptest.Server
	mu          sync.Mutex
	reqs        []string
	methods     []string
	pages       map[string]tagPageFixture
	links       map[int64]link
	highlights  map[int64][]highlight
	collections []collection
}

func newTaggedLinkwarden(t *testing.T, pages map[string]tagPageFixture) *taggedLinkwarden {
	t.Helper()
	f := &taggedLinkwarden{
		pages:      pages,
		links:      map[int64]link{},
		highlights: map[int64][]highlight{},
	}
	for _, page := range pages {
		for _, item := range page.links {
			f.links[item.ID] = item
		}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, r.URL.RequestURI())
		f.methods = append(f.methods, r.Method)
		f.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api/v1")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case path == "/search":
			cursor := r.URL.Query().Get("cursor")
			f.mu.Lock()
			page, ok := f.pages[cursor]
			f.mu.Unlock()
			if !ok {
				page = tagPageFixture{}
			}
			var next *int64
			if page.next > 0 {
				next = &page.next
			}
			fmt.Fprint(w, searchPageBody(page.links, next))
		case path == "/collections":
			f.mu.Lock()
			cols := append([]collection(nil), f.collections...)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"response": cols})
		case strings.HasPrefix(path, "/links/") && strings.HasSuffix(path, "/highlights"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/links/"), "/highlights")
			var n int64
			_, _ = fmt.Sscanf(id, "%d", &n)
			f.mu.Lock()
			hs := append([]highlight(nil), f.highlights[n]...)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"response": hs})
		case strings.HasPrefix(path, "/links/"):
			id := strings.TrimPrefix(path, "/links/")
			var n int64
			_, _ = fmt.Sscanf(id, "%d", &n)
			f.mu.Lock()
			item, ok := f.links[n]
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"response": item})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *taggedLinkwarden) app() *app {
	return &app{client: newClient(f.srv.URL, testKey), receipts: newWriteStore("")}
}

func (f *taggedLinkwarden) setHighlights(id int64, hs []highlight) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.highlights[id] = hs
}

func (f *taggedLinkwarden) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func sampleTaggedLinks() []link {
	return []link{
		tagTestLink(1, "Bookmark 1", tagsObjects("reading", "later")),
		tagTestLink(2, "Bookmark 2", tagsObjects("reading")),
		tagTestLink(3, "Bookmark 3", tagsObjects("later", "news")),
		tagTestLink(4, "Bookmark 4", tagsObjects("news", "work")),
		tagTestLink(5, "Bookmark 5", tagsObjects("reading", "news", "ideas")),
		tagTestLink(6, "Bookmark 6", nil),
	}
}

func withPageAction(r *ext.UIRequest, action string, st pageState) *ext.UIRequest {
	r.Action = action
	r.State = ext.EncodeState(st)
	return r
}

func decodeViewState(t *testing.T, v *wire.View) pageState {
	t.Helper()
	if v == nil || v.State == "" {
		t.Fatal("action result carries no state")
	}
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}).DecodeState(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func findViewComponent(v *wire.View, match func(wire.Component) bool) *wire.Component {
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

func countViewComponents(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

func listRowKeys(section wire.Section) []string {
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func TestListShowsPopularTagsAndFiltersCurrentPage(t *testing.T) {
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: sampleTaggedLinks()}})
	a := f.app()
	r := uiRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 2 {
		t.Fatalf("sections = %d, want bookmark list and tag filter", len(v.Sections))
	}
	if rows := listRowKeys(v.Sections[0]); len(rows) != 6 {
		t.Fatalf("list rows = %d: %v", len(rows), rows)
	}
	tagSec := v.Sections[1]
	if tagSec.Title != "Filter by tag" {
		t.Fatalf("tag section title = %q", tagSec.Title)
	}
	seg := findViewComponent(&wire.View{Sections: []wire.Section{tagSec}}, func(c wire.Component) bool {
		return c.Type == wire.ComponentSegmented
	})
	if seg == nil || seg.Name != "tag" || seg.Action == nil || seg.Action.ID != "tag" {
		t.Fatalf("segmented tag filter missing: %+v", tagSec.Items)
	}
	if len(seg.Choices) != 5 {
		t.Fatalf("choices = %+v", seg.Choices)
	}
	if seg.Choices[0].Value != tagAllValue || seg.Value != tagAllValue {
		t.Fatalf("all-tags choice/value = %+v / %q", seg.Choices[0], seg.Value)
	}
	wantOrder := []string{"news", "reading", "later", "ideas"}
	for i, want := range wantOrder {
		if seg.Choices[i+1].Value != want {
			t.Fatalf("choice %d = %q, want %q (%+v)", i+1, seg.Choices[i+1].Value, want, seg.Choices)
		}
	}
	for _, ch := range seg.Choices {
		if len([]rune(ch.Title)) > 12 {
			t.Fatalf("segmented choice title over 12 runes: %q", ch.Title)
		}
	}

	act := withPageAction(uiRequest("en", 6), "tag", pageState{})
	act.Values = map[string]string{"tag": "reading"}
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
	if keys := strings.Join(listRowKeys(res.View.Sections[0]), ","); keys != "link-1,link-2,link-5" {
		t.Fatalf("filtered rows = %s", keys)
	}
	active := findViewComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Tag: reading")
	})
	if active == nil || !strings.Contains(active.Text, "3 matching bookmarks on this page") {
		t.Fatalf("active tag text missing: %+v", res.View.Sections[1].Items)
	}
	clear := findViewComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "Clear tag filter"
	})
	if clear == nil || clear.Action == nil || clear.Action.ID != "clear-tag" {
		t.Fatalf("clear tag button missing: %+v", res.View.Sections[1].Items)
	}
	seg = findViewComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "reading" {
		t.Fatalf("active segmented value = %+v", seg)
	}
	st := decodeViewState(t, res.View)
	if st.Tag != "reading" || st.Mode != "list" {
		t.Fatalf("state after tag action = %+v", st)
	}

	// Plain direct values and case-insensitive matching work too.
	plain := withPageAction(uiRequest("en", 6), "tag", pageState{})
	plain.Values = map[string]string{"tag": "READING"}
	res, err = a.action(t.Context(), plain)
	if err != nil || len(listRowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("plain tag action: %+v %v", res, err)
	}
	if got := decodeViewState(t, res.View).Tag; got != "READING" {
		t.Fatalf("plain tag state = %q", got)
	}

	// The dedicated clear-tag action restores the whole list.
	clearing := withPageAction(uiRequest("en", 6), "clear-tag", pageState{Mode: "list", Tag: "reading"})
	res, err = a.action(t.Context(), clearing)
	if err != nil || len(listRowKeys(res.View.Sections[0])) != 6 {
		t.Fatalf("clear action: %+v %v", res, err)
	}
	if decodeViewState(t, res.View).Tag != "" {
		t.Fatal("clear action retained the tag")
	}

	// Empty, sentinel and absent tag values also clear.
	for _, values := range []map[string]string{{"tag": ""}, {"tag": tagAllValue}, nil} {
		req := withPageAction(uiRequest("en", 6), "tag", pageState{Mode: "list", Tag: "reading"})
		req.Values = values
		res, err := a.action(t.Context(), req)
		if err != nil || len(listRowKeys(res.View.Sections[0])) != 6 || decodeViewState(t, res.View).Tag != "" {
			t.Fatalf("clear action values=%v: %+v %v", values, res, err)
		}
	}

	// Invalid and secret-bearing tag values are rejected.
	for _, bad := range []string{" ", strings.Repeat("t", maxTagRunes+1), "\u202e\u200e", "\u200b", "\x00\t", "secret-" + testKey} {
		act := withPageAction(uiRequest("en", 6), "tag", pageState{})
		act.Values = map[string]string{"tag": bad}
		if _, err := a.action(t.Context(), act); err == nil {
			t.Fatalf("accepted invalid tag action %q", bad)
		}
	}
}

func TestListTagFilterSurvivesDetailAndBack(t *testing.T) {
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: sampleTaggedLinks()}})
	f.setHighlights(1, []highlight{{ID: 1, LinkID: 1, Text: "A highlighted passage", Note: "A note"}})
	a := f.app()
	r := uiRequest("en", 6)
	filtered := pageState{Mode: "list", Tag: "reading"}
	v, err := a.page(t.Context(), r, filtered)
	if err != nil || len(listRowKeys(v.Sections[0])) != 3 {
		t.Fatalf("filtered list: %v", err)
	}

	detail := withPageAction(uiRequest("en", 6), "detail", filtered)
	detail.Values = map[string]string{"id": "1"}
	res, err := a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st := decodeViewState(t, res.View)
	if st.Mode != "detail" || st.LinkID != 1 || st.Tag != "reading" || st.ShowMarkdown {
		t.Fatalf("detail state = %+v", st)
	}

	back := withPageAction(uiRequest("en", 6), "back", st)
	res, err = a.action(t.Context(), back)
	if err != nil || res.View == nil {
		t.Fatalf("back action: %v", err)
	}
	if keys := strings.Join(listRowKeys(res.View.Sections[0]), ","); keys != "link-1,link-2,link-5" {
		t.Fatalf("tag filter lost after back: %s", keys)
	}
	if findViewComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Tag: reading")
	}) == nil {
		t.Fatal("active tag missing after back")
	}
	st = decodeViewState(t, res.View)
	if st.Tag != "reading" || st.Mode != "list" || st.LinkID != 0 {
		t.Fatalf("state after back = %+v", st)
	}

	// Searching or changing collection clears the tag filter; Load more keeps it.
	search := withPageAction(uiRequest("en", 6), "search", pageState{Mode: "list", Tag: "reading"})
	search.Values = map[string]string{"q": "Bookmark"}
	res, err = a.action(t.Context(), search)
	if err != nil || res.View == nil {
		t.Fatalf("search action: %v", err)
	}
	if st := decodeViewState(t, res.View); st.Tag != "" || st.Query != "Bookmark" {
		t.Fatalf("search state = %+v", st)
	}
	collection := withPageAction(uiRequest("en", 6), "collection", pageState{Mode: "list", Tag: "reading"})
	collection.Values = map[string]string{"collection": "5"}
	res, err = a.action(t.Context(), collection)
	if err != nil || res.View == nil {
		t.Fatalf("collection action: %v", err)
	}
	if st := decodeViewState(t, res.View); st.Tag != "" || st.CollectionID != 5 {
		t.Fatalf("collection state = %+v", st)
	}
	more := withPageAction(uiRequest("en", 6), "more", pageState{Mode: "list", Pages: 0, Tag: "reading"})
	res, err = a.action(t.Context(), more)
	if err != nil || res.View == nil {
		t.Fatalf("more action: %v", err)
	}
	if st := decodeViewState(t, res.View); st.Tag != "reading" || st.Pages != 1 {
		t.Fatalf("more state = %+v", st)
	}

	// Tag and clear-tag actions are rejected outside the list view.
	for _, st := range []pageState{
		{Mode: "detail", LinkID: 1, DraftID: "d1"},
		{Mode: "save", DraftID: "d1"},
		{Mode: "review-save", DraftID: "d1", SaveURL: "https://example.com/x"},
	} {
		plain := withPageAction(uiRequest("en", 6), "tag", st)
		plain.Values = map[string]string{"tag": "reading"}
		if _, err := a.action(t.Context(), plain); err == nil {
			t.Fatalf("tag action accepted in mode %q", st.Mode)
		}
		prefixed := withPageAction(uiRequest("en", 6), tagActionPrefix+"reading", st)
		if _, err := a.action(t.Context(), prefixed); err == nil {
			t.Fatalf("prefixed tag action accepted in mode %q", st.Mode)
		}
		if _, err := a.action(t.Context(), withPageAction(uiRequest("en", 6), "clear-tag", st)); err == nil {
			t.Fatalf("clear-tag action accepted in mode %q", st.Mode)
		}
		if _, err := a.action(t.Context(), withPageAction(uiRequest("en", 6), detailActionPrefix+"1", st)); err == nil {
			t.Fatalf("prefixed detail action accepted in mode %q", st.Mode)
		}
	}
}

func TestListTagFilterDegradesSegmentedAndEmptyStates(t *testing.T) {
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: sampleTaggedLinks()}})
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			for _, st := range []pageState{{Mode: "list"}, {Mode: "list", Tag: "reading"}, {Mode: "list", Tag: "missing"}} {
				r := uiRequest(locale, version)
				v, err := a.page(t.Context(), r, st)
				if err != nil {
					t.Fatalf("%s v%d %+v: %v", locale, version, st, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %+v: CheckView: %v", locale, version, st, err)
				}
				if n := countViewComponents(v); n > 300 {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				if version < minSegmentedUIVersion {
					if findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
						t.Fatalf("%s v%d used segmented below UI version %d", locale, version, minSegmentedUIVersion)
					}
					btn := findViewComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil &&
							(c.Action.ID == "tag" || strings.HasPrefix(c.Action.ID, tagActionPrefix))
					})
					if btn == nil {
						t.Fatalf("%s v%d missing tag buttons: %+v", locale, version, v.Sections)
					}
				} else {
					seg := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
					if seg == nil || seg.Name != "tag" {
						t.Fatalf("%s v%d missing segmented tag filter", locale, version)
					}
					for _, ch := range seg.Choices {
						if len([]rune(ch.Title)) > 12 {
							t.Fatalf("%s v%d choice title over 12 runes: %q", locale, version, ch.Title)
						}
					}
				}
				if version < minEmptyUIVersion {
					if findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
						t.Fatalf("%s v%d used empty component below UI version %d", locale, version, minEmptyUIVersion)
					}
					if st.Tag == "missing" {
						if findViewComponent(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && strings.Contains(c.Text, tx.noTagBookmarks)
						}) == nil {
							t.Fatalf("%s v%d missing degraded empty text: %+v", locale, version, v.Sections[0].Items)
						}
					}
				} else if st.Tag == "missing" {
					if findViewComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentEmpty && c.Title == tx.noTagBookmarks
					}) == nil {
						t.Fatalf("%s v%d missing empty component: %+v", locale, version, v.Sections[0].Items)
					}
				}
				if st.Tag == "reading" {
					active := findViewComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentText && strings.Contains(c.Text, "reading")
					})
					if active == nil || !strings.Contains(active.Text, fmt.Sprintf("%d", 3)) {
						t.Fatalf("%s v%d active tag text missing: %+v", locale, version, v.Sections[1].Items)
					}
					if !strings.Contains(active.Text, map[string]string{"en": "on this page", "zh-Hans": "当前页", "ja": "このページ"}[locale]) {
						t.Fatalf("%s v%d active tag text lacks page scope: %q", locale, version, active.Text)
					}
				}
				if st.Tag == "missing" && !strings.Contains(tx.noTagBookmarks, map[string]string{"en": "on this page", "zh-Hans": "当前页", "ja": "このページ"}[locale]) {
					t.Fatalf("%s noTagBookmarks lacks page scope: %q", locale, tx.noTagBookmarks)
				}
			}
		}
	}
}

func TestListTagButtonsWorkWithoutActionValuesBelowUIVersion4(t *testing.T) {
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: sampleTaggedLinks()}})
	a := f.app()
	r := uiRequest("en", 1)
	v, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	btn := findViewComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "later" && c.Action != nil
	})
	if btn == nil || btn.Action.ID != tagActionPrefix+"later" {
		t.Fatalf("v1 tag button = %+v", btn)
	}
	if utf8.RuneCountInString(btn.Action.ID) > 128 {
		t.Fatalf("tag action ID too long: %d runes", utf8.RuneCountInString(btn.Action.ID))
	}
	// The hub drops Action.Values before UI version 4, leaving only the action id.
	click := withPageAction(uiRequest("en", 1), btn.Action.ID, pageState{})
	res, err := a.action(t.Context(), click)
	if err != nil || res.View == nil {
		t.Fatalf("v1 button action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(listRowKeys(res.View.Sections[0]), ","); keys != "link-1,link-3" {
		t.Fatalf("v1 button did not filter by tag: %s", keys)
	}
	if decodeViewState(t, res.View).Tag != "later" {
		t.Fatalf("v1 state = %+v", decodeViewState(t, res.View))
	}
	click = withPageAction(uiRequest("en", 1), tagActionPrefix+"reading", decodeViewState(t, res.View))
	res, err = a.action(t.Context(), click)
	if err != nil || len(listRowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("v1 switch tag: %v", err)
	}
	// The dedicated clear-tag action needs no values.
	clear := withPageAction(uiRequest("en", 1), "clear-tag", decodeViewState(t, res.View))
	res, err = a.action(t.Context(), clear)
	if err != nil || len(listRowKeys(res.View.Sections[0])) != 6 || decodeViewState(t, res.View).Tag != "" {
		t.Fatalf("v1 clear tag: %v", err)
	}
	for _, bad := range []string{"tag:", "tag:   ", "tag:\u202e"} {
		if _, err := a.action(t.Context(), withPageAction(uiRequest("en", 1), bad, pageState{})); err == nil {
			t.Fatalf("accepted invalid prefixed tag action %q", bad)
		}
	}
	// Old clients open a row by the prefixed detail action id without values.
	row := findViewComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentRow && c.Key == "link-2" && c.Action != nil
	})
	if row == nil || row.Action.ID != detailActionPrefix+"2" {
		t.Fatalf("v1 row action = %+v", row)
	}
	res, err = a.action(t.Context(), withPageAction(uiRequest("en", 1), row.Action.ID, pageState{}))
	if err != nil || res.View == nil {
		t.Fatalf("v1 detail action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if st := decodeViewState(t, res.View); st.Mode != "detail" || st.LinkID != 2 {
		t.Fatalf("v1 detail state = %+v", st)
	}

	// Modern UI keeps the segmented control with the plain action id.
	v6, err := a.page(t.Context(), uiRequest("en", 6), pageState{})
	if err != nil {
		t.Fatal(err)
	}
	seg := findViewComponent(v6, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Action == nil || seg.Action.ID != "tag" {
		t.Fatalf("v6 segmented action = %+v", seg)
	}
	row6 := findViewComponent(v6, func(c wire.Component) bool {
		return c.Type == wire.ComponentRow && c.Key == "link-2"
	})
	if row6 == nil || row6.Action.ID != "detail" || row6.Action.Values["id"] != "2" {
		t.Fatalf("v6 row action = %+v", row6)
	}
}

func TestListLongTagNamesFallBackToButtonsAndSkipOversized(t *testing.T) {
	longTag := strings.Repeat("长", maxTagRunes+1)
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: []link{
		tagTestLink(1, "Long", tagsObjects("programming_lang", "programming_note", longTag)),
		tagTestLink(2, "Doc", tagsObjects("documentation")),
		tagTestLink(3, "Secret", tagsObjects("secret-"+testKey, "documentation")),
	}}})
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{2, 3, 4, 6} {
			v, err := a.page(t.Context(), uiRequest(locale, version), pageState{Mode: "list"})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
				t.Fatalf("%s v%d used segmented with tag names over 12 characters", locale, version)
			}
			btn := findViewComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Title == "programming_lang" && c.Action != nil
			})
			if btn == nil || btn.Action.ID != tagActionPrefix+"programming_lang" {
				t.Fatalf("%s v%d long tag button = %+v", locale, version, btn)
			}
			raw, _ := json.Marshal(v)
			for _, leak := range []string{testKey, "secret-" + testKey, base64.StdEncoding.EncodeToString([]byte("secret-" + testKey))} {
				if strings.Contains(string(raw), leak) {
					t.Fatalf("%s v%d view leaked %q: %s", locale, version, leak, raw)
				}
			}
			if findViewComponent(v, func(c wire.Component) bool {
				return c.Action != nil && strings.Contains(c.Action.ID, "secret")
			}) != nil {
				t.Fatalf("%s v%d secret tag reached controls", locale, version)
			}
		}
	}
	for _, req := range []*ext.UIRequest{
		withPageAction(uiRequest("en", 6), tagActionPrefix+"documentation", pageState{Mode: "list"}),
		func() *ext.UIRequest {
			r := withPageAction(uiRequest("en", 6), "tag", pageState{Mode: "list"})
			r.Values = map[string]string{"tag": "documentation"}
			return r
		}(),
	} {
		res, err := a.action(t.Context(), req)
		if err != nil || res.View == nil {
			t.Fatalf("long tag action %s: %v", req.Action, err)
		}
		if keys := strings.Join(listRowKeys(res.View.Sections[0]), ","); keys != "link-2,link-3" {
			t.Fatalf("long tag action %s rows = %s", req.Action, keys)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatal(err)
		}
	}
}

func TestListTagFilterSentinelAndCaseVariants(t *testing.T) {
	realTag := strings.TrimSpace(tagAllValue)
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: []link{
		tagTestLink(1, "Real", tagsObjects(realTag)),
		tagTestLink(2, "Reading upper", tagsObjects("Reading", "later")),
		tagTestLink(3, "Reading lower", tagsObjects("reading", "later")),
	}}})
	a := f.app()
	for _, version := range []int{1, 2, 6} {
		v, err := a.page(t.Context(), uiRequest("en", version), pageState{Mode: "list", Tag: realTag})
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if keys := strings.Join(listRowKeys(v.Sections[0]), ","); keys != "link-1" {
			t.Fatalf("v%d active real tag filtered rows = %s", version, keys)
		}
		if version >= minSegmentedUIVersion {
			seg := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if seg == nil || seg.Value != realTag || seg.Choices[0].Value != tagAllValue {
				t.Fatalf("v%d segmented sentinel collision: %+v", version, seg)
			}
			found := false
			for _, ch := range seg.Choices[1:] {
				if ch.Value == realTag {
					found = true
				}
			}
			if !found {
				t.Fatalf("v%d active tag choice missing: %+v", version, seg.Choices)
			}
		}
	}
	act := withPageAction(uiRequest("en", 6), "tag", pageState{})
	act.Values = map[string]string{"tag": realTag}
	res, err := a.action(t.Context(), act)
	if err != nil || decodeViewState(t, res.View).Tag != realTag {
		t.Fatalf("sentinel action: %v", err)
	}
	clear := withPageAction(uiRequest("en", 6), "clear-tag", pageState{Mode: "list", Tag: realTag})
	res, err = a.action(t.Context(), clear)
	if err != nil || decodeViewState(t, res.View).Tag != "" || len(listRowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("clear after sentinel tag: %v", err)
	}

	// Case variants collapse into one segmented choice and keep the active spelling.
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "list", Tag: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	seg := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "reading" {
		t.Fatalf("segmented active value = %+v", seg)
	}
	seen := 0
	for _, ch := range seg.Choices {
		if foldKey(ch.Value) == foldKey("reading") {
			seen++
			if ch.Value != "reading" {
				t.Fatalf("choice value = %q, want the active spelling", ch.Value)
			}
		}
	}
	if seen != 1 {
		t.Fatalf("case variants duplicated in segmented choices: %+v", seg.Choices)
	}
}

func TestListTagFilterControlsStayWithinComponentBudget(t *testing.T) {
	links := make([]link, 0, maxViewLinks)
	for i := 1; i <= maxViewLinks; i++ {
		links = append(links, tagTestLink(int64(i), fmt.Sprintf("Bookmark %d", i), tagsObjects("reading", "later", "news", "work", "ideas")))
	}
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: links}})
	a := f.app()
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		for _, st := range []pageState{{Mode: "list"}, {Mode: "list", Tag: "reading"}} {
			v, err := a.page(t.Context(), uiRequest("en", version), st)
			if err != nil {
				t.Fatalf("v%d: %v", version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("v%d: %v", version, err)
			}
			if n := countViewComponents(v); n > 300 {
				t.Fatalf("v%d %+v: %d components", version, st, n)
			}
			if len(v.Sections) != 2 {
				t.Fatalf("v%d %+v: sections = %d", version, st, len(v.Sections))
			}
		}
	}
}

func TestListWithoutTagsHidesTagSection(t *testing.T) {
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: []link{tagTestLink(1, "Plain", nil)}}})
	v, err := f.app().page(t.Context(), uiRequest("en", 6), pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 1 {
		t.Fatalf("untagged list should not show a tag section: %d sections", len(v.Sections))
	}
}

func TestReadStateRejectsInvalidTagState(t *testing.T) {
	ok := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "list", Tag: "reading"})}}
	st, err := readState(ok)
	if err != nil || st.Tag != "reading" {
		t.Fatalf("valid tag state: %+v %v", st, err)
	}
	detail := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "detail", LinkID: 1, DraftID: "d1", Tag: "reading", ShowMarkdown: true})}}
	st, err = readState(detail)
	if err != nil || !st.ShowMarkdown || st.Tag != "reading" {
		t.Fatalf("valid detail state: %+v %v", st, err)
	}
	for _, tag := range []string{
		" reading ",
		strings.Repeat("t", maxTagRunes+1),
		"rea\u202eding",
		"read\x00ing",
		"   ",
		tagAllValue,
	} {
		bad := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "list", Tag: tag})}}
		if _, err := readState(bad); err == nil {
			t.Fatalf("readState accepted invalid tag %q", tag)
		}
	}
}

func TestEncodeStateDegradesOversizedStateAndGatesMore(t *testing.T) {
	huge := strings.Repeat("x", 20000)

	raw := encodeState(pageState{Mode: "list", Query: huge, Tag: strings.Repeat("t", maxTagRunes), ShowMarkdown: true, Pages: 2, CollectionID: 5})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded state is %d bytes", len(raw))
	}
	var list pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&list); err != nil {
		t.Fatal(err)
	}
	if list.Query != "" || list.Tag != "" || list.ShowMarkdown || list.Pages != 0 {
		t.Fatalf("degraded list state leaked filters: %+v", list)
	}
	if list.Mode != "list" {
		t.Fatalf("degraded list state mode = %q", list.Mode)
	}
	check := &wire.View{State: raw, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: "ok"}}}}}
	if err := wire.CheckView(check); err != nil {
		t.Fatal(err)
	}

	raw = encodeState(pageState{Mode: "detail", LinkID: 101, DraftID: "draft-1", Tag: "reading", Query: huge, ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded detail state is %d bytes", len(raw))
	}
	var detail pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&detail); err != nil {
		t.Fatal(err)
	}
	if detail.Mode != "detail" || detail.LinkID != 101 || detail.DraftID != "draft-1" || detail.Tag != "" || detail.Query != "" || detail.ShowMarkdown {
		t.Fatalf("degraded detail state = %+v", detail)
	}

	raw = encodeState(pageState{Mode: "detail", LinkID: 101, DraftID: huge})
	if len(raw) > wire.StateMost {
		t.Fatalf("fallback state is %d bytes", len(raw))
	}
	var fallback pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&fallback); err != nil {
		t.Fatal(err)
	}
	if fallback.Mode != "list" || fallback.LinkID != 0 || fallback.DraftID != "" || fallback.Tag != "" {
		t.Fatalf("fallback state = %+v", fallback)
	}

	normal := pageState{Mode: "list", Tag: "reading", Pages: 1}
	if got := encodeState(normal); got != ext.EncodeState(normal) {
		t.Fatalf("normal state changed: %q", got)
	}

	// More is offered only when the complete pagination state fits.
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{
		"": {links: sampleTaggedLinks(), next: 50},
	})
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More == nil {
		t.Fatal("expected More when the full state fits")
	}
	oversized, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "list", Query: huge})
	if err != nil {
		t.Fatal(err)
	}
	if len(oversized.State) > wire.StateMost {
		t.Fatalf("oversized view state is %d bytes", len(oversized.State))
	}
	if oversized.Sections[0].More != nil {
		t.Fatal("More must be hidden when the complete pagination state does not fit")
	}
	if err := wire.CheckView(oversized); err != nil {
		t.Fatal(err)
	}
}

func TestPageRedactionHidesSecretsFromViews(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	leaky := tagTestLink(1, "Title "+testKey, tagsObjects("secret-"+testKey, "reading"))
	leaky.Description = "Description Authorization: Bearer headersecret"
	leaky.Note = "Line one " + testKey + "\nLine two https://user:secretpass@example.com/a"
	leaky.Collection = &collection{ID: 5, Name: "Col " + testKey}
	leaky.URL = "https://example.com/a?key=" + testKey
	unsafe := tagTestLink(2, "Unsafe", tagsObjects("reading"))
	unsafe.URL = "https://user:pass@example.com/private"
	safe := tagTestLink(3, "Safe", tagsObjects("reading"))
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: []link{leaky, unsafe, safe}}})
	f.collections = []collection{{ID: 5, Name: "Col " + testKey}}
	f.setHighlights(1, []highlight{
		{ID: 1, LinkID: 1, Text: "Quote " + testKey + "\nSecond line", Note: "Highlight note Authorization: Bearer notesecret"},
		{ID: 2, LinkID: 1, Text: "Safe quote"},
	})
	a := f.app()
	for _, version := range []int{1, 3, 6} {
		r := uiRequest("en", version)
		v, err := a.page(t.Context(), r, pageState{Mode: "list"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(v)
		for _, leak := range []string{testKey, "secretpass", "headersecret", "proxypass", "proxyuser", "secret-" + testKey, base64.StdEncoding.EncodeToString([]byte("secret-" + testKey))} {
			if strings.Contains(string(raw), leak) {
				t.Fatalf("v%d list view leaked %q: %s", version, leak, raw)
			}
		}
		if strings.Contains(string(raw), "user:pass") {
			t.Fatalf("v%d list view leaked URL credentials: %s", version, raw)
		}

		detail, err := a.page(t.Context(), r, pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(detail); err != nil {
			t.Fatal(err)
		}
		rawDetail, _ := json.Marshal(detail)
		for _, leak := range []string{testKey, "secretpass", "headersecret", "notesecret", "proxypass", "proxyuser", "secret-" + testKey} {
			if strings.Contains(string(rawDetail), leak) {
				t.Fatalf("v%d detail view leaked %q: %s", version, leak, rawDetail)
			}
		}
		if findViewComponent(detail, func(c wire.Component) bool { return c.Type == wire.ComponentLink }) != nil {
			t.Fatalf("v%d credential URL produced a link component: %s", version, rawDetail)
		}
		md := markdownSection(detail)
		if md == nil || len(md.Items) == 0 {
			t.Fatalf("v%d markdown section missing", version)
		}
		text := md.Items[0].Text
		for _, leak := range []string{testKey, "secretpass", "headersecret", "notesecret"} {
			if strings.Contains(text, leak) {
				t.Fatalf("v%d markdown leaked %q: %s", version, leak, text)
			}
		}
		if !strings.Contains(text, "Note: Line one [REDACTED]\nLine two") || !strings.Contains(text, "> Quote [REDACTED]\n> Second line") {
			t.Fatalf("v%d markdown did not preserve newlines around redaction: %q", version, text)
		}

		// Safe bookmarks still show their link and subtitle.
		safeDetail, err := a.page(t.Context(), r, pageState{Mode: "detail", LinkID: 3, DraftID: "d3"})
		if err != nil {
			t.Fatal(err)
		}
		link := findViewComponent(safeDetail, func(c wire.Component) bool { return c.Type == wire.ComponentLink })
		if link == nil || link.URL != "https://example.com/3" {
			t.Fatalf("v%d safe link missing: %+v", version, link)
		}
		unsafeDetail, err := a.page(t.Context(), r, pageState{Mode: "detail", LinkID: 2, DraftID: "d2"})
		if err != nil {
			t.Fatal(err)
		}
		if findViewComponent(unsafeDetail, func(c wire.Component) bool { return c.Type == wire.ComponentLink }) != nil {
			t.Fatalf("v%d unsafe link component emitted", version)
		}
	}

	// A crafted secret-bearing tag state is cleared instead of echoed.
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "list", Tag: "secret-" + testKey})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), testKey) {
		t.Fatalf("crafted secret tag state leaked: %s", raw)
	}
}

func TestPageConcurrentRenderAndActions(t *testing.T) {
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: sampleTaggedLinks()}})
	f.setHighlights(1, []highlight{{ID: 1, LinkID: 1, Text: "Quote", Note: "Note"}})
	a := f.app()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := range 15 {
				r := uiRequest([]string{"en", "zh-Hans", "ja"}[i%3], 1+((i+j)%6))
				switch (i + j) % 3 {
				case 0:
					if _, err := a.page(ctx, r, pageState{Mode: "list", Tag: "reading"}); err != nil {
						errs <- err
						return
					}
				case 1:
					act := withPageAction(r, "tag", pageState{Mode: "list"})
					act.Values = map[string]string{"tag": "later"}
					if res, err := a.action(ctx, act); err != nil || res.View == nil {
						errs <- fmt.Errorf("action: %v", err)
						return
					}
				case 2:
					if _, err := a.page(ctx, r, pageState{Mode: "detail", LinkID: 1, DraftID: "d1", ShowMarkdown: true}); err != nil {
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

func rangeTestLinks(start, n int, tag string) []link {
	links := make([]link, 0, n)
	for i := 0; i < n; i++ {
		var tags json.RawMessage
		if tag != "" {
			tags = tagsObjects(tag)
		}
		links = append(links, tagTestLink(int64(start+i), fmt.Sprintf("Bookmark %d", start+i), tags))
	}
	return links
}

func TestSparseTagFilterDisclosesTruncationAtLoadedCap(t *testing.T) {
	first := rangeTestLinks(1, 125, "other")
	second := rangeTestLinks(126, 125, "other")
	first[0].Tags = tagsObjects("reading", "other")
	second[0].Tags = tagsObjects("reading", "other")
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{
		"":    {links: first, next: 125},
		"125": {links: second, next: 250},
	})
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "list", Pages: 1, Tag: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if rows := listRowKeys(v.Sections[0]); len(rows) != 2 {
		t.Fatalf("sparse rows = %d: %v", len(rows), rows)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More must be hidden once the loaded row cap is reached")
	}
	if v.Sections[0].Footer == "" || !strings.Contains(v.Sections[0].Footer, "2") {
		t.Fatalf("loaded-cap truncation footer missing: %q", v.Sections[0].Footer)
	}
}

func TestSparseTagFilterDisclosesZeroMatchTruncationAtPageCap(t *testing.T) {
	pages := map[string]tagPageFixture{}
	for i := 0; i < maxSearchPages; i++ {
		start := i*50 + 1
		next := int64((i + 1) * 50)
		key := ""
		if i > 0 {
			key = fmt.Sprintf("%d", i*50)
		}
		pages[key] = tagPageFixture{links: rangeTestLinks(start, 50, "other"), next: next}
	}
	f := newTaggedLinkwarden(t, pages)
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "list", Pages: maxSearchPages - 1, Tag: "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(listRowKeys(v.Sections[0])) != 0 {
		t.Fatal("expected zero matching rows")
	}
	if v.Sections[0].More != nil {
		t.Fatal("More must be hidden at the page cap")
	}
	if v.Sections[0].Footer == "" || !strings.Contains(v.Sections[0].Footer, textsFor("en").listFiltered) {
		t.Fatalf("zero-match page-cap footer missing: %q", v.Sections[0].Footer)
	}
	empty := findViewComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentEmpty && c.Title == textsFor("en").noTagBookmarks
	})
	if empty == nil {
		t.Fatalf("zero-match empty state missing: %+v", v.Sections[0].Items)
	}
}

func TestSparseTagFilterZeroMatchWithMoreOfferedDisclosesUnscannedPages(t *testing.T) {
	f := newTaggedLinkwarden(t, map[string]tagPageFixture{
		"": {links: rangeTestLinks(1, 50, "other"), next: 50},
	})
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "list", Pages: 0, Tag: "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(listRowKeys(v.Sections[0])) != 0 {
		t.Fatal("expected zero matching rows")
	}
	if v.Sections[0].More == nil {
		t.Fatal("More should stay available while pages remain")
	}
	if v.Sections[0].Footer == "" || !strings.Contains(v.Sections[0].Footer, textsFor("en").listFiltered) {
		t.Fatalf("zero-match unscanned-pages footer missing: %q", v.Sections[0].Footer)
	}
}

func TestReviewSaveRejectsStateOverflowInsteadOfDroppingURL(t *testing.T) {
	overflowURL := "https://example.com/?q=" + strings.Repeat(`"`, 8165)
	u, err := validHTTPURL(overflowURL)
	if err != nil {
		t.Fatal(err)
	}
	overflowState := pageState{Mode: "review-save", DraftID: "d1", SaveURL: u}
	if len(ext.EncodeState(overflowState)) <= wire.StateMost {
		t.Fatal("test URL did not overflow the page state limit")
	}
	if got := encodeState(overflowState); got != "" {
		t.Fatalf("encodeState dropped the URL but returned a state: %q", got)
	}
	if _, err := encodeReviewSaveState(overflowState); err == nil {
		t.Fatal("expected an explicit error for an oversized review-save state")
	}

	f := newTaggedLinkwarden(t, map[string]tagPageFixture{"": {links: sampleTaggedLinks()}})
	a := f.app()
	act := withPageAction(uiRequest("en", 6), "review-save", pageState{Mode: "save", DraftID: "d1"})
	act.Values = map[string]string{"url": overflowURL}
	if res, err := a.action(t.Context(), act); err == nil || res != nil {
		t.Fatalf("review-save overflow accepted: %+v %v", res, err)
	}
	raw := ext.EncodeState(overflowState)
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: raw}}); err == nil {
		t.Fatal("render accepted an unsaveable review-save state")
	}

	normal := "https://example.com/search?q=" + strings.Repeat("a", 2500)
	act = withPageAction(uiRequest("en", 6), "review-save", pageState{Mode: "save", DraftID: "d1"})
	act.Values = map[string]string{"url": normal}
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("normal review-save failed: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st := decodeViewState(t, res.View)
	if st.Mode != "review-save" || st.SaveURL == "" || st.DraftID != "d1" {
		t.Fatalf("normal review state lost identity or URL: %+v", st)
	}
}
