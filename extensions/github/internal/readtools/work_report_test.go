package readtools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

const (
	workRepo  = "example-org/example-project"
	workAPI   = "https://api.github.com/repos/" + workRepo
	workInput = `{"repo":"example-org/example-project","from":"2026-12-01","through":"2026-12-03"}`
)

func workFixture(n int, state string, draft bool) map[string]any {
	var merged, closed any
	if state == "merged" {
		merged = "2026-12-06T05:01:00Z"
		state = "closed"
	}
	if state == "closed" {
		closed = "2026-12-06T05:01:00Z"
	}
	return map[string]any{
		"id": 400 + n, "number": n, "state": state, "draft": draft,
		"user":           map[string]any{"id": 42, "login": "private-identity"},
		"repository_url": workAPI,
		"pull_request":   map[string]any{"merged_at": merged, "url": fmt.Sprintf("%s/pulls/%d", workAPI, n)},
		"created_at":     "2026-12-03T23:59:59Z", "updated_at": "2026-12-06T05:02:00Z", "closed_at": closed,
		"title": "private title", "body": "private body",
	}
}

func workRequest(t *testing.T, serve func(path string) (any, http.Header)) Request {
	t.Helper()
	return func(ctx context.Context, method, path string, h http.Header, out any) (int, http.Header, error) {
		if method != http.MethodGet || ctx.Err() != nil || !strings.HasPrefix(path, "/") {
			t.Fatalf("unexpected request %s %s", method, path)
		}
		data, headers := serve(path)
		b, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			return 0, nil, err
		}
		return 200, headers, nil
	}
}

func workValid(repo string) bool { return repo == workRepo }
func workSearch(rows ...map[string]any) map[string]any {
	if rows == nil {
		rows = []map[string]any{}
	}
	return map[string]any{"incomplete_results": false, "total_count": len(rows), "items": rows}
}

func TestWorkReportCountsAuthoredPullsByCreationDate(t *testing.T) {
	list := []map[string]any{workFixture(11, "open", true), workFixture(1, "merged", false), workFixture(4, "closed", false), workFixture(7, "open", false)}
	list[0]["created_at"] = "2026-12-01T00:00:00Z"
	var calls []string
	request := workRequest(t, func(path string) (any, http.Header) {
		if path == "/user" {
			calls = append(calls, "account")
			return map[string]any{"id": 42}, nil
		}
		u, err := url.ParseRequestURI(path)
		if err != nil || u.Path != "/search/issues" || u.Query().Get("per_page") != "100" || u.Query().Get("q") != "repo:"+workRepo+" is:pr author:@me created:2026-12-01..2026-12-03" {
			t.Fatal(path, err)
		}
		calls = append(calls, "search")
		slices.Reverse(list)
		return workSearch(list...), nil
	})
	text, err := request.Call(t.Context(), "github_work_report", json.RawMessage(workInput), workValid)
	if err != nil || strings.Contains(text, "private") {
		t.Fatal(text, err)
	}
	if !slices.Equal(calls, []string{"account", "search", "search", "account"}) {
		t.Fatal(calls)
	}
	var report struct {
		Total, Open, Merged, Drafts int
		Closed                      int `json:"closed_without_merge"`
		Pulls                       []struct {
			Number int
			State  string
		}
		Commits json.RawMessage
	}
	if err := json.Unmarshal([]byte(text), &report); err != nil || report.Total != 4 || report.Merged != 1 || report.Open != 1 || report.Drafts != 1 || report.Closed != 1 || len(report.Pulls) != 4 || report.Commits != nil {
		t.Fatal(text, err)
	}
	if report.Pulls[0].Number != 11 || report.Pulls[0].State != "draft" || report.Pulls[1].Number != 1 {
		t.Fatal(report.Pulls)
	}
	catalog, found, err := request.CallJSON(t.Context(), "github_work_report", json.RawMessage(workInput), workValid)
	if err != nil || !found || text != string(catalog) {
		t.Fatal(string(catalog), err)
	}
}
