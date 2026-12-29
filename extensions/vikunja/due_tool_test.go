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

type dueServer struct {
	mu         sync.Mutex
	paths      []string
	violations []string
	pages      map[int][]task
	pageCount  int
	total      int
	projects   []project
	srv        *httptest.Server
}

func newDueServer(t *testing.T, pages map[int][]task, pageCount int) *dueServer {
	t.Helper()
	f := &dueServer{pages: pages, pageCount: pageCount}
	for _, items := range pages {
		f.total += len(items)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/user":
			_ = json.NewEncoder(w).Encode(user{ID: 1, Username: "reader"})
		case r.URL.Path == "/api/v1/tasks":
			q := r.URL.Query()
			page, err := strconv.Atoi(q.Get("page"))
			var problems []string
			if _, has := q["s"]; has {
				problems = append(problems, "unexpected s parameter")
			}
			if q.Get("filter") != "done = false && assignees = 'reader'" {
				problems = append(problems, "filter="+q.Get("filter"))
			}
			if q.Get("sort_by") != "due_date" || q.Get("order_by") != "asc" {
				problems = append(problems, "sort="+q.Get("sort_by")+"/"+q.Get("order_by"))
			}
			if q.Get("per_page") != "50" {
				problems = append(problems, "per_page="+q.Get("per_page"))
			}
			if err != nil || page < 1 {
				problems = append(problems, "page="+q.Get("page"))
			}
			if len(q) != 5 {
				problems = append(problems, fmt.Sprintf("query keys=%v", q))
			}
			if len(problems) > 0 {
				f.mu.Lock()
				f.violations = append(f.violations, problems...)
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("X-Pagination-Total", strconv.Itoa(f.total))
			w.Header().Set("X-Pagination-Total-Pages", strconv.Itoa(f.pageCount))
			items := f.pages[page]
			if items == nil {
				items = []task{}
			}
			_ = json.NewEncoder(w).Encode(items)
		case r.URL.Path == "/api/v1/projects":
			_ = json.NewEncoder(w).Encode(f.projects)
		case strings.HasPrefix(r.URL.Path, "/api/v1/tasks/"):
			q := r.URL.Query()
			if r.Method != http.MethodGet || len(q) != 1 || q.Get("expand") != "comments" {
				f.mu.Lock()
				f.violations = append(f.violations, "invalid detail request "+r.Method+" "+r.URL.RawQuery)
				f.mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/"), 10, 64)
			for _, items := range f.pages {
				for _, item := range items {
					if item.ID == id {
						_ = json.NewEncoder(w).Encode(item)
						return
					}
				}
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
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

func dueFixturePages() map[int][]task {
	return map[int][]task{
		1: {
			{ID: 5, Title: "Today later", ProjectID: 7, DueDate: "2026-12-29T18:00:00Z"},
			{ID: 3, Title: "Overdue yesterday", ProjectID: 7, DueDate: "2026-12-28T09:00:00Z"},
			{ID: 9, Title: "Today earlier", ProjectID: 8, DueDate: "2026-12-29T08:00:00Z"},
			{ID: 1, Title: "Upcoming soon", ProjectID: 7, DueDate: "2026-12-31T00:00:00Z"},
			{ID: 7, Title: "Later beyond window", ProjectID: 7, DueDate: "2027-01-10T00:00:00Z"},
			{ID: 4, Title: "Undated zero", ProjectID: 7, DueDate: "0001-01-01T00:00:00Z"},
			{ID: 2, Title: "Done task", ProjectID: 8, DueDate: "2026-12-28T00:00:00Z", Done: true},
			{ID: 0, Title: "Invalid ID", ProjectID: 7, DueDate: "2026-12-28T00:00:00Z"},
		},
		2: {
			{ID: 6, Title: "Due at now", ProjectID: 7, DueDate: "2026-12-29T12:00:00Z"},
			{ID: 4, Title: "Duplicate undated", ProjectID: 7, DueDate: "0001-01-01T00:00:00Z"},
			{ID: 3, Title: "Duplicate overdue", ProjectID: 7, DueDate: "2026-12-28T09:00:00Z"},
		},
		3: {
			{ID: 10, Title: "Third page task", ProjectID: 7, DueDate: "2026-12-30T00:00:00Z"},
		},
	}
}

func TestDueToolSummarizesBucketsAndSortsDeterministically(t *testing.T) {
	f := newDueServer(t, dueFixturePages(), 3)
	a := f.app(dueTestNow())
	out, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"pages":2,"limit":20}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"bucket: all", "project: all", "pages scanned: 2", "has more pages: yes",
		"open tasks: 7", "overdue: 2", "due today: 3", "upcoming within 7 days: 3",
		"no due date: 1", "matched: 7", "showing: 7", "due: none",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "0001-01-01") {
		t.Fatalf("zero due date leaked:\n%s", out)
	}
	order := []string{"- Task #3:", "- Task #9:", "- Task #6:", "- Task #5:", "- Task #1:", "- Task #7:", "- Task #4:"}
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
	if !strings.Contains(paths, "/api/v1/user") || !strings.Contains(paths, "page=1") || !strings.Contains(paths, "page=2") || strings.Contains(paths, "page=3") {
		t.Fatalf("unexpected paths:\n%s", paths)
	}

	bucketCases := []struct {
		args    string
		matched int
		shown   int
		ids     []string
		notice  string
	}{
		{`{"bucket":"overdue","pages":2}`, 2, 2, []string{"#3", "#9"}, ""},
		{`{"bucket":"today","pages":2}`, 3, 3, []string{"#9", "#6", "#5"}, ""},
		{`{"bucket":"upcoming","days":1,"pages":2}`, 2, 2, []string{"#6", "#5"}, ""},
		{`{"bucket":"upcoming","days":7,"pages":2}`, 3, 3, []string{"#6", "#5", "#1"}, ""},
		{`{"bucket":"upcoming","days":30,"pages":2}`, 4, 4, []string{"#6", "#5", "#1", "#7"}, ""},
		{`{"bucket":"all","project_id":8,"pages":2}`, 1, 1, []string{"#9"}, ""},
		{`{"bucket":"all","project_id":999,"pages":2}`, 0, 0, nil, `No tasks match bucket "all" in the scanned pages.`},
		{`{"bucket":"all","limit":1,"pages":2}`, 7, 1, []string{"#3"}, "Showing first 1 of 7 matched tasks; raise limit to see more."},
	}
	for _, tc := range bucketCases {
		out, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		wantCounts := fmt.Sprintf("matched: %d | showing: %d\n", tc.matched, tc.shown)
		if !strings.Contains(out, wantCounts) {
			t.Fatalf("%s missing %q:\n%s", tc.args, wantCounts, out)
		}
		if got := strings.Count(out, "\n- Task #"); got != len(tc.ids) {
			t.Fatalf("%s listed %d tasks, want %d:\n%s", tc.args, got, len(tc.ids), out)
		}
		pos := -1
		for _, id := range tc.ids {
			idx := strings.Index(out, "- Task "+id)
			if idx <= pos {
				t.Fatalf("%s order wrong for %s:\n%s", tc.args, id, out)
			}
			pos = idx
		}
		if tc.notice != "" && !strings.Contains(out, tc.notice) {
			t.Fatalf("%s missing notice %q:\n%s", tc.args, tc.notice, out)
		}
	}
	defaultOut, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{}`))
	wantDefaultHeader := "Vikunja due | bucket: all | project: all | tasks scanned: 7 | pages scanned: 2 | has more pages: yes | open tasks: 7 | overdue: 2 | due today: 3 | upcoming within 7 days: 3 | no due date: 1 | matched: 7 | showing: 7\n"
	if err != nil || !strings.HasPrefix(defaultOut, wantDefaultHeader) {
		t.Fatalf("default header wrong: %v\n%s", err, defaultOut)
	}
	if out, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"bucket":"all","project_id":8}`)); err != nil || !strings.Contains(out, "tasks scanned: 7") || !strings.Contains(out, "open tasks: 1") || !strings.Contains(out, "project: 8") || !strings.Contains(out, "overdue: 1") || !strings.Contains(out, "due today: 1") || !strings.Contains(out, "upcoming within 7 days: 0") || !strings.Contains(out, "no due date: 0") || !strings.Contains(out, "matched: 1 | showing: 1") || strings.Count(out, "\n- Task #") != 1 || !strings.Contains(out, "- Task #9:") {
		t.Fatalf("project filter counts wrong: %v\n%s", err, out)
	}
	if out, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"pages":1}`)); err != nil || !strings.Contains(out, "pages scanned: 1") || !strings.Contains(out, "has more pages: yes") || !strings.Contains(out, "open tasks: 6") || strings.Count(out, "\n- Task #") != 6 {
		t.Fatalf("page bound wrong: %v\n%s", err, out)
	}
	if out, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"pages":5}`)); err != nil || !strings.Contains(out, "pages scanned: 3") || !strings.Contains(out, "has more pages: no") || !strings.Contains(out, "open tasks: 8") || strings.Count(out, "\n- Task #") != 8 {
		t.Fatalf("full scan wrong: %v\n%s", err, out)
	}
	if v := f.takeViolations(); len(v) > 0 {
		t.Fatalf("query violations after bucket calls: %v", v)
	}
}

func TestDueToolRejectsInvalidArguments(t *testing.T) {
	f := newDueServer(t, map[int][]task{}, 1)
	a := f.app(dueTestNow())
	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"unknown field", []byte(`{"bucket":"all","extra":1}`), "unknown field"},
		{"unknown case field", []byte(`{"BUCKET":"all"}`), "invalid JSON"},
		{"duplicate key", []byte(`{"bucket":"all","bucket":"overdue"}`), "invalid JSON"},
		{"case-folded duplicate", []byte(`{"bucket":"all","BUCKET":"overdue"}`), "invalid JSON"},
		{"escaped duplicate key", []byte(`{"bucket":"all","\u0062ucket":"overdue"}`), "invalid JSON"},
		{"bucket wrong type number", []byte(`{"bucket":5}`), "must be a string"},
		{"bucket wrong type bool", []byte(`{"bucket":true}`), "must be a string"},
		{"bucket wrong type object", []byte(`{"bucket":{}}`), "must be a string"},
		{"bucket wrong type array", []byte(`{"bucket":[]}`), "must be a string"},
		{"bucket null", []byte(`{"bucket":null}`), "must be a string"},
		{"bucket empty string", []byte(`{"bucket":""}`), "bucket must be"},
		{"bucket invalid value", []byte(`{"bucket":"later"}`), "bucket must be"},
		{"bucket wrong case", []byte(`{"bucket":"All"}`), "bucket must be"},
		{"bucket spaces", []byte(`{"bucket":"   "}`), "bucket must be"},
		{"project wrong type", []byte(`{"project_id":"7"}`), "must be an integer"},
		{"project bool", []byte(`{"project_id":true}`), "must be an integer"},
		{"project float", []byte(`{"project_id":1.5}`), "must be an integer"},
		{"project float integer", []byte(`{"project_id":1.0}`), "must be an integer"},
		{"project exponent", []byte(`{"project_id":1e1}`), "must be an integer"},
		{"project null", []byte(`{"project_id":null}`), "must be an integer"},
		{"project zero", []byte(`{"project_id":0}`), "project_id must be"},
		{"project negative", []byte(`{"project_id":-1}`), "project_id must be"},
		{"project overflow", []byte(`{"project_id":99999999999999999999}`), "must be an integer"},
		{"days wrong type", []byte(`{"days":"7"}`), "must be an integer"},
		{"days bool", []byte(`{"days":true}`), "must be an integer"},
		{"days fractional", []byte(`{"days":1.5}`), "must be an integer"},
		{"days float integer", []byte(`{"days":1.0}`), "must be an integer"},
		{"days exponent", []byte(`{"days":1e1}`), "must be an integer"},
		{"days null", []byte(`{"days":null}`), "must be an integer"},
		{"days zero", []byte(`{"days":0}`), "days must be"},
		{"days too high", []byte(`{"days":31}`), "days must be"},
		{"days negative", []byte(`{"days":-1}`), "days must be"},
		{"days overflow", []byte(`{"days":99999999999999999999}`), "must be an integer"},
		{"pages wrong type", []byte(`{"pages":"2"}`), "must be an integer"},
		{"pages bool", []byte(`{"pages":true}`), "must be an integer"},
		{"pages fractional", []byte(`{"pages":1.5}`), "must be an integer"},
		{"pages float integer", []byte(`{"pages":1.0}`), "must be an integer"},
		{"pages exponent", []byte(`{"pages":1e1}`), "must be an integer"},
		{"pages null", []byte(`{"pages":null}`), "must be an integer"},
		{"pages zero", []byte(`{"pages":0}`), "pages must be"},
		{"pages too high", []byte(`{"pages":6}`), "pages must be"},
		{"pages negative", []byte(`{"pages":-1}`), "pages must be"},
		{"pages overflow", []byte(`{"pages":99999999999999999999}`), "must be an integer"},
		{"limit wrong type", []byte(`{"limit":"5"}`), "must be an integer"},
		{"limit bool", []byte(`{"limit":false}`), "must be an integer"},
		{"limit fractional", []byte(`{"limit":2.5}`), "must be an integer"},
		{"limit float integer", []byte(`{"limit":2.0}`), "must be an integer"},
		{"limit exponent", []byte(`{"limit":2e1}`), "must be an integer"},
		{"limit null", []byte(`{"limit":null}`), "must be an integer"},
		{"limit zero", []byte(`{"limit":0}`), "limit must be"},
		{"limit too high", []byte(`{"limit":51}`), "limit must be"},
		{"limit negative", []byte(`{"limit":-1}`), "limit must be"},
		{"limit overflow", []byte(`{"limit":99999999999999999999}`), "must be an integer"},
		{"trailing token", []byte(`{"bucket":"all"} {}`), "invalid JSON"},
		{"array root", []byte(`[]`), "invalid JSON"},
		{"string root", []byte(`"all"`), "invalid JSON"},
		{"number root", []byte(`123`), "invalid JSON"},
		{"bool root", []byte(`true`), "invalid JSON"},
		{"deep nesting", []byte(strings.Repeat(`{"a":`, 70) + `{}` + strings.Repeat(`}`, 70)), "invalid JSON"},
		{"oversized payload", []byte(`{"bucket":"` + strings.Repeat("x", maxArgsBytes+10) + `"}`), "invalid JSON"},
		{"invalid UTF-8", []byte{'{', '"', 'b', 'u', 'c', 'k', 'e', 't', '"', ':', '"', 0xff, '"', '}'}, "invalid JSON"},
		{"lone high surrogate", []byte(`{"bucket":"\ud800"}`), "lone surrogates"},
		{"lone low surrogate", []byte(`{"bucket":"\udc00"}`), "lone surrogates"},
		{"lone high then text", []byte(`{"bucket":"\ud800x"}`), "lone surrogates"},
		{"text then lone low", []byte(`{"bucket":"x\udc00"}`), "lone surrogates"},
		{"lone surrogate in key", []byte(`{"\ud800":1}`), "lone surrogates"},
		{"escaped control in bucket", []byte(`{"bucket":"\u0007\u202e"}`), "bucket must be"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := a.callTool(t.Context(), "vikunja_due", tc.raw)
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
		`null`,
		`{}`,
		`{"bucket":"all"}`,
		`{"bucket":"overdue"}`,
		`{"bucket":"today"}`,
		`{"bucket":"upcoming"}`,
		`{"project_id":1}`,
		`{"project_id":9223372036854775807}`,
		`{"days":1,"pages":1,"limit":1}`,
		`{"days":30,"pages":5,"limit":50}`,
	} {
		if _, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(raw)); err != nil {
			t.Fatalf("rejected valid arguments %s: %v", raw, err)
		}
	}
	defaultOut, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{}`))
	if err != nil || !strings.HasPrefix(defaultOut, "Vikunja due | bucket: all | project: all | tasks scanned: 0 | pages scanned: 1 | has more pages: no | open tasks: 0 | overdue: 0 | due today: 0 | upcoming within 7 days: 0 | no due date: 0 | matched: 0 | showing: 0\n") {
		t.Fatalf("default args header = %v\n%s", err, defaultOut)
	}
}

func TestDueToolValidationBeforeConfigurationAndUnknownTool(t *testing.T) {
	a := newApp()
	if _, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"pages":99}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("invalid arguments on unconfigured app = %v", err)
	}
	if _, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"unknown":true}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unknown field on unconfigured app = %v", err)
	}
	if _, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("valid call on unconfigured app = %v", err)
	}
	f := newDueServer(t, map[int][]task{}, 1)
	configured := f.app(dueTestNow())
	for _, raw := range []string{`{}`, `{"pages":99}`} {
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
	tools := raw.(map[string]any)["tools"].([]tool)
	index := -1
	for i, item := range tools {
		if item.Name == "vikunja_due" {
			index = i
		}
	}
	if index < 0 {
		t.Fatal("vikunja_due missing from read tools")
	}
	schema := tools[index].InputSchema
	fields := schema["properties"].(map[string]any)
	if schema["additionalProperties"] != false || len(fields) != 5 {
		t.Fatalf("unexpected schema: %+v", schema)
	}
	bucket := fields["bucket"].(map[string]any)
	if bucket["type"] != "string" || bucket["default"] != "all" {
		t.Fatalf("bucket schema = %+v", bucket)
	}
	enum := bucket["enum"].([]string)
	if strings.Join(enum, ",") != "all,overdue,today,upcoming" {
		t.Fatalf("bucket enum = %v", enum)
	}
	project := fields["project_id"].(map[string]any)
	if project["type"] != "integer" || project["minimum"] != 1 {
		t.Fatalf("project schema = %+v", project)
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
		if item.Name == "vikunja_due" {
			t.Fatal("vikunja_due must not be a write action")
		}
	}
	envelope, _ := json.Marshal(map[string]any{"name": "vikunja_due", "args": map[string]any{"bucket": "all"}})
	connectorOut, err := configured.connector(t.Context(), "tools.call", envelope)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := connectorOut.(map[string]any)["text"].(string)
	if !strings.HasPrefix(text, "Vikunja due | bucket: all |") {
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
	splitNewline := token[:6] + "\n" + token[6:]
	pages := map[int][]task{1: {{
		ID:          21,
		Identifier:  "READ-" + splitBidi,
		Title:       "Title " + splitZero,
		Description: "Desc " + splitControl + " https://user:secretpass@vikunja.example/x http://proxyuser:proxy\u200bpass@proxy.example:8080\nLine " + splitNewline,
		ProjectID:   7,
		DueDate:     "2026-12-28T00:00:00Z",
		Comments: []comment{
			{ID: 1, Comment: "Comment " + splitZero, Author: user{Name: "Author " + splitBidi}},
			{ID: 2, Comment: "Second comment", Author: user{Name: "   \u200b", Username: "alice"}},
		},
	}}}
	f := newDueServer(t, pages, 1)
	f.projects = []project{{ID: 7, Title: "Project " + splitZero, Identifier: "PRJ-" + splitBidi}}
	out, err := f.app(dueTestNow()).callTool(t.Context(), "vikunja_due", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Title [REDACTED]", "READ-[REDACTED]", "Description: Desc [REDACTED]", "https://[REDACTED]@vikunja.example/x", "http://[REDACTED]@proxy.example:8080", "Line [REDACTED]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing positive redaction %q:\n%s", want, out)
		}
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitNewline, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("output leaked %q:\n%s", leaked, out)
		}
	}
	taskToolsOut, err := f.app(dueTestNow()).callTool(t.Context(), "vikunja_tasks", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Title [REDACTED]", "READ-[REDACTED]", "Description: Desc [REDACTED]"} {
		if !strings.Contains(taskToolsOut, want) {
			t.Fatalf("vikunja_tasks missing %q:\n%s", want, taskToolsOut)
		}
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitNewline, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
		if strings.Contains(taskToolsOut, leaked) {
			t.Fatalf("vikunja_tasks leaked %q:\n%s", leaked, taskToolsOut)
		}
	}
	taskOut, err := f.app(dueTestNow()).callTool(t.Context(), "vikunja_task", json.RawMessage(`{"task_id":21}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Title [REDACTED]", "READ-[REDACTED]", "Comment from Author [REDACTED]:", "Comment [REDACTED]", "Comment from alice:"} {
		if !strings.Contains(taskOut, want) {
			t.Fatalf("vikunja_task missing %q:\n%s", want, taskOut)
		}
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitNewline, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
		if strings.Contains(taskOut, leaked) {
			t.Fatalf("vikunja_task leaked %q:\n%s", leaked, taskOut)
		}
	}
	projectsOut, err := f.app(dueTestNow()).callTool(t.Context(), "vikunja_projects", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Project [REDACTED]", "PRJ-[REDACTED]"} {
		if !strings.Contains(projectsOut, want) {
			t.Fatalf("vikunja_projects missing %q:\n%s", want, projectsOut)
		}
	}
	for _, leaked := range []string{token, splitZero, splitBidi, splitControl, splitNewline, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e", "\x00"} {
		if strings.Contains(projectsOut, leaked) {
			t.Fatalf("vikunja_projects leaked %q:\n%s", leaked, projectsOut)
		}
	}

	cl := newClient("https://vikunja.example", token)
	cl.http = &http.Client{Transport: failingTransport{err: errors.New("dial http://user:pass@proxy.example failed: Authorization: Bearer " + splitZero + " proxy http://proxyuser:proxy\u200bpass@proxy.example token " + splitNewline)}}
	a := &app{client: cl, receipts: newWriteStore("")}
	_, err = a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{}`))
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("transport error chain = %v", err)
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("transport error missing redaction marker: %s", err)
	}
	for _, leaked := range []string{token, splitZero, splitNewline, "user:pass", "proxyuser", "proxypass", "\u200b"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("transport error leaked %q: %s", leaked, err)
		}
	}

	statusServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("server error " + splitZero))
	}))
	t.Cleanup(statusServer.Close)
	statusApp := &app{client: newClient(statusServer.URL, token), receipts: newWriteStore("")}
	_, err = statusApp.callTool(t.Context(), "vikunja_due", json.RawMessage(`{}`))
	if err == nil || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), splitZero) {
		t.Fatalf("status error leaked or succeeded: %v", err)
	}
	if err.Error() != "Vikunja returned HTTP 500" {
		t.Fatalf("unexpected status error: %q", err.Error())
	}
}

func TestDueToolClockInjectionAndTimeZoneDeterminism(t *testing.T) {
	pages := map[int][]task{1: {
		{ID: 1, Title: "Past today", ProjectID: 7, DueDate: "2026-12-29T22:00:00Z"},
		{ID: 2, Title: "Later today", ProjectID: 7, DueDate: "2026-12-29T23:45:00Z"},
		{ID: 3, Title: "Tomorrow UTC", ProjectID: 7, DueDate: "2026-12-30T00:15:00Z"},
	}}
	f := newDueServer(t, pages, 1)
	instant := time.Date(2026, 12, 29, 23, 30, 0, 0, time.UTC)
	var outputs []string
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("JST", 9*3600), time.FixedZone("PST", -8*3600)} {
		a := &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return instant.In(zone) }}
		out, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"bucket":"all"}`))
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
	for _, want := range []string{"open tasks: 3", "overdue: 1", "due today: 2", "upcoming within 7 days: 2"} {
		if !strings.Contains(outputs[0], want) {
			t.Fatalf("missing %q in:\n%s", want, outputs[0])
		}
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
		tasks[i] = task{ID: int64(i + 1), Title: strings.Repeat("字", 600), Description: strings.Repeat("文", 600), ProjectID: 7, DueDate: "2026-12-28T00:00:00Z"}
	}
	f := newDueServer(t, map[int][]task{1: tasks}, 1)
	out, err := f.app(dueTestNow()).callTool(t.Context(), "vikunja_due", json.RawMessage(`{"pages":1,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(out)) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
		t.Fatalf("tool output bounds exceeded: runes=%d bytes=%d", len([]rune(out)), len(out))
	}
	if out == "" || !strings.Contains(out, "- Task #1:") || !strings.HasSuffix(out, "…") {
		t.Fatalf("tool output was not meaningfully clipped: prefix=%q suffix=%q", clipText(out, 80), out[max(0, len(out)-20):])
	}
}

func TestDueToolTransportErrorPreservesContextChain(t *testing.T) {
	cl := newClient("https://vikunja.example", testToken)
	cl.http = &http.Client{Transport: failingTransport{err: context.DeadlineExceeded}}
	a := &app{client: cl, receipts: newWriteStore("")}
	_, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{}`))
	if !errors.Is(err, errUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline error chain = %v", err)
	}
	cl = newClient("https://vikunja.example", testToken)
	cl.http = &http.Client{Transport: failingTransport{err: context.Canceled}}
	a = &app{client: cl, receipts: newWriteStore("")}
	_, err = a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{}`))
	if !errors.Is(err, errUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error chain = %v", err)
	}
}

func TestDueToolConcurrentReadsDeterministic(t *testing.T) {
	f := newDueServer(t, dueFixturePages(), 3)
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
				out, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"bucket":"all","pages":2,"limit":20}`))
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
	wantHeader := "Vikunja due | bucket: all | project: all | tasks scanned: 7 | pages scanned: 2 | has more pages: yes | open tasks: 7 | overdue: 2 | due today: 3 | upcoming within 7 days: 3 | no due date: 1 | matched: 7 | showing: 7\n"
	for w := range workers {
		if len(results[w]) != iterations {
			t.Fatalf("worker %d returned %d results", w, len(results[w]))
		}
		for i := range results[w] {
			if !strings.HasPrefix(results[w][i], wantHeader) || !strings.Contains(results[w][i], "- Task #3:") {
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
	pages := map[int][]task{1: {
		{ID: 1, Title: "P1 overdue", ProjectID: 1, DueDate: "2026-12-28T09:00:00Z"},
		{ID: 2, Title: "P1 today", ProjectID: 1, DueDate: "2026-12-29T18:00:00Z"},
		{ID: 3, Title: "P1 upcoming", ProjectID: 1, DueDate: "2026-12-31T12:00:00Z"},
		{ID: 4, Title: "P1 undated", ProjectID: 1, DueDate: "0001-01-01T00:00:00Z"},
		{ID: 5, Title: "P2 overdue", ProjectID: 2, DueDate: "2026-12-27T09:00:00Z"},
		{ID: 6, Title: "P2 today", ProjectID: 2, DueDate: "2026-12-29T09:00:00Z"},
		{ID: 7, Title: "P2 undated", ProjectID: 2, DueDate: "0001-01-01T00:00:00Z"},
		{ID: 8, Title: "P2 far", ProjectID: 2, DueDate: "2027-06-01T00:00:00Z"},
	}}
	f := newDueServer(t, pages, 1)
	a := f.app(now)
	out, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"project_id":1}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"project: 1", "tasks scanned: 8", "open tasks: 4", "overdue: 1", "due today: 1",
		"upcoming within 7 days: 2", "no due date: 1", "matched: 4 | showing: 4",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("project 1 isolation missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "P2 ") || strings.Count(out, "\n- Task #") != 4 {
		t.Fatalf("project 1 output leaked other project tasks:\n%s", out)
	}
	out, err = a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"project_id":2}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"project: 2", "tasks scanned: 8", "open tasks: 4", "overdue: 2", "due today: 1",
		"upcoming within 7 days: 0", "no due date: 1", "matched: 4 | showing: 4",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("project 2 isolation missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "P1 ") || strings.Count(out, "\n- Task #") != 4 {
		t.Fatalf("project 2 output leaked other project tasks:\n%s", out)
	}
}

func TestDueToolLimitNoticeAtMaximum(t *testing.T) {
	tasks := make([]task, 55)
	for i := range tasks {
		tasks[i] = task{ID: int64(i + 1), Title: fmt.Sprintf("Task %d", i+1), ProjectID: 1, DueDate: "2026-12-28T09:00:00Z"}
	}
	f := newDueServer(t, map[int][]task{1: tasks[:50], 2: tasks[50:]}, 2)
	a := f.app(dueTestNow())
	out, err := a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"pages":2,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 55 | showing: 50") || !strings.Contains(out, "narrow project_id or bucket to see more.") || strings.Contains(out, "raise limit") {
		t.Fatalf("limit 50 notice wrong:\n%s", out)
	}
	out, err = a.callTool(t.Context(), "vikunja_due", json.RawMessage(`{"pages":2,"limit":20}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 55 | showing: 20") || !strings.Contains(out, "raise limit to see more.") || strings.Contains(out, "narrow project_id") {
		t.Fatalf("limit 20 notice wrong:\n%s", out)
	}
}
