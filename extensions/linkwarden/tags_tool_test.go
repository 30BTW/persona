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
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type tagToolServer struct {
	srv     *httptest.Server
	mu      sync.Mutex
	reqs    []string
	methods []string
	pages   map[string]string
	fail    int
}

func newTagToolServer(t *testing.T, pages map[string]string) *tagToolServer {
	t.Helper()
	f := &tagToolServer{pages: pages}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, r.URL.RequestURI())
		f.methods = append(f.methods, r.Method)
		fail := f.fail
		f.mu.Unlock()
		if fail != 0 {
			w.WriteHeader(fail)
			return
		}
		if r.Method != http.MethodGet || strings.TrimPrefix(r.URL.Path, "/api/v1") != "/search" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		key := r.URL.Query().Get("collectionId") + "|" + r.URL.Query().Get("cursor")
		f.mu.Lock()
		body, ok := f.pages[key]
		f.mu.Unlock()
		if !ok {
			body = searchPageBody(nil, nil)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *tagToolServer) app() *app {
	return &app{client: newClient(f.srv.URL, testKey), receipts: newWriteStore("")}
}

func (f *tagToolServer) setFail(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = status
}

func (f *tagToolServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...)
}

func (f *tagToolServer) recordedMethods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
}

func searchPageBody(links []link, next *int64) string {
	var out struct {
		Data struct {
			Links      []link `json:"links"`
			NextCursor *int64 `json:"nextCursor"`
		} `json:"data"`
	}
	out.Data.Links = links
	out.Data.NextCursor = next
	raw, _ := json.Marshal(out)
	return string(raw)
}

func cursorPtr(n int64) *int64 { return &n }

func tagsObjects(names ...string) json.RawMessage {
	type tagObj struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	objs := make([]tagObj, 0, len(names))
	for i, name := range names {
		objs = append(objs, tagObj{ID: int64(i + 1), Name: name})
	}
	raw, _ := json.Marshal(objs)
	return raw
}

func tagsStrings(names ...string) json.RawMessage {
	raw, _ := json.Marshal(names)
	return raw
}

func tagTestLink(id int64, name string, tags json.RawMessage) link {
	return link{
		ID:          id,
		Name:        name,
		URL:         fmt.Sprintf("https://example.com/%d", id),
		Description: fmt.Sprintf("Summary for %d", id),
		Note:        fmt.Sprintf("Note for %d", id),
		Tags:        tags,
	}
}

func TestTagsSummaryAggregatesAcrossCursorPagesAndDedup(t *testing.T) {
	page1 := []link{
		tagTestLink(1, "Bookmark 1", tagsObjects("Reading", "later")),
		tagTestLink(2, "Bookmark 2", tagsStrings("reading", "Reading")),
		tagTestLink(3, "Bookmark 3", tagsObjects("reading", "news")),
		tagTestLink(3, "Duplicate 3", tagsObjects("other")),
	}
	page2 := []link{
		tagTestLink(4, "Bookmark 4", tagsObjects("later")),
		tagTestLink(5, "Bookmark 5", tagsStrings("later")),
	}
	page3 := []link{
		tagTestLink(6, "Bookmark 6", tagsObjects("other")),
	}
	pages := map[string]string{
		"|":    searchPageBody(page1, cursorPtr(50)),
		"|50":  searchPageBody(page2, cursorPtr(100)),
		"|100": searchPageBody(page3, nil),
	}
	f := newTagToolServer(t, pages)
	a := f.app()
	out, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Linkwarden tags | pages scanned: 2 | bookmarks scanned: 5 | more pages: yes",
		"- later: 3 bookmarks",
		"- Reading: 3 bookmarks",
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
	if len(reqs) != 2 || reqs[0] != "/search" || reqs[1] != "/search?cursor=50" {
		t.Fatalf("requests = %v", reqs)
	}
	for _, m := range f.recordedMethods() {
		if m != http.MethodGet {
			t.Fatalf("non-GET method %s", m)
		}
	}

	out, err = a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pages scanned: 3 | bookmarks scanned: 6 | more pages: no") ||
		!strings.Contains(out, "- other: 1 bookmarks") {
		t.Fatalf("five-page output:\n%s", out)
	}

	// Limit bounds the ranked lines and discloses the cut.
	out, err = a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing top 1 of 3 tags; raise limit to see more.") {
		t.Fatalf("limit disclosure missing:\n%s", out)
	}
	lines := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "- ") {
			lines++
		}
	}
	if lines != 1 {
		t.Fatalf("tag lines = %d, want 1:\n%s", lines, out)
	}

	// An empty library reports the bounded scan with no tags.
	empty := newTagToolServer(t, map[string]string{})
	out, err = empty.app().callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(out, "pages scanned: 1 | bookmarks scanned: 0 | more pages: no") ||
		!strings.Contains(out, "No tags found in the scanned bookmarks.") {
		t.Fatalf("empty library: %v\n%s", err, out)
	}

	// collection_id filters through the verified search endpoint.
	colPages := map[string]string{
		"5|": searchPageBody([]link{tagTestLink(9, "Collected", tagsObjects("collection-tag"))}, nil),
	}
	col := newTagToolServer(t, colPages)
	out, err = col.app().callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"collection_id":5}`))
	if err != nil || !strings.Contains(out, "- collection-tag: 1 bookmarks") {
		t.Fatalf("collection filter: %v\n%s", err, out)
	}
	if reqs := col.recorded(); len(reqs) != 1 || reqs[0] != "/search?collectionId=5" {
		t.Fatalf("collection requests = %v", reqs)
	}
}

func TestTagsTagFilterMatchesExactlyCaseInsensitive(t *testing.T) {
	links := []link{
		tagTestLink(1, "First", tagsObjects("Reading", "read-later")),
		tagTestLink(2, "Second", tagsStrings("read")),
		tagTestLink(3, "Third", tagsObjects("reading")),
	}
	f := newTagToolServer(t, map[string]string{"|": searchPageBody(links, nil)})
	a := f.app()
	out, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":"READING"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `Linkwarden tag "READING" | pages scanned: 1 | bookmarks scanned: 3 | matched: 2 | more pages: no`) {
		t.Fatalf("header:\n%s", out)
	}
	for _, want := range []string{
		"- First",
		"  ID: 1",
		"  URL: https://example.com/1",
		"  Summary: Summary for 1",
		"  Note: Note for 1",
		"- Third",
		"  ID: 3",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("matched summary missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "- Second") || strings.Contains(out, "ID: 2") {
		t.Fatalf("non-matching bookmark leaked:\n%s", out)
	}

	// A tag with controls and BiDi is cleaned before matching and shown redacted/clean.
	cleaned, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":" \u202ereading\u0000 "}`))
	if err != nil || !strings.Contains(cleaned, `Linkwarden tag "reading"`) || !strings.Contains(cleaned, "matched: 2") {
		t.Fatalf("cleaned tag: %v\n%s", err, cleaned)
	}

	// No match still reports the bounded scan.
	none, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":"missing"}`))
	if err != nil || !strings.Contains(none, "matched: 0") || !strings.Contains(none, `No bookmarks with tag "missing" in the scanned bookmarks.`) {
		t.Fatalf("no match: %v\n%s", err, none)
	}
}

func TestTagsTagFilterUsesUnicodeSimpleFoldAndKeepsJoiners(t *testing.T) {
	withZWNJ := "می\u200cخواهم"
	withoutZWNJ := "میخواهم"
	links := []link{
		tagTestLink(1, "Long s", tagsObjects("ſtring")),
		tagTestLink(2, "Kelvin one", tagsObjects("Kelvin")),
		tagTestLink(3, "Kelvin two", tagsStrings("\u212aelvin")),
		tagTestLink(4, "ZWNJ", tagsObjects(withZWNJ)),
		tagTestLink(5, "Plain", tagsObjects(withoutZWNJ)),
	}
	f := newTagToolServer(t, map[string]string{"|": searchPageBody(links, nil)})
	a := f.app()
	out, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":"string"}`))
	if err != nil || !strings.Contains(out, "- Long s") || strings.Contains(out, "- Plain") {
		t.Fatalf("long-s fold match: %v\n%s", err, out)
	}
	out, err = a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":"kelvin"}`))
	if err != nil || !strings.Contains(out, "matched: 2") || !strings.Contains(out, "- Kelvin one") || !strings.Contains(out, "- Kelvin two") {
		t.Fatalf("kelvin fold match: %v\n%s", err, out)
	}
	out, err = a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":"`+withZWNJ+`"}`))
	if err != nil || !strings.Contains(out, "matched: 1") || !strings.Contains(out, "- ZWNJ") || strings.Contains(out, "- Plain") {
		t.Fatalf("ZWNJ exact match: %v\n%s", err, out)
	}
}

func TestTagsRejectsInvalidArguments(t *testing.T) {
	f := newTagToolServer(t, map[string]string{})
	a := f.app()
	longTag := strings.Repeat("t", maxTagRunes+1)
	longCJKTag := strings.Repeat("标", maxTagRunes+1)
	cases := map[string][]byte{
		"unknown field":             []byte(`{"tag":"a","extra":1}`),
		"unknown case field":        []byte(`{"TAG":"a"}`),
		"duplicate key":             []byte(`{"tag":"a","tag":"b"}`),
		"case-folded duplicate":     []byte(`{"tag":"a","TAG":"b"}`),
		"pages duplicate":           []byte(`{"pages":1,"PAGES":2}`),
		"collection wrong string":   []byte(`{"collection_id":"5"}`),
		"collection wrong bool":     []byte(`{"collection_id":true}`),
		"collection fractional":     []byte(`{"collection_id":1.5}`),
		"collection null":           []byte(`{"collection_id":null}`),
		"collection zero":           []byte(`{"collection_id":0}`),
		"collection negative":       []byte(`{"collection_id":-1}`),
		"tag wrong type number":     []byte(`{"tag":5}`),
		"tag wrong type bool":       []byte(`{"tag":true}`),
		"tag wrong type object":     []byte(`{"tag":{}}`),
		"tag wrong type array":      []byte(`{"tag":[]}`),
		"tag null":                  []byte(`{"tag":null}`),
		"tag explicit empty":        []byte(`{"tag":""}`),
		"tag only spaces":           []byte(`{"tag":"   "}`),
		"tag too long":              []byte(`{"tag":"` + longTag + `"}`),
		"tag cjk too long":          []byte(`{"tag":"` + longCJKTag + `"}`),
		"tag only bidi":             []byte(`{"tag":"\u202e\u200e"}`),
		"tag only control":          []byte(`{"tag":"\u0000\t"}`),
		"tag only zero width":       []byte(`{"tag":"\u200b"}`),
		"tag only bom":              []byte(`{"tag":"\ufeff"}`),
		"tag only zwj":              []byte(`{"tag":"\u200d"}`),
		"tag only zwnj":             []byte(`{"tag":"\u200c"}`),
		"tag lone high surrogate":   []byte(`{"tag":"\ud800"}`),
		"tag lone low surrogate":    []byte(`{"tag":"\udc00"}`),
		"tag high nonlow surrogate": []byte(`{"tag":"\ud800\u0041"}`),
		"tag high high surrogate":   []byte(`{"tag":"\ud83d\ud83d"}`),
		"tag split surrogate":       []byte(`{"tag":"a\ud800b"}`),
		"pages wrong type":          []byte(`{"pages":"2"}`),
		"pages bool":                []byte(`{"pages":true}`),
		"pages fractional":          []byte(`{"pages":1.5}`),
		"pages null":                []byte(`{"pages":null}`),
		"pages zero":                []byte(`{"pages":0}`),
		"pages too high":            []byte(`{"pages":6}`),
		"pages negative":            []byte(`{"pages":-1}`),
		"limit wrong type":          []byte(`{"limit":"5"}`),
		"limit bool":                []byte(`{"limit":false}`),
		"limit fractional":          []byte(`{"limit":2.5}`),
		"limit null":                []byte(`{"limit":null}`),
		"limit zero":                []byte(`{"limit":0}`),
		"limit too high":            []byte(`{"limit":51}`),
		"limit negative":            []byte(`{"limit":-1}`),
		"trailing token":            []byte(`{"tag":"a"} {}`),
		"array root":                []byte(`[]`),
		"string root":               []byte(`"a"`),
		"number root":               []byte(`123`),
		"deep nesting":              []byte(strings.Repeat(`{"a":`, 70) + `{}` + strings.Repeat(`}`, 70)),
		"oversized payload":         []byte(`{"tag":"` + strings.Repeat("x", maxArgsBytes+10) + `"}`),
		"invalid UTF-8":             {'{', '"', 't', 'a', 'g', '"', ':', '"', 0xff, '"', '}'},
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := a.callTool(t.Context(), "linkwarden_tags", raw); err == nil {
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
		`{"tag":"\ud83d\ude00"}`,
		`{"collection_id":1}`,
		`{"pages":1,"limit":1}`,
		`{"pages":5,"limit":50}`,
		`{"tag":"x","collection_id":5,"pages":1,"limit":50}`,
	} {
		if _, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(raw)); err != nil {
			t.Fatalf("rejected valid arguments %s: %v", raw, err)
		}
	}
}

func TestTagsRedactsSecretsAndUnsafeURLs(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	leaky := tagTestLink(1, "Title "+testKey, tagsObjects("secret-"+testKey, "reading", "Authorization: Bearer abc123"))
	leaky.Description = "Summary https://user:secretpass@example.com/a Authorization: Bearer headersecret"
	leaky.Note = "Note " + testKey + " Basic dXNlcjpwYXNz"
	leaky.URL = "https://example.com/article?key=" + testKey
	leaky.Collection = &collection{ID: 5, Name: "Col " + testKey}
	safe := tagTestLink(2, "Safe", tagsObjects("reading"))
	unsafe := tagTestLink(3, "Unsafe", tagsObjects("reading"))
	unsafe.URL = "https://user:pass@example.com/private"
	insecure := tagTestLink(4, "Insecure", tagsObjects("reading"))
	insecure.URL = "http://example.com/insecure"
	upper := tagTestLink(5, "Upper", tagsObjects("reading"))
	upper.URL = "HTTPS://example.com/upper"
	f := newTagToolServer(t, map[string]string{"|": searchPageBody([]link{leaky, safe, unsafe, insecure, upper}, nil)})
	a := f.app()

	summary, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testKey, "secretpass", "proxypass", "proxyuser", "abc123", "headersecret", "dXNlcjpwYXNz"} {
		if strings.Contains(summary, leak) {
			t.Fatalf("summary leaks %q:\n%s", leak, summary)
		}
	}
	if !strings.Contains(summary, "[REDACTED]") || !strings.Contains(summary, "reading: 5 bookmarks") || !strings.Contains(summary, "Authorization: [REDACTED]") {
		t.Fatalf("summary missing redaction or counts:\n%s", summary)
	}

	out, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":"reading"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testKey, "secretpass", "proxypass", "proxyuser", "abc123", "headersecret", "dXNlcjpwYXNz", "user:pass"} {
		if strings.Contains(out, leak) {
			t.Fatalf("tag output leaks %q:\n%s", leak, out)
		}
	}
	for _, want := range []string{
		"  URL: none",
		"  URL: https://example.com/2",
		"  URL: https://example.com/upper",
		"  Summary: Summary https://[REDACTED]@example.com/a Authorization: [REDACTED]",
		"  Note: Note [REDACTED] Basic [REDACTED]",
		"| collection: Col [REDACTED]",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("tag output missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "  URL: none") {
		t.Fatalf("credential URL was not omitted:\n%s", out)
	}

	// A requested tag carrying the key is redacted before matching and output,
	// and matches the same redacted stored tag without leaking the key.
	secretMatch, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":"secret-`+testKey+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(secretMatch, testKey) || !strings.Contains(secretMatch, `Linkwarden tag "secret-[REDACTED]"`) || !strings.Contains(secretMatch, "matched: 1") {
		t.Fatalf("secret tag match:\n%s", secretMatch)
	}
	partial, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":"secret-"}`))
	if err != nil || strings.Contains(partial, "matched: 1") {
		t.Fatalf("partial tag matched secret tag: %v\n%s", err, partial)
	}
}

func TestTagsErrorsAreRedactedAndUpdateStatus(t *testing.T) {
	f := newTagToolServer(t, map[string]string{})
	a := f.app()
	f.setFail(http.StatusUnauthorized)
	if _, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{}`)); !errors.Is(err, errToken) || strings.Contains(err.Error(), testKey) {
		t.Fatalf("401 error = %v", err)
	}
	if st := a.status()["state"]; st != "not_signed_in" {
		t.Fatalf("status after 401 = %v", st)
	}
	f.setFail(http.StatusTooManyRequests)
	if _, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{}`)); !errors.Is(err, errRateLimited) {
		t.Fatalf("429 error = %v", err)
	}
	if st := a.status()["state"]; st != "rate_limited" {
		t.Fatalf("status after 429 = %v", st)
	}
	f.setFail(http.StatusInternalServerError)
	if _, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{}`)); err == nil {
		t.Fatal("500 error accepted")
	}

	// Transport errors carrying the token or proxy credentials stay redacted.
	c := newClient("https://linkwarden.example.com/api/v1", testKey)
	c.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(`Get "http://proxyuser:proxypass@linkwarden.example.com/api/v1/search": Bearer ` + testKey)
	})}
	a2 := &app{client: c, receipts: newWriteStore("")}
	_, err := a2.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{}`))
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

func TestTagsToolListedSchemaAndReadOnly(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured valid call = %v", err)
	}
	// Strict argument validation runs before configuration checks.
	if _, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":null}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unconfigured invalid call = %v", err)
	}

	raw, err := a.connector(t.Context(), "tools.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(raw)
	var listed struct {
		Tools []tool `json:"tools"`
	}
	if err := json.Unmarshal(data, &listed); err != nil {
		t.Fatal(err)
	}
	var found *tool
	for i := range listed.Tools {
		if listed.Tools[i].Name == "linkwarden_tags" {
			found = &listed.Tools[i]
		}
	}
	if found == nil {
		t.Fatalf("linkwarden_tags missing from tools.list: %s", data)
	}
	props, _ := found.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"collection_id", "tag", "pages", "limit"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("schema missing %q: %+v", key, found.InputSchema)
		}
	}
	if got, _ := props["tag"].(map[string]any); got["type"] != "string" || got["minLength"] != float64(1) || got["maxLength"] != float64(maxTagRunes) {
		t.Fatalf("tag schema = %+v", got)
	}
	if got, _ := props["collection_id"].(map[string]any); got["type"] != "integer" || got["minimum"] != float64(1) {
		t.Fatalf("collection_id schema = %+v", got)
	}
	if got, _ := props["pages"].(map[string]any); got["type"] != "integer" || got["minimum"] != float64(1) || got["maximum"] != float64(maxTagScanPages) || got["default"] != float64(defaultTagScanPages) {
		t.Fatalf("pages schema = %+v", got)
	}
	if got, _ := props["limit"].(map[string]any); got["type"] != "integer" || got["minimum"] != float64(1) || got["maximum"] != float64(maxTagLimit) || got["default"] != float64(defaultTagLimit) {
		t.Fatalf("limit schema = %+v", got)
	}

	actions, err := a.connector(t.Context(), "actions.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	actionData, _ := json.Marshal(actions)
	if strings.Contains(string(actionData), "linkwarden_tags") {
		t.Fatalf("linkwarden_tags must stay read-only, not an action: %s", actionData)
	}

	// Existing tool contracts are unchanged.
	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"linkwarden_search", `{"query":"x","collection_id":-1}`, "invalid search or collection ID"},
		{"linkwarden_search", `{"query":5}`, "invalid arguments"},
		{"linkwarden_read", `{"id":0}`, "link ID must be positive"},
		{"linkwarden_collections", `{}`, "not configured"},
		{"linkwarden_search", `{}`, "not configured"},
		{"linkwarden_save", `{"url":"file:///tmp/x"}`, "not configured"},
		{"linkwarden_archive", `{"id":0}`, "not configured"},
	} {
		var err error
		if tc.name == "linkwarden_save" || tc.name == "linkwarden_archive" {
			_, err = a.doAction(t.Context(), "contract-"+tc.name+tc.args, tc.name, json.RawMessage(tc.args))
		} else {
			_, err = a.callTool(t.Context(), tc.name, json.RawMessage(tc.args))
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s %s: err=%v want %q", tc.name, tc.args, err, tc.want)
		}
	}
}

func TestTagsConcurrentCallsAreRaceFree(t *testing.T) {
	var links []link
	for i := int64(1); i <= 80; i++ {
		links = append(links, tagTestLink(i, fmt.Sprintf("L%d", i), tagsObjects("reading", "later", "news")))
	}
	pages := map[string]string{
		"|":   searchPageBody(links[:50], cursorPtr(50)),
		"|50": searchPageBody(links[50:], nil),
	}
	f := newTagToolServer(t, pages)
	a := f.app()
	args := []string{
		`{"pages":2,"limit":5}`,
		`{"tag":"reading","limit":10}`,
		`{"pages":1}`,
		`{"tag":"LATER","pages":2}`,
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
				if _, err := a.callTool(ctx, "linkwarden_tags", json.RawMessage(args[(i+j)%len(args)])); err != nil {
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
	makePages := func(id int64, tag string) map[string]string {
		return map[string]string{
			"|": searchPageBody([]link{
				tagTestLink(id, "First", tagsObjects(tag, "later")),
				tagTestLink(id+1, "Second", tagsStrings(tag)),
			}, nil),
		}
	}
	srvA := newTagToolServer(t, makePages(1, "reading"))
	srvB := newTagToolServer(t, makePages(100, "reading"))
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
			args := []string{`{}`, `{"tag":"reading"}`, `{"pages":1}`}[i%3]
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := a.callTool(ctx, "linkwarden_tags", json.RawMessage(args)); err != nil {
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

func TestTagsOutputStaysWithinByteAndRuneLimits(t *testing.T) {
	var links []link
	longTitle := strings.Repeat("长", 2000)
	longNote := strings.Repeat("注", 2000)
	longSummary := strings.Repeat("摘", 2000)
	longURL := "https://example.com/" + strings.Repeat("a", 900)
	for i := int64(0); i < 100; i++ {
		names := []string{"safe"}
		for j := range 20 {
			names = append(names, fmt.Sprintf("%s-%d-%d", strings.Repeat("标", 200), i, j))
		}
		item := tagTestLink(i+1, longTitle, tagsObjects(names...))
		item.Note = longNote
		item.Description = longSummary
		item.URL = longURL
		links = append(links, item)
	}
	f := newTagToolServer(t, map[string]string{
		"|":   searchPageBody(links[:50], cursorPtr(50)),
		"|50": searchPageBody(links[50:], nil),
	})
	a := f.app()
	out, err := a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxTagOutputBytes || utf8.RuneCountInString(out) > maxTagOutputRunes {
		t.Fatalf("summary output is %d bytes and %d runes", len(out), utf8.RuneCountInString(out))
	}
	out, err = a.callTool(t.Context(), "linkwarden_tags", json.RawMessage(`{"tag":"safe","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxTagOutputBytes || utf8.RuneCountInString(out) > maxTagOutputRunes {
		t.Fatalf("tag output is %d bytes and %d runes", len(out), utf8.RuneCountInString(out))
	}
	if !strings.HasSuffix(out, "…") {
		t.Fatalf("clipped tag output should end with an ellipsis: %q", out[max(0, len(out)-20):])
	}
	// Ensure the body is non-empty and does not silently drop below the cap.
	if len(out) < maxTagOutputBytes/2 {
		t.Fatalf("clipped output unexpectedly short: %d bytes", len(out))
	}
}
