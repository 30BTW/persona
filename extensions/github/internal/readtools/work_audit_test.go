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

const auditInput = `{"repo":"example-org/example-project","from":"2026-12-01","through":"2026-12-03","audit_commits":true}`

func exampleSHA(n int) string { return fmt.Sprintf("%040x", n) }

func workCommitFixture(n int, author int, parents int) map[string]any {
	var user any
	if author > 0 {
		user = map[string]any{"id": author, "login": "private-user"}
	}
	links := make([]map[string]string, parents)
	for i := range parents {
		links[i] = map[string]string{"sha": exampleSHA(10000 + n + i)}
	}
	return map[string]any{"sha": exampleSHA(n), "author": user, "parents": links,
		"committer": map[string]any{"id": 42}, "commit": map[string]any{"message": "private commit",
			"author": map[string]string{"name": "private name", "email": "me@example.com"}}}
}

func workDetailFixture(n, count, head int, state string) map[string]any {
	row := workFixture(n, state, false)
	row["id"] = 1000 + n // Issue and pull database identifiers can differ.
	row["head"] = map[string]string{"sha": exampleSHA(head)}
	row["base"] = map[string]any{"sha": exampleSHA(999), "repo": map[string]string{"full_name": workRepo}}
	row["commits"] = count
	row["merged"] = state == "merged"
	row["merged_at"] = row["pull_request"].(map[string]any)["merged_at"]
	return row
}

func TestWorkAuditCountsOriginalCommitsOnceAcrossBranches(t *testing.T) {
	request := workRequest(t, func(path string) (any, http.Header) {
		switch {
		case path == "/user":
			return map[string]int{"id": 42}, nil
		case strings.HasPrefix(path, "/search/issues?"):
			return workSearch(workFixture(3, "merged", false), workFixture(5, "open", false)), nil
		case path == "/repos/"+workRepo+"/pulls/3":
			return workDetailFixture(3, 4, 4, "merged"), nil
		case path == "/repos/"+workRepo+"/pulls/5":
			return workDetailFixture(5, 3, 6, "open"), nil
		case path == "/repos/"+workRepo+"/pulls/3/commits?per_page=100&page=1":
			return []any{workCommitFixture(1, 42, 0), workCommitFixture(2, 81, 1), workCommitFixture(3, 0, 1), workCommitFixture(4, 42, 2)}, nil
		case path == "/repos/"+workRepo+"/pulls/5/commits?per_page=100&page=1":
			return []any{workCommitFixture(1, 42, 0), workCommitFixture(5, 42, 1), workCommitFixture(6, 0, 2)}, nil
		}
		t.Fatalf("unexpected request %q", path)
		return nil, nil
	})
	data, found, err := request.CallJSON(t.Context(), WorkReportTool, json.RawMessage(auditInput), workValid)
	if err != nil || !found {
		t.Fatal(err)
	}
	for _, private := range []string{"private", "example.com", exampleSHA(1), "login", "author_id"} {
		if strings.Contains(string(data), private) {
			t.Fatal("private field escaped", private)
		}
	}
	var got workReport
	if err := json.Unmarshal(data, &got); err != nil || got.Commits == nil {
		t.Fatal(err, string(data))
	}
	c := got.Commits
	if c.Appearances != 7 || c.Shared != 1 || c.Unique != 6 || c.Owner != 3 || c.Other != 1 || c.Unlinked != 2 || c.Merges != 2 || c.OwnerNonMerge != 2 ||
		c.InMerged != 4 || c.OnlyUnmerged != 2 || c.InBoth != 1 {
		t.Fatal(c)
	}
	if got.Pulls[0].Commits.Unique != 4 || got.Pulls[0].Commits.Owner != 2 || got.Pulls[1].Commits.OwnerNonMerge != 2 {
		t.Fatal(got.Pulls)
	}
}

func TestWorkAuditWalksOnlyOriginalPathAndRechecksBranch(t *testing.T) {
	for _, mode := range []string{"stable", "head", "base", "number", "count", "repository", "truncated", "repeated", "missing_head", "bad_sha", "parents", "malformed_link", "author"} {
		t.Run(mode, func(t *testing.T) {
			details, pages := 0, 0
			request := workRequest(t, func(path string) (any, http.Header) {
				switch {
				case path == "/user":
					return map[string]int{"id": 42}, nil
				case strings.HasPrefix(path, "/search/issues?"):
					return workSearch(workFixture(2, "open", false)), nil
				case path == "/repos/"+workRepo+"/pulls/2":
					details++
					detail := workDetailFixture(2, 101, 101, "open")
					if details == 2 {
						switch mode {
						case "head":
							detail["head"] = map[string]string{"sha": exampleSHA(102)}
						case "base":
							detail["base"].(map[string]any)["sha"] = exampleSHA(3)
						case "number":
							detail["number"] = 3
						case "count":
							detail["commits"] = 102
						case "repository":
							detail["base"].(map[string]any)["repo"] = map[string]string{"full_name": "other/repository"}
						}
					}
					return detail, nil
				case path == "/repos/"+workRepo+"/pulls/2/commits?per_page=100&page=1":
					pages++
					batch := make([]map[string]any, 100)
					for i := range batch {
						batch[i] = workCommitFixture(i+1, 42, 1)
					}
					if mode == "truncated" {
						return batch[:90], nil
					}
					if mode == "malformed_link" {
						return batch, http.Header{"Link": []string{"nonsense"}}
					}
					return batch, http.Header{"Link": []string{`<https://example.com/unrelated?page=2>; rel="next", <https://example.com/unrelated?page=2>; rel="last"`}}
				case path == "/repos/"+workRepo+"/pulls/2/commits?per_page=100&page=2":
					pages++
					commit := workCommitFixture(101, 42, 1)
					switch mode {
					case "repeated":
						commit["sha"] = exampleSHA(1)
					case "missing_head":
						commit["sha"] = exampleSHA(202)
					case "bad_sha":
						commit["sha"] = "short"
					case "parents":
						delete(commit, "parents")
					case "author":
						commit["author"] = map[string]int{"id": -1}
					}
					return []any{commit}, nil
				}
				t.Fatal(path)
				return nil, nil
			})
			text, err := request.Call(t.Context(), WorkReportTool, json.RawMessage(auditInput), workValid)
			if mode == "stable" {
				if err != nil || pages != 2 || details != 2 || !strings.Contains(text, `"unique":101`) {
					t.Fatal(text, err, pages, details)
				}
			} else if err == nil || text != "" {
				t.Fatal("unverified result", text)
			}
		})
	}
}

func TestWorkAuditStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	request := workRequest(t, func(path string) (any, http.Header) {
		calls++
		if path == "/user" {
			return map[string]int{"id": 42}, nil
		}
		if strings.HasPrefix(path, "/search/issues?") {
			return workSearch(workFixture(3, "open", false)), nil
		}
		cancel()
		return workDetailFixture(3, 1, 1, "open"), nil
	})
	text, err := request.Call(ctx, WorkReportTool, json.RawMessage(auditInput), workValid)
	if !errors.Is(err, context.Canceled) || text != "" || calls != 3 {
		t.Fatal(err, text, calls)
	}
}
