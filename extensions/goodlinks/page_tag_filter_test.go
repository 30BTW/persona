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

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type taggedGoodLinks struct {
	srv               *httptest.Server
	mu                sync.Mutex
	paths             []string
	links             []link
	highlights        map[string][]highlight
	highlightPageSize int
}

func newTaggedGoodLinks(t *testing.T, links []link) *taggedGoodLinks {
	f := &taggedGoodLinks{links: links, highlights: map[string][]highlight{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/lists/unread" || r.URL.Path == "/api/v1/lists/starred" || r.URL.Path == "/api/v1/lists/all":
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			if limit <= 0 {
				limit = 50
			}
			if offset >= len(f.links) {
				_ = json.NewEncoder(w).Encode(linkPage{})
				return
			}
			end := min(offset+limit, len(f.links))
			_ = json.NewEncoder(w).Encode(linkPage{Data: f.links[offset:end], HasMore: end < len(f.links)})
		case r.URL.Path == "/api/v1/links":
			_ = json.NewEncoder(w).Encode(linkPage{Data: f.links})
		case strings.HasPrefix(r.URL.Path, "/api/v1/links/") && strings.HasSuffix(r.URL.Path, "/content"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/links/"), "/content")
			fmt.Fprint(w, "Cached article for "+id)
		case strings.HasPrefix(r.URL.Path, "/api/v1/links/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/links/")
			for _, item := range f.links {
				if item.ID == id {
					_ = json.NewEncoder(w).Encode(item)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/api/v1/highlights":
			id := r.URL.Query().Get("linkID")
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			if limit <= 0 {
				limit = 50
			}
			f.mu.Lock()
			hs := append([]highlight(nil), f.highlights[id]...)
			if f.highlightPageSize > 0 {
				limit = f.highlightPageSize
			}
			f.mu.Unlock()
			if offset >= len(hs) {
				_ = json.NewEncoder(w).Encode(highlightPage{})
				return
			}
			end := min(offset+limit, len(hs))
			_ = json.NewEncoder(w).Encode(highlightPage{Data: hs[offset:end], HasMore: end < len(hs)})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *taggedGoodLinks) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func sampleTaggedLinks() []link {
	return []link{
		tagTestLink("link-1", []string{"reading", "later"}, false, true, true),
		tagTestLink("link-2", []string{"reading"}, true, false, false),
		tagTestLink("link-3", []string{"later"}, false, false, false),
		tagTestLink("link-4", []string{"news"}, false, false, false),
		tagTestLink("link-5", []string{"reading", "news"}, true, true, false),
		tagTestLink("link-6", nil, false, false, false),
	}
}

func uiRequest(locale string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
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
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	a := f.app()
	r := uiRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 2 {
		t.Fatalf("sections = %d, want list and tag filter", len(v.Sections))
	}
	if len(v.Sections[0].Items) != 6 {
		t.Fatalf("list rows = %d", len(v.Sections[0].Items))
	}
	tagSec := v.Sections[1]
	if tagSec.Title != "Filter by tag" {
		t.Fatalf("tag section title = %q", tagSec.Title)
	}
	seg := findComponent(&wire.View{Sections: []wire.Section{tagSec}}, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Name != "tag" || seg.Action == nil || seg.Action.ID != "tag" {
		t.Fatalf("segmented tag filter missing: %+v", tagSec.Items)
	}
	if len(seg.Choices) != 4 { // all tags + reading, later, news
		t.Fatalf("choices = %+v", seg.Choices)
	}
	if seg.Choices[0].Value != tagAllValue || seg.Value != tagAllValue {
		t.Fatalf("all-tags choice/value = %+v / %q", seg.Choices[0], seg.Value)
	}
	if len(seg.Choices) > maxQuickTags+1 {
		t.Fatalf("popular tags not bounded: %d choices", len(seg.Choices))
	}
	for _, ch := range seg.Choices {
		if len([]rune(ch.Title)) > 12 {
			t.Fatalf("segmented choice title over 12 runes: %q", ch.Title)
		}
	}

	// Selecting a tag filters the current list and shows the active tag, its
	// match count and a clear button.
	act := withAction(r, "tag", pageState{View: "unread"})
	act.Values = map[string]string{"tag": "reading"}
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("tag action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if res.View.Sections[0].Title != "3 links" {
		t.Fatalf("filtered title = %q", res.View.Sections[0].Title)
	}
	keys := strings.Join(rowKeys(res.View.Sections[0]), ",")
	if keys != "link-link-1,link-link-2,link-link-5" {
		t.Fatalf("filtered rows = %s", keys)
	}
	active := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Tag: reading")
	})
	if active == nil || !strings.Contains(active.Text, "3 matching links") {
		t.Fatalf("active tag text missing: %+v", res.View.Sections[1].Items)
	}
	clear := findComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentButton && c.Title == "Clear tag filter" })
	if clear == nil || clear.Action == nil || clear.Action.ID != "tag" || clear.Action.Values["tag"] != "" {
		t.Fatalf("clear tag button missing: %+v", res.View.Sections[1].Items)
	}
	seg = findComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "reading" {
		t.Fatalf("active segmented value = %+v", seg)
	}
	st := decodeActionState(t, res.View)
	if st.Tag != "reading" || st.View != "unread" {
		t.Fatalf("state after tag action = %+v", st)
	}

	// Plain direct values and case-insensitive matching work too.
	plain := withAction(r, "tag", pageState{View: "unread"})
	plain.Values = map[string]string{"tag": "READING"}
	res, err = a.action(t.Context(), plain)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("plain tag action: %+v %v", res, err)
	}

	// Clearing restores the whole list.
	clearing := withAction(r, "tag", pageState{View: "unread", Tag: "reading"})
	clearing.Values = map[string]string{"tag": ""}
	res, err = a.action(t.Context(), clearing)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 6 {
		t.Fatalf("clear action: %+v %v", res, err)
	}
	if decodeActionState(t, res.View).Tag != "" {
		t.Fatal("clear action retained the tag")
	}

	// Invalid tag values are rejected.
	for _, bad := range []string{" ", strings.Repeat("t", maxTagRunes+1), "\u202e\u200e"} {
		act := withAction(r, "tag", pageState{View: "unread"})
		act.Values = map[string]string{"tag": bad}
		if _, err := a.action(t.Context(), act); err == nil {
			t.Fatalf("accepted invalid tag action %q", bad)
		}
	}
}

func TestListTagFilterSurvivesDetailAndBack(t *testing.T) {
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	a := f.app()
	r := uiRequest("en", 6)
	filtered := pageState{View: "unread", Tag: "reading"}
	v, err := a.page(t.Context(), r, filtered)
	if err != nil || len(rowKeys(v.Sections[0])) != 3 {
		t.Fatalf("filtered list: %v", err)
	}

	detail := withAction(r, "detail", filtered)
	detail.Values = map[string]string{"id": "link-1"}
	res, err := a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail action: %v", err)
	}
	st := decodeActionState(t, res.View)
	if st.Mode != "detail" || st.LinkID != "link-1" || st.Tag != "reading" || st.ShowMarkdown {
		t.Fatalf("detail state = %+v", st)
	}

	back := withAction(r, "back", st)
	res, err = a.action(t.Context(), back)
	if err != nil || res.View == nil {
		t.Fatalf("back action: %v", err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "link-link-1,link-link-2,link-link-5" {
		t.Fatalf("tag filter lost after back: %s", keys)
	}
	active := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Tag: reading")
	})
	if active == nil {
		t.Fatal("active tag missing after back")
	}
	st = decodeActionState(t, res.View)
	if st.Tag != "reading" || st.Mode != "" {
		t.Fatalf("state after back = %+v", st)
	}

	// Switching view or searching clears the tag filter; Load more keeps it.
	for _, tc := range []struct {
		name   string
		action string
		values map[string]string
	}{
		{"view", "view", map[string]string{"view": "starred"}},
		{"search", "search", map[string]string{"q": "Article"}},
		{"more", "more", nil},
	} {
		req := withAction(r, tc.action, pageState{View: "unread", Tag: "reading"})
		req.Values = tc.values
		res, err := a.action(t.Context(), req)
		if err != nil || res.View == nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		st := decodeActionState(t, res.View)
		if tc.name == "more" {
			if st.Tag != "reading" || st.Offset != 50 {
				t.Fatalf("more state = %+v", st)
			}
		} else if st.Tag != "" {
			t.Fatalf("%s retained tag: %+v", tc.name, st)
		}
	}

	// Tag filtering is rejected in detail mode.
	inDetail := withAction(r, "tag", pageState{Mode: "detail", LinkID: "link-1", DraftID: "d"})
	inDetail.Values = map[string]string{"tag": "reading"}
	if _, err := a.action(t.Context(), inDetail); err == nil {
		t.Fatal("tag action accepted in detail mode")
	}
}

func TestListTagFilterDegradesSegmentedBelowUIVersion2(t *testing.T) {
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			for _, st := range []pageState{{View: "unread"}, {View: "unread", Tag: "reading"}, {View: "unread", Tag: "missing"}} {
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
				if version < 2 {
					if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
						t.Fatalf("%s v%d used segmented below UI version 2", locale, version)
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
				}
				if version < 3 {
					if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
						t.Fatalf("%s v%d used empty component below UI version 3", locale, version)
					}
				}
			}
		}
	}
}

func TestReadStateRejectsInvalidTagAndAcceptsNormalized(t *testing.T) {
	ok := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{View: "unread", Tag: "reading"})}}
	st, err := readState(ok)
	if err != nil || st.Tag != "reading" {
		t.Fatalf("valid tag state: %+v %v", st, err)
	}
	for _, tag := range []string{
		" reading ",
		strings.Repeat("t", maxTagRunes+1),
		"rea\u202eding",
		"read\x00ing",
	} {
		bad := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{View: "unread", Tag: tag})}}
		if _, err := readState(bad); err == nil {
			t.Fatalf("readState accepted invalid tag %q", tag)
		}
	}
}

func TestEncodeStateDegradesOversizedStateWithoutCrossTalk(t *testing.T) {
	huge := strings.Repeat("x", 20000)

	raw := encodeState(pageState{View: "search", Query: huge, Tag: huge, Offset: 50, ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded state is %d bytes", len(raw))
	}
	var list pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&list); err != nil {
		t.Fatal(err)
	}
	if list.View == "search" || list.Query != "" || list.Tag != "" || list.Offset != 0 || list.ShowMarkdown {
		t.Fatalf("degraded list state leaked filters: %+v", list)
	}
	check := &wire.View{State: raw, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: "ok"}}}}}
	if err := wire.CheckView(check); err != nil {
		t.Fatal(err)
	}

	raw = encodeState(pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1", Tag: "reading", Query: huge, ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded detail state is %d bytes", len(raw))
	}
	var detail pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&detail); err != nil {
		t.Fatal(err)
	}
	if detail.Mode != "detail" || detail.LinkID != "link-1" || detail.DraftID != "draft-1" || detail.Tag != "" || detail.Query != "" || detail.ShowMarkdown {
		t.Fatalf("degraded detail state = %+v", detail)
	}

	// A detail state that still cannot fit degrades to a clean default list.
	raw = encodeState(pageState{Mode: "detail", LinkID: huge, DraftID: "draft-1"})
	if len(raw) > wire.StateMost {
		t.Fatalf("fallback state is %d bytes", len(raw))
	}
	var fallback pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&fallback); err != nil {
		t.Fatal(err)
	}
	if fallback.Mode != "" || fallback.LinkID != "" || fallback.DraftID != "" || fallback.View != "unread" {
		t.Fatalf("fallback state = %+v", fallback)
	}

	// Normal states round-trip unchanged.
	normal := pageState{View: "unread", Tag: "reading", Offset: 50}
	if got := encodeState(normal); got != ext.EncodeState(normal) {
		t.Fatalf("normal state changed: %q", got)
	}
}

func TestListTagFilterEmptyStateMessage(t *testing.T) {
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	a := f.app()
	for _, version := range []int{1, 3, 6} {
		r := uiRequest("en", version)
		v, err := a.page(t.Context(), r, pageState{View: "unread", Tag: "missing"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if len(v.Sections[0].Items) != 1 {
			t.Fatalf("v%d empty filter rows = %d", version, len(v.Sections[0].Items))
		}
		item := v.Sections[0].Items[0]
		if version >= 3 {
			if item.Type != wire.ComponentEmpty || item.Title != "No links match this tag." {
				t.Fatalf("v%d empty component = %+v", version, item)
			}
		} else if item.Type != wire.ComponentText || !strings.Contains(item.Text, "No links match this tag.") {
			t.Fatalf("v%d degraded empty text = %+v", version, item)
		}
		if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentButton && c.Title == "Clear tag filter" }) == nil {
			t.Fatalf("v%d clear button missing", version)
		}
	}

	// No tags and no active filter means no tag section at all.
	plain := newTaggedGoodLinks(t, []link{tagTestLink("link-1", nil, false, false, false)})
	v, err := plain.app().page(t.Context(), uiRequest("en", 6), pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 1 {
		t.Fatalf("untagged list should not show a tag section: %d sections", len(v.Sections))
	}
}

func TestListTagButtonsWorkWithoutActionValuesBelowUIVersion4(t *testing.T) {
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	a := f.app()
	r := uiRequest("en", 1)
	v, err := a.page(t.Context(), r, pageState{View: "unread"})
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
	click := withAction(r, btn.Action.ID, pageState{View: "unread"})
	res, err := a.action(t.Context(), click)
	if err != nil || res.View == nil {
		t.Fatalf("v1 button action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "link-link-1,link-link-3" {
		t.Fatalf("v1 button did not filter by tag: %s", keys)
	}
	if decodeActionState(t, res.View).Tag != "later" {
		t.Fatalf("v1 state = %+v", decodeActionState(t, res.View))
	}
	// Switching tags from an active filter works the same way.
	click = withAction(r, tagActionPrefix+"reading", decodeActionState(t, res.View))
	res, err = a.action(t.Context(), click)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("v1 switch tag: %v", err)
	}
	// Clear uses the plain tag action with no values and still clears.
	clear := withAction(r, "tag", decodeActionState(t, res.View))
	res, err = a.action(t.Context(), clear)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 6 || decodeActionState(t, res.View).Tag != "" {
		t.Fatalf("v1 clear tag: %v", err)
	}
}

func TestListTagFilterSentinelDoesNotCollideWithRealTag(t *testing.T) {
	realTag := strings.TrimSpace(tagAllValue)
	links := []link{
		tagTestLink("link-1", []string{realTag}, false, true, false),
		tagTestLink("link-2", []string{"reading"}, false, false, false),
	}
	f := newTaggedGoodLinks(t, links)
	a := f.app()
	for _, version := range []int{1, 2, 6} {
		r := uiRequest("en", version)
		v, err := a.page(t.Context(), r, pageState{View: "unread", Tag: realTag})
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if keys := strings.Join(rowKeys(v.Sections[0]), ","); keys != "link-link-1" {
			t.Fatalf("v%d: active real tag filtered rows = %s", version, keys)
		}
		if version >= 2 {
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
	// Selecting the real tag through the action value keeps the filter instead of clearing.
	act := withAction(uiRequest("en", 6), "tag", pageState{View: "unread"})
	act.Values = map[string]string{"tag": realTag}
	res, err := a.action(t.Context(), act)
	if err != nil || decodeActionState(t, res.View).Tag != realTag {
		t.Fatalf("sentinel action: %v", err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "link-link-1" {
		t.Fatalf("sentinel action rows = %s", keys)
	}
	// Clearing uses the empty value or the "tag" action id.
	clear := withAction(uiRequest("en", 6), "tag", pageState{View: "unread", Tag: realTag})
	clear.Values = map[string]string{"tag": ""}
	res, err = a.action(t.Context(), clear)
	if err != nil || decodeActionState(t, res.View).Tag != "" || len(rowKeys(res.View.Sections[0])) != 2 {
		t.Fatalf("clear after sentinel tag: %v", err)
	}
}

func TestListDetailAndStarButtonsWorkWithoutActionValuesBelowUIVersion4(t *testing.T) {
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	a := f.app()
	r := uiRequest("en", 1)
	v, err := a.page(t.Context(), r, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	var row *wire.Component
	for i := range v.Sections[0].Items {
		if v.Sections[0].Items[i].Key == "link-link-1" {
			row = &v.Sections[0].Items[i]
		}
	}
	if row == nil || row.Action == nil || row.Action.ID != detailActionPrefix+"link-1" {
		t.Fatalf("v1 row action = %+v", row)
	}
	open := withAction(r, row.Action.ID, pageState{View: "unread"})
	res, err := a.action(t.Context(), open)
	if err != nil || res.View == nil {
		t.Fatalf("v1 detail action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st := decodeActionState(t, res.View)
	if st.Mode != "detail" || st.LinkID != "link-1" {
		t.Fatalf("v1 detail state = %+v", st)
	}

	// The star button carries its target state in the action id on old apps.
	starBtn := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, starActionPrefix)
	})
	if starBtn == nil || starBtn.Action.ID != starActionPrefix+"false" {
		t.Fatalf("v1 star button = %+v", starBtn)
	}
	starReq := withAction(r, starBtn.Action.ID, st)
	res, err = a.action(t.Context(), starReq)
	if err != nil || !res.Pop || !strings.Contains(res.Toast, "starred=false") {
		t.Fatalf("v1 star action: %+v %v", res, err)
	}

	// Modern UI keeps the original action ids and values.
	v6, err := a.page(t.Context(), uiRequest("en", 6), pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	row6 := findComponent(v6, func(c wire.Component) bool { return c.Type == wire.ComponentRow && c.Key == "link-link-1" })
	if row6 == nil || row6.Action.ID != "detail" || row6.Action.Values["id"] != "link-1" {
		t.Fatalf("v6 row action = %+v", row6)
	}
	d6 := detailView(uiRequest("en", 6), pageState{Mode: "detail", LinkID: "link-1", DraftID: "d1"}, sampleTaggedLinks()[0], "", nil)
	star6 := findComponent(d6, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && (c.Action.ID == "star" || strings.HasPrefix(c.Action.ID, starActionPrefix))
	})
	if star6 == nil || star6.Action.ID != "star" {
		t.Fatalf("v6 star button = %+v", star6)
	}
}

func TestListDetailPrefixActionsRejectDetailMode(t *testing.T) {
	f := newTaggedGoodLinks(t, sampleTaggedLinks())
	a := f.app()
	r := uiRequest("en", 1)
	detailState := pageState{Mode: "detail", LinkID: "link-1", DraftID: "draft-1", View: "unread"}
	for _, action := range []string{
		detailActionPrefix + "link-2",
		detailIndexPrefix + "1:" + shortIDHash("link-2"),
	} {
		req := withAction(r, action, detailState)
		if _, err := a.action(t.Context(), req); err == nil {
			t.Fatalf("prefix action %q accepted in detail mode", action)
		}
	}
	// The plain detail action keeps switching links from detail mode.
	plain := withAction(r, "detail", detailState)
	plain.Values = map[string]string{"id": "link-2"}
	res, err := a.action(t.Context(), plain)
	if err != nil || decodeActionState(t, res.View).LinkID != "link-2" {
		t.Fatalf("plain detail action: %v", err)
	}
}

func TestListLongLinkIDsOpenOnOldUIVersionByRowHash(t *testing.T) {
	longID := strings.Repeat("l", 130)
	f := newTaggedGoodLinks(t, []link{tagTestLink(longID, []string{"reading"}, false, false, false)})
	a := f.app()
	r := uiRequest("en", 1)
	v, err := a.page(t.Context(), r, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	row := v.Sections[0].Items[0]
	if row.Action == nil || !strings.HasPrefix(row.Action.ID, detailIndexPrefix) {
		t.Fatalf("long id row action = %+v", row.Action)
	}
	open := withAction(r, row.Action.ID, pageState{View: "unread"})
	res, err := a.action(t.Context(), open)
	if err != nil || res.View == nil {
		t.Fatalf("indexed detail action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if st := decodeActionState(t, res.View); st.Mode != "detail" || st.LinkID != longID {
		t.Fatalf("indexed detail state = %+v", st)
	}

	// A changed list or tampered hash fails closed instead of opening another link.
	tampered := withAction(r, detailIndexPrefix+"0:00000000", pageState{View: "unread"})
	if _, err := a.action(t.Context(), tampered); err == nil {
		t.Fatal("tampered row hash opened a link")
	}
	outOfRange := withAction(r, detailIndexPrefix+"9:"+shortIDHash(longID), pageState{View: "unread"})
	if _, err := a.action(t.Context(), outOfRange); err == nil {
		t.Fatal("out-of-range row index opened a link")
	}
}

func TestListSegmentedTagFilterDeduplicatesCaseVariants(t *testing.T) {
	links := []link{
		tagTestLink("link-1", []string{"Reading", "later"}, false, true, false),
		tagTestLink("link-2", []string{"reading", "later"}, false, false, false),
	}
	f := newTaggedGoodLinks(t, links)
	v, err := f.app().page(t.Context(), uiRequest("en", 6), pageState{View: "unread", Tag: "reading"})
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

func TestListTagFilterControlsStayWithinComponentBudget(t *testing.T) {
	links := make([]link, 0, maxViewLinks)
	for i := range maxViewLinks {
		links = append(links, tagTestLink(fmt.Sprintf("link-%03d", i), []string{"reading", "later", "news", "work", "ideas"}, false, i%2 == 0, i%3 == 0))
	}
	f := newTaggedGoodLinks(t, links)
	a := f.app()
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		for _, st := range []pageState{{View: "unread"}, {View: "unread", Tag: "reading"}} {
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
		}
	}
}
