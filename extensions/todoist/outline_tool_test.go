package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type outlineResponder func(call int, cursor string, w http.ResponseWriter)

func outlineApp(t *testing.T, respond outlineResponder) (*app, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))
		q := r.URL.Query()
		if r.Header.Get("Authorization") != "Bearer "+testToken || r.Method != http.MethodGet ||
			r.URL.Path != "/tasks" || q.Get("project_id") != "p" || q.Get("limit") != "50" ||
			len(q) > 3 || len(q) == 3 && !q.Has("cursor") {
			t.Error("unexpected project request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		respond(n, q.Get("cursor"), w)
	}))
	t.Cleanup(srv.Close)
	return &app{client: newClient(srv.URL, testToken), timezone: "America/Los_Angeles"}, &calls
}

func writeOutlinePage(w http.ResponseWriter, tasks []outlineTask, next any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"results": tasks, "next_cursor": next})
}

func readOutline(t *testing.T, a *app, fields map[string]any) outlineReport {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"name": "todoist_outline", "contribution": "todoist", "args": fields})
	result, err := a.connector(t.Context(), "tools.call", raw)
	if err != nil {
		t.Fatal(err)
	}
	text := result.(map[string]any)["text"].(string)
	for _, secret := range []string{testToken, "private-label", "private-description", "private-cursor"} {
		if strings.Contains(text, secret) {
			t.Fatal("returned unrequested task data")
		}
	}
	var report outlineReport
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func TestOutlineConnectorPaginatesAfterLinkingChildren(t *testing.T) {
	a, calls := outlineApp(t, func(call int, cursor string, w http.ResponseWriter) {
		tasks := outlineFixture()
		if cursor == "" {
			page := tasks[:3]
			if call%4 == 3 {
				slices.Reverse(page)
			}
			writeOutlinePage(w, page, "private-cursor ?+/")
			return
		}
		if cursor != "private-cursor ?+/" {
			t.Error("opaque cursor changed")
		}
		writeOutlinePage(w, tasks[3:], nil)
	})
	fields := map[string]any{"project_id": "p", "limit": 3}
	first := readOutline(t, a, fields)
	if first.Next != 3 || first.Matches != 7 || first.Total.Work.Leaves != 5 || calls.Load() != 4 ||
		first.Rows[0].Descendants != 4 || first.Zone != "America/Los_Angeles" {
		t.Fatal(first, calls.Load())
	}
	fields["offset"], fields["revision"] = first.Next, first.Revision
	next := readOutline(t, a, fields)
	if !slices.Equal(reportIDs(next.Rows), []string{"writing", "last", "other"}) ||
		next.Revision != first.Revision || next.Next != 6 || next.Total != first.Total || calls.Load() != 8 {
		t.Fatal(next, calls.Load())
	}
	fields["view"] = "review"
	raw, _ := json.Marshal(fields)
	if text, err := a.callTool(t.Context(), nil, "todoist_outline", raw); text != "" || !errors.Is(err, errOutlineStale) {
		t.Fatal("reused token with a different view", err)
	}
}

func TestOutlineOnePageAndPrivateProjection(t *testing.T) {
	a, calls := outlineApp(t, func(call int, cursor string, w http.ResponseWriter) {
		fmt.Fprintf(w, `{"results":[{"id":"a","content":"One\nline %s","description":"private-description","labels":["private-label"],"project_id":"p","priority":4,"duration":{"amount":10,"unit":"minute"}}],"next_cursor":null}`, testToken)
	})
	r := readOutline(t, a, map[string]any{"project_id": "p"})
	if calls.Load() != 1 || r.Total.Active != 1 || r.Total.Work.Minutes != 10 || r.Rows[0].Priority != 1 ||
		!strings.Contains(r.Rows[0].Title, "One line") || strings.Contains(r.Rows[0].Title, "\n") || a.status()["last_sync"] == nil {
		t.Fatal("scope or sync", calls.Load(), r, a.status())
	}
	for _, method := range []string{"tools.list", "actions.list"} {
		out, err := a.connector(t.Context(), method, nil)
		if err != nil {
			t.Fatal(err)
		}
		tools := out.(map[string]any)["tools"].([]tool)
		index := slices.IndexFunc(tools, func(tool tool) bool { return tool.Name == "todoist_outline" })
		if (index >= 0) != (method == "tools.list") {
			t.Fatal(method, index)
		}
		if index >= 0 && tools[index].InputSchema["additionalProperties"] != false {
			t.Fatal("weak input schema")
		}
	}
}

func TestOutlineNeverRollsUpPartialMixedOrChangingReads(t *testing.T) {
	for _, mode := range []string{"cycle", "duplicate", "scope", "changed_parent", "changed_due", "repeated_cursor", "too_many_pages", "rate_limit", "broken_body", "empty_http", "unknown_end", "null_results", "duplicate_field"} {
		t.Run(mode, func(t *testing.T) {
			a, calls := outlineApp(t, func(call int, cursor string, w http.ResponseWriter) {
				tasks := outlineFixture()
				switch mode {
				case "cycle":
					tasks[0].Parent = "writing"
				case "duplicate":
					tasks[6].ID = "root"
				case "scope":
					tasks[5].Project = "different"
				case "changed_parent":
					if call > 2 {
						tasks[6].Parent = "other"
					}
				case "changed_due":
					if call > 2 {
						tasks[5].Due.Date = "2027-01-18"
					}
				case "too_many_pages":
					item := tasks[1]
					item.ID = fmt.Sprint(call)
					writeOutlinePage(w, []outlineTask{item}, fmt.Sprint(call))
					return
				}
				if cursor == "" {
					writeOutlinePage(w, tasks[:3], "private-cursor")
					return
				}
				switch mode {
				case "repeated_cursor":
					writeOutlinePage(w, tasks[3:], "private-cursor")
				case "rate_limit":
					w.WriteHeader(429)
				case "broken_body":
					fmt.Fprint(w, "private-response")
				case "empty_http":
					w.WriteHeader(204)
				case "unknown_end":
					fmt.Fprint(w, `{"results":[]}`)
				case "null_results":
					fmt.Fprint(w, `{"results":null,"next_cursor":null}`)
				case "duplicate_field":
					fmt.Fprint(w, `{"results":[{"project_id":"p","PROJECT_ID":"p"}],"next_cursor":null}`)
				default:
					writeOutlinePage(w, tasks[3:], "")
				}
			})
			text, err := a.callTool(t.Context(), nil, "todoist_outline", json.RawMessage(`{"project_id":"p"}`))
			if text != "" || err == nil || strings.Contains(err.Error(), "private-") || calls.Load() > maxTaskPages {
				t.Fatalf("%d requests, text %q error %v", calls.Load(), text, err)
			}
			if mode == "rate_limit" && !errors.Is(err, errRateLimited) {
				t.Fatal(err)
			}
			if mode == "too_many_pages" && (!errors.Is(err, errOutlineSize) || calls.Load() != maxTaskPages) {
				t.Fatal(calls.Load(), err)
			}
		})
	}
}

func TestOutlineInvalidRequestsNeverReachTodoist(t *testing.T) {
	a, calls := outlineApp(t, func(_ int, _ string, _ http.ResponseWriter) {})
	for _, raw := range []string{
		`{}`, `null`, `{"project_id":"../p"}`, `{"project_id":"p","project_id":"p"}`, `{"Project_ID":"p"}`,
		`{"project_id":"p","root_id":""}`, `{"project_id":"p","root_id":null}`, `{"project_id":"p","root_id":"x/y"}`,
		`{"project_id":"p","limit":21}`, `{"project_id":"p","limit":0}`, `{"project_id":"p","offset":1}`,
		`{"project_id":"p","offset":-1}`, `{"project_id":"p","revision":""}`, `{"project_id":"p","view":"closed"}`,
		`{"project_id":"p","labels":[]}`, `{"project_id":"p"} {}`,
	} {
		if _, err := a.callTool(t.Context(), nil, "todoist_outline", json.RawMessage(raw)); err == nil {
			t.Error(raw)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.callTool(ctx, nil, "todoist_outline", json.RawMessage(`{"project_id":"p"}`)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("invalid request used the connection")
	}
}

func TestOutlineConnectionSwapAndContinuationChange(t *testing.T) {
	var a *app
	a, _ = outlineApp(t, func(_ int, _ string, w http.ResponseWriter) {
		replacement := newClient(apiBase, "")
		a.mu.Lock()
		a.client = replacement
		a.mu.Unlock()
		writeOutlinePage(w, outlineFixture(), nil)
	})
	if text, err := a.callTool(t.Context(), nil, "todoist_outline", json.RawMessage(`{"project_id":"p"}`)); text != "" || !errors.Is(err, errOutlineStale) {
		t.Fatal("old connection returned an outline", err)
	}
	if a.status()["last_sync"] != nil {
		t.Fatal("old read recorded success on replacement connection")
	}
	q := outlineQuery{Project: "p", View: "tree", Limit: 2}
	items := outlineFixture()
	before := mustOutline(t, items, q)
	q.Revision, q.Offset = before.Revision, before.Next
	if _, err := buildOutline(items, q, outlineNow(t).Add(24*time.Hour)); !errors.Is(err, errOutlineStale) {
		t.Fatal("day rollover did not invalidate paging")
	}
	items[6].Content = "changed outside the visible page"
	if _, err := buildOutline(items, q, outlineNow(t)); !errors.Is(err, errOutlineStale) {
		t.Fatal("later change did not invalidate paging")
	}
}
