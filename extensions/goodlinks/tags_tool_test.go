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

type tagsServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	reqs   []string
	method []string
	pages  map[string]linkPage
	fail   int
}

func newTagsServer(t *testing.T, pages map[string]linkPage) *tagsServer {
	f := &tagsServer{pages: pages}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, r.URL.RequestURI())
		f.method = append(f.method, r.Method)
		fail := f.fail
		f.mu.Unlock()
		if fail != 0 {
			w.WriteHeader(fail)
			return
		}
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/v1/lists/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		offset := r.URL.Query().Get("offset")
		page, ok := f.pages[offset]
		if !ok {
			page = linkPage{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *tagsServer) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func (f *tagsServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func tagTestLink(id string, tags []string, read, starred, highlighted bool) link {
	item := link{
		ID:          id,
		URL:         "https://articles.example.com/" + id,
		Title:       "Article " + id,
		Author:      "Author " + id,
		Tags:        tags,
		Starred:     starred,
		Highlighted: highlighted,
	}
	if read {
		at := "2026-11-10T10:00:00Z"
		item.ReadAt = &at
	}
	return item
}

func TestTagsSummaryAggregatesAcrossBoundedPages(t *testing.T) {
	pages := map[string]linkPage{
		"0": {Data: []link{
			tagTestLink("link-1", []string{"Reading", "later"}, false, true, true),
			tagTestLink("link-2", []string{"reading", "Reading"}, true, false, false),
			tagTestLink("link-3", []string{"reading"}, false, false, false),
		}, HasMore: true},
		"3": {Data: []link{
			tagTestLink("link-4", []string{"later"}, false, true, true),
			tagTestLink("link-5", []string{"later", "Reading"}, true, true, false),
		}, HasMore: true},
		"5": {Data: []link{tagTestLink("link-6", []string{"other"}, false, false, false)}, HasMore: false},
	}
	f := newTagsServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"GoodLinks tags | list: all | pages scanned: 2 | articles scanned: 5 | unread: 3 | starred: 3 | highlighted: 2 | more pages: yes",
		"- Reading: 4 articles (unread: 2, starred: 2)",
		"- later: 3 articles (unread: 2, starred: 3)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "- Reading:") > strings.Index(out, "- later:") {
		t.Fatalf("tags not sorted by count then name:\n%s", out)
	}
	if strings.Contains(out, "other") {
		t.Fatalf("default two pages must not scan page three:\n%s", out)
	}
	reqs := f.recorded()
	if len(reqs) != 2 || !strings.Contains(reqs[0], "/api/v1/lists/all?") || !strings.Contains(reqs[0], "offset=0") || !strings.Contains(reqs[0], "limit=50") ||
		!strings.Contains(reqs[1], "offset=3") {
		t.Fatalf("requests = %v", reqs)
	}
	for _, req := range reqs {
		if strings.Contains(req, "autoDownload") || strings.Contains(req, "content") || strings.Contains(req, "PATCH") {
			t.Fatalf("unexpected read path: %s", req)
		}
	}

	// Five pages scans the third page as well and reports no more pages.
	out, err = a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"pages":5,"list":"unread"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "articles scanned: 6") || !strings.Contains(out, "more pages: no") || !strings.Contains(out, "- other: 1 articles") {
		t.Fatalf("five-page output:\n%s", out)
	}
	reqs = f.recorded()
	if !strings.Contains(reqs[len(reqs)-1], "/api/v1/lists/unread?") {
		t.Fatalf("list=unread did not select the unread endpoint: %v", reqs)
	}
}

func TestTagsTagFilterMatchesExactlyCaseInsensitive(t *testing.T) {
	unsafe := tagTestLink("link-3", []string{"reading"}, false, true, false)
	unsafe.URL = "http://articles.example.com/insecure"
	pages := map[string]linkPage{"0": {Data: []link{
		tagTestLink("link-1", []string{"Reading", "read-later"}, false, true, true),
		tagTestLink("link-2", []string{"read"}, true, false, false),
		unsafe,
	}, HasMore: false}}
	f := newTagsServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"tag":"READING"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `GoodLinks tag "READING"`) || !strings.Contains(out, "matched: 2") {
		t.Fatalf("header:\n%s", out)
	}
	if !strings.Contains(out, "- Link link-1: Article link-1") || !strings.Contains(out, "Author: Author link-1 | read: no | starred: yes | highlighted: yes | url: https://articles.example.com/link-1") {
		t.Fatalf("matched link summary:\n%s", out)
	}
	if !strings.Contains(out, "- Link link-3: Article link-3") || !strings.Contains(out, "url: none") {
		t.Fatalf("unsafe URL must not be emitted:\n%s", out)
	}
	if strings.Contains(out, "- Link link-2:") {
		t.Fatalf("non-matching link listed:\n%s", out)
	}

	// Control characters, BiDi overrides and outer spaces are cleaned before matching.
	out, err = a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"tag":" rea\u202eding\u0000 "}`))
	if err != nil || !strings.Contains(out, "matched: 2") {
		t.Fatalf("cleaned tag filter: %v\n%s", err, out)
	}

	// No matches still reports the bounded scan.
	out, err = a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"tag":"missing"}`))
	if err != nil || !strings.Contains(out, "matched: 0") || !strings.Contains(out, `No links with tag "missing"`) {
		t.Fatalf("empty tag match: %v\n%s", err, out)
	}
}

func TestTagsLimitAndPaginationBounds(t *testing.T) {
	links := make([]link, 0, 60)
	for i := range 60 {
		tags := []string{"alpha", "beta"}
		if i%3 == 0 {
			tags = append(tags, "gamma")
		}
		links = append(links, tagTestLink(fmt.Sprintf("link-%02d", i), tags, false, i%2 == 0, false))
	}
	pages := map[string]linkPage{
		"0":  {Data: links[:50], HasMore: true},
		"50": {Data: links[50:], HasMore: true},
		"60": {Data: []link{}, HasMore: true},
	}
	f := newTagsServer(t, pages)
	a := f.app()

	// Summary limit trims the ranking with a clear disclosure.
	out, err := a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"pages":2,"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- alpha: 60 articles") || !strings.Contains(out, "- beta: 60 articles") ||
		!strings.Contains(out, "Showing top 2 of 3 tags; raise limit to see more.") {
		t.Fatalf("summary limit:\n%s", out)
	}
	if strings.Index(out, "- alpha:") > strings.Index(out, "- beta:") {
		t.Fatalf("equal counts must sort by tag name ascending:\n%s", out)
	}

	// Tag mode limit trims matched links and reports the true matched count.
	out, err = a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"pages":2,"tag":"gamma","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 20") || !strings.Contains(out, "Showing first 1 of 20 matched links; raise limit to see more.") ||
		strings.Count(out, "- Link ") != 1 {
		t.Fatalf("tag limit:\n%s", out)
	}

	// An empty page stops even when the server claims more.
	before := len(f.recorded())
	out, err = a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"pages":5}`))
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
	dupPages := map[string]linkPage{
		"0": {Data: []link{tagTestLink("dup", []string{"x"}, false, false, false)}, HasMore: true},
		"1": {Data: []link{tagTestLink("dup", []string{"x"}, false, false, false), tagTestLink("new", []string{"x"}, false, false, false)}, HasMore: false},
	}
	df := newTagsServer(t, dupPages)
	out, err = df.app().callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "articles scanned: 2") || !strings.Contains(out, "- x: 2 articles") {
		t.Fatalf("duplicate IDs counted twice:\n%s", out)
	}
}

func TestTagsRejectsInvalidArguments(t *testing.T) {
	f := newTagsServer(t, map[string]linkPage{})
	a := f.app()
	longTag := strings.Repeat("t", maxTagRunes+1)
	cases := map[string][]byte{
		"unknown field":          []byte(`{"list":"all","extra":1}`),
		"duplicate key":          []byte(`{"list":"all","list":"unread"}`),
		"case-folded duplicate":  []byte(`{"list":"all","LIST":"unread"}`),
		"list wrong type":        []byte(`{"list":5}`),
		"list null":              []byte(`{"list":null}`),
		"list invalid value":     []byte(`{"list":"read"}`),
		"list wrong case":        []byte(`{"list":"All"}`),
		"list empty string":      []byte(`{"list":""}`),
		"tag wrong type":         []byte(`{"tag":true}`),
		"tag null":               []byte(`{"tag":null}`),
		"tag empty string":       []byte(`{"tag":""}`),
		"tag too long":           []byte(`{"tag":"` + longTag + `"}`),
		"tag only bidi":          []byte(`{"tag":"\u202e\u200e"}`),
		"tag only control":       []byte(`{"tag":"\u0000\t"}`),
		"tag only zero width":    []byte(`{"tag":"\u200b"}`),
		"tag only bom":           []byte(`{"tag":"\ufeff"}`),
		"tag only zwj":           []byte(`{"tag":"\u200d"}`),
		"tag only zwnj":          []byte(`{"tag":"\u200c"}`),
		"tag only spaces":        []byte(`{"tag":"   "}`),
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
		"trailing token":         []byte(`{"list":"all"} {}`),
		"array root":             []byte(`[]`),
		"string root":            []byte(`"all"`),
		"deep nesting":           []byte(strings.Repeat(`{"a":`, 70) + `{}` + strings.Repeat(`}`, 70)),
		"oversized payload":      []byte(`{"tag":"` + strings.Repeat("x", maxArgsBytes+10) + `"}`),
		"invalid UTF-8":          {'{', '"', 't', 'a', 'g', '"', ':', '"', 0xff, '"', '}'},
		"escaped control in tag": []byte(`{"tag":"\u0007\u202e"}`),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := a.callTool(t.Context(), "goodlinks_tags", raw); err == nil {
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
		`{"list":"all","pages":1,"limit":1}`,
		`{"list":"unread","pages":5,"limit":50}`,
		`{"list":"starred","tag":"` + strings.Repeat("t", maxTagRunes) + `"}`,
	} {
		if _, err := a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(raw)); err != nil {
			t.Fatalf("rejected valid arguments %s: %v", raw, err)
		}
	}
}

func TestTagsErrorsAreRedactedAndReadOnly(t *testing.T) {
	f := newTagsServer(t, map[string]linkPage{"0": {Data: []link{tagTestLink("link-1", []string{"reading"}, false, false, false)}}})
	a := f.app()
	out, err := a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"tag":"reading"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testToken, f.srv.URL, "127.0.0.1"} {
		if strings.Contains(out, leak) {
			t.Fatalf("output leaks %q:\n%s", leak, out)
		}
	}
	f.mu.Lock()
	methods := append([]string(nil), f.method...)
	f.mu.Unlock()
	for _, m := range methods {
		if m != http.MethodGet {
			t.Fatalf("goodlinks_tags issued a non-GET request: %v", methods)
		}
	}

	f.fail = http.StatusUnauthorized
	if _, err := a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{}`)); !errors.Is(err, errToken) || strings.Contains(err.Error(), testToken) {
		t.Fatalf("401 error = %v", err)
	}
	f.fail = http.StatusTooManyRequests
	if _, err := a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{}`)); !errors.Is(err, errRateLimited) {
		t.Fatalf("429 error = %v", err)
	}

	// Transport errors carrying the token or proxy credentials stay redacted.
	c := newClient("http://127.0.0.1:9428", testToken)
	c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(`Get "http://proxyuser:proxypass@127.0.0.1:9428/api/v1/lists/all": Bearer ` + testToken)
	})
	a2 := &app{client: c, receipts: newWriteStore("")}
	_, err = a2.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{}`))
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
}

func TestTagsToolListedAndRequiresConfiguration(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{}`)); !errors.Is(err, errNotConfigured) {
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
		if listed.Tools[i].Name == "goodlinks_tags" {
			found = &listed.Tools[i]
		}
	}
	if found == nil {
		t.Fatalf("goodlinks_tags missing from tools.list: %s", data)
	}
	props, _ := found.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"list", "tag", "pages", "limit"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("schema missing %q: %+v", key, found.InputSchema)
		}
	}
	if enum, _ := props["list"].(map[string]any)["enum"].([]any); len(enum) != 3 {
		t.Fatalf("list enum = %+v", props["list"])
	}
	if got := props["pages"].(map[string]any); got["minimum"] != float64(1) || got["maximum"] != float64(maxTagScanPages) {
		t.Fatalf("pages schema = %+v", got)
	}
	if got := props["limit"].(map[string]any); got["minimum"] != float64(1) || got["maximum"] != float64(maxTagLimit) {
		t.Fatalf("limit schema = %+v", got)
	}
	if got := props["tag"].(map[string]any); got["minLength"] != float64(1) || got["maxLength"] != float64(maxTagRunes) {
		t.Fatalf("tag schema = %+v", got)
	}
}

func TestTagsConcurrentCallsAreRaceFree(t *testing.T) {
	links := make([]link, 0, 80)
	for i := range 80 {
		links = append(links, tagTestLink(fmt.Sprintf("link-%02d", i), []string{"reading", "later", "news"}, i%2 == 0, i%3 == 0, i%5 == 0))
	}
	pages := map[string]linkPage{
		"0":  {Data: links[:50], HasMore: true},
		"50": {Data: links[50:], HasMore: false},
	}
	f := newTagsServer(t, pages)
	a := f.app()
	args := []string{
		`{"list":"all","pages":2,"limit":5}`,
		`{"list":"unread","tag":"reading","limit":10}`,
		`{"list":"starred","pages":1}`,
		`{"tag":"LATER"}`,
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
				if _, err := a.callTool(ctx, "goodlinks_tags", json.RawMessage(args[(i+j)%len(args)])); err != nil {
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

func TestTagsTagFilterUsesUnicodeSimpleFold(t *testing.T) {
	pages := map[string]linkPage{"0": {Data: []link{
		tagTestLink("link-fold-s", []string{"ſtring"}, false, false, false),
		tagTestLink("link-fold-k", []string{"Kelvin"}, false, false, false),
		tagTestLink("link-fold-k2", []string{"\u212aelvin"}, false, false, false),
		tagTestLink("link-plain", []string{"other"}, false, false, false),
	}}}
	f := newTagsServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"tag":"string"}`))
	if err != nil || !strings.Contains(out, "- Link link-fold-s:") || strings.Contains(out, "- Link link-plain:") {
		t.Fatalf("long-s fold match: %v\n%s", err, out)
	}
	out, err = a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"tag":"kelvin"}`))
	if err != nil || !strings.Contains(out, "matched: 2") || !strings.Contains(out, "- Link link-fold-k:") || !strings.Contains(out, "- Link link-fold-k2:") {
		t.Fatalf("kelvin fold match: %v\n%s", err, out)
	}
}

func TestTagsPreserveJoinersInLegitimateTags(t *testing.T) {
	withZWNJ := "می\u200cخواهم"
	withoutZWNJ := "میخواهم"
	pages := map[string]linkPage{"0": {Data: []link{
		tagTestLink("link-zwnj", []string{withZWNJ}, false, false, false),
		tagTestLink("link-plain", []string{withoutZWNJ}, false, false, false),
	}}}
	f := newTagsServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "- "+withZWNJ+": 1 articles") || !strings.Contains(out, "- "+withoutZWNJ+": 1 articles") {
		t.Fatalf("ZWNJ tags merged or dropped:\n%s", out)
	}
	args, _ := json.Marshal(map[string]any{"tag": withZWNJ})
	out, err = a.callTool(t.Context(), "goodlinks_tags", args)
	if err != nil || !strings.Contains(out, "matched: 1") || !strings.Contains(out, "- Link link-zwnj:") || strings.Contains(out, "- Link link-plain:") {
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
		item := tagTestLink(fmt.Sprintf("link-%d", i), []string{"safe"}, false, false, false)
		item.URL = tc.url
		f := newTagsServer(t, map[string]linkPage{"0": {Data: []link{item}}})
		out, err := f.app().callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"tag":"safe"}`))
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if !strings.Contains(out, "url: "+tc.want+"\n") {
			t.Fatalf("case %d url=%q want %q:\n%s", i, tc.url, tc.want, out)
		}
	}

	// Many long CJK titles, authors and URLs are clipped to both the rune and
	// byte caps.
	var links []link
	longTitle := strings.Repeat("长", 2000)
	longAuthor := strings.Repeat("作", 2000)
	longURL := "https://articles.example.com/" + strings.Repeat("a", 900)
	for i := range 100 {
		item := link{
			ID:     fmt.Sprintf("link-cjk-%d", i),
			Title:  longTitle,
			Author: longAuthor,
			URL:    longURL,
			Tags:   []string{"safe"},
		}
		for j := range 20 {
			item.Tags = append(item.Tags, fmt.Sprintf("%s-%d-%d", strings.Repeat("标", 200), i, j))
		}
		links = append(links, item)
	}
	f := newTagsServer(t, map[string]linkPage{
		"0":  {Data: links[:50], HasMore: true},
		"50": {Data: links[50:], HasMore: false},
	})
	out, err := f.app().callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxTagOutputBytes || len([]rune(out)) > maxTagOutputRunes {
		t.Fatalf("summary output is %d bytes and %d runes", len(out), len([]rune(out)))
	}
	out, err = f.app().callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"tag":"safe","limit":50}`))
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

func TestTagsScanPageOffsetsAreBounded(t *testing.T) {
	pages := map[string]linkPage{}
	for i := range maxTagScanPages {
		pages[strconv.Itoa(i)] = linkPage{
			Data:    []link{tagTestLink(fmt.Sprintf("link-%d", i), []string{"x"}, false, false, false)},
			HasMore: true,
		}
	}
	f := newTagsServer(t, pages)
	if _, err := f.app().callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"pages":5}`)); err != nil {
		t.Fatal(err)
	}
	reqs := f.recorded()
	if len(reqs) != maxTagScanPages {
		t.Fatalf("pages=5 issued %d requests: %v", len(reqs), reqs)
	}
	for i, req := range reqs {
		want := fmt.Sprintf("offset=%d", i)
		if !strings.Contains(req, want) {
			t.Fatalf("request %d = %s, want %s", i, req, want)
		}
	}
}

func TestTagsSparsePagesAdvanceOffsetByReturnedCount(t *testing.T) {
	pages := map[string]linkPage{
		"0": {Data: []link{
			tagTestLink("sparse-1", []string{"reading"}, false, false, false),
			tagTestLink("sparse-2", []string{"reading"}, false, false, false),
		}, HasMore: true},
		"2": {Data: []link{
			tagTestLink("sparse-3", []string{"reading"}, false, false, false),
			tagTestLink("sparse-4", []string{"reading"}, false, false, false),
		}, HasMore: true},
		"4": {Data: []link{
			tagTestLink("sparse-5", []string{"reading"}, false, false, false),
			tagTestLink("sparse-6", []string{"reading"}, false, false, false),
		}, HasMore: true},
	}
	f := newTagsServer(t, pages)
	out, err := f.app().callTool(t.Context(), "goodlinks_tags", json.RawMessage(`{"pages":3,"tag":"reading","limit":50}`))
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
	if !strings.Contains(out, "articles scanned: 6") || !strings.Contains(out, "matched: 6") || !strings.Contains(out, "more pages: yes") {
		t.Fatalf("sparse header:\n%s", out)
	}
	for i := 1; i <= 6; i++ {
		if !strings.Contains(out, fmt.Sprintf("- Link sparse-%d: ", i)) {
			t.Fatalf("sparse page skipped link %d:\n%s", i, out)
		}
	}
}
