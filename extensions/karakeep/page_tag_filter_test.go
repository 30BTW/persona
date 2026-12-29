package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type taggedKarakeep struct {
	srv        *httptest.Server
	mu         sync.Mutex
	paths      []string
	methods    []string
	pages      map[string]bookmarkPage
	bookmarks  map[string]bookmark
	highlights map[string][]highlight
}

func newTaggedKarakeep(t *testing.T, pages map[string]bookmarkPage) *taggedKarakeep {
	t.Helper()
	f := &taggedKarakeep{
		pages:      pages,
		bookmarks:  map[string]bookmark{},
		highlights: map[string][]highlight{},
	}
	for _, page := range pages {
		for _, item := range page.Bookmarks {
			f.bookmarks[item.ID] = item
		}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.methods = append(f.methods, r.Method)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/bookmarks":
			cursor := r.URL.Query().Get("cursor")
			f.mu.Lock()
			page, ok := f.pages[cursor]
			f.mu.Unlock()
			if !ok {
				page = bookmarkPage{}
			}
			_ = json.NewEncoder(w).Encode(page)
		case r.URL.Path == "/api/v1/bookmarks/search":
			f.mu.Lock()
			page := f.pages[""]
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(page)
		case strings.HasPrefix(r.URL.Path, "/api/v1/bookmarks/") && strings.HasSuffix(r.URL.Path, "/highlights"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/bookmarks/"), "/highlights")
			f.mu.Lock()
			hs := f.highlights[id]
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(struct {
				Highlights []highlight `json:"highlights"`
			}{Highlights: hs})
		case strings.HasPrefix(r.URL.Path, "/api/v1/bookmarks/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/bookmarks/")
			f.mu.Lock()
			item, ok := f.bookmarks[id]
			f.mu.Unlock()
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

func (f *taggedKarakeep) app() *app {
	base, err := instanceURL(f.srv.URL)
	if err != nil {
		panic(err)
	}
	return &app{client: newClient(base, testKey), receipts: newWriteStore("")}
}

func (f *taggedKarakeep) setHighlights(id string, hs []highlight) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.highlights[id] = hs
}

func (f *taggedKarakeep) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *taggedKarakeep) recordedMethods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
}

func bookmarkTagsJSON(names ...string) json.RawMessage {
	tags := make([]karakeepTag, 0, len(names))
	for i, name := range names {
		tags = append(tags, karakeepTag{ID: fmt.Sprintf("tag-%d", i), Name: name})
	}
	raw, _ := json.Marshal(tags)
	return raw
}

func pageTestBookmark(id string, tags []string, favourited, archived bool) bookmark {
	return bookmark{
		ID:         id,
		Title:      "Bookmark " + id,
		Note:       "Note for " + id,
		Summary:    "Summary for " + id,
		Favourited: favourited,
		Archived:   archived,
		Tags:       bookmarkTagsJSON(tags...),
		Content: bookmarkContent{
			Type:        "link",
			URL:         "https://example.com/" + id,
			Title:       "Title " + id,
			Description: "Description for " + id,
		},
	}
}

func sampleTaggedBookmarks() []bookmark {
	return []bookmark{
		pageTestBookmark("bm-1", []string{"reading", "later"}, false, false),
		pageTestBookmark("bm-2", []string{"reading"}, true, false),
		pageTestBookmark("bm-3", []string{"later", "news"}, false, true),
		pageTestBookmark("bm-4", []string{"news", "work"}, false, false),
		pageTestBookmark("bm-5", []string{"reading", "news", "ideas"}, true, false),
		pageTestBookmark("bm-6", nil, false, false),
	}
}

func uiRequest(locale string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
}

func withAction(r *ext.UIRequest, action string, st pageState) *ext.UIRequest {
	r.Action = action
	r.State = ext.EncodeState(st)
	return r
}

func decodeActionState(t *testing.T, v *wire.View) pageState {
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

func TestListShowsBoundedPopularTagsAndFiltersCurrentList(t *testing.T) {
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: sampleTaggedBookmarks()},
	})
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
	if rows := rowKeys(v.Sections[0]); len(rows) != 6 {
		t.Fatalf("list rows = %d: %v", len(rows), rows)
	}
	tagSec := v.Sections[1]
	if tagSec.Title != "Filter by tag" {
		t.Fatalf("tag section title = %q", tagSec.Title)
	}
	seg := findComponent(&wire.View{Sections: []wire.Section{tagSec}}, func(c wire.Component) bool {
		return c.Type == wire.ComponentSegmented
	})
	if seg == nil || seg.Name != "tag" || seg.Action == nil || seg.Action.ID != "tag" {
		t.Fatalf("segmented tag filter missing: %+v", tagSec.Items)
	}
	if len(seg.Choices) != 5 { // all tags + reading, news, later, ideas (top 4)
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
	if len(seg.Choices) > maxQuickTags+1 {
		t.Fatalf("popular tags not bounded: %d choices", len(seg.Choices))
	}
	for _, ch := range seg.Choices {
		if len([]rune(ch.Title)) > 12 {
			t.Fatalf("segmented choice title over 12 runes: %q", ch.Title)
		}
	}

	// Selecting a tag filters the current list, shows the active tag, its
	// match count and a clear button, and resets the next cursor.
	act := withAction(uiRequest("en", 6), "tag", pageState{})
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
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-bm-1,bookmark-bm-2,bookmark-bm-5" {
		t.Fatalf("filtered rows = %s", keys)
	}
	active := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Tag: reading")
	})
	if active == nil || !strings.Contains(active.Text, "3 matching bookmarks on this page") {
		t.Fatalf("active tag text missing: %+v", res.View.Sections[1].Items)
	}
	clear := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "Clear tag filter"
	})
	if clear == nil || clear.Action == nil || clear.Action.ID != "clear-tag" || len(clear.Action.Values) != 0 {
		t.Fatalf("clear tag button missing: %+v", res.View.Sections[1].Items)
	}
	seg = findComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "reading" {
		t.Fatalf("active segmented value = %+v", seg)
	}
	st := decodeActionState(t, res.View)
	if st.Tag != "reading" || st.Mode != "list" || st.Cursor != "" {
		t.Fatalf("state after tag action = %+v", st)
	}

	// Plain direct values and case-insensitive matching work too.
	plain := withAction(uiRequest("en", 6), "tag", pageState{})
	plain.Values = map[string]string{"tag": "READING"}
	res, err = a.action(t.Context(), plain)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("plain tag action: %+v %v", res, err)
	}
	if got := decodeActionState(t, res.View).Tag; got != "READING" {
		t.Fatalf("plain tag state = %q", got)
	}

	// Clearing with an explicit empty value restores the whole list.
	clearing := withAction(uiRequest("en", 6), "tag", pageState{Mode: "list", Tag: "reading"})
	clearing.Values = map[string]string{"tag": ""}
	res, err = a.action(t.Context(), clearing)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 6 {
		t.Fatalf("clear action: %+v %v", res, err)
	}
	if decodeActionState(t, res.View).Tag != "" {
		t.Fatal("clear action retained the tag")
	}

	// Clearing with the all-tags sentinel and with no values both clear.
	for _, values := range []map[string]string{{"tag": tagAllValue}, nil} {
		req := withAction(uiRequest("en", 6), "tag", pageState{Mode: "list", Tag: "reading"})
		req.Values = values
		res, err = a.action(t.Context(), req)
		if err != nil || len(rowKeys(res.View.Sections[0])) != 6 || decodeActionState(t, res.View).Tag != "" {
			t.Fatalf("clear action values=%v: %+v %v", values, res, err)
		}
	}

	// Invalid tag values are rejected.
	for _, bad := range []string{" ", strings.Repeat("t", maxTagRunes+1), "\u202e\u200e", "\u200b", "\x00\t"} {
		act := withAction(uiRequest("en", 6), "tag", pageState{})
		act.Values = map[string]string{"tag": bad}
		if _, err := a.action(t.Context(), act); err == nil {
			t.Fatalf("accepted invalid tag action %q", bad)
		}
	}
}

func TestListTagFilterClearsNextCursorBeforeFiltering(t *testing.T) {
	next := "next-page"
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"":          {Bookmarks: sampleTaggedBookmarks(), NextCursor: &next},
		"next-page": {Bookmarks: []bookmark{pageTestBookmark("bm-next", []string{"reading"}, false, false)}},
	})
	a := f.app()
	r := uiRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	st := decodeActionState(t, v)
	if st.Cursor != next {
		t.Fatalf("initial view state cursor = %q, want %q", st.Cursor, next)
	}
	before := len(f.recorded())
	act := withAction(uiRequest("en", 6), "tag", st)
	act.Values = map[string]string{"tag": "reading"}
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("tag action: %+v %v", res, err)
	}
	reqs := f.recorded()[before:]
	if len(reqs) != 1 {
		t.Fatalf("tag action requests = %v", reqs)
	}
	if strings.Contains(reqs[0], "cursor=") {
		t.Fatalf("tag filter followed the stale next cursor: %s", reqs[0])
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-bm-1,bookmark-bm-2,bookmark-bm-5" {
		t.Fatalf("filtered rows = %s", keys)
	}
	st = decodeActionState(t, res.View)
	if st.Tag != "reading" || st.Cursor != next {
		t.Fatalf("filtered state = %+v", st)
	}
}

func TestListTagFilterSurvivesDetailAndBack(t *testing.T) {
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: sampleTaggedBookmarks()},
	})
	a := f.app()
	r := uiRequest("en", 6)
	filtered := pageState{Mode: "list", Tag: "reading"}
	v, err := a.page(t.Context(), r, filtered)
	if err != nil || len(rowKeys(v.Sections[0])) != 3 {
		t.Fatalf("filtered list: %v", err)
	}

	detail := withAction(uiRequest("en", 6), "detail", filtered)
	detail.Values = map[string]string{"id": "bm-1"}
	res, err := a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st := decodeActionState(t, res.View)
	if st.Mode != "detail" || st.BookmarkID != "bm-1" || st.Tag != "reading" || st.ShowMarkdown {
		t.Fatalf("detail state = %+v", st)
	}

	back := withAction(uiRequest("en", 6), "back", st)
	res, err = a.action(t.Context(), back)
	if err != nil || res.View == nil {
		t.Fatalf("back action: %v", err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-bm-1,bookmark-bm-2,bookmark-bm-5" {
		t.Fatalf("tag filter lost after back: %s", keys)
	}
	active := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Tag: reading")
	})
	if active == nil {
		t.Fatal("active tag missing after back")
	}
	st = decodeActionState(t, res.View)
	if st.Tag != "reading" || st.Mode != "list" || st.BookmarkID != "" {
		t.Fatalf("state after back = %+v", st)
	}

	// Searching clears the tag filter; Load more keeps it.
	search := withAction(uiRequest("en", 6), "search", pageState{Mode: "list", Tag: "reading"})
	search.Values = map[string]string{"q": "Bookmark"}
	res, err = a.action(t.Context(), search)
	if err != nil || res.View == nil {
		t.Fatalf("search action: %v", err)
	}
	if st := decodeActionState(t, res.View); st.Tag != "" || st.Query != "Bookmark" {
		t.Fatalf("search state = %+v", st)
	}
	more := withAction(uiRequest("en", 6), "more", pageState{Mode: "list", Cursor: "next", Tag: "reading"})
	res, err = a.action(t.Context(), more)
	if err != nil || res.View == nil {
		t.Fatalf("more action: %v", err)
	}
	if st := decodeActionState(t, res.View); st.Tag != "reading" {
		t.Fatalf("more dropped tag: %+v", st)
	}

	// Tag filtering is rejected outside the list view.
	for _, st := range []pageState{
		{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1"},
		{Mode: "save", DraftID: "d1"},
		{Mode: "review-save", DraftID: "d1", SaveURL: "https://example.com/x"},
	} {
		plain := withAction(uiRequest("en", 6), "tag", st)
		plain.Values = map[string]string{"tag": "reading"}
		if _, err := a.action(t.Context(), plain); err == nil {
			t.Fatalf("tag action accepted in mode %q", st.Mode)
		}
		prefixed := withAction(uiRequest("en", 6), tagActionPrefix+"reading", st)
		if _, err := a.action(t.Context(), prefixed); err == nil {
			t.Fatalf("prefixed tag action accepted in mode %q", st.Mode)
		}
	}
}

func TestListTagFilterDegradesSegmentedBelowUIVersion2(t *testing.T) {
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: sampleTaggedBookmarks()},
	})
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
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
				if n := viewComponentCount(v); n > 300 {
					t.Fatalf("%s v%d %+v: %d components", locale, version, st, n)
				}
				if version < minSegmentedUIVersion {
					if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
						t.Fatalf("%s v%d used segmented below UI version %d", locale, version, minSegmentedUIVersion)
					}
					btn := findComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil &&
							(c.Action.ID == "tag" || strings.HasPrefix(c.Action.ID, tagActionPrefix))
					})
					if btn == nil {
						t.Fatalf("%s v%d missing tag buttons: %+v", locale, version, v.Sections)
					}
				} else {
					seg := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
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
					if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
						t.Fatalf("%s v%d used empty component below UI version %d", locale, version, minEmptyUIVersion)
					}
					if st.Tag == "missing" {
						if findComponent(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentText && c.Style == wire.TextStyleSecondary && strings.Contains(c.Text, textsFor(locale).noTagBookmarks)
						}) == nil {
							t.Fatalf("%s v%d missing degraded empty text: %+v", locale, version, v.Sections[0].Items)
						}
					}
				} else if st.Tag == "missing" {
					if findComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentEmpty && c.Title == textsFor(locale).noTagBookmarks
					}) == nil {
						t.Fatalf("%s v%d missing empty component: %+v", locale, version, v.Sections[0].Items)
					}
				}
			}
		}
	}
}

func TestReadStateRejectsInvalidTagAndAcceptsNormalized(t *testing.T) {
	ok := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "list", Tag: "reading"})}}
	st, err := readState(ok)
	if err != nil || st.Tag != "reading" {
		t.Fatalf("valid tag state: %+v %v", st, err)
	}
	detail := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", Tag: "reading", ShowMarkdown: true})}}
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
	for _, raw := range []string{
		`{"t":"reading","extra":1}`,
		`{"x":"yes"}`,
		`{"t":5}`,
		`{"t":"reading","t":"later"}`,
	} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
			t.Fatalf("readState accepted invalid state %s", raw)
		}
	}
}

func TestEncodeStateDegradesOversizedStateWithoutCrossTalk(t *testing.T) {
	huge := strings.Repeat("x", 20000)

	raw := encodeState(pageState{Mode: "list", Query: huge, Cursor: huge, Tag: huge, ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded state is %d bytes", len(raw))
	}
	var list pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&list); err != nil {
		t.Fatal(err)
	}
	if list.Query != "" || list.Cursor != "" || list.Tag != "" || list.ShowMarkdown {
		t.Fatalf("degraded list state leaked filters: %+v", list)
	}
	if list.Mode != "list" {
		t.Fatalf("degraded list state mode = %q", list.Mode)
	}
	check := &wire.View{State: raw, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: "ok"}}}}}
	if err := wire.CheckView(check); err != nil {
		t.Fatal(err)
	}

	raw = encodeState(pageState{Mode: "detail", BookmarkID: "bm-1", DraftID: "draft-1", Tag: "reading", Query: huge, ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded detail state is %d bytes", len(raw))
	}
	var detail pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&detail); err != nil {
		t.Fatal(err)
	}
	if detail.Mode != "detail" || detail.BookmarkID != "bm-1" || detail.DraftID != "draft-1" || detail.Tag != "" || detail.Query != "" || detail.ShowMarkdown {
		t.Fatalf("degraded detail state = %+v", detail)
	}

	// A detail state that still cannot fit degrades to a clean list state.
	raw = encodeState(pageState{Mode: "detail", BookmarkID: huge, DraftID: "draft-1"})
	if len(raw) > wire.StateMost {
		t.Fatalf("fallback state is %d bytes", len(raw))
	}
	var fallback pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&fallback); err != nil {
		t.Fatal(err)
	}
	if fallback.Mode != "list" || fallback.BookmarkID != "" || fallback.DraftID != "" || fallback.Tag != "" {
		t.Fatalf("fallback state = %+v", fallback)
	}

	// Normal states round-trip unchanged.
	normal := pageState{Mode: "list", Tag: "reading", Cursor: "next"}
	if got := encodeState(normal); got != ext.EncodeState(normal) {
		t.Fatalf("normal state changed: %q", got)
	}
}

func TestListTagFilterEmptyStateMessage(t *testing.T) {
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: sampleTaggedBookmarks()},
	})
	a := f.app()
	for _, version := range []int{1, 3, 6} {
		r := uiRequest("en", version)
		v, err := a.page(t.Context(), r, pageState{Mode: "list", Tag: "missing"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if len(v.Sections[0].Items) != 2 {
			t.Fatalf("v%d empty filter items = %d, want save button and empty state", version, len(v.Sections[0].Items))
		}
		item := v.Sections[0].Items[len(v.Sections[0].Items)-1]
		if version >= minEmptyUIVersion {
			if item.Type != wire.ComponentEmpty || item.Title != "No bookmarks on this page match this tag." {
				t.Fatalf("v%d empty component = %+v", version, item)
			}
		} else if item.Type != wire.ComponentText || !strings.Contains(item.Text, "No bookmarks on this page match this tag.") {
			t.Fatalf("v%d degraded empty text = %+v", version, item)
		}
		if findComponent(v, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Title == "Clear tag filter"
		}) == nil {
			t.Fatalf("v%d clear button missing", version)
		}
	}

	// No tags and no active filter means no tag section at all.
	plain := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: []bookmark{pageTestBookmark("bm-1", nil, false, false)}},
	})
	v, err := plain.app().page(t.Context(), uiRequest("en", 6), pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 1 {
		t.Fatalf("untagged list should not show a tag section: %d sections", len(v.Sections))
	}
}

func TestListTagButtonsWorkWithoutActionValuesBelowUIVersion4(t *testing.T) {
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: sampleTaggedBookmarks()},
	})
	a := f.app()
	r := uiRequest("en", 1)
	v, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	btn := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "later" && c.Action != nil
	})
	if btn == nil || btn.Action.ID != tagActionPrefix+"later" {
		t.Fatalf("v1 tag button = %+v", btn)
	}
	// The hub drops Action.Values before UI version 4, leaving only the action id.
	click := withAction(uiRequest("en", 1), btn.Action.ID, pageState{})
	res, err := a.action(t.Context(), click)
	if err != nil || res.View == nil {
		t.Fatalf("v1 button action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-bm-1,bookmark-bm-3" {
		t.Fatalf("v1 button did not filter by tag: %s", keys)
	}
	if decodeActionState(t, res.View).Tag != "later" {
		t.Fatalf("v1 state = %+v", decodeActionState(t, res.View))
	}
	// Switching tags from an active filter works the same way.
	click = withAction(uiRequest("en", 1), tagActionPrefix+"reading", decodeActionState(t, res.View))
	res, err = a.action(t.Context(), click)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("v1 switch tag: %v", err)
	}
	// Clear uses the plain tag action with no values and still clears.
	clear := withAction(uiRequest("en", 1), "tag", decodeActionState(t, res.View))
	res, err = a.action(t.Context(), clear)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 6 || decodeActionState(t, res.View).Tag != "" {
		t.Fatalf("v1 clear tag: %v", err)
	}
	for _, bad := range []string{"tag:", "tag:   ", "tag:\u202e"} {
		if _, err := a.action(t.Context(), withAction(uiRequest("en", 1), bad, pageState{})); err == nil {
			t.Fatalf("accepted invalid prefixed tag action %q", bad)
		}
	}
	// Modern UI keeps the segmented control with the plain action id.
	v6, err := a.page(t.Context(), uiRequest("en", 6), pageState{})
	if err != nil {
		t.Fatal(err)
	}
	seg := findComponent(v6, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Action == nil || seg.Action.ID != "tag" {
		t.Fatalf("v6 segmented action = %+v", seg)
	}
}

func TestListTagFilterSentinelDoesNotCollideWithRealTag(t *testing.T) {
	realTag := strings.TrimSpace(tagAllValue)
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: []bookmark{
			pageTestBookmark("bm-1", []string{realTag}, false, false),
			pageTestBookmark("bm-2", []string{"reading"}, false, false),
		}},
	})
	a := f.app()
	for _, version := range []int{1, 2, 6} {
		r := uiRequest("en", version)
		v, err := a.page(t.Context(), r, pageState{Mode: "list", Tag: realTag})
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if keys := strings.Join(rowKeys(v.Sections[0]), ","); keys != "bookmark-bm-1" {
			t.Fatalf("v%d: active real tag filtered rows = %s", version, keys)
		}
		if version >= minSegmentedUIVersion {
			seg := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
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
	act := withAction(uiRequest("en", 6), "tag", pageState{})
	act.Values = map[string]string{"tag": realTag}
	res, err := a.action(t.Context(), act)
	if err != nil || decodeActionState(t, res.View).Tag != realTag {
		t.Fatalf("sentinel action: %v", err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-bm-1" {
		t.Fatalf("sentinel action rows = %s", keys)
	}
	clear := withAction(uiRequest("en", 6), "tag", pageState{Mode: "list", Tag: realTag})
	clear.Values = map[string]string{"tag": ""}
	res, err = a.action(t.Context(), clear)
	if err != nil || decodeActionState(t, res.View).Tag != "" || len(rowKeys(res.View.Sections[0])) != 2 {
		t.Fatalf("clear after sentinel tag: %v", err)
	}
}

func TestListSegmentedTagFilterDeduplicatesCaseVariants(t *testing.T) {
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: []bookmark{
			pageTestBookmark("bm-1", []string{"Reading", "later"}, false, false),
			pageTestBookmark("bm-2", []string{"reading", "later"}, false, false),
		}},
	})
	v, err := f.app().page(t.Context(), uiRequest("en", 6), pageState{Mode: "list", Tag: "reading"})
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
}

func TestListPopularTagsSkipOversizedTags(t *testing.T) {
	longTag := strings.Repeat("长", maxTagRunes+1)
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: []bookmark{
			pageTestBookmark("bm-1", []string{longTag, "reading"}, false, false),
		}},
	})
	a := f.app()
	v6, err := a.page(t.Context(), uiRequest("en", 6), pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v6); err != nil {
		t.Fatal(err)
	}
	seg := findComponent(v6, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || len(seg.Choices) != 2 || seg.Choices[1].Value != "reading" {
		t.Fatalf("oversized tag leaked into quick filter: %+v", seg)
	}
	v1, err := a.page(t.Context(), uiRequest("en", 1), pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v1); err != nil {
		t.Fatal(err)
	}
	if btn := findComponent(v1, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, tagActionPrefix)
	}); btn == nil || btn.Title != "reading" {
		t.Fatalf("v1 quick tag buttons = %+v", btn)
	}
}

func TestListTagFilterControlsStayWithinComponentBudget(t *testing.T) {
	bookmarks := make([]bookmark, 0, maxViewItems)
	for i := range maxViewItems {
		bookmarks = append(bookmarks, pageTestBookmark(fmt.Sprintf("bm-%03d", i), []string{"reading", "later", "news", "work", "ideas"}, i%2 == 0, i%3 == 0))
	}
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: bookmarks},
	})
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
			if n := viewComponentCount(v); n > 300 {
				t.Fatalf("v%d %+v: %d components", version, st, n)
			}
			if len(v.Sections) != 2 {
				t.Fatalf("v%d %+v: sections = %d", version, st, len(v.Sections))
			}
		}
	}
}

func TestListLongTagNamesFallBackToButtonsOnModernUI(t *testing.T) {
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: []bookmark{
			pageTestBookmark("bm-1", []string{"programming_lang", "programming_note"}, false, false),
			pageTestBookmark("bm-2", []string{"documentation"}, false, false),
		}},
	})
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
			if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
				t.Fatalf("%s v%d used segmented with tag names over 12 characters", locale, version)
			}
			btn := findComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Title == "programming_lang" && c.Action != nil
			})
			if btn == nil || btn.Action.ID != tagActionPrefix+"programming_lang" {
				t.Fatalf("%s v%d long tag button = %+v", locale, version, btn)
			}
		}
	}
	// The button action still filters with and without Action.Values.
	for _, req := range []*ext.UIRequest{
		withAction(uiRequest("en", 6), tagActionPrefix+"documentation", pageState{Mode: "list"}),
		func() *ext.UIRequest {
			r := withAction(uiRequest("en", 6), "tag", pageState{Mode: "list"})
			r.Values = map[string]string{"tag": "documentation"}
			return r
		}(),
	} {
		res, err := a.action(t.Context(), req)
		if err != nil || res.View == nil {
			t.Fatalf("long tag action %s: %v", req.Action, err)
		}
		if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-bm-2" {
			t.Fatalf("long tag action %s rows = %s", req.Action, keys)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatal(err)
		}
	}
}

func TestListNextCursorOnlyOffersMoreWhenStateFits(t *testing.T) {
	next := "next-page"
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"": {Bookmarks: sampleTaggedBookmarks(), NextCursor: &next},
	})
	a := f.app()
	r := uiRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{Mode: "list"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More == nil {
		t.Fatal("normal next state did not offer Load more")
	}
	var normal pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}).DecodeState(&normal); err != nil {
		t.Fatal(err)
	}
	if normal.Cursor != next {
		t.Fatalf("normal next state cursor = %q, want %q", normal.Cursor, next)
	}

	// An oversized tag makes the next state exceed the wire limit. The list
	// state degrades safely, and Load more must not appear without its cursor.
	big, err := a.page(t.Context(), r, pageState{Mode: "list", Tag: strings.Repeat("t", 20000)})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(big); err != nil {
		t.Fatal(err)
	}
	if len(big.State) > wire.StateMost {
		t.Fatalf("degraded state is %d bytes", len(big.State))
	}
	if big.Sections[0].More != nil {
		t.Fatal("Load more offered with a degraded state that lost its cursor")
	}
	var degraded pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: big.State}}).DecodeState(&degraded); err != nil {
		t.Fatal(err)
	}
	if degraded.Cursor != "" {
		t.Fatalf("degraded state kept cursor %q", degraded.Cursor)
	}
}

func TestListClearTagUsesDedicatedAction(t *testing.T) {
	next := "next-page"
	f := newTaggedKarakeep(t, map[string]bookmarkPage{
		"":          {Bookmarks: sampleTaggedBookmarks(), NextCursor: &next},
		"next-page": {Bookmarks: []bookmark{pageTestBookmark("bm-next", []string{"reading"}, false, false)}},
	})
	a := f.app()
	for _, version := range []int{1, 2, 3, 4, 6} {
		r := uiRequest("en", version)
		v, err := a.page(t.Context(), r, pageState{Mode: "list", Tag: "reading"})
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		clear := findComponent(v, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Title == "Clear tag filter"
		})
		if clear == nil || clear.Action == nil || clear.Action.ID != "clear-tag" || len(clear.Action.Values) != 0 {
			t.Fatalf("v%d clear button = %+v", version, clear)
		}
		before := len(f.recorded())
		req := withAction(uiRequest("en", version), "clear-tag", pageState{Mode: "list", Query: "Bookmark", Cursor: next, Tag: "reading", ShowMarkdown: true})
		res, err := a.action(t.Context(), req)
		if err != nil || res.View == nil {
			t.Fatalf("v%d clear-tag: %v", version, err)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatal(err)
		}
		st := decodeActionState(t, res.View)
		if st.Tag != "" || st.Query != "Bookmark" || st.ShowMarkdown || st.Mode != "list" {
			t.Fatalf("v%d clear-tag state = %+v", version, st)
		}
		if got := len(rowKeys(res.View.Sections[0])); got != 6 {
			t.Fatalf("v%d clear-tag rows = %d, want 6", version, got)
		}
		reqs := f.recorded()[before:]
		if len(reqs) == 0 {
			t.Fatalf("v%d clear-tag made no request", version)
		}
		for _, req := range reqs {
			if strings.Contains(req, "cursor=next-page") {
				t.Fatalf("v%d clear-tag followed the stale cursor: %s", version, req)
			}
		}
	}
	// clear-tag is rejected outside the list view.
	for _, st := range []pageState{
		{Mode: "detail", BookmarkID: "bm-1", DraftID: "d1", Tag: "reading"},
		{Mode: "save", DraftID: "d1", Tag: "reading"},
		{Mode: "review-save", DraftID: "d1", SaveURL: "https://example.com/x", Tag: "reading"},
	} {
		if _, err := a.action(t.Context(), withAction(uiRequest("en", 6), "clear-tag", st)); err == nil {
			t.Fatalf("clear-tag accepted in mode %q", st.Mode)
		}
	}
	// Legacy clear through the tag action still clears for previously drawn views.
	legacy := withAction(uiRequest("en", 6), "tag", pageState{Mode: "list", Tag: "reading"})
	legacy.Values = map[string]string{"tag": ""}
	res, err := a.action(t.Context(), legacy)
	if err != nil || res.View == nil || decodeActionState(t, res.View).Tag != "" {
		t.Fatalf("legacy tag clear: %+v %v", res, err)
	}
}
