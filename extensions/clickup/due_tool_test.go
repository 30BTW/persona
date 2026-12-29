package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

type dueTestServer struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	calls atomic.Int32
	pages map[int][]task
	user  user
}

func newDueTestServer(t *testing.T, pages map[int][]task) *dueTestServer {
	t.Helper()
	f := &dueTestServer{pages: pages, user: user{ID: 42, Username: "reader"}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if r.Header.Get("Authorization") != testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"user": f.user})
		case "/team/team-1/task":
			if r.URL.Query().Get("assignees[]") != "42" || r.URL.Query().Get("order_by") != "updated" || r.URL.Query().Get("reverse") != "true" || r.URL.Query().Get("subtasks") != "true" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			_ = json.NewEncoder(w).Encode(taskPage{Tasks: f.pages[page]})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *dueTestServer) app(now time.Time) *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore(""), now: func() time.Time { return now }}
}

func (f *dueTestServer) requestCount() int32 { return f.calls.Load() }

func (f *dueTestServer) requestedPaths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func dueTestNow() time.Time {
	return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
}

func dueTestDay(offsetDays int) string {
	return dueTestNow().AddDate(0, 0, offsetDays).Format(time.DateOnly)
}

func dueTestDueMS(offsetDays, hour, minute int) string {
	day := dueTestNow().AddDate(0, 0, offsetDays)
	return ms(time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, time.UTC))
}

func dueTestItem(id, name, listID, listName string, dueMS string, statusType string) task {
	item := task{ID: id, Name: name, DueDate: dueMS}
	item.Status.Status, item.Status.Type = "to do", statusType
	item.List.ID, item.List.Name = listID, listName
	return item
}

var dueOutputID = regexp.MustCompile(`(?m)^  ID: ([^ ]+) \|`)

func dueOutputIDs(out string) []string {
	var ids []string
	for _, m := range dueOutputID.FindAllStringSubmatch(out, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

func dueHeaderShowing(t *testing.T, out string) int {
	t.Helper()
	m := regexp.MustCompile(`\| showing: (\d+)\n`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("missing showing header:\n%s", out)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDueToolSchemaAndStrictValidation(t *testing.T) {
	clickupClearProxyEnv(t)
	toolDef := dueTool()
	if toolDef.Name != "clickup_due" {
		t.Fatalf("tool name = %q", toolDef.Name)
	}
	if got, _ := toolDef.InputSchema["additionalProperties"].(bool); got {
		t.Fatalf("additionalProperties must be false: %+v", toolDef.InputSchema)
	}
	if got := toolDef.InputSchema["required"]; fmt.Sprint(got) != "[team_id]" {
		t.Fatalf("required = %v", got)
	}
	props, _ := toolDef.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"team_id", "list_id", "bucket", "days", "pages", "limit"} {
		if props[key] == nil {
			t.Fatalf("missing property %q", key)
		}
	}

	srv := newDueTestServer(t, map[int][]task{0: nil})
	a := srv.app(dueTestNow())
	invalid := []string{
		``,
		`null`,
		`[]`,
		`{}`,
		`{"team_id":""}`,
		`{"team_id":null}`,
		`{"team_id":123}`,
		`{"team_id":"team-1","list_id":""}`,
		`{"team_id":"team-1","list_id":null}`,
		`{"team_id":"team-1","list_id":"a/b"}`,
		`{"team_id":"team-1","bucket":"later"}`,
		`{"team_id":"team-1","bucket":""}`,
		`{"team_id":"team-1","bucket":null}`,
		`{"team_id":"team-1","days":0}`,
		`{"team_id":"team-1","days":31}`,
		`{"team_id":"team-1","days":-1}`,
		`{"team_id":"team-1","days":1.0}`,
		`{"team_id":"team-1","days":1e2}`,
		`{"team_id":"team-1","days":"7"}`,
		`{"team_id":"team-1","days":null}`,
		`{"team_id":"team-1","days":9223372036854775808}`,
		`{"team_id":"team-1","pages":0}`,
		`{"team_id":"team-1","pages":6}`,
		`{"team_id":"team-1","pages":1.5}`,
		`{"team_id":"team-1","limit":0}`,
		`{"team_id":"team-1","limit":51}`,
		`{"team_id":"team-1","limit":2e1}`,
		`{"team_id":"team-1","extra":1}`,
		`{"team_id":"team-1","team_id":"team-1"}`,
		`{"team_id":"team-1","Team_ID":"team-1"}`,
		`{"TEAM_ID":"team-1"}`,
		`{"team_id":"team-1","BUCKET":"overdue"}`,
		`{"team_id":"team-1","Days":7}`,
		`{"team_id":"team-1","dayſ":7}`,
		`{"team_id":"team-1"} {}`,
		"{\"team_id\":\"team-\xff1\"}",
		`{"team_id":"team-1","list_id":"\ud800"}`,
		`{"team_id":"team-1","list_id":"\udc00"}`,
		`{"team_id":"team-1","list_id":"\ud800x"}`,
	}
	for _, raw := range invalid {
		if _, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(raw)); err == nil {
			t.Errorf("invalid arguments accepted: %s", raw)
		}
	}
	if got := srv.requestCount(); got != 0 {
		t.Fatalf("invalid arguments made %d requests", got)
	}

	// Validation happens before configuration is checked.
	unconfigured := newApp()
	if _, err := unconfigured.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","days":0}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("unconfigured app did not validate arguments first: %v", err)
	}
	if _, err := unconfigured.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1"}`)); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("unconfigured valid call = %v", err)
	}
	bad := &app{client: newClient(srv.srv.URL, "pk with space"), receipts: newWriteStore(""), now: dueTestNow}
	if _, err := bad.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1"}`)); err == nil || !strings.Contains(err.Error(), "unsupported whitespace") {
		t.Fatalf("bad token call = %v", err)
	}
	if got := srv.requestCount(); got != 0 {
		t.Fatalf("bad token reached server %d times", got)
	}

	// A valid surrogate pair is not a lone surrogate and reaches the server.
	out, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","list_id":"list-\ud83d\ude00"}`))
	if err != nil {
		t.Fatalf("valid surrogate pair rejected: %v", err)
	}
	if !strings.Contains(out, "showing: 0") {
		t.Fatalf("unexpected output: %s", out)
	}
}

func TestDueToolPaginationHasMoreAndDedupe(t *testing.T) {
	clickupClearProxyEnv(t)
	page0 := make([]task, taskBatch)
	for i := range page0 {
		page0[i] = dueTestItem(fmt.Sprintf("p0-%d", i), "Task", "list-1", "Reading", dueTestDueMS(0, 9, 0), "open")
	}
	page1 := make([]task, 50)
	for i := range page1 {
		page1[i] = dueTestItem(fmt.Sprintf("p1-%d", i), "Task", "list-1", "Reading", dueTestDueMS(0, 9, 0), "open")
	}
	page1[0] = page0[0] // duplicate across pages
	srv := newDueTestServer(t, map[int][]task{0: page0, 1: page1})
	a := srv.app(dueTestNow())

	out, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","pages":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "tasks scanned: 149 | pages scanned: 2 | has more pages: no |") {
		t.Fatalf("pagination counts wrong:\n%s", out)
	}
	paths := srv.requestedPaths()
	if len(paths) != 3 || !strings.Contains(paths[0], "/user") || !strings.Contains(paths[1], "page=0") || !strings.Contains(paths[2], "page=1") {
		t.Fatalf("unexpected requests: %v", paths)
	}

	out, err = a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "tasks scanned: 100 | pages scanned: 1 | has more pages: yes |") {
		t.Fatalf("full page did not report has more pages:\n%s", out)
	}
	paths = srv.requestedPaths()
	if len(paths) != 5 || !strings.Contains(paths[3], "/user") || !strings.Contains(paths[4], "page=0") {
		t.Fatalf("pages=1 made extra requests: %v", paths)
	}

	short := newDueTestServer(t, map[int][]task{0: page0[:10]})
	out, err = short.app(dueTestNow()).callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","pages":5}`))
	if err != nil || !strings.Contains(out, "pages scanned: 1 | has more pages: no |") {
		t.Fatalf("short page should stop immediately: %v\n%s", err, out)
	}
	if got := short.requestCount(); got != 2 {
		t.Fatalf("short page fetched beyond page 0: %d requests", got)
	}

	empty := newDueTestServer(t, map[int][]task{0: nil})
	out, err = empty.app(dueTestNow()).callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","pages":5}`))
	if err != nil || !strings.Contains(out, "tasks scanned: 0 | pages scanned: 1 | has more pages: no |") || !strings.Contains(out, `No tasks match bucket "all"`) {
		t.Fatalf("empty page: %v\n%s", err, out)
	}

	fullTwo := newDueTestServer(t, map[int][]task{0: page0, 1: page0})
	out, err = fullTwo.app(dueTestNow()).callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","pages":2}`))
	if err != nil || !strings.Contains(out, "pages scanned: 2 | has more pages: yes |") {
		t.Fatalf("two full pages should keep has more pages: %v\n%s", err, out)
	}
}

func TestDueToolListScopeCountsBeforeBuckets(t *testing.T) {
	clickupClearProxyEnv(t)
	items := []task{
		dueTestItem("l1-overdue", "L1 overdue", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "open"),
		dueTestItem("l1-today", "L1 today", "list-1", "Reading", dueTestDueMS(0, 9, 0), "open"),
		dueTestItem("l1-upcoming", "L1 upcoming", "list-1", "Reading", dueTestDueMS(2, 9, 0), "open"),
		dueTestItem("l1-undated", "L1 undated", "list-1", "Reading", "", "open"),
		dueTestItem("l1-done", "L1 done", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "done"),
		dueTestItem("l2-overdue", "L2 overdue", "list-2", "Work", dueTestDueMS(-1, 9, 0), "open"),
		dueTestItem("l2-today", "L2 today", "list-2", "Work", dueTestDueMS(0, 9, 0), "open"),
		dueTestItem("l2-upcoming", "L2 upcoming", "list-2", "Work", dueTestDueMS(1, 9, 0), "open"),
		dueTestItem("l2-undated", "L2 undated", "list-2", "Work", "", "open"),
	}
	srv := newDueTestServer(t, map[int][]task{0: items})
	a := srv.app(dueTestNow())

	out, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","list_id":"list-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "tasks scanned: 9 | pages scanned: 1 | has more pages: no | scoped tasks: 5 | overdue: 1 | due today: 1 | upcoming within 7 days: 2 | no due date: 1 | matched: 5 | showing: 5\n") {
		t.Fatalf("list-scoped counts wrong:\n%s", out)
	}
	ids := dueOutputIDs(out)
	if strings.Join(ids, ",") != "l1-done,l1-overdue,l1-today,l1-upcoming,l1-undated" {
		t.Fatalf("scoped output mixed lists or order wrong: %v", ids)
	}
	if strings.Contains(out, "l2-") {
		t.Fatalf("scoped output leaked other-list task:\n%s", out)
	}
	for _, bucket := range []string{"overdue", "today", "upcoming"} {
		out, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","list_id":"list-1","bucket":"`+bucket+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "l2-") {
			t.Fatalf("bucket %s leaked other-list task:\n%s", bucket, out)
		}
		if strings.Contains(out, "l1-done") {
			t.Fatalf("bucket %s included closed task:\n%s", bucket, out)
		}
	}

	all, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(all, "tasks scanned: 9 | pages scanned: 1 | has more pages: no | scoped tasks: 9 | overdue: 2 | due today: 2 | upcoming within 7 days: 4 | no due date: 2 | matched: 9 | showing: 9\n") {
		t.Fatalf("unscoped counts wrong:\n%s", all)
	}
}

func TestDueToolClosedStatesExcludedFromBuckets(t *testing.T) {
	clickupClearProxyEnv(t)
	items := []task{
		dueTestItem("open-overdue", "Open overdue", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "open"),
		dueTestItem("done-overdue", "Done overdue", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "done"),
		dueTestItem("closed-overdue", "Closed overdue", "list-1", "Reading", dueTestDueMS(-1, 9, 0), "closed"),
		dueTestItem("open-today", "Open today", "list-1", "Reading", dueTestDueMS(0, 9, 0), "custom"),
		dueTestItem("done-today", "Done today", "list-1", "Reading", dueTestDueMS(0, 9, 0), "done"),
		dueTestItem("open-upcoming", "Open upcoming", "list-1", "Reading", dueTestDueMS(2, 9, 0), "open"),
		dueTestItem("done-upcoming", "Done upcoming", "list-1", "Reading", dueTestDueMS(2, 9, 0), "done"),
		dueTestItem("closed-upcoming", "Closed upcoming", "list-1", "Reading", dueTestDueMS(2, 9, 0), "closed"),
		dueTestItem("done-undated", "Done undated", "list-1", "Reading", "", "done"),
	}
	srv := newDueTestServer(t, map[int][]task{0: items})
	a := srv.app(dueTestNow())
	out, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "tasks scanned: 9 | pages scanned: 1 | has more pages: no | scoped tasks: 9 | overdue: 1 | due today: 1 | upcoming within 7 days: 2 | no due date: 1 | matched: 9 | showing: 9\n"
	if !strings.Contains(out, want) {
		t.Fatalf("closed-state counts wrong, missing %q:\n%s", want, out)
	}
	if !strings.Contains(out, "ID: done-overdue |") || !strings.Contains(out, "| bucket: closed") {
		t.Fatalf("all bucket should list closed tasks with a closed label:\n%s", out)
	}
	bucketCases := []struct {
		args string
		ids  []string
	}{
		{`{"team_id":"team-1","bucket":"overdue","pages":1}`, []string{"open-overdue"}},
		{`{"team_id":"team-1","bucket":"today","pages":1}`, []string{"open-today"}},
		{`{"team_id":"team-1","bucket":"upcoming","pages":1}`, []string{"open-today", "open-upcoming"}},
	}
	for _, tc := range bucketCases {
		out, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		if got := dueOutputIDs(out); strings.Join(got, ",") != strings.Join(tc.ids, ",") {
			t.Fatalf("%s listed %v, want %v:\n%s", tc.args, got, tc.ids, out)
		}
		for _, closed := range []string{"done-overdue", "closed-overdue", "done-today", "done-upcoming", "closed-upcoming"} {
			if strings.Contains(out, "ID: "+closed+" ") {
				t.Fatalf("%s included closed item %s:\n%s", tc.args, closed, out)
			}
		}
	}

}

func TestDueToolUTCClassificationSortingAndClock(t *testing.T) {
	clickupClearProxyEnv(t)
	items := []task{
		dueTestItem("z-overdue", "Z overdue", "list-1", "Reading", dueTestDueMS(-1, 23, 59), "open"),
		dueTestItem("b-today", "B today", "list-1", "Reading", dueTestDueMS(0, 23, 59), "open"),
		dueTestItem("a-today", "A today", "list-1", "Reading", dueTestDueMS(0, 0, 1), "open"),
		dueTestItem("upcoming-edge", "Upcoming edge", "list-1", "Reading", dueTestDueMS(7, 23, 59), "open"),
		dueTestItem("later", "Later", "list-1", "Reading", dueTestDueMS(8, 0, 0), "open"),
		dueTestItem("undated-b", "Undated B", "list-1", "Reading", "", "open"),
		dueTestItem("undated-a", "Undated A", "list-1", "Reading", "soon", "open"),
		dueTestItem("far-future", "Far future", "list-1", "Reading", ms(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)), "open"),
	}
	srv := newDueTestServer(t, map[int][]task{0: items})
	a := srv.app(dueTestNow())

	out, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","bucket":"all"}`))
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{"z-overdue", "a-today", "b-today", "upcoming-edge", "later", "far-future", "undated-a", "undated-b"}
	if got := dueOutputIDs(out); strings.Join(got, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("sort order = %v, want %v:\n%s", got, wantOrder, out)
	}
	if !strings.Contains(out, "overdue: 1 | due today: 2 | upcoming within 7 days: 3 | no due date: 2 | matched: 8 | showing: 8\n") {
		t.Fatalf("UTC bucket counts wrong:\n%s", out)
	}
	if !strings.Contains(out, "ID: far-future | status: to do (open) | list: Reading (list-1) | due: 10000-01-01 | bucket: later") {
		t.Fatalf("far-future classification wrong:\n%s", out)
	}
	if !strings.Contains(out, "ID: z-overdue | status: to do (open) | list: Reading (list-1) | due: "+dueTestDay(-1)+" | bucket: overdue") {
		t.Fatalf("overdue block wrong:\n%s", out)
	}
	if !strings.Contains(out, "ID: later | status: to do (open) | list: Reading (list-1) | due: "+dueTestDay(8)+" | bucket: later") {
		t.Fatalf("later block wrong:\n%s", out)
	}
	upcoming, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","bucket":"upcoming"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := dueOutputIDs(upcoming); strings.Join(got, ",") != "a-today,b-today,upcoming-edge" {
		t.Fatalf("upcoming bucket = %v", got)
	}

	// Classification stays on UTC calendar days regardless of the process
	// local zone; the test suite runs under both local TZ and TZ=UTC.
	again, err := a.callTool(t.Context(), "clickup_due", json.RawMessage(`{"team_id":"team-1","bucket":"all"}`))
	if err != nil {
		t.Fatal(err)
	}
	if again != out {
		t.Fatalf("due output is not deterministic:\n%s\n---\n%s", out, again)
	}

	// The injectable clock is converted to UTC.
	zoneNow := func() time.Time { return time.Date(2026, 12, 29, 1, 0, 0, 0, time.FixedZone("SH", 8*3600)) }
	a2 := &app{now: zoneNow}
	got := a2.nowTime()
	if got.Location() != time.UTC || got.Format(time.RFC3339) != "2026-12-28T17:00:00Z" {
		t.Fatalf("nowTime = %v", got)
	}
}

func dueReportFullItem(seq int, title, desc string, now time.Time) dueTask {
	item := dueTestItem(fmt.Sprintf("task-%d", seq), title, "list-1", "Reading", ms(now), "open")
	item.Description = desc
	return dueTaskInfo(item)
}

func TestDueOutputCapReportsEmittedWholeItems(t *testing.T) {
	clickupClearProxyEnv(t)
	now := dueTestNow()
	args := dueArgs{teamID: "team-1", bucket: "all", days: 7, pages: 2, limit: 20}
	mk := func(seq int, title, desc string) dueTask {
		return dueReportFullItem(seq, title, desc, now)
	}
	full := func(seq int) dueTask {
		return mk(seq, strings.Repeat("字", 500), strings.Repeat("详", 500))
	}
	build := func(shown []dueTask, matched int) string {
		scan := dueScan{Items: shown, Pages: 1}
		counts := dueCounts{Scanned: len(shown), Scoped: len(shown), Today: len(shown), Upcoming: len(shown), Matched: matched, Shown: len(shown)}
		return formatDueReport(scan, args, shown, counts, now, "")
	}
	all := make([]dueTask, 0, 40)
	for i := 1; i <= 40; i++ {
		all = append(all, full(i))
	}
	out := build(all, len(all))
	if !strings.Contains(out, "(output cap reached)") {
		t.Fatalf("expected output cap notice:\n%s", out)
	}
	emitted := dueHeaderShowing(t, out)
	if emitted <= 0 || emitted >= len(all) {
		t.Fatalf("emitted = %d, want between 1 and %d", emitted, len(all)-1)
	}
	if got := strings.Count(out, "- Task "); got != emitted {
		t.Fatalf("listed items = %d, want emitted %d", got, emitted)
	}
	if got := strings.Count(out, "\n  ID: "); got != emitted {
		t.Fatalf("complete ID lines = %d, want %d", got, emitted)
	}
	if got := strings.Count(out, "\n  Description: "); got != emitted {
		t.Fatalf("complete Description lines = %d, want %d", got, emitted)
	}
	if !strings.HasSuffix(out, fmt.Sprintf("Showing first %d of %d matched tasks; (output cap reached).\n", emitted, len(all))) {
		t.Fatalf("cap notice mismatch:\n%s", out)
	}
	if utf8.RuneCountInString(out) > maxDueOutputRunes || len(out) > maxDueOutputBytes {
		t.Fatalf("cap output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(out), len(out))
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
		shown := make([]dueTask, 0, base+1)
		for i := 1; i <= base; i++ {
			shown = append(shown, full(i))
		}
		shown = append(shown, mk(base+1, title, strings.Repeat("详", descLen)))
		vout := build(shown, len(shown))
		if !strings.Contains(vout, "(output cap reached)") && strings.Count(vout, "- Task ") == len(shown) && dueHeaderShowing(t, vout) == len(shown) {
			maxV = v
			continue
		}
		break
	}
	if maxV == 1000 {
		t.Fatalf("variable item range did not reach boundary")
	}
	if maxV < 0 {
		baseOut := build(all[:base], base)
		if strings.Contains(baseOut, "(output cap reached)") || dueHeaderShowing(t, baseOut) != base {
			t.Fatalf("base full items should fit without cap:\n%s", baseOut)
		}
		extraOut := build(all[:base+1], base+1)
		if !strings.Contains(extraOut, "(output cap reached)") || dueHeaderShowing(t, extraOut) != base {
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
		shown := make([]dueTask, 0, base+1)
		for i := 1; i <= base; i++ {
			shown = append(shown, full(i))
		}
		shown = append(shown, mk(base+1, title, strings.Repeat("详", descLen)))
		return build(shown, len(shown))
	}
	fits := fitV(maxV)
	if strings.Contains(fits, "(output cap reached)") || dueHeaderShowing(t, fits) != base+1 || strings.Count(fits, "- Task ") != base+1 {
		t.Fatalf("boundary item at maxV should fit whole:\n%s", fits)
	}
	if utf8.RuneCountInString(fits) > maxDueOutputRunes || len(fits) > maxDueOutputBytes {
		t.Fatalf("boundary output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(fits), len(fits))
	}
	over := fitV(maxV + 1)
	if !strings.Contains(over, "(output cap reached)") || dueHeaderShowing(t, over) != base || strings.Count(over, "- Task ") != base {
		t.Fatalf("one more rune should drop the whole item:\n%s", over)
	}
	if !strings.HasSuffix(over, fmt.Sprintf("Showing first %d of %d matched tasks; (output cap reached).\n", base, base+1)) {
		t.Fatalf("boundary cap notice wrong:\n%s", over)
	}
	if utf8.RuneCountInString(over) > maxDueOutputRunes || len(over) > maxDueOutputBytes {
		t.Fatalf("over-boundary output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(over), len(over))
	}

	// Limit-truncated input that also hits the output cap reports the full
	// matched total in the cap notice.
	bigShown := make([]dueTask, 0, 50)
	for i := 1; i <= 50; i++ {
		bigShown = append(bigShown, full(i))
	}
	scan := dueScan{Items: bigShown, Pages: 1}
	counts := dueCounts{Scanned: 50, Scoped: 50, Today: 50, Upcoming: 50, Matched: 60, Shown: 50}
	limited := formatDueReport(scan, args, bigShown, counts, now, "")
	limEmitted := dueHeaderShowing(t, limited)
	if limEmitted <= 0 || limEmitted >= 50 {
		t.Fatalf("limited emitted = %d", limEmitted)
	}
	if !strings.Contains(limited, "matched: 60 | showing: ") || !strings.HasSuffix(limited, fmt.Sprintf("Showing first %d of 60 matched tasks; (output cap reached).\n", limEmitted)) {
		t.Fatalf("limited cap notice wrong:\n%s", limited)
	}
	if utf8.RuneCountInString(limited) > maxDueOutputRunes || len(limited) > maxDueOutputBytes {
		t.Fatalf("limited output bounds exceeded: runes=%d bytes=%d", utf8.RuneCountInString(limited), len(limited))
	}
}

func TestDueLimitFootersAndSingleSourceFieldRedaction(t *testing.T) {
	clickupClearProxyEnv(t)
	now := dueTestNow()
	args := dueArgs{teamID: "team-1", bucket: "all", days: 7, pages: 2, limit: 1}
	items := []dueTask{
		dueTaskInfo(dueTestItem("task-1", "First", "list-1", "Reading", ms(now), "open")),
		dueTaskInfo(dueTestItem("task-2", "Second", "list-1", "Reading", ms(now), "open")),
		dueTaskInfo(dueTestItem("task-3", "Third", "list-1", "Reading", ms(now), "open")),
	}
	scan := dueScan{Items: items, Pages: 1}
	counts := dueCounts{Scanned: 3, Scoped: 3, Today: 3, Upcoming: 3, Matched: 3, Shown: 3}
	out := formatDueReport(scan, args, items[:1], counts, now, "")
	if !strings.HasSuffix(out, "Showing first 1 of 3 matched tasks; raise limit to see more.\n") {
		t.Fatalf("raise limit footer missing:\n%s", out)
	}

	args50 := args
	args50.limit = maxDueLimit
	small := make([]dueTask, 0, 50)
	for i := 1; i <= 50; i++ {
		small = append(small, dueTaskInfo(dueTestItem(fmt.Sprintf("task-%02d", i), "Small", "list-1", "Reading", ms(now), "open")))
	}
	scan50 := dueScan{Items: small, Pages: 1}
	counts50 := dueCounts{Scanned: 50, Scoped: 50, Today: 50, Upcoming: 50, Matched: 60, Shown: 50}
	out50 := formatDueReport(scan50, args50, small, counts50, now, "")
	if strings.Contains(out50, "(output cap reached)") {
		t.Fatalf("small items should not hit output cap:\n%s", out50)
	}
	if !strings.HasSuffix(out50, "Showing first 50 of 60 matched tasks; narrow list_id, bucket, or days to see more.\n") {
		t.Fatalf("limit 50 footer wrong:\n%s", out50)
	}
	if strings.Contains(out50, "raise limit") {
		t.Fatalf("limit 50 suggested raising limit:\n%s", out50)
	}

	// Every dynamic field is redacted once from its own source; the assembled
	// report is never redacted as a whole.
	token := "synthetic-token-abc123"
	redactedArgs := args
	redactedArgs.teamID = "team-" + token
	redactedArgs.listID = "list-" + token
	redactedItem := dueTaskInfo(task{
		ID:          "task-" + token,
		Name:        "Name " + token + " Authorization: Bearer abc123456789",
		Description: "Desc " + token + "\nSecond https://user:pass@clickup.example/x",
		DueDate:     ms(now),
		Status: struct {
			Status string `json:"status"`
			Type   string `json:"type"`
		}{Status: "to do " + token, Type: "open"},
		List: struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}{ID: "list-" + token, Name: "Reading " + token},
	})
	redactedScan := dueScan{Items: []dueTask{redactedItem}, Pages: 1}
	redactedCounts := dueCounts{Scanned: 1, Scoped: 1, Today: 1, Upcoming: 1, Matched: 1, Shown: 1}
	redactedOut := formatDueReport(redactedScan, redactedArgs, []dueTask{redactedItem}, redactedCounts, now, token)
	for _, leaked := range []string{token, "abc123456789", "user:pass"} {
		if strings.Contains(redactedOut, leaked) {
			t.Fatalf("due report leaked %q:\n%s", leaked, redactedOut)
		}
	}
	for _, want := range []string{
		"team: team-[redacted]",
		"list: list-[redacted]",
		"- Task task-[redacted]: Name [redacted] Authorization: [redacted]",
		"status: to do [redacted] (open)",
		"list: Reading [redacted] (list-[redacted])",
		"Description: Desc [redacted] Second https://[redacted]@clickup.example/x",
	} {
		if !strings.Contains(redactedOut, want) {
			t.Fatalf("due report missing redacted field %q:\n%s", want, redactedOut)
		}
	}

	// A marker chosen to avoid a keyword secret is not corrupted by a second pass.
	keywordItem := dueTaskInfo(dueTestItem("task-k", "First redacted", "list-1", "Reading", ms(now), "open"))
	keywordScan := dueScan{Items: []dueTask{keywordItem}, Pages: 1}
	keywordCounts := dueCounts{Scanned: 1, Scoped: 1, Today: 1, Upcoming: 1, Matched: 1, Shown: 1}
	keyword := formatDueReport(keywordScan, args, []dueTask{keywordItem}, keywordCounts, now, "redacted")
	if strings.Contains(keyword, "redacted") || !strings.Contains(keyword, "[removed]") {
		t.Fatalf("keyword secret marker wrong:\n%s", keyword)
	}
}
