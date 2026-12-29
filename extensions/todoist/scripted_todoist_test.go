package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// fixedTestNow keeps date-dependent tests deterministic regardless of the
// wall clock or UTC midnight.
var fixedTestNow = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

func freezeNow(t *testing.T) {
	t.Helper()
	prev := timeNow
	timeNow = func() time.Time { return fixedTestNow }
	t.Cleanup(func() { timeNow = prev })
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(key, "")
	}
}

// scriptedTodoist is a strict fake Todoist API v1 server: it validates the
// real query parameters of every request (GET only, limit=50, cursor sequence,
// page size and optional project_id) and records any violation for the test to
// fail.
type scriptedTodoist struct {
	srv *httptest.Server
	mu  sync.Mutex

	taskPages    map[string][]task
	taskNext     map[string]string
	projectPages map[string][]project
	sectionPages map[string][]section
	labelPages   map[string][]label
	issued       map[string]int

	projectFilter string
	failStatus    int

	requests   []string
	methods    []string
	violations []string
	taskCalls  int
}

func newScriptedTodoist(t *testing.T, pages map[string][]task, next map[string]string) *scriptedTodoist {
	t.Helper()
	clearProxyEnv(t)
	if pages == nil {
		pages = map[string][]task{}
	}
	if next == nil {
		next = map[string]string{}
	}
	if _, ok := pages[""]; !ok {
		pages[""] = []task{}
	}
	for cursor, items := range pages {
		if len(items) > apiPageSize {
			t.Fatalf("fixture page %q has %d tasks, more than limit=%d", cursor, len(items), apiPageSize)
		}
	}
	f := &scriptedTodoist{
		taskPages:    pages,
		taskNext:     next,
		projectPages: map[string][]project{"": {}},
		sectionPages: map[string][]section{"": {}},
		labelPages:   map[string][]label{"": {}},
		issued:       map[string]int{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, v := range f.violations {
			t.Errorf("unexpected Todoist request: %s", v)
		}
	})
	return f
}

func (f *scriptedTodoist) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func (f *scriptedTodoist) violation(msg string) {
	f.mu.Lock()
	f.violations = append(f.violations, msg)
	f.mu.Unlock()
}

func (f *scriptedTodoist) strictQuery(r *http.Request, q map[string][]string, allowed ...string) (map[string]string, bool) {
	ok := true
	for k := range q {
		found := false
		for _, a := range allowed {
			if k == a {
				found = true
				break
			}
		}
		if !found {
			f.violation(fmt.Sprintf("%s: unexpected query key %q", r.URL.Path, k))
			ok = false
		}
	}
	vals := map[string]string{}
	for k, v := range q {
		if len(v) != 1 {
			f.violation(fmt.Sprintf("%s: repeated query key %q", r.URL.Path, k))
			ok = false
			continue
		}
		vals[k] = v[0]
	}
	if vals["limit"] != strconv.Itoa(apiPageSize) {
		f.violation(fmt.Sprintf("%s: limit=%q, want %d", r.URL.Path, vals["limit"], apiPageSize))
		ok = false
	}
	return vals, ok
}

func (f *scriptedTodoist) validateTaskQuery(r *http.Request, q map[string][]string) bool {
	vals, ok := f.strictQuery(r, q, "limit", "cursor", "project_id")
	if !ok {
		return false
	}
	f.mu.Lock()
	filter := f.projectFilter
	_, hasCursor := f.taskPages[vals["cursor"]]
	f.mu.Unlock()
	gotFilter := vals["project_id"]
	if filter != "*" {
		if filter == "" && gotFilter != "" {
			f.violation(fmt.Sprintf("/tasks: unexpected project_id=%q", gotFilter))
			return false
		}
		if filter != "" && gotFilter != filter {
			f.violation(fmt.Sprintf("/tasks: project_id=%q, want %q", gotFilter, filter))
			return false
		}
	}
	if !hasCursor {
		f.violation(fmt.Sprintf("/tasks: unexpected cursor %q", vals["cursor"]))
		return false
	}
	return true
}

func (f *scriptedTodoist) validateContextQuery(r *http.Request, q map[string][]string) bool {
	vals, ok := f.strictQuery(r, q, "limit", "cursor")
	if !ok {
		return false
	}
	if vals["cursor"] != "" {
		f.violation(fmt.Sprintf("%s: unexpected cursor %q", r.URL.Path, vals["cursor"]))
		return false
	}
	return true
}

func isScriptedAPIPath(path string) bool {
	return path == "/tasks" || strings.HasPrefix(path, "/tasks/") ||
		path == "/projects" || path == "/sections" || path == "/labels"
}

func (f *scriptedTodoist) handle(w http.ResponseWriter, r *http.Request) {
	if !isScriptedAPIPath(r.URL.Path) && r.Header.Get("Authorization") != "Bearer "+testToken {
		// Ignore unrelated localhost probes (for example port scanners) so they
		// neither count as API requests nor fail the strict validation.
		w.WriteHeader(http.StatusNotFound)
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, r.URL.RequestURI())
	f.methods = append(f.methods, r.Method)
	fail := f.failStatus
	f.mu.Unlock()
	if r.Method != http.MethodGet {
		f.violation(r.Method + " " + r.URL.Path)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	switch {
	case r.URL.Path == "/tasks":
		if !f.validateTaskQuery(r, q) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	case strings.HasPrefix(r.URL.Path, "/tasks/"):
		if len(q) != 0 {
			f.violation(fmt.Sprintf("%s: unexpected query", r.URL.Path))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	case r.URL.Path == "/projects", r.URL.Path == "/sections", r.URL.Path == "/labels":
		if !f.validateContextQuery(r, q) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	default:
		f.violation("unknown path " + r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if fail != 0 {
		w.WriteHeader(fail)
		return
	}
	switch {
	case r.URL.Path == "/tasks":
		f.serveTaskPage(w, q)
	case strings.HasPrefix(r.URL.Path, "/tasks/"):
		f.serveOneTask(w, strings.TrimPrefix(r.URL.Path, "/tasks/"))
	case r.URL.Path == "/projects":
		f.serveContextPage(w, func() any {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.projectPages[""]
		})
	case r.URL.Path == "/sections":
		f.serveContextPage(w, func() any {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.sectionPages[""]
		})
	case r.URL.Path == "/labels":
		f.serveContextPage(w, func() any {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.labelPages[""]
		})
	}
}

func (f *scriptedTodoist) serveTaskPage(w http.ResponseWriter, q map[string][]string) {
	cursor := ""
	if vals := q["cursor"]; len(vals) > 0 {
		cursor = vals[0]
	}
	f.mu.Lock()
	f.taskCalls++
	if cursor != "" {
		if f.issued[cursor] == 0 {
			f.mu.Unlock()
			f.violation(fmt.Sprintf("/tasks: cursor %q was not issued by the previous page", cursor))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.issued[cursor]--
	}
	items := append([]task(nil), f.taskPages[cursor]...)
	nextCursor := f.taskNext[cursor]
	if len(items) > apiPageSize {
		f.mu.Unlock()
		f.violation(fmt.Sprintf("/tasks: returned %d tasks, more than limit=%d", len(items), apiPageSize))
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if nextCursor != "" {
		f.issued[nextCursor]++
	}
	f.mu.Unlock()
	if items == nil {
		items = []task{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"results": items, "next_cursor": nextCursor})
}

func (f *scriptedTodoist) serveOneTask(w http.ResponseWriter, id string) {
	if validID(id) != nil || strings.Contains(id, "/") {
		f.violation(fmt.Sprintf("/tasks/%s: invalid task id", id))
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	pages := f.taskPages
	f.mu.Unlock()
	for _, items := range pages {
		for _, item := range items {
			if item.ID == id {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(item)
				return
			}
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

func (f *scriptedTodoist) serveContextPage(w http.ResponseWriter, items func() any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"results": items(), "next_cursor": ""})
}

func (f *scriptedTodoist) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *scriptedTodoist) recordedMethods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
}

func (f *scriptedTodoist) setContext(projects []project, sections []section, labels []label) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if projects != nil {
		f.projectPages[""] = projects
	}
	if sections != nil {
		f.sectionPages[""] = sections
	}
	if labels != nil {
		f.labelPages[""] = labels
	}
}

func labelsUIRequest(tz string) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{TZ: tz}}
}
