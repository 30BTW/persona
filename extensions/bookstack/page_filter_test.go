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
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageViewFixture struct {
	srv       *httptest.Server
	mu        sync.Mutex
	paths     []string
	pages     []page
	plaintext map[int64]string
}

func newPageViewFixture(t *testing.T, pages []page) *pageViewFixture {
	f := &pageViewFixture{pages: pages, plaintext: map[int64]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		all := append([]page(nil), f.pages...)
		plain := map[int64]string{}
		for k, v := range f.plaintext {
			plain[k] = v
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/pages" {
			bookFilter := r.URL.Query().Get("filter[book_id]")
			count, _ := strconv.Atoi(r.URL.Query().Get("count"))
			if count <= 0 {
				count = 50
			}
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			var filtered []page
			for _, item := range all {
				if bookFilter != "" && strconv.FormatInt(item.BookID, 10) != bookFilter {
					continue
				}
				filtered = append(filtered, item)
			}
			if offset > len(filtered) {
				offset = len(filtered)
			}
			end := min(offset+count, len(filtered))
			_ = json.NewEncoder(w).Encode(listPage[page]{Data: filtered[offset:end], Total: len(filtered)})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/pages/") {
			rest := strings.TrimPrefix(r.URL.Path, "/api/pages/")
			if strings.HasSuffix(rest, "/export/plaintext") {
				id, _ := strconv.ParseInt(strings.TrimSuffix(rest, "/export/plaintext"), 10, 64)
				if text, ok := plain[id]; ok {
					_, _ = w.Write([]byte(text))
					return
				}
				w.WriteHeader(http.StatusNotFound)
				return
			}
			id, _ := strconv.ParseInt(rest, 10, 64)
			for _, item := range all {
				if item.ID == id {
					_ = json.NewEncoder(w).Encode(item)
					return
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *pageViewFixture) app() *app {
	return &app{client: newClient(f.srv.URL, testTokenID, testTokenSecret), receipts: newWriteStore("")}
}

func testUIRequest(locale string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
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

func viewItemCount(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

func pageRowKeys(section wire.Section) []string {
	var keys []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow {
			keys = append(keys, item.Key)
		}
	}
	return keys
}

func decodeViewState(t *testing.T, v *wire.View) pageState {
	t.Helper()
	var st pageState
	if err := json.Unmarshal([]byte(v.State), &st); err != nil {
		t.Fatalf("decode view state %q: %v", v.State, err)
	}
	return st
}

func sampleFilterPages() []page {
	return []page{
		{ID: 1, BookID: 7, Name: "Published one", UpdatedAt: "2026-11-10T10:00:00Z", Markdown: "# One\n\nBody one"},
		{ID: 2, BookID: 7, Name: "Draft two", UpdatedAt: "2026-11-11T10:00:00Z", Draft: true, Markdown: "# Two\n\nBody two"},
		{ID: 3, BookID: 7, Name: "Published three", UpdatedAt: "2026-11-12T10:00:00Z", Markdown: "# Three\n\nBody three"},
		{ID: 4, BookID: 7, Name: "Draft four", UpdatedAt: "2026-11-13T10:00:00Z", Draft: true, Markdown: "# Four\n\nBody four"},
		{ID: 5, BookID: 7, Name: "Published five", UpdatedAt: "2026-11-14T10:00:00Z", Markdown: "# Five\n\nBody five"},
	}
}

func TestPageStatusFilterFlowAndDetailReturn(t *testing.T) {
	f := newPageViewFixture(t, sampleFilterPages())
	a := f.app()
	r := testUIRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{Mode: "pages", BookID: 7, BookName: "Reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 3 {
		t.Fatalf("sections = %d, want list, filter and actions", len(v.Sections))
	}
	if keys := strings.Join(pageRowKeys(v.Sections[0]), ","); keys != "page-1,page-2,page-3,page-4,page-5" {
		t.Fatalf("initial rows = %s", keys)
	}
	seg := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Name != "status" || seg.Action == nil || seg.Action.ID != "page-filter" || seg.Value != pageFilterAllValue {
		t.Fatalf("segmented filter = %+v", seg)
	}
	if len(seg.Choices) != 3 || seg.Choices[0].Title != "All" || seg.Choices[1].Title != "Published" || seg.Choices[2].Title != "Draft" {
		t.Fatalf("filter choices = %+v", seg.Choices)
	}
	for _, ch := range seg.Choices {
		if utf8.RuneCountInString(ch.Title) > 12 {
			t.Fatalf("choice title over 12 runes: %q", ch.Title)
		}
	}
	active := findViewComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "on this page")
	})
	if active == nil || !strings.Contains(active.Text, "All") || !strings.Contains(active.Text, "5 pages on this page") {
		t.Fatalf("active filter text missing: %+v", v.Sections[1].Items)
	}
	if findViewComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-page-filter" }) != nil {
		t.Fatal("clear filter button shown without an active filter")
	}

	// Selecting Published filters the loaded page list, updates the active text and state, and exposes clear.
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "page-filter", State: v.State, Values: map[string]string{"status": "published"},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("published filter: %v %+v", err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(pageRowKeys(res.View.Sections[0]), ","); keys != "page-1,page-3,page-5" {
		t.Fatalf("published rows = %s", keys)
	}
	if res.View.Sections[0].Title != "3 pages" {
		t.Fatalf("published count title = %q", res.View.Sections[0].Title)
	}
	active = findViewComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Published")
	})
	if active == nil || !strings.Contains(active.Text, "3 pages on this page") {
		t.Fatalf("published active text missing: %+v", res.View.Sections[1].Items)
	}
	clear := findViewComponent(res.View, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-page-filter" })
	if clear == nil || clear.Type != wire.ComponentButton || clear.Title != "Clear filter" {
		t.Fatalf("clear filter button = %+v", clear)
	}
	st := decodeViewState(t, res.View)
	if st.PageFilter != "published" || st.Mode != "pages" || st.BookID != 7 {
		t.Fatalf("state after published = %+v", st)
	}
	seg = findViewComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "published" {
		t.Fatalf("segmented active value = %+v", seg)
	}

	// Draft filter.
	res, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "page-filter", State: res.View.State, Values: map[string]string{"status": "draft"},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("draft filter: %v", err)
	}
	if keys := strings.Join(pageRowKeys(res.View.Sections[0]), ","); keys != "page-2,page-4" {
		t.Fatalf("draft rows = %s", keys)
	}
	if res.View.Sections[0].Title != "2 pages" {
		t.Fatalf("draft count title = %q", res.View.Sections[0].Title)
	}
	if st := decodeViewState(t, res.View); st.PageFilter != "draft" {
		t.Fatalf("draft state = %+v", st)
	}

	// Dedicated clear action restores all pages and keeps the book context.
	res, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "clear-page-filter", State: res.View.State,
	}})
	if err != nil || res.View == nil {
		t.Fatalf("clear filter: %v", err)
	}
	if keys := strings.Join(pageRowKeys(res.View.Sections[0]), ","); keys != "page-1,page-2,page-3,page-4,page-5" {
		t.Fatalf("rows after clear = %s", keys)
	}
	if st := decodeViewState(t, res.View); st.PageFilter != "" || st.Mode != "pages" || st.BookID != 7 {
		t.Fatalf("state after clear = %+v", st)
	}
	if findViewComponent(res.View, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-page-filter" }) != nil {
		t.Fatal("clear button remained after clearing")
	}

	// Invalid status value and invalid modes are rejected.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "page-filter", State: v.State, Values: map[string]string{"status": "bogus"},
	}}); err == nil {
		t.Fatal("invalid status accepted")
	}
	for _, mode := range []pageState{
		{Mode: "detail", PageID: 1},
		{Mode: "search", Search: "body", SearchPage: 1},
		{Mode: ""},
	} {
		for _, action := range []string{"page-filter", "page-filter:published", "clear-page-filter"} {
			req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: action, State: ext.EncodeState(mode)}}
			if _, err := a.action(t.Context(), req); err == nil {
				t.Fatalf("%s accepted in mode %q", action, mode.Mode)
			}
		}
	}

	// Open a page from a filtered list, toggle Markdown, and go back: the filter survives.
	filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "page-filter", State: v.State, Values: map[string]string{"status": "published"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", State: filtered.View.State, Values: map[string]string{"id": "3"},
	}})
	if err != nil || detail.View == nil {
		t.Fatalf("detail from filtered list: %v", err)
	}
	if err := wire.CheckView(detail.View); err != nil {
		t.Fatal(err)
	}
	dst := decodeViewState(t, detail.View)
	if dst.Mode != "detail" || dst.PageID != 3 || dst.PageFilter != "published" || dst.ShowMarkdown {
		t.Fatalf("detail state = %+v", dst)
	}
	toggled, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: detail.View.State,
	}})
	if err != nil || toggled.View == nil {
		t.Fatalf("markdown toggle: %v", err)
	}
	tst := decodeViewState(t, toggled.View)
	if !tst.ShowMarkdown || tst.PageFilter != "published" || tst.PageID != 3 {
		t.Fatalf("toggled detail state = %+v", tst)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "back", State: toggled.View.State,
	}})
	if err != nil || back.View == nil {
		t.Fatalf("back from detail: %v", err)
	}
	if err := wire.CheckView(back.View); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(pageRowKeys(back.View.Sections[0]), ","); keys != "page-1,page-3,page-5" {
		t.Fatalf("back rows = %s", keys)
	}
	bst := decodeViewState(t, back.View)
	if bst.Mode != "pages" || bst.PageFilter != "published" || bst.ShowMarkdown {
		t.Fatalf("back state = %+v", bst)
	}
}

func TestPageStatusFilterOldUIButtonsAndSegmentedCompatibility(t *testing.T) {
	f := newPageViewFixture(t, sampleFilterPages())
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		phrase := map[string]string{"en": "on this page", "zh-Hans": "当前页", "ja": "このページ"}[locale]
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			v, err := a.page(t.Context(), testUIRequest(locale, version), pageState{Mode: "pages", BookID: 7, BookName: "Reading"})
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			if viewItemCount(v) > 300 {
				t.Fatalf("%s v%d: %d components", locale, version, viewItemCount(v))
			}
			seg := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			active := findViewComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentText && strings.Contains(c.Text, phrase)
			})
			if active == nil {
				t.Fatalf("%s v%d: active filter text missing %q: %+v", locale, version, phrase, v.Sections[1].Items)
			}
			if version < minSegmentedUIVersion {
				if seg != nil {
					t.Fatalf("%s v%d: segmented used below version %d", locale, version, minSegmentedUIVersion)
				}
				for _, suffix := range []string{"all", "published", "draft"} {
					btn := findViewComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == pageFilterActionPrefix+suffix
					})
					if btn == nil {
						t.Fatalf("%s v%d: missing button %q", locale, version, suffix)
					}
					if utf8.RuneCountInString(btn.Action.ID) > 128 {
						t.Fatalf("%s v%d: action ID too long %q", locale, version, btn.Action.ID)
					}
				}
			} else if seg == nil || seg.Name != "status" {
				t.Fatalf("%s v%d: segmented missing", locale, version)
			}
		}
	}

	// UIVersion 1: action IDs carry the filter even when the client drops Action.Values.
	v1, err := a.page(t.Context(), testUIRequest("en", 1), pageState{Mode: "pages", BookID: 7, BookName: "Reading"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 1, Action: pageFilterActionPrefix + "draft", State: v1.State,
	}})
	if err != nil || res.View == nil {
		t.Fatalf("v1 draft button: %v", err)
	}
	if keys := strings.Join(pageRowKeys(res.View.Sections[0]), ","); keys != "page-2,page-4" {
		t.Fatalf("v1 draft rows = %s", keys)
	}
	if st := decodeViewState(t, res.View); st.PageFilter != "draft" {
		t.Fatalf("v1 state = %+v", st)
	}
	res, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 1, Action: "clear-page-filter", State: res.View.State,
	}})
	if err != nil || res.View == nil {
		t.Fatalf("v1 clear: %v", err)
	}
	if len(pageRowKeys(res.View.Sections[0])) != 5 || decodeViewState(t, res.View).PageFilter != "" {
		t.Fatalf("v1 clear did not restore all rows: %+v", decodeViewState(t, res.View))
	}
	// The all button on old clients restores all pages too.
	res, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 1, Action: pageFilterActionPrefix + "all", State: ext.EncodeState(pageState{Mode: "pages", BookID: 7, BookName: "Reading", PageFilter: "draft"}),
	}})
	if err != nil || res.View == nil || decodeViewState(t, res.View).PageFilter != "" {
		t.Fatalf("v1 all button: %v", err)
	}

	// UIVersion 2-3 segmented component sends its own value even though Action.Values are dropped.
	for _, version := range []int{2, 3} {
		v, err := a.page(t.Context(), testUIRequest("en", version), pageState{Mode: "pages", BookID: 7, BookName: "Reading"})
		if err != nil {
			t.Fatal(err)
		}
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "page-filter", State: v.State, Values: map[string]string{"status": "published"},
		}})
		if err != nil || res.View == nil || len(pageRowKeys(res.View.Sections[0])) != 3 {
			t.Fatalf("v%d segmented filter: %v", version, err)
		}
	}

	// Long segmented titles fall back to colon-suffixed buttons.
	longTexts := *textsFor("en")
	longTexts.allPages = strings.Repeat("A", 13)
	sec := pageFilterSection(testUIRequest("en", 6), &longTexts, "", 5)
	view := &wire.View{Sections: []wire.Section{sec}}
	if err := wire.CheckView(view); err != nil {
		t.Fatal(err)
	}
	if findViewComponent(view, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
		t.Fatal("segmented used with a title over 12 characters")
	}
	btn := findViewComponent(view, func(c wire.Component) bool {
		return c.Action != nil && c.Action.ID == pageFilterActionPrefix+"published"
	})
	if btn == nil {
		t.Fatal("fallback buttons missing for long title")
	}
}

func TestPageFilterPreservedThroughEditAndCreateBack(t *testing.T) {
	f := newPageViewFixture(t, sampleFilterPages())
	a := f.app()
	r := testUIRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{Mode: "pages", BookID: 7, BookName: "Reading", Offset: 50, PageFilter: "published"})
	if err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(pageRowKeys(v.Sections[0]), ","); keys != "page-1,page-3,page-5" {
		t.Fatalf("filtered rows = %s", keys)
	}
	createBtn := findViewComponent(v, func(c wire.Component) bool {
		return c.Action != nil && c.Action.ID == "create" && c.Action.Push != nil
	})
	if createBtn == nil {
		t.Fatal("create push button missing")
	}
	var createState pageState
	if err := json.Unmarshal([]byte(createBtn.Action.Push.State), &createState); err != nil {
		t.Fatal(err)
	}
	if createState.Mode != "create" || createState.PageFilter != "published" || createState.Offset != 50 {
		t.Fatalf("create push state = %+v", createState)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "back", State: createBtn.Action.Push.State,
	}})
	if err != nil || back.View == nil {
		t.Fatalf("back from create: %v", err)
	}
	if keys := strings.Join(pageRowKeys(back.View.Sections[0]), ","); keys != "page-1,page-3,page-5" {
		t.Fatalf("rows after create back = %s", keys)
	}
	if st := decodeViewState(t, back.View); st.PageFilter != "published" || st.Offset != 50 {
		t.Fatalf("state after create back = %+v", st)
	}
	created, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "create", State: v.State,
	}})
	if err != nil || created.View == nil {
		t.Fatalf("direct create action: %v", err)
	}
	if st := decodeViewState(t, created.View); st.Mode != "create" || st.PageFilter != "published" || st.Offset != 50 {
		t.Fatalf("direct create state = %+v", st)
	}

	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", State: v.State, Values: map[string]string{"id": "3"},
	}})
	if err != nil || detail.View == nil {
		t.Fatalf("detail from filtered offset list: %v", err)
	}
	editBtn := findViewComponent(detail.View, func(c wire.Component) bool {
		return c.Action != nil && c.Action.ID == "edit" && c.Action.Push != nil
	})
	if editBtn == nil {
		t.Fatalf("edit push button missing: %+v", detail.View.Sections)
	}
	var editState pageState
	if err := json.Unmarshal([]byte(editBtn.Action.Push.State), &editState); err != nil {
		t.Fatal(err)
	}
	if editState.Mode != "edit" || editState.PageFilter != "published" || editState.Offset != 50 || editState.PageID != 3 {
		t.Fatalf("edit push state = %+v", editState)
	}
	editBack, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "back", State: editBtn.Action.Push.State,
	}})
	if err != nil || editBack.View == nil {
		t.Fatalf("back from edit: %v", err)
	}
	if keys := strings.Join(pageRowKeys(editBack.View.Sections[0]), ","); keys != "page-1,page-3,page-5" {
		t.Fatalf("rows after edit back = %s", keys)
	}
	if st := decodeViewState(t, editBack.View); st.PageFilter != "published" || st.Offset != 50 {
		t.Fatalf("state after edit back = %+v", st)
	}
}

func TestPageFilterEmptyStateAndComponentBudget(t *testing.T) {
	onlyPublished := []page{
		{ID: 1, BookID: 7, Name: "Only published", UpdatedAt: "2026-11-10T10:00:00Z"},
	}
	f := newPageViewFixture(t, onlyPublished)
	a := f.app()
	for _, version := range []int{1, 3, 6} {
		v, err := a.page(t.Context(), testUIRequest("en", version), pageState{Mode: "pages", BookID: 7, BookName: "Reading", PageFilter: "draft"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		empty := v.Sections[0].Items[0]
		if version >= minEmptyUIVersion {
			if empty.Type != wire.ComponentEmpty || empty.Title != "No pages match this filter on this page." {
				t.Fatalf("v%d empty component = %+v", version, empty)
			}
		} else if empty.Type != wire.ComponentText || empty.Style != wire.TextStyleSecondary || !strings.Contains(empty.Text, "No pages match this filter on this page.") {
			t.Fatalf("v%d degraded empty = %+v", version, empty)
		}
		if findViewComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-page-filter" }) == nil {
			t.Fatalf("v%d clear button missing on empty filtered list", version)
		}
	}

	var many []page
	for i := 1; i <= 250; i++ {
		many = append(many, page{ID: int64(i), BookID: 7, Name: fmt.Sprintf("Page %d", i), UpdatedAt: "2026-11-10T10:00:00Z", Draft: i%2 == 0})
	}
	f2 := newPageViewFixture(t, many)
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			for _, filter := range []string{"", "published", "draft"} {
				v, err := f2.app().page(t.Context(), testUIRequest(locale, version), pageState{Mode: "pages", BookID: 7, BookName: "Reading", Offset: 200, PageFilter: filter})
				if err != nil {
					t.Fatalf("%s v%d %q: %v", locale, version, filter, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %q CheckView: %v", locale, version, filter, err)
				}
				if n := viewItemCount(v); n > 300 {
					t.Fatalf("%s v%d %q: %d components", locale, version, filter, n)
				}
				if version < minSegmentedUIVersion && findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
					t.Fatalf("%s v%d: segmented below version %d", locale, version, minSegmentedUIVersion)
				}
				if version < minEmptyUIVersion && findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
					t.Fatalf("%s v%d: empty below version %d", locale, version, minEmptyUIVersion)
				}
			}
		}
	}
}

func TestEncodeStateBoundsAndMorePaginationGuard(t *testing.T) {
	huge := strings.Repeat("x", 20000)
	normal := pageState{Mode: "pages", BookID: 7, BookName: "Reading", Offset: 50, PageFilter: "draft"}
	if got := encodeState(normal); got != ext.EncodeState(normal) {
		t.Fatalf("normal state changed: %q", got)
	}

	raw := encodeState(pageState{Mode: "pages", BookID: 7, BookName: huge, Offset: 50, PageFilter: "draft", DraftID: huge, Name: huge, Markdown: huge})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded pages state = %d bytes", len(raw))
	}
	var pagesState pageState
	if err := json.Unmarshal([]byte(raw), &pagesState); err != nil {
		t.Fatal(err)
	}
	if pagesState.Mode != "pages" || pagesState.BookID != 7 || pagesState.Offset != 50 || pagesState.PageFilter != "draft" || pagesState.BookName != "" || pagesState.Markdown != "" {
		t.Fatalf("degraded pages state = %+v", pagesState)
	}
	if err := wire.CheckView(&wire.View{State: raw, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: "ok"}}}}}); err != nil {
		t.Fatal(err)
	}

	raw = encodeState(pageState{Mode: "detail", BookID: 7, BookName: huge, PageID: 42, PageFilter: "published", ShowMarkdown: true, DraftID: huge, Name: huge, Markdown: huge})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded detail state = %d bytes", len(raw))
	}
	var detailState pageState
	if err := json.Unmarshal([]byte(raw), &detailState); err != nil {
		t.Fatal(err)
	}
	if detailState.Mode != "detail" || detailState.PageID != 42 || detailState.PageFilter != "published" || !detailState.ShowMarkdown || detailState.BookName != "" {
		t.Fatalf("degraded detail state = %+v", detailState)
	}

	raw = encodeState(pageState{Mode: "search", Search: huge, SearchPage: 3, Markdown: huge})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded search state = %d bytes", len(raw))
	}
	var searchState pageState
	if err := json.Unmarshal([]byte(raw), &searchState); err != nil {
		t.Fatal(err)
	}
	if searchState.Mode != "search" || searchState.Search != "" {
		t.Fatalf("degraded search state = %+v", searchState)
	}
	raw = encodeState(pageState{Mode: "not-a-mode", Markdown: huge})
	if len(raw) > wire.StateMost {
		t.Fatalf("fallback state = %d bytes", len(raw))
	}
	var fallbackState pageState
	if err := json.Unmarshal([]byte(raw), &fallbackState); err != nil {
		t.Fatal(err)
	}
	if fallbackState.Mode != "" || fallbackState.BookID != 0 || fallbackState.PageID != 0 {
		t.Fatalf("fallback state = %+v", fallbackState)
	}

	// Invalid filters in state are rejected.
	for _, bad := range []string{"all", pageFilterAllValue, "Published", "Draft", "draft ", strings.Repeat("x", 20)} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "pages", BookID: 7, PageFilter: bad})}}); err == nil {
			t.Fatalf("readState accepted invalid page filter %q", bad)
		}
	}

	// Pagination More is mounted only when the complete next pagination state fits.
	var many []page
	for i := 1; i <= 51; i++ {
		many = append(many, page{ID: int64(i), BookID: 7, Name: fmt.Sprintf("Page %d", i), UpdatedAt: "2026-11-10T10:00:00Z"})
	}
	f := newPageViewFixture(t, many)
	a := f.app()
	v, err := a.page(t.Context(), testUIRequest("en", 6), pageState{Mode: "pages", BookID: 7, BookName: "Reading", PageFilter: "published"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More == nil {
		t.Fatal("More missing for a normal paginated list")
	}
	if st := decodeViewState(t, v); st.Offset != 0 || st.BookID != 7 || st.BookName != "Reading" || st.PageFilter != "published" {
		t.Fatalf("paginated state = %+v", st)
	}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: "more", State: v.State}})
	if err != nil || res.View == nil {
		t.Fatalf("more action: %v", err)
	}
	if len(pageRowKeys(res.View.Sections[0])) != 51 || res.View.Sections[0].More != nil {
		t.Fatalf("more rows = %d, more = %+v", len(pageRowKeys(res.View.Sections[0])), res.View.Sections[0].More)
	}
	if st := decodeViewState(t, res.View); st.Offset != 50 || st.PageFilter != "published" {
		t.Fatalf("state after more = %+v", st)
	}

	// A boundary state whose current pagination info fits but whose next offset does not must not mount More.
	var boundary pageState
	for length := wire.StateMost - 400; length <= wire.StateMost; length++ {
		candidate := pageState{Mode: "pages", BookID: 7, BookName: "Reading", Offset: 0, Search: strings.Repeat("s", length)}
		if _, ok := encodeStateStrict(candidate); !ok {
			break
		}
		next := candidate
		next.Offset = 50
		if _, ok := encodeStateStrict(next); !ok {
			boundary = candidate
			break
		}
	}
	if boundary.Search == "" {
		t.Fatal("could not construct pagination boundary state")
	}
	bv, err := a.page(t.Context(), testUIRequest("en", 6), boundary)
	if err != nil {
		t.Fatalf("boundary page: %v", err)
	}
	if err := wire.CheckView(bv); err != nil {
		t.Fatalf("boundary view CheckView: %v", err)
	}
	if bv.Sections[0].More != nil {
		t.Fatal("More mounted even though the complete next pagination state exceeds the wire limit")
	}
	if len(bv.State) > wire.StateMost {
		t.Fatalf("boundary state = %d bytes", len(bv.State))
	}

	// A state whose full pagination state cannot be encoded at all also omits More.
	overflowState := pageState{Mode: "pages", BookID: 7, BookName: "Reading", Offset: 0, Search: strings.Repeat("s", wire.StateMost)}
	ov, err := a.page(t.Context(), testUIRequest("en", 6), overflowState)
	if err != nil {
		t.Fatalf("overflow page: %v", err)
	}
	if err := wire.CheckView(ov); err != nil {
		t.Fatalf("overflow view CheckView: %v", err)
	}
	if ov.Sections[0].More != nil {
		t.Fatal("More mounted for an unencodable full state")
	}
	if len(ov.State) > wire.StateMost {
		t.Fatalf("overflow state = %d bytes", len(ov.State))
	}

	// An oversized book name degrades the state and omits More rather than mounting an incomplete pagination state.
	bigNameState := pageState{Mode: "pages", BookID: 7, BookName: strings.Repeat("b", wire.StateMost), Offset: 0}
	bn, err := a.page(t.Context(), testUIRequest("en", 6), bigNameState)
	if err != nil {
		t.Fatalf("big book name page: %v", err)
	}
	if err := wire.CheckView(bn); err != nil {
		t.Fatalf("big book name CheckView: %v", err)
	}
	if bn.Sections[0].More != nil {
		t.Fatal("More mounted for an oversized book name state")
	}
	if len(bn.State) > wire.StateMost {
		t.Fatalf("big book name state = %d bytes", len(bn.State))
	}
}
