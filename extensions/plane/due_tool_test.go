package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type planeDueTestServer struct {
	mu         sync.Mutex
	paths      []string
	violations []string
	pages      map[int][]workItem
	pageCount  int
	projects   []project
	details    map[string]workItem
	srv        *httptest.Server
}

func newPlaneDueTestServer(t *testing.T, pages map[int][]workItem, pageCount int) *planeDueTestServer {
	t.Helper()
	f := &planeDueTestServer{pages: pages, pageCount: pageCount}
	if f.pageCount == 0 {
		f.pageCount = max(1, len(pages))
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		segments := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case len(segments) == 3 && segments[0] == "workspaces" && segments[2] == "projects":
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			projects := f.projects
			if projects == nil {
				projects = []project{}
			}
			_ = json.NewEncoder(w).Encode(page[project]{Results: projects})
		case len(segments) == 5 && segments[0] == "workspaces" && segments[2] == "projects" && segments[4] == "work-items":
			q := r.URL.Query()
			var problems []string
			if r.Method != http.MethodGet {
				problems = append(problems, "method="+r.Method)
			}
			if q.Get("per_page") != "50" || q.Get("expand") != "state" {
				problems = append(problems, "query="+r.URL.RawQuery)
			}
			pageNumber := 1
			if cursor := q.Get("cursor"); cursor != "" {
				parts := strings.Split(cursor, ":")
				if len(parts) != 3 {
					problems = append(problems, "cursor="+cursor)
				} else {
					n, err := strconv.Atoi(parts[1])
					if err != nil || n < 1 {
						problems = append(problems, "cursor="+cursor)
					} else {
						pageNumber = n + 1
					}
				}
			}
			if len(q) < 2 || len(q) > 3 {
				problems = append(problems, fmt.Sprintf("query keys=%v", q))
			}
			if len(problems) > 0 {
				f.mu.Lock()
				f.violations = append(f.violations, problems...)
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			items := f.pages[pageNumber]
			if items == nil {
				items = []workItem{}
			}
			next := ""
			if pageNumber < f.pageCount {
				next = fmt.Sprintf("50:%d:0", pageNumber)
			}
			_ = json.NewEncoder(w).Encode(page[workItem]{Results: items, NextCursor: next, NextPageResults: next != ""})
		case len(segments) == 6 && segments[0] == "workspaces" && segments[2] == "projects" && segments[4] == "work-items":
			q := r.URL.Query()
			if r.Method != http.MethodGet || q.Get("expand") != "state" || len(q) != 1 {
				f.mu.Lock()
				f.violations = append(f.violations, "invalid detail request "+r.Method+" "+r.URL.RawQuery)
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			id := segments[5]
			if item, ok := f.details[id]; ok {
				_ = json.NewEncoder(w).Encode(item)
				return
			}
			for _, items := range f.pages {
				for _, item := range items {
					if item.ID == id {
						_ = json.NewEncoder(w).Encode(item)
						return
					}
				}
			}
			w.WriteHeader(http.StatusNotFound)
		case len(segments) == 5 && segments[0] == "workspaces" && segments[2] == "projects" && segments[4] == "states":
			_ = json.NewEncoder(w).Encode(page[workflowState]{Results: sampleStates()})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *planeDueTestServer) app(now time.Time) *app {
	return &app{
		client:    newClient(f.srv.URL, testToken),
		workspace: "personal",
		receipts:  newWriteStore(""),
		now:       func() time.Time { return now },
	}
}

func (f *planeDueTestServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *planeDueTestServer) takeViolations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.violations...)
	f.violations = nil
	return out
}

func planeDueTestNow() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

func planeDueTestItem(id, name string, seq int64, priority, target string) workItem {
	return workItem{
		ID:         id,
		Name:       name,
		SequenceID: seq,
		Priority:   priority,
		TargetDate: target,
		Project:    "project-1",
		State:      entityRef{ID: "state-progress", Name: "In Progress", Group: "started"},
	}
}

func planeDueTestPages() map[int][]workItem {
	return map[int][]workItem{
		1: {
			planeDueTestItem("a-today", "Today high", 5, "high", "2026-12-29"),
			planeDueTestItem("b-overdue", "Overdue urgent", 3, "urgent", "2026-12-28"),
			planeDueTestItem("c-overdue-low", "Overdue low", 9, "low", "2026-12-27"),
			planeDueTestItem("d-upcoming", "Upcoming medium", 1, "medium", "2026-12-31"),
			planeDueTestItem("e-later", "Later high", 7, "high", "2027-01-10"),
			planeDueTestItem("f-undated", "Undated none", 4, "none", ""),
			planeDueTestItem("g-invalid", "Invalid urgent", 2, "urgent", "not-a-date"),
			planeDueTestItem("b-overdue", "Duplicate overdue", 99, "low", "2026-12-27"),
			planeDueTestItem("..", "Invalid ID", 88, "urgent", "2026-12-28"),
		},
		2: {
			planeDueTestItem("h-today", "Today urgent", 6, "urgent", "2026-12-29"),
			planeDueTestItem("a-today", "Duplicate today", 55, "urgent", "2026-12-28"),
		},
		3: {
			planeDueTestItem("i-third", "Third low", 10, "low", "2026-12-30"),
		},
	}
}

func TestPlaneDueToolSummarizesBucketsPriorityScopeAndSortsDeterministically(t *testing.T) {
	planeClearProxyEnv(t)
	f := newPlaneDueTestServer(t, planeDueTestPages(), 3)
	a := f.app(planeDueTestNow())
	out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1","pages":2,"limit":20}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Plane due | bucket: all | project: project-1 | priority: all | work items scanned: 8 | pages scanned: 2 | has more pages: yes | scoped work items: 8 | overdue: 2 | due today: 2 | upcoming within 7 days: 3 | no target date: 2 | matched: 8 | showing: 8\n",
		"target date: 2026-12-27 | status: overdue",
		"target date: none | status: no target date",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "not-a-date") {
		t.Fatalf("invalid target date leaked:\n%s", out)
	}
	order := []string{"- Work item #9:", "- Work item #3:", "- Work item #6:", "- Work item #5:", "- Work item #1:", "- Work item #7:", "- Work item #2:", "- Work item #4:"}
	pos := -1
	for _, want := range order {
		idx := strings.Index(out, want)
		if idx <= pos {
			t.Fatalf("work item order wrong at %q (pos %d <= %d):\n%s", want, idx, pos, out)
		}
		pos = idx
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
	paths := strings.Join(f.recorded(), "\n")
	if !strings.Contains(paths, "/workspaces/personal/projects/project-1/work-items/?") || !strings.Contains(paths, "cursor=50%3A1%3A0") || strings.Contains(paths, "cursor=50%3A2%3A0") {
		t.Fatalf("unexpected paths:\n%s", paths)
	}

	priorityCases := []struct {
		args     string
		scanned  int
		scoped   int
		overdue  int
		today    int
		upcoming int
		noDate   int
		matched  int
		shown    int
		orderSeq []string
	}{
		{`{"project_id":"project-1","priority":"urgent","pages":2}`, 8, 3, 1, 1, 1, 1, 3, 3, []string{"#3", "#6", "#2"}},
		{`{"project_id":"project-1","priority":"high","pages":2}`, 8, 2, 0, 1, 1, 0, 2, 2, []string{"#5", "#7"}},
		{`{"project_id":"project-1","priority":"medium","pages":2}`, 8, 1, 0, 0, 1, 0, 1, 1, []string{"#1"}},
		{`{"project_id":"project-1","priority":"low","pages":2}`, 8, 1, 1, 0, 0, 0, 1, 1, []string{"#9"}},
		{`{"project_id":"project-1","priority":"none","pages":2}`, 8, 1, 0, 0, 0, 1, 1, 1, []string{"#4"}},
	}
	for _, tc := range priorityCases {
		out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		wantHeader := fmt.Sprintf("work items scanned: %d | pages scanned: 2 | has more pages: yes | scoped work items: %d | overdue: %d | due today: %d | upcoming within 7 days: %d | no target date: %d | matched: %d | showing: %d\n",
			tc.scanned, tc.scoped, tc.overdue, tc.today, tc.upcoming, tc.noDate, tc.matched, tc.shown)
		if !strings.Contains(out, wantHeader) {
			t.Fatalf("%s header mismatch, want %q:\n%s", tc.args, wantHeader, out)
		}
		if got := strings.Count(out, "\n- Work item #"); got != len(tc.orderSeq) {
			t.Fatalf("%s listed %d items, want %d:\n%s", tc.args, got, len(tc.orderSeq), out)
		}
		pos := -1
		for _, seq := range tc.orderSeq {
			idx := strings.Index(out, "- Work item "+seq+":")
			if idx <= pos {
				t.Fatalf("%s order wrong for %s:\n%s", tc.args, seq, out)
			}
			pos = idx
		}
	}

	bucketCases := []struct {
		args    string
		matched int
		shown   int
		seqs    []string
		notice  string
	}{
		{`{"project_id":"project-1","bucket":"overdue","pages":2}`, 2, 2, []string{"#9", "#3"}, ""},
		{`{"project_id":"project-1","bucket":"today","pages":2}`, 2, 2, []string{"#6", "#5"}, ""},
		{`{"project_id":"project-1","bucket":"upcoming","days":1,"pages":2}`, 2, 2, []string{"#6", "#5"}, ""},
		{`{"project_id":"project-1","bucket":"upcoming","days":7,"pages":2}`, 3, 3, []string{"#6", "#5", "#1"}, ""},
		{`{"project_id":"project-1","bucket":"upcoming","days":30,"pages":2}`, 4, 4, []string{"#6", "#5", "#1", "#7"}, ""},
		{`{"project_id":"project-1","bucket":"overdue","priority":"high","pages":2}`, 0, 0, nil, `No work items match bucket "overdue" in the scanned pages.`},
		{`{"project_id":"project-1","limit":1,"pages":2}`, 8, 1, []string{"#9"}, "Showing first 1 of 8 matched work items; raise limit to see more."},
	}
	for _, tc := range bucketCases {
		out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		wantCounts := fmt.Sprintf("matched: %d | showing: %d\n", tc.matched, tc.shown)
		if !strings.Contains(out, wantCounts) {
			t.Fatalf("%s missing %q:\n%s", tc.args, wantCounts, out)
		}
		if got := strings.Count(out, "\n- Work item #"); got != len(tc.seqs) {
			t.Fatalf("%s listed %d items, want %d:\n%s", tc.args, got, len(tc.seqs), out)
		}
		pos := -1
		for _, seq := range tc.seqs {
			idx := strings.Index(out, "- Work item "+seq+":")
			if idx <= pos {
				t.Fatalf("%s order wrong for %s:\n%s", tc.args, seq, out)
			}
			pos = idx
		}
		if tc.notice != "" && !strings.Contains(out, tc.notice) {
			t.Fatalf("%s missing notice %q:\n%s", tc.args, tc.notice, out)
		}
	}
	if out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1","pages":1}`)); err != nil ||
		!strings.Contains(out, "work items scanned: 7 | pages scanned: 1 | has more pages: yes") || strings.Count(out, "\n- Work item #") != 7 {
		t.Fatalf("page bound wrong: %v\n%s", err, out)
	}
	if out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1","pages":5}`)); err != nil ||
		!strings.Contains(out, "work items scanned: 9 | pages scanned: 3 | has more pages: no") || strings.Count(out, "\n- Work item #") != 9 {
		t.Fatalf("full scan wrong: %v\n%s", err, out)
	}
	if _, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1","workspace_slug":"acme","pages":1}`)); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(strings.Join(f.recorded(), "\n"), "/workspaces/acme/projects/project-1/work-items/") {
		t.Fatalf("workspace_slug not used:\n%s", strings.Join(f.recorded(), "\n"))
	}
	defaultOut, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1"}`))
	wantDefaultHeader := "Plane due | bucket: all | project: project-1 | priority: all | work items scanned: 8 | pages scanned: 2 | has more pages: yes | scoped work items: 8 | overdue: 2 | due today: 2 | upcoming within 7 days: 3 | no target date: 2 | matched: 8 | showing: 8\n"
	if err != nil || !strings.HasPrefix(defaultOut, wantDefaultHeader) {
		t.Fatalf("default header wrong: %v\n%s", err, defaultOut)
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations after bucket calls: %v", v)
	}
}

func TestPlaneDueToolLimitFiftyAdvisesNarrowingFilters(t *testing.T) {
	planeClearProxyEnv(t)
	var items []workItem
	for i := 1; i <= 60; i++ {
		items = append(items, planeDueTestItem(fmt.Sprintf("item-%d", i), fmt.Sprintf("Item %d", i), int64(i), "high", "2026-12-29"))
	}
	pages := map[int][]workItem{1: items[:50], 2: items[50:]}
	f := newPlaneDueTestServer(t, pages, 2)
	a := f.app(planeDueTestNow())
	out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1","limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 60 | showing: 50\n") {
		t.Fatalf("counts wrong:\n%s", out)
	}
	if !strings.Contains(out, "Showing first 50 of 60 matched work items; narrow priority, bucket, or days to see more.") {
		t.Fatalf("limit 50 footer wrong:\n%s", out)
	}
	if strings.Contains(out, "raise limit") {
		t.Fatalf("limit 50 footer must not advise raising limit:\n%s", out)
	}
	low, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1","limit":49}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(low, "Showing first 49 of 60 matched work items; raise limit to see more.") {
		t.Fatalf("limit 49 footer wrong:\n%s", low)
	}
}

func TestPlaneDueToolStopsOnDuplicateEmptyAndInvalidCursors(t *testing.T) {
	planeClearProxyEnv(t)
	cases := []struct {
		name      string
		response  page[workItem]
		wantPages int
		wantMore  string
	}{
		{
			name:      "repeated cursor",
			response:  page[workItem]{Results: []workItem{planeDueTestItem("a", "A", 1, "high", "2026-12-29")}, NextPageResults: true, NextCursor: "50:1:0"},
			wantPages: 2,
			wantMore:  "no",
		},
		{
			name:      "empty cursor",
			response:  page[workItem]{Results: []workItem{planeDueTestItem("a", "A", 1, "high", "2026-12-29")}, NextPageResults: true, NextCursor: ""},
			wantPages: 1,
			wantMore:  "no",
		},
		{
			name:      "invalid cursor",
			response:  page[workItem]{Results: []workItem{planeDueTestItem("a", "A", 1, "high", "2026-12-29")}, NextPageResults: true, NextCursor: "bad"},
			wantPages: 1,
			wantMore:  "no",
		},
		{
			name:      "empty batch",
			response:  page[workItem]{Results: nil, NextPageResults: true, NextCursor: "50:1:0"},
			wantPages: 1,
			wantMore:  "no",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests++
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tc.response)
			}))
			defer srv.Close()
			a := &app{client: newClient(srv.URL, testToken), workspace: "personal", receipts: newWriteStore(""), now: func() time.Time { return planeDueTestNow() }}
			out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1","pages":5}`))
			if err != nil {
				t.Fatal(err)
			}
			if requests != tc.wantPages {
				t.Fatalf("requests = %d, want %d", requests, tc.wantPages)
			}
			want := fmt.Sprintf("pages scanned: %d | has more pages: %s", tc.wantPages, tc.wantMore)
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q:\n%s", want, out)
			}
		})
	}
}

func TestPlaneDueToolRejectsInvalidArguments(t *testing.T) {
	planeClearProxyEnv(t)
	f := newPlaneDueTestServer(t, map[int][]workItem{}, 1)
	a := f.app(planeDueTestNow())
	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"unknown field", []byte(`{"project_id":"project-1","extra":1}`), "unknown field"},
		{"unknown case field", []byte(`{"PROJECT_ID":"project-1"}`), "invalid JSON"},
		{"duplicate key", []byte(`{"project_id":"project-1","project_id":"project-2"}`), "invalid JSON"},
		{"case-folded duplicate", []byte(`{"project_id":"project-1","Project_ID":"project-2"}`), "invalid JSON"},
		{"escaped duplicate key", []byte(`{"project_id":"project-1","\u0070roject_id":"project-2"}`), "invalid JSON"},
		{"missing project id", []byte(`{}`), "project_id must be"},
		{"top-level null", []byte(`null`), "project_id must be"},
		{"empty project id", []byte(`{"project_id":""}`), "project_id must be"},
		{"project id null", []byte(`{"project_id":null}`), "must be a string"},
		{"project id number", []byte(`{"project_id":7}`), "must be a string"},
		{"project id bool", []byte(`{"project_id":true}`), "must be a string"},
		{"project id object", []byte(`{"project_id":{}}`), "must be a string"},
		{"project id array", []byte(`{"project_id":[]}`), "must be a string"},
		{"project id slash", []byte(`{"project_id":"a/b"}`), "project_id must be"},
		{"project id dotdot", []byte(`{"project_id":".."}`), "project_id must be"},
		{"project id space", []byte(`{"project_id":"a b"}`), "project_id must be"},
		{"project id control", []byte(`{"project_id":"a\u0007b"}`), "project_id must be"},
		{"project id bidi", []byte(`{"project_id":"a\u202eb"}`), "project_id must be"},
		{"project id too long", []byte(`{"project_id":"` + strings.Repeat("p", 129) + `"}`), "project_id must be"},
		{"workspace wrong type", []byte(`{"project_id":"project-1","workspace_slug":5}`), "must be a string"},
		{"workspace bool", []byte(`{"project_id":"project-1","workspace_slug":true}`), "must be a string"},
		{"workspace object", []byte(`{"project_id":"project-1","workspace_slug":{}}`), "must be a string"},
		{"workspace array", []byte(`{"project_id":"project-1","workspace_slug":[]}`), "must be a string"},
		{"workspace null", []byte(`{"project_id":"project-1","workspace_slug":null}`), "must be a string"},
		{"workspace empty", []byte(`{"project_id":"project-1","workspace_slug":""}`), "workspace_slug must"},
		{"workspace invalid", []byte(`{"project_id":"project-1","workspace_slug":"bad slug"}`), "workspace_slug must"},
		{"priority wrong type number", []byte(`{"project_id":"project-1","priority":5}`), "must be a string"},
		{"priority wrong type bool", []byte(`{"project_id":"project-1","priority":true}`), "must be a string"},
		{"priority wrong type object", []byte(`{"project_id":"project-1","priority":{}}`), "must be a string"},
		{"priority wrong type array", []byte(`{"project_id":"project-1","priority":[]}`), "must be a string"},
		{"priority null", []byte(`{"project_id":"project-1","priority":null}`), "must be a string"},
		{"priority empty string", []byte(`{"project_id":"project-1","priority":""}`), "priority must be"},
		{"priority invalid value", []byte(`{"project_id":"project-1","priority":"later"}`), "priority must be"},
		{"priority wrong case", []byte(`{"project_id":"project-1","priority":"High"}`), "priority must be"},
		{"priority spaces", []byte(`{"project_id":"project-1","priority":"   "}`), "priority must be"},
		{"bucket wrong type number", []byte(`{"project_id":"project-1","bucket":5}`), "must be a string"},
		{"bucket wrong type bool", []byte(`{"project_id":"project-1","bucket":true}`), "must be a string"},
		{"bucket wrong type object", []byte(`{"project_id":"project-1","bucket":{}}`), "must be a string"},
		{"bucket wrong type array", []byte(`{"project_id":"project-1","bucket":[]}`), "must be a string"},
		{"bucket null", []byte(`{"project_id":"project-1","bucket":null}`), "must be a string"},
		{"bucket empty string", []byte(`{"project_id":"project-1","bucket":""}`), "bucket must be"},
		{"bucket invalid value", []byte(`{"project_id":"project-1","bucket":"later"}`), "bucket must be"},
		{"bucket wrong case", []byte(`{"project_id":"project-1","bucket":"All"}`), "bucket must be"},
		{"bucket spaces", []byte(`{"project_id":"project-1","bucket":"   "}`), "bucket must be"},
		{"days wrong type", []byte(`{"project_id":"project-1","days":"7"}`), "must be an integer"},
		{"days bool", []byte(`{"project_id":"project-1","days":true}`), "must be an integer"},
		{"days fractional", []byte(`{"project_id":"project-1","days":1.5}`), "must be an integer"},
		{"days float integer", []byte(`{"project_id":"project-1","days":1.0}`), "must be an integer"},
		{"days exponent", []byte(`{"project_id":"project-1","days":1e1}`), "must be an integer"},
		{"days null", []byte(`{"project_id":"project-1","days":null}`), "must be an integer"},
		{"days zero", []byte(`{"project_id":"project-1","days":0}`), "days must be"},
		{"days too high", []byte(`{"project_id":"project-1","days":31}`), "days must be"},
		{"days negative", []byte(`{"project_id":"project-1","days":-1}`), "days must be"},
		{"days overflow", []byte(`{"project_id":"project-1","days":99999999999999999999}`), "must be an integer"},
		{"pages wrong type", []byte(`{"project_id":"project-1","pages":"2"}`), "must be an integer"},
		{"pages bool", []byte(`{"project_id":"project-1","pages":true}`), "must be an integer"},
		{"pages fractional", []byte(`{"project_id":"project-1","pages":1.5}`), "must be an integer"},
		{"pages float integer", []byte(`{"project_id":"project-1","pages":1.0}`), "must be an integer"},
		{"pages exponent", []byte(`{"project_id":"project-1","pages":1e1}`), "must be an integer"},
		{"pages null", []byte(`{"project_id":"project-1","pages":null}`), "must be an integer"},
		{"pages zero", []byte(`{"project_id":"project-1","pages":0}`), "pages must be"},
		{"pages too high", []byte(`{"project_id":"project-1","pages":6}`), "pages must be"},
		{"pages negative", []byte(`{"project_id":"project-1","pages":-1}`), "pages must be"},
		{"pages overflow", []byte(`{"project_id":"project-1","pages":99999999999999999999}`), "must be an integer"},
		{"limit wrong type", []byte(`{"project_id":"project-1","limit":"5"}`), "must be an integer"},
		{"limit bool", []byte(`{"project_id":"project-1","limit":false}`), "must be an integer"},
		{"limit fractional", []byte(`{"project_id":"project-1","limit":2.5}`), "must be an integer"},
		{"limit float integer", []byte(`{"project_id":"project-1","limit":2.0}`), "must be an integer"},
		{"limit exponent", []byte(`{"project_id":"project-1","limit":2e1}`), "must be an integer"},
		{"limit null", []byte(`{"project_id":"project-1","limit":null}`), "must be an integer"},
		{"limit zero", []byte(`{"project_id":"project-1","limit":0}`), "limit must be"},
		{"limit too high", []byte(`{"project_id":"project-1","limit":51}`), "limit must be"},
		{"limit negative", []byte(`{"project_id":"project-1","limit":-1}`), "limit must be"},
		{"limit overflow", []byte(`{"project_id":"project-1","limit":99999999999999999999}`), "must be an integer"},
		{"trailing token", []byte(`{"project_id":"project-1"} {}`), "invalid JSON"},
		{"array root", []byte(`[]`), "invalid JSON"},
		{"string root", []byte(`"all"`), "invalid JSON"},
		{"number root", []byte(`123`), "invalid JSON"},
		{"bool root", []byte(`true`), "invalid JSON"},
		{"deep nesting", []byte(strings.Repeat(`{"a":`, 70) + `{}` + strings.Repeat(`}`, 70)), "invalid JSON"},
		{"oversized payload", []byte(`{"project_id":"` + strings.Repeat("x", maxArgsBytes+10) + `"}`), "invalid JSON"},
		{"invalid UTF-8", []byte{'{', '"', 'p', 'r', 'o', 'j', 'e', 'c', 't', '_', 'i', 'd', '"', ':', '"', 0xff, '"', '}'}, "invalid JSON"},
		{"lone high surrogate", []byte(`{"project_id":"\ud800"}`), "lone surrogates"},
		{"lone low surrogate", []byte(`{"project_id":"\udc00"}`), "lone surrogates"},
		{"lone high then text", []byte(`{"project_id":"\ud800x"}`), "lone surrogates"},
		{"text then lone low", []byte(`{"project_id":"x\udc00"}`), "lone surrogates"},
		{"lone surrogate in key", []byte(`{"\ud800":1}`), "lone surrogates"},
		{"escaped control in bucket", []byte(`{"project_id":"project-1","bucket":"\u0007\u202e"}`), "bucket must be"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := a.callTool(t.Context(), "plane_due", tc.raw)
			if err == nil {
				t.Fatalf("accepted invalid arguments %s: %s", tc.raw, out)
			}
			if !strings.Contains(err.Error(), "invalid arguments") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q for %s does not contain %q", err, tc.raw, tc.want)
			}
		})
	}
	if paths := f.recorded(); len(paths) != 0 {
		t.Fatalf("invalid arguments reached the server: %v", paths)
	}

	for _, raw := range []string{
		`{"project_id":"project-1"}`,
		`{"project_id":"project-1","workspace_slug":"personal"}`,
		`{"project_id":"project-1","priority":"all"}`,
		`{"project_id":"project-1","priority":"urgent"}`,
		`{"project_id":"project-1","priority":"high"}`,
		`{"project_id":"project-1","priority":"medium"}`,
		`{"project_id":"project-1","priority":"low"}`,
		`{"project_id":"project-1","priority":"none"}`,
		`{"project_id":"project-1","bucket":"all"}`,
		`{"project_id":"project-1","bucket":"overdue"}`,
		`{"project_id":"project-1","bucket":"today"}`,
		`{"project_id":"project-1","bucket":"upcoming"}`,
		`{"project_id":"project-1","days":1,"pages":1,"limit":1}`,
		`{"project_id":"project-1","days":30,"pages":5,"limit":50}`,
		`{"project_id":"` + strings.Repeat("p", 128) + `"}`,
	} {
		if _, err := a.callTool(t.Context(), "plane_due", json.RawMessage(raw)); err != nil {
			t.Fatalf("rejected valid arguments %s: %v", raw, err)
		}
	}
	defaultOut, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1"}`))
	wantDefaultHeader := "Plane due | bucket: all | project: project-1 | priority: all | work items scanned: 0 | pages scanned: 1 | has more pages: no | scoped work items: 0 | overdue: 0 | due today: 0 | upcoming within 7 days: 0 | no target date: 0 | matched: 0 | showing: 0\n"
	if err != nil || !strings.HasPrefix(defaultOut, wantDefaultHeader) {
		t.Fatalf("default args header = %v\n%s", err, defaultOut)
	}
}

func TestPlaneDueToolValidationBeforeConfigurationAndUnknownTool(t *testing.T) {
	planeClearProxyEnv(t)
	a := newApp()
	if _, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1","pages":99}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("invalid arguments on unconfigured app = %v", err)
	}
	if _, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1","unknown":true}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unknown field on unconfigured app = %v", err)
	}
	if _, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1"}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("valid call on unconfigured app = %v", err)
	}
	f := newPlaneDueTestServer(t, map[int][]workItem{}, 1)
	configured := f.app(planeDueTestNow())
	for _, raw := range []string{`{"project_id":"project-1"}`, `{"project_id":"project-1","pages":99}`} {
		if _, err := configured.callTool(t.Context(), "no_such_tool", json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), "no tool") {
			t.Fatalf("unknown tool error for %s = %v", raw, err)
		}
	}
	if paths := f.recorded(); len(paths) != 0 {
		t.Fatalf("unknown tool made a request: %v", paths)
	}
	raw, err := configured.connector(t.Context(), "tools.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := raw.(toolsListResult).Tools
	index := -1
	for i, item := range tools {
		if item.Name == "plane_due" {
			index = i
		}
	}
	if index < 0 {
		t.Fatal("plane_due missing from read tools")
	}
	schema := tools[index].InputSchema
	if schema["additionalProperties"] != false || schema["type"] != "object" {
		t.Fatalf("unexpected schema: %+v", schema)
	}
	required, _ := schema["required"].([]string)
	if len(required) != 1 || required[0] != "project_id" {
		t.Fatalf("required = %v", schema["required"])
	}
	fields := schema["properties"].(map[string]any)
	if len(fields) != 7 {
		t.Fatalf("fields = %d, want 7", len(fields))
	}
	project := fields["project_id"].(map[string]any)
	if project["type"] != "string" || project["minLength"] != 1 || project["maxLength"] != 128 {
		t.Fatalf("project_id schema = %+v", project)
	}
	workspace := fields["workspace_slug"].(map[string]any)
	if workspace["type"] != "string" || workspace["pattern"] != "^[A-Za-z0-9_-]{1,80}$" {
		t.Fatalf("workspace_slug schema = %+v", workspace)
	}
	priority := fields["priority"].(map[string]any)
	if priority["type"] != "string" || priority["default"] != "all" || strings.Join(priority["enum"].([]string), ",") != "all,urgent,high,medium,low,none" {
		t.Fatalf("priority schema = %+v", priority)
	}
	bucket := fields["bucket"].(map[string]any)
	if bucket["type"] != "string" || bucket["default"] != "all" || strings.Join(bucket["enum"].([]string), ",") != "all,overdue,today,upcoming" {
		t.Fatalf("bucket schema = %+v", bucket)
	}
	for name, want := range map[string][3]int{
		"days":  {1, maxDueDays, defaultDueDays},
		"pages": {1, maxDueScanPages, defaultDueScanPages},
		"limit": {1, maxDueLimit, defaultDueLimit},
	} {
		field := fields[name].(map[string]any)
		if field["type"] != "integer" || field["minimum"] != want[0] || field["maximum"] != want[1] || field["default"] != want[2] {
			t.Fatalf("%s schema = %+v, want min=%d max=%d default=%d", name, field, want[0], want[1], want[2])
		}
	}
	for _, item := range actionTools {
		if item.Name == "plane_due" {
			t.Fatal("plane_due must not be a write action")
		}
	}
	envelope, _ := json.Marshal(map[string]any{"name": "plane_due", "args": map[string]any{"project_id": "project-1"}})
	connectorOut, err := configured.connector(t.Context(), "tools.call", envelope)
	if err != nil {
		t.Fatal(err)
	}
	text := connectorOut.(toolCallResult).Text
	if !strings.HasPrefix(text, "Plane due | bucket: all | project: project-1 |") {
		t.Fatalf("connector tools.call output = %q", text)
	}
}

type planeDueFailingTransport struct{ err error }

func (f planeDueFailingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

func TestPlaneDueToolRedactsSplitSecretsAndErrors(t *testing.T) {
	planeClearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	splitNewline := token[:6] + "\n" + token[6:]
	item := workItem{
		ID:                  "item-21",
		Name:                "Title " + splitZero,
		DescriptionStripped: "Desc " + splitControl + " https://user:secretpass@plane.example/x http://proxyuser:proxy\u200bpass@proxy.example:8080\nLine " + splitNewline,
		SequenceID:          21,
		Priority:            "high",
		TargetDate:          "2026-12-28",
		Project:             "project-1",
		ProjectIdentifier:   "READ-" + splitBidi,
		State:               entityRef{ID: "state-progress", Name: "State " + splitBidi, Group: "started"},
	}
	f := newPlaneDueTestServer(t, map[int][]workItem{1: {item}}, 1)
	f.projects = []project{{ID: "project-1", Name: "Project " + splitZero, Identifier: "PRJ-" + splitBidi}}
	f.details = map[string]workItem{"item-21": item}
	a := f.app(planeDueTestNow())
	out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Title [REDACTED]", "ID: item-21", "state: State [REDACTED]", "Description: Desc [REDACTED] https://[REDACTED]@plane.example/x http://[REDACTED]@proxy.example:8080 Line [REDACTED]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("due output missing positive redaction %q:\n%s", want, out)
		}
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitNewline, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("due output leaked %q:\n%s", leaked, out)
		}
	}
	itemsOut, err := a.callTool(t.Context(), "plane_work_items", json.RawMessage(`{"project_id":"project-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Title [REDACTED]", "State [REDACTED]"} {
		if !strings.Contains(itemsOut, want) {
			t.Fatalf("plane_work_items missing %q:\n%s", want, itemsOut)
		}
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitNewline, "secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
		if strings.Contains(itemsOut, leaked) {
			t.Fatalf("plane_work_items leaked %q:\n%s", leaked, itemsOut)
		}
	}
	itemOut, err := a.callTool(t.Context(), "plane_work_item", json.RawMessage(`{"project_id":"project-1","work_item_id":"item-21"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Title [REDACTED]", "Desc [REDACTED] https://[REDACTED]@plane.example/x"} {
		if !strings.Contains(itemOut, want) {
			t.Fatalf("plane_work_item missing %q:\n%s", want, itemOut)
		}
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitNewline, "secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
		if strings.Contains(itemOut, leaked) {
			t.Fatalf("plane_work_item leaked %q:\n%s", leaked, itemOut)
		}
	}
	projectsOut, err := a.callTool(t.Context(), "plane_projects", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Project [REDACTED]", "PRJ-[REDACTED]"} {
		if !strings.Contains(projectsOut, want) {
			t.Fatalf("plane_projects missing %q:\n%s", want, projectsOut)
		}
	}
	for _, leaked := range []string{token, splitZero, splitBidi, "\u200b", "\u202e"} {
		if strings.Contains(projectsOut, leaked) {
			t.Fatalf("plane_projects leaked %q:\n%s", leaked, projectsOut)
		}
	}

	transportErr := errors.New("Post \"https://user:secretpass@plane.example/api/v1\": Authorization: Bearer " + splitZero + " proxy http://proxyuser:proxy\u200bpass@proxy.example:8080")
	failing := f.app(planeDueTestNow())
	failing.client.http = &http.Client{Transport: planeDueFailingTransport{err: transportErr}}
	_, err = failing.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1"}`))
	if err == nil || !errors.Is(err, errUnavailable) {
		t.Fatalf("transport error chain lost: %v", err)
	}
	for _, leaked := range []string{token, splitZero, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("transport error leaked %q: %s", leaked, err)
		}
	}
	failing.record(0, transportErr)
	statusError, _ := failing.status()["error"].(string)
	if statusError == "" {
		t.Fatal("missing status error")
	}
	for _, leaked := range []string{token, splitZero, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b"} {
		if strings.Contains(statusError, leaked) {
			t.Fatalf("status error leaked %q: %s", leaked, statusError)
		}
	}
	deadline := sanitizeTransportError(context.Background(), context.DeadlineExceeded, token)
	if !errors.Is(deadline, errUnavailable) || !errors.Is(deadline, context.DeadlineExceeded) {
		t.Fatalf("deadline chain lost: %v", deadline)
	}
}

func TestPlaneDueHeaderRedactsProjectIDSecret(t *testing.T) {
	planeClearProxyEnv(t)
	f := newPlaneDueTestServer(t, map[int][]workItem{}, 1)
	a := f.app(planeDueTestNow())
	out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"`+testToken+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, testToken) || !strings.Contains(out, "project: [REDACTED]") {
		t.Fatalf("header leaked project_id secret: %s", out)
	}
}

func TestPlaneWriteResultsAndReceiptsRedactServerEchoedSecrets(t *testing.T) {
	planeClearProxyEnv(t)
	token := testToken
	var mu sync.Mutex
	var patches int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/states/"):
			_ = json.NewEncoder(w).Encode(page[workflowState]{Results: sampleStates()})
		case strings.HasSuffix(r.URL.Path, "/work-items/") && r.Method == http.MethodPost:
			item := sampleItem()
			item.ID = "item-1"
			item.Name = token
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(item)
		case strings.HasPrefix(r.URL.Path, "/workspaces/personal/projects/project-1/work-items/") && r.Method == http.MethodPatch:
			mu.Lock()
			patches++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{client: newClient(srv.URL, token), workspace: "personal", receipts: store}
	created, err := a.doAction(t.Context(), "create-echo", "plane_create_work_item", []byte(`{"project_id":"project-1","name":"Task"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(created.Text, token) || !strings.Contains(created.Text, "[REDACTED]") {
		t.Fatalf("create result leaked server-echoed secret: %q", created.Text)
	}
	updated, err := a.doAction(t.Context(), "update-echo", "plane_update_work_item", []byte(`{"project_id":"project-1","work_item_id":"`+token+`","priority":"low"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(updated.Text, token) || !strings.Contains(updated.Text, "[REDACTED]") {
		t.Fatalf("update result leaked secret: %q", updated.Text)
	}
	mu.Lock()
	patchCount := patches
	mu.Unlock()
	if patchCount != 1 {
		t.Fatalf("patches = %d, want 1", patchCount)
	}
	raw, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), token) {
		t.Fatalf("write receipts leaked secret: %s", raw)
	}
}

func TestPlaneDueClosedStatesExcludedFromBuckets(t *testing.T) {
	planeClearProxyEnv(t)
	items := []workItem{
		planeDueTestItem("open-overdue", "Open overdue", 1, "high", "2026-12-28"),
		planeDueTestItem("done-overdue", "Done overdue", 2, "high", "2026-12-28"),
		planeDueTestItem("cancel-overdue", "Cancel overdue", 3, "high", "2026-12-28"),
		planeDueTestItem("open-today", "Open today", 4, "high", "2026-12-29"),
		planeDueTestItem("done-today", "Done today", 5, "high", "2026-12-29"),
		planeDueTestItem("cancel-today", "Cancel today", 6, "high", "2026-12-29"),
		planeDueTestItem("open-upcoming", "Open upcoming", 7, "high", "2026-12-31"),
		planeDueTestItem("done-upcoming", "Done upcoming", 8, "high", "2026-12-31"),
		planeDueTestItem("cancel-upcoming", "Cancel upcoming", 9, "high", "2026-12-31"),
		planeDueTestItem("done-undated", "Done undated", 10, "high", ""),
	}
	items[1].State.Group = "completed"
	items[2].State.Group = "cancelled"
	items[4].State.Group = "completed"
	items[5].State.Group = "cancelled"
	items[7].State.Group = "completed"
	items[8].State.Group = "cancelled"
	items[9].State.Group = "completed"
	f := newPlaneDueTestServer(t, map[int][]workItem{1: items}, 1)
	a := f.app(planeDueTestNow())
	out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(`{"project_id":"project-1","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"work items scanned: 10 | pages scanned: 1 | has more pages: no | scoped work items: 10 | overdue: 1 | due today: 1 | upcoming within 7 days: 2 | no target date: 1 | matched: 10 | showing: 10\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("closed-state counts wrong, missing %q:\n%s", want, out)
		}
	}
	bucketCases := []struct {
		args string
		ids  []string
	}{
		{`{"project_id":"project-1","bucket":"overdue","pages":1}`, []string{"open-overdue"}},
		{`{"project_id":"project-1","bucket":"today","pages":1}`, []string{"open-today"}},
		{`{"project_id":"project-1","bucket":"upcoming","pages":1}`, []string{"open-today", "open-upcoming"}},
	}
	for _, tc := range bucketCases {
		out, err := a.callTool(t.Context(), "plane_due", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		if got := strings.Count(out, "\n- Work item #"); got != len(tc.ids) {
			t.Fatalf("%s listed %d items, want %d:\n%s", tc.args, got, len(tc.ids), out)
		}
		for _, id := range tc.ids {
			if !strings.Contains(out, "ID: "+id+" ") {
				t.Fatalf("%s missing open item %s:\n%s", tc.args, id, out)
			}
		}
		for _, closed := range []string{"done-overdue", "cancel-overdue", "done-today", "cancel-today", "done-upcoming", "cancel-upcoming"} {
			if strings.Contains(out, "ID: "+closed+" ") {
				t.Fatalf("%s included closed item %s:\n%s", tc.args, closed, out)
			}
		}
	}
}

func TestPlaneDueOutputCapReportsEmittedWholeItems(t *testing.T) {
	planeClearProxyEnv(t)
	now := planeDueTestNow()
	args := dueArgs{bucket: "all", priority: "all", projectID: "project-1", days: 7, pages: 2, limit: 20}
	mk := func(seq int64, title, desc string) dueItem {
		item := planeDueTestItem(fmt.Sprintf("item-%d", seq), title, seq, "high", "2026-12-29")
		item.DescriptionStripped = desc
		return dueItemInfo(item)
	}
	full := func(seq int64) dueItem {
		return mk(seq, strings.Repeat("字", 500), strings.Repeat("详", 500))
	}
	build := func(shown []dueItem, matched int) string {
		scan := dueScan{Items: shown, Pages: 1}
		counts := dueCounts{Scanned: len(shown), Scoped: len(shown), Today: len(shown), Upcoming: len(shown), Matched: matched, Shown: len(shown)}
		return formatDueReport(scan, args, shown, counts, now, "")
	}
	showingRe := regexp.MustCompile(`\| showing: (\d+)\n`)
	parseShowing := func(out string) int {
		m := showingRe.FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("missing showing header:\n%s", out)
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	all := make([]dueItem, 0, 40)
	for i := 1; i <= 40; i++ {
		all = append(all, full(int64(i)))
	}
	out := build(all, len(all))
	if !strings.Contains(out, "(output cap reached)") {
		t.Fatalf("expected output cap notice:\n%s", out)
	}
	emitted := parseShowing(out)
	if emitted <= 0 || emitted >= len(all) {
		t.Fatalf("emitted = %d, want between 1 and %d", emitted, len(all)-1)
	}
	if got := strings.Count(out, "- Work item #"); got != emitted {
		t.Fatalf("listed items = %d, want emitted %d", got, emitted)
	}
	if got := strings.Count(out, "\n  ID: "); got != emitted {
		t.Fatalf("complete ID lines = %d, want %d", got, emitted)
	}
	if got := strings.Count(out, "\n  Description: "); got != emitted {
		t.Fatalf("complete Description lines = %d, want %d", got, emitted)
	}
	if !strings.HasSuffix(out, fmt.Sprintf("Showing first %d of %d matched work items (output cap reached)\n", emitted, len(all))) {
		t.Fatalf("cap notice mismatch:\n%s", out)
	}
	if utf8.RuneCountInString(out) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
		t.Fatalf("cap output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(out), len(out))
	}
	if strings.Contains(out, dueTruncationNotice) {
		t.Fatal("cap output used mid-stream truncation notice")
	}

	// Precise whole-item boundary: base full items plus one variable item.
	var base, maxV = emitted, -1
	for v := 0; v <= 1000; v++ {
		titleLen := min(v, 500)
		descLen := v - titleLen
		title := "V"
		if titleLen > 0 {
			title = strings.Repeat("题", titleLen)
		}
		shown := make([]dueItem, 0, base+1)
		for i := 1; i <= base; i++ {
			shown = append(shown, full(int64(i)))
		}
		shown = append(shown, mk(int64(base+1), title, strings.Repeat("详", descLen)))
		vout := build(shown, len(shown))
		if !strings.Contains(vout, "(output cap reached)") && strings.Count(vout, "- Work item #") == len(shown) && parseShowing(vout) == len(shown) {
			maxV = v
			continue
		}
		break
	}
	if maxV == 1000 {
		t.Fatalf("variable item range did not reach boundary")
	}
	if maxV < 0 {
		// Even the minimal variable item does not fit: exact item-count boundary.
		baseOut := build(all[:base], base)
		if strings.Contains(baseOut, "(output cap reached)") || parseShowing(baseOut) != base {
			t.Fatalf("base full items should fit without cap:\n%s", baseOut)
		}
		extraOut := build(all[:base+1], base+1)
		if !strings.Contains(extraOut, "(output cap reached)") || parseShowing(extraOut) != base {
			t.Fatalf("minimal extra item should trigger cap:\n%s", extraOut)
		}
		return
	}
	fitV := func(v int) string {
		titleLen := min(v, 500)
		descLen := v - titleLen
		title := "V"
		if titleLen > 0 {
			title = strings.Repeat("题", titleLen)
		}
		shown := make([]dueItem, 0, base+1)
		for i := 1; i <= base; i++ {
			shown = append(shown, full(int64(i)))
		}
		shown = append(shown, mk(int64(base+1), title, strings.Repeat("详", descLen)))
		return build(shown, len(shown))
	}
	fits := fitV(maxV)
	if strings.Contains(fits, "(output cap reached)") || parseShowing(fits) != base+1 || strings.Count(fits, "- Work item #") != base+1 {
		t.Fatalf("boundary item at maxV should fit whole:\n%s", fits)
	}
	if utf8.RuneCountInString(fits) > maxDueOutputRunes || len(fits) > maxDueOutputBytes {
		t.Fatalf("boundary output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(fits), len(fits))
	}
	over := fitV(maxV + 1)
	if !strings.Contains(over, "(output cap reached)") || parseShowing(over) != base || strings.Count(over, "- Work item #") != base {
		t.Fatalf("one more rune should drop the whole item:\n%s", over)
	}
	if !strings.HasSuffix(over, fmt.Sprintf("Showing first %d of %d matched work items (output cap reached)\n", base, base+1)) {
		t.Fatalf("boundary cap notice wrong:\n%s", over)
	}
	if utf8.RuneCountInString(over) > maxDueOutputRunes || len(over) > maxDueOutputBytes {
		t.Fatalf("over-boundary output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(over), len(over))
	}

	// Limit-truncated input that also hits the output cap reports the full
	// matched total in the cap notice.
	bigShown := make([]dueItem, 0, 50)
	for i := 1; i <= 50; i++ {
		bigShown = append(bigShown, full(int64(i)))
	}
	scan := dueScan{Items: bigShown, Pages: 1}
	counts := dueCounts{Scanned: 50, Scoped: 50, Today: 50, Upcoming: 50, Matched: 60, Shown: 50}
	limited := formatDueReport(scan, args, bigShown, counts, now, "")
	limEmitted := parseShowing(limited)
	if limEmitted <= 0 || limEmitted >= 50 {
		t.Fatalf("limited emitted = %d", limEmitted)
	}
	if !strings.Contains(limited, "matched: 60 | showing: ") || !strings.HasSuffix(limited, fmt.Sprintf("Showing first %d of 60 matched work items (output cap reached)\n", limEmitted)) {
		t.Fatalf("limited cap notice wrong:\n%s", limited)
	}
	if utf8.RuneCountInString(limited) > maxDueOutputRunes || len(limited) > maxDueOutputBytes {
		t.Fatalf("limited output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(limited), len(limited))
	}
}
