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

type taggedReadeck struct {
	srv        *httptest.Server
	mu         sync.Mutex
	paths      []string
	bookmarks  []bookmark
	highlights map[string][]highlight
	articles   map[string]string
	pageSize   int
}

func newTaggedReadeck(t *testing.T, items []bookmark) *taggedReadeck {
	f := &taggedReadeck{bookmarks: items, highlights: map[string][]highlight{}, articles: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/bookmarks":
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			size := 30
			f.mu.Lock()
			if f.pageSize > 0 {
				size = f.pageSize
			}
			all := append([]bookmark(nil), f.bookmarks...)
			f.mu.Unlock()
			if offset >= len(all) {
				_ = json.NewEncoder(w).Encode([]bookmark{})
				return
			}
			end := min(offset+size, len(all))
			if end < len(all) {
				w.Header().Set("Link", fmt.Sprintf(`<%s/api/bookmarks?offset=%d&limit=30>; rel="next"`, f.srv.URL, end))
			}
			_ = json.NewEncoder(w).Encode(all[offset:end])
		case strings.HasPrefix(r.URL.Path, "/api/bookmarks/") && strings.HasSuffix(r.URL.Path, "/article.md"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/bookmarks/"), "/article.md")
			f.mu.Lock()
			article, ok := f.articles[id]
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			_, _ = w.Write([]byte(article))
		case strings.HasPrefix(r.URL.Path, "/api/bookmarks/") && strings.HasSuffix(r.URL.Path, "/annotations"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/bookmarks/"), "/annotations")
			f.mu.Lock()
			hs := append([]highlight(nil), f.highlights[id]...)
			f.mu.Unlock()
			if hs == nil {
				hs = []highlight{}
			}
			_ = json.NewEncoder(w).Encode(hs)
		case strings.HasPrefix(r.URL.Path, "/api/bookmarks/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/bookmarks/")
			f.mu.Lock()
			items := append([]bookmark(nil), f.bookmarks...)
			f.mu.Unlock()
			for _, item := range items {
				if item.ID == id {
					_ = json.NewEncoder(w).Encode(item)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *taggedReadeck) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func sampleTaggedBookmarks() []bookmark {
	return []bookmark{
		labelTestBookmark("bm_1", []string{"reading", "later"}, 0, false, true),
		labelTestBookmark("bm_2", []string{"reading"}, 50, false, false),
		labelTestBookmark("bm_3", []string{"later"}, 0, false, false),
		labelTestBookmark("bm_4", []string{"news"}, 0, false, false),
		labelTestBookmark("bm_5", []string{"reading", "news"}, 100, false, true),
		labelTestBookmark("bm_6", nil, 0, false, false),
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

func strPtr(s string) *string { return &s }

func TestListShowsBoundedPopularLabelsAndFiltersCurrentList(t *testing.T) {
	f := newTaggedReadeck(t, sampleTaggedBookmarks())
	a := f.app()
	r := uiRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 3 {
		t.Fatalf("sections = %d, want list, label filter and save", len(v.Sections))
	}
	if len(v.Sections[0].Items) != 6 {
		t.Fatalf("list rows = %d", len(v.Sections[0].Items))
	}
	labelSec := v.Sections[1]
	if labelSec.Title != "Filter by label" {
		t.Fatalf("label section title = %q", labelSec.Title)
	}
	seg := findComponent(&wire.View{Sections: []wire.Section{labelSec}}, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Name != "label" || seg.Action == nil || seg.Action.ID != "label" {
		t.Fatalf("segmented label filter missing: %+v", labelSec.Items)
	}
	if len(seg.Choices) != 4 { // all labels + reading, later, news
		t.Fatalf("choices = %+v", seg.Choices)
	}
	if seg.Choices[0].Value != labelAllValue || seg.Value != labelAllValue {
		t.Fatalf("all-labels choice/value = %+v / %q", seg.Choices[0], seg.Value)
	}
	if len(seg.Choices) > maxQuickLabels+1 {
		t.Fatalf("popular labels not bounded: %d choices", len(seg.Choices))
	}
	for _, ch := range seg.Choices {
		if len([]rune(ch.Title)) > 12 {
			t.Fatalf("segmented choice title over 12 runes: %q", ch.Title)
		}
	}

	// Selecting a label filters the current list and shows the active label, its
	// match count and a clear button.
	act := withAction(r, "label", pageState{View: "unread"})
	act.Values = map[string]string{"label": "reading"}
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("label action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	keys := strings.Join(rowKeys(res.View.Sections[0]), ",")
	if keys != "bookmark-bm_1,bookmark-bm_2,bookmark-bm_5" {
		t.Fatalf("filtered rows = %s", keys)
	}
	active := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Label: reading")
	})
	if active == nil || !strings.Contains(active.Text, "3 matching bookmarks on this page") {
		t.Fatalf("active label text missing: %+v", res.View.Sections[1].Items)
	}
	clear := findComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentButton && c.Title == "Clear label filter" })
	if clear == nil || clear.Action == nil || clear.Action.ID != "label_clear" {
		t.Fatalf("clear label button missing: %+v", res.View.Sections[1].Items)
	}
	seg = findComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "reading" {
		t.Fatalf("active segmented value = %+v", seg)
	}
	st := decodeActionState(t, res.View)
	if st.Label != "reading" || st.View != "unread" {
		t.Fatalf("state after label action = %+v", st)
	}

	// Plain direct values and case-insensitive matching work too.
	plain := withAction(r, "label", pageState{View: "unread"})
	plain.Values = map[string]string{"label": "READING"}
	res, err = a.action(t.Context(), plain)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("plain label action: %+v %v", res, err)
	}

	// Clearing restores the whole list.
	clearing := withAction(r, "label_clear", pageState{View: "unread", Label: "reading"})
	res, err = a.action(t.Context(), clearing)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 6 {
		t.Fatalf("clear action: %+v %v", res, err)
	}
	if decodeActionState(t, res.View).Label != "" {
		t.Fatal("clear action retained the label")
	}

	// The all-labels sentinel and an empty segmented value also clear.
	for _, value := range []string{labelAllValue, ""} {
		act := withAction(r, "label", pageState{View: "unread", Label: "reading"})
		act.Values = map[string]string{"label": value}
		res, err := a.action(t.Context(), act)
		if err != nil || decodeActionState(t, res.View).Label != "" || len(rowKeys(res.View.Sections[0])) != 6 {
			t.Fatalf("sentinel clear %q: %v %+v", value, err, res)
		}
	}

	// Invalid label values are rejected.
	for _, bad := range []string{" ", strings.Repeat("t", maxLabelRunes+1), "\u202e\u200e"} {
		act := withAction(r, "label", pageState{View: "unread"})
		act.Values = map[string]string{"label": bad}
		if _, err := a.action(t.Context(), act); err == nil {
			t.Fatalf("accepted invalid label action %q", bad)
		}
	}
}

func TestListLabelFilterSurvivesDetailAndBack(t *testing.T) {
	f := newTaggedReadeck(t, sampleTaggedBookmarks())
	a := f.app()
	r := uiRequest("en", 6)
	filtered := pageState{View: "unread", Label: "reading"}
	v, err := a.page(t.Context(), r, filtered)
	if err != nil || len(rowKeys(v.Sections[0])) != 3 {
		t.Fatalf("filtered list: %v", err)
	}

	detail := withAction(r, "detail", filtered)
	detail.Values = map[string]string{"id": "bm_1"}
	res, err := a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail action: %v", err)
	}
	st := decodeActionState(t, res.View)
	if st.Mode != "detail" || st.ID != "bm_1" || st.Label != "reading" || st.ShowMarkdown {
		t.Fatalf("detail state = %+v", st)
	}

	back := withAction(r, "back", st)
	res, err = a.action(t.Context(), back)
	if err != nil || res.View == nil {
		t.Fatalf("back action: %v", err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-bm_1,bookmark-bm_2,bookmark-bm_5" {
		t.Fatalf("label filter lost after back: %s", keys)
	}
	active := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Label: reading")
	})
	if active == nil {
		t.Fatal("active label missing after back")
	}
	st = decodeActionState(t, res.View)
	if st.Label != "reading" || st.Mode != "" {
		t.Fatalf("state after back = %+v", st)
	}

	// The old-app detail prefix preserves the active label filter too.
	prefixed := withAction(uiRequest("en", 1), detailActionPrefix+"bm_2", filtered)
	res, err = a.action(t.Context(), prefixed)
	if err != nil || decodeActionState(t, res.View).Label != "reading" || decodeActionState(t, res.View).ID != "bm_2" {
		t.Fatalf("prefixed detail action: %v %+v", err, res)
	}

	// Switching view or searching clears the label filter; Load more keeps it.
	for _, tc := range []struct {
		name   string
		action string
		values map[string]string
	}{
		{"view", "view", map[string]string{"view": "favorites"}},
		{"search", "search", map[string]string{"q": "Article"}},
		{"more", "more", map[string]string{"offset": "30"}},
	} {
		req := withAction(r, tc.action, pageState{View: "unread", Label: "reading"})
		req.Values = tc.values
		res, err := a.action(t.Context(), req)
		if err != nil || res.View == nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		st := decodeActionState(t, res.View)
		if tc.name == "more" {
			if st.Label != "reading" || st.Offset != 30 {
				t.Fatalf("more state = %+v", st)
			}
		} else if st.Label != "" {
			t.Fatalf("%s retained label: %+v", tc.name, st)
		}
	}

	// Label filtering is rejected in detail mode.
	inDetail := withAction(r, "label", pageState{Mode: "detail", ID: "bm_1", DraftID: "d"})
	inDetail.Values = map[string]string{"label": "reading"}
	if _, err := a.action(t.Context(), inDetail); err == nil {
		t.Fatal("label action accepted in detail mode")
	}
	clearInDetail := withAction(r, "label_clear", pageState{Mode: "detail", ID: "bm_1", DraftID: "d", Label: "reading"})
	if _, err := a.action(t.Context(), clearInDetail); err == nil {
		t.Fatal("label_clear action accepted in detail mode")
	}
	prefixInDetail := withAction(r, labelActionPrefix+"reading", pageState{Mode: "detail", ID: "bm_1", DraftID: "d"})
	if _, err := a.action(t.Context(), prefixInDetail); err == nil {
		t.Fatal("label: prefix action accepted in detail mode")
	}
}

func TestListLabelFilterDegradesSegmentedBelowUIVersion2(t *testing.T) {
	f := newTaggedReadeck(t, sampleTaggedBookmarks())
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			for _, st := range []pageState{{View: "unread"}, {View: "unread", Label: "reading"}, {View: "unread", Label: "missing"}} {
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
							(c.Action.ID == "label" || strings.HasPrefix(c.Action.ID, labelActionPrefix))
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
				if version < minEmptyUIVersion {
					if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentEmpty }) != nil {
						t.Fatalf("%s v%d used empty component below UI version %d", locale, version, minEmptyUIVersion)
					}
				}
			}
		}
	}
}

func TestReadStateRejectsInvalidLabelAndAcceptsNormalized(t *testing.T) {
	ok := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{View: "unread", Label: "reading"})}}
	st, err := readState(ok)
	if err != nil || st.Label != "reading" {
		t.Fatalf("valid label state: %+v %v", st, err)
	}
	for _, label := range []string{
		" reading ",
		strings.Repeat("t", maxLabelRunes+1),
		"rea\u202eding",
		"read\x00ing",
		"\u200b",
	} {
		bad := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{View: "unread", Label: label})}}
		if _, err := readState(bad); err == nil {
			t.Fatalf("readState accepted invalid label %q", label)
		}
	}
}

func TestEncodeStateDegradesOversizedStateWithoutCrossTalk(t *testing.T) {
	huge := strings.Repeat("x", 20000)

	raw := encodeState(pageState{View: "search", Query: huge, Label: huge, Offset: 30, ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded state is %d bytes", len(raw))
	}
	var list pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&list); err != nil {
		t.Fatal(err)
	}
	if list.View == "search" || list.Query != "" || list.Label != "" || list.Offset != 0 || list.ShowMarkdown {
		t.Fatalf("degraded list state leaked filters: %+v", list)
	}
	check := &wire.View{State: raw, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: "ok"}}}}}
	if err := wire.CheckView(check); err != nil {
		t.Fatal(err)
	}

	raw = encodeState(pageState{Mode: "detail", ID: "bm_1", DraftID: "draft-1", Label: "reading", Query: huge, ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded detail state is %d bytes", len(raw))
	}
	var detail pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&detail); err != nil {
		t.Fatal(err)
	}
	if detail.Mode != "detail" || detail.ID != "bm_1" || detail.DraftID != "draft-1" || detail.Label != "" || detail.Query != "" || detail.ShowMarkdown {
		t.Fatalf("degraded detail state = %+v", detail)
	}

	// A detail state that still cannot fit degrades to a clean default list.
	raw = encodeState(pageState{Mode: "detail", ID: huge, DraftID: "draft-1"})
	if len(raw) > wire.StateMost {
		t.Fatalf("fallback state is %d bytes", len(raw))
	}
	var fallback pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&fallback); err != nil {
		t.Fatal(err)
	}
	if fallback.Mode != "" || fallback.ID != "" || fallback.DraftID != "" || fallback.View != "unread" {
		t.Fatalf("fallback state = %+v", fallback)
	}

	// Normal states round-trip unchanged.
	normal := pageState{View: "unread", Label: "reading", Offset: 30}
	if got := encodeState(normal); got != ext.EncodeState(normal) {
		t.Fatalf("normal state changed: %q", got)
	}
}

func TestListLabelFilterEmptyStateMessage(t *testing.T) {
	f := newTaggedReadeck(t, sampleTaggedBookmarks())
	a := f.app()
	for _, version := range []int{1, 3, 6} {
		r := uiRequest("en", version)
		v, err := a.page(t.Context(), r, pageState{View: "unread", Label: "missing"})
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
		if version >= minEmptyUIVersion {
			if item.Type != wire.ComponentEmpty || item.Title != "No bookmarks on this page match this label." {
				t.Fatalf("v%d empty component = %+v", version, item)
			}
		} else if item.Type != wire.ComponentText || !strings.Contains(item.Text, "No bookmarks on this page match this label.") {
			t.Fatalf("v%d degraded empty text = %+v", version, item)
		}
		if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentButton && c.Title == "Clear label filter" }) == nil {
			t.Fatalf("v%d clear button missing", version)
		}
	}

	// No labels and no active filter means no label section at all.
	plain := newTaggedReadeck(t, []bookmark{labelTestBookmark("bm_1", nil, 0, false, false)})
	v, err := plain.app().page(t.Context(), uiRequest("en", 6), pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 2 {
		t.Fatalf("untagged list should show only the list and save sections: %d sections", len(v.Sections))
	}
	for _, s := range v.Sections {
		if s.Title == textsFor("en").labelFilter {
			t.Fatal("untagged list rendered a label filter section")
		}
	}
}

func TestListLabelButtonsWorkWithoutActionValuesBelowUIVersion4(t *testing.T) {
	f := newTaggedReadeck(t, sampleTaggedBookmarks())
	a := f.app()
	r := uiRequest("en", 1)
	v, err := a.page(t.Context(), r, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	btn := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "later" && c.Action != nil
	})
	if btn == nil || btn.Action.ID != labelActionPrefix+"later" {
		t.Fatalf("v1 label button = %+v", btn)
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
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-bm_1,bookmark-bm_3" {
		t.Fatalf("v1 button did not filter by label: %s", keys)
	}
	if decodeActionState(t, res.View).Label != "later" {
		t.Fatalf("v1 state = %+v", decodeActionState(t, res.View))
	}
	// Switching labels from an active filter works the same way.
	click = withAction(r, labelActionPrefix+"reading", decodeActionState(t, res.View))
	res, err = a.action(t.Context(), click)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 3 {
		t.Fatalf("v1 switch label: %v", err)
	}
	// Clear uses the plain label_clear action and still clears.
	clear := withAction(r, "label_clear", decodeActionState(t, res.View))
	res, err = a.action(t.Context(), clear)
	if err != nil || len(rowKeys(res.View.Sections[0])) != 6 || decodeActionState(t, res.View).Label != "" {
		t.Fatalf("v1 clear label: %v", err)
	}
}

func TestListLabelFilterSentinelDoesNotCollideWithRealLabel(t *testing.T) {
	realLabel := strings.TrimSpace(labelAllValue)
	items := []bookmark{
		labelTestBookmark("bm_1", []string{realLabel}, 0, false, true),
		labelTestBookmark("bm_2", []string{"reading"}, 0, false, false),
	}
	f := newTaggedReadeck(t, items)
	a := f.app()
	for _, version := range []int{1, 2, 6} {
		r := uiRequest("en", version)
		v, err := a.page(t.Context(), r, pageState{View: "unread", Label: realLabel})
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if keys := strings.Join(rowKeys(v.Sections[0]), ","); keys != "bookmark-bm_1" {
			t.Fatalf("v%d: active real label filtered rows = %s", version, keys)
		}
		if version >= minSegmentedUIVersion {
			// The real label is longer than the segmented 12-rune choice limit,
			// so the filter degrades to buttons instead of clipped, ambiguous choices.
			if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
				t.Fatalf("v%d segmented used for a long real label", version)
			}
			btn := findComponent(v, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Title == realLabel && c.Action != nil
			})
			if btn == nil || btn.Action.ID != labelActionPrefix+realLabel {
				t.Fatalf("v%d long real label button missing: %+v", version, v.Sections)
			}
		}
	}
	// Selecting the real label through the action value keeps the filter instead of clearing.
	act := withAction(uiRequest("en", 6), "label", pageState{View: "unread"})
	act.Values = map[string]string{"label": realLabel}
	res, err := a.action(t.Context(), act)
	if err != nil || decodeActionState(t, res.View).Label != realLabel {
		t.Fatalf("sentinel action: %v", err)
	}
	if keys := strings.Join(rowKeys(res.View.Sections[0]), ","); keys != "bookmark-bm_1" {
		t.Fatalf("sentinel action rows = %s", keys)
	}
	// The all-labels sentinel clears instead of selecting the real label.
	allAct := withAction(uiRequest("en", 6), "label", pageState{View: "unread", Label: realLabel})
	allAct.Values = map[string]string{"label": labelAllValue}
	res, err = a.action(t.Context(), allAct)
	if err != nil || decodeActionState(t, res.View).Label != "" || len(rowKeys(res.View.Sections[0])) != 2 {
		t.Fatalf("all-labels sentinel clear: %v", err)
	}
	// Clearing uses the label_clear action.
	clear := withAction(uiRequest("en", 6), "label_clear", pageState{View: "unread", Label: realLabel})
	res, err = a.action(t.Context(), clear)
	if err != nil || decodeActionState(t, res.View).Label != "" || len(rowKeys(res.View.Sections[0])) != 2 {
		t.Fatalf("clear after sentinel label: %v", err)
	}
}

func TestListDetailAndLabelPrefixActionsRejectDetailMode(t *testing.T) {
	f := newTaggedReadeck(t, sampleTaggedBookmarks())
	a := f.app()
	r := uiRequest("en", 1)
	detailState := pageState{Mode: "detail", ID: "bm_1", DraftID: "draft-1", View: "unread", Label: "reading"}
	for _, action := range []string{
		detailActionPrefix + "bm_2",
		detailIndexPrefix + "1:" + shortIDHash("bm_2"),
		labelActionPrefix + "later",
		"label_clear",
	} {
		req := withAction(r, action, detailState)
		if _, err := a.action(t.Context(), req); err == nil {
			t.Fatalf("prefix action %q accepted in detail mode", action)
		}
	}
	// The plain detail action keeps switching bookmarks from detail mode.
	plain := withAction(r, "detail", detailState)
	plain.Values = map[string]string{"id": "bm_2"}
	res, err := a.action(t.Context(), plain)
	if err != nil || decodeActionState(t, res.View).ID != "bm_2" {
		t.Fatalf("plain detail action: %v", err)
	}
	// The detail prefix opens a bookmark from the list view and validates the id.
	open := withAction(r, detailActionPrefix+"bm_2", pageState{View: "unread", Label: "reading"})
	res, err = a.action(t.Context(), open)
	if err != nil || res.View == nil {
		t.Fatalf("detail prefix action: %v", err)
	}
	st := decodeActionState(t, res.View)
	if st.Mode != "detail" || st.ID != "bm_2" || st.Label != "reading" {
		t.Fatalf("detail prefix state = %+v", st)
	}
	if _, err := a.action(t.Context(), withAction(r, detailActionPrefix+"../profile", pageState{View: "unread"})); err == nil {
		t.Fatal("detail prefix accepted an invalid bookmark id")
	}
}

func TestListLongBookmarkIDsOpenOnOldUIVersionByRowHash(t *testing.T) {
	longID := strings.Repeat("b", 128)
	f := newTaggedReadeck(t, []bookmark{labelTestBookmark(longID, []string{"reading"}, 0, false, false)})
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
	if st := decodeActionState(t, res.View); st.Mode != "detail" || st.ID != longID {
		t.Fatalf("indexed detail state = %+v", st)
	}

	// A changed list or tampered hash fails closed instead of opening another bookmark.
	tampered := withAction(r, detailIndexPrefix+"0:00000000", pageState{View: "unread"})
	if _, err := a.action(t.Context(), tampered); err == nil {
		t.Fatal("tampered row hash opened a bookmark")
	}
	outOfRange := withAction(r, detailIndexPrefix+"9:"+shortIDHash(longID), pageState{View: "unread"})
	if _, err := a.action(t.Context(), outOfRange); err == nil {
		t.Fatal("out-of-range row index opened a bookmark")
	}
}

func TestListSegmentedLabelFilterDeduplicatesCaseVariants(t *testing.T) {
	items := []bookmark{
		labelTestBookmark("bm_1", []string{"Reading", "later"}, 0, false, true),
		labelTestBookmark("bm_2", []string{"reading", "later"}, 0, false, false),
	}
	f := newTaggedReadeck(t, items)
	v, err := f.app().page(t.Context(), uiRequest("en", 6), pageState{View: "unread", Label: "reading"})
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

func TestListLabelFilterControlsStayWithinComponentBudget(t *testing.T) {
	items := make([]bookmark, 0, maxViewRecords)
	for i := range maxViewRecords {
		items = append(items, labelTestBookmark(fmt.Sprintf("bm_%03d", i), []string{"reading", "later", "news", "work", "ideas"}, 0, i%2 == 0, i%3 == 0))
	}
	f := newTaggedReadeck(t, items)
	a := f.app()
	for _, version := range []int{1, 2, 3, 4, 5, 6} {
		for _, st := range []pageState{{View: "unread"}, {View: "unread", Label: "reading"}} {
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

func TestListMoreActionWorksBelowUIVersion4(t *testing.T) {
	items := make([]bookmark, 0, 31)
	for i := range 31 {
		items = append(items, labelTestBookmark(fmt.Sprintf("bm_%02d", i), []string{"reading"}, 0, false, false))
	}
	f := newTaggedReadeck(t, items)
	a := f.app()
	r := uiRequest("en", 1)
	v, err := a.page(t.Context(), r, pageState{View: "unread"})
	if err != nil || v.Sections[0].More == nil {
		t.Fatalf("v1 page: %+v %v", v, err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	more := v.Sections[0].More
	if more.Action.ID != moreActionPrefix+"30" {
		t.Fatalf("v1 more action id = %q, want %q", more.Action.ID, moreActionPrefix+"30")
	}
	// The hub drops Action.Values below UI version 4; clicking the id alone pages.
	res, err := a.action(t.Context(), withAction(r, more.Action.ID, pageState{View: "unread"}))
	if err != nil || res.View == nil {
		t.Fatalf("v1 more action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if len(res.View.Sections[0].Items) != 31 || res.View.Sections[0].More != nil {
		t.Fatalf("v1 more rows = %d, more = %+v", len(res.View.Sections[0].Items), res.View.Sections[0].More)
	}
	if st := decodeActionState(t, res.View); st.Offset != 30 {
		t.Fatalf("v1 more state = %+v", st)
	}

	v6, err := a.page(t.Context(), uiRequest("en", 6), pageState{View: "unread"})
	if err != nil || v6.Sections[0].More == nil {
		t.Fatalf("v6 page: %+v %v", v6, err)
	}
	if v6.Sections[0].More.Action.ID != "more" || v6.Sections[0].More.Action.Values["offset"] != "30" {
		t.Fatalf("v6 more action = %+v", v6.Sections[0].More.Action)
	}
}

func TestReviewUpdateBackWorksBelowUIVersion4(t *testing.T) {
	f := newTaggedReadeck(t, sampleTaggedBookmarks())
	a := f.app()
	r := uiRequest("en", 1)
	start := pageState{Mode: "detail", ID: "bm_1", DraftID: "draft-1", Label: "reading"}
	act := withAction(r, "update", start)
	act.Values = map[string]string{"progress": "50", "marked": "true"}
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("update review: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	back := findComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "Back"
	})
	if back == nil || back.Action == nil || back.Action.ID != detailActionPrefix+"bm_1" {
		t.Fatalf("v1 review back button = %+v", back)
	}
	backRes, err := a.action(t.Context(), withAction(r, back.Action.ID, decodeActionState(t, res.View)))
	if err != nil || backRes.View == nil {
		t.Fatalf("v1 review back: %+v %v", backRes, err)
	}
	if err := wire.CheckView(backRes.View); err != nil {
		t.Fatal(err)
	}
	st := decodeActionState(t, backRes.View)
	if st.Mode != "detail" || st.ID != "bm_1" || st.Label != "reading" {
		t.Fatalf("v1 review back state = %+v", st)
	}

	// Modern UI keeps the plain detail action with values.
	r6 := uiRequest("en", 6)
	act6 := withAction(r6, "update", start)
	act6.Values = map[string]string{"progress": "50", "marked": "true"}
	res6, err := a.action(t.Context(), act6)
	if err != nil {
		t.Fatal(err)
	}
	back6 := findComponent(res6.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "Back"
	})
	if back6 == nil || back6.Action.ID != "detail" || back6.Action.Values["id"] != "bm_1" {
		t.Fatalf("v6 review back button = %+v", back6)
	}
}

func TestListLongPopularLabelsDegradeSegmentedToButtons(t *testing.T) {
	longA := "documentation-architecture"
	longB := "documentation-operations"
	items := []bookmark{
		labelTestBookmark("bm_1", []string{longA}, 0, false, false),
		labelTestBookmark("bm_2", []string{longB}, 0, false, false),
	}
	f := newTaggedReadeck(t, items)
	a := f.app()
	r := uiRequest("en", 6)
	for _, st := range []pageState{{View: "unread"}, {View: "unread", Label: longA}} {
		v, err := a.page(t.Context(), r, st)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
			t.Fatalf("segmented used for labels over 12 runes: %+v", v.Sections)
		}
		btn := findComponent(v, func(c wire.Component) bool {
			return c.Type == wire.ComponentButton && c.Title == longB
		})
		if btn == nil || btn.Action == nil || btn.Action.ID != labelActionPrefix+longB {
			t.Fatalf("long label button missing: %+v", v.Sections)
		}
	}
	v, err := a.page(t.Context(), r, pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	btn := findComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == longA
	})
	res, err := a.action(t.Context(), withAction(r, btn.Action.ID, pageState{View: "unread"}))
	if err != nil || len(rowKeys(res.View.Sections[0])) != 1 || rowKeys(res.View.Sections[0])[0] != "bookmark-bm_1" {
		t.Fatalf("long label button filter: %v %+v", err, res)
	}
}

func viewJSON(t *testing.T, v *wire.View) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestPageListRedactsSecretsAndSkipsSecretLabels(t *testing.T) {
	secretLabel := "secret-" + testToken
	secretTitle := labelTestBookmark("bm_1", []string{secretLabel, "reading"}, 20, false, true)
	secretTitle.Title = "Title " + testToken
	secretTitle.SiteName = "Site " + testToken
	items := []bookmark{secretTitle, labelTestBookmark("bm_2", []string{"reading"}, 0, false, false)}
	f := newTaggedReadeck(t, items)
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{View: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw := viewJSON(t, v)
	if strings.Contains(raw, testToken) || strings.Contains(raw, secretLabel) {
		t.Fatalf("list view leaked secret:\n%s", raw)
	}
	if !strings.Contains(raw, "[REDACTED]") {
		t.Fatalf("list view did not redact secret fields:\n%s", raw)
	}
	if st := decodeActionState(t, v); st.Label != "" {
		t.Fatalf("list state carried a label filter: %+v", st)
	}
	// Secret-containing labels never enter buttons, choices or state.
	labelSec := v.Sections[1]
	for _, item := range labelSec.Items {
		for _, field := range []string{item.Title, item.Text, item.Value} {
			if strings.Contains(field, secretLabel) || strings.Contains(field, testToken) {
				t.Fatalf("label control leaked secret: %+v", item)
			}
		}
		for _, ch := range item.Choices {
			if strings.Contains(ch.Value, secretLabel) || strings.Contains(ch.Value, testToken) || strings.Contains(ch.Title, secretLabel) {
				t.Fatalf("segmented choice leaked secret: %+v", ch)
			}
		}
		if item.Action != nil {
			if strings.Contains(item.Action.ID, secretLabel) || strings.Contains(item.Action.ID, testToken) {
				t.Fatalf("label action leaked secret: %+v", item.Action)
			}
			for _, val := range item.Action.Values {
				if strings.Contains(val, secretLabel) || strings.Contains(val, testToken) {
					t.Fatalf("label action value leaked secret: %+v", item.Action)
				}
			}
		}
	}
	seg := findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil {
		t.Fatalf("reading label control missing: %+v", labelSec.Items)
	}
	// An active secret label is cleared instead of entering state or controls.
	v2, err := a.page(t.Context(), uiRequest("en", 6), pageState{View: "unread", Label: secretLabel})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v2); err != nil {
		t.Fatal(err)
	}
	raw2 := viewJSON(t, v2)
	if strings.Contains(raw2, testToken) || strings.Contains(raw2, secretLabel) {
		t.Fatalf("active secret label leaked:\n%s", raw2)
	}
	if st := decodeActionState(t, v2); st.Label != "" {
		t.Fatalf("active secret label kept in state: %+v", st)
	}
	if len(rowKeys(v2.Sections[0])) != 2 {
		t.Fatalf("active secret label filtered rows: %v", rowKeys(v2.Sections[0]))
	}
	// A normal label filter still matches through token-aware comparison.
	v3, err := a.page(t.Context(), uiRequest("en", 6), pageState{View: "unread", Label: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v3); err != nil {
		t.Fatal(err)
	}
	if len(rowKeys(v3.Sections[0])) != 2 {
		t.Fatalf("normal label filter rows = %v", rowKeys(v3.Sections[0]))
	}
}

func TestResolveIndexedRowUsesTokenAwareLabel(t *testing.T) {
	secretLabel := "secret-" + testToken
	longSecret := strings.Repeat("b", 128)
	longRead := strings.Repeat("c", 128)
	items := []bookmark{
		labelTestBookmark(longSecret, []string{secretLabel}, 0, false, false),
		labelTestBookmark(longRead, []string{"reading"}, 0, false, false),
	}
	f := newTaggedReadeck(t, items)
	a := f.app()
	r := uiRequest("en", 1)
	v, err := a.page(t.Context(), r, pageState{View: "unread", Label: secretLabel})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != 2 {
		t.Fatalf("sanitized secret label rows = %d", len(v.Sections[0].Items))
	}
	row := v.Sections[0].Items[1]
	if row.Action == nil || !strings.HasPrefix(row.Action.ID, detailIndexPrefix) {
		t.Fatalf("second long row action = %+v", row.Action)
	}
	res, err := a.action(t.Context(), withAction(r, row.Action.ID, pageState{View: "unread", Label: secretLabel}))
	if err != nil || res.View == nil {
		t.Fatalf("indexed row action: %v", err)
	}
	if st := decodeActionState(t, res.View); st.ID != longRead {
		t.Fatalf("indexed row opened %q, want %q", st.ID, longRead)
	}
}

func TestDetailAndMarkdownExportRedactSecrets(t *testing.T) {
	item := bookmark{
		ID:         "bm_1",
		URL:        "https://articles.example.com/?token=" + testToken,
		Title:      "Title " + testToken,
		SiteName:   "Site " + testToken,
		Labels:     []string{"reading", "lbl-" + testToken},
		Note:       "Note " + testToken,
		HasArticle: true,
	}
	f := newTaggedReadeck(t, []bookmark{item})
	f.articles["bm_1"] = "Article body " + testToken + "\nsecond line " + testToken
	f.highlights["bm_1"] = []highlight{{ID: "h1", Text: "line one " + testToken + "\nline two " + testToken, Note: "hnote " + testToken}}
	a := f.app()
	v, err := a.page(t.Context(), uiRequest("en", 6), pageState{Mode: "detail", ID: "bm_1", DraftID: "draft-1", ShowMarkdown: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	raw := viewJSON(t, v)
	if strings.Contains(raw, testToken) {
		t.Fatalf("detail view leaked token:\n%s", raw)
	}
	if !strings.Contains(raw, "[REDACTED]") {
		t.Fatalf("detail view did not redact fields:\n%s", raw)
	}
	if findComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentLink }) != nil {
		t.Fatalf("credential URL rendered as ComponentLink: %+v", v.Sections)
	}
	text, comp := markdownExportText(v)
	if comp == nil || text == "" {
		t.Fatalf("markdown export missing: %+v", v.Sections)
	}
	if strings.Contains(text, testToken) || strings.Contains(text, "https://articles.example.com") {
		t.Fatalf("markdown export leaked token or credential URL:\n%s", text)
	}
	for _, want := range []string{"> line one [REDACTED]", "> line two [REDACTED]", "Note: hnote [REDACTED]", "\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("markdown export missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "[REDACTED]@") {
		t.Fatalf("markdown export emitted a redacted URL instead of clearing it:\n%s", text)
	}
	// Old signatures stay available and safe for ordinary content.
	plain := bookmark{ID: "bm_2", Title: "Plain", URL: "https://articles.example.com/plain"}
	oldDetail := detailView(uiRequest("en", 6), pageState{Mode: "detail", ID: "bm_2", DraftID: "d1", ShowMarkdown: true}, plain, "Body", []highlight{{Text: "Quote"}})
	if err := wire.CheckView(oldDetail); err != nil {
		t.Fatal(err)
	}
	oldMD := buildMarkdownExport(plain, []highlight{{Text: "Quote"}}, textsFor("en"))
	if !strings.Contains(oldMD.Text, "https://articles.example.com/plain") || !strings.Contains(oldMD.Text, "> Quote") {
		t.Fatalf("old buildMarkdownExport changed: %+v", oldMD)
	}
}
