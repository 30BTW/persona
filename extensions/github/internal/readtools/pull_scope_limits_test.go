package readtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestScopeRejectsMixedSelectorsBeforeReading(t *testing.T) {
	const root = `"repo":"example-org/example-repo","number":17`
	f := newScopeFixture()
	for _, raw := range []string{
		"", `null`, `{}`, `[]`, reviewArgs + "{}", `{"repo":"../x","number":1}`,
		`{"repo":"example-org/example-repo","number":0}`,
		"{" + root + `,"number":18}`, "{" + root + `,"Number":18}`, "{" + root + `,"head":"bad"}`,
		"{" + root + `,"revision":null}`, "{" + root + `,"revision":""}`, "{" + root + `,"offset":1}`,
		"{" + root + `,"offset":-1}`, "{" + root + `,"offset":300}`, "{" + root + `,"offset":2.5}`,
		"{" + root + `,"path":"private"}`, "{" + root + `,"base":"other"}`,
		reviewArgs + strings.Repeat(" ", 2048),
	} {
		if text, err := f.serve(t).Call(t.Context(), PullScopeTool, json.RawMessage(raw), scopeRepo); !errors.Is(err, errScopeArgs) || text != "" {
			t.Fatalf("accepted invalid input: %q, %s %v", raw, text, err)
		}
	}
	if len(f.paths) > 0 {
		t.Fatal("invalid input reached GitHub", f.paths)
	}
}

func TestScopeDetectsMovedSnapshotsAndPaths(t *testing.T) {
	for _, tc := range []struct {
		name  string
		step  int
		key   string
		value any
	}{
		{"owner", 7, "id", testUser + 1},
		{"head", 6, "head", map[string]string{"sha": strings.Repeat("e", 40)}},
		{"totals", 6, "changed_files", 40},
		{"state", 6, "state", "closed"},
		{"branch", 5, "object", map[string]string{"type": "commit", "sha": ancestor}},
		{"identity", 6, "id", 928},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newScopeFixture()
			f.alter = func(_ string, step int, row map[string]any) {
				if step == tc.step {
					row[tc.key] = tc.value
				}
			}
			data, found, err := f.serve(t).CallJSON(t.Context(), PullScopeTool, json.RawMessage(reviewArgs), scopeRepo)
			if !found || data != nil || !errors.Is(err, errScopeChanged) {
				t.Fatal("returned mixed report", err)
			}
		})
	}
}

func TestScopeRejectsMismatchedRefOrComparison(t *testing.T) {
	for _, tc := range []struct {
		step  int
		key   string
		value any
	}{
		{2, "head", map[string]string{"sha": "123"}}, {2, "merged", nil}, {2, "state", "merged"},
		{2, "number", 18}, {2, "additions", -1}, {2, "changed_files", nil},
		{3, "ref", "refs/tags/release/red#1"}, {3, "object", map[string]string{"type": "tag", "sha": reviewed}},
		{4, "base_commit", map[string]string{"sha": ancestor}}, {4, "files", nil}, {4, "status", "behind"},
		{4, "status", "identical"}, {4, "merge_base_commit", map[string]string{"sha": ancestor}},
		{4, "ahead_by", 0}, {4, "behind_by", 1}, {4, "files", scopeFiles(301)},
	} {
		f := newScopeFixture()
		f.alter = func(_ string, step int, row map[string]any) {
			if step == tc.step {
				row[tc.key] = tc.value
			}
		}
		if text, err := f.serve(t).Call(t.Context(), PullScopeTool, json.RawMessage(reviewArgs), scopeRepo); !errors.Is(err, errScopeData) || text != "" {
			t.Fatalf("accepted %d %s: %s %v", tc.step, tc.key, text, err)
		}
	}
	for _, name := range []string{"../main", "release//v1", "/main", "release/.ref", "main.lock", "main?x", "branch\nname", "test\\name", "a..b", "@{x}", "bad\u202ename"} {
		f := newScopeFixture()
		f.pull["base"].(map[string]any)["ref"] = name
		if _, err := f.serve(t).Call(t.Context(), PullScopeTool, json.RawMessage(reviewArgs), scopeRepo); !errors.Is(err, errScopeData) || len(f.paths) != 2 {
			t.Fatalf("unsafe branch resolution for %q: %v", name, err)
		}
	}
}

func TestScopeRefusesInvalidIntegrationEvidence(t *testing.T) {
	for _, parents := range [][]string{nil, {"short"}, {reviewed, ancestor}, {reviewed, reviewed}, {reviewed, current, ancestor}, {strings.Repeat("d", 40)}} {
		f := newScopeFixture()
		f.integrate(parents...)
		if text, err := f.serve(t).Call(t.Context(), PullScopeTool, json.RawMessage(reviewArgs), scopeRepo); text != "" || !errors.Is(err, errScopeData) {
			t.Fatal(parents, err)
		}
	}
	for _, stats := range []any{nil, map[string]int{"total": 1}, map[string]int{"additions": 9, "deletions": 3, "total": 11},
		map[string]int{"additions": 9, "deletions": 5, "total": 14}} {
		f := newScopeFixture()
		f.integrate(reviewed, current)
		f.alter = func(_ string, step int, row map[string]any) {
			if step == 3 {
				row["stats"] = stats
			}
		}
		if _, err := f.serve(t).Call(t.Context(), PullScopeTool, json.RawMessage(reviewArgs), scopeRepo); !errors.Is(err, errScopeData) {
			t.Fatal(stats, err)
		}
	}
}

func TestScopeBudgetRedactionAndFailureRecovery(t *testing.T) {
	f := newScopeFixture()
	f.changes = scopeFiles(45)
	for i, c := range f.changes {
		c["filename"] = fmt.Sprintf("%02d/%s", i, strings.Repeat("<&>", 290))
		c["patch"] = "private-patch"
	}
	read := 0
	args := reviewArgs
	for {
		r := scopeResultFor(t, f, args)
		if len(r.Changes.Files) == 0 || r.Changes.Offset != read || !utf8.ValidString(r.text()) {
			t.Fatal("invalid page")
		}
		read += len(r.Changes.Files)
		if r.Changes.Next == 0 {
			break
		}
		if r.Changes.Next != read {
			t.Fatal("continuation skipped a path")
		}
		args = fmt.Sprintf(`{"repo":%q,"number":17,"offset":%d,"revision":%q}`, testRepo, read, r.Revision)
	}
	if read != len(f.changes) {
		t.Fatal("truncated list", read)
	}
	f = newScopeFixture()
	f.failure = "/repos/" + testRepo + "/git/ref/heads/release/red%231"
	if out, err := f.serve(t).Call(t.Context(), PullScopeTool, json.RawMessage(reviewArgs), scopeRepo); out != "" ||
		!errors.Is(err, errScopeRead) || strings.Contains(err.Error(), "private-response") {
		t.Fatal(out, err)
	}
}

func TestScopeStopsAfterCancellationAndRejectsDirtyRows(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := newScopeFixture()
	f.alter = func(_ string, n int, _ map[string]any) {
		if n == 3 {
			cancel()
		}
	}
	if text, err := f.serve(t).Call(ctx, PullScopeTool, json.RawMessage(reviewArgs), scopeRepo); !errors.Is(err, context.Canceled) || len(f.paths) != 3 || text != "" {
		t.Fatal(text, err)
	}
	for _, key := range []string{"filename", "additions", "deletions", "status", "previous_filename"} {
		f = newScopeFixture()
		f.changes[1][key] = map[string]any{"filename": "area/003.go", "additions": -1, "deletions": nil, "status": "bad", "previous_filename": "private-path"}[key]
		if _, err := f.serve(t).Call(t.Context(), PullScopeTool, json.RawMessage(reviewArgs), scopeRepo); !errors.Is(err, errScopeData) {
			t.Error(key, err)
		}
	}
	denied := Request(func(context.Context, string, string, http.Header, any) (int, http.Header, error) {
		return 401, nil, errors.New("private-transport")
	})
	if out, err := denied.Call(t.Context(), PullScopeTool, json.RawMessage(reviewArgs), scopeRepo); err == nil || out != "" || strings.Contains(err.Error(), "private") {
		t.Fatal("upstream error disclosed", err)
	}
}
