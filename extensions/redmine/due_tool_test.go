package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type dueFailingTransport struct{ err error }

func (f dueFailingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

type dueServer struct {
	mu         sync.Mutex
	paths      []string
	violations []string
	respond    func(offset int) issuePage
	srv        *httptest.Server
}

func newDueServer(t *testing.T, respond func(offset int) issuePage) *dueServer {
	t.Helper()
	f := &dueServer{respond: respond}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Redmine-API-Key") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/projects.json":
			_ = json.NewEncoder(w).Encode(projectPage{Projects: []namedResource{{ID: 7, Name: "Reading"}}, TotalCount: 1, Limit: 100})
			return
		case r.URL.Path == "/projects/7.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"project": namedResource{ID: 7, Name: "Reading"}})
			return
		case strings.HasPrefix(r.URL.Path, "/issues/") && strings.HasSuffix(r.URL.Path, ".json"):
			rawID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/issues/"), ".json")
			id, perr := strconv.ParseInt(rawID, 10, 64)
			if perr != nil || id <= 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"issue": issue{ID: id, Subject: fmt.Sprintf("Issue %d", id), Description: "Detail description", DueDate: "2026-12-28", Project: namedResource{ID: 7, Name: "Reading"}, Status: namedResource{ID: 1, Name: "New"}, Priority: namedResource{ID: 2, Name: "High"}}})
			return
		case r.URL.Path != "/issues.json" || r.Method != http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		var problems []string
		if q.Get("assigned_to_id") != "me" || q.Get("status_id") != "open" || q.Get("limit") != "50" || q.Get("sort") != "updated_on:desc" {
			problems = append(problems, "invalid issues query "+r.URL.RawQuery)
		}
		for key := range q {
			switch key {
			case "assigned_to_id", "status_id", "limit", "offset", "sort":
			default:
				problems = append(problems, "unexpected query key "+key)
			}
		}
		offset, err := strconv.Atoi(q.Get("offset"))
		if err != nil || offset < 0 {
			problems = append(problems, "invalid offset "+q.Get("offset"))
		}
		if len(problems) > 0 {
			f.mu.Lock()
			f.violations = append(f.violations, problems...)
			f.mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		page := f.respond(offset)
		page.Offset = offset
		page.Limit = 50
		_ = json.NewEncoder(w).Encode(page)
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

func duePage(offset, total int, items ...issue) issuePage {
	return issuePage{Issues: items, TotalCount: total, Limit: 50, Offset: offset}
}

func dueFixture() func(int) issuePage {
	pages := map[int]issuePage{
		0: duePage(0, 12,
			issue{ID: 3, Subject: "Overdue yesterday", DueDate: "2026-12-28", Project: namedResource{ID: 7, Name: "Reading"}, Priority: namedResource{ID: 2, Name: "High"}},
			issue{ID: 9, Subject: "Today earlier", DueDate: "2026-12-29T08:00:00.000Z", Project: namedResource{ID: 7, Name: "Reading"}, Priority: namedResource{ID: 2, Name: "Normal"}},
			issue{ID: 1, Subject: "Upcoming soon", DueDate: "2026-12-31", Project: namedResource{ID: 8, Name: "Ops"}, Priority: namedResource{ID: 2, Name: "High"}},
			issue{ID: 7, Subject: "Later beyond window", DueDate: "2027-01-10", Project: namedResource{ID: 8, Name: "Ops"}, Priority: namedResource{ID: 2, Name: "Low"}},
			issue{ID: 4, Subject: "Undated", Project: namedResource{ID: 7, Name: "Reading"}, Priority: namedResource{ID: 2, Name: "Normal"}},
			issue{ID: 2, Subject: "Overdue other", DueDate: "2026-12-28", Project: namedResource{ID: 7, Name: "Reading"}, Priority: namedResource{ID: 2, Name: "High"}},
			issue{ID: 0, Subject: "Invalid ID", DueDate: "2026-12-28"},
		),
		7: duePage(7, 12,
			issue{ID: 6, Subject: "Due at now", DueDate: "2026-12-29T12:00:00Z", Project: namedResource{ID: 8, Name: "Ops"}, Priority: namedResource{ID: 2, Name: "Normal"}},
			issue{ID: 4, Subject: "Duplicate undated", Project: namedResource{ID: 7, Name: "Reading"}},
			issue{ID: 3, Subject: "Duplicate overdue", DueDate: "2026-12-28", Project: namedResource{ID: 7, Name: "Reading"}},
			issue{ID: 10, Subject: "Third page", DueDate: "2026-12-30", Project: namedResource{ID: 8, Name: "Ops"}, Priority: namedResource{ID: 2, Name: "High"}},
			issue{ID: 12, Subject: "Invalid deadline", DueDate: "not-a-date", Project: namedResource{ID: 7, Name: "Reading"}},
			issue{ID: 13, Subject: "Offset to UTC tomorrow", DueDate: "2026-12-29T23:59:59-02:00", Project: namedResource{ID: 8, Name: "Ops"}, Priority: namedResource{ID: 2, Name: "High"}},
		),
	}
	return func(offset int) issuePage {
		if p, ok := pages[offset]; ok {
			return p
		}
		return issuePage{TotalCount: 12, Limit: 50, Offset: offset}
	}
}

func issueIDsInOrder(out string) []string {
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "- Issue #") {
			rest := strings.TrimPrefix(line, "- Issue #")
			id, _, _ := strings.Cut(rest, ":")
			ids = append(ids, id)
		}
	}
	return ids
}

func TestDueToolSummarizesBucketsAndSortsDeterministically(t *testing.T) {
	f := newDueServer(t, dueFixture())
	a := f.app(dueTestNow())
	out, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if violations := f.takeViolations(); len(violations) > 0 {
		t.Fatalf("query violations: %v", violations)
	}
	for _, want := range []string{
		"Redmine due | bucket: all | project: all | priority: all",
		"issues scanned: 10 | pages scanned: 2 | has more pages: no",
		"scoped issues: 10 | overdue: 2 | due today: 2 | upcoming within 7 days: 5 | no due date: 2 | matched: 10 | showing: 10\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("header missing %q:\n%s", want, out)
		}
	}
	wantOrder := []string{"2", "3", "6", "9", "10", "13", "1", "7", "4", "12"}
	if got := issueIDsInOrder(out); strings.Join(got, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("issue order = %v, want %v", got, wantOrder)
	}
	if !strings.Contains(out, "- Issue #3: Overdue yesterday\n  Project: Reading | tracker: unknown | status: unknown | priority: High | due: 2026-12-28 | state: overdue\n") {
		t.Fatalf("issue block missing:\n%s", out)
	}
	if strings.Contains(out, "Invalid ID") {
		t.Fatalf("invalid ID issue was included:\n%s", out)
	}

	overdue, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"overdue"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := issueIDsInOrder(overdue); strings.Join(got, ",") != "2,3" {
		t.Fatalf("overdue ids = %v", got)
	}
	today, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"today"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := issueIDsInOrder(today); strings.Join(got, ",") != "6,9" {
		t.Fatalf("today ids = %v", got)
	}
	upcoming, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"upcoming","days":7}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := issueIDsInOrder(upcoming); strings.Join(got, ",") != "6,9,10,13,1" {
		t.Fatalf("upcoming ids = %v", got)
	}
	short, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"upcoming","days":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := issueIDsInOrder(short); strings.Join(got, ",") != "6,9,10,13" {
		t.Fatalf("days=1 upcoming ids = %v", got)
	}
	onePage, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(onePage, "issues scanned: 6 | pages scanned: 1 | has more pages: yes") {
		t.Fatalf("pages=1 header wrong:\n%s", onePage)
	}
	if got := issueIDsInOrder(onePage); len(got) != 6 {
		t.Fatalf("pages=1 scanned %d issues, want 6", len(got))
	}
	if len(f.recorded()) == 0 {
		t.Fatal("no requests recorded")
	}
}

func TestDueToolStopsOnEmptyTotalCountCappedLimitAndDuplicateIDs(t *testing.T) {
	t.Run("empty page stops after one request", func(t *testing.T) {
		f := newDueServer(t, func(offset int) issuePage {
			return issuePage{Issues: nil, TotalCount: 10000, Limit: 50, Offset: offset}
		})
		out, err := f.app(dueTestNow()).callTool(t.Context(), "redmine_due", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "issues scanned: 0 | pages scanned: 1 | has more pages: no") {
			t.Fatalf("empty page header wrong:\n%s", out)
		}
		if got := len(f.recorded()); got != 1 {
			t.Fatalf("empty page made %d requests, want 1", got)
		}
	})

	t.Run("server caps limit below 50 and advances by returned batch size", func(t *testing.T) {
		const total, serverCap = 60, 25
		f := newDueServer(t, func(offset int) issuePage {
			n := min(serverCap, total-offset)
			if n < 0 {
				n = 0
			}
			items := make([]issue, n)
			for i := range items {
				id := int64(offset + i + 1)
				items[i] = issue{ID: id, Subject: fmt.Sprintf("issue %d", id), DueDate: "2026-12-28", Project: namedResource{ID: 7, Name: "Reading"}}
			}
			return issuePage{Issues: items, TotalCount: total, Limit: serverCap, Offset: offset}
		})
		a := f.app(dueTestNow())
		out, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"pages":2,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "issues scanned: 50 | pages scanned: 2 | has more pages: yes") {
			t.Fatalf("capped-limit header wrong:\n%s", out)
		}
		if got := issueIDsInOrder(out); len(got) != 50 || got[0] != "1" || got[49] != "50" {
			t.Fatalf("capped-limit ids = %v", got)
		}
		paths := strings.Join(f.recorded(), "\n")
		if !strings.Contains(paths, "offset=0") || !strings.Contains(paths, "offset=25") {
			t.Fatalf("offset progression wrong: %s", paths)
		}
		out, err = a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"pages":5,"limit":50}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "issues scanned: 60 | pages scanned: 3 | has more pages: no") {
			t.Fatalf("full capped-limit scan header wrong:\n%s", out)
		}
		if got := issueIDsInOrder(out); len(got) != 50 {
			t.Fatalf("limit 50 should show 50 issues, got %d", len(got))
		}
	})

	t.Run("stops when total_count is reached", func(t *testing.T) {
		f := newDueServer(t, func(offset int) issuePage {
			if offset == 0 {
				return duePage(0, 2, issue{ID: 1, Subject: "One"}, issue{ID: 2, Subject: "Two"})
			}
			return duePage(offset, 2)
		})
		out, err := f.app(dueTestNow()).callTool(t.Context(), "redmine_due", json.RawMessage(`{"pages":5}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "issues scanned: 2 | pages scanned: 1 | has more pages: no") {
			t.Fatalf("total_count stop header wrong:\n%s", out)
		}
		if got := len(f.recorded()); got != 1 {
			t.Fatalf("total_count stop made %d requests, want 1", got)
		}
	})

	t.Run("deduplicates repeated issue IDs across pages", func(t *testing.T) {
		f := newDueServer(t, func(offset int) issuePage {
			if offset == 0 {
				return duePage(0, 4,
					issue{ID: 1, Subject: "One", DueDate: "2026-12-28"},
					issue{ID: 2, Subject: "Two", DueDate: "2026-12-28"},
					issue{ID: 3, Subject: "Three", DueDate: "2026-12-28"},
				)
			}
			return duePage(offset, 4,
				issue{ID: 2, Subject: "Two duplicate", DueDate: "2026-12-28"},
				issue{ID: 3, Subject: "Three duplicate", DueDate: "2026-12-28"},
				issue{ID: 4, Subject: "Four", DueDate: "2026-12-28"},
			)
		})
		out, err := f.app(dueTestNow()).callTool(t.Context(), "redmine_due", json.RawMessage(`{"pages":3}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "issues scanned: 4 | pages scanned: 2 | has more pages: no") {
			t.Fatalf("dedup header wrong:\n%s", out)
		}
		if got := issueIDsInOrder(out); strings.Join(got, ",") != "1,2,3,4" {
			t.Fatalf("dedup ids = %v", got)
		}
	})
}

func TestDueToolRejectsInvalidArguments(t *testing.T) {
	f := newDueServer(t, dueFixture())
	a := f.app(dueTestNow())
	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"null root", []byte(`null`), "expected JSON object"},
		{"array root", []byte(`[]`), "invalid arguments"},
		{"string root", []byte(`"all"`), "invalid arguments"},
		{"unknown field", []byte(`{"extra":1}`), "unknown field"},
		{"unknown case field", []byte(`{"BUCKET":"all"}`), "invalid arguments"},
		{"duplicate key", []byte(`{"bucket":"all","bucket":"overdue"}`), "invalid arguments"},
		{"case-folded duplicate", []byte(`{"bucket":"all","BUCKET":"overdue"}`), "invalid arguments"},
		{"escaped duplicate key", []byte(`{"bucket":"all","\u0062ucket":"overdue"}`), "invalid arguments"},
		{"trailing tokens", []byte(`{"bucket":"all"} {}`), "invalid arguments"},
		{"too large", []byte(`{"priority":"` + strings.Repeat("p", maxDueArgsBytes+10) + `"}`), "too large"},
		{"project_id string", []byte(`{"project_id":"7"}`), "must be an integer"},
		{"project_id null", []byte(`{"project_id":null}`), "must be an integer"},
		{"project_id zero", []byte(`{"project_id":0}`), "project_id must be positive"},
		{"project_id negative", []byte(`{"project_id":-1}`), "project_id must be positive"},
		{"project_id fractional", []byte(`{"project_id":1.5}`), "must be an integer"},
		{"project_id exponent", []byte(`{"project_id":1e1}`), "must be an integer"},
		{"project_id overflow", []byte(`{"project_id":99999999999999999999}`), "must be an integer"},
		{"priority null", []byte(`{"priority":null}`), "must be a string"},
		{"priority empty string", []byte(`{"priority":""}`), "priority must be non-empty"},
		{"priority whitespace", []byte(`{"priority":"   "}`), "priority must be non-empty"},
		{"priority too long", []byte(`{"priority":"` + strings.Repeat("高", maxDuePriorityRunes+1) + `"}`), "at most"},
		{"priority control", []byte(`{"priority":"hi\u0007there"}`), "control characters"},
		{"bucket null", []byte(`{"bucket":null}`), "must be a string"},
		{"bucket empty string", []byte(`{"bucket":""}`), "bucket must be"},
		{"bucket invalid value", []byte(`{"bucket":"later"}`), "bucket must be"},
		{"days zero", []byte(`{"days":0}`), "days must be between"},
		{"days high", []byte(`{"days":31}`), "days must be between"},
		{"days fractional", []byte(`{"days":1.5}`), "must be an integer"},
		{"days exponent", []byte(`{"days":1e1}`), "must be an integer"},
		{"days null", []byte(`{"days":null}`), "must be an integer"},
		{"days overflow", []byte(`{"days":99999999999999999999}`), "must be an integer"},
		{"pages zero", []byte(`{"pages":0}`), "pages must be between"},
		{"pages high", []byte(`{"pages":6}`), "pages must be between"},
		{"pages fractional", []byte(`{"pages":1.5}`), "must be an integer"},
		{"pages exponent", []byte(`{"pages":1e1}`), "must be an integer"},
		{"pages null", []byte(`{"pages":null}`), "must be an integer"},
		{"pages overflow", []byte(`{"pages":99999999999999999999}`), "must be an integer"},
		{"limit zero", []byte(`{"limit":0}`), "limit must be between"},
		{"limit high", []byte(`{"limit":51}`), "limit must be between"},
		{"limit fractional", []byte(`{"limit":2.5}`), "must be an integer"},
		{"limit exponent", []byte(`{"limit":1e1}`), "must be an integer"},
		{"limit null", []byte(`{"limit":null}`), "must be an integer"},
		{"limit overflow", []byte(`{"limit":99999999999999999999}`), "must be an integer"},
		{"invalid UTF-8", []byte{'{', '"', 'b', 'u', 'c', 'k', 'e', 't', '"', ':', '"', 0xff, '"', '}'}, "UTF-8"},
		{"lone high surrogate", []byte(`{"priority":"\ud800"}`), "lone surrogates"},
		{"lone low surrogate", []byte(`{"priority":"\udc00"}`), "lone surrogates"},
		{"lone high then text", []byte(`{"priority":"\ud800x"}`), "lone surrogates"},
		{"text then lone low", []byte(`{"priority":"x\udc00"}`), "lone surrogates"},
		{"lone surrogate in key", []byte(`{"\ud800":1}`), "lone surrogates"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(tc.raw))
			if err == nil {
				t.Fatalf("accepted invalid arguments %s: %s", tc.raw, out)
			}
			if !strings.Contains(err.Error(), "invalid arguments") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want invalid arguments containing %q", err, tc.want)
			}
		})
	}
	if paths := f.recorded(); len(paths) != 0 {
		t.Fatalf("invalid arguments made requests: %v", paths)
	}
}

func TestDueToolValidationBeforeConfigurationAndUnknownTool(t *testing.T) {
	unconfigured := newApp()
	if _, err := unconfigured.callTool(t.Context(), "redmine_due", json.RawMessage(`{"unknown":true}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unknown field on unconfigured app = %v", err)
	}
	for _, raw := range []string{`{"bucket":"later"}`, `{"days":0}`, `{"limit":null}`, `{"project_id":1.5}`} {
		if _, err := unconfigured.callTool(t.Context(), "redmine_due", json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
			t.Fatalf("invalid %s on unconfigured app = %v", raw, err)
		}
	}
	if _, err := unconfigured.callTool(t.Context(), "redmine_due", json.RawMessage(`{}`)); !errors.Is(err, errNotConfigured) {
		t.Fatalf("valid args on unconfigured app = %v, want errNotConfigured", err)
	}

	f := newDueServer(t, dueFixture())
	a := f.app(dueTestNow())
	if _, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"all","unknown":true}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unknown field error = %v", err)
	}
	if paths := f.recorded(); len(paths) != 0 {
		t.Fatalf("unknown field made a request: %v", paths)
	}
	if _, err := a.callTool(t.Context(), "redmine_unknown", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "no tool") {
		t.Fatalf("unknown tool error = %v", err)
	}
}

func TestDueToolRedactsSplitSecretsAndErrors(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxyuser:proxypass@proxy.example:8080")
	token := testToken
	splitZero := token[:5] + "\u200b" + token[5:]
	splitBidi := token[:4] + "\u202e" + token[4:]
	item := issue{
		ID:          42,
		Subject:     "Issue " + splitZero,
		Description: "Description " + splitBidi + " https://user:secretpass@redmine.example/x X-Redmine-API-Key: " + token,
		DueDate:     "2026-12-28",
		Project:     namedResource{ID: 7, Name: "Reading " + splitZero},
		Tracker:     namedResource{ID: 1, Name: "Bug " + splitBidi},
		Status:      namedResource{ID: 1, Name: "New " + splitZero},
		Priority:    namedResource{ID: 2, Name: "High " + splitBidi},
	}
	f := newDueServer(t, func(offset int) issuePage {
		if offset == 0 {
			return duePage(0, 1, item)
		}
		return duePage(offset, 1)
	})
	out, err := f.app(dueTestNow()).callTool(t.Context(), "redmine_due", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("missing redaction marker: %s", out)
	}
	for _, leaked := range []string{token, splitZero, splitBidi, "secretpass", "user:secretpass", "proxyuser", "proxypass", "\u200b", "\u202e"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("due output leaked %q: %s", leaked, out)
		}
	}

	// Priority label in the header is redacted too.
	out, err = f.app(dueTestNow()).callTool(t.Context(), "redmine_due", json.RawMessage(`{"priority":"Bearer tok123456789"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "tok123456789") || !strings.Contains(out, "Bearer [REDACTED]") {
		t.Fatalf("priority header not redacted:\n%s", out)
	}
}

func TestDueToolClockInjectionAndTimeZoneDeterminism(t *testing.T) {
	f := newDueServer(t, func(offset int) issuePage {
		if offset == 0 {
			return duePage(0, 3,
				issue{ID: 1, Subject: "Boundary before", DueDate: "2026-12-29T23:59:59-02:00"},
				issue{ID: 2, Subject: "Boundary after", DueDate: "2026-12-30T00:00:01+00:00"},
				issue{ID: 3, Subject: "Local midnight", DueDate: "2026-12-29T23:00:00-05:00"},
			)
		}
		return duePage(offset, 3)
	})
	now := dueTestNow()
	a := f.app(now)
	base, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"upcoming","days":1}`))
	if err != nil {
		t.Fatal(err)
	}
	// 2026-12-29T23:59:59-02:00 is 2026-12-30T01:59:59Z, 23:00-05:00 is 2026-12-30T04:00Z.
	if got := issueIDsInOrder(base); strings.Join(got, ",") != "1,2,3" {
		t.Fatalf("UTC day classification ids = %v\n%s", got, base)
	}
	for _, tz := range []string{"UTC", "America/Los_Angeles", "Asia/Tokyo"} {
		t.Setenv("TZ", tz)
		out, err := f.app(now).callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"upcoming","days":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if out != base {
			t.Fatalf("TZ=%s changed output:\n%s\nwant:\n%s", tz, out, base)
		}
	}
	// An injected clock a day later moves the same issues into overdue.
	later := f.app(now.Add(48 * time.Hour))
	out, err := later.callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"overdue"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := issueIDsInOrder(out); strings.Join(got, ",") != "1,2,3" {
		t.Fatalf("injected later clock overdue ids = %v", got)
	}
}

func TestDueToolOutputBounds(t *testing.T) {
	ascii := strings.Repeat("a", 90001)
	clippedASCII := clipOutput(ascii, maxDueOutputRunes, maxDueOutputBytes)
	if len([]rune(clippedASCII)) > maxDueOutputRunes || len(clippedASCII) > maxDueOutputBytes || !strings.HasSuffix(clippedASCII, "…") || len(clippedASCII) == 0 {
		t.Fatalf("ASCII clip wrong: runes=%d bytes=%d", len([]rune(clippedASCII)), len(clippedASCII))
	}
	cjk := strings.Repeat("字", 40000)
	clippedCJK := clipOutput(cjk, maxDueOutputRunes, maxDueOutputBytes)
	if len([]rune(clippedCJK)) > maxDueOutputRunes || len(clippedCJK) > maxDueOutputBytes || !strings.HasSuffix(clippedCJK, "…") || len(clippedCJK) == 0 {
		t.Fatalf("CJK clip wrong: runes=%d bytes=%d", len([]rune(clippedCJK)), len(clippedCJK))
	}
	issues := make([]issue, 50)
	for i := range issues {
		issues[i] = issue{
			ID:          int64(i + 1),
			Subject:     strings.Repeat("字", 600),
			Description: strings.Repeat("文", 600),
			DueDate:     "2026-12-28",
			Project:     namedResource{ID: 7, Name: "Reading"},
		}
	}
	f := newDueServer(t, func(offset int) issuePage {
		if offset == 0 {
			return duePage(0, 50, issues...)
		}
		return duePage(offset, 50)
	})
	out, err := f.app(dueTestNow()).callTool(t.Context(), "redmine_due", json.RawMessage(`{"pages":1,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(out)) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
		t.Fatalf("tool output bounds exceeded: runes=%d bytes=%d", len([]rune(out)), len(out))
	}
	if out == "" || !strings.Contains(out, "- Issue #1:") || !strings.Contains(out, "(output cap reached)") {
		t.Fatalf("tool output was not capped with a clear notice: prefix=%q", clipText(out, 80))
	}
	emitted := strings.Count(out, "\n- Issue #")
	if emitted == 0 || emitted >= 50 {
		t.Fatalf("emitted = %d, want 0 < emitted < 50", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("matched: 50 | showing: %d\n", emitted)) {
		t.Fatalf("header showing does not match emitted %d:\n%s", emitted, out[:min(len(out), 400)])
	}
	if got := strings.Count(out, "  Project: "); got != emitted {
		t.Fatalf("Project lines = %d, want %d complete issue blocks", got, emitted)
	}
	if got := strings.Count(out, "  Description: "); got != emitted {
		t.Fatalf("Description lines = %d, want %d complete issue blocks", got, emitted)
	}
	if !strings.HasSuffix(out, "(output cap reached).\n") {
		t.Fatalf("capped output tail = %q", out[max(0, len(out)-60):])
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "- Issue #") {
			if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "  Project: ") {
				t.Fatalf("partial issue block emitted at line %d: %q", i, line)
			}
		}
	}
}

func TestDueToolOutputCapKeepsWholeIssuesAndAccurateHeader(t *testing.T) {
	issues := make([]issue, 40)
	for i := range issues {
		issues[i] = issue{
			ID:          int64(i + 1),
			Subject:     fmt.Sprintf("Issue %d ", i+1) + strings.Repeat("名", 600),
			Description: strings.Repeat("注", 700),
			DueDate:     "2026-12-28",
			Project:     namedResource{ID: 7, Name: "Reading"},
		}
	}
	f := newDueServer(t, func(offset int) issuePage {
		if offset == 0 {
			return duePage(0, 40, issues...)
		}
		return duePage(offset, 40)
	})
	a := f.app(dueTestNow())
	out, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"pages":1,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(out)) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
		t.Fatalf("capped output bounds exceeded: runes=%d bytes=%d", len([]rune(out)), len(out))
	}
	emitted := strings.Count(out, "\n- Issue #")
	if emitted == 0 || emitted >= 40 {
		t.Fatalf("emitted = %d, want 0 < emitted < 40", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("matched: 40 | showing: %d\n", emitted)) {
		t.Fatalf("header showing wrong for emitted %d", emitted)
	}
	if !strings.Contains(out, fmt.Sprintf("Showing first %d of 40 matched issues; (output cap reached).\n", emitted)) {
		t.Fatalf("cap notice wrong for matched <= limit:\n%s", out[max(0, len(out)-200):])
	}
	if strings.Contains(out, "raise limit") || strings.Contains(out, "narrow project_id") {
		t.Fatal("capped output suggested raising limit or narrowing")
	}
	if strings.Count(out, "  Project: ") != emitted || strings.Count(out, "  Description: ") != emitted {
		t.Fatalf("issue blocks incomplete: project=%d description=%d emitted=%d", strings.Count(out, "  Project: "), strings.Count(out, "  Description: "), emitted)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	blocks := 0
	for i, line := range lines {
		if strings.HasPrefix(line, "- Issue #") {
			blocks++
			if i+2 >= len(lines) || !strings.HasPrefix(lines[i+1], "  Project: ") || !strings.HasPrefix(lines[i+2], "  Description: ") {
				t.Fatalf("block %d incomplete at line %d: %q", blocks, i, lines[max(0, i-1):min(len(lines), i+3)])
			}
		}
	}
	if blocks != emitted {
		t.Fatalf("blocks = %d, emitted = %d", blocks, emitted)
	}
	small := make([]issue, 3)
	for i := range small {
		small[i] = issue{ID: int64(i + 1), Subject: fmt.Sprintf("Small %d", i+1), DueDate: "2026-12-28", Project: namedResource{ID: 7, Name: "Reading"}}
	}
	sf := newDueServer(t, func(offset int) issuePage {
		if offset == 0 {
			return duePage(0, 3, small...)
		}
		return duePage(offset, 3)
	})
	smallOut, err := sf.app(dueTestNow()).callTool(t.Context(), "redmine_due", json.RawMessage(`{"pages":1,"limit":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(smallOut, "matched: 3 | showing: 2\n") || !strings.Contains(smallOut, "Showing first 2 of 3 matched issues; raise limit to see more.") || strings.Contains(smallOut, "output cap reached") {
		t.Fatalf("small output notice wrong:\n%s", smallOut)
	}
}

func TestDueToolLimitNoticeAtMaximum(t *testing.T) {
	issues := make([]issue, 60)
	for i := range issues {
		issues[i] = issue{ID: int64(i + 1), Subject: fmt.Sprintf("Issue %d", i+1), DueDate: "2026-12-28", Project: namedResource{ID: 7, Name: "Reading"}}
	}
	f := newDueServer(t, func(offset int) issuePage {
		end := min(offset+50, len(issues))
		if offset >= len(issues) {
			return duePage(offset, len(issues))
		}
		return duePage(offset, len(issues), issues[offset:end]...)
	})
	out, err := f.app(dueTestNow()).callTool(t.Context(), "redmine_due", json.RawMessage(`{"pages":2,"limit":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "matched: 60 | showing: 50\n") {
		t.Fatalf("max limit header wrong:\n%s", out[:min(len(out), 400)])
	}
	if !strings.Contains(out, "Showing first 50 of 60 matched issues; narrow project_id, priority, bucket or days to see more.") {
		t.Fatalf("max limit footer wrong:\n%s", out[max(0, len(out)-200):])
	}
	if strings.Contains(out, "raise limit") {
		t.Fatal("max limit footer still asks to raise limit")
	}
}

func TestDueToolScopeFilterIsolatesCounts(t *testing.T) {
	f := newDueServer(t, dueFixture())
	a := f.app(dueTestNow())
	project, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"project_id":7}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(project, "project: 7 | priority: all | issues scanned: 10") || !strings.Contains(project, "scoped issues: 5 | overdue: 2 | due today: 1 | upcoming within 7 days: 1 | no due date: 2 | matched: 5 | showing: 5\n") {
		t.Fatalf("project scope header wrong:\n%s", project)
	}
	if got := issueIDsInOrder(project); strings.Join(got, ",") != "2,3,9,4,12" {
		t.Fatalf("project scope ids = %v", got)
	}
	priority, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"priority":"high"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(priority, "project: all | priority: high | issues scanned: 10") || !strings.Contains(priority, "scoped issues: 5 | overdue: 2 | due today: 0 | upcoming within 7 days: 3 | no due date: 0 | matched: 5 | showing: 5\n") {
		t.Fatalf("priority scope header wrong:\n%s", priority)
	}
	if got := issueIDsInOrder(priority); strings.Join(got, ",") != "2,3,10,13,1" {
		t.Fatalf("priority scope ids = %v", got)
	}
	both, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"project_id":7,"priority":"HIGH","bucket":"overdue"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(both, "project: 7 | priority: HIGH | issues scanned: 10") || !strings.Contains(both, "scoped issues: 2 | overdue: 2 | due today: 0 | upcoming within 7 days: 0 | no due date: 0 | matched: 2 | showing: 2\n") {
		t.Fatalf("combined scope header wrong:\n%s", both)
	}
	if got := issueIDsInOrder(both); strings.Join(got, ",") != "2,3" {
		t.Fatalf("combined scope ids = %v", got)
	}
	none, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"priority":"Urgent"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(none, "issues scanned: 10") || !strings.Contains(none, "scoped issues: 0 | overdue: 0 | due today: 0 | upcoming within 7 days: 0 | no due date: 0 | matched: 0 | showing: 0\n") {
		t.Fatalf("unmatched priority header wrong:\n%s", none)
	}
	if !strings.Contains(none, `No issues match bucket "all" in the scanned pages.`) {
		t.Fatalf("empty report missing:\n%s", none)
	}
}

func TestDueToolClassifiesEarlyYearDeadlinesAndSortsAcrossYearBoundaries(t *testing.T) {
	f := newDueServer(t, func(offset int) issuePage {
		if offset == 0 {
			return duePage(0, 5,
				issue{ID: 1, Subject: "New year", DueDate: "2027-01-01"},
				issue{ID: 2, Subject: "Old year", DueDate: "2026-12-31"},
				issue{ID: 3, Subject: "UTC next year", DueDate: "2026-12-31T23:59:59-02:00"},
				issue{ID: 4, Subject: "UTC old year", DueDate: "2027-01-01T00:30:00+02:00"},
				issue{ID: 5, Subject: "Early", DueDate: "2026-01-02"},
			)
		}
		return duePage(offset, 5)
	})
	a := f.app(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
	out, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"upcoming","days":2}`))
	if err != nil {
		t.Fatal(err)
	}
	// 2026-12-31T23:59:59-02:00 is 2027-01-01T01:59:59Z; 2027-01-01T00:30+02:00 is 2026-12-31T22:30Z.
	if got := issueIDsInOrder(out); strings.Join(got, ",") != "2,4,1,3" {
		t.Fatalf("year boundary order = %v\n%s", got, out)
	}
	if !strings.Contains(out, "overdue: 1 | due today: 2 | upcoming within 2 days: 4 | no due date: 0") {
		t.Fatalf("year boundary counts wrong:\n%s", out)
	}
}

func TestDueToolReportRedactsFieldsWithoutSecondPass(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	secret := "tok123456789"
	f := newDueServer(t, func(offset int) issuePage {
		if offset == 0 {
			return duePage(0, 1, issue{
				ID:       42,
				Subject:  "Authorization: Bearer " + secret + " plain",
				DueDate:  "2026-12-28",
				Project:  namedResource{ID: 7, Name: "Key https://redmine.example/x?api_key=" + secret},
				Tracker:  namedResource{ID: 1, Name: "https://user:" + secret + "@redmine.example/x"},
				Status:   namedResource{ID: 1, Name: "X-Redmine-API-Key: " + secret},
				Priority: namedResource{ID: 2, Name: "Authorization: Bearer " + secret},
				Journals: nil,
			})
		}
		return duePage(offset, 1)
	})
	out, err := f.app(dueTestNow()).callTool(t.Context(), "redmine_due", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, secret) || strings.Contains(out, "user:") {
		t.Fatalf("report leaked secret:\n%s", out)
	}
	if !strings.Contains(out, "Authorization: [REDACTED]") {
		t.Fatalf("report missing redacted subject:\n%s", out)
	}
	if strings.Contains(out, "Authorization: Authorization") || strings.Contains(out, "[REDACTED][REDACTED]") {
		t.Fatalf("report was redacted twice:\n%s", out)
	}
}

func TestDueToolTransportErrorPreservesContextChain(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	token := testToken
	a := &app{
		client:   newClient("https://redmine.example.com", token),
		receipts: newWriteStore(""),
		now:      dueTestNow,
	}
	a.client.http = &http.Client{Transport: dueFailingTransport{err: &url.Error{
		Op:  "Get",
		URL: "https://user:UrlErrPass@redmine.example.com/issues.json?key=" + token,
		Err: errors.New("proxyconnect tcp: HTTP://proxyuser:ProxyLeakPass@proxy.example:8080/p?api_key=LeakVal"),
	}}}
	_, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected transport error")
	}
	if !errors.Is(err, errUnavailable) {
		t.Fatalf("error chain lost errUnavailable: %v", err)
	}
	for _, leaked := range []string{token, "UrlErrPass", "ProxyLeakPass", "proxyuser", "LeakVal"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("transport error leaked %q: %v", leaked, err)
		}
	}
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(canceledCtx, "redmine_due", json.RawMessage(`{}`)); !errors.Is(err, errUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context chain lost: %v", err)
	}
}

func TestDueToolConcurrentReadsDeterministic(t *testing.T) {
	f := newDueServer(t, dueFixture())
	a := f.app(dueTestNow())
	want, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"upcoming","days":7}`))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := a.callTool(t.Context(), "redmine_due", json.RawMessage(`{"bucket":"upcoming","days":7}`))
			if err != nil {
				t.Errorf("concurrent due error: %v", err)
				return
			}
			if got != want {
				t.Errorf("concurrent due output differs:\n%s\nwant:\n%s", got, want)
			}
		}()
	}
	wg.Wait()
}

func TestSharedDecodeRejectsInvalidUTF8AndLoneSurrogates(t *testing.T) {
	var out struct {
		Offset int `json:"offset"`
	}
	if err := decode(json.RawMessage([]byte{'{', '"', 'o', '"', ':', '"', 0xff, '"', '}'}), &out); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("decode accepted invalid UTF-8: %v", err)
	}
	if err := decode(json.RawMessage(`{"offset":"\ud800"}`), &out); err == nil || !strings.Contains(err.Error(), "surrogates") {
		t.Fatalf("decode accepted lone surrogate: %v", err)
	}
	a := newApp()
	if _, err := a.callTool(t.Context(), "redmine_issues", json.RawMessage(`{"offset":"\ud800"}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("redmine_issues accepted lone surrogate: %v", err)
	}
}
