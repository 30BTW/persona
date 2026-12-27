package mergetrain

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestMergeTrainStaysPure guards the queue projection against accidental IO and dependencies.
func TestMergeTrainStaysPure(t *testing.T) {
	allowed := []string{"cmp", "net/url", "slices", "strconv", "strings", "time"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("expected non-empty Go source files in mergetrain package")
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if !slices.Contains(allowed, p) {
				t.Errorf("%s imports %s: mergetrain package must stay pure (allowed: %v)", name, p, allowed)
			}
		}
	}
}

func TestProjectKeepsFIFOAcrossRepositories(t *testing.T) {
	at := time.Unix(100, 0)
	a := Entry{TodoID: "shared", RepoKey: "github.com/example/api", PRURL: "https://github.com/example/api/pull/9",
		QueuedAt: at, ChecksGreen: true}
	b := Entry{TodoID: "shared", RepoKey: a.RepoKey, PRURL: "https://github.com/example/api/pull/1",
		QueuedAt: at.Add(time.Second), Approved: true, ChecksGreen: true}
	c := Entry{TodoID: "other", RepoKey: "github.com/example/web", PRURL: "https://github.com/example/web/pull/210",
		QueuedAt: at.Add(2 * time.Second)}
	duplicate := b
	duplicate.TodoID = "duplicate"
	duplicate.QueuedAt = at.Add(3 * time.Second)
	entries := []Entry{c, b, duplicate, a}
	want := Project(entries)
	if len(want.Repos) != 2 || want.Repos[0].Head.PRURL != a.PRURL || want.Repos[0].Head.State != StateAwaitingApproval ||
		len(want.Repos[0].Queue) != 1 || want.Repos[0].Queue[0].PRURL != b.PRURL || want.Repos[0].Queue[0].State != StateQueued ||
		want.Repos[1].Head.PRURL != c.PRURL || want.Repos[1].Head.State != StateActive {
		t.Fatalf("unexpected queue projection: %+v", want.Repos)
	}
	slices.Reverse(entries)
	if got := Project(entries); !reflect.DeepEqual(got, want) {
		t.Fatalf("input order changed the queue: %+v", got.Repos)
	}
	if got, ok := Project([]Entry{b, c}).Head(a.RepoKey); !ok || got.PRURL != b.PRURL || got.State != StateActive {
		t.Fatalf("projected head after its predecessor left: %+v", got)
	}
}

func TestParsePRURLCanonicalIdentity(t *testing.T) {
	for _, tc := range []struct {
		raw, repo, canonical string
		number               int
	}{
		{"https://GitHub.com/Example/Repo/pull/10/files?x=1", "github.com/example/repo", "https://github.com/example/repo/pull/10", 10},
		{"https://gitlab.example.com/team/repo/merge_requests/3/", "gitlab.example.com/team/repo", "https://gitlab.example.com/team/repo/-/merge_requests/3", 3},
		{"https://github.com/org/merge_requests/pull/42", "github.com/org/merge_requests", "https://github.com/org/merge_requests/pull/42", 42},
		{"https://github.com/org/pull/pull/42", "github.com/org/pull", "https://github.com/org/pull/pull/42", 42},
		{"https://gitlab.example.com/org/merge_requests/app/merge_requests/7/diffs", "gitlab.example.com/org/merge_requests/app", "https://gitlab.example.com/org/merge_requests/app/-/merge_requests/7", 7},
		{"https://gitlab.example.com/org/pull/123/repo/-/merge_requests/9", "gitlab.example.com/org/pull/123/repo", "https://gitlab.example.com/org/pull/123/repo/-/merge_requests/9", 9},
		{"https://github.com:/Example/Repo/pull/10", "github.com/example/repo", "https://github.com/example/repo/pull/10", 10},
		{"http://github.com:80/Example/Repo/pull/10", "github.com/example/repo", "https://github.com/example/repo/pull/10", 10},
		{"https://[::1]:443/team/repo/pull/5", "[::1]/team/repo", "https://[::1]/team/repo/pull/5", 5},
		{"https://[::1]:8443/team/repo/pull/5", "[::1]:8443/team/repo", "https://[::1]:8443/team/repo/pull/5", 5},
	} {
		repo, number, url, ok := ParsePRURL(tc.raw)
		if !ok || repo != tc.repo || url != tc.canonical || number != tc.number {
			t.Errorf("ParsePRURL(%q) = %q, %d, %q, %v (want %q, %d, %q, true)", tc.raw, repo, number, url, ok, tc.repo, tc.number, tc.canonical)
		}
	}
	for _, url := range []string{
		"",
		"https://github.com/example/repo/issues/1",
		"https://github.com/example/repo/pull/0",
		"https://github.com/example/repo/pull/+42",
		"https://github.com/example/repo/pull/042",
		"https://github.com/solo/pull/42",
		"https://gitlab.example.com/org/-/merge_requests/7",
		"https://github.com/org/../repo/pull/42",
		"https://github.com/org//repo/pull/42",
	} {
		if repo, n, canon, ok := ParsePRURL(url); ok {
			t.Errorf("matched non-PR URL %q as (%q, %d, %q)", url, repo, n, canon)
		}
	}
}

func TestRapidParsePRURLIdempotentAndDelimiterSafe(t *testing.T) {
	segGen := rapid.OneOf(
		rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}`),
		rapid.SampledFrom([]string{"pull", "merge_requests", "issues"}),
	)
	rapid.Check(t, func(rt *rapid.T) {
		nSegs := rapid.IntRange(2, 4).Draw(rt, "n_segs")
		segs := make([]string, nSegs)
		for i := range segs {
			segs[i] = segGen.Draw(rt, "seg")
		}
		repoPath := strings.Join(segs, "/")
		num := rapid.IntRange(1, 99999).Draw(rt, "num")
		isGitLab := rapid.Bool().Draw(rt, "gitlab")
		var raw, wantCanon, wantRepo string
		if isGitLab {
			legacy := rapid.Bool().Draw(rt, "legacy")
			mid := "/-/merge_requests/"
			if legacy {
				mid = "/merge_requests/"
			}
			raw = "https://GitLab.Example.Com/" + repoPath + mid + strconv.Itoa(num) + "/diffs?view=inline"
			wantRepo = "gitlab.example.com/" + repoPath
			wantCanon = "https://gitlab.example.com/" + repoPath + "/-/merge_requests/" + strconv.Itoa(num)
		} else {
			raw = "http://GitHub.com:80/" + repoPath + "/pull/" + strconv.Itoa(num) + "/files"
			wantRepo = "github.com/" + repoPath
			wantCanon = "https://github.com/" + repoPath + "/pull/" + strconv.Itoa(num)
		}
		gotRepo, gotNum, gotCanon, ok := ParsePRURL(raw)
		if !ok || gotRepo != wantRepo || gotNum != num || gotCanon != wantCanon {
			rt.Fatalf("ParsePRURL(%q) = (%q, %d, %q, %v), want (%q, %d, %q, true)",
				raw, gotRepo, gotNum, gotCanon, ok, wantRepo, num, wantCanon)
		}
		// Idempotent on canonical output.
		r2, n2, c2, ok2 := ParsePRURL(gotCanon)
		if !ok2 || r2 != gotRepo || n2 != gotNum || c2 != gotCanon {
			rt.Fatalf("ParsePRURL not idempotent on %q: got (%q, %d, %q, %v)", gotCanon, r2, n2, c2, ok2)
		}
	})
}
