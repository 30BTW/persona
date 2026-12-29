package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type readerFixture struct {
	srv        *httptest.Server
	mu         sync.Mutex
	pages      map[string]listPage
	docs       map[string]document
	highlights map[string][]document
	requests   []string
}

func newReaderFixture(t *testing.T, pages map[string]listPage, docs map[string]document, highlights map[string][]document) *readerFixture {
	t.Helper()
	f := &readerFixture{pages: pages, docs: docs, highlights: highlights}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/save/" {
			_, _ = w.Write([]byte(`{"id":"new-doc"}`))
			return
		}
		if r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/update/") {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/list/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		if id := q.Get("id"); id != "" {
			doc, ok := f.docs[id]
			if !ok {
				_ = json.NewEncoder(w).Encode(listPage{Count: 0})
				return
			}
			_ = json.NewEncoder(w).Encode(listPage{Count: 1, Results: []document{doc}})
			return
		}
		if q.Get("category") == "highlight" {
			// Return every highlight across parents; the client must filter by
			// parent_id itself.
			keys := make([]string, 0, len(f.highlights))
			for key := range f.highlights {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			var hs []document
			for _, key := range keys {
				hs = append(hs, f.highlights[key]...)
			}
			_ = json.NewEncoder(w).Encode(listPage{Count: len(hs), Results: hs})
			return
		}
		page, ok := f.pages[q.Get("pageCursor")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *readerFixture) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func progressDocs() []document {
	return []document{
		{ID: "p0", Title: "Zero", ReadingProgress: 0},
		{ID: "p1", Title: "Quarter", ReadingProgress: 0.25},
		{ID: "p2", Title: "Half", ReadingProgress: 0.5},
		{ID: "p3", Title: "Done", ReadingProgress: 1},
		{ID: "p4", Title: "Over", ReadingProgress: 1.2},
		{ID: "p5", Title: "Negative", ReadingProgress: -0.1},
	}
}

func TestProgressFilterFlowAndClear(t *testing.T) {
	f := newReaderFixture(t, map[string]listPage{"": {Count: 6, Results: progressDocs()}}, nil, nil)
	a := f.app()
	r := uiRequestFor("en", 6)
	v, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 2 {
		t.Fatalf("sections = %d, want list and filter", len(v.Sections))
	}
	if keys := strings.Join(documentRows(v), ","); keys != "document-p0,document-p1,document-p2,document-p3,document-p4,document-p5" {
		t.Fatalf("initial rows = %s", keys)
	}
	if v.Sections[0].Title != "6 documents" {
		t.Fatalf("title = %q", v.Sections[0].Title)
	}
	seg := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Name != "progress" || seg.Action == nil || seg.Action.ID != "progress-filter" || seg.Value != progressAllValue {
		t.Fatalf("segmented filter = %+v", seg)
	}
	if len(seg.Choices) != 3 || seg.Choices[0].Title != "All" || seg.Choices[1].Title != "In progress" || seg.Choices[2].Title != "Unread" {
		t.Fatalf("choices = %+v", seg.Choices)
	}
	for _, ch := range seg.Choices {
		if utf8.RuneCountInString(ch.Title) > 12 || ch.Value == "" {
			t.Fatalf("bad choice %+v", ch)
		}
	}
	active := findViewComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "on this page")
	})
	if active == nil || !strings.Contains(active.Text, "All") || !strings.Contains(active.Text, "6 of 6 documents on this page") {
		t.Fatalf("active filter text = %+v", active)
	}
	if findViewComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-progress-filter" }) != nil {
		t.Fatal("clear button shown without active filter")
	}

	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "progress-filter", State: v.State, Values: map[string]string{"progress": "in_progress"},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("in progress filter: %v %+v", err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(documentRows(res.View), ","); keys != "document-p1,document-p2" {
		t.Fatalf("in progress rows = %s", keys)
	}
	if res.View.Sections[0].Title != "2 documents" {
		t.Fatalf("filtered title = %q", res.View.Sections[0].Title)
	}
	active = findViewComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "on this page")
	})
	if active == nil || !strings.Contains(active.Text, "In progress") || !strings.Contains(active.Text, "2 of 6 documents on this page") {
		t.Fatalf("in progress active text = %+v", active)
	}
	clear := findViewComponent(res.View, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-progress-filter" })
	if clear == nil || clear.Title != "Clear progress filter" {
		t.Fatalf("clear button = %+v", clear)
	}
	seg = findViewComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "in_progress" {
		t.Fatalf("active segmented = %+v", seg)
	}
	if st := decodeViewState(t, res.View); st.Progress != "in_progress" {
		t.Fatalf("state = %+v", st)
	}

	res, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "progress-filter", State: res.View.State, Values: map[string]string{"progress": "unread"},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("unread filter: %v %+v", err, res)
	}
	if keys := strings.Join(documentRows(res.View), ","); keys != "document-p0,document-p5" {
		t.Fatalf("unread rows = %s", keys)
	}
	if st := decodeViewState(t, res.View); st.Progress != "unread" {
		t.Fatalf("unread state = %+v", st)
	}

	res, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "clear-progress-filter", State: res.View.State,
	}})
	if err != nil || res.View == nil {
		t.Fatalf("clear filter: %v %+v", err, res)
	}
	if len(documentRows(res.View)) != 6 {
		t.Fatalf("rows after clear = %d", len(documentRows(res.View)))
	}
	if st := decodeViewState(t, res.View); st.Progress != "" {
		t.Fatalf("state after clear = %+v", st)
	}
	if findViewComponent(res.View, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-progress-filter" }) != nil {
		t.Fatal("clear button remained after clear")
	}

	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "progress-filter", State: v.State, Values: map[string]string{"progress": "bogus"},
	}}); err == nil {
		t.Fatal("invalid progress filter accepted")
	}
	for _, mode := range []pageState{{Mode: "detail", DocumentID: "p1"}, {Mode: "save", DraftID: "d1"}, {Mode: "review-save", DraftID: "d1", SaveURL: "https://example.com/a"}} {
		for _, action := range []string{"progress-filter", "progress-filter:unread", "clear-progress-filter"} {
			if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: 6, Action: action, State: ext.EncodeState(mode), Values: map[string]string{"progress": "unread"},
			}}); err == nil {
				t.Fatalf("%s accepted in mode %q", action, mode.Mode)
			}
		}
	}
	for _, bad := range []string{"all", progressAllValue, "In_progress", "unread ", strings.Repeat("x", 20)} {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Progress: bad})}}); err == nil {
			t.Fatalf("readState accepted invalid progress %q", bad)
		}
	}
}

func TestProgressFilterDetailRoundtripPreservesState(t *testing.T) {
	docs := map[string]document{
		"p1": {ID: "p1", Title: "Quarter", ReadingProgress: 0.25, SourceURL: "https://example.com/p1", Notes: "My note", HTMLContent: "<p>Body one.</p>"},
		"p2": {ID: "p2", Title: "Half", ReadingProgress: 0.5, SourceURL: "https://example.com/p2", HTMLContent: "<p>Body two.</p>"},
	}
	highlights := map[string][]document{
		"p1":    {{ID: "h1", ParentID: "p1", Content: "Highlighted line", Notes: "Highlight note"}},
		"other": {{ID: "h-other", ParentID: "p2", Content: "Other parent highlight", Notes: "Other note"}},
	}
	f := newReaderFixture(t, map[string]listPage{"": {Count: 6, Results: progressDocs()}}, docs, highlights)
	a := f.app()
	r := uiRequestFor("en", 6)
	v, err := a.page(t.Context(), r, pageState{Progress: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(documentRows(v), ","); keys != "document-p1,document-p2" {
		t.Fatalf("filtered rows = %s", keys)
	}
	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", State: v.State, Values: map[string]string{"id": "p1"},
	}})
	if err != nil || detail.View == nil {
		t.Fatalf("detail action: %v %+v", err, detail)
	}
	if err := wire.CheckView(detail.View); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(detail.View), "Other parent highlight") {
		t.Fatal("detail view included highlights from another parent")
	}
	if !strings.Contains(fmt.Sprint(detail.View), "Highlighted line") {
		t.Fatal("detail view missing the document's highlight")
	}
	dst := decodeViewState(t, detail.View)
	if dst.Mode != "detail" || dst.DocumentID != "p1" || dst.Progress != "in_progress" || dst.ShowMarkdown {
		t.Fatalf("detail state = %+v", dst)
	}
	toggled, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "markdown", State: detail.View.State,
	}})
	if err != nil || toggled.View == nil {
		t.Fatalf("markdown toggle: %v %+v", err, toggled)
	}
	tst := decodeViewState(t, toggled.View)
	if !tst.ShowMarkdown || tst.Progress != "in_progress" || tst.DocumentID != "p1" {
		t.Fatalf("toggled state = %+v", tst)
	}
	back, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "back", State: toggled.View.State,
	}})
	if err != nil || back.View == nil {
		t.Fatalf("back: %v %+v", err, back)
	}
	if err := wire.CheckView(back.View); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(documentRows(back.View), ","); keys != "document-p1,document-p2" {
		t.Fatalf("back rows = %s", keys)
	}
	bst := decodeViewState(t, back.View)
	if bst.Mode != "list" || bst.Progress != "in_progress" || bst.ShowMarkdown {
		t.Fatalf("back state = %+v", bst)
	}

	// Save form and location/search transitions keep the active progress filter.
	saveBtn := findViewComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "save-form" })
	if saveBtn == nil || saveBtn.Action.Push == nil {
		t.Fatalf("save push missing: %+v", saveBtn)
	}
	var push pageState
	if err := json.Unmarshal([]byte(saveBtn.Action.Push.State), &push); err != nil {
		t.Fatal(err)
	}
	if push.Mode != "save" || push.Progress != "in_progress" || len(saveBtn.Action.Push.State) > wire.StateMost {
		t.Fatalf("save push state = %+v", push)
	}
	review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-save", State: saveBtn.Action.Push.State, Values: map[string]string{"url": "https://example.com/new"},
	}})
	if err != nil || review.View == nil {
		t.Fatalf("review-save from filtered list: %v %+v", err, review)
	}
	if err := wire.CheckView(review.View); err != nil {
		t.Fatal(err)
	}
	if rst := decodeViewState(t, review.View); rst.Mode != "review-save" || rst.Progress != "in_progress" || rst.SaveURL != "https://example.com/new" {
		t.Fatalf("review-save state = %+v", rst)
	}
	search, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "search", State: v.State, Values: map[string]string{"q": "Half"},
	}})
	if err != nil || search.View == nil {
		t.Fatalf("search: %v %+v", err, search)
	}
	if st := decodeViewState(t, search.View); st.Progress != "in_progress" || st.Query != "Half" {
		t.Fatalf("search state = %+v", st)
	}
	location, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "location", State: v.State, Values: map[string]string{"location": "later"},
	}})
	if err != nil || location.View == nil {
		t.Fatalf("location: %v %+v", err, location)
	}
	if st := decodeViewState(t, location.View); st.Progress != "in_progress" || st.Location != "later" {
		t.Fatalf("location state = %+v", st)
	}
}

func TestOldUISaveAndShortlistPreserveFilterState(t *testing.T) {
	docs := map[string]document{
		"p1": {ID: "p1", Title: "Quarter", ReadingProgress: 0.25, SourceURL: "https://example.com/p1", HTMLContent: "<p>Body one.</p>"},
		"p2": {ID: "p2", Title: "Half", ReadingProgress: 0.5, SourceURL: "https://example.com/p2", HTMLContent: "<p>Body two.</p>"},
	}
	f := newReaderFixture(t, map[string]listPage{"": {Count: 6, Results: progressDocs()}}, docs, nil)
	a := f.app()
	for _, version := range []int{1, 2} {
		r := uiRequestFor("en", version)
		v, err := a.page(t.Context(), r, pageState{Progress: "in_progress"})
		if err != nil {
			t.Fatal(err)
		}
		saveBtn := findViewComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "save-form" })
		if saveBtn == nil || saveBtn.Action.Push == nil {
			t.Fatalf("v%d save push missing", version)
		}
		review, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "review-save", State: saveBtn.Action.Push.State, Values: map[string]string{"url": "https://example.com/new"},
		}})
		if err != nil || review.View == nil {
			t.Fatalf("v%d review-save: %v %+v", version, err, review)
		}
		saved, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "save", State: review.View.State,
		}})
		if err != nil || saved == nil {
			t.Fatalf("v%d save: %v", version, err)
		}
		if saved.Pop || saved.View == nil || saved.Toast == "" {
			t.Fatalf("v%d old UI save result = %+v, want filtered view and toast", version, saved)
		}
		if err := wire.CheckView(saved.View); err != nil {
			t.Fatalf("v%d saved view CheckView: %v", version, err)
		}
		if keys := strings.Join(documentRows(saved.View), ","); keys != "document-p1,document-p2" {
			t.Fatalf("v%d saved rows = %s", version, keys)
		}
		if st := decodeViewState(t, saved.View); st.Progress != "in_progress" || st.Mode != "list" {
			t.Fatalf("v%d saved state = %+v", version, st)
		}

		detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "detail", State: v.State, Values: map[string]string{"id": "p1"},
		}})
		if err != nil || detail.View == nil {
			t.Fatalf("v%d detail: %v %+v", version, err, detail)
		}
		if st := decodeViewState(t, detail.View); st.Progress != "in_progress" || st.Mode != "detail" {
			t.Fatalf("v%d detail state = %+v", version, st)
		}
		shortlisted, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "shortlist", State: detail.View.State,
		}})
		if err != nil || shortlisted == nil {
			t.Fatalf("v%d shortlist: %v", version, err)
		}
		if shortlisted.Pop || shortlisted.View == nil || shortlisted.Toast == "" {
			t.Fatalf("v%d old UI shortlist result = %+v, want filtered view and toast", version, shortlisted)
		}
		if err := wire.CheckView(shortlisted.View); err != nil {
			t.Fatalf("v%d shortlist view CheckView: %v", version, err)
		}
		if keys := strings.Join(documentRows(shortlisted.View), ","); keys != "document-p1,document-p2" {
			t.Fatalf("v%d shortlist rows = %s", version, keys)
		}
		if st := decodeViewState(t, shortlisted.View); st.Progress != "in_progress" || st.Mode != "list" {
			t.Fatalf("v%d shortlist state = %+v", version, st)
		}
	}
	// Newer UI keeps Pop semantics.
	v6, err := a.page(t.Context(), uiRequestFor("en", 6), pageState{Progress: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	detail6, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail", State: v6.State, Values: map[string]string{"id": "p1"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	pop, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "shortlist", State: detail6.View.State,
	}})
	if err != nil || !pop.Pop || pop.View != nil {
		t.Fatalf("v6 shortlist result = %+v err=%v, want Pop", pop, err)
	}
}

func TestPageSearchKeepsOrdinaryWordWithDigitQuery(t *testing.T) {
	f := newReaderFixture(t, map[string]listPage{"": {Count: 2, Results: []document{
		{ID: "doc-1", Title: "Basic phase1 guide", ReadingProgress: 0.5},
		{ID: "doc-2", Title: "Token step12 notes", ReadingProgress: 0.5},
	}}}, nil, nil)
	a := f.app()
	for _, query := range []string{"Basic phase1", "Token step12", "Basic guide2.md", "Basic readme_v2.md"} {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "search", State: ext.EncodeState(pageState{Location: "new"}), Values: map[string]string{"q": query},
		}})
		if err != nil || res.View == nil {
			t.Fatalf("search %q: %v %+v", query, err, res)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("search %q CheckView: %v", query, err)
		}
		if st := decodeViewState(t, res.View); st.Query != query {
			t.Fatalf("search %q cleared to %q", query, st.Query)
		}
		if res.View.Search == nil || res.View.Search.Value != query {
			t.Fatalf("search %q box value = %+v", query, res.View.Search)
		}
	}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "search", State: ext.EncodeState(pageState{Location: "new"}), Values: map[string]string{"q": "Basic phase1"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(documentRows(res.View), ","); keys != "document-doc-1" {
		t.Fatalf("search rows = %s", keys)
	}
}

func TestListProgressFiltersExcludeUnknownProgress(t *testing.T) {
	srv := newRawReader(t, unknownProgressFixture)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	r := uiRequestFor("en", 6)
	all, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(all); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(documentRows(all), ","); keys != "document-omitted,document-null,document-zero,document-half" {
		t.Fatalf("all rows = %s", keys)
	}
	unread, err := a.page(t.Context(), r, pageState{Progress: "unread"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(unread); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(documentRows(unread), ","); keys != "document-zero" {
		t.Fatalf("unread rows = %s, want only explicit zero progress", keys)
	}
	active := findViewComponent(unread, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Unread") && strings.Contains(c.Text, "1 of 4 documents on this page")
	})
	if active == nil {
		t.Fatalf("unread active text missing 1 of 4: %+v", unread.Sections[1].Items)
	}
	inProgress, err := a.page(t.Context(), r, pageState{Progress: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(inProgress); err != nil {
		t.Fatal(err)
	}
	if keys := strings.Join(documentRows(inProgress), ","); keys != "document-half" {
		t.Fatalf("in progress rows = %s, want only explicit 0.5 progress", keys)
	}
	// The segmented/action path behaves the same as direct state.
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "progress-filter", State: all.State, Values: map[string]string{"progress": "unread"},
	}})
	if err != nil || res.View == nil {
		t.Fatalf("unread filter action: %v %+v", err, res)
	}
	if keys := strings.Join(documentRows(res.View), ","); keys != "document-zero" {
		t.Fatalf("unread action rows = %s", keys)
	}
}

func TestProgressFilterUIVersionsAndCheckView(t *testing.T) {
	f := newReaderFixture(t, map[string]listPage{"": {Count: 6, Results: progressDocs()}}, nil, nil)
	a := f.app()
	phrases := map[string]string{"en": "on this page", "zh-Hans": "当前页", "ja": "このページ"}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			for _, filter := range []string{"", "in_progress", "unread"} {
				v, err := a.page(t.Context(), uiRequestFor(locale, version), pageState{Progress: filter})
				if err != nil {
					t.Fatalf("%s v%d %q: %v", locale, version, filter, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %q CheckView: %v", locale, version, filter, err)
				}
				if n := viewComponentCount(v); n > wire.ItemsMost {
					t.Fatalf("%s v%d %q: %d components", locale, version, filter, n)
				}
				active := findViewComponent(v, func(c wire.Component) bool {
					return c.Type == wire.ComponentText && strings.Contains(c.Text, phrases[locale])
				})
				if active == nil {
					t.Fatalf("%s v%d %q: active text missing %q: %+v", locale, version, filter, phrases[locale], v.Sections[1].Items)
				}
				seg := findViewComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if version < minSegmentedUIVersion {
					if seg != nil {
						t.Fatalf("%s v%d: segmented used below version %d", locale, version, minSegmentedUIVersion)
					}
					for _, suffix := range []string{"all", "in_progress", "unread"} {
						btn := findViewComponent(v, func(c wire.Component) bool {
							return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == progressFilterActionPrefix+suffix
						})
						if btn == nil {
							t.Fatalf("%s v%d: missing button %q", locale, version, suffix)
						}
						if utf8.RuneCountInString(btn.Action.ID) > 128 {
							t.Fatalf("%s v%d: action id too long %q", locale, version, btn.Action.ID)
						}
					}
				} else {
					if seg == nil || seg.Name != "progress" || seg.Action == nil || seg.Action.ID != "progress-filter" {
						t.Fatalf("%s v%d %q: segmented missing: %+v", locale, version, filter, seg)
					}
					if seg.Value == "" {
						t.Fatalf("%s v%d %q: segmented value is empty", locale, version, filter)
					}
					for _, ch := range seg.Choices {
						if utf8.RuneCountInString(ch.Title) > 12 {
							t.Fatalf("%s v%d: choice title over 12 runes: %q", locale, version, ch.Title)
						}
					}
					if filter == "" && seg.Value != progressAllValue {
						t.Fatalf("%s v%d: all sentinel = %q", locale, version, seg.Value)
					}
					if filter != "" && seg.Value != filter {
						t.Fatalf("%s v%d: active value = %q, want %q", locale, version, seg.Value, filter)
					}
				}
				clear := findViewComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == "clear-progress-filter" })
				if (filter != "") != (clear != nil) {
					t.Fatalf("%s v%d %q: clear button presence = %v", locale, version, filter, clear != nil)
				}
			}
		}
	}

	// UIVersion 1 buttons carry the filter in the action id even without Action.Values.
	v1, err := a.page(t.Context(), uiRequestFor("en", 1), pageState{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 1, Action: progressFilterActionPrefix + "unread", State: v1.State,
	}})
	if err != nil || res.View == nil {
		t.Fatalf("v1 unread button: %v %+v", err, res)
	}
	if keys := strings.Join(documentRows(res.View), ","); keys != "document-p0,document-p5" {
		t.Fatalf("v1 unread rows = %s", keys)
	}
	if st := decodeViewState(t, res.View); st.Progress != "unread" {
		t.Fatalf("v1 state = %+v", st)
	}
	// v1 all button restores all rows.
	res, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 1, Action: progressFilterActionPrefix + "all", State: res.View.State,
	}})
	if err != nil || res.View == nil || decodeViewState(t, res.View).Progress != "" || len(documentRows(res.View)) != 6 {
		t.Fatalf("v1 all button: %v %+v", err, res)
	}

	// UIVersion 2-3 segmented components send their own value.
	for _, version := range []int{2, 3} {
		v, err := a.page(t.Context(), uiRequestFor("en", version), pageState{})
		if err != nil {
			t.Fatal(err)
		}
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: version, Action: "progress-filter", State: v.State, Values: map[string]string{"progress": "in_progress"},
		}})
		if err != nil || res.View == nil || len(documentRows(res.View)) != 2 {
			t.Fatalf("v%d segmented filter: %v %+v", version, err, res)
		}
	}

	// Long segmented titles fall back to colon-suffixed buttons.
	longTexts := *textsFor("en")
	longTexts.allProgress = strings.Repeat("A", 13)
	sec := progressFilterSection(uiRequestFor("en", 6), &longTexts, "", 5, 5)
	view := &wire.View{Sections: []wire.Section{sec}}
	if err := wire.CheckView(view); err != nil {
		t.Fatal(err)
	}
	if findViewComponent(view, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
		t.Fatal("segmented used with a title over 12 characters")
	}
	if findViewComponent(view, func(c wire.Component) bool {
		return c.Action != nil && c.Action.ID == progressFilterActionPrefix+"in_progress"
	}) == nil {
		t.Fatal("fallback buttons missing for long title")
	}
}

func TestProgressFilterSparseZeroMatchAndLoadedCapMessages(t *testing.T) {
	allUnread := func(prefix string, n int) []document {
		out := make([]document, 0, n)
		for i := 1; i <= n; i++ {
			out = append(out, document{ID: fmt.Sprintf("%s-%d", prefix, i), Title: fmt.Sprintf("Unread %d", i), ReadingProgress: 0})
		}
		return out
	}
	pages := map[string]listPage{
		"":   {Count: 400, Cursor: "c1", Results: allUnread("p1", 100)},
		"c1": {Count: 400, Cursor: "c2", Results: allUnread("p2", 100)},
		"c2": {Count: 400, Cursor: "c3", Results: allUnread("p3", 100)},
	}
	f := newReaderFixture(t, pages, nil, nil)
	a := f.app()
	r := uiRequestFor("en", 6)
	v, err := a.page(t.Context(), r, pageState{Progress: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if rows := len(documentRows(v)); rows != 0 {
		t.Fatalf("rows = %d, want 0", rows)
	}
	if v.Sections[0].Footer != textsFor("en").progressNoMatchesMore {
		t.Fatalf("sparse footer = %q", v.Sections[0].Footer)
	}
	if strings.Contains(v.Sections[0].Footer, "Only the first") {
		t.Fatal("progress filter was misreported as list truncation")
	}
	if !sectionHasEmpty(v) {
		t.Fatal("missing empty placeholder")
	}
	if v.Sections[0].More == nil {
		t.Fatal("More missing for a normal sparse filtered list")
	}
	v = loadMore(t, a, v)
	if v.Sections[0].Footer != textsFor("en").progressNoMatchesMore || v.Sections[0].More == nil {
		t.Fatalf("second sparse page footer=%q more=%v", v.Sections[0].Footer, v.Sections[0].More != nil)
	}
	v = loadMore(t, a, v)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(v.Sections[0].Footer, "250") || v.Sections[0].Footer != fmt.Sprintf(textsFor("en").progressNoMatchesCap, 250) {
		t.Fatalf("loaded cap sparse footer = %q", v.Sections[0].Footer)
	}
	if strings.Contains(strings.ToLower(v.Sections[0].Footer), "load more") {
		t.Fatalf("cap footer suggested load more without a More control: %q", v.Sections[0].Footer)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More attached at loaded cap")
	}

	// Zero matches without more pages is not reported as truncation.
	f2 := newReaderFixture(t, map[string]listPage{"": {Count: 3, Results: allUnread("only", 3)}}, nil, nil)
	v2, err := f2.app().page(t.Context(), r, pageState{Progress: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v2); err != nil {
		t.Fatal(err)
	}
	if v2.Sections[0].Footer != "" {
		t.Fatalf("no-more zero match footer = %q, want empty", v2.Sections[0].Footer)
	}
	if !sectionHasEmpty(v2) {
		t.Fatal("missing empty placeholder for zero matches")
	}

	// Active filter with matches at the loaded cap reports the loaded total.
	var mixed []document
	for i := 1; i <= 300; i++ {
		progress := 0.0
		if i%2 == 0 {
			progress = 0.5
		}
		mixed = append(mixed, document{ID: fmt.Sprintf("m-%d", i), Title: fmt.Sprintf("Mixed %d", i), ReadingProgress: progress})
	}
	f3 := newReaderFixture(t, map[string]listPage{
		"":   {Count: 300, Cursor: "c1", Results: mixed[:100]},
		"c1": {Count: 300, Cursor: "c2", Results: mixed[100:200]},
		"c2": {Count: 300, Cursor: "c3", Results: mixed[200:]},
	}, nil, nil)
	v3, err := f3.app().page(t.Context(), r, pageState{Progress: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	for v3.Sections[0].More != nil {
		v3 = loadMore(t, f3.app(), v3)
	}
	if err := wire.CheckView(v3); err != nil {
		t.Fatal(err)
	}
	if rows := len(documentRows(v3)); rows != 125 {
		t.Fatalf("mixed filtered rows = %d, want 125", rows)
	}
	if v3.Sections[0].Footer != fmt.Sprintf(textsFor("en").progressLoadedCap, 250) {
		t.Fatalf("loaded cap footer = %q", v3.Sections[0].Footer)
	}
	if strings.Contains(v3.Sections[0].Footer, "125") {
		t.Fatalf("footer used matched count instead of loaded total: %q", v3.Sections[0].Footer)
	}
	if strings.Contains(strings.ToLower(v3.Sections[0].Footer), "load more") {
		t.Fatalf("cap footer suggested load more without a More control: %q", v3.Sections[0].Footer)
	}
}

func TestEncodeStateDegradationAndMoreGuard(t *testing.T) {
	huge := strings.Repeat("x", 20000)
	normal := pageState{Location: "new", Page: 1, Progress: "in_progress", Query: "half"}
	if got := encodeState(normal); got != ext.EncodeState(normal) {
		t.Fatalf("normal state changed: %q", got)
	}
	raw := encodeState(pageState{Location: "new", Query: huge, Progress: "in_progress", Cursor: huge, Page: 2, SaveURL: huge, ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded list state = %d bytes", len(raw))
	}
	var listState pageState
	if err := json.Unmarshal([]byte(raw), &listState); err != nil {
		t.Fatal(err)
	}
	if listState.Location != "new" || listState.Query != "" || listState.Progress != "in_progress" || listState.Cursor != "" || listState.SaveURL != "" || listState.ShowMarkdown {
		t.Fatalf("degraded list state = %+v", listState)
	}
	if err := wire.CheckView(&wire.View{State: raw, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: "ok"}}}}}); err != nil {
		t.Fatal(err)
	}
	// A huge list-only SaveURL is dropped first so the active progress filter survives.
	raw = encodeState(pageState{Location: "later", Progress: "unread", SaveURL: huge, ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded save-url list state = %d bytes", len(raw))
	}
	var saveURLState pageState
	if err := json.Unmarshal([]byte(raw), &saveURLState); err != nil {
		t.Fatal(err)
	}
	if saveURLState.Location != "later" || saveURLState.Progress != "unread" || saveURLState.SaveURL != "" || saveURLState.ShowMarkdown {
		t.Fatalf("save-url degraded state = %+v", saveURLState)
	}

	raw = encodeState(pageState{Mode: "detail", DocumentID: "doc-1", DraftID: huge, Query: huge, Progress: "in_progress", ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded detail state = %d bytes", len(raw))
	}
	var detailState pageState
	if err := json.Unmarshal([]byte(raw), &detailState); err != nil {
		t.Fatal(err)
	}
	if detailState.Mode != "detail" || detailState.DocumentID != "doc-1" || detailState.ShowMarkdown || detailState.Query != "" {
		t.Fatalf("degraded detail state = %+v", detailState)
	}

	raw = encodeState(pageState{Mode: "save", DraftID: huge, Query: huge, ShowMarkdown: true})
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded save state = %d bytes", len(raw))
	}
	var saveState pageState
	if err := json.Unmarshal([]byte(raw), &saveState); err != nil || saveState.Mode != "save" {
		t.Fatalf("degraded save state = %+v err=%v", saveState, err)
	}

	// A review-save URL whose escaped state cannot fit is rejected.
	bigURL := "https://example.com/?q=" + strings.Repeat("&", 4000)
	if _, err := validHTTPURL(bigURL); err != nil {
		t.Fatalf("test URL should be valid: %v", err)
	}
	if _, err := encodeReviewSaveState(pageState{Mode: "review-save", DraftID: "d1", SaveURL: bigURL}); err == nil {
		t.Fatal("oversized review-save state was accepted")
	}
	f := newReaderFixture(t, map[string]listPage{"": {Count: 0}}, nil, nil)
	if _, err := f.app().action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "review-save", State: ext.EncodeState(pageState{Mode: "save", DraftID: "d1"}), Values: map[string]string{"url": bigURL},
	}}); err == nil {
		t.Fatal("review-save action accepted an unfittable URL")
	}

	// A detail state whose DocumentID alone cannot fit falls back to the root
	// state, never to an invalid detail state missing its document ID.
	raw = encodeState(pageState{Mode: "detail", DocumentID: strings.Repeat("d", 30000), DraftID: "d1", Location: "later", Progress: "in_progress", Query: huge})
	if len(raw) > wire.StateMost {
		t.Fatalf("fallback detail state = %d bytes", len(raw))
	}
	var fallback pageState
	if err := json.Unmarshal([]byte(raw), &fallback); err != nil {
		t.Fatal(err)
	}
	if fallback.Mode != "" || fallback.DocumentID != "" || fallback.Location != "later" || fallback.Progress != "" {
		t.Fatalf("detail overflow fallback = %+v, want root state with valid location", fallback)
	}
	fallbackView, err := f.app().render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: raw}})
	if err != nil {
		t.Fatalf("render after detail overflow fallback failed: %v", err)
	}
	if err := wire.CheckView(fallbackView); err != nil {
		t.Fatalf("fallback view CheckView: %v", err)
	}

	// Push state is bounded and valid for readState.
	push := pushSaveState(pageState{Location: "new", Progress: "in_progress", Query: huge, Cursor: huge, Page: 2})
	if push == "" || len(push) > wire.StateMost {
		t.Fatalf("push state len=%d", len(push))
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: push}}); err != nil {
		t.Fatalf("push state rejected by readState: %v (%s)", err, push)
	}
	var pushState pageState
	if err := json.Unmarshal([]byte(push), &pushState); err != nil {
		t.Fatal(err)
	}
	if pushState.Mode != "save" || pushState.Progress != "in_progress" || utf8.RuneCountInString(pushState.Query) > maxQueryChars {
		t.Fatalf("push state = %+v", pushState)
	}
	push2 := pushSaveState(pageState{Location: huge, Progress: huge, Query: huge, Cursor: huge, Page: 99})
	if push2 == "" || len(push2) > wire.StateMost {
		t.Fatalf("sanitized push state len=%d", len(push2))
	}
	var pushState2 pageState
	if err := json.Unmarshal([]byte(push2), &pushState2); err != nil {
		t.Fatal(err)
	}
	if pushState2.Location != "" || pushState2.Progress != "" || pushState2.Cursor != "" || pushState2.Page != 0 || utf8.RuneCountInString(pushState2.Query) > maxQueryChars || pushState2.Mode != "save" {
		t.Fatalf("sanitized push state = %+v", pushState2)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: push2}}); err != nil {
		t.Fatalf("sanitized push state rejected by readState: %v", err)
	}

	// Detail view with ShowMarkdown near the state limit degrades safely.
	item := document{ID: "doc-1", Title: "Long", HTMLContent: "<p>Body</p>", Notes: "note"}
	dv, err := detailViewWithToken(uiRequestFor("en", 6), pageState{
		Mode: "detail", DocumentID: "doc-1", DraftID: "d1", Query: strings.Repeat("q", wire.StateMost), Progress: "in_progress", ShowMarkdown: true,
	}, item, nil, testToken)
	if err != nil {
		t.Fatalf("detail view with huge state: %v", err)
	}
	if err := wire.CheckView(dv); err != nil {
		t.Fatalf("degraded detail view CheckView: %v", err)
	}
	if len(dv.State) > wire.StateMost {
		t.Fatalf("detail view state = %d bytes", len(dv.State))
	}

	// More is mounted only when the complete next-page state fits.
	many := make([]document, 51)
	for i := range many {
		many[i] = document{ID: fmt.Sprintf("doc-%d", i+1), Title: fmt.Sprintf("Doc %d", i+1), ReadingProgress: 0.5}
	}
	f2 := newReaderFixture(t, map[string]listPage{
		"":   {Count: 51, Cursor: "c1", Results: many},
		"c1": {Count: 51, Results: []document{}},
	}, nil, nil)
	a := f2.app()
	normalV, err := a.page(t.Context(), uiRequestFor("en", 6), pageState{Progress: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	if normalV.Sections[0].More == nil {
		t.Fatal("More missing for a normal paginated filtered list")
	}
	moreRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more", State: normalV.State,
	}})
	if err != nil || moreRes.View == nil {
		t.Fatalf("more action: %v %+v", err, moreRes)
	}
	if st := decodeViewState(t, moreRes.View); st.Page != 1 || st.Progress != "in_progress" {
		t.Fatalf("state after more = %+v", st)
	}

	var boundary pageState
	for length := wire.StateMost - 600; length <= wire.StateMost; length++ {
		candidate := pageState{Location: "new", Progress: "in_progress", Query: strings.Repeat("s", length)}
		if raw, ok := encodeStateStrict(candidate); !ok || len(raw) > wire.StateMost {
			break
		}
		next := candidate
		next.Page = 1
		next.Cursor = "c1"
		if raw, ok := encodeStateStrict(next); !ok || len(raw) > wire.StateMost {
			boundary = candidate
			break
		}
	}
	if boundary.Query == "" {
		t.Fatal("could not construct next-page boundary state")
	}
	bv, err := a.page(t.Context(), uiRequestFor("en", 6), boundary)
	if err != nil {
		t.Fatalf("boundary page: %v", err)
	}
	if err := wire.CheckView(bv); err != nil {
		t.Fatalf("boundary view CheckView: %v", err)
	}
	if bv.Sections[0].More != nil {
		t.Fatal("More mounted even though the complete next-page state exceeds the wire limit")
	}
	if len(bv.State) > wire.StateMost {
		t.Fatalf("boundary state = %d bytes", len(bv.State))
	}

	overflowState := pageState{Location: "new", Query: strings.Repeat("s", wire.StateMost)}
	ov, err := a.page(t.Context(), uiRequestFor("en", 6), overflowState)
	if err != nil {
		t.Fatalf("overflow page: %v", err)
	}
	if err := wire.CheckView(ov); err != nil {
		t.Fatalf("overflow view CheckView: %v", err)
	}
	if ov.Sections[0].More != nil {
		t.Fatal("More mounted with an unencodable next state")
	}
	if len(ov.State) > wire.StateMost {
		t.Fatalf("overflow state = %d bytes", len(ov.State))
	}
}
