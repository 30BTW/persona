package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pageFixtureServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []string
	bodies   []string
	entries  []fileEntry
	contents map[string]string
	uploads  []string
}

func newPageFixtureServer(t *testing.T, entries []fileEntry, contents map[string]string) *pageFixtureServer {
	t.Helper()
	f := &pageFixtureServer{entries: entries, contents: contents}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != testUsername || p != testPassword {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
		f.bodies = append(f.bodies, string(body))
		entries := append([]fileEntry(nil), f.entries...)
		contents := map[string]string{}
		for k, v := range f.contents {
			contents[k] = v
		}
		f.mu.Unlock()
		const root = "/remote.php/dav/files/" + testUsername + "/"
		switch {
		case r.Method == "SEARCH" && r.URL.Path == "/remote.php/dav/":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			data, _ := xml.Marshal(multistatus{Responses: entries})
			_, _ = w.Write(data)
		case r.Method == "PROPFIND" && strings.HasPrefix(r.URL.Path, root):
			rel := strings.TrimPrefix(r.URL.Path, root)
			var found *fileEntry
			for i := range entries {
				if strings.TrimPrefix(entries[i].Href, root) == rel {
					found = &entries[i]
					break
				}
			}
			if found == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			data, _ := xml.Marshal(multistatus{Responses: []fileEntry{*found}})
			_, _ = w.Write(data)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, root):
			rel := strings.TrimPrefix(r.URL.Path, root)
			content, ok := contents[rel]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			ct := "text/markdown"
			for _, entry := range entries {
				if strings.TrimPrefix(entry.Href, root) == rel && entry.ContentType != "" {
					ct = entry.ContentType
				}
			}
			w.Header().Set("Content-Type", ct)
			_, _ = w.Write([]byte(content))
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, root):
			f.mu.Lock()
			f.uploads = append(f.uploads, string(body))
			f.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *pageFixtureServer) app() *app {
	return &app{client: newClient(f.srv.URL, testUsername, testPassword), receipts: newWriteStore("")}
}

func (f *pageFixtureServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *pageFixtureServer) recordedBodies() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.bodies...)
}

func pageUIRequest(locale string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version, TZ: "UTC"}}
}

func withPageAction(r *ext.UIRequest, action string, st pageState, values map[string]string) *ext.UIRequest {
	r.Action = action
	r.State = ext.EncodeState(st)
	r.Values = values
	return r
}

func decodePageViewState(t *testing.T, v *wire.View) pageState {
	t.Helper()
	if v == nil || v.State == "" {
		t.Fatal("view carries no state")
	}
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}).DecodeState(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func findPageComponent(v *wire.View, match func(wire.Component) bool) *wire.Component {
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

func countPageComponents(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

func pageRowPaths(section wire.Section) []string {
	var paths []string
	for _, item := range section.Items {
		if item.Type == wire.ComponentRow && item.Action != nil {
			paths = append(paths, item.Action.Values["path"])
		}
	}
	return paths
}

func sampleKindEntries() []fileEntry {
	return []fileEntry{
		digestItem("Notes/a.md", "a.md", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 1, 10),
		digestItem("Notes/b.md", "b.md", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", 2, 10),
		digestItem("Notes/c.txt", "c.txt", "text/plain", "Tue, 10 Nov 2026 10:00:00 GMT", 3, 10),
		digestItem("Notes/d.txt", "d.txt", "application/octet-stream", "Tue, 10 Nov 2026 10:00:00 GMT", 4, 10),
		digestItem("Notes/e.png", "e.png", "image/png", "Tue, 10 Nov 2026 10:00:00 GMT", 5, 10),
		digestItem("Notes/f.pdf", "f.pdf", "application/pdf", "Tue, 10 Nov 2026 10:00:00 GMT", 6, 10),
	}
}

func TestSearchKindFilterSegmentedFiltersLoadedResults(t *testing.T) {
	f := newPageFixtureServer(t, sampleKindEntries(), nil)
	a := f.app()
	r := pageUIRequest("en", 6)
	v, err := a.page(t.Context(), r, pageState{Query: "notes"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sections) != 3 {
		t.Fatalf("sections = %d, want results, kind filter and create", len(v.Sections))
	}
	if got := strings.Join(pageRowPaths(v.Sections[0]), ","); got != "Notes/a.md,Notes/b.md,Notes/c.txt,Notes/d.txt,Notes/e.png,Notes/f.pdf" {
		t.Fatalf("default rows = %s", got)
	}
	if v.Sections[1].Title != "Filter by kind" {
		t.Fatalf("kind section title = %q", v.Sections[1].Title)
	}
	seg := findPageComponent(&wire.View{Sections: []wire.Section{v.Sections[1]}}, func(c wire.Component) bool {
		return c.Type == wire.ComponentSegmented
	})
	if seg == nil || seg.Name != "kind" || seg.Action == nil || seg.Action.ID != "kind" || seg.Value != kindAllValue {
		t.Fatalf("segmented kind filter missing: %+v", v.Sections[1].Items)
	}
	if len(seg.Choices) != 3 || seg.Choices[0].Value != "all" || seg.Choices[1].Value != "markdown" || seg.Choices[2].Value != "text" {
		t.Fatalf("choices = %+v", seg.Choices)
	}
	if findPageComponent(v, func(c wire.Component) bool { return c.Action != nil && c.Action.ID == clearKindAction }) != nil {
		t.Fatal("clear button shown while no kind filter is active")
	}

	act := withPageAction(pageUIRequest("en", 6), "kind", pageState{Query: "notes"}, map[string]string{"kind": "markdown"})
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("kind markdown: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(pageRowPaths(res.View.Sections[0]), ","); got != "Notes/a.md,Notes/b.md" {
		t.Fatalf("markdown rows = %s", got)
	}
	active := findPageComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Kind: Markdown")
	})
	if active == nil || !strings.Contains(active.Text, "2 matching loaded files") {
		t.Fatalf("active kind text missing: %+v", res.View.Sections[1].Items)
	}
	seg = findPageComponent(res.View, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
	if seg == nil || seg.Value != "markdown" {
		t.Fatalf("active segmented value = %+v", seg)
	}
	clear := findPageComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "Clear kind filter"
	})
	if clear == nil || clear.Action == nil || clear.Action.ID != "clear-kind-filter" {
		t.Fatalf("clear kind button missing: %+v", res.View.Sections[1].Items)
	}
	st := decodePageViewState(t, res.View)
	if st.Kind != "markdown" || st.Query != "notes" || len(res.View.State) > wire.StateMost {
		t.Fatalf("state after kind action = %+v (%d bytes)", st, len(res.View.State))
	}

	act = withPageAction(pageUIRequest("en", 6), "kind", pageState{Query: "notes"}, map[string]string{"kind": "text"})
	res, err = a.action(t.Context(), act)
	if err != nil || strings.Join(pageRowPaths(res.View.Sections[0]), ",") != "Notes/c.txt,Notes/d.txt" {
		t.Fatalf("text filter: %+v %v", res, err)
	}

	act = withPageAction(pageUIRequest("en", 6), "kind", pageState{Query: "notes"}, map[string]string{"kind": "all"})
	res, err = a.action(t.Context(), act)
	if err != nil || len(pageRowPaths(res.View.Sections[0])) != 6 || decodePageViewState(t, res.View).Kind != "" {
		t.Fatalf("all filter: %+v %v", res, err)
	}

	act = withPageAction(pageUIRequest("en", 6), clearKindAction, pageState{Query: "notes", Kind: "markdown"}, nil)
	res, err = a.action(t.Context(), act)
	if err != nil || len(pageRowPaths(res.View.Sections[0])) != 6 || decodePageViewState(t, res.View).Kind != "" {
		t.Fatalf("clear kind filter: %+v %v", res, err)
	}

	act = withPageAction(pageUIRequest("en", 6), "kind:markdown", pageState{Query: "notes"}, nil)
	res, err = a.action(t.Context(), act)
	if err != nil || strings.Join(pageRowPaths(res.View.Sections[0]), ",") != "Notes/a.md,Notes/b.md" {
		t.Fatalf("colon kind action: %+v %v", res, err)
	}
	act = withPageAction(pageUIRequest("en", 6), "kind:markdown", pageState{Query: "notes"}, map[string]string{"kind": "text"})
	if _, err := a.action(t.Context(), act); err == nil {
		t.Fatal("mismatched kind action values accepted")
	}
	act = withPageAction(pageUIRequest("en", 6), "kind", pageState{Query: "notes"}, map[string]string{"kind": ""})
	res, err = a.action(t.Context(), act)
	if err != nil || len(pageRowPaths(res.View.Sections[0])) != 6 {
		t.Fatalf("empty kind action should clear: %+v %v", res, err)
	}
	for _, bad := range []string{"other", " ", "MARKDOWN", "markdown ", "\u202e", "image"} {
		act := withPageAction(pageUIRequest("en", 6), "kind", pageState{Query: "notes"}, map[string]string{"kind": bad})
		if _, err := a.action(t.Context(), act); err == nil {
			t.Fatalf("accepted invalid kind action %q", bad)
		}
	}
	for _, badAction := range []string{"kind:", "kind: ", "kind:other", "kind:\u202e"} {
		if _, err := a.action(t.Context(), withPageAction(pageUIRequest("en", 6), badAction, pageState{Query: "notes"}, nil)); err == nil {
			t.Fatalf("accepted invalid prefixed kind action %q", badAction)
		}
	}

	search := withPageAction(pageUIRequest("en", 6), "search", pageState{Query: "notes", Kind: "markdown"}, map[string]string{"q": "notes"})
	res, err = a.action(t.Context(), search)
	if err != nil || decodePageViewState(t, res.View).Kind != "" {
		t.Fatalf("search did not reset kind: %+v %v", res, err)
	}

	// Kind filter actions are rejected outside the search results view.
	for _, st := range []pageState{
		{Mode: "detail", Path: "Notes/a.md"},
		{Mode: "create", DraftID: "d1"},
		{Mode: "review-create", DraftID: "d1", Path: "Notes/a.md", Text: "ok"},
	} {
		for _, action := range []string{"kind", "kind:markdown", clearKindAction} {
			req := withPageAction(pageUIRequest("en", 6), action, st, map[string]string{"kind": "markdown"})
			if _, err := a.action(t.Context(), req); err == nil {
				t.Fatalf("%s accepted in mode %q", action, st.Mode)
			}
		}
	}

	requests := f.recorded()
	if len(requests) == 0 {
		t.Fatal("kind filter test made no requests")
	}
	for _, req := range requests {
		if !strings.HasPrefix(req, "SEARCH /remote.php/dav/") {
			t.Fatalf("kind filter made a non-SEARCH request %q", req)
		}
	}

	// Page state validation accepts all/markdown/text and rejects other values.
	for _, valid := range []struct{ in, want string }{{"", ""}, {"all", ""}, {"markdown", "markdown"}, {"text", "text"}} {
		raw, _ := json.Marshal(map[string]string{"q": "notes", "k": valid.in})
		st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(raw)}})
		if err != nil || st.Kind != valid.want {
			t.Fatalf("readState kind %q = %+v, %v", valid.in, st, err)
		}
	}
	for _, bad := range []string{"other", "MARKDOWN", "markdown ", "\u202e", "image"} {
		raw, _ := json.Marshal(map[string]string{"q": "notes", "k": bad})
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: string(raw)}}); err == nil {
			t.Fatalf("readState accepted kind %q", bad)
		}
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: `{"q":"notes","x":"yes"}`}}); err == nil {
		t.Fatal("readState accepted non-boolean markdown toggle")
	}
}

func TestSearchKindFilterSurvivesDetailAndBack(t *testing.T) {
	contents := map[string]string{"Notes/a.md": "# A\n\nbody"}
	f := newPageFixtureServer(t, sampleKindEntries(), contents)
	a := f.app()
	filtered := pageState{Query: "notes", Kind: "markdown"}
	detail := withPageAction(pageUIRequest("en", 6), "detail", filtered, map[string]string{"path": "Notes/a.md"})
	res, err := a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st := decodePageViewState(t, res.View)
	if st.Mode != "detail" || st.Path != "Notes/a.md" || st.Query != "notes" || st.Kind != "markdown" || st.ShowMarkdown {
		t.Fatalf("detail state = %+v", st)
	}
	back := withPageAction(pageUIRequest("en", 6), "back", st, nil)
	res, err = a.action(t.Context(), back)
	if err != nil || res.View == nil {
		t.Fatalf("back action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(pageRowPaths(res.View.Sections[0]), ","); got != "Notes/a.md,Notes/b.md" {
		t.Fatalf("filter lost after back: %s", got)
	}
	if findPageComponent(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Kind: Markdown")
	}) == nil {
		t.Fatal("active kind missing after back")
	}
	st = decodePageViewState(t, res.View)
	if st.Query != "notes" || st.Kind != "markdown" || st.Mode != "" {
		t.Fatalf("state after back = %+v", st)
	}
	// Entering detail resets an open Markdown excerpt toggle.
	entered := withPageAction(pageUIRequest("en", 6), "detail", pageState{Query: "notes", Kind: "markdown", ShowMarkdown: true}, map[string]string{"path": "Notes/a.md"})
	res, err = a.action(t.Context(), entered)
	if err != nil || decodePageViewState(t, res.View).ShowMarkdown {
		t.Fatalf("detail did not reset Markdown toggle: %+v %v", res, err)
	}
}

func TestSearchKindFilterUIVersionsAndLocalization(t *testing.T) {
	f := newPageFixtureServer(t, sampleKindEntries(), nil)
	a := f.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			for _, kind := range []string{"", "markdown"} {
				v, err := a.page(t.Context(), pageUIRequest(locale, version), pageState{Query: "notes", Kind: kind})
				if err != nil {
					t.Fatalf("%s v%d %q: %v", locale, version, kind, err)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("%s v%d %q CheckView: %v", locale, version, kind, err)
				}
				if n := countPageComponents(v); n > 300 {
					t.Fatalf("%s v%d %q: %d components", locale, version, kind, n)
				}
				if len(v.State) > wire.StateMost {
					t.Fatalf("%s v%d state %d bytes", locale, version, len(v.State))
				}
				for _, s := range v.Sections {
					checkNoRawDigestPlaceholder(t, locale, version, s.Title)
					checkNoRawDigestPlaceholder(t, locale, version, s.Footer)
					for _, item := range s.Items {
						checkNoRawDigestPlaceholder(t, locale, version, item.Title)
						checkNoRawDigestPlaceholder(t, locale, version, item.Text)
						checkNoRawDigestPlaceholder(t, locale, version, item.Subtitle)
						for _, ch := range item.Choices {
							checkNoRawDigestPlaceholder(t, locale, version, ch.Title)
						}
					}
				}
				seg := findPageComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
				if version >= minSegmentedUIVersion {
					if seg == nil || seg.Name != "kind" || seg.Action == nil || seg.Action.ID != "kind" {
						t.Fatalf("%s v%d: segmented kind filter missing: %+v", locale, version, v.Sections)
					}
					wantTitles := []string{tx.allKinds, tx.kindMarkdown, tx.kindText}
					for i, ch := range seg.Choices {
						if ch.Title != wantTitles[i] || len([]rune(ch.Title)) > 12 {
							t.Fatalf("%s v%d choice %d = %+v, want %q", locale, version, i, ch, wantTitles[i])
						}
					}
					wantValue := kindAllValue
					if kind != "" {
						wantValue = kind
					}
					if seg.Value != wantValue {
						t.Fatalf("%s v%d segmented value = %q, want %q", locale, version, seg.Value, wantValue)
					}
					if findPageComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Action != nil &&
							(c.Action.ID == "kind" || strings.HasPrefix(c.Action.ID, kindActionPrefix))
					}) != nil {
						t.Fatalf("%s v%d used kind buttons with segmented", locale, version)
					}
				} else {
					if seg != nil {
						t.Fatalf("%s v%d used segmented below UI version %d", locale, version, minSegmentedUIVersion)
					}
					btn := findPageComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Title == tx.kindMarkdown && c.Action != nil
					})
					if btn == nil || btn.Action.ID != kindActionPrefix+"markdown" {
						t.Fatalf("%s v%d markdown button = %+v", locale, version, btn)
					}
				}
				if kind != "" {
					active := findPageComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentText && strings.Contains(c.Text, tx.kindMarkdown) && strings.Contains(c.Text, "2")
					})
					if active == nil || active.Text != fmt.Sprintf(tx.activeKind, tx.kindMarkdown, 2) {
						t.Fatalf("%s v%d active kind text = %+v, want %q", locale, version, active, fmt.Sprintf(tx.activeKind, tx.kindMarkdown, 2))
					}
					clear := findPageComponent(v, func(c wire.Component) bool {
						return c.Type == wire.ComponentButton && c.Title == tx.clearKind
					})
					if clear == nil || clear.Action == nil || clear.Action.ID != clearKindAction {
						t.Fatalf("%s v%d clear kind button = %+v", locale, version, clear)
					}
				}
			}
		}
	}

	// UI version 1 buttons work without Action.Values.
	v, err := a.page(t.Context(), pageUIRequest("en", 1), pageState{Query: "notes"})
	if err != nil {
		t.Fatal(err)
	}
	btn := findPageComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Title == "Markdown" && c.Action != nil
	})
	if btn == nil || btn.Action.ID != "kind:markdown" {
		t.Fatalf("v1 markdown button = %+v", btn)
	}
	res, err := a.action(t.Context(), withPageAction(pageUIRequest("en", 1), btn.Action.ID, pageState{Query: "notes"}, nil))
	if err != nil || res.View == nil {
		t.Fatalf("v1 button action: %v", err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(pageRowPaths(res.View.Sections[0]), ","); got != "Notes/a.md,Notes/b.md" {
		t.Fatalf("v1 markdown rows = %s", got)
	}
	if decodePageViewState(t, res.View).Kind != "markdown" {
		t.Fatal("v1 button did not set kind")
	}
	res, err = a.action(t.Context(), withPageAction(pageUIRequest("en", 1), clearKindAction, decodePageViewState(t, res.View), nil))
	if err != nil || len(pageRowPaths(res.View.Sections[0])) != 6 || decodePageViewState(t, res.View).Kind != "" {
		t.Fatalf("v1 clear: %+v %v", res, err)
	}

	// Exactly 12 runes still fit the segmented control; 13 fall back to buttons.
	twelve := *textsFor("en")
	twelve.kindMarkdown = strings.Repeat("x", 12)
	sec12 := buildKindSection(pageUIRequest("en", 6), &twelve, "", 3)
	if findPageComponent(&wire.View{Sections: []wire.Section{*sec12}}, func(c wire.Component) bool {
		return c.Type == wire.ComponentSegmented
	}) == nil {
		t.Fatalf("12-rune choice did not use segmented: %+v", sec12.Items)
	}
	long := *textsFor("en")
	long.kindMarkdown = strings.Repeat("长", 13)
	sec := buildKindSection(pageUIRequest("en", 6), &long, "", 3)
	if findPageComponent(&wire.View{Sections: []wire.Section{*sec}}, func(c wire.Component) bool {
		return c.Type == wire.ComponentSegmented
	}) != nil {
		t.Fatalf("segmented used with a title over 12 runes: %+v", sec.Items)
	}
	modernBtn := findPageComponent(&wire.View{Sections: []wire.Section{*sec}}, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.Values["kind"] == "markdown"
	})
	if modernBtn == nil || modernBtn.Action.ID != "kind" {
		t.Fatalf("modern fallback button = %+v", modernBtn)
	}
	oldSec := buildKindSection(pageUIRequest("en", 3), &long, "", 3)
	oldBtn := findPageComponent(&wire.View{Sections: []wire.Section{*oldSec}}, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "kind:markdown"
	})
	if oldBtn == nil {
		t.Fatalf("old fallback button missing: %+v", oldSec.Items)
	}
}

func checkNoRawDigestPlaceholder(t *testing.T, locale string, version int, s string) {
	t.Helper()
	if strings.Contains(s, "%!") || strings.Contains(s, "%d") || strings.Contains(s, "%s") {
		t.Fatalf("%s v%d has unformatted placeholder: %q", locale, version, s)
	}
}

func TestSearchKindFilterFooterTruncationAndStateBounds(t *testing.T) {
	f := newPageFixtureServer(t, sampleKindEntries(), nil)
	a := f.app()
	v, err := a.page(t.Context(), pageUIRequest("en", 6), pageState{Query: "notes", Kind: "markdown"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("kind filter reported truncation: %q", v.Sections[0].Footer)
	}

	makeEntries := func(markdown, text int) []fileEntry {
		entries := make([]fileEntry, 0, markdown+text)
		for i := 0; i < markdown; i++ {
			entries = append(entries, digestItem(fmt.Sprintf("Notes/md-%03d.md", i), "md", "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", int64(i+1), 10))
		}
		for i := 0; i < text; i++ {
			entries = append(entries, digestItem(fmt.Sprintf("Notes/txt-%03d.txt", i), "txt", "text/plain", "Tue, 10 Nov 2026 10:00:00 GMT", int64(markdown+i+1), 10))
		}
		return entries
	}

	f300 := newPageFixtureServer(t, makeEntries(100, 200), nil)
	a300 := f300.app()
	for _, tc := range []struct {
		kind       string
		wantRows   int
		wantFooter bool
	}{
		{"", 250, true},
		{"markdown", 100, false},
		{"text", 200, false},
	} {
		v, err := a300.page(t.Context(), pageUIRequest("en", 6), pageState{Query: "notes", Kind: tc.kind})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		rows := len(pageRowPaths(v.Sections[0]))
		if rows != tc.wantRows {
			t.Fatalf("kind %q rows = %d, want %d", tc.kind, rows, tc.wantRows)
		}
		hasFooter := v.Sections[0].Footer != ""
		if hasFooter != tc.wantFooter {
			t.Fatalf("kind %q footer = %q, want present=%v", tc.kind, v.Sections[0].Footer, tc.wantFooter)
		}
		if tc.wantFooter {
			want := fmt.Sprintf(textsFor("en").listTruncated, 250)
			if v.Sections[0].Footer != want {
				t.Fatalf("footer = %q, want %q", v.Sections[0].Footer, want)
			}
		}
		if n := countPageComponents(v); n > 300 {
			t.Fatalf("kind %q: %d components", tc.kind, n)
		}
	}

	fAll := newPageFixtureServer(t, makeEntries(300, 0), nil)
	v, err = fAll.app().page(t.Context(), pageUIRequest("en", 6), pageState{Query: "notes", Kind: "markdown"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(pageRowPaths(v.Sections[0])) != 250 || v.Sections[0].Footer == "" {
		t.Fatalf("filtered matching rows over cap must disclose truncation: rows=%d footer=%q", len(pageRowPaths(v.Sections[0])), v.Sections[0].Footer)
	}

	// Sample text kind shows both text rows in Japanese, and a fixture without
	// text files shows the localized empty state.
	v, err = a.page(t.Context(), pageUIRequest("ja", 6), pageState{Query: "notes", Kind: "text"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(pageRowPaths(v.Sections[0])) != 2 {
		t.Fatalf("ja text rows = %d", len(pageRowPaths(v.Sections[0])))
	}
	noText := newPageFixtureServer(t, sampleKindEntries()[:2], nil)
	v, err = noText.app().page(t.Context(), pageUIRequest("ja", 6), pageState{Query: "notes", Kind: "text"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if findPageComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentEmpty && c.Title == textsFor("ja").noKindFiles
	}) == nil {
		t.Fatalf("localized empty kind state missing: %+v", v.Sections[0].Items)
	}

	// Oversized state degrades within StateMost, and detail state with maximum
	// query and path stays within the limit.
	huge := strings.Repeat("x", 20000)
	if raw := encodePageState(pageState{Mode: "detail", Query: huge, Path: huge, Kind: "markdown", ShowMarkdown: true}); len(raw) > wire.StateMost {
		t.Fatalf("degraded state = %d bytes", len(raw))
	}
	longPath := "Notes/" + strings.Repeat("a", 480) + ".md"
	clean := pageState{Mode: "detail", Query: strings.Repeat("字", 100), Path: longPath, Kind: "markdown", ShowMarkdown: true}
	raw := encodePageState(clean)
	if len(raw) > wire.StateMost {
		t.Fatalf("detail state = %d bytes", len(raw))
	}
	check := &wire.View{State: raw, Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: "ok"}}}}}
	if err := wire.CheckView(check); err != nil {
		t.Fatal(err)
	}
	var decoded pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&decoded); err != nil || decoded.Kind != "markdown" || !decoded.ShowMarkdown {
		t.Fatalf("decoded detail state = %+v, %v", decoded, err)
	}
}

func TestPageKindFilterConcurrentRenderAndActions(t *testing.T) {
	f := newPageFixtureServer(t, sampleKindEntries(), map[string]string{"Notes/a.md": "content"})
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
				r := pageUIRequest([]string{"en", "zh-Hans", "ja"}[i%3], 1+((i+j)%6))
				switch (i + j) % 3 {
				case 0:
					if _, err := a.page(ctx, r, pageState{Query: "notes", Kind: "markdown"}); err != nil {
						errs <- err
						return
					}
				case 1:
					act := withPageAction(r, "kind", pageState{Query: "notes"}, map[string]string{"kind": "text"})
					if res, err := a.action(ctx, act); err != nil || res.View == nil {
						errs <- fmt.Errorf("kind action: %v", err)
						return
					}
				case 2:
					if _, err := a.page(ctx, r, pageState{Mode: "detail", Path: "Notes/a.md", Query: "notes", Kind: "markdown", ShowMarkdown: true}); err != nil {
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

func TestSearchRowsUsePushOnUIVersion3AndKeepDetailState(t *testing.T) {
	f := newPageFixtureServer(t, sampleKindEntries(), map[string]string{"Notes/a.md": "body"})
	a := f.app()
	for _, kind := range []string{"", "markdown"} {
		v, err := a.page(t.Context(), pageUIRequest("en", 3), pageState{Query: "notes", Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		row := findPageComponent(v, func(c wire.Component) bool {
			return c.Type == wire.ComponentRow && c.Action != nil && c.Action.Values["path"] == "Notes/a.md"
		})
		if row == nil || row.Action.ID != "detail" || row.Action.Push == nil {
			t.Fatalf("v3 row action = %+v", row)
		}
		var pushed pageState
		if err := (&ext.UIRequest{UIParams: wire.UIParams{State: row.Action.Push.State}}).DecodeState(&pushed); err != nil {
			t.Fatalf("v3 push state: %v", err)
		}
		if pushed.Mode != "detail" || pushed.Path != "Notes/a.md" || pushed.Query != "notes" || pushed.Kind != kind {
			t.Fatalf("v3 pushed state = %+v", pushed)
		}
		detail, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, State: row.Action.Push.State}})
		if err != nil || detail == nil {
			t.Fatalf("v3 pushed detail render: %v", err)
		}
		if err := wire.CheckView(detail); err != nil {
			t.Fatal(err)
		}
		back := withPageAction(pageUIRequest("en", 3), "back", pushed, nil)
		res, err := a.action(t.Context(), back)
		if err != nil || res.View == nil {
			t.Fatalf("v3 back: %v", err)
		}
		if st := decodePageViewState(t, res.View); st.Query != "notes" || st.Kind != kind {
			t.Fatalf("v3 back state = %+v", st)
		}
	}
	// Version 4 and newer keep the plain detail action without a pushed page.
	v, err := a.page(t.Context(), pageUIRequest("en", 4), pageState{Query: "notes"})
	if err != nil {
		t.Fatal(err)
	}
	row := findPageComponent(v, func(c wire.Component) bool { return c.Type == wire.ComponentRow })
	if row == nil || row.Action == nil || row.Action.Push != nil || row.Action.ID != "detail" {
		t.Fatalf("v4 row action = %+v", row)
	}
}

func TestSearchRowsHideSecretBearingPathsAndMetadata(t *testing.T) {
	secretPath := "Notes/secret-" + testPassword + ".md"
	entries := []fileEntry{
		digestItem("Notes/ok.md", "ok.md", "text/markdown", "Tue, 11 Nov 2026 11:11:11 GMT", 1, 7),
		digestItem(secretPath, "visible name", "text/markdown", "Tue, 11 Nov 2026 11:11:11 GMT", 2, 7),
		digestItem("Notes/display.md", "name "+testPassword, "text/markdown", "Tue, 11 Nov 2026 11:11:11 GMT", 3, 7),
	}
	f := newPageFixtureServer(t, entries, map[string]string{"Notes/ok.md": "ok", secretPath: "secret", "Notes/display.md": "display"})
	a := f.app()
	v, err := a.page(t.Context(), pageUIRequest("en", 6), pageState{Query: "notes"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	rows := pageRowPaths(v.Sections[0])
	if strings.Join(rows, ",") != "Notes/ok.md,Notes/display.md" {
		t.Fatalf("secret path was not skipped: %v", rows)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), testPassword) {
		t.Fatalf("search view leaked configured password: %s", raw)
	}
	for _, action := range []*ext.UIRequest{
		withPageAction(pageUIRequest("en", 6), "detail", pageState{Query: "notes"}, map[string]string{"path": secretPath}),
	} {
		if _, err := a.action(t.Context(), action); err == nil {
			t.Fatal("detail action accepted secret-bearing path")
		}
	}
	if _, err := a.page(t.Context(), pageUIRequest("en", 6), pageState{Mode: "detail", Path: secretPath}); err == nil {
		t.Fatal("detail page accepted secret-bearing path")
	}

	// Metadata size strings are redacted too.
	item := fileEntry{ContentType: "text/plain", ContentLength: 10, LastModified: "Tue, 11 Nov 2026 11:11:11 GMT"}
	meta := fileMetadataRedacted(item, "reader", "10")
	if strings.Contains(meta, "10") || !strings.Contains(meta, "[REDACTED]") {
		t.Fatalf("metadata leaked numeric password: %q", meta)
	}
}

func TestFileTitleFallbackIsLocalized(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		if got := fileTitleFor(tx, "\u200b", "\u200b"); got != tx.fileFallback {
			t.Fatalf("%s fallback title = %q, want %q", locale, got, tx.fileFallback)
		}
	}
	if textsFor("zh-Hans").fileFallback != "文件" || textsFor("ja").fileFallback != "ファイル" || textsFor("en").fileFallback != "File" {
		t.Fatal("localized file fallback labels changed")
	}
	// The detail view uses the localized fallback too.
	req := pageUIRequest("ja", 6)
	v := detailView(req, pageState{Mode: "detail", Path: "\u200b"}, fileEntry{ContentType: "text/markdown"}, []byte("body"))
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Title != "ファイル" {
		t.Fatalf("ja detail fallback title = %q", v.Title)
	}
}

func TestSearchSendsRawQueryAndStoresRedactedCopy(t *testing.T) {
	f := newDigestFixtureServer(t, sampleKindEntries())
	a := f.app()
	query := "notes " + testPassword
	act := withPageAction(pageUIRequest("en", 6), "search", pageState{}, map[string]string{"q": query})
	res, err := a.action(t.Context(), act)
	if err != nil || res.View == nil {
		t.Fatalf("search action: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	_, bodies := f.recorded()
	if len(bodies) != 1 || !strings.Contains(bodies[0], "notes "+testPassword) || strings.Contains(bodies[0], "[REDACTED]") {
		t.Fatalf("SEARCH did not use the raw query: %v", bodies)
	}
	raw, _ := json.Marshal(res.View)
	if strings.Contains(string(raw), testPassword) {
		t.Fatalf("view leaked configured password: %s", raw)
	}
	if res.View.Search == nil || !strings.Contains(res.View.Search.Value, "[REDACTED]") {
		t.Fatalf("display query was not redacted: %+v", res.View.Search)
	}
	st := decodePageViewState(t, res.View)
	if st.Query != "" || st.QueryRef == "" || validQueryRef(st.QueryRef) != nil {
		t.Fatalf("stored query should use an opaque reference: %+v", st)
	}
	if strings.Contains(res.View.State, testPassword) || strings.Contains(res.View.State, "[REDACTED]") {
		t.Fatalf("state leaked the raw query or redacted placeholder: %s", res.View.State)
	}
}

func TestSearchQueryRefRoundTripThroughKindDetailAndBack(t *testing.T) {
	clearProxyEnv(t)
	f := newPageFixtureServer(t, sampleKindEntries(), map[string]string{"Notes/a.md": "# A\n\nbody"})
	a := f.app()
	rawQuery := "notes " + testPassword
	search := withPageAction(pageUIRequest("en", 6), "search", pageState{}, map[string]string{"q": rawQuery})
	res, err := a.action(t.Context(), search)
	if err != nil || res.View == nil {
		t.Fatalf("search: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st := decodePageViewState(t, res.View)
	if st.Query != "" || st.QueryRef == "" {
		t.Fatalf("search state = %+v", st)
	}
	if strings.Contains(res.View.State, testPassword) || strings.Contains(res.View.State, "[REDACTED]") {
		t.Fatalf("search state leaked: %s", res.View.State)
	}
	if res.View.Search == nil || !strings.Contains(res.View.Search.Value, "[REDACTED]") || strings.Contains(res.View.Search.Value, testPassword) {
		t.Fatalf("search display = %+v", res.View.Search)
	}
	ref := st.QueryRef

	kind := withPageAction(pageUIRequest("en", 6), "kind", st, map[string]string{"kind": "markdown"})
	res, err = a.action(t.Context(), kind)
	if err != nil || res.View == nil {
		t.Fatalf("kind filter: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(pageRowPaths(res.View.Sections[0]), ","); got != "Notes/a.md,Notes/b.md" {
		t.Fatalf("kind rows = %s", got)
	}
	st = decodePageViewState(t, res.View)
	if st.QueryRef != ref || st.Kind != "markdown" || st.Query != "" {
		t.Fatalf("kind state = %+v", st)
	}
	if strings.Contains(res.View.State, testPassword) || strings.Contains(res.View.State, "[REDACTED]") {
		t.Fatalf("kind state leaked: %s", res.View.State)
	}
	if res.View.Search == nil || !strings.Contains(res.View.Search.Value, "[REDACTED]") {
		t.Fatalf("kind display query = %+v", res.View.Search)
	}
	bodies := f.recordedBodies()
	lastSearch := ""
	for i := len(bodies) - 1; i >= 0; i-- {
		if strings.Contains(bodies[i], "<d:searchrequest") {
			lastSearch = bodies[i]
			break
		}
	}
	if !strings.Contains(lastSearch, rawQuery) || strings.Contains(lastSearch, "[REDACTED]") {
		t.Fatalf("kind filter did not search raw query: %q", lastSearch)
	}

	detail := withPageAction(pageUIRequest("en", 6), "detail", st, map[string]string{"path": "Notes/a.md"})
	res, err = a.action(t.Context(), detail)
	if err != nil || res.View == nil {
		t.Fatalf("detail: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	st = decodePageViewState(t, res.View)
	if st.Mode != "detail" || st.Path != "Notes/a.md" || st.QueryRef != ref || st.Query != "" || st.Kind != "markdown" {
		t.Fatalf("detail state = %+v", st)
	}
	if strings.Contains(res.View.State, testPassword) || strings.Contains(res.View.State, "[REDACTED]") {
		t.Fatalf("detail state leaked: %s", res.View.State)
	}

	back := withPageAction(pageUIRequest("en", 6), "back", st, nil)
	res, err = a.action(t.Context(), back)
	if err != nil || res.View == nil {
		t.Fatalf("back: %+v %v", res, err)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(pageRowPaths(res.View.Sections[0]), ","); got != "Notes/a.md,Notes/b.md" {
		t.Fatalf("back rows = %s", got)
	}
	st = decodePageViewState(t, res.View)
	if st.QueryRef != ref || st.Kind != "markdown" || st.Query != "" || st.Mode != "" {
		t.Fatalf("back state = %+v", st)
	}
	if strings.Contains(res.View.State, testPassword) || strings.Contains(res.View.State, "[REDACTED]") {
		t.Fatalf("back state leaked: %s", res.View.State)
	}
	bodies = f.recordedBodies()
	lastSearch = ""
	for i := len(bodies) - 1; i >= 0; i-- {
		if strings.Contains(bodies[i], "<d:searchrequest") {
			lastSearch = bodies[i]
			break
		}
	}
	if !strings.Contains(lastSearch, rawQuery) || strings.Contains(lastSearch, "[REDACTED]") {
		t.Fatalf("back did not search raw query: %q", lastSearch)
	}
}

func TestSearchQueryRefEvictedOrMissingFallsBackEmpty(t *testing.T) {
	clearProxyEnv(t)
	f := newPageFixtureServer(t, sampleKindEntries(), nil)
	a := f.app()
	search := withPageAction(pageUIRequest("en", 6), "search", pageState{}, map[string]string{"q": "notes " + testPassword})
	res, err := a.action(t.Context(), search)
	if err != nil || res.View == nil {
		t.Fatalf("search: %+v %v", res, err)
	}
	st := decodePageViewState(t, res.View)
	if st.QueryRef == "" {
		t.Fatalf("search state has no ref: %+v", st)
	}
	before := len(f.recorded())
	a.mu.Lock()
	a.queryRefs, a.queryRefOrder = nil, nil
	a.mu.Unlock()
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: res.View.State}})
	if err != nil {
		t.Fatalf("render with evicted ref: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if after := len(f.recorded()); after != before {
		t.Fatalf("evicted ref made %d new requests", after-before)
	}
	for _, body := range f.recordedBodies() {
		if strings.Contains(body, "[REDACTED]") {
			t.Fatalf("SEARCH used a redacted placeholder: %q", body)
		}
	}
	fallback := decodePageViewState(t, v)
	if fallback.Query != "" || fallback.QueryRef != "" || fallback.Kind != "" {
		t.Fatalf("fallback state = %+v", fallback)
	}
	if findPageComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentEmpty && c.Title == textsFor("en").searchHint
	}) == nil {
		t.Fatalf("fallback empty state missing: %+v", v.Sections)
	}
	if v.Search == nil || v.Search.Value != "" {
		t.Fatalf("fallback search value = %+v", v.Search)
	}
}

func TestSearchQueryRefTableIsBoundedAndConcurrentSafe(t *testing.T) {
	a := newApp()
	refs := make([]string, maxQueryRefs+5)
	for i := range refs {
		refs[i] = a.rememberQuery(fmt.Sprintf("notes secret-%d", i))
	}
	a.mu.RLock()
	tableLen := len(a.queryRefs)
	a.mu.RUnlock()
	if tableLen > maxQueryRefs || tableLen != maxQueryRefs {
		t.Fatalf("query ref table size = %d, want %d", tableLen, maxQueryRefs)
	}
	if _, ok := a.lookupQuery(refs[0]); ok {
		t.Fatal("oldest query ref was not evicted")
	}
	if raw, ok := a.lookupQuery(refs[len(refs)-1]); !ok || !strings.HasPrefix(raw, "notes secret-") {
		t.Fatalf("newest query ref = %q, %v", raw, ok)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for g := range 8 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range 40 {
				if ctx.Err() != nil {
					return
				}
				ref := a.rememberQuery(fmt.Sprintf("notes concurrent-%d-%d", g, i))
				if raw, ok := a.lookupQuery(ref); !ok || !strings.Contains(raw, "notes concurrent-") {
					errs <- fmt.Errorf("concurrent lookup failed for %q", ref)
					return
				}
				a.mu.RLock()
				n := len(a.queryRefs)
				a.mu.RUnlock()
				if n > maxQueryRefs {
					errs <- fmt.Errorf("table grew to %d", n)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestSearchRefusesRedactedPlaceholderQueryInState(t *testing.T) {
	clearProxyEnv(t)
	f := newPageFixtureServer(t, sampleKindEntries(), nil)
	a := f.app()
	legacy := ext.EncodeState(pageState{Query: "[REDACTED]"})
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: legacy}})
	if err != nil {
		t.Fatalf("render legacy placeholder state: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if len(f.recorded()) != 0 {
		t.Fatalf("legacy placeholder state made requests: %v", f.recorded())
	}
	if findPageComponent(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentEmpty && c.Title == textsFor("en").searchHint
	}) == nil {
		t.Fatalf("legacy placeholder did not fall back to empty state: %+v", v.Sections)
	}
}

func TestCommonFilenameProseIsNotRedactedOrDropped(t *testing.T) {
	clearProxyEnv(t)
	paths := []string{
		"Notes/Basic guide.md",
		"Notes/Basic readme.txt",
		"Notes/Basic setup-guide",
		"Notes/Basic notes/plan.md",
	}
	entries := make([]fileEntry, 0, len(paths))
	contents := map[string]string{}
	for i, p := range paths {
		entries = append(entries, digestItem(p, p[strings.LastIndexByte(p, '/')+1:], "text/markdown", "Tue, 10 Nov 2026 10:00:00 GMT", int64(i+1), 10))
		contents[p] = "body of " + p
		if got := redactSecrets(p, testUsername, testPassword); got != p {
			t.Fatalf("path %q was redacted to %q", p, got)
		}
		if got := redactInline(p, testUsername, testPassword); got != p {
			t.Fatalf("inline path %q was redacted to %q", p, got)
		}
	}
	f := newPageFixtureServer(t, entries, contents)
	a := f.app()
	v, err := a.page(t.Context(), pageUIRequest("en", 6), pageState{Query: "notes"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(pageRowPaths(v.Sections[0]), ","); got != strings.Join(paths, ",") {
		t.Fatalf("common filename rows were dropped or changed: %s", got)
	}
	for _, p := range paths {
		detail := withPageAction(pageUIRequest("en", 6), "detail", pageState{Query: "notes"}, map[string]string{"path": p})
		res, err := a.action(t.Context(), detail)
		if err != nil || res.View == nil {
			t.Fatalf("detail action for %q: %+v %v", p, res, err)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("detail CheckView for %q: %v", p, err)
		}
		if st := decodePageViewState(t, res.View); st.Path != p || st.Mode != "detail" {
			t.Fatalf("detail state for %q = %+v", p, st)
		}
		if _, err := a.page(t.Context(), pageUIRequest("en", 6), pageState{Mode: "detail", Path: p}); err != nil {
			t.Fatalf("direct detail page for %q: %v", p, err)
		}
	}
}

func TestPageStateQueryRefValidationAndDegradation(t *testing.T) {
	valid := []string{
		`{"q":"notes"}`,
		`{"r":"0123456789abcdef"}`,
		`{"qr":"0123456789abcdef"}`,
		`{"m":"detail","p":"Notes/a.md","r":"0123456789abcdef","k":"markdown"}`,
	}
	for _, raw := range valid {
		st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}})
		if err != nil {
			t.Fatalf("readState(%s): %v", raw, err)
		}
		if strings.Contains(raw, `"qr"`) && st.QueryRef != "0123456789abcdef" {
			t.Fatalf("qr alias not normalized: %+v", st)
		}
	}
	invalid := []string{
		`{"q":"notes","r":"0123456789abcdef"}`,
		`{"r":"bad\u202e"}`,
		`{"r":"` + strings.Repeat("a", maxQueryRefBytes+1) + `"}`,
		`{"r":" leading"}`,
		`{"r":"a","qr":"b"}`,
	}
	for _, raw := range invalid {
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err == nil {
			t.Fatalf("readState accepted invalid state %s", raw)
		}
	}
	oversized := pageState{Mode: "create", DraftID: "d1", Text: strings.Repeat("x", 17000), QueryRef: "0123456789abcdef"}
	raw := encodePageState(oversized)
	if len(raw) > wire.StateMost {
		t.Fatalf("degraded state = %d bytes", len(raw))
	}
	var decoded pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: raw}}).DecodeState(&decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Query != "" || decoded.QueryRef != "" {
		t.Fatalf("degraded state kept query fields: %+v", decoded)
	}
	normal := pageState{QueryRef: "0123456789abcdef", Kind: "markdown"}
	if raw := encodePageState(normal); raw != ext.EncodeState(normal) {
		t.Fatalf("normal query ref state changed: %q", raw)
	}
}
