package readtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestCheckComparisonRejectsMalformedIncompleteAndChangingEvidence(t *testing.T) {
	for _, kind := range []string{"total", "short", "over", "missing", "zero_id", "head", "app", "duplicate", "invalid_state", "newline",
		"repository", "wrong_sha", "status_context", "missing_list", "more_pages", "failure", "changed_status", "changed_job"} {
		t.Run(kind, func(t *testing.T) {
			fixture := newCheckFixture(3)
			if kind == "failure" {
				fixture.failures["/repos/"+testRepo+"/commits/"+current+"/status?per_page=100&page=1"] = 403
			}
			fixture.alter = func(path string, pass int, batch map[string]any, h http.Header) {
				if strings.Contains(path, "/status?") {
					statuses := batch["statuses"].([]map[string]any)
					switch kind {
					case "repository":
						batch["repository"] = map[string]string{"full_name": "different/repo"}
					case "wrong_sha":
						batch["sha"] = ancestor
					case "status_context":
						batch["statuses"] = append(statuses, map[string]any{"id": 919, "context": "SUITE/LEGACY", "state": "failure"})
						batch["total_count"] = 2
					case "missing_list":
						delete(batch, "statuses")
						batch["total_count"] = 0
					case "changed_status":
						if pass == 2 {
							statuses[0]["state"] = "failure"
						}
					}
					return
				}
				list := batch["check_runs"].([]map[string]any)
				switch kind {
				case "total":
					delete(batch, "total_count")
				case "short":
					batch["total_count"] = len(list) + 1
				case "over":
					batch["total_count"] = 301
				case "missing":
					delete(batch, "check_runs")
					batch["total_count"] = 0
				case "zero_id":
					list[0]["id"] = 0
				case "head":
					list[0]["head_sha"] = ancestor
				case "app":
					list[0]["app"] = map[string]any{"id": -1}
				case "duplicate":
					if len(list) > 1 {
						list[1]["id"] = list[0]["id"]
					}
				case "invalid_state":
					list[0]["status"] = "in_progress"
				case "newline":
					list[0]["name"] = "Line\nprivate-message"
				case "more_pages":
					h.Set("Link", `<https://example.com/other?page=2>; rel="last"`)
				case "changed_job":
					if pass == 2 {
						list[0]["id"] = 111
					}
				}
			}
			value, err := fixture.serve(t).Call(t.Context(), CheckCompareTool, json.RawMessage(reviewArgs), validTestRepo)
			if err == nil || value != "" || strings.Contains(err.Error(), "private-") {
				t.Fatal(kind, value, err)
			}
		})
	}
}

func TestCheckComparisonRejectsRetargetedPullViewerOrBranch(t *testing.T) {
	for _, scenario := range []string{"viewer", "branch", "head", "merged", "replaced", "draft"} {
		t.Run(scenario, func(t *testing.T) {
			f := newCheckFixture(2)
			if scenario == "merged" {
				f.scope.integrate(ancestor, current)
			}
			f.scope.alter = func(path string, index int, obj map[string]any) {
				if index <= 3 {
					return
				}
				switch {
				case path == reviewBase:
					switch scenario {
					case "head":
						obj["head"] = map[string]any{"sha": ancestor}
					case "replaced":
						obj["id"] = 9911
					case "draft":
						obj["draft"] = true
					}
				case path == "/user" && scenario == "viewer":
					obj["id"] = 77
				case strings.Contains(path, "/git/ref/") && scenario == "branch":
					obj["object"] = map[string]any{"type": "commit", "sha": ancestor}
				}
			}
			text, err := f.serve(t).Call(t.Context(), CheckCompareTool, json.RawMessage(reviewArgs), validTestRepo)
			if text != "" || err == nil {
				t.Fatal(scenario, text, err)
			}
			if scenario == "merged" && (!errors.Is(err, errCheckMerged) || len(f.requested) != 2) {
				t.Fatal(err, f.requested)
			}
		})
	}
}

func TestCheckReadDoesNotTrustUserSuppliedEndpointsOrCursors(t *testing.T) {
	f := newCheckFixture(1)
	request := f.serve(t)
	for _, field := range []string{
		`"head":"other"`, `"repo":"other/name"`, `"sha":"main"`, `"workflow":"new"`, `"section":"logs"`,
		`"section":null`, `"Section":"all"`, `"section":"failed","section":"all"`, `"offset":-1`,
		`"offset":1`, `"revision":""`, `"number":7`, `"revision":"bad"`, `"section":true`,
	} {
		raw := json.RawMessage(reviewArgs[:len(reviewArgs)-1] + "," + field + "}")
		text, err := request.Call(t.Context(), CheckCompareTool, raw, validTestRepo)
		if text != "" || !errors.Is(err, errCheckArgs) {
			t.Fatal(field, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := request.Call(ctx, CheckCompareTool, json.RawMessage(reviewArgs), validTestRepo); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(f.requested) != 0 {
		t.Fatal("sent request before validation", f.requested)
	}
}

func TestCheckResultBytesBoundLargeMatrixNamesWithoutTruncation(t *testing.T) {
	f := newCheckFixture(12)
	f.alter = func(path string, _ int, batch map[string]any, _ http.Header) {
		if list, ok := batch["check_runs"].([]map[string]any); ok {
			for i := range list {
				list[i]["name"] = fmt.Sprintf("%s-%02d", strings.Repeat("&", 1800), i)
			}
		}
	}
	request := f.serve(t)
	token := ""
	next, seen := 0, 0
	for i := 0; i < 14; i++ {
		raw, _, err := request.CallJSON(t.Context(), CheckCompareTool, checkArgs("all", next, token), validTestRepo)
		var page checkComparison
		if err != nil || len(raw) > maxReviewAnswerBytes || json.Unmarshal(raw, &page) != nil || len(page.Rows) == 0 {
			t.Fatal(err, len(raw))
		}
		for _, r := range page.Rows {
			if r.Head.Source == "check_run" && len(r.Head.Name) != 1803 {
				t.Fatal("label truncated")
			}
		}
		seen += len(page.Rows)
		next, token = page.Next, page.Revision
		if next == 0 {
			break
		}
	}
	if seen != 13 || next != 0 {
		t.Fatal(seen, next)
	}
}
