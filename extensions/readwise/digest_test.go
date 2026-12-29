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
	wantHeader := "Readwise digest | location: new | category: any | query: none | status: all | pages scanned: 2 | documents scanned: 6 | in scope: 6 | progress: unread 2, in progress 2, finished 2 | with notes: 2 | matched: 6 | more pages: no"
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
			wantHeader: "in scope: 3 | progress: unread 0, in progress 2, finished 1 | with notes: 2 | matched: 2 | more pages: no",
			wantIDs:    []string{"a", "d"}, absentIDs: []string{"b", "c"},
		},
		{
			name: "unread", status: "unread",
			wantHeader: "in scope: 3 | progress: unread 0, in progress 2, finished 1 | with notes: 2 | matched: 0 | more pages: no",
			absentIDs:  []string{"a", "b", "c", "d"},
		},
		{
			name: "finished", status: "finished",
			wantHeader: "in scope: 3 | progress: unread 0, in progress 2, finished 1 | with notes: 2 | matched: 1 | more pages: no",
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
	if !strings.HasSuffix(out, digestTruncatedNote) {
		t.Fatalf("output missing truncation notice, tail=%q", out[max(0, len(out)-120):])
	}
	if strings.Contains(strings.ToLower(out), "raise limit") {
		t.Fatal("truncated limit 50 output suggested raising the limit")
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
