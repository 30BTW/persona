package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type labelsServer struct {
	srv        *httptest.Server
	mu         sync.Mutex
	reqs       []string
	methods    []string
	pages      map[string][]bookmark
	hasMore    map[string]bool
	library    []bookmark
	useLibrary bool
	fail       int
}

// filterArchived applies the documented is_archived query filter so the mock
// never returns archived bookmarks when the client asks for is_archived=false.
func filterArchived(items []bookmark, isArchived string) []bookmark {
	if isArchived == "" {
		return items
	}
	out := make([]bookmark, 0, len(items))
	for _, item := range items {
		if (isArchived == "false" && !item.IsArchived) || (isArchived == "true" && item.IsArchived) {
			out = append(out, item)
		}
	}
	return out
}

func newLabelsServer(t *testing.T, pages map[string][]bookmark, hasMore map[string]bool) *labelsServer {
	f := &labelsServer{pages: pages, hasMore: hasMore}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, r.URL.RequestURI())
		f.methods = append(f.methods, r.Method)
		fail := f.fail
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if fail != 0 {
			w.WriteHeader(fail)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/bookmarks" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		query := r.URL.Query()
		offset, _ := strconv.Atoi(query.Get("offset"))
		isArchived := query.Get("is_archived")
		var items []bookmark
		more := false
		if f.useLibrary {
			lib := filterArchived(f.library, isArchived)
			w.Header().Set("Total-Count", strconv.Itoa(len(lib)))
			if offset < len(lib) {
				end := min(offset+30, len(lib))
				items = lib[offset:end]
				more = end < len(lib)
			}
		} else {
			items = filterArchived(f.pages[strconv.Itoa(offset)], isArchived)
			more = f.hasMore[strconv.Itoa(offset)]
		}
		if items == nil {
			items = []bookmark{}
		}
		w.Header().Set("Content-Type", "application/json")
		if more {
			next := offset + len(items)
			if next <= offset {
				next = offset + 1
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s/api/bookmarks?offset=%d&limit=30>; rel="next"`, f.srv.URL, next))
		}
		_ = json.NewEncoder(w).Encode(items)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newLabelsLibraryServer(t *testing.T, library []bookmark) *labelsServer {
	f := newLabelsServer(t, nil, nil)
	f.useLibrary = true
	f.library = library
	return f
}

func (f *labelsServer) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func (f *labelsServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func labelTestBookmark(id string, labels []string, progress int, archived, favorite bool) bookmark {
	return bookmark{
		ID:           id,
		URL:          "https://articles.example.com/" + id,
		Title:        "Article " + id,
		SiteName:     "Example",
		Labels:       labels,
		ReadProgress: progress,
		IsArchived:   archived,
		IsMarked:     favorite,
		Loaded:       true,
	}
}

func TestLabelsSummaryAggregatesAcrossBoundedPages(t *testing.T) {
	pages := map[string][]bookmark{
		"0": {
			labelTestBookmark("bm_1", []string{"Reading", "later"}, 0, false, true),
			labelTestBookmark("bm_2", []string{"reading", "Reading"}, 50, true, false),
			labelTestBookmark("bm_3", []string{"reading"}, 0, false, false),
		},
		"2": {
			labelTestBookmark("bm_4", []string{"later"}, 0, false, true),
			labelTestBookmark("bm_5", []string{"later", "Reading"}, 100, true, true),
		},
		"3": {
			labelTestBookmark("bm_6", []string{"other"}, 0, false, false),
		},
	}
	hasMore := map[string]bool{"0": true, "2": true}
	f := newLabelsServer(t, pages, hasMore)
	a := f.app()
	out, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Readeck labels | view: unread | pages scanned: 2 | bookmarks scanned: 3 | unread: 3 | favorite: 2 | more pages: yes",
		"- Reading: 2 bookmarks (unread: 2, favorite: 1)",
		"- later: 2 bookmarks (unread: 2, favorite: 2)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "archived") {
		t.Fatalf("summary output claims archived counts:\n%s", out)
	}
	if strings.Index(out, "- later:") > strings.Index(out, "- Reading:") {
		t.Fatalf("labels not sorted by count then lowercase name:\n%s", out)
	}
	if strings.Contains(out, "other") {
		t.Fatalf("default two pages must not scan page three:\n%s", out)
	}
	reqs := f.recorded()
	if len(reqs) != 2 || !strings.Contains(reqs[0], "/api/bookmarks?") || !strings.Contains(reqs[0], "offset=0") ||
		!strings.Contains(reqs[0], "limit=30") || !strings.Contains(reqs[0], "sort=-created") ||
		!strings.Contains(reqs[0], "is_archived=false") || !strings.Contains(reqs[0], "read_status=unread") ||
		!strings.Contains(reqs[1], "offset=2") {
		t.Fatalf("requests = %v", reqs)
	}

	// Five pages scans the remaining unarchived pages and reports no more pages.
	out, err = a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":5,"view":"favorites"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pages scanned: 3") || !strings.Contains(out, "bookmarks scanned: 4") ||
		!strings.Contains(out, "unread: 4 | favorite: 2 | more pages: no") || !strings.Contains(out, "- other: 1 bookmarks") {
		t.Fatalf("five-page output:\n%s", out)
	}
	if strings.Contains(out, "archived") {
		t.Fatalf("favorites output claims archived counts:\n%s", out)
	}
	reqs = f.recorded()
	if !strings.Contains(reqs[len(reqs)-1], "is_marked=true") || strings.Contains(reqs[len(reqs)-1], "read_status=") ||
		!strings.Contains(reqs[len(reqs)-1], "is_archived=false") {
		t.Fatalf("view=favorites did not select the favorites filter: %v", reqs)
	}
}

func TestLabelsFilterMatchesExactlyCaseInsensitive(t *testing.T) {
	unsafe := labelTestBookmark("bm_3", []string{"reading"}, 0, false, true)
	unsafe.URL = "http://articles.example.com/insecure"
	pages := map[string][]bookmark{"0": {
		labelTestBookmark("bm_1", []string{"Reading", "read-later"}, 20, false, true),
		labelTestBookmark("bm_2", []string{"read"}, 100, false, false),
		unsafe,
		labelTestBookmark("bm_archived", []string{"reading"}, 0, true, true),
	}}
	f := newLabelsServer(t, pages, nil)
	a := f.app()
	out, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":"READING"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `Readeck label "READING"`) || !strings.Contains(out, "matched: 2") {
		t.Fatalf("header:\n%s", out)
	}
	if !strings.Contains(out, "- Bookmark bm_1: Article bm_1") || !strings.Contains(out, "progress: 20% | favorite: true | url: https://articles.example.com/bm_1") ||
		!strings.Contains(out, "Labels: Reading, read-later") {
		t.Fatalf("matched bookmark summary:\n%s", out)
	}
	if !strings.Contains(out, "- Bookmark bm_3: Article bm_3") || !strings.Contains(out, "url: none") {
		t.Fatalf("unsafe URL must not be emitted:\n%s", out)
	}
	if strings.Contains(out, "- Bookmark bm_2:") {
		t.Fatalf("non-matching bookmark listed:\n%s", out)
	}
	if strings.Contains(out, "bm_archived") || strings.Contains(out, "archived") {
		t.Fatalf("archived bookmark leaked or archived count claimed:\n%s", out)
	}

	// Control characters, BiDi overrides and outer spaces are cleaned before matching.
	out, err = a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":" rea\u202eding\u0000 "}`))
	if err != nil || !strings.Contains(out, "matched: 2") {
		t.Fatalf("cleaned label filter: %v\n%s", err, out)
	}

	// No matches still reports the bounded scan.
	out, err = a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":"missing"}`))
	if err != nil || !strings.Contains(out, "matched: 0") || !strings.Contains(out, `No bookmarks with label "missing"`) {
		t.Fatalf("empty label match: %v\n%s", err, out)
	}
}

func TestLabelsSkipDeletedAndInvalidIDs(t *testing.T) {
	deleted := labelTestBookmark("bm_del", []string{"reading"}, 0, false, false)
	deleted.IsDeleted = true
	invalid := labelTestBookmark("bad id!", []string{"reading"}, 0, false, false)
	pages := map[string][]bookmark{
		"0": {
			labelTestBookmark("bm_ok", []string{"reading"}, 0, false, false),
			deleted,
			invalid,
			labelTestBookmark("bm_ok", []string{"reading"}, 0, false, false),
		},
		"4": {labelTestBookmark("bm_next", []string{"reading"}, 0, false, false)},
	}
	hasMore := map[string]bool{"0": true}
	f := newLabelsServer(t, pages, hasMore)
	out, err := f.app().callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pages scanned: 2") || !strings.Contains(out, "bookmarks scanned: 2") ||
		!strings.Contains(out, "- reading: 2 bookmarks") || !strings.Contains(out, "more pages: no") {
		t.Fatalf("deleted, invalid and duplicate IDs not handled:\n%s", out)
	}
	reqs := f.recorded()
	if len(reqs) != 2 || !strings.Contains(reqs[1], "offset=4") {
		t.Fatalf("offset did not advance by the returned page size: %v", reqs)
	}
}

func TestLabelsLimitAndPaginationBounds(t *testing.T) {
	var links []bookmark
	for i := range 60 {
		labels := []string{"alpha", "beta"}
		if i%3 == 0 {
			labels = append(labels, "gamma")
		}
		links = append(links, labelTestBookmark(fmt.Sprintf("bm_%02d", i), labels, 0, false, i%2 == 0))
	}
	pages := map[string][]bookmark{
		"0":  links[:30],
		"30": links[30:],
		"60": {},
	}
	hasMore := map[string]bool{"0": true, "30": true, "60": true}
	f := newLabelsServer(t, pages, hasMore)
	a := f.app()

	// Summary limit trims the ranking with a clear disclosure.
	out, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":2,"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- alpha: 60 bookmarks") || !strings.Contains(out, "- beta: 60 bookmarks") ||
		!strings.Contains(out, "Showing top 2 of 3 labels; raise limit to see more.") {
		t.Fatalf("summary limit:\n%s", out)
	}
	if strings.Index(out, "- alpha:") > strings.Index(out, "- beta:") {
		t.Fatalf("equal counts must sort by label name ascending:\n%s", out)
	}

	// Label mode limit trims matched bookmarks and reports the true matched count.
	out, err = a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":2,"label":"gamma","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 20") || !strings.Contains(out, "Showing first 1 of 20 matched bookmarks; raise limit to see more.") ||
		strings.Count(out, "- Bookmark ") != 1 {
		t.Fatalf("label limit:\n%s", out)
	}

	// An empty page stops even when the server claims more.
	before := len(f.recorded())
	out, err = a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(f.recorded()) - before; got != 3 {
		t.Fatalf("empty page did not stop the scan: %d requests", got)
	}
	if !strings.Contains(out, "more pages: no") {
		t.Fatalf("empty page must clear has_more:\n%s", out)
	}

	// Duplicate IDs across pages are counted once.
	dupPages := map[string][]bookmark{
		"0": {labelTestBookmark("dup", []string{"x"}, 0, false, false)},
		"1": {labelTestBookmark("dup", []string{"x"}, 0, false, false), labelTestBookmark("new", []string{"x"}, 0, false, false)},
	}
	df := newLabelsServer(t, dupPages, map[string]bool{"0": true})
	out, err = df.app().callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "bookmarks scanned: 2") || !strings.Contains(out, "- x: 2 bookmarks") {
		t.Fatalf("duplicate IDs counted twice:\n%s", out)
	}
}

func TestLabelsDefaultLimitIsTwenty(t *testing.T) {
	items := make([]bookmark, 0, 25)
	for i := range 25 {
		items = append(items, labelTestBookmark(fmt.Sprintf("bm_%02d", i), []string{fmt.Sprintf("label-%02d", i)}, 0, false, false))
	}
	f := newLabelsServer(t, map[string][]bookmark{"0": items}, nil)
	a := f.app()
	out, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(out, "- label-"); lines != defaultLabelLimit {
		t.Fatalf("default limit rendered %d labels, want %d:\n%s", lines, defaultLabelLimit, out)
	}
	if !strings.Contains(out, "Showing top 20 of 25 labels; raise limit to see more.") {
		t.Fatalf("default limit disclosure missing:\n%s", out)
	}
	out, err = a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(out, "- label-"); lines != 25 || strings.Contains(out, "Showing top") {
		t.Fatalf("limit 50 rendered %d labels:\n%s", lines, out)
	}
}

func TestLabelsRejectsInvalidArguments(t *testing.T) {
	f := newLabelsServer(t, map[string][]bookmark{}, nil)
	a := f.app()
	longLabel := strings.Repeat("t", maxLabelRunes+1)
	cases := map[string][]byte{
		"unknown field":          []byte(`{"view":"unread","extra":1}`),
		"duplicate key":          []byte(`{"view":"unread","view":"favorites"}`),
		"case-folded duplicate":  []byte(`{"view":"unread","VIEW":"favorites"}`),
		"view wrong type":        []byte(`{"view":5}`),
		"view null":              []byte(`{"view":null}`),
		"view invalid value":     []byte(`{"view":"search"}`),
		"view wrong case":        []byte(`{"view":"Unread"}`),
		"view empty string":      []byte(`{"view":""}`),
		"view only spaces":       []byte(`{"view":"   "}`),
		"label wrong type":       []byte(`{"label":true}`),
		"label null":             []byte(`{"label":null}`),
		"label empty string":     []byte(`{"label":""}`),
		"label only spaces":      []byte(`{"label":"   "}`),
		"label too long":         []byte(`{"label":"` + longLabel + `"}`),
		"label only bidi":        []byte(`{"label":"\u202e\u200e"}`),
		"label only control":     []byte(`{"label":"\u0000\t"}`),
		"label only zero width":  []byte(`{"label":"\u200b"}`),
		"label only bom":         []byte(`{"label":"\ufeff"}`),
		"label only zwj":         []byte(`{"label":"\u200d"}`),
		"label only zwnj":        []byte(`{"label":"\u200c"}`),
		"pages wrong type":       []byte(`{"pages":"2"}`),
		"pages fractional":       []byte(`{"pages":1.5}`),
		"pages null":             []byte(`{"pages":null}`),
		"pages zero":             []byte(`{"pages":0}`),
		"pages too high":         []byte(`{"pages":6}`),
		"pages negative":         []byte(`{"pages":-1}`),
		"limit wrong type":       []byte(`{"limit":true}`),
		"limit fractional":       []byte(`{"limit":2.5}`),
		"limit null":             []byte(`{"limit":null}`),
		"limit zero":             []byte(`{"limit":0}`),
		"limit too high":         []byte(`{"limit":51}`),
		"limit negative":         []byte(`{"limit":-1}`),
		"trailing token":         []byte(`{"view":"unread"} {}`),
		"array root":             []byte(`[]`),
		"string root":            []byte(`"unread"`),
		"deep nesting":           []byte(strings.Repeat(`{"a":`, 70) + `{}` + strings.Repeat(`}`, 70)),
		"oversized payload":      []byte(`{"label":"` + strings.Repeat("x", maxArgsBytes+10) + `"}`),
		"invalid UTF-8":          {'{', '"', 'l', 'a', 'b', 'e', 'l', '"', ':', '"', 0xff, '"', '}'},
		"escaped control in tag": []byte(`{"label":"\u0007\u202e"}`),
		"escaped duplicate key":  []byte(`{"view":"unread","\u0076iew":"favorites"}`),
		"lone high surrogate":    []byte(`{"label":"\ud800"}`),
		"lone low surrogate":     []byte(`{"label":"\udc00"}`),
		"pages float integer":    []byte(`{"pages":1.0}`),
		"pages exponent":         []byte(`{"pages":1e1}`),
		"pages overflow":         []byte(`{"pages":99999999999999999999}`),
		"limit float integer":    []byte(`{"limit":2.0}`),
		"limit exponent":         []byte(`{"limit":2e1}`),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := a.callTool(t.Context(), "readeck_labels", raw); err == nil {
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
		`{"view":"unread","pages":1,"limit":1}`,
		`{"view":"favorites","pages":5,"limit":50}`,
		`{"view":"unread","label":"` + strings.Repeat("t", maxLabelRunes) + `"}`,
		`{"label":"\ud83d\ude00"}`,
	} {
		if _, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(raw)); err != nil {
			t.Fatalf("rejected valid arguments %s: %v", raw, err)
		}
	}
}

func TestLabelsValidationBeforeConfiguration(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":99}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("invalid arguments on unconfigured app = %v, want invalid arguments", err)
	}
	if _, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"unknown":true}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unknown field on unconfigured app = %v, want invalid arguments", err)
	}
	if _, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{}`)); err == nil {
		t.Fatal("valid call on unconfigured app succeeded")
	}
}

func TestLabelsRedactsSecretsSplitByInvisibleCharacters(t *testing.T) {
	splitTitle := strings.Repeat("x", 478) + testToken[:1] + "\u200b" + testToken[1:]
	splitLabel := "lbl-" + testToken[:1] + "\u200b" + testToken[1:]
	item := labelTestBookmark("bm_split", []string{splitLabel}, 0, false, false)
	item.Title = splitTitle
	item.URL = "https://articles.example.com/?token=" + testToken
	f := newLabelsServer(t, map[string][]bookmark{"0": {item}}, nil)
	a := f.app()
	out, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":"lbl-`+testToken+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 1") || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("split secret not redacted or matched:\n%s", out)
	}
	for _, leak := range []string{testToken, testToken[:10], testToken[1:12], "\u200b"} {
		if strings.Contains(out, leak) {
			t.Fatalf("split secret leaked %q:\n%s", leak, out)
		}
	}
	// A partial guess does not match the redacted stored label.
	out, err = a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":"lbl-`+testToken[:8]+`"}`))
	if err != nil || !strings.Contains(out, "matched: 0") {
		t.Fatalf("partial secret guess matched: %v\n%s", err, out)
	}
}

func TestExistingReadToolsRedactSecretsAndSafeSource(t *testing.T) {
	item := bookmark{
		ID:          "bm_1",
		URL:         "http://articles.example.com/old",
		Title:       "Title " + testToken,
		Description: "desc " + testToken,
		Note:        "note " + testToken,
		Labels:      []string{"lbl-" + testToken},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/bookmarks":
			_ = json.NewEncoder(w).Encode([]bookmark{item})
		case "/api/bookmarks/bm_1":
			_ = json.NewEncoder(w).Encode(item)
		case "/api/bookmarks/bm_1/annotations":
			_ = json.NewEncoder(w).Encode([]highlight{{ID: "h1", Text: "hl " + testToken}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	out, err := a.callTool(t.Context(), "readeck_bookmark", json.RawMessage(`{"bookmark_id":"bm_1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, testToken) || !strings.Contains(out, "[REDACTED]") || strings.Contains(out, "Source: http://") {
		t.Fatalf("readeck_bookmark leaked or unsafe source:\n%s", out)
	}
	out, err = a.callTool(t.Context(), "readeck_bookmarks", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, testToken) || !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("readeck_bookmarks leaked token:\n%s", out)
	}
}

func TestLabelsSortsEqualCountsCaseInsensitively(t *testing.T) {
	items := []bookmark{
		labelTestBookmark("bm_1", []string{"Zebra"}, 0, false, false),
		labelTestBookmark("bm_2", []string{"alpha"}, 0, false, false),
		labelTestBookmark("bm_3", []string{"Beta"}, 0, false, false),
	}
	f := newLabelsServer(t, map[string][]bookmark{"0": items}, nil)
	out, err := f.app().callTool(t.Context(), "readeck_labels", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	alpha := strings.Index(out, "- alpha:")
	beta := strings.Index(out, "- Beta:")
	zebra := strings.Index(out, "- Zebra:")
	if alpha < 0 || beta < 0 || zebra < 0 || !(alpha < beta && beta < zebra) {
		t.Fatalf("equal counts not sorted case-insensitively: alpha=%d beta=%d zebra=%d\n%s", alpha, beta, zebra, out)
	}
}

func TestLabelsClearsCredentialURLs(t *testing.T) {
	credential := labelTestBookmark("bm_cred", []string{"safe"}, 0, false, false)
	credential.URL = "https://articles.example.com/?token=" + testToken
	plain := labelTestBookmark("bm_plain", []string{"safe"}, 0, false, false)
	f := newLabelsServer(t, map[string][]bookmark{"0": {credential, plain}}, nil)
	out, err := f.app().callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":"safe"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, testToken) || strings.Contains(out, "[REDACTED]@") {
		t.Fatalf("credential URL leaked or redacted string emitted:\n%s", out)
	}
	if !strings.Contains(out, "url: none") || !strings.Contains(out, "url: https://articles.example.com/bm_plain") {
		t.Fatalf("credential URL not cleared while safe URL kept:\n%s", out)
	}
}

func TestLabelsErrorsAreRedactedAndReadOnly(t *testing.T) {
	f := newLabelsServer(t, map[string][]bookmark{"0": {
		labelTestBookmark("bm_1", []string{"reading"}, 0, false, false),
	}}, nil)
	a := f.app()
	out, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":"reading"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testToken, f.srv.URL, "127.0.0.1"} {
		if strings.Contains(out, leak) {
			t.Fatalf("output leaks %q:\n%s", leak, out)
		}
	}
	f.mu.Lock()
	methods := append([]string(nil), f.methods...)
	f.mu.Unlock()
	for _, m := range methods {
		if m != http.MethodGet {
			t.Fatalf("readeck_labels issued a non-GET request: %v", methods)
		}
	}

	f.fail = http.StatusUnauthorized
	if _, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{}`)); !errors.Is(err, errToken) || strings.Contains(err.Error(), testToken) {
		t.Fatalf("401 error = %v", err)
	}
	f.fail = http.StatusTooManyRequests
	if _, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{}`)); !errors.Is(err, errRateLimited) {
		t.Fatalf("429 error = %v", err)
	}

	// Transport errors carrying the token or proxy credentials stay redacted.
	c := newClient("http://127.0.0.1:9428", testToken)
	c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(`Get "http://proxyuser:proxypass@127.0.0.1:9428/api/bookmarks": Bearer ` + testToken)
	})
	a2 := &app{client: c, receipts: newWriteStore("")}
	_, err = a2.callTool(t.Context(), "readeck_labels", json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected transport error")
	}
	msg := err.Error()
	for _, leak := range []string{testToken, "proxypass", "proxyuser"} {
		if strings.Contains(msg, leak) {
			t.Fatalf("error leaks %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "[REDACTED]") {
		t.Fatalf("error lacks redaction marker: %s", msg)
	}

	// Bookmark fields containing the token or proxy credentials are redacted
	// before filtering and clipping.
	t.Setenv("HTTP_PROXY", "http://envuser:envpass@proxy.example:8080")
	leaky := labelTestBookmark("bm_leak", []string{"lbl-" + testToken, "envuser"}, 0, false, false)
	leaky.Title = "Title " + testToken + " envpass"
	leaky.URL = "https://articles.example.com/?token=" + testToken
	lf := newLabelsServer(t, map[string][]bookmark{"0": {leaky}}, nil)
	out, err = lf.app().callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":"lbl-`+testToken+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testToken, "envuser", "envpass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("output leaks %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("output lacks redaction marker:\n%s", out)
	}
}

func TestLabelsToolListedAndRequiresConfiguration(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{}`)); err == nil {
		t.Fatal("unconfigured readeck_labels succeeded")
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
		if listed.Tools[i].Name == "readeck_labels" {
			found = &listed.Tools[i]
		}
	}
	if found == nil {
		t.Fatalf("readeck_labels missing from tools.list: %s", data)
	}
	if !strings.Contains(found.Description, "unarchived") || strings.Contains(found.Description, "archived and favorite") || strings.Contains(found.Description, "archived:") {
		t.Fatalf("readeck_labels description must describe the unarchived queue without archived counts: %q", found.Description)
	}
	props, _ := found.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"view", "label", "pages", "limit"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("schema missing %q: %+v", key, found.InputSchema)
		}
	}
	if enum, _ := props["view"].(map[string]any)["enum"].([]any); len(enum) != 2 {
		t.Fatalf("view enum = %+v", props["view"])
	}
	if got := props["view"].(map[string]any); got["default"] != "unread" {
		t.Fatalf("view schema = %+v", got)
	}
	if got := props["pages"].(map[string]any); got["minimum"] != float64(1) || got["maximum"] != float64(maxLabelScanPages) || got["default"] != float64(defaultLabelScanPages) {
		t.Fatalf("pages schema = %+v", got)
	}
	if got := props["limit"].(map[string]any); got["minimum"] != float64(1) || got["maximum"] != float64(maxLabelLimit) || got["default"] != float64(defaultLabelLimit) {
		t.Fatalf("limit schema = %+v", got)
	}
	if got := props["label"].(map[string]any); got["minLength"] != float64(1) || got["maxLength"] != float64(maxLabelRunes) {
		t.Fatalf("label schema = %+v", got)
	}
}

func TestLabelsConcurrentCallsAreRaceFree(t *testing.T) {
	links := make([]bookmark, 0, 80)
	for i := range 80 {
		links = append(links, labelTestBookmark(fmt.Sprintf("bm_%02d", i), []string{"reading", "later", "news"}, 0, i%2 == 0, i%3 == 0))
	}
	pages := map[string][]bookmark{
		"0":  links[:30],
		"30": links[30:60],
		"60": links[60:],
	}
	hasMore := map[string]bool{"0": true, "30": true}
	f := newLabelsServer(t, pages, hasMore)
	a := f.app()
	args := []string{
		`{"view":"unread","pages":2,"limit":5}`,
		`{"view":"favorites","label":"reading","limit":10}`,
		`{"view":"unread","pages":1}`,
		`{"label":"LATER"}`,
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
				if _, err := a.callTool(ctx, "readeck_labels", json.RawMessage(args[(i+j)%len(args)])); err != nil {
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

func TestLabelsFilterUsesUnicodeSimpleFold(t *testing.T) {
	pages := map[string][]bookmark{"0": {
		labelTestBookmark("bm_fold_s", []string{"ſtring"}, 0, false, false),
		labelTestBookmark("bm_fold_k", []string{"Kelvin"}, 0, false, false),
		labelTestBookmark("bm_fold_k2", []string{"\u212aelvin"}, 0, false, false),
		labelTestBookmark("bm_plain", []string{"other"}, 0, false, false),
	}}
	f := newLabelsServer(t, pages, nil)
	a := f.app()
	out, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":"string"}`))
	if err != nil || !strings.Contains(out, "- Bookmark bm_fold_s:") || strings.Contains(out, "- Bookmark bm_plain:") {
		t.Fatalf("long-s fold match: %v\n%s", err, out)
	}
	out, err = a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":"kelvin"}`))
	if err != nil || !strings.Contains(out, "matched: 2") || !strings.Contains(out, "- Bookmark bm_fold_k:") || !strings.Contains(out, "- Bookmark bm_fold_k2:") {
		t.Fatalf("kelvin fold match: %v\n%s", err, out)
	}
}

func TestLabelsPreserveJoinersInLegitimateTags(t *testing.T) {
	withZWNJ := "می\u200cخواهم"
	withoutZWNJ := "میخواهم"
	pages := map[string][]bookmark{"0": {
		labelTestBookmark("bm_zwnj", []string{withZWNJ}, 0, false, false),
		labelTestBookmark("bm_plain", []string{withoutZWNJ}, 0, false, false),
	}}
	f := newLabelsServer(t, pages, nil)
	a := f.app()
	out, err := a.callTool(t.Context(), "readeck_labels", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- "+withZWNJ+": 1 bookmarks") || !strings.Contains(out, "- "+withoutZWNJ+": 1 bookmarks") {
		t.Fatalf("ZWNJ labels merged or dropped:\n%s", out)
	}
	args, _ := json.Marshal(map[string]any{"label": withZWNJ})
	out, err = a.callTool(t.Context(), "readeck_labels", args)
	if err != nil || !strings.Contains(out, "matched: 1") || !strings.Contains(out, "- Bookmark bm_zwnj:") || strings.Contains(out, "- Bookmark bm_plain:") {
		t.Fatalf("ZWNJ exact match: %v\n%s", err, out)
	}
}

func TestLabelsURLsAreSafeAndOutputStaysWithinByteLimit(t *testing.T) {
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
		item := labelTestBookmark(fmt.Sprintf("bm-%d", i), []string{"safe"}, 0, false, false)
		item.URL = tc.url
		f := newLabelsServer(t, map[string][]bookmark{"0": {item}}, nil)
		out, err := f.app().callTool(t.Context(), "readeck_labels", json.RawMessage(`{"label":"safe"}`))
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if !strings.Contains(out, "url: "+tc.want+"\n") {
			t.Fatalf("case %d url=%q want %q:\n%s", i, tc.url, tc.want, out)
		}
	}

	// Many long CJK titles and labels are clipped to both the rune and byte caps.
	var links []bookmark
	longTitle := strings.Repeat("长", 2000)
	longURL := "https://articles.example.com/" + strings.Repeat("a", 900)
	for i := range 100 {
		item := bookmark{
			ID:     fmt.Sprintf("bm-cjk-%d", i),
			Title:  longTitle,
			URL:    longURL,
			Labels: []string{"safe"},
		}
		for j := range 20 {
			item.Labels = append(item.Labels, fmt.Sprintf("%s-%d-%d", strings.Repeat("标", 200), i, j))
		}
		links = append(links, item)
	}
	f := newLabelsServer(t, map[string][]bookmark{
		"0":  links[:30],
		"30": links[30:60],
		"60": links[60:90],
		"90": links[90:],
	}, map[string]bool{"0": true, "30": true, "60": true})
	out, err := f.app().callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":4,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxLabelOutputBytes || len([]rune(out)) > maxLabelOutputRunes {
		t.Fatalf("summary output is %d bytes and %d runes", len(out), len([]rune(out)))
	}
	out, err = f.app().callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":4,"label":"safe","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxLabelOutputBytes || len([]rune(out)) > maxLabelOutputRunes {
		t.Fatalf("label output is %d bytes and %d runes", len(out), len([]rune(out)))
	}
	if !strings.HasSuffix(out, "…") {
		t.Fatalf("clipped label output should end with an ellipsis: %q", out[max(0, len(out)-20):])
	}
}

func TestLabelsScanPageOffsetsAreBounded(t *testing.T) {
	pages := map[string][]bookmark{}
	hasMore := map[string]bool{}
	for i := range maxLabelScanPages {
		pages[strconv.Itoa(i)] = []bookmark{labelTestBookmark(fmt.Sprintf("bm-%d", i), []string{"x"}, 0, false, false)}
		hasMore[strconv.Itoa(i)] = true
	}
	f := newLabelsServer(t, pages, hasMore)
	if _, err := f.app().callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":5}`)); err != nil {
		t.Fatal(err)
	}
	reqs := f.recorded()
	if len(reqs) != maxLabelScanPages {
		t.Fatalf("pages=5 issued %d requests: %v", len(reqs), reqs)
	}
	for i, req := range reqs {
		want := fmt.Sprintf("offset=%d", i)
		if !strings.Contains(req, want) {
			t.Fatalf("request %d = %s, want %s", i, req, want)
		}
	}
}

func TestLabelsSparsePagesAdvanceOffsetByReturnedCount(t *testing.T) {
	pages := map[string][]bookmark{
		"0": {labelTestBookmark("sparse-1", []string{"reading"}, 0, false, false), labelTestBookmark("sparse-2", []string{"reading"}, 0, false, false)},
		"2": {labelTestBookmark("sparse-3", []string{"reading"}, 0, false, false), labelTestBookmark("sparse-4", []string{"reading"}, 0, false, false)},
		"4": {labelTestBookmark("sparse-5", []string{"reading"}, 0, false, false), labelTestBookmark("sparse-6", []string{"reading"}, 0, false, false)},
	}
	hasMore := map[string]bool{"0": true, "2": true, "4": true}
	f := newLabelsServer(t, pages, hasMore)
	out, err := f.app().callTool(t.Context(), "readeck_labels", json.RawMessage(`{"pages":3,"label":"reading","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	reqs := f.recorded()
	if len(reqs) != 3 {
		t.Fatalf("sparse pages issued %d requests: %v", len(reqs), reqs)
	}
	for i, req := range reqs {
		want := fmt.Sprintf("offset=%d", i*2)
		if !strings.Contains(req, want) {
			t.Fatalf("request %d = %s, want %s", i, req, want)
		}
	}
	if !strings.Contains(out, "bookmarks scanned: 6") || !strings.Contains(out, "matched: 6") || !strings.Contains(out, "more pages: yes") {
		t.Fatalf("sparse header:\n%s", out)
	}
	for i := 1; i <= 6; i++ {
		if !strings.Contains(out, fmt.Sprintf("- Bookmark sparse-%d: ", i)) {
			t.Fatalf("sparse page skipped bookmark %d:\n%s", i, out)
		}
	}
}
