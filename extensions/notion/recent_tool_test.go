package main

import (
	"encoding/json"
	"fmt"
	"io"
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

func ptrString(s string) *string { return &s }

func testPage(id, title, edited, url string) notionPage {
	props := map[string]json.RawMessage{}
	if title != "" {
		raw, _ := json.Marshal(map[string]any{"title": []map[string]string{{"plain_text": title}}})
		props["title"] = raw
	}
	return notionPage{ID: id, Object: "page", URL: url, LastEditedTime: edited, Properties: props}
}

type recentFake struct {
	t         *testing.T
	srv       *httptest.Server
	mu        sync.Mutex
	bodies    []map[string]any
	paths     []string
	methods   []string
	responses map[string]notionList[notionPage]
	raw       map[string]string
	expectQ   string
	hasExpect bool
}

func newRecentFake(t *testing.T, responses map[string]notionList[notionPage]) *recentFake {
	t.Helper()
	f := &recentFake{t: t, responses: responses, raw: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testSecret || r.Header.Get("Notion-Version") != notionVersion {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/search" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body map[string]any
		if err := json.Unmarshal(data, &body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !f.validSearchBody(body) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.paths = append(f.paths, r.URL.Path)
		f.methods = append(f.methods, r.Method)
		f.mu.Unlock()
		cursor, _ := body["start_cursor"].(string)
		w.Header().Set("Content-Type", "application/json")
		f.mu.Lock()
		raw, hasRaw := f.raw[cursor]
		resp, ok := f.responses[cursor]
		f.mu.Unlock()
		if hasRaw {
			fmt.Fprint(w, raw)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"object":"error","status":400}`)
			return
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *recentFake) validSearchBody(body map[string]any) bool {
	allowed := map[string]bool{"filter": true, "page_size": true, "sort": true, "query": true, "start_cursor": true}
	for key := range body {
		if !allowed[key] {
			return false
		}
	}
	filter, ok := body["filter"].(map[string]any)
	if !ok || filter["property"] != "object" || filter["value"] != "page" || len(filter) != 2 {
		return false
	}
	if body["page_size"] != float64(50) {
		return false
	}
	sortBody, ok := body["sort"].(map[string]any)
	if !ok || sortBody["direction"] != "descending" || sortBody["timestamp"] != "last_edited_time" || len(sortBody) != 2 {
		return false
	}
	if rawQuery, present := body["query"]; present {
		query, ok := rawQuery.(string)
		if !ok || query == "" || utf8.RuneCountInString(query) > maxRecentQueryRunes {
			return false
		}
		if f.hasExpect && query != f.expectQ {
			return false
		}
	} else if f.hasExpect && f.expectQ != "" {
		return false
	}
	if rawCursor, present := body["start_cursor"]; present {
		cursor, ok := rawCursor.(string)
		if !ok || validCursor(cursor) != nil {
			return false
		}
	}
	return true
}

func (f *recentFake) app() *app {
	return &app{client: newClient(f.srv.URL, testSecret), receipts: newWriteStore("")}
}

func (f *recentFake) calls() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[string]any, len(f.bodies))
	copy(out, f.bodies)
	return out
}

func (f *recentFake) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies, f.paths, f.methods = nil, nil, nil
}

func TestNotionRecentToolIsListedWithReadOnlySchema(t *testing.T) {
	f := newRecentFake(t, map[string]notionList[notionPage]{"": {}})
	a := f.app()
	res, err := a.connector(t.Context(), "tools.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	tools := res.(map[string]any)["tools"].([]tool)
	if len(tools) != 3 {
		t.Fatalf("read tools = %d, want 3", len(tools))
	}
	var recent *tool
	for i := range tools {
		if tools[i].Name == "notion_recent" {
			recent = &tools[i]
		}
	}
	if recent == nil || strings.TrimSpace(recent.Description) == "" {
		t.Fatalf("notion_recent missing from tools.list: %+v", tools)
	}
	if recent.InputSchema["additionalProperties"] != false {
		t.Fatalf("notion_recent schema must set additionalProperties false: %+v", recent.InputSchema)
	}
	props := recent.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"query", "days", "pages", "limit"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("schema missing %q: %+v", key, props)
		}
	}
	if q := props["query"].(map[string]any); q["minLength"] != 1 || q["maxLength"] != maxRecentQueryRunes {
		t.Fatalf("query schema = %+v", q)
	}
	if d := props["days"].(map[string]any); d["minimum"] != 1 || d["maximum"] != maxRecentDays {
		t.Fatalf("days schema = %+v", d)
	}
	if p := props["pages"].(map[string]any); p["minimum"] != 1 || p["maximum"] != maxRecentScanPages || p["default"] != defaultRecentPages {
		t.Fatalf("pages schema = %+v", p)
	}
	if l := props["limit"].(map[string]any); l["minimum"] != 1 || l["maximum"] != maxRecentLimit || l["default"] != defaultRecentLimit {
		t.Fatalf("limit schema = %+v", l)
	}
	if len(actionTools) != 2 || actionTools[0].Name != "notion_append" || actionTools[1].Name != "notion_create" {
		t.Fatalf("write tools changed: %+v", actionTools)
	}
}

func TestNotionRecentRejectsInvalidArgumentsBeforeConfigOrRequest(t *testing.T) {
	f := newRecentFake(t, map[string]notionList[notionPage]{"": {}})
	a := f.app()
	unconfigured := &app{client: newClient(f.srv.URL, ""), receipts: newWriteStore("")}
	bad := []json.RawMessage{
		json.RawMessage(`{"unknown":1}`),
		json.RawMessage(`{"query":"a","query":"b"}`),
		json.RawMessage(`{"query":"a","Query":"b"}`),
		json.RawMessage(`{"Query":"a"}`),
		json.RawMessage(`{"query":null}`),
		json.RawMessage(`{"days":null}`),
		json.RawMessage(`{"pages":null}`),
		json.RawMessage(`{"limit":null}`),
		json.RawMessage(`{"query":""}`),
		json.RawMessage(`{"query":"   "}`),
		json.RawMessage(`{"query":"\u200b\u202e"}`),
		json.RawMessage(`{"query":"` + strings.Repeat("a", 201) + `"}`),
		json.RawMessage(`{"days":0}`),
		json.RawMessage(`{"days":366}`),
		json.RawMessage(`{"days":-1}`),
		json.RawMessage(`{"days":1.5}`),
		json.RawMessage(`{"days":1.0}`),
		json.RawMessage(`{"days":1e2}`),
		json.RawMessage(`{"days":1E2}`),
		json.RawMessage(`{"days":2.0}`),
		json.RawMessage(`{"pages":2e0}`),
		json.RawMessage(`{"pages":02}`),
		json.RawMessage(`{"limit":1e1}`),
		json.RawMessage(`{"limit":50.0}`),
		json.RawMessage(`{"limit":0x10}`),
		json.RawMessage(`{"days":"7"}`),
		json.RawMessage(`{"days":true}`),
		json.RawMessage(`{"days":[]}`),
		json.RawMessage(`{"days":{}}`),
		json.RawMessage(`{"days":999999999999999999999999999999}`),
		json.RawMessage(`{"pages":0}`),
		json.RawMessage(`{"pages":6}`),
		json.RawMessage(`{"pages":"2"}`),
		json.RawMessage(`{"pages":2.5}`),
		json.RawMessage(`{"limit":0}`),
		json.RawMessage(`{"limit":51}`),
		json.RawMessage(`{"limit":"20"}`),
		json.RawMessage(`{"query":123}`),
		json.RawMessage(`{"query":true}`),
		json.RawMessage(`{"query":[]}`),
		json.RawMessage(`{"query":"\ud800"}`),
		json.RawMessage(`{"query":"\udc00"}`),
		json.RawMessage(`{"query":"\ud800x"}`),
		json.RawMessage(`{"query":"\ud800\u0041"}`),
		json.RawMessage(`{"query":"a"}}`),
		json.RawMessage(`{"query":"a"}{"days":1}`),
		json.RawMessage("{\"query\":\"a\xffb\"}"),
		json.RawMessage(`{"query":"` + strings.Repeat("a", maxArgsBytes) + `"}`),
	}
	for _, raw := range bad {
		if _, err := a.callTool(t.Context(), "notion_recent", raw); err == nil {
			t.Errorf("notion_recent accepted invalid arguments: %.80s", raw)
		}
		if _, err := unconfigured.callTool(t.Context(), "notion_recent", raw); err == nil {
			t.Errorf("unconfigured notion_recent accepted invalid arguments: %.80s", raw)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("validation did not run before configuration check: %v", err)
		}
	}
	if len(f.calls()) != 0 {
		t.Fatalf("invalid arguments reached HTTP server: %d calls", len(f.calls()))
	}

	if _, err := unconfigured.callTool(t.Context(), "notion_missing", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "no tool notion_missing") {
		t.Fatalf("unknown tool error = %v", err)
	}
	if len(f.calls()) != 0 {
		t.Fatal("unknown tool reached HTTP server")
	}

	// A valid paired surrogate escape and invisible characters inside a query
	// are accepted, with the query cleaned before the request.
	if _, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"query":"\ud83d\ude00 a\u200bb\u202ec"}`)); err != nil {
		t.Fatalf("valid paired surrogate query: %v", err)
	}
	calls := f.calls()
	if len(calls) != 1 || calls[0]["query"] != "😀 abc" {
		t.Fatalf("search query = %+v", calls)
	}
}

func TestNotionRecentMockValidatesRequestAndPaginates(t *testing.T) {
	responses := map[string]notionList[notionPage]{
		"": {
			Results: []notionPage{
				testPage("p1", "First", "2026-12-28T10:00:00Z", "https://www.notion.so/p1"),
				testPage("p2", "Second", "2026-12-27T10:00:00Z", "https://www.notion.so/p2"),
				testPage("p1", "Duplicate", "2026-12-28T10:00:00Z", "https://www.notion.so/p1"),
				testPage("../bad", "Traversal", "2026-12-28T10:00:00Z", "https://www.notion.so/bad"),
			},
			HasMore: true, NextCursor: ptrString("c1"),
		},
		"c1": {
			Results: []notionPage{
				testPage("p2", "Duplicate", "2026-12-27T10:00:00Z", "https://www.notion.so/p2"),
				testPage("p3", "Third", "2026-12-28T10:00:00Z", "https://www.notion.so/p3"),
				testPage("p4", "Undated", "not-a-time", "https://www.notion.so/p4"),
			},
			HasMore: true, NextCursor: ptrString("c2"),
		},
		"c2": {
			Results: []notionPage{testPage("p5", "Fifth", "2026-12-26T10:00:00Z", "https://www.notion.so/p5")},
		},
	}
	f := newRecentFake(t, responses)
	f.hasExpect, f.expectQ = true, "weekly"
	a := f.app()
	out, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"query":"weekly","pages":2}`))
	if err != nil {
		t.Fatal(err)
	}
	calls := f.calls()
	if len(calls) != 2 {
		t.Fatalf("search calls = %d, want 2", len(calls))
	}
	if calls[0]["query"] != "weekly" || calls[0]["start_cursor"] != nil {
		t.Fatalf("first request = %+v", calls[0])
	}
	if calls[1]["query"] != "weekly" || calls[1]["start_cursor"] != "c1" {
		t.Fatalf("second request = %+v", calls[1])
	}
	for _, want := range []string{
		"query: \"weekly\"", "days: any", "limit: 20", "pages scanned: 2", "pages seen: 7", "matched: 4", "more pages: yes",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("recent header missing %q:\n%s", want, out)
		}
	}
	order := []string{"ID: p1", "ID: p3", "ID: p2", "ID: p4"}
	last := -1
	for _, want := range order {
		idx := strings.Index(out, want)
		if idx <= last {
			t.Fatalf("page order wrong for %q:\n%s", want, out)
		}
		last = idx
	}
	if strings.Contains(out, "Traversal") || strings.Contains(out, "Duplicate") {
		t.Fatalf("recent listed invalid or duplicate page:\n%s", out)
	}

	// limit truncates displayed entries while reporting the full matched count.
	f.reset()
	out, err = a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"query":"weekly","pages":2,"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing first 2 of 4 matched pages") || strings.Contains(out, "ID: p2") {
		t.Fatalf("limit output wrong:\n%s", out)
	}

	// pages=1 stops after one page and reports more pages; pages=3 follows c2.
	f.reset()
	out, err = a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"query":"weekly","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls()) != 1 || !strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "more pages: yes") {
		t.Fatalf("pages=1 output/calls wrong: calls=%d\n%s", len(f.calls()), out)
	}
	f.reset()
	out, err = a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"query":"weekly","pages":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls()) != 3 || !strings.Contains(out, "pages scanned: 3") || !strings.Contains(out, "more pages: no") || !strings.Contains(out, "ID: p5") {
		t.Fatalf("pages=3 output/calls wrong: calls=%d\n%s", len(f.calls()), out)
	}

	// Default pages is 2.
	f.reset()
	if _, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"query":"weekly"}`)); err != nil {
		t.Fatal(err)
	}
	if len(f.calls()) != 2 {
		t.Fatalf("default pages made %d calls, want 2", len(f.calls()))
	}
}

func TestNotionRecentStopsOnEmptyPageRepeatedAndInvalidCursor(t *testing.T) {
	cases := []struct {
		name      string
		responses map[string]notionList[notionPage]
		wantCalls int
	}{
		{
			name: "empty page with cursor",
			responses: map[string]notionList[notionPage]{
				"":   {Results: nil, HasMore: true, NextCursor: ptrString("c1")},
				"c1": {Results: []notionPage{testPage("p1", "One", "2026-12-01T10:00:00Z", "https://www.notion.so/p1")}},
			},
			wantCalls: 1,
		},
		{
			name: "repeated cursor",
			responses: map[string]notionList[notionPage]{
				"":   {Results: []notionPage{testPage("p1", "One", "2026-12-01T10:00:00Z", "https://www.notion.so/p1")}, HasMore: true, NextCursor: ptrString("c1")},
				"c1": {Results: []notionPage{testPage("p2", "Two", "2026-12-01T10:00:00Z", "https://www.notion.so/p2")}, HasMore: true, NextCursor: ptrString("c1")},
			},
			wantCalls: 2,
		},
		{
			name: "cursor cycle back to earlier cursor",
			responses: map[string]notionList[notionPage]{
				"":   {Results: []notionPage{testPage("p1", "One", "2026-12-01T10:00:00Z", "https://www.notion.so/p1")}, HasMore: true, NextCursor: ptrString("c1")},
				"c1": {Results: []notionPage{testPage("p2", "Two", "2026-12-01T10:00:00Z", "https://www.notion.so/p2")}, HasMore: true, NextCursor: ptrString("c2")},
				"c2": {Results: []notionPage{testPage("p3", "Three", "2026-12-01T10:00:00Z", "https://www.notion.so/p3")}, HasMore: true, NextCursor: ptrString("c1")},
			},
			wantCalls: 3,
		},
		{
			name: "invalid cursor",
			responses: map[string]notionList[notionPage]{
				"": {Results: []notionPage{testPage("p1", "One", "2026-12-01T10:00:00Z", "https://www.notion.so/p1")}, HasMore: true, NextCursor: ptrString("bad\u202ecursor")},
			},
			wantCalls: 1,
		},
		{
			name: "nil cursor with has more",
			responses: map[string]notionList[notionPage]{
				"": {Results: []notionPage{testPage("p1", "One", "2026-12-01T10:00:00Z", "https://www.notion.so/p1")}, HasMore: true, NextCursor: nil},
			},
			wantCalls: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecentFake(t, tc.responses)
			a := f.app()
			out, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"pages":5}`))
			if err != nil {
				t.Fatal(err)
			}
			if got := len(f.calls()); got != tc.wantCalls {
				t.Fatalf("calls = %d, want %d\n%s", got, tc.wantCalls, out)
			}
			if !strings.Contains(out, "more pages: no") {
				t.Fatalf("stopped scan still reported more pages:\n%s", out)
			}
		})
	}
}

func TestNotionRecentStopsWhenHasMoreFalseEvenWithCursor(t *testing.T) {
	f := newRecentFake(t, map[string]notionList[notionPage]{
		"":   {Results: []notionPage{testPage("p1", "One", "2026-12-01T10:00:00Z", "https://www.notion.so/p1")}, HasMore: false, NextCursor: ptrString("c1")},
		"c1": {Results: []notionPage{testPage("p2", "Two", "2026-12-01T10:00:00Z", "https://www.notion.so/p2")}},
	})
	a := f.app()
	out, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"pages":5}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls()) != 1 {
		t.Fatalf("has_more false with cursor made %d calls, want 1\n%s", len(f.calls()), out)
	}
	if !strings.Contains(out, "more pages: no") || !strings.Contains(out, "ID: p1") || strings.Contains(out, "ID: p2") {
		t.Fatalf("has_more false handling wrong:\n%s", out)
	}
}

func TestNotionRecentDaysFilterUsesInjectedUTCClock(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	items := []notionPage{
		testPage("in7", "In 7", now.Add(-7*24*time.Hour+time.Second).Format(time.RFC3339), "https://www.notion.so/in7"),
		testPage("exact7", "Exact 7", now.Add(-7*24*time.Hour).Format(time.RFC3339), "https://www.notion.so/exact7"),
		testPage("old7", "Old 7", now.Add(-7*24*time.Hour-time.Second).Format(time.RFC3339), "https://www.notion.so/old7"),
		testPage("in30", "In 30", now.Add(-30*24*time.Hour+time.Second).Format(time.RFC3339), "https://www.notion.so/in30"),
		testPage("exact30", "Exact 30", now.Add(-30*24*time.Hour).Format(time.RFC3339), "https://www.notion.so/exact30"),
		testPage("bad", "Bad time", "not-a-time", "https://www.notion.so/bad"),
	}
	f := newRecentFake(t, map[string]notionList[notionPage]{"": {Results: items}})
	a := f.app()
	a.now = func() time.Time { return now }

	for _, tc := range []struct {
		args string
		want []string
	}{
		{`{"days":7}`, []string{"ID: in7"}},
		{`{"days":30}`, []string{"ID: in7", "ID: exact7", "ID: old7", "ID: in30"}},
		{`{"days":365}`, []string{"ID: in7", "ID: exact7", "ID: old7", "ID: in30", "ID: exact30"}},
		{`{}`, []string{"ID: in7", "ID: exact7", "ID: old7", "ID: in30", "ID: exact30", "ID: bad"}},
	} {
		out, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		if !strings.Contains(out, fmt.Sprintf("matched: %d", len(tc.want))) {
			t.Fatalf("%s matched count wrong:\n%s", tc.args, out)
		}
		for _, id := range []string{"in7", "exact7", "old7", "in30", "exact30", "bad"} {
			has := strings.Contains(out, "ID: "+id)
			want := false
			for _, w := range tc.want {
				if w == "ID: "+id {
					want = true
				}
			}
			if has != want {
				t.Fatalf("%s presence of %s = %v, want %v:\n%s", tc.args, id, has, want, out)
			}
		}
	}

	// The same instant expressed in any timezone location produces the same output.
	var outputs []string
	for _, loc := range []*time.Location{time.UTC, time.FixedZone("shifted", -7*3600), time.FixedZone("ahead", 9*3600)} {
		locNow := now.In(loc)
		a.now = func() time.Time { return locNow }
		out, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"days":7}`))
		if err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, out)
	}
	if outputs[0] != outputs[1] || outputs[0] != outputs[2] {
		t.Fatalf("injected clock output depended on local timezone:\n%q\n%q\n%q", outputs[0], outputs[1], outputs[2])
	}

	// Moving the injected clock forward changes the window deterministically.
	a.now = func() time.Time { return now.Add(8 * 24 * time.Hour) }
	out, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"days":7}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "ID: in7") || !strings.Contains(out, "matched: 0") {
		t.Fatalf("advanced clock output wrong:\n%s", out)
	}
}

func TestNotionRecentSortsParseableFirstThenRawDescAndID(t *testing.T) {
	items := []notionPage{
		testPage("b", "B", "2026-12-01T10:00:00Z", "https://www.notion.so/b"),
		testPage("a", "A", "2026-12-01T10:00:00.000Z", "https://www.notion.so/a"),
		testPage("c", "C", "2026-12-02T10:00:00Z", "https://www.notion.so/c"),
		testPage("z1", "Z1", "zzz", "https://www.notion.so/z1"),
		testPage("z-invis", "ZInvis", "zz\u200bz", "https://www.notion.so/zinvis"),
		testPage("a2", "A2", "aaa", "https://www.notion.so/a2"),
		testPage("m", "M", "mmm", "https://www.notion.so/m"),
		testPage("invis", "Invis", "2026-12-01T10:00:00Z\u200b", "https://www.notion.so/invis"),
	}
	f := newRecentFake(t, map[string]notionList[notionPage]{"": {Results: items}})
	a := f.app()
	out, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	order := []string{"ID: c", "ID: a", "ID: b", "ID: invis", "ID: z-invis", "ID: z1", "ID: m", "ID: a2"}
	last := -1
	for _, want := range order {
		idx := strings.Index(out, want+"\n")
		if idx <= last {
			t.Fatalf("order wrong for %q:\n%s", want, out)
		}
		last = idx
	}
}

func TestNotionRecentRedactsAndNormalizesAllFields(t *testing.T) {
	secret := testSecret
	splitTitle := "Weekly " + secret[:8] + "\u200b" + secret[8:] + "\u202e notes"
	items := []notionPage{
		testPage("p-cred", splitTitle, "2026-12-01T10:00:00Z", "https://user:pass@www.notion.so/p"),
		testPage("p-token", "Token URL", "2026-12-01T09:00:00Z", "https://www.notion.so/p?token="+secret),
		testPage("p-safe", "Safe URL", "2026-12-01T08:00:00Z", "https://www.notion.so/safe"),
		testPage("p-time", "Time", "2026-12-01T10:00:00Z "+secret[:5]+"\u200b"+secret[5:], "https://www.notion.so/time"),
	}
	f := newRecentFake(t, map[string]notionList[notionPage]{"": {Results: items}})
	a := f.app()
	out, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{secret, "user:pass", "\u200b", "\u202e"} {
		if strings.Contains(out, leak) {
			t.Fatalf("recent output leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("recent output did not redact title/time:\n%s", out)
	}
	if strings.Count(out, "URL: none") != 2 {
		t.Fatalf("credentialed URLs must show none:\n%s", out)
	}
	if !strings.Contains(out, "URL: https://www.notion.so/safe") {
		t.Fatalf("safe URL missing:\n%s", out)
	}
}

func TestNotionRecentOutputCapsRunesAndBytes(t *testing.T) {
	var items []notionPage
	for i := 0; i < 50; i++ {
		items = append(items, testPage(fmt.Sprintf("p-%02d", i), strings.Repeat("𝄞", 500), "2026-12-01T10:00:00Z", "https://www.notion.so/p"))
	}
	f := newRecentFake(t, map[string]notionList[notionPage]{"": {Results: items}})
	a := f.app()
	out, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxRecentOutputBytes {
		t.Fatalf("output bytes = %d, want <= %d", len(out), maxRecentOutputBytes)
	}
	if utf8.RuneCountInString(out) > maxRecentOutputRunes {
		t.Fatalf("output runes = %d, want <= %d", utf8.RuneCountInString(out), maxRecentOutputRunes)
	}
	if len(out) < 80000 || !strings.HasSuffix(out, "…") || !utf8.ValidString(out) {
		t.Fatalf("output was not meaningfully capped with an ellipsis: bytes=%d runes=%d", len(out), utf8.RuneCountInString(out))
	}

	got := clipOutput(strings.Repeat("a", 90010), 90000, 90000)
	if utf8.RuneCountInString(got) != 89998 || len(got) != 90000 || !strings.HasSuffix(got, "…") {
		t.Fatalf("clipOutput rune cap failed: runes=%d bytes=%d", utf8.RuneCountInString(got), len(got))
	}
	got = clipOutput(strings.Repeat("𝄞", 30000), 90000, 90000)
	if len(got) > 90000 || len(got) < 89000 || utf8.RuneCountInString(got) > 90000 || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
		t.Fatalf("clipOutput byte cap failed: runes=%d bytes=%d", utf8.RuneCountInString(got), len(got))
	}
	if got := clipOutput("exact fit", 9, 9); got != "exact fit" {
		t.Fatalf("clipOutput altered exact fit: %q", got)
	}
}

func TestNotionRecentConcurrentCallsRaceFree(t *testing.T) {
	items := []notionPage{
		testPage("p1", "One", "2026-12-01T10:00:00Z", "https://www.notion.so/p1"),
		testPage("p2", "Two", "2026-12-02T10:00:00Z", "https://www.notion.so/p2"),
	}
	f := newRecentFake(t, map[string]notionList[notionPage]{"": {Results: items}})
	a := f.app()
	a.now = func() time.Time { return time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC) }
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if g%2 == 0 {
					if _, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"days":30,"limit":10}`)); err != nil {
						t.Errorf("recent: %v", err)
					}
				} else {
					if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, State: ext.EncodeState(pageState{TimeFilter: "7d"})}}); err != nil {
						t.Errorf("render: %v", err)
					}
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestNotionRecentLimitHintDependsOnLimitCap(t *testing.T) {
	var items []notionPage
	for i := 0; i < 60; i++ {
		items = append(items, testPage(fmt.Sprintf("p-%02d", i), fmt.Sprintf("Page %d", i), "2026-12-01T10:00:00Z", "https://www.notion.so/p"))
	}
	f := newRecentFake(t, map[string]notionList[notionPage]{"": {Results: items}})
	a := f.app()
	out, err := a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing first 50 of 60 matched pages; narrow query or days to see more.") || strings.Contains(out, "raise limit") {
		t.Fatalf("limit=50 hint wrong:\n%s", out)
	}
	out, err = a.callTool(t.Context(), "notion_recent", json.RawMessage(`{"limit":25}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Showing first 25 of 60 matched pages; raise limit to see more.") || strings.Contains(out, "narrow query") {
		t.Fatalf("limit=25 hint wrong:\n%s", out)
	}
}
