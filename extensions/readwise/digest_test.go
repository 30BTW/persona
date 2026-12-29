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

type digestFixture struct {
	srv      *httptest.Server
	mu       sync.Mutex
	pages    map[string]listPage
	requests []string
	queries  []string
}

func newDigestFixture(t *testing.T, pages map[string]listPage) *digestFixture {
	t.Helper()
	f := &digestFixture{pages: pages}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/list/" || r.Header.Get("Authorization") != "Token "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, r.URL.RequestURI())
		f.queries = append(f.queries, r.URL.RawQuery)
		page, ok := f.pages[r.URL.Query().Get("pageCursor")]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *digestFixture) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func (f *digestFixture) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func TestDigestToolSchemaAndListing(t *testing.T) {
	var found *tool
	for i := range readTools {
		if readTools[i].Name == "readwise_digest" {
			found = &readTools[i]
		}
	}
	if found == nil {
		t.Fatal("readwise_digest missing from readTools")
	}
	schema := found.InputSchema
	if schema["additionalProperties"] != false {
		t.Fatalf("additionalProperties = %v, want false", schema["additionalProperties"])
	}
	props, _ := schema["properties"].(map[string]any)
	for _, key := range []string{"location", "category", "query", "status", "pages", "limit"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("schema missing %s", key)
		}
	}
	pages := props["pages"].(map[string]any)
	if pages["type"] != "integer" || pages["minimum"] != 1 || pages["maximum"] != maxDigestPages || pages["default"] != defaultDigestPages {
		t.Fatalf("pages schema = %+v", pages)
	}
	limit := props["limit"].(map[string]any)
	if limit["type"] != "integer" || limit["minimum"] != 1 || limit["maximum"] != maxDigestLimit || limit["default"] != defaultDigestLimit {
		t.Fatalf("limit schema = %+v", limit)
	}
	status := props["status"].(map[string]any)
	if status["default"] != "all" || fmt.Sprint(status["enum"]) != "[all unread in_progress finished]" {
		t.Fatalf("status schema = %+v", status)
	}
	location := props["location"].(map[string]any)
	if location["default"] != "new" || fmt.Sprint(location["enum"]) != "[new later shortlist archive feed]" {
		t.Fatalf("location schema = %+v", location)
	}
	category := props["category"].(map[string]any)
	if fmt.Sprint(category["enum"]) != "[article email rss pdf epub tweet video]" {
		t.Fatalf("category schema = %+v", category)
	}
	query := props["query"].(map[string]any)
	if query["minLength"] != 1 || query["maxLength"] != 200 {
		t.Fatalf("query schema = %+v", query)
	}

	a := newApp()
	out, err := a.connector(t.Context(), "tools.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := out.(map[string]any)["tools"].([]tool)
	if !hasToolNamed(tools, "readwise_digest") {
		t.Fatal("connector tools.list missing readwise_digest")
	}
}

func hasToolNamed(tools []tool, name string) bool {
	for _, tl := range tools {
		if tl.Name == name {
			return true
		}
	}
	return false
}

func TestDigestDefaultsHeaderCountsAndPagination(t *testing.T) {
	f := newDigestFixture(t, map[string]listPage{
		"": {
			Count: 6, Cursor: "c1", Results: []document{
				{ID: "doc-1", Title: "Half", Author: "Alice", SiteName: "Example", ReadingProgress: 0.5, Notes: "my note", LastMovedAt: "2026-12-01T00:00:00Z"},
				{ID: "doc-2", Title: "Zero", ReadingProgress: 0, SavedAt: "2026-12-02T00:00:00Z"},
				{ID: "doc-3", Title: "Done", ReadingProgress: 1, LastMovedAt: "2026-12-03T00:00:00Z"},
				{ID: "doc-4", Title: "Over", ReadingProgress: 1.2, LastMovedAt: "2026-12-04T00:00:00Z"},
				{ID: "doc-5", Title: "Neg", ReadingProgress: -0.1, SavedAt: "2026-12-05T00:00:00Z"},
			},
		},
		"c1": {
			Count: 6, Results: []document{
				{ID: "doc-1", Title: "Duplicate should be ignored", ReadingProgress: 0.9},
				{ID: "doc-6", Title: "Quarter", ReadingProgress: 0.25, Notes: "second note", SavedAt: "2026-12-06T00:00:00Z"},
			},
		},
	})
	a := f.app()
	out, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	wantHeader := "Readwise digest | location: new | category: any | query: none | status: all | pages scanned: 2 | documents scanned: 6 | in scope: 6 | progress: unread 2, in progress 2, finished 2, unknown 0 | with notes: 2 | matched: 6 | showing: 6 | more pages: no"
	if !strings.HasPrefix(out, wantHeader+"\n") {
		t.Fatalf("header mismatch:\n%s\nwant prefix:\n%s", out, wantHeader)
	}
	if strings.Contains(out, "Duplicate should be ignored") {
		t.Fatal("duplicate document ID was not deduplicated")
	}
	for _, id := range []string{"doc-1", "doc-2", "doc-3", "doc-4", "doc-5", "doc-6"} {
		if !strings.Contains(out, "ID: "+id) {
			t.Fatalf("missing %s in output:\n%s", id, out)
		}
	}
	if !strings.Contains(out, "Half") || !strings.Contains(out, "author: Alice") || !strings.Contains(out, "site: Example") {
		t.Fatalf("document metadata missing:\n%s", out)
	}
	if strings.Contains(out, "my note") || strings.Contains(out, "second note") {
		t.Fatal("digest leaked note text")
	}
	if f.requestCount() != 2 {
		t.Fatalf("requests = %d, want 2", f.requestCount())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.Contains(f.queries[0], "limit=50") || !strings.Contains(f.queries[0], "location=new") || strings.Contains(f.queries[0], "pageCursor=") {
		t.Fatalf("first request query = %q", f.queries[0])
	}
	if !strings.Contains(f.queries[1], "pageCursor=c1") {
		t.Fatalf("second request query = %q", f.queries[1])
	}
	for _, q := range f.queries {
		if strings.Contains(q, "withHtmlContent") || strings.Contains(q, "id=") || strings.Contains(q, "category=") {
			t.Fatalf("unexpected query parameter in %q", q)
		}
	}
}

func TestDigestQueryScopeStatusCountsAndCleaning(t *testing.T) {
	docs := []document{
		{ID: "a", Title: "Half read", ReadingProgress: 0.5, Notes: "secret note"},
		{ID: "b", Author: "Alice", ReadingProgress: 0, Notes: ""},
		{ID: "c", SiteName: "HalfSite", ReadingProgress: 1},
		{ID: "d", Notes: "half note", ReadingProgress: 0.2},
	}
	for _, tc := range []struct {
		name       string
		status     string
		wantHeader string
		wantIDs    []string
		absentIDs  []string
	}{
		{
			name: "in progress", status: "in_progress",
			wantHeader: "in scope: 3 | progress: unread 0, in progress 2, finished 1, unknown 0 | with notes: 2 | matched: 2 | showing: 2 | more pages: no",
			wantIDs:    []string{"a", "d"}, absentIDs: []string{"b", "c"},
		},
		{
			name: "unread", status: "unread",
			wantHeader: "in scope: 3 | progress: unread 0, in progress 2, finished 1, unknown 0 | with notes: 2 | matched: 0 | showing: 0 | more pages: no",
			absentIDs:  []string{"a", "b", "c", "d"},
		},
		{
			name: "finished", status: "finished",
			wantHeader: "in scope: 3 | progress: unread 0, in progress 2, finished 1, unknown 0 | with notes: 2 | matched: 1 | showing: 1 | more pages: no",
			wantIDs:    []string{"c"}, absentIDs: []string{"a", "b", "d"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDigestFixture(t, map[string]listPage{"": {Count: len(docs), Results: docs}})
			raw := fmt.Sprintf(`{"query":"Ha\u202elf\u200b","status":%q}`, tc.status)
			out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(raw))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, tc.wantHeader) {
				t.Fatalf("header mismatch:\n%s\nwant substring: %s", out, tc.wantHeader)
			}
			for _, id := range tc.wantIDs {
				if !strings.Contains(out, "ID: "+id) {
					t.Fatalf("missing %s:\n%s", id, out)
				}
			}
			for _, id := range tc.absentIDs {
				if strings.Contains(out, "ID: "+id) {
					t.Fatalf("unexpected %s:\n%s", id, out)
				}
			}
		})
	}
	// Query matching each field separately and case-insensitively.
	for _, query := range []string{"half", "HALF", "Ha\u202elf\u200b"} {
		f := newDigestFixture(t, map[string]listPage{"": {Count: len(docs), Results: docs}})
		out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"query":"`+query+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "in scope: 3") {
			t.Fatalf("query %q scope mismatch:\n%s", query, out)
		}
	}
	for query, wantID := range map[string]string{"Half read": "a", "alice": "b", "HalfSite": "c", "half note": "d"} {
		f := newDigestFixture(t, map[string]listPage{"": {Count: len(docs), Results: docs}})
		out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"query":"`+query+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "in scope: 1") || !strings.Contains(out, "ID: "+wantID) {
			t.Fatalf("query %q output:\n%s", query, out)
		}
	}
}

func TestDigestStrictArgumentValidation(t *testing.T) {
	invalid := []string{
		`{"unknown":1}`,
		`{"Location":"new"}`,
		`{"pages":1,"pages":2}`,
		`{"pages":1,"pa` + "\u017f" + `es":2}`,
		`{"status":"all","` + "\u017f" + `tatus":"all"}`,
		`{"location":null}`,
		`{"category":null}`,
		`{"query":null}`,
		`{"status":null}`,
		`{"pages":null}`,
		`{"limit":null}`,
		`{"location":""}`,
		`{"category":""}`,
		`{"query":""}`,
		`{"status":""}`,
		`{"pages":1.0}`,
		`{"pages":1e1}`,
		`{"pages":1E0}`,
		`{"pages":1.5}`,
		`{"limit":2.0}`,
		`{"limit":2e1}`,
		`{"pages":0}`,
		`{"pages":6}`,
		`{"pages":-1}`,
		`{"limit":0}`,
		`{"limit":51}`,
		`{"limit":-1}`,
		`{"pages":99999999999999999999}`,
		`{"pages":9223372036854775808}`,
		`{"pages":"2"}`,
		`{"pages":true}`,
		`{"query":5}`,
		`{"location":["new"]}`,
		`{"pages":{}}`,
		`{"query":"\ud800"}`,
		`{"query":"\udc00"}`,
		`{"query":"\ud800\u0041"}`,
		`{"query":"\ud800\ud800"}`,
		`{"query":"a\udfff"}`,
		`{"location":"bogus"}`,
		`{"category":"note"}`,
		`{"status":"bogus"}`,
		`[]`,
		`"x"`,
		`{}{}`,
		`{`,
	}
	for _, raw := range invalid {
		if _, err := decodeDigestArgs(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid digest args: %s", raw)
		}
	}
	invalidUTF8 := json.RawMessage("{\"query\":\"bad\xff\"}")
	if _, err := decodeDigestArgs(invalidUTF8); err == nil {
		t.Fatal("accepted invalid UTF-8 query")
	}
	if _, err := decodeDigestArgs(json.RawMessage(`{"query":"` + strings.Repeat("x", 201) + `"}`)); err == nil {
		t.Fatal("accepted query over 200 runes")
	}
	if _, err := decodeDigestArgs(json.RawMessage(`{"query":"\u200b\u202e"}`)); err == nil {
		t.Fatal("accepted query that is only invisible characters")
	}

	valid := []string{
		`{}`,
		`null`,
		`{"location":"feed","category":"video","status":"finished","pages":5,"limit":50}`,
		`{"query":"` + strings.Repeat("x", 200) + `"}`,
		`{"query":"\ud83d\ude00"}`,
	}
	for _, raw := range valid {
		if _, err := decodeDigestArgs(json.RawMessage(raw)); err != nil {
			t.Fatalf("rejected valid digest args %s: %v", raw, err)
		}
	}
	req, err := decodeDigestArgs(json.RawMessage(`{}`))
	if err != nil || req.Location != "new" || req.Category != "" || req.Query != "" || req.Status != "all" || req.Pages != 2 || req.Limit != 20 {
		t.Fatalf("defaults = %+v, err=%v", req, err)
	}
}

func TestDigestValidatesBeforeConfigAndUnknownTool(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(context.Background(), "readwise_digest", json.RawMessage(`{"unknown":1}`)); err == nil || strings.Contains(err.Error(), "token") {
		t.Fatalf("invalid args on unconfigured app = %v", err)
	}
	if _, err := a.callTool(context.Background(), "readwise_digest", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("valid args on unconfigured app = %v", err)
	}
	if _, err := a.callTool(context.Background(), "readwise_unknown", json.RawMessage(`{`)); err == nil || !strings.Contains(err.Error(), "no tool") {
		t.Fatalf("unknown tool = %v", err)
	}

	f := newDigestFixture(t, map[string]listPage{"": {Count: 0, Results: []document{}}})
	if _, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"pages":0}`)); err == nil {
		t.Fatal("invalid pages accepted")
	}
	if f.requestCount() != 0 {
		t.Fatalf("invalid args made %d request(s)", f.requestCount())
	}
}

func TestDigestAllLocationCategoryAndStatusEnums(t *testing.T) {
	docs := []document{
		{ID: "u", Title: "Unread", ReadingProgress: 0},
		{ID: "p", Title: "Progress", ReadingProgress: 0.5},
		{ID: "f", Title: "Finished", ReadingProgress: 1},
	}
	f := newDigestFixture(t, map[string]listPage{"": {Count: 3, Results: docs}})
	a := f.app()
	locations := []string{"new", "later", "shortlist", "archive", "feed"}
	categories := []string{"", "article", "email", "rss", "pdf", "epub", "tweet", "video"}
	for _, location := range locations {
		for _, category := range categories {
			args := fmt.Sprintf(`{"location":%q`, location)
			if category != "" {
				args += fmt.Sprintf(`,"category":%q`, category)
			}
			args += `,"pages":1,"limit":1}`
			out, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(args))
			if err != nil {
				t.Fatalf("location=%s category=%s: %v", location, category, err)
			}
			if !strings.Contains(out, "location: "+location) || !strings.Contains(out, "pages scanned: 1") {
				t.Fatalf("location=%s category=%s output:\n%s", location, category, out)
			}
			wantCategory := category
			if wantCategory == "" {
				wantCategory = "any"
			}
			if !strings.Contains(out, "category: "+wantCategory) {
				t.Fatalf("location=%s category=%s output:\n%s", location, category, out)
			}
			f.mu.Lock()
			query := f.queries[len(f.queries)-1]
			f.mu.Unlock()
			if !strings.Contains(query, "location="+location) || (category != "" && !strings.Contains(query, "category="+category)) {
				t.Fatalf("request query for location=%s category=%s = %q", location, category, query)
			}
			if category == "" && strings.Contains(query, "category=") {
				t.Fatalf("unexpected category in query %q", query)
			}
		}
	}
	for _, status := range []string{"all", "unread", "in_progress", "finished"} {
		out, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(fmt.Sprintf(`{"status":%q,"pages":5,"limit":50}`, status)))
		if err != nil {
			t.Fatalf("status=%s: %v", status, err)
		}
		if !strings.Contains(out, "status: "+status) {
			t.Fatalf("status=%s output:\n%s", status, out)
		}
	}
}

func TestDigestCursorGuardsDedupeAndBounds(t *testing.T) {
	t.Run("repeated cursor fails", func(t *testing.T) {
		f := newDigestFixture(t, map[string]listPage{
			"":     {Count: 2, Cursor: "loop", Results: []document{{ID: "a"}}},
			"loop": {Count: 2, Cursor: "loop", Results: []document{{ID: "b"}}},
		})
		_, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"pages":5}`))
		if err == nil || !strings.Contains(err.Error(), "cursor") {
			t.Fatalf("repeated cursor error = %v", err)
		}
		if f.requestCount() != 2 {
			t.Fatalf("requests = %d, want 2", f.requestCount())
		}
	})
	t.Run("invalid server cursor fails", func(t *testing.T) {
		f := newDigestFixture(t, map[string]listPage{
			"": {Count: 2, Cursor: strings.Repeat("c", 300), Results: []document{{ID: "a"}}},
		})
		if _, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"pages":2}`)); err == nil || !strings.Contains(err.Error(), "cursor") {
			t.Fatalf("invalid cursor error = %v", err)
		}
		if f.requestCount() != 1 {
			t.Fatalf("requests = %d, want 1", f.requestCount())
		}
	})
	t.Run("server cursor containing token fails", func(t *testing.T) {
		f := newDigestFixture(t, map[string]listPage{
			"": {Count: 1, Cursor: "cur-" + testToken, Results: []document{{ID: "a"}}},
		})
		if _, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"pages":2}`)); err == nil || !strings.Contains(err.Error(), "cursor") {
			t.Fatalf("token cursor error = %v", err)
		}
		if f.requestCount() != 1 {
			t.Fatalf("requests = %d, want 1", f.requestCount())
		}
	})
	t.Run("pages five footer does not suggest increasing pages", func(t *testing.T) {
		pages := map[string]listPage{
			"":   {Count: 6, Cursor: "c1", Results: []document{{ID: "a", ReadingProgress: 0.5}}},
			"c1": {Count: 6, Cursor: "c2", Results: []document{{ID: "b", ReadingProgress: 0.5}}},
			"c2": {Count: 6, Cursor: "c3", Results: []document{{ID: "c", ReadingProgress: 0.5}}},
			"c3": {Count: 6, Cursor: "c4", Results: []document{{ID: "d", ReadingProgress: 0.5}}},
			"c4": {Count: 6, Cursor: "c5", Results: []document{{ID: "e", ReadingProgress: 0.5}}},
		}
		f := newDigestFixture(t, pages)
		out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"pages":5,"status":"unread"}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(out), "increase pages") || !strings.Contains(out, "5-page scan limit") || !strings.Contains(out, "more pages: yes") {
			t.Fatalf("pages 5 zero-match output:\n%s", out)
		}
		out, err = f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(out), "increase pages") || !strings.Contains(out, "5-page scan limit") || !strings.Contains(out, "more pages: yes") {
			t.Fatalf("pages 5 matched output:\n%s", out)
		}
	})
	t.Run("empty cursor stops", func(t *testing.T) {
		f := newDigestFixture(t, map[string]listPage{"": {Count: 1, Results: []document{{ID: "a"}}}})
		out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"pages":5}`))
		if err != nil || !strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "more pages: no") {
			t.Fatalf("output = %q err=%v", out, err)
		}
		if f.requestCount() != 1 {
			t.Fatalf("requests = %d, want 1", f.requestCount())
		}
	})
	t.Run("empty results with cursor stops with more pages", func(t *testing.T) {
		f := newDigestFixture(t, map[string]listPage{"": {Count: 3, Cursor: "c1", Results: []document{}}})
		out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"pages":5}`))
		if err != nil || !strings.Contains(out, "documents scanned: 0") || !strings.Contains(out, "more pages: yes") || !strings.Contains(out, "More pages remain unscanned") {
			t.Fatalf("output = %q err=%v", out, err)
		}
		if f.requestCount() != 1 {
			t.Fatalf("requests = %d, want 1", f.requestCount())
		}
	})
	t.Run("pages bound honored", func(t *testing.T) {
		pages := map[string]listPage{}
		for i := 1; i <= 5; i++ {
			cursor := fmt.Sprintf("c%d", i)
			next := fmt.Sprintf("c%d", i+1)
			if i == 5 {
				next = "c6"
			}
			pages[cursor] = listPage{Count: 5, Cursor: next, Results: []document{{ID: fmt.Sprintf("doc-%d", i)}}}
		}
		pages[""] = pages["c1"]
		pages["c1"] = listPage{Count: 5, Cursor: "c2", Results: []document{{ID: "doc-1"}}}
		pages["c2"] = listPage{Count: 5, Cursor: "c3", Results: []document{{ID: "doc-2"}}}
		pages["c3"] = listPage{Count: 5, Cursor: "c4", Results: []document{{ID: "doc-3"}}}
		pages["c4"] = listPage{Count: 5, Cursor: "c5", Results: []document{{ID: "doc-4"}}}
		pages["c5"] = listPage{Count: 5, Cursor: "c6", Results: []document{{ID: "doc-5"}}}
		f := newDigestFixture(t, pages)
		out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "pages scanned: 5") || !strings.Contains(out, "documents scanned: 5") || !strings.Contains(out, "more pages: yes") {
			t.Fatalf("output = %q", out)
		}
		if f.requestCount() != 5 {
			t.Fatalf("requests = %d, want 5", f.requestCount())
		}
	})
	t.Run("duplicate ids across pages deduplicated", func(t *testing.T) {
		f := newDigestFixture(t, map[string]listPage{
			"":   {Count: 3, Cursor: "c1", Results: []document{{ID: "a", Title: "First"}, {ID: "a", Title: "Same page dup"}}},
			"c1": {Count: 3, Results: []document{{ID: "a", Title: "Cross page dup"}, {ID: "b", Title: "Second"}}},
		})
		out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{}`))
		if err != nil || !strings.Contains(out, "documents scanned: 2") || !strings.Contains(out, "First") || strings.Contains(out, "dup") {
			t.Fatalf("output = %q err=%v", out, err)
		}
	})
	t.Run("error propagation", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		if _, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(`{}`)); !errors.Is(err, errRateLimited) {
			t.Fatalf("error = %v, want rate limited", err)
		}
		if a.status()["state"] != "rate_limited" {
			t.Fatalf("status = %+v", a.status())
		}
	})
	t.Run("canceled context makes no request", func(t *testing.T) {
		f := newDigestFixture(t, map[string]listPage{"": {Count: 0, Results: []document{}}})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := f.app().callTool(ctx, "readwise_digest", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v", err)
		}
		if f.requestCount() != 0 {
			t.Fatalf("requests = %d", f.requestCount())
		}
	})
}

func TestDigestSortOrderDeterministic(t *testing.T) {
	docs := []document{
		{ID: "b", Title: "B", ReadingProgress: 0.5, LastMovedAt: "2026-12-02T00:00:00Z"},
		{ID: "a", Title: "A", ReadingProgress: 0.5, LastMovedAt: "2026-12-02T00:00:00Z"},
		{ID: "c", Title: "C", ReadingProgress: 0.5, LastMovedAt: "2026-12-03T00:00:00Z"},
		{ID: "d", Title: "D", ReadingProgress: 0.9, SavedAt: "2026-12-01T00:00:00Z"},
		{ID: "e", Title: "E", ReadingProgress: 0.9, LastMovedAt: "2026-12-04T00:00:00Z"},
		{ID: "f", Title: "F", ReadingProgress: 0},
	}
	reversed := make([]document, len(docs))
	for i := range docs {
		reversed[len(docs)-1-i] = docs[i]
	}
	f1 := newDigestFixture(t, map[string]listPage{"": {Count: len(docs), Results: docs}})
	f2 := newDigestFixture(t, map[string]listPage{"": {Count: len(docs), Results: reversed}})
	out1, err := f1.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	out2, err := f2.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if out1 != out2 {
		t.Fatalf("output depends on response order:\n%s\n---\n%s", out1, out2)
	}
	wantOrder := []string{"ID: e", "ID: d", "ID: c", "ID: a", "ID: b", "ID: f"}
	last := -1
	for _, marker := range wantOrder {
		idx := strings.Index(out1, marker)
		if idx < 0 || idx <= last {
			t.Fatalf("order wrong for %s in:\n%s", marker, out1)
		}
		last = idx
	}
}

func TestDigestLimitFooterAndFiftyCap(t *testing.T) {
	var docs []document
	for i := 1; i <= 60; i++ {
		docs = append(docs, document{ID: fmt.Sprintf("doc-%02d", i), Title: fmt.Sprintf("Article %02d", i), ReadingProgress: 0.5})
	}
	f := newDigestFixture(t, map[string]listPage{"": {Count: 60, Results: docs}})
	a := f.app()
	out, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing first 20 of 60 matched documents; raise limit (up to 50) or narrow the filters to see more.") {
		t.Fatalf("default limit footer missing:\n%s", out)
	}
	out50, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out50, "Showing first 50 of 60 matched documents; narrow the filters (location, category, query or status) to see more.") {
		t.Fatalf("limit 50 footer missing:\n%s", out50)
	}
	if strings.Contains(strings.ToLower(out50), "raise limit") {
		t.Fatalf("limit 50 output suggested raising the limit:\n%s", out50)
	}
	if got := strings.Count(out50, "ID: doc-"); got != 50 {
		t.Fatalf("shown docs = %d, want 50", got)
	}
	if strings.Contains(out50, "Showing first") == false || strings.Contains(out50, "ID: doc-60") {
		t.Fatalf("unexpected limit 50 output:\n%s", out50)
	}
}

func TestDigestOutputDualLimitAndTruncation(t *testing.T) {
	var docs []document
	for i := 1; i <= 50; i++ {
		docs = append(docs, document{
			ID:              fmt.Sprintf("doc-%02d", i),
			Title:           strings.Repeat("阅", 600),
			Author:          strings.Repeat("作", 300),
			SiteName:        strings.Repeat("站", 300),
			SourceURL:       "https://example.com/" + strings.Repeat("a", 1200),
			ReadingProgress: 0.5,
		})
	}
	f := newDigestFixture(t, map[string]listPage{"": {Count: 50, Results: docs}})
	out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(out) > maxDigestOutputRunes || len(out) > maxDigestOutputBytes {
		t.Fatalf("output exceeded limits: %d runes, %d bytes", utf8.RuneCountInString(out), len(out))
	}
	header := parseDigestHeader(t, out)
	emitted, err := strconv.Atoi(header["showing"])
	if err != nil || emitted <= 0 || emitted >= 50 {
		t.Fatalf("showing header = %q, want 1..49", header["showing"])
	}
	if got := strings.Count(out, "\n- "); got != emitted {
		t.Fatalf("emitted documents = %d, header showing = %d", got, emitted)
	}
	wantCap := fmt.Sprintf("Showing first %d of 50 matched documents (output cap reached); narrow the filters to see the rest.\n", emitted)
	if !strings.HasSuffix(out, wantCap) {
		t.Fatalf("output tail missing cap footer %q, tail=%q", wantCap, out[max(0, len(out)-160):])
	}
	if strings.Contains(out, "ID: doc-50") {
		t.Fatal("output included a document beyond the emitted count")
	}
	if strings.Contains(strings.ToLower(out), "raise limit") {
		t.Fatal("truncated limit 50 output suggested raising the limit")
	}
	if len(out) < maxDigestOutputBytes-4000 {
		t.Fatalf("output did not use the byte budget: %d bytes", len(out))
	}
}

func TestFormatDigestBudgetExactBoundaries(t *testing.T) {
	token := testToken
	asciiDocs := []document{
		{ID: "doc-1", Title: "First document", ReadingProgress: 0.5, LastMovedAt: "2026-12-03T00:00:00Z"},
		{ID: "doc-2", Title: "Second document", ReadingProgress: 0.4, LastMovedAt: "2026-12-02T00:00:00Z"},
		{ID: "doc-3", Title: "Third document", ReadingProgress: 0.3, LastMovedAt: "2026-12-01T00:00:00Z"},
	}
	scan := digestScan{Docs: asciiDocs, Pages: 1}
	req := digestRequest{Location: "new", Status: "all", Pages: 1, Limit: 20}
	full := formatDigestBudget(scan, req, token, 1<<20, 1<<20)
	if got := strings.Count(full, "\n- "); got != 3 {
		t.Fatalf("full output docs = %d, want 3", got)
	}
	if h := parseDigestHeader(t, full); h["showing"] != "3" {
		t.Fatalf("full showing = %q", h["showing"])
	}
	// Find the exact rune budget where all three documents fit.
	lo, hi := 1, utf8.RuneCountInString(full)+1000
	for lo < hi {
		mid := (lo + hi) / 2
		out := formatDigestBudget(scan, req, token, mid, 1<<20)
		if strings.Count(out, "\n- ") == 3 {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	min3 := lo
	atMin := formatDigestBudget(scan, req, token, min3, 1<<20)
	if got := strings.Count(atMin, "\n- "); got != 3 {
		t.Fatalf("at exact rune boundary emitted %d, want 3", got)
	}
	if utf8.RuneCountInString(atMin) > min3 {
		t.Fatalf("exact rune output %d > budget %d", utf8.RuneCountInString(atMin), min3)
	}
	if strings.Contains(atMin, "(output cap reached)") {
		t.Fatal("all-fit output reported output cap")
	}
	below := formatDigestBudget(scan, req, token, min3-1, 1<<20)
	if got := strings.Count(below, "\n- "); got != 2 {
		t.Fatalf("one rune below boundary emitted %d, want 2", got)
	}
	if utf8.RuneCountInString(below) > min3-1 {
		t.Fatalf("below-boundary output %d > budget %d", utf8.RuneCountInString(below), min3-1)
	}
	if h := parseDigestHeader(t, below); h["showing"] != "2" {
		t.Fatalf("below-boundary showing = %q, want 2", h["showing"])
	}
	if !strings.Contains(below, "Showing first 2 of 3 matched documents (output cap reached)") {
		t.Fatalf("below-boundary output missing cap notice:\n%s", below)
	}
	if !strings.Contains(below, "ID: doc-1") || !strings.Contains(below, "ID: doc-2") || strings.Contains(below, "ID: doc-3") {
		t.Fatalf("below-boundary output did not emit exactly the first two whole docs:\n%s", below)
	}
	if strings.Contains(below, "raise limit") {
		t.Fatal("cap notice suggested raising the limit")
	}

	// Byte boundary with multibyte documents where bytes bind before runes.
	hanDocs := []document{
		{ID: "doc-1", Title: strings.Repeat("阅", 100), ReadingProgress: 0.5, LastMovedAt: "2026-12-03T00:00:00Z"},
		{ID: "doc-2", Title: strings.Repeat("读", 100), ReadingProgress: 0.4, LastMovedAt: "2026-12-02T00:00:00Z"},
		{ID: "doc-3", Title: strings.Repeat("书", 100), ReadingProgress: 0.3, LastMovedAt: "2026-12-01T00:00:00Z"},
	}
	hanScan := digestScan{Docs: hanDocs, Pages: 1}
	hanFull := formatDigestBudget(hanScan, req, token, 1<<20, 1<<20)
	lo, hi = 1, len(hanFull)+1000
	for lo < hi {
		mid := (lo + hi) / 2
		out := formatDigestBudget(hanScan, req, token, 1<<20, mid)
		if strings.Count(out, "\n- ") == 3 {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	minBytes := lo
	atBytes := formatDigestBudget(hanScan, req, token, 1<<20, minBytes)
	if got := strings.Count(atBytes, "\n- "); got != 3 || len(atBytes) > minBytes || !utf8.ValidString(atBytes) {
		t.Fatalf("exact byte boundary emitted=%d bytes=%d valid=%v", got, len(atBytes), utf8.ValidString(atBytes))
	}
	belowBytes := formatDigestBudget(hanScan, req, token, 1<<20, minBytes-1)
	if got := strings.Count(belowBytes, "\n- "); got != 2 || len(belowBytes) > minBytes-1 || !utf8.ValidString(belowBytes) {
		t.Fatalf("below byte boundary emitted=%d bytes=%d valid=%v", got, len(belowBytes), utf8.ValidString(belowBytes))
	}
	if !strings.Contains(belowBytes, "Showing first 2 of 3 matched documents (output cap reached)") {
		t.Fatalf("byte boundary output missing cap notice:\n%s", belowBytes)
	}

	// Cap applies even when matched <= limit, and reports M as total matched
	// even when limit < matched.
	five := []document{
		{ID: "doc-1", Title: "One", ReadingProgress: 0.5, LastMovedAt: "2026-12-05T00:00:00Z"},
		{ID: "doc-2", Title: "Two", ReadingProgress: 0.4, LastMovedAt: "2026-12-04T00:00:00Z"},
		{ID: "doc-3", Title: "Three", ReadingProgress: 0.3, LastMovedAt: "2026-12-03T00:00:00Z"},
		{ID: "doc-4", Title: "Four", ReadingProgress: 0.2, LastMovedAt: "2026-12-02T00:00:00Z"},
		{ID: "doc-5", Title: "Five", ReadingProgress: 0.1, LastMovedAt: "2026-12-01T00:00:00Z"},
	}
	fiveScan := digestScan{Docs: five, Pages: 1}
	limitFour := digestRequest{Location: "new", Status: "all", Pages: 1, Limit: 4}
	fiveFull := formatDigestBudget(fiveScan, limitFour, token, 1<<20, 1<<20)
	if got := strings.Count(fiveFull, "\n- "); got != 4 || !strings.Contains(fiveFull, "Showing first 4 of 5 matched documents; raise limit") {
		t.Fatalf("limit-truncated output wrong:\n%s", fiveFull)
	}
	lo, hi = 1, utf8.RuneCountInString(fiveFull)+1000
	for lo < hi {
		mid := (lo + hi) / 2
		out := formatDigestBudget(fiveScan, limitFour, token, mid, 1<<20)
		if strings.Count(out, "\n- ") >= 2 {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	capped := formatDigestBudget(fiveScan, limitFour, token, lo-1, 1<<20)
	cappedN := strings.Count(capped, "\n- ")
	if cappedN >= 2 {
		t.Fatalf("below-boundary capped output emitted %d docs, want <2", cappedN)
	}
	if !strings.Contains(capped, fmt.Sprintf("Showing first %d of 5 matched documents (output cap reached)", cappedN)) {
		t.Fatalf("limit+capped output missing total matched notice (N=%d, M=5):\n%s", cappedN, capped)
	}
}

const unknownProgressFixture = `{"count":4,"nextPageCursor":null,"results":[
 {"id":"omitted","title":"Omitted progress"},
 {"id":"null","title":"Null progress","reading_progress":null},
 {"id":"zero","title":"Zero progress","reading_progress":0},
 {"id":"half","title":"Half progress","reading_progress":0.5}
]}`

func TestDigestUnknownReadingProgress(t *testing.T) {
	srv := newRawReader(t, unknownProgressFixture)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	out, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	header := parseDigestHeader(t, out)
	if header["progress"] != "unread 1, in progress 1, finished 0, unknown 2" {
		t.Fatalf("progress header = %q, want unknown 2 and unread 1", header["progress"])
	}
	if header["matched"] != "4" || header["showing"] != "4" || header["in scope"] != "4" {
		t.Fatalf("header counts = %+v", header)
	}
	if got := strings.Count(out, "status: unknown"); got != 2 {
		t.Fatalf("status unknown entries = %d, want 2:\n%s", got, out)
	}
	if got := strings.Count(out, "progress: unknown"); got != 2 {
		t.Fatalf("progress unknown entries = %d, want 2:\n%s", got, out)
	}
	if strings.Count(out, "status: unread") != 1 || strings.Count(out, "status: in_progress") != 1 {
		t.Fatalf("known status entries wrong:\n%s", out)
	}

	unreadOut, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(`{"status":"unread"}`))
	if err != nil {
		t.Fatal(err)
	}
	uh := parseDigestHeader(t, unreadOut)
	if uh["progress"] != "unread 1, in progress 1, finished 0, unknown 2" || uh["matched"] != "1" || uh["showing"] != "1" {
		t.Fatalf("status unread header = %+v\n%s", uh, unreadOut)
	}
	if !strings.Contains(unreadOut, "ID: zero") || strings.Contains(unreadOut, "ID: omitted") || strings.Contains(unreadOut, "ID: null") || strings.Contains(unreadOut, "ID: half") {
		t.Fatalf("status unread included wrong documents:\n%s", unreadOut)
	}
	if strings.Contains(unreadOut, "status: unknown") {
		t.Fatalf("status unread included unknown progress:\n%s", unreadOut)
	}

	progressOut, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(`{"status":"in_progress"}`))
	if err != nil {
		t.Fatal(err)
	}
	if ph := parseDigestHeader(t, progressOut); ph["matched"] != "1" || !strings.Contains(progressOut, "ID: half") || strings.Contains(progressOut, "ID: omitted") || strings.Contains(progressOut, "ID: null") {
		t.Fatalf("status in_progress included wrong documents:\n%s", progressOut)
	}

	allOut, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(`{"status":"all"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ID: omitted", "ID: null", "ID: zero", "ID: half"} {
		if !strings.Contains(allOut, id) {
			t.Fatalf("status all missing %s:\n%s", id, allOut)
		}
	}
	if strings.Count(allOut, "status: unknown") != 2 {
		t.Fatalf("status all did not show unknown entries:\n%s", allOut)
	}
}

func TestDocumentReadingProgressPresence(t *testing.T) {
	var omitted, null, zero document
	if err := json.Unmarshal([]byte(`{"id":"omitted","title":"Omitted"}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"id":"null","reading_progress":null}`), &null); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"id":"zero","reading_progress":0}`), &zero); err != nil {
		t.Fatal(err)
	}
	if !omitted.ReadingProgressUnknown || !null.ReadingProgressUnknown || zero.ReadingProgressUnknown {
		t.Fatalf("presence flags: omitted=%v null=%v zero=%v", omitted.ReadingProgressUnknown, null.ReadingProgressUnknown, zero.ReadingProgressUnknown)
	}
	if zero.ReadingProgress != 0 || documentStatus(zero) != "unread" || documentStatus(omitted) != "unknown" || documentStatus(null) != "unknown" {
		t.Fatalf("statuses: omitted=%s null=%s zero=%s", documentStatus(omitted), documentStatus(null), documentStatus(zero))
	}
	literal := document{ID: "literal", ReadingProgress: 0}
	if literal.ReadingProgressUnknown || documentStatus(literal) != "unread" {
		t.Fatalf("literal explicit zero treated as unknown: %+v", literal)
	}
}

func TestDigestQueryAllowsOrdinaryWordWithDigits(t *testing.T) {
	docs := []document{
		{ID: "doc-1", Title: "Basic phase1 guide", ReadingProgress: 0.5},
		{ID: "doc-2", Title: "Token step12 notes", ReadingProgress: 0.5},
	}
	f := newDigestFixture(t, map[string]listPage{"": {Count: 2, Results: docs}})
	a := f.app()
	for _, tc := range []struct{ query, wantID string }{
		{"Basic phase1", "doc-1"},
		{"Token step12", "doc-2"},
	} {
		out, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(fmt.Sprintf(`{"query":%q}`, tc.query)))
		if err != nil {
			t.Fatalf("query %q rejected: %v", tc.query, err)
		}
		if !strings.Contains(out, `query: "`+tc.query+`"`) || !strings.Contains(out, "ID: "+tc.wantID) {
			t.Fatalf("query %q output:\n%s", tc.query, out)
		}
	}
	for _, query := range []string{"Basic guide2.md", "Basic readme_v2.md"} {
		if _, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(fmt.Sprintf(`{"query":%q}`, query))); err != nil {
			t.Fatalf("query %q rejected: %v", query, err)
		}
	}
	if _, err := a.callTool(t.Context(), "readwise_digest", json.RawMessage(`{"query":"Bearer dXNlcjpwYXNz"}`)); err == nil {
		t.Fatal("digest accepted a query carrying a credential-shaped token")
	}
}

func TestDigestBudgetLimitAndMoreFooterNearOutputCap(t *testing.T) {
	token := testToken
	req := digestRequest{Location: "new", Status: "all", Pages: 1, Limit: maxDigestLimit}
	const totalDocs = 60
	buildDocs := func(urlPad, firstExtra int) []document {
		docs := make([]document, totalDocs)
		for i := range docs {
			pad := urlPad
			if i == 0 {
				pad += firstExtra
			}
			docs[i] = document{
				ID:              fmt.Sprintf("doc-%02d", i+1),
				Title:           fmt.Sprintf("%02d ", i+1) + strings.Repeat("阅", 400),
				Author:          "Author",
				SiteName:        "Site",
				SourceURL:       "https://example.com/" + strings.Repeat("a", pad),
				ReadingProgress: 0.5,
				LastMovedAt:     "2026-12-01T00:00:00Z",
			}
		}
		return docs
	}
	fullLen := func(docs []document) int {
		scan := digestScan{Docs: docs, Pages: 1, HasMore: true}
		return len(formatDigestBudget(scan, req, token, 1<<20, 1<<20))
	}
	baseLen := fullLen(buildDocs(0, 0))
	// Fit case: header + 50 complete docs + limit footer + more footer fit
	// just under the 90000-byte cap, with no clip and both footers intact.
	targetFit := maxDigestOutputBytes - 5
	delta := targetFit - baseLen
	if delta <= 0 {
		t.Fatalf("base digest too large: %d", baseLen)
	}
	basePad, rem := delta/maxDigestLimit, delta%maxDigestLimit
	if basePad+rem > 900 {
		t.Fatalf("fit padding too large: pad=%d rem=%d", basePad, rem)
	}
	fitDocs := buildDocs(basePad, rem)
	if got := fullLen(fitDocs); got != targetFit {
		t.Fatalf("fit full output bytes = %d, want %d", got, targetFit)
	}
	fitScan := digestScan{Docs: fitDocs, Pages: 1, HasMore: true}
	fitOut := formatDigestBudget(fitScan, req, token, maxDigestOutputRunes, maxDigestOutputBytes)
	if len(fitOut) > maxDigestOutputBytes || utf8.RuneCountInString(fitOut) > maxDigestOutputRunes {
		t.Fatalf("fit output exceeded limits: %d bytes %d runes", len(fitOut), utf8.RuneCountInString(fitOut))
	}
	if len(fitOut) != targetFit || strings.Contains(fitOut, digestTruncatedNote) {
		t.Fatalf("fit output was clipped: len=%d want=%d", len(fitOut), targetFit)
	}
	if got := strings.Count(fitOut, "\n- "); got != maxDigestLimit {
		t.Fatalf("fit emitted docs = %d, want %d", got, maxDigestLimit)
	}
	if h := parseDigestHeader(t, fitOut); h["showing"] != strconv.Itoa(maxDigestLimit) || h["matched"] != strconv.Itoa(totalDocs) || h["more pages"] != "yes" {
		t.Fatalf("fit header = %+v", h)
	}
	if !strings.Contains(fitOut, "Showing first 50 of 60 matched documents; narrow the filters (location, category, query or status) to see more.\n") {
		t.Fatalf("fit output missing limit footer:\n%s", fitOut[max(0, len(fitOut)-300):])
	}
	if !strings.Contains(fitOut, "More pages remain unscanned; increase pages (up to 5) or narrow the filters.\n") {
		t.Fatalf("fit output missing more-pages footer:\n%s", fitOut[max(0, len(fitOut)-300):])
	}
	if strings.Contains(strings.ToLower(fitOut), "raise limit") || strings.Contains(fitOut, "(output cap reached)") {
		t.Fatalf("fit output has unexpected limit/cap wording:\n%s", fitOut[max(0, len(fitOut)-300):])
	}

	// Near-cap case: size the 50 candidates so an empty limit-footer
	// reservation would emit 50 docs and overflow 90000 bytes into
	// clipDigestOutput (cutting the tail). The fixed reservation must stop at
	// 49 complete docs with a complete cap footer and no clip notice.
	limitMore := digestLimitFooter(req, maxDigestLimit, totalDocs) + digestMoreFooter(req.Pages, true)
	capWorst := digestCapFooter(totalDocs, totalDocs)
	gap := len(limitMore) - len(capWorst)
	if gap <= 0 {
		t.Fatalf("expected non-empty limit+more footer reserve, gap=%d", gap)
	}
	targetOver := maxDigestOutputBytes + gap - 10
	deltaOver := targetOver - baseLen
	basePadOver, remOver := deltaOver/maxDigestLimit, deltaOver%maxDigestLimit
	if basePadOver+remOver > 900 {
		t.Fatalf("over padding too large: pad=%d rem=%d", basePadOver, remOver)
	}
	overDocs := buildDocs(basePadOver, remOver)
	if got := fullLen(overDocs); got != targetOver || got <= maxDigestOutputBytes {
		t.Fatalf("over full output bytes = %d, want %d (> %d)", got, targetOver, maxDigestOutputBytes)
	}
	overScan := digestScan{Docs: overDocs, Pages: 1, HasMore: true}
	overOut := formatDigestBudget(overScan, req, token, maxDigestOutputRunes, maxDigestOutputBytes)
	if len(overOut) > maxDigestOutputBytes || utf8.RuneCountInString(overOut) > maxDigestOutputRunes {
		t.Fatalf("over output exceeded limits: %d bytes %d runes", len(overOut), utf8.RuneCountInString(overOut))
	}
	if strings.Contains(overOut, digestTruncatedNote) {
		t.Fatalf("over output was clipped mid-tail:\n%s", overOut[max(0, len(overOut)-300):])
	}
	emitted := strings.Count(overOut, "\n- ")
	if emitted != maxDigestLimit-1 {
		t.Fatalf("over emitted docs = %d, want %d", emitted, maxDigestLimit-1)
	}
	if h := parseDigestHeader(t, overOut); h["showing"] != strconv.Itoa(emitted) || h["matched"] != strconv.Itoa(totalDocs) || h["more pages"] != "yes" {
		t.Fatalf("over header = %+v", h)
	}
	if wantCap := digestCapFooter(emitted, totalDocs); !strings.HasSuffix(overOut, wantCap) {
		t.Fatalf("over output missing complete cap footer %q, tail=%q", wantCap, overOut[max(0, len(overOut)-200):])
	}
	if strings.Contains(overOut, "ID: doc-50") {
		t.Fatal("over output included an incomplete candidate beyond emitted count")
	}
}

func TestDigestRedactsSecretsAndSkipsSecretIDs(t *testing.T) {
	docs := []document{
		{
			ID:              "doc-1",
			Title:           "Title " + testToken + " Authorization: Bearer abc123",
			Author:          "Author " + testToken,
			SiteName:        "Site Bearer abc123",
			Notes:           "notes " + testToken,
			ReadingProgress: 0.4,
			SourceURL:       "https://user:pass@example.com/private?token=" + testToken,
		},
		{ID: "doc-" + testToken, Title: "Secret ID should be skipped", ReadingProgress: 0.5},
	}
	f := newDigestFixture(t, map[string]listPage{"": {Count: 2, Results: docs}})
	out, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{testToken, "abc123", "user:pass", "example.com/private", "Secret ID should be skipped"} {
		if strings.Contains(out, leak) {
			t.Fatalf("digest leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "documents scanned: 1") || !strings.Contains(out, "Title [REDACTED]") {
		t.Fatalf("unexpected redacted output:\n%s", out)
	}
	if _, err := f.app().callTool(t.Context(), "readwise_digest", json.RawMessage(`{"query":"`+testToken+`"}`)); err == nil {
		t.Fatal("digest accepted a query containing the access token")
	}
}

func TestDigestConnectorEnvelope(t *testing.T) {
	f := newDigestFixture(t, map[string]listPage{"": {Count: 1, Cursor: "", Results: []document{{ID: "doc-1", Title: "One", ReadingProgress: 0.5}}}})
	raw := json.RawMessage(`{"contribution":"readwise","name":"readwise_digest","args":{"status":"in_progress"}}`)
	got, err := f.app().connector(t.Context(), "tools.call", raw)
	if err != nil {
		t.Fatal(err)
	}
	text := got.(map[string]any)["text"].(string)
	if !strings.Contains(text, "matched: 1") || !strings.Contains(text, "ID: doc-1") {
		t.Fatalf("connector digest output = %q", text)
	}
}
