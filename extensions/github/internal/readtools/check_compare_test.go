package readtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func testRun(name, conclusion string, id, app int64) observedCheck {
	return observedCheck{Source: "check_run", Name: name, Publisher: app, ID: id, Status: "completed", Conclusion: conclusion}
}

func TestCheckComparisonUsesSourceAndPublisherBeforeName(t *testing.T) {
	head := []observedCheck{
		testRun("Build", "failure", 1, 8),
		testRun("Tests", "timed_out", 2, 8),
		testRun("Lint", "success", 3, 8),
		testRun("Docs", "cancelled", 4, 8),
		testRun("Other", "stale", 5, 8),
		testRun("No app", "success", 6, 0),
		testRun("Ambiguous", "success", 7, 8),
		testRun("Ambiguous", "failure", 8, 8),
		{Source: "commit_status", Name: "BUILD", ID: 9, Status: "success"},
		{Source: "check_run", Name: "Queued", Publisher: 8, ID: 10, Status: "queued"},
		testRun("Same", "neutral", 11, 8),
		testRun("Choice", "action_required", 12, 8),
		testRun("Future", "future_value", 13, 8),
	}
	base := []observedCheck{
		testRun("Build", "success", 101, 8),
		testRun("Tests", "failure", 102, 8),
		testRun("Lint", "failure", 103, 8),
		testRun("Docs", "success", 104, 8),
		testRun("Other", "success", 105, 22),
		testRun("No app", "success", 106, 0),
		testRun("Ambiguous", "failure", 107, 8),
		{Source: "commit_status", Name: "build", ID: 109, Status: "error"},
		testRun("Same", "neutral", 110, 8),
		testRun("Only target", "skipped", 111, 8),
	}
	summary, rows := pairChecks(head, base)
	if summary.Paired != 6 || summary.Ambiguous != 3 || summary.Unattributed != 2 || summary.HeadOnly != 4 ||
		summary.TargetOnly != 2 || summary.HeadFailedTargetPassed != 1 || summary.BothFailed != 1 || summary.HeadPassedTargetFailed != 2 ||
		len(rows) != 17 {
		t.Fatal(summary, rows)
	}
	var matched []int64
	for _, row := range rows {
		if row.Head != nil && row.Target != nil {
			matched = append(matched, row.Head.ID)
			if row.Head.ID == 9 && row.Target.ID != 109 {
				t.Fatal(row)
			}
		}
		if row.Head == nil {
			continue
		}
		switch row.Head.ID {
		case 1:
			if row.Relation != "head_failed_target_passed" {
				t.Fatal(row)
			}
		case 2:
			if row.Relation != "both_failed" {
				t.Fatal(row)
			}
		case 3, 9:
			if row.Relation != "head_passed_target_failed" {
				t.Fatal(row)
			}
		case 4:
			if row.Relation != "different" || row.Head.Group != "cancelled" {
				t.Fatal(row)
			}
		case 5:
			if row.Relation != "head_only" || row.Head.Group != "stale" {
				t.Fatal(row)
			}
		case 6:
			if row.Relation != "unattributed" {
				t.Fatal(row)
			}
		case 7, 8:
			if row.Relation != "ambiguous" {
				t.Fatal(row)
			}
		case 10:
			if row.Head.Group != "pending" {
				t.Fatal(row)
			}
		case 11:
			if row.Relation != "same" {
				t.Fatal(row)
			}
		case 12:
			if row.Head.Group != "action_required" {
				t.Fatal(row)
			}
		case 13:
			if row.Head.Group != "unknown" {
				t.Fatal(row)
			}
		}
	}
	slices.Sort(matched)
	if !slices.Equal(matched, []int64{1, 2, 3, 4, 9, 11}) {
		t.Fatal(matched)
	}
	slices.Reverse(head)
	slices.Reverse(base)
	again, reversed := pairChecks(head, base)
	if !reflect.DeepEqual(summary, again) || !reflect.DeepEqual(rows, reversed) {
		t.Fatal("API order affected pairing")
	}
}

func TestCheckGroupsNeverTreatUnfinishedSkippedOrCanceledAsPassingOrFailing(t *testing.T) {
	for state, want := range map[string]string{"success": "passed", "failure": "failed", "timed_out": "failed", "startup_failure": "failed",
		"action_required": "action_required", "cancelled": "cancelled", "skipped": "skipped", "neutral": "neutral", "stale": "stale", "other": "unknown"} {
		if got := testRun("Name", state, 1, 5).group(); got != want {
			t.Error(state, got, want)
		}
	}
	for _, state := range []string{"pending", "waiting", "in_progress", "queued", "requested"} {
		if got := (observedCheck{Source: "check_run", Status: state}).group(); got != "pending" {
			t.Error(state, got)
		}
	}
	for state, want := range map[string]string{"error": "failed", "failure": "failed", "pending": "pending", "success": "passed", "custom": "unknown"} {
		if got := (observedCheck{Source: "commit_status", Status: state}).group(); got != want {
			t.Error(state, got)
		}
	}
}

type checkFixture struct {
	scope     *scopeFixture
	requested []string
	headCount int
	failures  map[string]int
	alter     func(string, int, map[string]any, http.Header)
}

func newCheckFixture(n int) *checkFixture {
	return &checkFixture{scope: newScopeFixture(), headCount: n, failures: map[string]int{}}
}

func (f *checkFixture) serve(t *testing.T) Request {
	t.Helper()
	scopeRead := f.scope.serve(t)
	seen := map[string]int{}
	return func(ctx context.Context, method, path string, headers http.Header, out any) (int, http.Header, error) {
		if method != "GET" || len(headers) != 0 || ctx.Err() != nil {
			t.Fatal(method, headers, ctx.Err())
		}
		f.requested = append(f.requested, path)
		if code := f.failures[path]; code > 0 {
			return code, nil, errors.New("private-http-error")
		}
		if !strings.Contains(path, "/commits/") {
			return scopeRead(ctx, method, path, headers, out)
		}
		seen[path]++
		h := http.Header{}
		data := map[string]any{}
		found := false
		for _, sha := range []string{current, reviewed} {
			prefix := "/repos/" + testRepo + "/commits/" + sha + "/"
			if !strings.HasPrefix(path, prefix) {
				continue
			}
			if path == prefix+"status?per_page=100&page=1" {
				data["sha"] = sha
				data["repository"] = map[string]string{"full_name": testRepo}
				state, name, id := "success", "suite/legacy", 800
				if sha == current {
					state, name, id = "pending", "Suite/Legacy", 801
				}
				data["total_count"] = 1
				data["statuses"] = []map[string]any{{"context": name, "id": id, "state": state,
					"description": "private-description", "target_url": "https://example.com/private-status"}}
				found = true
				break
			}
			for page := 1; page <= 3; page++ {
				if path != fmt.Sprintf("%scheck-runs?filter=latest&per_page=100&page=%d", prefix, page) {
					continue
				}
				count := f.headCount
				if sha == reviewed {
					count = 1
				}
				list := []map[string]any{}
				for i := (page - 1) * 100; i < min(page*100, count); i++ {
					conclusion := "success"
					if sha == current && i == 0 {
						conclusion = "failure"
					}
					id := i + 1
					if sha == reviewed {
						id += 500
					}
					list = append(list, map[string]any{"head_sha": sha, "id": id, "name": fmt.Sprintf("Build %03d", i),
						"app": map[string]any{"id": 19, "name": "private-app"}, "status": "completed", "conclusion": conclusion,
						"output": map[string]string{"title": "private-message", "summary": "private-log"}, "html_url": "https://example.com/private-job"})
				}
				data["check_runs"] = list
				data["total_count"] = count
				found = true
				break
			}
			if found {
				break
			}
		}
		if !found {
			t.Fatal("unexpected request", path)
		}
		if f.alter != nil {
			f.alter(path, seen[path], data, h)
		}
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return 200, h, json.Unmarshal(raw, out)
	}
}

func TestCheckComparePinsLiveBaseAndKeepsLogsAndDescriptionsOut(t *testing.T) {
	fixture := newCheckFixture(3)
	request := fixture.serve(t)
	text, err := request.Call(t.Context(), CheckCompareTool, json.RawMessage(reviewArgs), validTestRepo)
	if err != nil {
		t.Fatal(err)
	}
	var result checkComparison
	if json.Unmarshal([]byte(text), &result) != nil || result.Head != current || result.Target != reviewed || result.Branch != "release/red#1" ||
		result.State != "open" || result.Section != "attention" || result.Matches != 2 || result.HeadTotals.Failed != 1 || result.HeadTotals.Passed != 2 ||
		result.HeadTotals.Pending != 1 || result.TargetTotals.Passed != 2 || result.Summary.HeadFailedTargetPassed != 1 ||
		result.Summary.HeadOnly != 2 || result.Summary.Paired != 2 || len(result.Rows) != 2 || len(result.Revision) != 64 {
		t.Fatal(text)
	}
	if result.Rows[0].Relation != "head_failed_target_passed" || result.Rows[1].Relation != "different" || result.Rows[1].Head.Name != "Suite/Legacy" ||
		result.Rows[1].Target.Name != "suite/legacy" || len(fixture.requested) != 14 || strings.Contains(text, "private-") || strings.Contains(text, "https://") {
		t.Fatal(fixture.requested, text)
	}
	raw, found, err := request.CallJSON(t.Context(), CheckCompareTool, json.RawMessage(reviewArgs), validTestRepo)
	if err != nil || !found || string(raw) != text {
		t.Fatal(found, err, string(raw))
	}
	for _, path := range fixture.requested {
		if strings.Contains(path, "/logs") || strings.Contains(path, "/annotations") || strings.Contains(path, "/actions") || strings.Contains(path, ancestor) {
			t.Fatal("unexpected evidence", path)
		}
	}
}

func checkArgs(section string, offset int, revision string) json.RawMessage {
	body := map[string]any{"repo": testRepo, "number": 17, "section": section, "offset": offset}
	if revision != "" {
		body["revision"] = revision
	}
	raw, _ := json.Marshal(body)
	return raw
}

func TestCheckPagesBoundTheAnswerAndKeepCountsForTheWholePull(t *testing.T) {
	f := newCheckFixture(105)
	request := f.serve(t)
	offset, revision := 0, ""
	seen := map[int64]bool{}
	for pass := 0; pass < 8; pass++ {
		raw, ok, err := request.CallJSON(t.Context(), CheckCompareTool, checkArgs("all", offset, revision), validTestRepo)
		if !ok || err != nil {
			t.Fatal(err)
		}
		var page checkComparison
		if json.Unmarshal(raw, &page) != nil || len(raw) > maxReviewAnswerBytes || page.Matches != 106 || page.Summary.HeadOnly != 104 ||
			page.Summary.Paired != 2 || page.HeadTotals.Runs != 105 || page.Offset != offset || len(page.Rows) > 20 || len(page.Rows) == 0 {
			t.Fatal(string(raw))
		}
		if revision != "" && revision != page.Revision {
			t.Fatal("revision changed")
		}
		revision = page.Revision
		for _, item := range page.Rows {
			if item.Head == nil || seen[item.Head.ID] {
				t.Fatal(item)
			}
			seen[item.Head.ID] = true
		}
		if page.Next == 0 {
			break
		}
		offset = page.Next
	}
	if len(seen) != 106 || !seen[105] || !seen[801] {
		t.Fatal(len(seen))
	}
	for _, args := range []json.RawMessage{checkArgs("changes", 1, revision), checkArgs("all", 106, revision), checkArgs("all", 20, ""),
		checkArgs("all", 20, strings.Repeat("f", 64))} {
		if text, err := request.Call(t.Context(), CheckCompareTool, args, validTestRepo); err == nil || text != "" {
			t.Fatal(string(args))
		}
	}
	f.headCount = 104
	if text, err := request.Call(t.Context(), CheckCompareTool, checkArgs("all", 20, revision), validTestRepo); err == nil || text != "" {
		t.Fatal("stale page")
	}
}
