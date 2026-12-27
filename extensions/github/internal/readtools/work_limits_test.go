package readtools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestWorkInputsAreBoundedBeforeAnyRequest(t *testing.T) {
	never := workRequest(t, func(path string) (any, http.Header) { t.Fatal("unscoped request", path); return nil, nil })
	for _, input := range []string{
		"", `{}`, `null`, `[]`, workInput + "{}",
		strings.Replace(workInput, "repo", "Repo", 1),
		strings.Replace(workInput, workRepo, "other/project", 1),
		strings.Replace(workInput, workRepo, "example-org/../info", 1),
		strings.Replace(workInput, "2026-12-01", "2026-12-04", 1),
		strings.Replace(workInput, "2026-12-01", "2026-08-01", 1),
		strings.Replace(workInput, "2026-12-01", "2026-11-31", 1),
		strings.Replace(workInput, "2026-12-03", "2026-12-03T00:00:00Z", 1),
		strings.Replace(workInput, "}", `,"from":"2026-12-03"}`, 1),
		strings.Replace(workInput, "}", `,"author":"somebody"}`, 1),
		strings.Replace(workInput, "}", `,"audit_commits":null}`, 1),
		strings.Replace(workInput, "}", `,"audit_commits":"true"}`, 1),
	} {
		if text, err := never.Call(t.Context(), WorkReportTool, json.RawMessage(input), workValid); !errors.Is(err, errWorkInput) || text != "" {
			t.Fatalf("accepted %q: %v", input, err)
		}
	}
}

func TestWorkSummaryDistinguishesEmptyFromUnknown(t *testing.T) {
	cases := []string{"empty", "incomplete", "no_count", "no_result_state", "null", "missing_row", "too_many", "draft", "foreign", "issue", "missing_merge_state", "repo", "state", "added", "edited", "account", "page", "utc", "repeated", "audit_limit"}
	for _, mode := range cases {
		t.Run(mode, func(t *testing.T) {
			var search int
			request := workRequest(t, func(path string) (any, http.Header) {
				if path == "/user" {
					if search > 0 && mode == "account" {
						return map[string]int{"id": 18}, nil
					}
					return map[string]int{"id": 42}, nil
				}
				if !strings.HasPrefix(path, "/search/issues?") {
					t.Fatal("unexpected audit", path)
				}
				search++
				row := workFixture(2, "closed", false)
				body := workSearch(row)
				switch mode {
				case "empty":
					return workSearch(), nil
				case "incomplete":
					body["incomplete_results"] = true
				case "no_count":
					delete(body, "total_count")
				case "no_result_state":
					delete(body, "incomplete_results")
				case "null":
					body["items"] = nil
					body["total_count"] = 0
				case "missing_row":
					body["total_count"] = 2
				case "too_many":
					body["total_count"] = 101
				case "draft":
					delete(row, "draft")
				case "foreign":
					row["user"] = map[string]int{"id": 9}
				case "issue":
					delete(row, "pull_request")
				case "missing_merge_state":
					delete(row["pull_request"].(map[string]any), "merged_at")
				case "repo":
					row["repository_url"] = "https://example.com/repos/other/repo"
				case "state":
					row["state"] = "archived"
				case "added":
					if search > 1 {
						return workSearch(row, workFixture(5, "open", false)), nil
					}
				case "edited":
					if search > 1 {
						row["updated_at"] = "2026-12-07T00:00:00Z"
					}
				case "page":
					return body, http.Header{"Link": []string{`<https://example.com/?page=2>; rel="next"`}}
				case "utc":
					row["created_at"] = "2026-12-04T00:00:00Z"
				case "repeated":
					return workSearch(row, row), nil
				case "audit_limit":
					var pulls []map[string]any
					for i := range maxAuditPulls + 1 {
						pulls = append(pulls, workFixture(i+1, "open", false))
					}
					return workSearch(pulls...), nil
				}
				return body, nil
			})
			args := workInput
			if mode == "audit_limit" {
				args = auditInput
			}
			text, err := request.Call(t.Context(), WorkReportTool, json.RawMessage(args), workValid)
			if mode == "empty" {
				if err != nil || !strings.Contains(text, `"total":0`) || !strings.Contains(text, `"pulls":[]`) {
					t.Fatal(text, err)
				}
			} else if err == nil || text != "" {
				t.Fatal(text, err)
			}
		})
	}
}

func TestWorkAuditRefusesTruncationAndConflictingAuthors(t *testing.T) {
	for _, mode := range []string{"over_250", "identity_change", "untrusted_error", "missing_owner"} {
		t.Run(mode, func(t *testing.T) {
			c := workRequest(t, func(path string) (any, http.Header) {
				switch {
				case path == "/user":
					if mode == "missing_owner" {
						return map[string]int{"id": 0}, nil
					}
					return map[string]int{"id": 42}, nil
				case strings.HasPrefix(path, "/search/issues?"):
					return workSearch(workFixture(1, "open", false), workFixture(2, "open", false)), nil
				case strings.HasSuffix(path, "/pulls/1"):
					if mode == "over_250" {
						return workDetailFixture(1, 251, 251, "open"), nil
					}
					return workDetailFixture(1, 1, 9, "open"), nil
				case strings.HasSuffix(path, "/pulls/2"):
					return workDetailFixture(2, 1, 9, "open"), nil
				case strings.Contains(path, "/pulls/1/commits?"):
					return []any{workCommitFixture(9, 42, 1)}, nil
				case strings.Contains(path, "/pulls/2/commits?"):
					return []any{workCommitFixture(9, 37, 1)}, nil
				}
				t.Fatal(path)
				return nil, nil
			})
			if mode == "untrusted_error" {
				c = func(context.Context, string, string, http.Header, any) (int, http.Header, error) {
					return 403, nil, errors.New("private error")
				}
			}
			result, _, err := c.CallJSON(t.Context(), WorkReportTool, json.RawMessage(auditInput), workValid)
			if err == nil || len(result) != 0 || strings.Contains(err.Error(), "private") {
				t.Fatal(err, string(result))
			}
		})
	}
}
