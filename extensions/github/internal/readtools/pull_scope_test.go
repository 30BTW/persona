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

type scopeFixture struct {
	pull         map[string]any
	live, merged string
	relation     string
	common       string
	parents      []string
	changes      []map[string]any
	paths        []string
	alter        func(string, int, map[string]any)
	failure      string
}

func scopeFiles(n int) []map[string]any {
	files := make([]map[string]any, n)
	for i := range n {
		files[i] = map[string]any{"filename": fmt.Sprintf("area/%03d.go", n-i), "status": "modified", "additions": 3, "deletions": 1, "patch": "private-patch"}
	}
	return files
}

func newScopeFixture() *scopeFixture {
	return &scopeFixture{
		pull: map[string]any{
			"id": 913, "number": 17, "state": "open", "merged": false, "draft": false,
			"head":          map[string]any{"sha": current, "label": "private-source"},
			"base":          map[string]any{"ref": "release/red#1", "sha": ancestor, "repo": map[string]any{"full_name": testRepo}},
			"changed_files": 90, "additions": 400, "deletions": 140,
			"title": "private-title", "body": "private-body", "merge_commit_sha": strings.Repeat("f", 40),
		},
		live: reviewed, relation: "ahead", common: reviewed, changes: scopeFiles(3),
	}
}

func (f *scopeFixture) integrate(parents ...string) {
	f.merged = strings.Repeat("d", 40)
	f.parents = parents
	f.pull["merged"], f.pull["state"], f.pull["merge_commit_sha"] = true, "closed", f.merged
}

func (f *scopeFixture) serve(t *testing.T) Request {
	t.Helper()
	return func(ctx context.Context, method, path string, headers http.Header, out any) (int, http.Header, error) {
		if method != "GET" || len(headers) != 0 || ctx.Err() != nil {
			t.Fatal("unexpected operation", method)
		}
		f.paths = append(f.paths, path)
		if path == f.failure {
			return 403, nil, errors.New("private-response")
		}
		tip := current
		if f.merged != "" {
			tip = f.merged
		}
		var response map[string]any
		switch path {
		case "/user":
			response = map[string]any{"id": testUser, "login": "private-login"}
		case reviewBase:
			response = f.pull
		case "/repos/" + testRepo + "/git/ref/heads/release/red%231":
			response = map[string]any{"ref": "refs/heads/release/red#1", "object": map[string]any{"type": "commit", "sha": f.live}}
		case "/repos/" + testRepo + "/commits/" + f.merged + "?per_page=1&page=1":
			var parents []map[string]string
			for _, sha := range f.parents {
				parents = append(parents, map[string]string{"sha": sha})
			}
			response = map[string]any{"sha": f.merged, "parents": parents, "stats": map[string]int{"additions": 9, "deletions": 3, "total": 12}}
		case "/repos/" + testRepo + "/compare/" + f.live + "..." + tip + "?per_page=1&page=1":
			ahead, behind := 2, 0
			switch f.relation {
			case "diverged":
				behind = 3
			case "behind":
				ahead, behind = 0, 4
			}
			if len(f.parents) == 1 {
				ahead = 1
			}
			response = map[string]any{"status": f.relation, "base_commit": map[string]string{"sha": f.live},
				"merge_base_commit": map[string]string{"sha": f.common}, "ahead_by": ahead, "behind_by": behind, "files": f.changes}
		default:
			t.Fatalf("unexpected path %s", path)
		}
		if f.alter != nil {
			f.alter(path, len(f.paths), response)
		}
		raw, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		return 200, nil, json.Unmarshal(raw, out)
	}
}

func scopeRepo(s string) bool { return s == testRepo }

func scopeResultFor(t *testing.T, f *scopeFixture, args string) pullScope {
	t.Helper()
	text, err := f.serve(t).Call(t.Context(), PullScopeTool, json.RawMessage(args), scopeRepo)
	if err != nil || strings.Contains(text, "private-") || strings.Contains(text, "patch") || len(text) > maxReviewAnswerBytes {
		t.Fatal(err, text)
	}
	var result pullScope
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPullScopeResolvesLiveTargetAndSeparatesCounts(t *testing.T) {
	f := newScopeFixture()
	f.changes[0]["status"], f.changes[0]["previous_filename"] = "renamed", "old/file.go"
	r := scopeResultFor(t, f, reviewArgs)
	if r.Scope != "current_base" || r.Base != reviewed || r.ReportedBase != ancestor || r.Head != current || r.Tip != current ||
		r.Common != reviewed || r.Relation != "ahead" || r.Comparison != "different_totals" || r.Delta == nil ||
		r.Delta.Files != -87 || r.Delta.Additions != -391 || r.Delta.Deletions != -137 || len(r.Revision) != 64 ||
		!r.Changes.Complete || r.Changes.Observed != 3 || len(r.Changes.Files) != 3 || r.Changes.Files[2].Previous != "old/file.go" {
		t.Fatalf("incorrect live projection: %+v", r)
	}
	paths := []string{"/user", reviewBase, "/repos/" + testRepo + "/git/ref/heads/release/red%231",
		"/repos/" + testRepo + "/compare/" + reviewed + "..." + current + "?per_page=1&page=1",
		"/repos/" + testRepo + "/git/ref/heads/release/red%231", reviewBase, "/user"}
	if !slices.Equal(f.paths, paths) {
		t.Fatal(f.paths)
	}
	raw, found, err := f.serve(t).CallJSON(t.Context(), PullScopeTool, json.RawMessage(reviewArgs), scopeRepo)
	var fromCatalog pullScope
	if err != nil || !found || json.Unmarshal(raw, &fromCatalog) != nil || !reflect.DeepEqual(r, fromCatalog) {
		t.Fatal("catalog drift", err)
	}
}

func TestPullScopeHandlesAncestorRelationsWithoutInventingWork(t *testing.T) {
	f := newScopeFixture()
	f.relation, f.common = "diverged", ancestor
	f.pull["changed_files"], f.pull["additions"], f.pull["deletions"] = 3, 9, 3
	r := scopeResultFor(t, f, reviewArgs)
	if r.Comparison != "same_totals" || r.Common != ancestor || r.Base == r.Common || r.Ahead != 2 || r.Behind != 3 {
		t.Fatal(r)
	}
	f = newScopeFixture()
	f.relation, f.common, f.changes = "behind", current, scopeFiles(0)
	r = scopeResultFor(t, f, reviewArgs)
	if r.Comparison != "different_totals" || r.Changes.Observed != 0 || !r.Changes.Complete {
		t.Fatal(r)
	}
	f = newScopeFixture()
	f.live = current
	r = scopeResultFor(t, f, reviewArgs)
	if r.Relation != "identical" || r.Common != current || r.Changes.Observed != 0 || len(f.paths) != 6 {
		t.Fatal(r, f.paths)
	}
}

func TestMergedPullScopeNeverAttributesARebasedTipToTheWholeRequest(t *testing.T) {
	for _, tc := range []struct {
		parents           []string
		scope, comparison string
	}{
		{[]string{reviewed, current}, "merge_first_parent", "different_totals"},
		{[]string{reviewed}, "integration_commit_only", "commit_only"},
	} {
		f := newScopeFixture()
		f.integrate(tc.parents...)
		r := scopeResultFor(t, f, reviewArgs)
		if r.Scope != tc.scope || r.Comparison != tc.comparison || r.Tip != f.merged || r.Head != current ||
			r.Base != reviewed || r.State != "merged" || r.Changes.Additions != 9 || r.Changes.Deletions != 3 ||
			(r.Delta == nil) != (len(tc.parents) == 1) {
			t.Fatal(r)
		}
		for _, path := range f.paths {
			if strings.Contains(path, "/git/ref/") {
				t.Fatal("historical comparison used current target")
			}
		}
	}
}

func TestPullScopeFileLimitAndContinuationPins(t *testing.T) {
	f := newScopeFixture()
	f.changes = scopeFiles(compareFileLimit)
	f.pull["changed_files"], f.pull["additions"], f.pull["deletions"] = 300, 900, 300
	r := scopeResultFor(t, f, reviewArgs)
	if r.Comparison != "file_limit" || r.Delta != nil || r.Changes.Complete || r.Changes.Observed != 300 ||
		len(r.Changes.Files) != filesPerAnswer || r.Changes.Next != filesPerAnswer || r.Changes.Files[0].Path != "area/001.go" {
		t.Fatal(r)
	}
	args := fmt.Sprintf(`{"repo":%q,"number":17,"offset":%d,"revision":%q}`, testRepo, r.Changes.Next, r.Revision)
	slices.Reverse(f.changes)
	next := scopeResultFor(t, f, args)
	if next.Changes.Files[0].Path != "area/031.go" || next.Revision != r.Revision {
		t.Fatal("changed order invalidated identical evidence")
	}
	f.changes[0]["filename"] = "another.go"
	if text, err := f.serve(t).Call(t.Context(), PullScopeTool, json.RawMessage(args), scopeRepo); !errors.Is(err, errScopeChanged) || text != "" {
		t.Fatal("unrelated page changed without invalidating continuation", err)
	}
}
