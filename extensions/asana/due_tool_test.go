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
)

type dueServer struct {
	mu         sync.Mutex
	paths      []string
	violations []string
	pages      map[string][]task
	next       map[string]string
	srv        *httptest.Server
}

func newDueServer(t *testing.T, pages map[string][]task, next map[string]string) *dueServer {
	t.Helper()
	f := &dueServer{pages: pages, next: next}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/tasks" || r.Method != http.MethodGet {
			f.mu.Lock()
			f.violations = append(f.violations, "unexpected "+r.Method+" "+r.URL.Path)
			f.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		var problems []string
		if validGID(q.Get("workspace")) != nil {
			problems = append(problems, "workspace="+q.Get("workspace"))
		}
		if q.Get("assignee") != "me" {
			problems = append(problems, "assignee="+q.Get("assignee"))
		}
		if q.Get("completed_since") != "now" {
			problems = append(problems, "completed_since="+q.Get("completed_since"))
		}
		if q.Get("limit") != "100" {
			problems = append(problems, "limit="+q.Get("limit"))
		}
		if q.Get("opt_fields") == "" {
			problems = append(problems, "missing opt_fields")
		}
		for key := range q {
			switch key {
			case "workspace", "assignee", "completed_since", "limit", "opt_fields", "offset":
			default:
				problems = append(problems, "unexpected query key "+key)
			}
		}
		if len(problems) > 0 {
			f.mu.Lock()
			f.violations = append(f.violations, problems...)
			f.mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		off := q.Get("offset")
		out := page[task]{Data: f.pages[off]}
		if nx := f.next[off]; nx != "" {
			out.NextPage = &nextPage{Offset: nx}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *dueServer) app(now time.Time) *app {
	return &app{
		client:   newClient(f.srv.URL, testToken),
		receipts: newWriteStore(""),
		now:      func() time.Time { return now },
	}
}

func (f *dueServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *dueServer) takeViolations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.violations...)
	f.violations = nil
	return out
}

func dueTestNow() time.Time {
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

func dueProject(gid, name string) resource {
	return resource{GID: gid, Name: name}
}

func dueFixturePages() (map[string][]task, map[string]string) {
	pages := map[string][]task{
		"": {
			{GID: "task-5", Name: "Today later", Projects: []resource{dueProject("project-1", "Reading")}, DueAt: "2026-12-29T18:00:00.000Z"},
			{GID: "task-3", Name: "Overdue yesterday", Projects: []resource{dueProject("project-1", "Reading")}, DueOn: "2026-12-28"},
			{GID: "task-9", Name: "Today earlier", Projects: []resource{dueProject("project-2", "Work")}, DueAt: "2026-12-29T08:00:00.000Z"},
			{GID: "task-1", Name: "Upcoming soon", Projects: []resource{dueProject("project-1", "Reading")}, DueOn: "2026-12-31"},
			{GID: "task-7", Name: "Later beyond window", Projects: []resource{dueProject("project-1", "Reading")}, DueOn: "2027-01-10"},
			{GID: "task-4", Name: "Undated", Projects: []resource{dueProject("project-1", "Reading")}},
			{GID: "task-2", Name: "Done task", Projects: []resource{dueProject("project-2", "Work")}, DueOn: "2026-12-28", Completed: true},
			{GID: "../bad", Name: "Invalid GID", Projects: []resource{dueProject("project-1", "Reading")}, DueOn: "2026-12-28"},
		},
		"off-2": {
			{GID: "task-6", Name: "Due at now", Projects: []resource{dueProject("project-1", "Reading")}, DueAt: "2026-12-29T12:00:00Z"},
			{GID: "task-4", Name: "Duplicate undated", Projects: []resource{dueProject("project-1", "Reading")}},
			{GID: "task-3", Name: "Duplicate overdue", Projects: []resource{dueProject("project-1", "Reading")}, DueOn: "2026-12-28"},
		},
		"off-3": {
			{GID: "task-10", Name: "Third page task", Projects: []resource{dueProject("project-1", "Reading")}, DueOn: "2026-12-30"},
			{GID: "task-12", Name: "Invalid due", Projects: []resource{dueProject("project-1", "Reading")}, DueAt: "not-a-date"},
			{GID: "task-13", Name: "Due at wins", Projects: []resource{dueProject("project-1", "Reading")}, DueAt: "2026-12-31T09:00:00Z", DueOn: "2027-05-01"},
		},
	}
	next := map[string]string{"": "off-2", "off-2": "off-3"}
	return pages, next
}

func TestDueToolSummarizesBucketsAndSortsDeterministically(t *testing.T) {
	pages, next := dueFixturePages()
	f := newDueServer(t, pages, next)
	a := f.app(dueTestNow())
	out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","pages":2,"limit":20}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Asana due | bucket: all | workspace: workspace-1 | project: all | tasks scanned: 7 | pages scanned: 2 | has more pages: yes | scoped tasks: 7 | overdue: 1 | due today: 3 | upcoming within 7 days: 4 | no due date: 1 | matched: 7 | showing: 7",
		"Due: none", "state: overdue", "state: today", "state: upcoming", "state: later",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	order := []string{"- Task task-3:", "- Task task-9:", "- Task task-6:", "- Task task-5:", "- Task task-1:", "- Task task-7:", "- Task task-4:"}
	pos := -1
	for _, want := range order {
		idx := strings.Index(out, want)
		if idx <= pos {
			t.Fatalf("task order wrong at %q (pos %d <= %d):\n%s", want, idx, pos, out)
		}
		pos = idx
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations: %v", v)
	}
	paths := strings.Join(f.recorded(), "\n")
	if !strings.Contains(paths, "/tasks?") || !strings.Contains(paths, "offset=off-2") || strings.Contains(paths, "offset=off-3") {
		t.Fatalf("unexpected paths:\n%s", paths)
	}

	bucketCases := []struct {
		args    string
		matched int
		shown   int
		ids     []string
		notice  string
	}{
		{`{"workspace_gid":"workspace-1","bucket":"overdue","pages":2}`, 1, 1, []string{"task-3"}, ""},
		{`{"workspace_gid":"workspace-1","bucket":"today","pages":2}`, 3, 3, []string{"task-9", "task-6", "task-5"}, ""},
		{`{"workspace_gid":"workspace-1","bucket":"upcoming","days":1,"pages":2}`, 3, 3, []string{"task-9", "task-6", "task-5"}, ""},
		{`{"workspace_gid":"workspace-1","bucket":"upcoming","days":7,"pages":2}`, 4, 4, []string{"task-9", "task-6", "task-5", "task-1"}, ""},
		{`{"workspace_gid":"workspace-1","bucket":"upcoming","days":30,"pages":2}`, 5, 5, []string{"task-9", "task-6", "task-5", "task-1", "task-7"}, ""},
		{`{"workspace_gid":"workspace-1","bucket":"all","project_gid":"project-2","pages":2}`, 1, 1, []string{"task-9"}, ""},
		{`{"workspace_gid":"workspace-1","bucket":"all","project_gid":"project-999","pages":2}`, 0, 0, nil, `No tasks match bucket "all" in the scanned pages.`},
		{`{"workspace_gid":"workspace-1","bucket":"all","limit":1,"pages":2}`, 7, 1, []string{"task-3"}, "Showing first 1 of 7 matched tasks; raise limit to see more."},
	}
	for _, tc := range bucketCases {
		out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		wantCounts := fmt.Sprintf("matched: %d | showing: %d\n", tc.matched, tc.shown)
		if !strings.Contains(out, wantCounts) {
			t.Fatalf("%s missing %q:\n%s", tc.args, wantCounts, out)
		}
		if got := strings.Count(out, "\n- Task "); got != len(tc.ids) {
			t.Fatalf("%s listed %d tasks, want %d:\n%s", tc.args, got, len(tc.ids), out)
		}
		pos := -1
		for _, id := range tc.ids {
			idx := strings.Index(out, "- Task "+id+":")
			if idx <= pos {
				t.Fatalf("%s order wrong for %s:\n%s", tc.args, id, out)
			}
			pos = idx
		}
		if tc.notice != "" && !strings.Contains(out, tc.notice) {
			t.Fatalf("%s missing notice %q:\n%s", tc.args, tc.notice, out)
		}
	}
	defaultOut, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1"}`))
	wantDefaultHeader := "Asana due | bucket: all | workspace: workspace-1 | project: all | tasks scanned: 7 | pages scanned: 2 | has more pages: yes | scoped tasks: 7 | overdue: 1 | due today: 3 | upcoming within 7 days: 4 | no due date: 1 | matched: 7 | showing: 7\n"
	if err != nil || !strings.HasPrefix(defaultOut, wantDefaultHeader) {
		t.Fatalf("default header wrong: %v\n%s", err, defaultOut)
	}
	if out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","project_gid":"project-2"}`)); err != nil ||
		!strings.Contains(out, "tasks scanned: 7") || !strings.Contains(out, "scoped tasks: 1") || !strings.Contains(out, "overdue: 0") ||
		!strings.Contains(out, "due today: 1") || !strings.Contains(out, "upcoming within 7 days: 1") || !strings.Contains(out, "no due date: 0") ||
		!strings.Contains(out, "matched: 1 | showing: 1") || strings.Count(out, "\n- Task ") != 1 || !strings.Contains(out, "- Task task-9:") {
		t.Fatalf("project filter counts wrong: %v\n%s", err, out)
	}
	if out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","pages":1}`)); err != nil ||
		!strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "has more pages: yes") || !strings.Contains(out, "tasks scanned: 6") ||
		!strings.Contains(out, "matched: 6 | showing: 6") || strings.Count(out, "\n- Task ") != 6 {
		t.Fatalf("page bound wrong: %v\n%s", err, out)
	}
	fullOut, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","pages":5}`))
	if err != nil ||
		!strings.Contains(fullOut, "pages scanned: 3") || !strings.Contains(fullOut, "has more pages: no") || !strings.Contains(fullOut, "tasks scanned: 10") ||
		!strings.Contains(fullOut, "scoped tasks: 10") || !strings.Contains(fullOut, "overdue: 1") || !strings.Contains(fullOut, "due today: 3") ||
		!strings.Contains(fullOut, "upcoming within 7 days: 6") || !strings.Contains(fullOut, "no due date: 2") || !strings.Contains(fullOut, "matched: 10 | showing: 10") {
		t.Fatalf("full scan wrong: %v\n%s", err, fullOut)
	}
	last12 := strings.Index(fullOut, "- Task task-12:")
	last4 := strings.Index(fullOut, "- Task task-4:")
	if last12 < 0 || last4 < 0 || last12 > last4 {
		t.Fatalf("undated tasks not sorted by GID ascending:\n%s", fullOut)
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations after bucket calls: %v", v)
	}
}

func TestDueToolStopsOnEmptyRepeatedAndCyclicOffsets(t *testing.T) {
	cases := []struct {
		name      string
		pages     map[string][]task
		next      map[string]string
		pagesReq  int
		wantPages int
		wantMore  string
		wantTasks int
	}{
		{
			name:      "empty next offset",
			pages:     map[string][]task{"": {{GID: "task-1", Name: "One"}}},
			next:      map[string]string{"": "   "},
			pagesReq:  3,
			wantPages: 1,
			wantMore:  "no",
			wantTasks: 1,
		},
		{
			name: "repeated offset",
			pages: map[string][]task{
				"":      {{GID: "task-1", Name: "One"}},
				"off-1": {{GID: "task-2", Name: "Two"}},
			},
			next:      map[string]string{"": "off-1", "off-1": "off-1"},
			pagesReq:  5,
			wantPages: 2,
			wantMore:  "no",
			wantTasks: 2,
		},
		{
			name: "cyclic offset",
			pages: map[string][]task{
				"":      {{GID: "task-1", Name: "One"}},
				"off-1": {{GID: "task-2", Name: "Two"}},
				"off-2": {{GID: "task-3", Name: "Three"}},
			},
			next:      map[string]string{"": "off-1", "off-1": "off-2", "off-2": "off-1"},
			pagesReq:  5,
			wantPages: 3,
			wantMore:  "no",
			wantTasks: 3,
		},
		{
			name: "page bound reached with more pages",
			pages: map[string][]task{
				"":      {{GID: "task-1", Name: "One"}},
				"off-1": {{GID: "task-2", Name: "Two"}},
				"off-2": {{GID: "task-3", Name: "Three"}},
			},
			next:      map[string]string{"": "off-1", "off-1": "off-2"},
			pagesReq:  2,
			wantPages: 2,
			wantMore:  "yes",
			wantTasks: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDueServer(t, tc.pages, tc.next)
			a := f.app(dueTestNow())
			out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(fmt.Sprintf(`{"workspace_gid":"workspace-1","pages":%d}`, tc.pagesReq)))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				fmt.Sprintf("pages scanned: %d", tc.wantPages),
				"has more pages: " + tc.wantMore,
				fmt.Sprintf("tasks scanned: %d", tc.wantTasks),
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("missing %q in:\n%s", want, out)
				}
			}
			if v := f.takeViolations(); len(v) > 0 {
				t.Fatalf("violations: %v", v)
			}
		})
	}
}

func TestDueToolRejectsInvalidArguments(t *testing.T) {
	f := newDueServer(t, map[string][]task{}, nil)
	a := f.app(dueTestNow())
	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"missing workspace", []byte(`{}`), "workspace_gid is required"},
		{"null root", []byte(`null`), "workspace_gid is required"},
		{"unknown field", []byte(`{"workspace_gid":"workspace-1","extra":1}`), "unknown JSON field"},
		{"unknown case field", []byte(`{"workspace_gid":"workspace-1","BUCKET":"all"}`), "must match exact key"},
		{"duplicate key", []byte(`{"workspace_gid":"workspace-1","workspace_gid":"workspace-2"}`), "duplicate JSON key"},
		{"case-folded duplicate", []byte(`{"workspace_gid":"workspace-1","WORKSPACE_GID":"workspace-2"}`), "case-conflicting"},
		{"escaped duplicate key", []byte(`{"workspace_gid":"workspace-1","\u0077orkspace_gid":"workspace-2"}`), "duplicate JSON key"},
		{"long s folded key", []byte(`{"workspace_gid":"workspace-1","work\u017fpace_gid":"workspace-2"}`), "case-conflicting"},
		{"workspace wrong type number", []byte(`{"workspace_gid":5}`), "must be a string"},
		{"workspace wrong type bool", []byte(`{"workspace_gid":true}`), "must be a string"},
		{"workspace wrong type object", []byte(`{"workspace_gid":{}}`), "must be a string"},
		{"workspace wrong type array", []byte(`{"workspace_gid":[]}`), "must be a string"},
		{"workspace null", []byte(`{"workspace_gid":null}`), "must be a string"},
		{"workspace empty string", []byte(`{"workspace_gid":""}`), "workspace_gid must be"},
		{"workspace invalid", []byte(`{"workspace_gid":"../bad"}`), "workspace_gid must be"},
		{"project wrong type", []byte(`{"workspace_gid":"workspace-1","project_gid":7}`), "must be a string"},
		{"project null", []byte(`{"workspace_gid":"workspace-1","project_gid":null}`), "must be a string"},
		{"project empty", []byte(`{"workspace_gid":"workspace-1","project_gid":""}`), "project_gid must be"},
		{"project invalid", []byte(`{"workspace_gid":"workspace-1","project_gid":"a/b"}`), "project_gid must be"},
		{"bucket wrong type number", []byte(`{"workspace_gid":"workspace-1","bucket":5}`), "must be a string"},
		{"bucket wrong type bool", []byte(`{"workspace_gid":"workspace-1","bucket":true}`), "must be a string"},
		{"bucket wrong type object", []byte(`{"workspace_gid":"workspace-1","bucket":{}}`), "must be a string"},
		{"bucket wrong type array", []byte(`{"workspace_gid":"workspace-1","bucket":[]}`), "must be a string"},
		{"bucket null", []byte(`{"workspace_gid":"workspace-1","bucket":null}`), "must be a string"},
		{"bucket empty string", []byte(`{"workspace_gid":"workspace-1","bucket":""}`), "bucket must be"},
		{"bucket invalid value", []byte(`{"workspace_gid":"workspace-1","bucket":"later"}`), "bucket must be"},
		{"bucket wrong case", []byte(`{"workspace_gid":"workspace-1","bucket":"All"}`), "bucket must be"},
		{"bucket spaces", []byte(`{"workspace_gid":"workspace-1","bucket":"   "}`), "bucket must be"},
		{"days wrong type", []byte(`{"workspace_gid":"workspace-1","days":"7"}`), "must be an integer"},
		{"days bool", []byte(`{"workspace_gid":"workspace-1","days":true}`), "must be an integer"},
		{"days fractional", []byte(`{"workspace_gid":"workspace-1","days":1.5}`), "must be an integer"},
		{"days float integer", []byte(`{"workspace_gid":"workspace-1","days":1.0}`), "must be an integer"},
		{"days exponent", []byte(`{"workspace_gid":"workspace-1","days":1e1}`), "must be an integer"},
		{"days null", []byte(`{"workspace_gid":"workspace-1","days":null}`), "must be an integer"},
		{"days zero", []byte(`{"workspace_gid":"workspace-1","days":0}`), "days must be"},
		{"days too high", []byte(`{"workspace_gid":"workspace-1","days":31}`), "days must be"},
		{"days negative", []byte(`{"workspace_gid":"workspace-1","days":-1}`), "days must be"},
		{"days overflow", []byte(`{"workspace_gid":"workspace-1","days":99999999999999999999}`), "must be an integer"},
		{"pages wrong type", []byte(`{"workspace_gid":"workspace-1","pages":"2"}`), "must be an integer"},
		{"pages bool", []byte(`{"workspace_gid":"workspace-1","pages":true}`), "must be an integer"},
		{"pages fractional", []byte(`{"workspace_gid":"workspace-1","pages":1.5}`), "must be an integer"},
		{"pages float integer", []byte(`{"workspace_gid":"workspace-1","pages":1.0}`), "must be an integer"},
		{"pages exponent", []byte(`{"workspace_gid":"workspace-1","pages":1e1}`), "must be an integer"},
		{"pages null", []byte(`{"workspace_gid":"workspace-1","pages":null}`), "must be an integer"},
		{"pages zero", []byte(`{"workspace_gid":"workspace-1","pages":0}`), "pages must be"},
		{"pages too high", []byte(`{"workspace_gid":"workspace-1","pages":6}`), "pages must be"},
		{"pages negative", []byte(`{"workspace_gid":"workspace-1","pages":-1}`), "pages must be"},
		{"pages overflow", []byte(`{"workspace_gid":"workspace-1","pages":99999999999999999999}`), "must be an integer"},
		{"limit wrong type", []byte(`{"workspace_gid":"workspace-1","limit":"5"}`), "must be an integer"},
		{"limit bool", []byte(`{"workspace_gid":"workspace-1","limit":false}`), "must be an integer"},
		{"limit fractional", []byte(`{"workspace_gid":"workspace-1","limit":2.5}`), "must be an integer"},
		{"limit float integer", []byte(`{"workspace_gid":"workspace-1","limit":2.0}`), "must be an integer"},
		{"limit exponent", []byte(`{"workspace_gid":"workspace-1","limit":2e1}`), "must be an integer"},
		{"limit null", []byte(`{"workspace_gid":"workspace-1","limit":null}`), "must be an integer"},
		{"limit zero", []byte(`{"workspace_gid":"workspace-1","limit":0}`), "limit must be"},
		{"limit too high", []byte(`{"workspace_gid":"workspace-1","limit":51}`), "limit must be"},
		{"limit negative", []byte(`{"workspace_gid":"workspace-1","limit":-1}`), "limit must be"},
		{"limit overflow", []byte(`{"workspace_gid":"workspace-1","limit":99999999999999999999}`), "must be an integer"},
		{"trailing token", []byte(`{"workspace_gid":"workspace-1"} {}`), "trailing JSON value"},
		{"array root", []byte(`[]`), "expected JSON object"},
		{"string root", []byte(`"all"`), "expected JSON object"},
		{"number root", []byte(`123`), "expected JSON object"},
		{"bool root", []byte(`true`), "expected JSON object"},
		{"deep nesting", []byte(`{"workspace_gid":` + strings.Repeat(`{"a":`, 70) + `{}` + strings.Repeat(`}`, 70) + `}`), "nesting depth"},
		{"oversized payload", []byte(`{"workspace_gid":"` + strings.Repeat("x", maxDueArgsBytes+10) + `"}`), "too large"},
		{"invalid UTF-8", []byte{'{', '"', 'w', 'o', 'r', 'k', 's', 'p', 'a', 'c', 'e', '_', 'g', 'i', 'd', '"', ':', '"', 0xff, '"', '}'}, "UTF-8"},
		{"lone high surrogate", []byte(`{"workspace_gid":"\ud800"}`), "lone surrogates"},
		{"lone low surrogate", []byte(`{"workspace_gid":"\udc00"}`), "lone surrogates"},
		{"lone high then text", []byte(`{"workspace_gid":"\ud800x"}`), "lone surrogates"},
		{"text then lone low", []byte(`{"workspace_gid":"x\udc00"}`), "lone surrogates"},
		{"lone surrogate in key", []byte(`{"\ud800":1}`), "lone surrogates"},
		{"escaped control in bucket", []byte(`{"workspace_gid":"workspace-1","bucket":"\u0007\u202e"}`), "bucket must be"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := a.callTool(t.Context(), "asana_due", tc.raw)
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
		`{"workspace_gid":"workspace-1"}`,
		`{"workspace_gid":"workspace-1","bucket":"all"}`,
		`{"workspace_gid":"workspace-1","bucket":"overdue"}`,
		`{"workspace_gid":"workspace-1","bucket":"today"}`,
		`{"workspace_gid":"workspace-1","bucket":"upcoming"}`,
		`{"workspace_gid":"workspace-1","project_gid":"project-1"}`,
		`{"workspace_gid":"workspace-1","days":1,"pages":1,"limit":1}`,
		`{"workspace_gid":"workspace-1","days":30,"pages":5,"limit":50}`,
	} {
		if _, err := a.callTool(t.Context(), "asana_due", json.RawMessage(raw)); err != nil {
			t.Fatalf("rejected valid arguments %s: %v", raw, err)
		}
	}
	defaultOut, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1"}`))
	want := "Asana due | bucket: all | workspace: workspace-1 | project: all | tasks scanned: 0 | pages scanned: 1 | has more pages: no | scoped tasks: 0 | overdue: 0 | due today: 0 | upcoming within 7 days: 0 | no due date: 0 | matched: 0 | showing: 0\n"
	if err != nil || !strings.HasPrefix(defaultOut, want) {
		t.Fatalf("default args header = %v\n%s", err, defaultOut)
	}
}

func TestDueToolValidationBeforeConfigurationAndUnknownTool(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","pages":99}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("invalid arguments on unconfigured app = %v", err)
	}
	if _, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","unknown":true}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unknown field on unconfigured app = %v", err)
	}
	if _, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1"}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("valid call on unconfigured app = %v", err)
	}
	f := newDueServer(t, map[string][]task{}, nil)
	configured := f.app(dueTestNow())
	for _, raw := range []string{`{}`, `{"workspace_gid":"workspace-1","pages":99}`} {
		if _, err := configured.callTool(t.Context(), "no_such_tool", json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), "no tool") {
			t.Fatalf("unknown tool error for %s = %v", raw, err)
		}
	}
	if paths := f.recorded(); len(paths) != 0 {
		t.Fatalf("unknown tool or invalid arguments made a request: %v", paths)
	}
	raw, err := configured.connector(t.Context(), "tools.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := raw.(toolsResult).Tools
	index := -1
	for i, item := range tools {
		if item.Name == "asana_due" {
			index = i
		}
	}
	if index < 0 {
		t.Fatal("asana_due missing from read tools")
	}
	schema := tools[index].InputSchema
	fields := schema["properties"].(map[string]any)
	if schema["additionalProperties"] != false || len(fields) != 6 {
		t.Fatalf("unexpected schema: %+v", schema)
	}
	required, _ := schema["required"].([]string)
	if len(required) != 1 || required[0] != "workspace_gid" {
		t.Fatalf("required = %v", schema["required"])
	}
	for _, name := range []string{"workspace_gid", "project_gid"} {
		field := fields[name].(map[string]any)
		if field["type"] != "string" || field["minLength"] != 1 || field["maxLength"] != maxGIDBytes {
			t.Fatalf("%s schema = %+v", name, field)
		}
	}
	bucket := fields["bucket"].(map[string]any)
	if bucket["type"] != "string" || bucket["default"] != "all" {
		t.Fatalf("bucket schema = %+v", bucket)
	}
	enum := bucket["enum"].([]string)
	if strings.Join(enum, ",") != "all,overdue,today,upcoming" {
		t.Fatalf("bucket enum = %v", enum)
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
		if item.Name == "asana_due" {
			t.Fatal("asana_due must not be a write action")
		}
	}
	envelope, _ := json.Marshal(map[string]any{"name": "asana_due", "args": map[string]any{"workspace_gid": "workspace-1"}})
	connectorOut, err := configured.connector(t.Context(), "tools.call", envelope)
	if err != nil {
		t.Fatal(err)
	}
	text := connectorOut.(textResult).Text
	if !strings.HasPrefix(text, "Asana due | bucket: all | workspace: workspace-1 |") {
		t.Fatalf("connector tools.call output = %q", text)
	}
}

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

func TestDueToolRedactsSplitSecretsAndErrors(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	splitControl := token[:4] + "\x00" + token[4:]
	splitVariation := token[:4] + "\ufe0f" + token[4:]
	tasks := []task{{
		GID:      "task-1",
		Name:     "Title " + splitZero,
		Notes:    "Line one https://user:secretpass@asana.example/x\nLine two " + splitBidi + "\nProxy http://proxyuser:proxy\u200bpass@proxy.example:8080",
		DueOn:    "2026-12-28",
		Projects: []resource{{GID: "project-1", Name: "Project " + splitControl}},
	}}
	f := newDueServer(t, map[string][]task{"": tasks}, nil)
	out, err := f.app(dueTestNow()).callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("missing redaction marker:\n%s", out)
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitVariation, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00", "\ufe0f"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("due output leaked %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "Title [REDACTED]") || !strings.Contains(out, "Project [REDACTED]") || !strings.Contains(out, "https://[REDACTED]@asana.example/x") {
		t.Fatalf("due output missing positive redaction:\n%s", out)
	}

	raw := errors.New("proxyconnect http://proxyuser:proxypass@proxy.example failed: Authorization: Bearer " + splitZero)
	cl := newClient("https://app.asana.com/api/1.0", token)
	cl.http = &http.Client{Transport: failingTransport{err: raw}}
	ea := &app{client: cl, receipts: newWriteStore(""), now: func() time.Time { return dueTestNow() }}
	_, err = ea.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1"}`))
	if !errors.Is(err, errUnavailable) || !errors.Is(err, raw) {
		t.Fatalf("transport error chain = %v", err)
	}
	for _, leaked := range []string{token, splitZero, "proxyuser", "proxypass", "secretpass"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("transport error leaked %q: %s", leaked, err)
		}
	}
	if strings.Contains(err.Error(), "\u200b") {
		t.Fatalf("transport error kept invisible character: %q", err.Error())
	}
}

func TestDueToolClockInjectionAndTimeZoneDeterminism(t *testing.T) {
	pages := map[string][]task{"": {
		{GID: "task-1", Name: "Past today", DueAt: "2026-12-29T22:00:00Z"},
		{GID: "task-2", Name: "Later today", DueAt: "2026-12-29T23:45:00Z"},
		{GID: "task-3", Name: "Tomorrow UTC", DueAt: "2026-12-30T00:15:00Z"},
		{GID: "task-4", Name: "Offset to tomorrow", DueAt: "2026-12-29T23:59:59-02:00"},
	}}
	f := newDueServer(t, pages, nil)
	instant := time.Date(2026, 12, 29, 23, 30, 0, 0, time.UTC)
	var outputs []string
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)} {
		a := &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return instant.In(zone) }}
		out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1"}`))
		if err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, out)
	}
	for i := 1; i < len(outputs); i++ {
		if outputs[i] != outputs[0] {
			t.Fatalf("output depends on clock zone:\n%s\n---\n%s", outputs[0], outputs[i])
		}
	}
	for _, want := range []string{"scoped tasks: 4", "overdue: 0", "due today: 2", "upcoming within 7 days: 4", "no due date: 0"} {
		if !strings.Contains(outputs[0], want) {
			t.Fatalf("missing %q in:\n%s", want, outputs[0])
		}
	}
	if !strings.Contains(outputs[0], "- Task task-3:") || !strings.Contains(outputs[0], "state: upcoming") {
		t.Fatalf("UTC offset timestamp not classified by UTC date:\n%s", outputs[0])
	}
}

func TestDueToolOutputBounds(t *testing.T) {
	ascii := strings.Repeat("a", 90001)
	clippedASCII := clipOutput(ascii, maxDueOutputRunes, maxDueOutputBytes)
	if len([]rune(clippedASCII)) > maxDueOutputRunes || len(clippedASCII) > maxDueOutputBytes || !strings.HasSuffix(clippedASCII, "…") || len(clippedASCII) == 0 {
		t.Fatalf("ASCII clip wrong: runes=%d bytes=%d suffix=%q", len([]rune(clippedASCII)), len(clippedASCII), clippedASCII[len(clippedASCII)-3:])
	}
	cjk := strings.Repeat("字", 40000)
	clippedCJK := clipOutput(cjk, maxDueOutputRunes, maxDueOutputBytes)
	if len([]rune(clippedCJK)) > maxDueOutputRunes || len(clippedCJK) > maxDueOutputBytes || !strings.HasSuffix(clippedCJK, "…") || len(clippedCJK) == 0 {
		t.Fatalf("CJK clip wrong: runes=%d bytes=%d", len([]rune(clippedCJK)), len(clippedCJK))
	}
	tasks := make([]task, 50)
	for i := range tasks {
		tasks[i] = task{
			GID:      fmt.Sprintf("task-%d", i+1),
			Name:     strings.Repeat("字", 600),
			Notes:    strings.Repeat("文", 600),
			Projects: []resource{{GID: "project-1", Name: strings.Repeat("项", 300)}},
			DueOn:    "2026-12-28",
		}
	}
	f := newDueServer(t, map[string][]task{"": tasks}, nil)
	out, err := f.app(dueTestNow()).callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","pages":1,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(out)) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
		t.Fatalf("tool output bounds exceeded: runes=%d bytes=%d", len([]rune(out)), len(out))
	}
	if out == "" || !strings.Contains(out, "- Task task-1:") || !strings.Contains(out, "(output cap reached)") {
		t.Fatalf("tool output was not capped with a clear notice: prefix=%q suffix=%q", clipText(out, 80), out[max(0, len(out)-40):])
	}
	emitted := strings.Count(out, "\n- Task ")
	if emitted == 0 || emitted >= 50 {
		t.Fatalf("emitted = %d, want 0 < emitted < 50", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("matched: 50 | showing: %d\n", emitted)) {
		t.Fatalf("header showing does not match emitted %d:\n%s", emitted, out[:min(len(out), 400)])
	}
	if got := strings.Count(out, "  Due: "); got != emitted {
		t.Fatalf("Due lines = %d, want %d complete task blocks", got, emitted)
	}
	if !strings.HasSuffix(out, "(output cap reached).\n") {
		t.Fatalf("capped output tail = %q", out[max(0, len(out)-60):])
	}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if strings.HasPrefix(line, "  Due: ") && !strings.Contains(line, " | state: ") {
			t.Fatalf("partial task block emitted: %q", line)
		}
	}
}

func TestDueToolOutputCapKeepsWholeTasksAndAccurateHeader(t *testing.T) {
	tasks := make([]task, 50)
	for i := range tasks {
		tasks[i] = task{
			GID:      fmt.Sprintf("task-%d", i+1),
			Name:     fmt.Sprintf("Task %d ", i+1) + strings.Repeat("名", 600),
			Notes:    strings.Repeat("注", 700),
			Projects: []resource{{GID: "project-1", Name: strings.Repeat("项", 300)}},
			DueOn:    "2026-12-28",
		}
	}
	f := newDueServer(t, map[string][]task{"": tasks}, nil)
	a := f.app(dueTestNow())
	out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","pages":1,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(out)) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
		t.Fatalf("capped output bounds exceeded: runes=%d bytes=%d", len([]rune(out)), len(out))
	}
	emitted := strings.Count(out, "\n- Task ")
	if emitted == 0 || emitted >= 50 {
		t.Fatalf("emitted = %d, want 0 < emitted < 50", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("matched: 50 | showing: %d\n", emitted)) {
		t.Fatalf("header showing wrong for emitted %d", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("Showing first %d of 50 matched tasks; (output cap reached).\n", emitted)) {
		t.Fatalf("cap notice wrong:\n%s", out[max(0, len(out)-200):])
	}
	if strings.Contains(out, "raise limit") || strings.Contains(out, "narrow project_gid") {
		t.Fatal("capped output suggested raising limit or narrowing")
	}
	if strings.Count(out, "  Due: ") != emitted || strings.Count(out, "  Notes: ") != emitted {
		t.Fatalf("task blocks incomplete: due=%d notes=%d emitted=%d", strings.Count(out, "  Due: "), strings.Count(out, "  Notes: "), emitted)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	blocks := 0
	for i, line := range lines {
		if strings.HasPrefix(line, "- Task ") {
			blocks++
			if i+2 >= len(lines) || !strings.HasPrefix(lines[i+1], "  Due: ") || !strings.HasPrefix(lines[i+2], "  Notes: ") {
				t.Fatalf("block %d incomplete at line %d: %q", blocks, i, lines[max(0, i-1):min(len(lines), i+3)])
			}
		}
	}
	if blocks != emitted {
		t.Fatalf("blocks = %d, emitted = %d", blocks, emitted)
	}
	// Small outputs are not capped and keep the limit hint.
	small := make([]task, 3)
	for i := range small {
		small[i] = task{GID: fmt.Sprintf("task-%d", i+1), Name: fmt.Sprintf("Small %d", i+1), DueOn: "2026-12-28"}
	}
	sf := newDueServer(t, map[string][]task{"": small}, nil)
	smallOut, err := sf.app(dueTestNow()).callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","pages":1,"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(smallOut, "matched: 3 | showing: 2\n") || !strings.Contains(smallOut, "Showing first 2 of 3 matched tasks; raise limit to see more.") || strings.Contains(smallOut, "output cap reached") {
		t.Fatalf("small output notice wrong:\n%s", smallOut)
	}
}

func TestDueToolReportRedactsFieldsWithoutSecondPass(t *testing.T) {
	clearProxyEnv(t)
	token := testToken
	tasks := []task{{
		GID:      token,
		Name:     "Title " + token + " Authorization: Bearer dXNlcjpwYXNz",
		Notes:    "Notes https://user:secretpass@asana.example/x\nSecond " + token,
		DueOn:    "2026-12-31",
		Projects: []resource{{GID: token, Name: "Project " + token}},
	}}
	f := newDueServer(t, map[string][]task{"": tasks}, nil)
	out, err := f.app(dueTestNow()).callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"`+token+`","project_gid":"`+token+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{token, "dXNlcjpwYXNz", "secretpass", "user:secretpass"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("due report leaked %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "workspace: [REDACTED]") || !strings.Contains(out, "project: [REDACTED]") {
		t.Fatalf("header did not redact workspace/project GIDs:\n%s", out)
	}
	if !strings.Contains(out, "- Task [REDACTED]:") || !strings.Contains(out, "projects: Project [REDACTED] ([REDACTED])") {
		t.Fatalf("task/project GIDs not redacted:\n%s", out)
	}
	if !strings.Contains(out, "Authorization: [REDACTED]") || !strings.Contains(out, "https://[REDACTED]@asana.example/x") {
		t.Fatalf("field redaction missing:\n%s", out)
	}
	if strings.Contains(out, "[REDACTED] [REDACTED]") {
		t.Fatalf("double redaction artifact:\n%s", out)
	}

	// A short numeric token must not rewrite report counters or the header in a second pass.
	single := []task{{GID: "task", Name: "Alpha", DueOn: "2026-12-31", Projects: []resource{{GID: "proj", Name: "Reading"}}}}
	sf := newDueServer(t, map[string][]task{"": single}, nil)
	shortClient := &client{base: sf.srv.URL, token: "1", http: newClient(sf.srv.URL, "1").http}
	sf.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer 1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page[task]{Data: single})
	})
	sa := &app{client: shortClient, receipts: newWriteStore(""), now: func() time.Time { return dueTestNow() }}
	shortOut, err := sa.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tasks scanned: 1", "scoped tasks: 1", "matched: 1 | showing: 1\n", "- Task task: Alpha"} {
		if !strings.Contains(shortOut, want) {
			t.Fatalf("short token rewrote report counters, missing %q:\n%s", want, shortOut)
		}
	}
}

func TestDueToolTransportErrorPreservesContextChain(t *testing.T) {
	cl := newClient("https://app.asana.com/api/1.0", testToken)
	cl.http = &http.Client{Transport: failingTransport{err: context.DeadlineExceeded}}
	a := &app{client: cl, receipts: newWriteStore("")}
	_, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1"}`))
	if !errors.Is(err, errUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline error chain = %v", err)
	}
	cl = newClient("https://app.asana.com/api/1.0", testToken)
	cl.http = &http.Client{Transport: failingTransport{err: context.Canceled}}
	a = &app{client: cl, receipts: newWriteStore("")}
	_, err = a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1"}`))
	if !errors.Is(err, errUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error chain = %v", err)
	}
}

func TestDueToolConcurrentReadsDeterministic(t *testing.T) {
	pages, next := dueFixturePages()
	f := newDueServer(t, pages, next)
	a := f.app(dueTestNow())
	const workers = 16
	const iterations = 4
	results := make([][]string, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for range iterations {
				out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","bucket":"all","pages":2,"limit":20}`))
				if err != nil {
					errs <- err
					return
				}
				results[w] = append(results[w], out)
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	wantHeader := "Asana due | bucket: all | workspace: workspace-1 | project: all | tasks scanned: 7 | pages scanned: 2 | has more pages: yes | scoped tasks: 7 | overdue: 1 | due today: 3 | upcoming within 7 days: 4 | no due date: 1 | matched: 7 | showing: 7\n"
	for w := range workers {
		if len(results[w]) != iterations {
			t.Fatalf("worker %d returned %d results", w, len(results[w]))
		}
		for i := range results[w] {
			if !strings.HasPrefix(results[w][i], wantHeader) || !strings.Contains(results[w][i], "- Task task-3:") {
				t.Fatalf("worker %d iteration %d output wrong:\n%s", w, i, results[w][i])
			}
			if results[w][i] != results[0][i] {
				t.Fatalf("concurrent output differs for worker %d iteration %d", w, i)
			}
		}
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("concurrent query violations: %v", v)
	}
}

func TestDueToolProjectFilterIsolatesCounts(t *testing.T) {
	now := dueTestNow()
	p1 := []resource{dueProject("project-1", "P1")}
	p2 := []resource{dueProject("project-2", "P2")}
	both := []resource{dueProject("project-1", "P1"), dueProject("project-2", "P2")}
	pages := map[string][]task{"": {
		{GID: "task-1", Name: "P1 overdue", Projects: p1, DueOn: "2026-12-28"},
		{GID: "task-2", Name: "P1 today", Projects: p1, DueOn: "2026-12-29"},
		{GID: "task-3", Name: "P1 upcoming", Projects: p1, DueOn: "2026-12-31"},
		{GID: "task-4", Name: "P1 undated", Projects: p1},
		{GID: "task-9", Name: "P1 far", Projects: p1, DueOn: "2027-06-01"},
		{GID: "task-5", Name: "P2 overdue", Projects: p2, DueOn: "2026-12-27"},
		{GID: "task-6", Name: "P2 today", Projects: p2, DueOn: "2026-12-29"},
		{GID: "task-7", Name: "P2 undated", Projects: p2},
		{GID: "task-8", Name: "P2 far", Projects: p2, DueOn: "2027-06-01"},
		{GID: "task-10", Name: "P2 upcoming", Projects: p2, DueOn: "2026-12-30"},
		{GID: "task-11", Name: "Both today", Projects: both, DueOn: "2026-12-29"},
	}}
	f := newDueServer(t, pages, nil)
	a := f.app(now)
	out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","project_gid":"project-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"project: project-1", "tasks scanned: 11", "scoped tasks: 6", "overdue: 1", "due today: 2",
		"upcoming within 7 days: 3", "no due date: 1", "matched: 6 | showing: 6",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("project 1 isolation missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "P2 overdue") || strings.Contains(out, "P2 today") || strings.Contains(out, "P2 undated") || strings.Contains(out, "P2 far") || strings.Contains(out, "P2 upcoming") || strings.Count(out, "\n- Task ") != 6 {
		t.Fatalf("project 1 output leaked other project tasks:\n%s", out)
	}
	out, err = a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","project_gid":"project-2"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"project: project-2", "tasks scanned: 11", "scoped tasks: 6", "overdue: 1", "due today: 2",
		"upcoming within 7 days: 3", "no due date: 1", "matched: 6 | showing: 6",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("project 2 isolation missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "P1 overdue") || strings.Contains(out, "P1 today") || strings.Contains(out, "P1 undated") || strings.Contains(out, "P1 far") || strings.Contains(out, "P1 upcoming") || strings.Count(out, "\n- Task ") != 6 {
		t.Fatalf("project 2 output leaked other project tasks:\n%s", out)
	}
	scopedOut, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","project_gid":"project-1","bucket":"overdue"}`))
	if err != nil || !strings.Contains(scopedOut, "matched: 1 | showing: 1") || !strings.Contains(scopedOut, "- Task task-1:") || strings.Contains(scopedOut, "task-5") {
		t.Fatalf("scoped overdue bucket wrong: %v\n%s", err, scopedOut)
	}
}

func TestDueToolLimitNoticeAtMaximum(t *testing.T) {
	tasks := make([]task, 55)
	for i := range tasks {
		tasks[i] = task{GID: fmt.Sprintf("task-%d", i+1), Name: fmt.Sprintf("Task %d", i+1), Projects: []resource{dueProject("project-1", "P1")}, DueOn: "2026-12-28"}
	}
	f := newDueServer(t, map[string][]task{"": tasks[:50], "off-2": tasks[50:]}, map[string]string{"": "off-2"})
	a := f.app(dueTestNow())
	out, err := a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","pages":2,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 55 | showing: 50") || !strings.Contains(out, "narrow project_gid or bucket to see more.") || strings.Contains(out, "raise limit") {
		t.Fatalf("limit 50 notice wrong:\n%s", out)
	}
	out, err = a.callTool(t.Context(), "asana_due", json.RawMessage(`{"workspace_gid":"workspace-1","pages":2,"limit":20}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 55 | showing: 20") || !strings.Contains(out, "raise limit to see more.") || strings.Contains(out, "narrow project_gid") {
		t.Fatalf("limit 20 notice wrong:\n%s", out)
	}
}
