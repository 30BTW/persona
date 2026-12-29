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
	"unicode/utf8"
)

type recentFixture struct {
	srv        *httptest.Server
	mu         sync.Mutex
	methods    []string
	requests   []string
	pages      []page
	failStatus int
	repeatPage bool
}

func newRecentFixture(t *testing.T, pages []page) *recentFixture {
	f := &recentFixture{pages: pages}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.methods = append(f.methods, r.Method)
		f.requests = append(f.requests, r.URL.RequestURI())
		fail := f.failStatus
		repeat := f.repeatPage
		all := append([]page(nil), f.pages...)
		f.mu.Unlock()
		if fail != 0 {
			w.WriteHeader(fail)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/pages" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		count, _ := strconv.Atoi(r.URL.Query().Get("count"))
		if count <= 0 {
			count = 50
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		bookFilter := r.URL.Query().Get("filter[book_id]")
		var filtered []page
		for _, item := range all {
			if bookFilter != "" && strconv.FormatInt(item.BookID, 10) != bookFilter {
				continue
			}
			filtered = append(filtered, item)
		}
		if repeat {
			offset = 0
		}
		if offset > len(filtered) {
			offset = len(filtered)
		}
		end := min(offset+count, len(filtered))
		total := len(filtered)
		if repeat {
			total = 100
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(listPage[page]{Data: filtered[offset:end], Total: total})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *recentFixture) app() *app {
	c := newClient(f.srv.URL, testTokenID, testTokenSecret)
	c.http = f.srv.Client()
	return &app{client: c, receipts: newWriteStore("")}
}

func (f *recentFixture) snapshotRequests() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...), append([]string(nil), f.requests...)
}

func recentOrder(text string) []string {
	var ids []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "- Page #") {
			rest := strings.TrimPrefix(line, "- Page #")
			id, _, _ := strings.Cut(rest, ":")
			ids = append(ids, id)
		}
	}
	return ids
}

func TestRecentToolRejectsInvalidArgumentsBeforeConfigAndPreservesOtherTools(t *testing.T) {
	invalid := map[string]json.RawMessage{
		"unknown field":         json.RawMessage(`{"offset":50}`),
		"duplicate key":         json.RawMessage(`{"limit":1,"limit":2}`),
		"case folded duplicate": json.RawMessage(`{"limit":1,"LIMIT":2}`),
		"wrong case field":      json.RawMessage(`{"LIMIT":2}`),
		"null book id":          json.RawMessage(`{"book_id":null}`),
		"null drafts":           json.RawMessage(`{"include_drafts":null}`),
		"null templates":        json.RawMessage(`{"include_templates":null}`),
		"null limit":            json.RawMessage(`{"limit":null}`),
		"top level null":        json.RawMessage(`null`),
		"string book id":        json.RawMessage(`{"book_id":"7"}`),
		"bool book id":          json.RawMessage(`{"book_id":true}`),
		"fraction book id":      json.RawMessage(`{"book_id":7.5}`),
		"string drafts":         json.RawMessage(`{"include_drafts":"true"}`),
		"number drafts":         json.RawMessage(`{"include_drafts":1}`),
		"string limit":          json.RawMessage(`{"limit":"5"}`),
		"fraction limit":        json.RawMessage(`{"limit":1.5}`),
		"exponent limit":        json.RawMessage(`{"limit":1e2}`),
		"decimal limit":         json.RawMessage(`{"limit":1.0}`),
		"exponent book id":      json.RawMessage(`{"book_id":1e2}`),
		"decimal book id":       json.RawMessage(`{"book_id":7.0}`),
		"overflow book id":      json.RawMessage(`{"book_id":9223372036854775808}`),
		"bool limit":            json.RawMessage(`{"limit":true}`),
		"array book id":         json.RawMessage(`{"book_id":[7]}`),
		"object limit":          json.RawMessage(`{"limit":{}}`),
		"zero book id":          json.RawMessage(`{"book_id":0}`),
		"negative book id":      json.RawMessage(`{"book_id":-1}`),
		"zero limit":            json.RawMessage(`{"limit":0}`),
		"limit too high":        json.RawMessage(`{"limit":51}`),
		"negative limit":        json.RawMessage(`{"limit":-5}`),
		"overflow limit":        json.RawMessage(`{"limit":999999999999999999999999}`),
		"trailing value":        json.RawMessage(`{"limit":1}{}`),
		"trailing brace":        json.RawMessage(`{"limit":1}}`),
		"array arguments":       json.RawMessage(`[]`),
		"string arguments":      json.RawMessage(`"x"`),
		"number arguments":      json.RawMessage(`1`),
		"invalid utf8":          json.RawMessage([]byte("{\"book_id\":7}\xff")),
		"lone high surrogate":   json.RawMessage([]byte(`{"book_id":7,"\ud800":1}`)),
		"lone low surrogate":    json.RawMessage([]byte(`{"book_id":7,"\udc00":1}`)),
		"high then non-low":     json.RawMessage([]byte(`{"book_id":7,"\ud800\u0041":1}`)),
		"high then letter":      json.RawMessage([]byte(`{"book_id":7,"\ud800x":1}`)),
	}
	unconfigured := newApp()
	for name, raw := range invalid {
		_, err := unconfigured.callTool(t.Context(), "bookstack_recent", raw)
		if err == nil {
			t.Fatalf("%s: bookstack_recent accepted invalid arguments %q", name, raw)
		}
		if !strings.Contains(err.Error(), "invalid arguments") {
			t.Fatalf("%s: error %q is not an argument validation error", name, err)
		}
		if strings.Contains(err.Error(), "not configured") || strings.Contains(err.Error(), "Token ID") {
			t.Fatalf("%s: argument validation ran after config check: %v", name, err)
		}
	}
	if _, err := unconfigured.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"\ud83d\ude00":1}`)); err == nil || strings.Contains(err.Error(), "surrogate") {
		t.Fatalf("valid surrogate pair should fail as unknown field, got %v", err)
	}
	if _, err := unconfigured.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "Token ID") {
		t.Fatalf("valid recent args on unconfigured app returned %v", err)
	}
	if _, err := unconfigured.callTool(t.Context(), "bookstack_recent", json.RawMessage(``)); err == nil || !strings.Contains(err.Error(), "Token ID") {
		t.Fatalf("empty recent args on unconfigured app returned %v", err)
	}

	// Existing tools keep their original validation order and null-as-empty contract.
	if _, err := unconfigured.callTool(t.Context(), "bookstack_books", json.RawMessage(`{"offset":-1}`)); err == nil || !strings.Contains(err.Error(), "offset") {
		t.Fatalf("bookstack_books validation changed: %v", err)
	}
	if _, err := unconfigured.callTool(t.Context(), "bookstack_books", json.RawMessage(`null`)); err == nil || !strings.Contains(err.Error(), "Token ID") {
		t.Fatalf("bookstack_books null-as-empty contract changed: %v", err)
	}
	if _, err := unconfigured.callTool(t.Context(), "bookstack_search", json.RawMessage(`{"query":""}`)); err == nil || !strings.Contains(err.Error(), "search text") {
		t.Fatalf("bookstack_search validation changed: %v", err)
	}
	if _, err := unconfigured.callTool(t.Context(), "bookstack_page", json.RawMessage(`{"page_id":0}`)); err == nil || !strings.Contains(err.Error(), "positive") {
		t.Fatalf("bookstack_page validation changed: %v", err)
	}

	f := newRecentFixture(t, nil)
	configured := f.app()
	for name, raw := range invalid {
		if _, err := configured.callTool(t.Context(), "bookstack_recent", raw); err == nil {
			t.Fatalf("%s: configured app accepted invalid arguments", name)
		}
	}
	methods, requests := f.snapshotRequests()
	if len(methods) != 0 || len(requests) != 0 {
		t.Fatalf("invalid arguments reached the server: %v %v", methods, requests)
	}
}

func TestRecentToolQueryParamsOrderingFiltersAndLinks(t *testing.T) {
	f := newRecentFixture(t, nil)
	base := f.srv.URL
	f.mu.Lock()
	f.pages = []page{
		{ID: 10, BookID: 7, Name: "Old", UpdatedAt: "2026-11-09T10:00:00Z"},
		{ID: 11, BookID: 7, Name: "New draft", UpdatedAt: "2026-11-11T10:00:00Z", Draft: true},
		{ID: 12, BookID: 8, Name: "Template", UpdatedAt: "2026-11-12T10:00:00Z", Template: true},
		{ID: 13, BookID: 8, Name: "Newest", UpdatedAt: "2026-11-13T10:00:00.000000Z", URL: base + "/books/8/page/newest"},
		{ID: 13, BookID: 8, Name: "Duplicate", UpdatedAt: "2026-11-01T10:00:00Z"},
		{ID: 14, BookID: 7, Name: "Same time lower ID", UpdatedAt: "2026-11-13T10:00:00Z"},
		{ID: 15, BookID: 7, Name: "Invalid time", UpdatedAt: "not-a-time"},
		{ID: 16, BookID: 7, Name: "Credential link", UpdatedAt: "2026-11-08T10:00:00Z", URL: "https://user:pass@docs.example.com/secret"},
		{ID: 17, BookID: 7, Name: "HTTP link", UpdatedAt: "2026-11-07T10:00:00Z", URL: "http://docs.example.com/insecure"},
	}
	f.mu.Unlock()
	a := f.app()

	text, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "scope: all books | drafts included: no | templates included: no | pages scanned: 1 | scanned: 8 | matched: 6 | more pages: no") {
		t.Fatalf("default header missing:\n%s", text)
	}
	wantOrder := []string{"13", "14", "10", "16", "17", "15"}
	if got := recentOrder(text); strings.Join(got, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("order = %v, want %v:\n%s", got, wantOrder, text)
	}
	if strings.Count(text, "Duplicate") != 0 || strings.Count(text, "- Page #13:") != 1 {
		t.Fatalf("duplicate page ID was not removed:\n%s", text)
	}
	if !strings.Contains(text, "URL: "+base+"/books/8/page/newest") || !strings.Contains(text, "URL: "+base+"/link/10") {
		t.Fatalf("safe links missing:\n%s", text)
	}
	if strings.Count(text, "URL: none") != 2 {
		t.Fatalf("credential and plain HTTP links must be none:\n%s", text)
	}
	if strings.Contains(text, "user:pass") || strings.Contains(text, "docs.example.com/secret") || strings.Contains(text, "http://docs.example.com") {
		t.Fatalf("unsafe link leaked:\n%s", text)
	}
	methods, requests := f.snapshotRequests()
	if len(methods) != 1 || methods[0] != http.MethodGet {
		t.Fatalf("methods = %v", methods)
	}
	for _, want := range []string{"/api/pages?", "count=50", "offset=0", "sort=-updated_at"} {
		if !strings.Contains(requests[0], want) {
			t.Fatalf("request %q missing %q", requests[0], want)
		}
	}
	if strings.Contains(requests[0], "filter") {
		t.Fatalf("all-books query must not filter by book: %s", requests[0])
	}

	scoped, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"book_id":7}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(scoped, "scope: book #7") || !strings.Contains(scoped, "scanned: 6 | matched: 5") {
		t.Fatalf("book scope header missing:\n%s", scoped)
	}
	if got := recentOrder(scoped); strings.Join(got, ",") != "14,10,16,17,15" {
		t.Fatalf("scoped order = %v:\n%s", got, scoped)
	}
	_, requests = f.snapshotRequests()
	if !strings.Contains(requests[len(requests)-1], "filter%5Bbook_id%5D=7") {
		t.Fatalf("book filter missing from request: %s", requests[len(requests)-1])
	}

	drafts, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"include_drafts":true}`))
	if err != nil || !strings.Contains(drafts, "drafts included: yes") || !strings.Contains(drafts, "matched: 7") || !strings.Contains(drafts, "New draft") {
		t.Fatalf("draft inclusion failed: %v\n%s", err, drafts)
	}
	templates, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"include_templates":true}`))
	if err != nil || !strings.Contains(templates, "templates included: yes") || !strings.Contains(templates, "matched: 7") || !strings.Contains(templates, "Template") {
		t.Fatalf("template inclusion failed: %v\n%s", err, templates)
	}
	both, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"include_drafts":true,"include_templates":true}`))
	if err != nil || !strings.Contains(both, "matched: 8") {
		t.Fatalf("combined inclusion failed: %v\n%s", err, both)
	}
	limited, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := recentOrder(limited); strings.Join(got, ",") != "13,14" {
		t.Fatalf("limit order = %v:\n%s", got, limited)
	}
	if !strings.Contains(limited, "Showing first 2 of 6 matched pages; raise limit to see more.") {
		t.Fatalf("limit disclosure missing:\n%s", limited)
	}
}

func TestRecentToolBoundedScanAndDeduplication(t *testing.T) {
	var pages []page
	for i := 1; i <= 120; i++ {
		pages = append(pages, page{ID: int64(i), BookID: 7, Name: fmt.Sprintf("Page %d", i), UpdatedAt: fmt.Sprintf("2026-11-%02dT10:00:00Z", 1+i%28)})
	}
	f := newRecentFixture(t, pages)
	a := f.app()
	text, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"book_id":7,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "pages scanned: 3 | scanned: 120 | matched: 120 | more pages: no") {
		t.Fatalf("bounded scan header:\n%s", text[:min(len(text), 300)])
	}
	_, requests := f.snapshotRequests()
	if len(requests) != 3 || !strings.Contains(requests[0], "offset=0") || !strings.Contains(requests[1], "offset=50") || !strings.Contains(requests[2], "offset=100") {
		t.Fatalf("requests = %v", requests)
	}
	if !strings.Contains(text, "Showing first 50 of 120 matched pages") {
		t.Fatalf("limit disclosure missing")
	}

	var many []page
	for i := 1; i <= 300; i++ {
		many = append(many, page{ID: int64(i), BookID: 7, Name: fmt.Sprintf("Page %d", i), UpdatedAt: "2026-11-10T10:00:00Z"})
	}
	f2 := newRecentFixture(t, many)
	text, err = f2.app().callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "pages scanned: 5 | scanned: 250 | matched: 250 | more pages: yes") {
		t.Fatalf("scan cap header:\n%s", text[:min(len(text), 300)])
	}
	_, requests = f2.snapshotRequests()
	if len(requests) != 5 || strings.Contains(strings.Join(requests, "\n"), "offset=250") {
		t.Fatalf("scan exceeded cap: %v", requests)
	}

	f3 := newRecentFixture(t, pages[:50])
	f3.repeatPage = true
	text, err = f3.app().callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "pages scanned: 2 | scanned: 50 | matched: 50 | more pages: no") {
		t.Fatalf("repeated page did not stop scan:\n%s", text[:min(len(text), 300)])
	}

	// Exactly the scan window of 250 pages reports no additional pages when the server reports total 250.
	f4 := newRecentFixture(t, many[:250])
	text, err = f4.app().callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "pages scanned: 5 | scanned: 250 | matched: 250 | more pages: no") {
		t.Fatalf("exact 250-page header:\n%s", text[:min(len(text), 300)])
	}
}

func TestRecentLimitHintAtAndBelowMax(t *testing.T) {
	var pages []page
	for i := 1; i <= 60; i++ {
		pages = append(pages, page{
			ID: int64(i), BookID: 7, Name: fmt.Sprintf("Page %d", i),
			UpdatedAt: fmt.Sprintf("2026-11-%02dT10:00:00Z", 1+i%28),
		})
	}
	f := newRecentFixture(t, pages)
	a := f.app()

	atMax, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(atMax, "Showing first 50 of 60 matched pages; narrow book_id or filters to see more.") {
		t.Fatalf("limit=50 hint:\n%s", atMax)
	}
	if strings.Contains(atMax, "raise limit to see more") {
		t.Fatalf("limit=50 must not suggest raising the limit:\n%s", atMax)
	}

	belowMax, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{"limit":20}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(belowMax, "Showing first 20 of 60 matched pages; raise limit to see more.") {
		t.Fatalf("limit=20 hint:\n%s", belowMax)
	}
	if strings.Contains(belowMax, "narrow book_id") {
		t.Fatalf("limit=20 must suggest raising the limit:\n%s", belowMax)
	}
}

func TestRecentToolRedactionPreservesLinesAndDropsCredentialLinks(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxysecret@gateway.example.com:8080")
	t.Setenv("ALL_PROXY", "alluser:allsecret@gateway.example.com:8080")
	obfuscatedSecret := testTokenSecret[:6] + "\u200b" + testTokenSecret[6:]
	secretTitle := strings.Join([]string{
		testTokenID, testTokenSecret, "Authorization: Bearer bearer-secret",
		"Token: token-header-secret", "Token scheme-id:scheme-secret", "Basic basic-secret",
		"https://user:pass@example.com/x", "//alice:hunter2@gateway.example.com/x", "proxyuser", "proxysecret",
		"alluser", "allsecret",
		"line " + obfuscatedSecret, "Authorization: \u202e Bearer hidden-secret",
	}, " ")
	f := newRecentFixture(t, []page{{
		ID: 1, BookID: 7, Name: secretTitle + " \u202e\x07", UpdatedAt: "2026-11-10T10:00:00Z",
	}})
	// A URL carrying the configured token in its query is cleared instead of emitted.
	f.mu.Lock()
	f.pages[0].URL = f.srv.URL + "/page?key=" + testTokenID
	f.mu.Unlock()
	text, err := f.app().callTool(t.Context(), "bookstack_recent", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{
		testTokenID, testTokenSecret, "bearer-secret", "token-header-secret", "scheme-secret",
		"basic-secret", "hidden-secret", "user:pass", "alice:hunter2", "proxyuser", "proxysecret",
		"alluser", "allsecret", "\u202e", "\u200b", "\x07",
	} {
		if strings.Contains(text, leak) {
			t.Fatalf("recent output leaked %q:\n%s", leak, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]") || !strings.Contains(text, "URL: none") {
		t.Fatalf("redaction markers missing:\n%s", text)
	}

	raw := "line1 token+id\nAuthorization: Token id:secret\nToken: header-secret\nhttps://user:p@ss@gateway.example.com/path\nline5"
	got := redactSecretsPreserveLines(raw, "tok+id", "sec/ret")
	if strings.Count(got, "\n") != 4 {
		t.Fatalf("redaction flattened line breaks: %q", got)
	}
	for _, leak := range []string{"tok+id", "tok%2Bid", "id:secret", "header-secret", "user:p@ss"} {
		if strings.Contains(got, leak) {
			t.Fatalf("line-preserving redaction leaked %q: %q", leak, got)
		}
	}
	for _, want := range []string{"line1", "Authorization: Token [REDACTED]", "Token: [REDACTED]", "[REDACTED]@gateway.example.com/path", "line5"} {
		if !strings.Contains(got, want) {
			t.Fatalf("redacted text missing %q: %q", want, got)
		}
	}
	got = redactSecretsPreserveLines("Token standalone:secret\nToken standalone-secret\nBearer b-secret\nBasic a-secret\nProxy-Authorization: Basic p-secret", "", "")
	for _, leak := range []string{"standalone:secret", "standalone-secret", "b-secret", "a-secret", "p-secret"} {
		if strings.Contains(got, leak) {
			t.Fatalf("auth scheme redaction leaked %q: %q", leak, got)
		}
	}
	if strings.Count(got, "\n") != 4 {
		t.Fatalf("auth scheme redaction changed lines: %q", got)
	}
	if lower := redactSecretsPreserveLines("this token contains no credential", "", ""); lower != "this token contains no credential" {
		t.Fatalf("lowercase prose was over-redacted: %q", lower)
	}
	if prose := redactSecretsPreserveLines("Basic setup\nBearer token handling\nBearer token\nBearer secret-value\nBasic dXNlcjpwYXNz", "", ""); prose != "Basic setup\nBearer token handling\nBearer [REDACTED]\nBearer [REDACTED]\nBasic [REDACTED]" {
		t.Fatalf("scheme prose handling = %q", prose)
	}
	exact := redactSecretsPreserveLines("Authorization: Bearer abc\nProxy-Authorization: Basic p-secret\nToken \"abc123:def456\"\nToken 'abc:def'\n//alice:hunter2@gateway.example.com/x", "", "")
	if exact != "Authorization: Bearer [REDACTED]\nProxy-Authorization: Basic [REDACTED]\nToken [REDACTED]\nToken [REDACTED]\n//[REDACTED]@gateway.example.com/x" {
		t.Fatalf("exact redaction output = %q", exact)
	}
}

func TestRecentToolOutputBoundsAndEmptyStates(t *testing.T) {
	var pages []page
	for i := 1; i <= 300; i++ {
		pages = append(pages, page{
			ID: int64(i), BookID: 7, Name: strings.Repeat("字", 500),
			UpdatedAt: "2026-11-10T10:00:00Z",
		})
	}
	scan := recentScan{Pages: pages, PagesScanned: 5}
	text := formatRecentPages(scan, pages, 0, false, false, 300, "https://docs.example.com", testTokenID, testTokenSecret)
	if utf8.RuneCountInString(text) > maxRecentOutputRunes || len(text) > maxRecentOutputBytes {
		t.Fatalf("output exceeds bounds: %d runes, %d bytes", utf8.RuneCountInString(text), len(text))
	}
	if !strings.HasSuffix(text, "…") {
		t.Fatalf("clipped output should end with ellipsis")
	}
	empty := formatRecentPages(recentScan{}, nil, 0, false, false, 20, "https://docs.example.com", "", "")
	if !strings.Contains(empty, "scanned: 0 | matched: 0") || !strings.Contains(empty, "No visible pages.") {
		t.Fatalf("empty output:\n%s", empty)
	}
	filtered := formatRecentPages(recentScan{Pages: pages[:1], PagesScanned: 1}, nil, 0, false, false, 20, "https://docs.example.com", "", "")
	if !strings.Contains(filtered, "No pages match the filters.") {
		t.Fatalf("filtered empty output:\n%s", filtered)
	}
}

func TestRecentHealthReportingAndStaleClient(t *testing.T) {
	f := newRecentFixture(t, []page{{ID: 1, BookID: 7, Name: "Recent", UpdatedAt: "2026-11-10T10:00:00Z"}})
	a := f.app()
	if _, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	st := a.status()
	if st["state"] != "ok" || st["last_sync"] == nil {
		t.Fatalf("success status = %+v", st)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(canceled, "bookstack_recent", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled recent call returned %v", err)
	}
	if st = a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("cancelled recent call poisoned status: %+v", st)
	}
	f.mu.Lock()
	f.failStatus = http.StatusUnauthorized
	f.mu.Unlock()
	if _, err := a.callTool(t.Context(), "bookstack_recent", json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected token error")
	}
	if st = a.status(); st["state"] != "not_signed_in" {
		t.Fatalf("token error status = %+v", st)
	}
	oldClient := a.client
	f.mu.Lock()
	f.failStatus = 0
	f.mu.Unlock()
	a.install(newClient(f.srv.URL, testTokenID, testTokenSecret), nil, newWriteStore(""))
	a.record(oldClient, fmt.Errorf("stale Authorization: Bearer %s", testTokenSecret))
	if st = a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("stale client poisoned recent status: %+v", st)
	}
}
