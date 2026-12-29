package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type tagScanServer struct {
	srv     *httptest.Server
	mu      sync.Mutex
	reqs    []string
	methods []string
	pages   map[string]bookmarkPage
	fail    int
}

func newTagScanServer(t *testing.T, pages map[string]bookmarkPage) *tagScanServer {
	t.Helper()
	f := &tagScanServer{pages: pages}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, r.URL.RequestURI())
		f.methods = append(f.methods, r.Method)
		fail := f.fail
		f.mu.Unlock()
		if fail != 0 {
			w.WriteHeader(fail)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/bookmarks" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		cursor := r.URL.Query().Get("cursor")
		f.mu.Lock()
		page, ok := f.pages[cursor]
		f.mu.Unlock()
		if !ok {
			page = bookmarkPage{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *tagScanServer) app() *app {
	base, err := instanceURL(f.srv.URL)
	if err != nil {
		panic(err)
	}
	return &app{client: newClient(base, testKey), receipts: newWriteStore("")}
}

func (f *tagScanServer) setFail(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = status
}

func (f *tagScanServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func (f *tagScanServer) recordedMethods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
}

func nextCursor(s string) *string { return &s }

func TestTagsSummaryAggregatesAcrossCursorPages(t *testing.T) {
	pages := map[string]bookmarkPage{
		"": {Bookmarks: []bookmark{
			pageTestBookmark("bm-1", []string{"Reading", "later"}, false, false),
			pageTestBookmark("bm-2", []string{"reading", "Reading"}, true, false),
			pageTestBookmark("bm-3", []string{"reading"}, false, true),
		}, NextCursor: nextCursor("c2")},
		"c2": {Bookmarks: []bookmark{
			pageTestBookmark("bm-4", []string{"later"}, false, false),
			pageTestBookmark("bm-5", []string{"later", "Reading"}, true, false),
		}, NextCursor: nextCursor("c3")},
		"c3": {Bookmarks: []bookmark{
			pageTestBookmark("bm-6", []string{"other"}, false, false),
		}},
	}
	f := newTagScanServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Karakeep tags | pages scanned: 2 | bookmarks scanned: 5 | counted: 4 | favourited only: no | archived included: no | more pages: yes",
		"- later: 3 bookmarks (favourite: 1, archived: 0)",
		"- Reading: 3 bookmarks (favourite: 2, archived: 0)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "- later:") > strings.Index(out, "- Reading:") {
		t.Fatalf("equal counts must sort by lowercase tag name ascending:\n%s", out)
	}
	if strings.Contains(out, "other") {
		t.Fatalf("default two pages must not scan page three:\n%s", out)
	}
	reqs := f.recorded()
	if len(reqs) != 2 || reqs[0] != "/api/v1/bookmarks?limit=50" || reqs[1] != "/api/v1/bookmarks?cursor=c2&limit=50" {
		t.Fatalf("requests = %v", reqs)
	}

	// Five pages scans the third page as well and reports no more pages.
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pages scanned: 3 | bookmarks scanned: 6 | counted: 5 |") || !strings.Contains(out, "more pages: no") || !strings.Contains(out, "- other: 1 bookmarks (favourite: 0, archived: 0)") {
		t.Fatalf("five-page output:\n%s", out)
	}

	// Archived bookmarks are excluded by default and counted when included.
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"pages":5,"include_archived":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "counted: 6 |") || !strings.Contains(out, "archived included: yes") ||
		!strings.Contains(out, "- Reading: 4 bookmarks (favourite: 2, archived: 1)") {
		t.Fatalf("include_archived output:\n%s", out)
	}

	// favourited_only keeps only favourites.
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"pages":5,"favourited_only":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "counted: 2 |") || !strings.Contains(out, "favourited only: yes") ||
		!strings.Contains(out, "- Reading: 2 bookmarks (favourite: 2, archived: 0)") ||
		!strings.Contains(out, "- later: 1 bookmarks (favourite: 1, archived: 0)") {
		t.Fatalf("favourited_only output:\n%s", out)
	}

	// An empty library reports the bounded scan with no tags.
	empty := newTagScanServer(t, map[string]bookmarkPage{})
	out, err = empty.app().callTool(t.Context(), "karakeep_tags", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(out, "pages scanned: 1 | bookmarks scanned: 0 | counted: 0 |") || !strings.Contains(out, "No tags found in the scanned bookmarks.") {
		t.Fatalf("empty library: %v\n%s", err, out)
	}

	// Both filters together include only archived favourites.
	combined := newTagScanServer(t, map[string]bookmarkPage{"": {Bookmarks: []bookmark{
		pageTestBookmark("bm-arch-fav", []string{"reading"}, true, true),
		pageTestBookmark("bm-arch-plain", []string{"reading"}, false, true),
		pageTestBookmark("bm-active-fav", []string{"reading"}, true, false),
		pageTestBookmark("bm-active-plain", []string{"reading"}, false, false),
	}}})
	out, err = combined.app().callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"favourited_only":true,"include_archived":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "counted: 2 |") || !strings.Contains(out, "favourited only: yes | archived included: yes") ||
		!strings.Contains(out, "- reading: 2 bookmarks (favourite: 2, archived: 1)") {
		t.Fatalf("combined filters summary:\n%s", out)
	}
	out, err = combined.app().callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"reading","favourited_only":true,"include_archived":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 2 |") || !strings.Contains(out, "- Bookmark bm-arch-fav") || !strings.Contains(out, "- Bookmark bm-active-fav") ||
		strings.Contains(out, "- Bookmark bm-arch-plain") || strings.Contains(out, "- Bookmark bm-active-plain") {
		t.Fatalf("combined filters listing:\n%s", out)
	}
}

func TestTagsTagFilterMatchesExactlyCaseInsensitive(t *testing.T) {
	unsafe := pageTestBookmark("bm-3", []string{"reading"}, false, true)
	unsafe.Content.URL = "http://example.com/insecure"
	pages := map[string]bookmarkPage{
		"": {Bookmarks: []bookmark{
			pageTestBookmark("bm-1", []string{"Reading", "read-later"}, true, false),
			pageTestBookmark("bm-2", []string{"read"}, false, false),
			unsafe,
		}},
	}
	f := newTagScanServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"READING"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `Karakeep tag "READING"`) || !strings.Contains(out, "matched: 1 |") {
		t.Fatalf("header:\n%s", out)
	}
	for _, want := range []string{
		"- Bookmark bm-1",
		"ID: bm-1 | type: link | favourite: yes | archived: no",
		"URL: https://example.com/bm-1",
		"Summary: Summary for bm-1",
		"Note: Note for bm-1",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("matched bookmark summary missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "- Bookmark bm-2") || strings.Contains(out, "- Bookmark bm-3") {
		t.Fatalf("non-matching or archived bookmark listed:\n%s", out)
	}

	// include_archived exposes the archived match with its state and no unsafe URL.
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"reading","include_archived":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 2 |") || !strings.Contains(out, "- Bookmark bm-3") ||
		!strings.Contains(out, "ID: bm-3 | type: link | favourite: no | archived: yes") || !strings.Contains(out, "URL: none") {
		t.Fatalf("archived match:\n%s", out)
	}
	if strings.Contains(out, "insecure") {
		t.Fatalf("unsafe URL leaked:\n%s", out)
	}

	// Exact matching rejects partial tags.
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"read","favourited_only":true}`))
	if err != nil || !strings.Contains(out, "matched: 0 |") {
		t.Fatalf("partial tag matched: %v\n%s", err, out)
	}
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"read-later","favourited_only":true}`))
	if err != nil || !strings.Contains(out, "matched: 1 |") || !strings.Contains(out, "- Bookmark bm-1") {
		t.Fatalf("exact read-later match: %v\n%s", err, out)
	}

	// Control characters, BiDi overrides and outer spaces are cleaned before matching.
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":" rea\u202eding\u0000 "}`))
	if err != nil || !strings.Contains(out, "matched: 1 |") {
		t.Fatalf("cleaned tag filter: %v\n%s", err, out)
	}

	// No matches still reports the bounded scan.
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"missing"}`))
	if err != nil || !strings.Contains(out, "matched: 0 |") || !strings.Contains(out, `No bookmarks with tag "missing"`) {
		t.Fatalf("empty tag match: %v\n%s", err, out)
	}
}

func TestTagsLimitAndPaginationBounds(t *testing.T) {
	links := make([]bookmark, 0, 60)
	for i := range 60 {
		tags := []string{"alpha", "beta"}
		if i%3 == 0 {
			tags = append(tags, "gamma")
		}
		links = append(links, pageTestBookmark(fmt.Sprintf("bm-%02d", i), tags, i%2 == 0, false))
	}
	pages := map[string]bookmarkPage{
		"":   {Bookmarks: links[:50], NextCursor: nextCursor("p2")},
		"p2": {Bookmarks: links[50:], NextCursor: nextCursor("p3")},
		"p3": {Bookmarks: []bookmark{}, NextCursor: nextCursor("p4")},
	}
	f := newTagScanServer(t, pages)
	a := f.app()

	// Summary limit trims the ranking with a clear disclosure.
	out, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"pages":2,"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- alpha: 60 bookmarks (favourite: 30, archived: 0)") ||
		!strings.Contains(out, "- beta: 60 bookmarks (favourite: 30, archived: 0)") ||
		!strings.Contains(out, "Showing top 2 of 3 tags; raise limit to see more.") {
		t.Fatalf("summary limit:\n%s", out)
	}
	if strings.Index(out, "- alpha:") > strings.Index(out, "- beta:") {
		t.Fatalf("equal counts must sort by tag name ascending:\n%s", out)
	}

	// Tag mode limit trims matched bookmarks and reports the true matched count.
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"pages":2,"tag":"gamma","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 20 |") || !strings.Contains(out, "Showing first 1 of 20 matched bookmarks; raise limit to see more.") ||
		strings.Count(out, "- Bookmark ") != 1 {
		t.Fatalf("tag limit:\n%s", out)
	}

	// An empty page stops even when the server claims a next cursor.
	before := len(f.recorded())
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(f.recorded()) - before; got != 3 {
		t.Fatalf("empty page did not stop the scan: %d requests", got)
	}
	if !strings.Contains(out, "more pages: no") {
		t.Fatalf("empty page must clear has_more:\n%s", out)
	}
	for _, req := range f.recorded()[before:] {
		if strings.Contains(req, "cursor=p4") {
			t.Fatalf("scan followed the cursor after an empty page: %v", f.recorded()[before:])
		}
	}

	// Duplicate IDs across pages are counted once and invalid IDs are skipped.
	dupPages := map[string]bookmarkPage{
		"":   {Bookmarks: []bookmark{pageTestBookmark("dup", []string{"x"}, false, false), {ID: "..", Tags: bookmarkTagsJSON("x")}}, NextCursor: nextCursor("p2")},
		"p2": {Bookmarks: []bookmark{pageTestBookmark("dup", []string{"x"}, false, false), pageTestBookmark("new", []string{"x"}, false, false), {ID: "bad/slash", Tags: bookmarkTagsJSON("x")}}},
	}
	df := newTagScanServer(t, dupPages)
	out, err = df.app().callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "bookmarks scanned: 2 |") || !strings.Contains(out, "- x: 2 bookmarks") {
		t.Fatalf("duplicate IDs or invalid IDs mishandled:\n%s", out)
	}

	// A self-looping cursor stops without repeating a request.
	loopPages := map[string]bookmarkPage{
		"":     {Bookmarks: []bookmark{pageTestBookmark("bm-1", []string{"x"}, false, false)}, NextCursor: nextCursor("loop")},
		"loop": {Bookmarks: []bookmark{pageTestBookmark("bm-2", []string{"x"}, false, false)}, NextCursor: nextCursor("loop")},
	}
	lf := newTagScanServer(t, loopPages)
	out, err = lf.app().callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pages scanned: 2 | bookmarks scanned: 2 |") || !strings.Contains(out, "more pages: no") {
		t.Fatalf("cursor self-loop:\n%s", out)
	}
	if reqs := lf.recorded(); len(reqs) != 2 {
		t.Fatalf("cursor self-loop issued %d requests: %v", len(reqs), reqs)
	}

	// A cursor cycle stops when a previously seen cursor repeats.
	cyclePages := map[string]bookmarkPage{
		"":  {Bookmarks: []bookmark{pageTestBookmark("bm-1", []string{"x"}, false, false)}, NextCursor: nextCursor("a")},
		"a": {Bookmarks: []bookmark{pageTestBookmark("bm-2", []string{"x"}, false, false)}, NextCursor: nextCursor("b")},
		"b": {Bookmarks: []bookmark{pageTestBookmark("bm-3", []string{"x"}, false, false)}, NextCursor: nextCursor("a")},
	}
	cf := newTagScanServer(t, cyclePages)
	out, err = cf.app().callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pages scanned: 3 | bookmarks scanned: 3 |") || !strings.Contains(out, "more pages: no") {
		t.Fatalf("cursor cycle:\n%s", out)
	}
	if reqs := cf.recorded(); len(reqs) != 3 {
		t.Fatalf("cursor cycle issued %d requests: %v", len(reqs), reqs)
	}

	// Invalid or oversized next cursors stop the scan without being sent.
	for _, badCursor := range []string{strings.Repeat("c", maxCursorBytes+1), "bad\ncursor", " bad"} {
		badPages := map[string]bookmarkPage{
			"": {Bookmarks: []bookmark{pageTestBookmark("bm-1", []string{"x"}, false, false)}, NextCursor: nextCursor(badCursor)},
		}
		bf := newTagScanServer(t, badPages)
		out, err = bf.app().callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "pages scanned: 1 |") || !strings.Contains(out, "more pages: no") {
			t.Fatalf("invalid cursor %q:\n%s", badCursor, out)
		}
		if reqs := bf.recorded(); len(reqs) != 1 {
			t.Fatalf("invalid cursor %q issued %d requests: %v", badCursor, len(reqs), reqs)
		}
	}
}

func TestTagsRejectsInvalidArguments(t *testing.T) {
	f := newTagScanServer(t, map[string]bookmarkPage{})
	a := f.app()
	longTag := strings.Repeat("t", maxTagRunes+1)
	longCJKTag := strings.Repeat("标", maxTagRunes+1)
	cases := map[string][]byte{
		"unknown field":           []byte(`{"tag":"a","extra":1}`),
		"unknown case field":      []byte(`{"TAG":"a"}`),
		"duplicate key":           []byte(`{"tag":"a","tag":"b"}`),
		"case-folded duplicate":   []byte(`{"tag":"a","TAG":"b"}`),
		"flag duplicate":          []byte(`{"include_archived":true,"include_archived":false}`),
		"pages duplicate":         []byte(`{"pages":1,"PAGES":2}`),
		"tag wrong type number":   []byte(`{"tag":5}`),
		"tag wrong type bool":     []byte(`{"tag":true}`),
		"tag wrong type object":   []byte(`{"tag":{}}`),
		"tag wrong type array":    []byte(`{"tag":[]}`),
		"tag null":                []byte(`{"tag":null}`),
		"tag explicit empty":      []byte(`{"tag":""}`),
		"tag only spaces":         []byte(`{"tag":"   "}`),
		"tag too long":            []byte(`{"tag":"` + longTag + `"}`),
		"tag cjk too long":        []byte(`{"tag":"` + longCJKTag + `"}`),
		"tag only bidi":           []byte(`{"tag":"\u202e\u200e"}`),
		"tag only control":        []byte(`{"tag":"\u0000\t"}`),
		"tag only zero width":     []byte(`{"tag":"\u200b"}`),
		"tag only bom":            []byte(`{"tag":"\ufeff"}`),
		"tag only zwj":            []byte(`{"tag":"\u200d"}`),
		"tag only zwnj":           []byte(`{"tag":"\u200c"}`),
		"escaped control in tag":  []byte(`{"tag":"\u0007\u202e"}`),
		"favourited wrong string": []byte(`{"favourited_only":"true"}`),
		"favourited wrong number": []byte(`{"favourited_only":1}`),
		"favourited null":         []byte(`{"favourited_only":null}`),
		"archived wrong string":   []byte(`{"include_archived":"false"}`),
		"archived wrong number":   []byte(`{"include_archived":0}`),
		"archived null":           []byte(`{"include_archived":null}`),
		"pages wrong type":        []byte(`{"pages":"2"}`),
		"pages bool":              []byte(`{"pages":true}`),
		"pages fractional":        []byte(`{"pages":1.5}`),
		"pages null":              []byte(`{"pages":null}`),
		"pages zero":              []byte(`{"pages":0}`),
		"pages too high":          []byte(`{"pages":6}`),
		"pages negative":          []byte(`{"pages":-1}`),
		"limit wrong type":        []byte(`{"limit":"5"}`),
		"limit bool":              []byte(`{"limit":false}`),
		"limit fractional":        []byte(`{"limit":2.5}`),
		"limit null":              []byte(`{"limit":null}`),
		"limit zero":              []byte(`{"limit":0}`),
		"limit too high":          []byte(`{"limit":51}`),
		"limit negative":          []byte(`{"limit":-1}`),
		"trailing token":          []byte(`{"tag":"a"} {}`),
		"array root":              []byte(`[]`),
		"string root":             []byte(`"a"`),
		"number root":             []byte(`123`),
		"deep nesting":            []byte(strings.Repeat(`{"a":`, 70) + `{}` + strings.Repeat(`}`, 70)),
		"oversized payload":       []byte(`{"tag":"` + strings.Repeat("x", maxArgsBytes+10) + `"}`),
		"invalid UTF-8":           {'{', '"', 't', 'a', 'g', '"', ':', '"', 0xff, '"', '}'},
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := a.callTool(t.Context(), "karakeep_tags", raw); err == nil {
				t.Fatalf("accepted invalid arguments: %s", raw)
			}
		})
	}
	if reqs := f.recorded(); len(reqs) != 0 {
		t.Fatalf("invalid arguments reached the server: %v", reqs)
	}

	// Boundary values and a null envelope are accepted.
	for _, raw := range []string{
		`null`,
		`{}`,
		`{"tag":"x"}`,
		`{"tag":"` + strings.Repeat("t", maxTagRunes) + `"}`,
		`{"tag":"科技"}`,
		`{"tag":"a\u0000b"}`,
		`{"favourited_only":false,"include_archived":false}`,
		`{"tag":"x","favourited_only":true,"include_archived":true,"pages":1,"limit":1}`,
		`{"pages":5,"limit":50}`,
	} {
		if _, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(raw)); err != nil {
			t.Fatalf("rejected valid arguments %s: %v", raw, err)
		}
	}
}

func TestTagsErrorsAreRedactedAndReadOnly(t *testing.T) {
	leaky := pageTestBookmark("bm-1", []string{"reading"}, false, false)
	leaky.Title = "Title " + testKey
	leaky.Note = "Note " + testKey
	leaky.Summary = "Summary https://user:secret@example.com/a"
	leaky.Content.URL = "https://example.com/article?key=" + testKey
	leakyID := pageTestBookmark("id-"+testKey, []string{"reading"}, false, false)
	f := newTagScanServer(t, map[string]bookmarkPage{"": {Bookmarks: []bookmark{leaky, leakyID}}})
	a := f.app()
	out, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"reading"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testKey, f.srv.URL, "127.0.0.1", "secret"} {
		if strings.Contains(out, leak) {
			t.Fatalf("output leaks %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("output lacks redaction marker:\n%s", out)
	}
	if !strings.Contains(out, "URL: https://example.com/article?key=[REDACTED]") || !strings.Contains(out, "ID: id-[REDACTED] |") {
		t.Fatalf("URL or ID not redacted:\n%s", out)
	}
	for _, m := range f.recordedMethods() {
		if m != http.MethodGet {
			t.Fatalf("karakeep_tags issued a non-GET request: %v", f.recordedMethods())
		}
	}

	f.setFail(http.StatusUnauthorized)
	if _, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{}`)); !errors.Is(err, errToken) || strings.Contains(err.Error(), testKey) {
		t.Fatalf("401 error = %v", err)
	}
	if st := a.status()["state"]; st != "not_signed_in" {
		t.Fatalf("status after 401 = %v", st)
	}
	f.setFail(http.StatusTooManyRequests)
	if _, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{}`)); !errors.Is(err, errRateLimited) {
		t.Fatalf("429 error = %v", err)
	}
	if st := a.status()["state"]; st != "rate_limited" {
		t.Fatalf("status after 429 = %v", st)
	}
	f.setFail(http.StatusInternalServerError)
	if _, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{}`)); !errors.Is(err, errServer) {
		t.Fatalf("500 error = %v", err)
	}

	// Transport errors carrying the token or proxy credentials stay redacted.
	c := newClient("https://karakeep.example.com/api/v1", testKey)
	c.http = ext.NewSafeHTTPClient(5*time.Second, ext.WithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(`Get "http://proxyuser:proxypass@karakeep.example.com/api/v1/bookmarks": Bearer ` + testKey)
	})))
	a2 := &app{client: c, receipts: newWriteStore("")}
	_, err = a2.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected transport error")
	}
	msg := err.Error()
	for _, leak := range []string{testKey, "proxypass", "proxyuser"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("error leaks %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "[REDACTED]") {
		t.Fatalf("error lacks redaction marker: %s", msg)
	}
}

func TestTagsToolListedAndRequiresConfiguration(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{}`)); !errors.Is(err, errNotConfigured) {
		t.Fatalf("unconfigured call = %v", err)
	}
	raw, err := a.connector(t.Context(), "tools.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Tools []tool `json:"tools"`
	}
	if err := json.Unmarshal(data, &listed); err != nil {
		t.Fatal(err)
	}
	var found *tool
	for i := range listed.Tools {
		if listed.Tools[i].Name == "karakeep_tags" {
			found = &listed.Tools[i]
		}
	}
	if found == nil {
		t.Fatalf("karakeep_tags missing from tools.list: %s", data)
	}
	props, _ := found.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"tag", "favourited_only", "include_archived", "pages", "limit"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("schema missing %q: %+v", key, found.InputSchema)
		}
	}
	tagSchema, _ := props["tag"].(map[string]any)
	if tagSchema["type"] != "string" || tagSchema["minLength"] != float64(1) || tagSchema["maxLength"] != float64(maxTagRunes) {
		t.Fatalf("tag schema = %+v", tagSchema)
	}
	if got, _ := props["favourited_only"].(map[string]any); got["type"] != "boolean" || got["default"] != false {
		t.Fatalf("favourited_only schema = %+v", got)
	}
	if got, _ := props["include_archived"].(map[string]any); got["type"] != "boolean" || got["default"] != false {
		t.Fatalf("include_archived schema = %+v", got)
	}
	if got, _ := props["pages"].(map[string]any); got["minimum"] != float64(1) || got["maximum"] != float64(maxTagScanPages) || got["default"] != float64(defaultTagScanPages) {
		t.Fatalf("pages schema = %+v", got)
	}
	if got, _ := props["limit"].(map[string]any); got["minimum"] != float64(1) || got["maximum"] != float64(maxTagLimit) || got["default"] != float64(defaultTagLimit) {
		t.Fatalf("limit schema = %+v", got)
	}

	actions, err := a.connector(t.Context(), "actions.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	actionData, _ := json.Marshal(actions)
	if strings.Contains(string(actionData), "karakeep_tags") {
		t.Fatalf("karakeep_tags must stay read-only, not an action: %s", actionData)
	}
}

func TestTagsConcurrentCallsAreRaceFree(t *testing.T) {
	bookmarks := make([]bookmark, 0, 80)
	for i := range 80 {
		bookmarks = append(bookmarks, pageTestBookmark(fmt.Sprintf("bm-%02d", i), []string{"reading", "later", "news"}, i%2 == 0, i%3 == 0))
	}
	f := newTagScanServer(t, map[string]bookmarkPage{
		"":   {Bookmarks: bookmarks[:50], NextCursor: nextCursor("p2")},
		"p2": {Bookmarks: bookmarks[50:]},
	})
	a := f.app()
	args := []string{
		`{"pages":2,"limit":5}`,
		`{"tag":"reading","limit":10}`,
		`{"pages":1,"favourited_only":true}`,
		`{"tag":"LATER","include_archived":true}`,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := range 10 {
				if _, err := a.callTool(ctx, "karakeep_tags", json.RawMessage(args[(i+j)%len(args)])); err != nil {
					errs <- err
					return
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

func TestTagsConcurrentCallsSurviveClientReinit(t *testing.T) {
	makePages := func(prefix string) map[string]bookmarkPage {
		return map[string]bookmarkPage{
			"": {Bookmarks: []bookmark{
				pageTestBookmark(prefix+"-1", []string{"reading", "later"}, true, false),
				pageTestBookmark(prefix+"-2", []string{"reading"}, false, false),
			}},
		}
	}
	srvA := newTagScanServer(t, makePages("a"))
	srvB := newTagScanServer(t, makePages("b"))
	a := newApp()
	dir := t.TempDir()
	makeInit := func(srvURL string) *ext.Init {
		return &ext.Init{InitializeParams: wire.InitializeParams{
			Config:    json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, srvURL)),
			Secrets:   map[string]string{"api_key": testKey},
			Extension: &wire.ExtensionInfo{DataDir: dir},
		}}
	}
	if _, err := a.init(t.Context(), makeInit(srvA.srv.URL), nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	stop := make(chan struct{})
	for i := range 6 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			args := []string{`{}`, `{"tag":"reading"}`, `{"pages":1,"favourited_only":true}`}[i%3]
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := a.callTool(ctx, "karakeep_tags", json.RawMessage(args)); err != nil {
					select {
					case errs <- err:
					default:
					}
					return
				}
			}
		}(i)
	}
	for i := range 10 {
		url := srvA.srv.URL
		if i%2 == 1 {
			url = srvB.srv.URL
		}
		if _, err := a.init(t.Context(), makeInit(url), nil); err != nil {
			close(stop)
			t.Fatalf("re-init %d: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if st := a.status()["state"]; st != "ok" {
		t.Fatalf("status after concurrent re-init = %v", st)
	}
}

func TestTagsTagFilterUsesUnicodeSimpleFold(t *testing.T) {
	pages := map[string]bookmarkPage{"": {Bookmarks: []bookmark{
		pageTestBookmark("bm-fold-s", []string{"ſtring"}, false, false),
		pageTestBookmark("bm-fold-k", []string{"Kelvin"}, false, false),
		pageTestBookmark("bm-fold-k2", []string{"\u212aelvin"}, false, false),
		pageTestBookmark("bm-plain", []string{"other"}, false, false),
	}}}
	f := newTagScanServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"string"}`))
	if err != nil || !strings.Contains(out, "- Bookmark bm-fold-s") || strings.Contains(out, "- Bookmark bm-plain") {
		t.Fatalf("long-s fold match: %v\n%s", err, out)
	}
	out, err = a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"kelvin"}`))
	if err != nil || !strings.Contains(out, "matched: 2 |") || !strings.Contains(out, "- Bookmark bm-fold-k") || !strings.Contains(out, "- Bookmark bm-fold-k2") {
		t.Fatalf("kelvin fold match: %v\n%s", err, out)
	}
}

func TestTagsPreserveJoinersInLegitimateTags(t *testing.T) {
	withZWNJ := "می\u200cخواهم"
	withoutZWNJ := "میخواهم"
	pages := map[string]bookmarkPage{"": {Bookmarks: []bookmark{
		pageTestBookmark("bm-zwnj", []string{withZWNJ}, false, false),
		pageTestBookmark("bm-plain", []string{withoutZWNJ}, false, false),
	}}}
	f := newTagScanServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- "+withZWNJ+": 1 bookmarks") || !strings.Contains(out, "- "+withoutZWNJ+": 1 bookmarks") {
		t.Fatalf("ZWNJ tags merged or dropped:\n%s", out)
	}
	args, _ := json.Marshal(map[string]any{"tag": withZWNJ})
	out, err = a.callTool(t.Context(), "karakeep_tags", args)
	if err != nil || !strings.Contains(out, "matched: 1 |") || !strings.Contains(out, "- Bookmark bm-zwnj") || strings.Contains(out, "- Bookmark bm-plain") {
		t.Fatalf("ZWNJ exact match: %v\n%s", err, out)
	}
}

func TestTagsTagURLsAreSafeAndOutputStaysWithinByteLimit(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"https://articles.example.com/ok?q=1", "https://articles.example.com/ok?q=1"},
		{"HTTPS://articles.example.com/ok", "https://articles.example.com/ok"},
		{"http://articles.example.com/insecure", "none"},
		{"https://user:pass@articles.example.com/a", "none"},
		{"https://articles.example.com/a\x00b", "none"},
		{"https://articles.example.com/\u202ea", "none"},
		{"https://articles.example.com/\u200ba", "none"},
		{"https://articles.example.com/\u200da", "none"},
		{"https://./a", "none"},
		{"https://../a", "none"},
		{"https://articles.example.com:/a", "none"},
		{"https://articles.example.com:99999/a", "none"},
		{"https://articles.example.com/" + strings.Repeat("a", 1001), "none"},
	}
	for i, tc := range cases {
		item := pageTestBookmark(fmt.Sprintf("bm-%d", i), []string{"safe"}, false, false)
		item.Content.URL = tc.url
		f := newTagScanServer(t, map[string]bookmarkPage{"": {Bookmarks: []bookmark{item}}})
		out, err := f.app().callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"safe"}`))
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if !strings.Contains(out, "  URL: "+tc.want+"\n") {
			t.Fatalf("case %d url=%q want %q:\n%s", i, tc.url, tc.want, out)
		}
	}

	// Many long CJK titles, notes, summaries and URLs are clipped to both the
	// rune and byte caps.
	var bookmarks []bookmark
	longTitle := strings.Repeat("长", 2000)
	longNote := strings.Repeat("注", 2000)
	longSummary := strings.Repeat("摘", 2000)
	longURL := "https://articles.example.com/" + strings.Repeat("a", 900)
	for i := range 100 {
		names := []string{"safe"}
		for j := range 20 {
			names = append(names, fmt.Sprintf("%s-%d-%d", strings.Repeat("标", 200), i, j))
		}
		bookmarks = append(bookmarks, bookmark{
			ID:      fmt.Sprintf("bm-cjk-%d", i),
			Title:   longTitle,
			Note:    longNote,
			Summary: longSummary,
			Tags:    bookmarkTagsJSON(names...),
			Content: bookmarkContent{Type: "link", URL: longURL},
		})
	}
	f := newTagScanServer(t, map[string]bookmarkPage{
		"":   {Bookmarks: bookmarks[:50], NextCursor: nextCursor("p2")},
		"p2": {Bookmarks: bookmarks[50:]},
	})
	out, err := f.app().callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxTagOutputBytes || len([]rune(out)) > maxTagOutputRunes {
		t.Fatalf("summary output is %d bytes and %d runes", len(out), len([]rune(out)))
	}
	out, err = f.app().callTool(t.Context(), "karakeep_tags", json.RawMessage(`{"tag":"safe","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxTagOutputBytes || len([]rune(out)) > maxTagOutputRunes {
		t.Fatalf("tag output is %d bytes and %d runes", len(out), len([]rune(out)))
	}
	if !strings.HasSuffix(out, "…") {
		t.Fatalf("clipped tag output should end with an ellipsis: %q", out[max(0, len(out)-20):])
	}
}

func TestTagsUnconfiguredKeepsValidationAndUnknownToolErrors(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(t.Context(), "no_such_tool", json.RawMessage(`{}`)); err == nil || errors.Is(err, errNotConfigured) || !strings.Contains(err.Error(), "no tool no_such_tool") {
		t.Fatalf("unknown tool on unconfigured app = %v", err)
	}
	if _, err := a.callTool(t.Context(), "karakeep_read", json.RawMessage(`{"id":".."}`)); err == nil || errors.Is(err, errNotConfigured) || !strings.Contains(err.Error(), "invalid bookmark ID") {
		t.Fatalf("invalid ID on unconfigured app = %v", err)
	}
	for _, raw := range []string{`{"tag":""}`, `{"tag":null}`, `{"pages":0}`, `{"limit":51}`, `{"unknown":1}`, `{"tag":5}`} {
		_, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(raw))
		if err == nil || errors.Is(err, errNotConfigured) {
			t.Fatalf("invalid arguments %s on unconfigured app = %v", raw, err)
		}
	}
	if _, err := a.callTool(t.Context(), "karakeep_tags", json.RawMessage(`{}`)); !errors.Is(err, errNotConfigured) {
		t.Fatalf("valid unconfigured call = %v", err)
	}
	if _, err := a.callTool(t.Context(), "karakeep_lists", nil); !errors.Is(err, errNotConfigured) {
		t.Fatalf("karakeep_lists unconfigured = %v", err)
	}
}
