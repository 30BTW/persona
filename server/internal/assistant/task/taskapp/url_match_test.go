package taskapp_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

func TestInboxTaskRefsKeepKindOffGitHub(t *testing.T) {
	refs := taskapp.InboxRefs("https://git.example.com/example/project/pull/7 https://github.com/Example/Project/issues/7", false)
	if len(refs) != 2 || refs[0] != "git.example.com/example/project/pull/7" || refs[1] != "github.com/example/project#7" {
		t.Fatalf("refs %v", refs)
	}
	if got := taskapp.InboxBareRefs("#12, (#13) a#14 x/y#15 https://h/p#16 &#17;"); len(got) != 2 || got[0] != 12 || got[1] != 13 {
		t.Fatalf("bare %v", got)
	}
}

func TestInboxTaskIndexReusesMatchItemWithCurrentCloses(t *testing.T) {
	const repo = "example/project"
	const base = "https://github.com/" + repo
	idx := taskapp.NewInboxTaskIndex()
	idx.Add(taskapp.NewMatchTask("first-pr", base+"/pull/40", nil, "", "", nil), nil)
	idx.Add(taskapp.NewMatchTask("second-pr", base+"/pull/41", nil, "", "", nil), nil)
	idx.Add(taskapp.NewMatchTask("prose", "", nil, "", "Follow "+repo+"#8", nil), nil)

	pr := taskapp.NewMatchItem("See "+base+"/issues/8", repo, 40, base+"/pull/40/files")
	if got := idx.Match(pr, nil); got != "first-pr" {
		t.Errorf("direct PR match = %q, want first-pr", got)
	}
	prose := taskapp.NewMatchItem("See "+repo+"#8", repo, 7, "")
	issue := taskapp.NewMatchItem(base+"/issues/7", repo, 7, base+"/issues/7")
	for _, tc := range []struct {
		closingPR uint64
		want      string
	}{{40, "first-pr"}, {41, "second-pr"}} {
		closes := map[string][]uint64{taskapp.GitHubRef(repo, 7): {tc.closingPR}}
		if got := idx.Match(prose, closes); got != "prose" {
			t.Errorf("prose match = %q, want prose", got)
		}
		if got := idx.Match(issue, closes); got != tc.want {
			t.Errorf("closing PR %d matched %q, want %q", tc.closingPR, got, tc.want)
		}
	}
}

func TestNormalizeTaskLinkURLMultiHost(t *testing.T) {
	cases := []struct {
		raw      string
		wantURL  string
		wantKind string
		wantOK   bool
	}{
		{
			raw:      "https://git.example.com/Team/App/merge_requests/881?tab=diff#note_12",
			wantURL:  "https://git.example.com/team/app/merge_requests/881",
			wantKind: "pull_request",
			wantOK:   true,
		},
		{
			raw:      "https://git.example.com/Org/Sub/App/merge_requests/881/commits/abcdef)",
			wantURL:  "https://git.example.com/org/sub/app/merge_requests/881",
			wantKind: "pull_request",
			wantOK:   true,
		},
		{
			raw:      "https://gitlab.com/Group/Sub/App/merge_requests/42/diffs#note_9",
			wantURL:  "https://gitlab.com/group/sub/app/-/merge_requests/42",
			wantKind: "pull_request",
			wantOK:   true,
		},
		{
			raw:      "https://gitlab.example.com/Group/App/-/merge_requests/19/pipelines",
			wantURL:  "https://gitlab.example.com/group/app/-/merge_requests/19",
			wantKind: "pull_request",
			wantOK:   true,
		},
		{
			raw:      "https://codeberg.org/Owner/Repo/pulls/12/files",
			wantURL:  "https://codeberg.org/owner/repo/pulls/12",
			wantKind: "pull_request",
			wantOK:   true,
		},
		{
			raw:      "https://bitbucket.org/Workspace/Repo/pull-requests/9/diff",
			wantURL:  "https://bitbucket.org/workspace/repo/pull-requests/9",
			wantKind: "pull_request",
			wantOK:   true,
		},
		{
			raw:      "https://git.example.com/Org/Team/App/issues/55#note_1",
			wantURL:  "https://git.example.com/org/team/app/issues/55",
			wantKind: "issue",
			wantOK:   true,
		},
		{
			raw:    "https://github.com/owner/repo/merge_requests/7",
			wantOK: false,
		},
		{
			raw:    "https://user:pass@git.example.com/team/app/merge_requests/7",
			wantOK: false,
		},
	}
	for _, tc := range cases {
		gotURL, gotKind, gotOK := taskapp.NormalizeTaskLinkURL(tc.raw)
		if gotOK != tc.wantOK || gotURL != tc.wantURL || gotKind != tc.wantKind {
			t.Errorf("NormalizeTaskLinkURL(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.raw, gotURL, gotKind, gotOK, tc.wantURL, tc.wantKind, tc.wantOK)
		}
	}
}

func TestInboxLinkRefAndNormalizePRURLGitLabMR(t *testing.T) {
	refCases := []struct {
		raw      string
		wantRef  string
		wantKind string
	}{
		{
			raw:      "https://gitlab.example.com/Group/Sub/Project/-/merge_requests/42",
			wantRef:  "https://gitlab.example.com/group/sub/project/-/merge_requests/42",
			wantKind: "pull_request",
		},
		{
			raw:      "https://gitlab.example.com/Group/Sub/Project/-/merge_requests/42/diffs?view=parallel#note_99",
			wantRef:  "https://gitlab.example.com/group/sub/project/-/merge_requests/42",
			wantKind: "pull_request",
		},
		{
			raw:      "https://gitlab.example.com/Group/Sub/Project/-/merge_requests/42/commits/",
			wantRef:  "https://gitlab.example.com/group/sub/project/-/merge_requests/42",
			wantKind: "pull_request",
		},
		{
			raw:      "https://gitlab.example.com/Group/Sub/Project/-/merge_requests/42/pipelines",
			wantRef:  "https://gitlab.example.com/group/sub/project/-/merge_requests/42",
			wantKind: "pull_request",
		},
		{
			raw:      "https://gitlab.example.com/Group/Sub/Project/-/merge_requests/42/notes",
			wantRef:  "https://gitlab.example.com/group/sub/project/-/merge_requests/42",
			wantKind: "pull_request",
		},
		{
			raw:      "https://gitlab.com/Group/Sub/Project/merge_requests/77/diffs#note_1",
			wantRef:  "https://gitlab.com/group/sub/project/-/merge_requests/77",
			wantKind: "pull_request",
		},
		{
			raw:      "https://www.gitlab.com/Group/Project/-/merge_requests/15/overview",
			wantRef:  "https://gitlab.com/group/project/-/merge_requests/15",
			wantKind: "pull_request",
		},
		{
			raw:      "https://gitlab.example.com/Group/Project/-/issues/88?state=opened#note_3",
			wantRef:  "https://gitlab.example.com/group/project/-/issues/88",
			wantKind: "issue",
		},
		{
			raw:      "https://github.com/Owner/Repo/pull/123/files",
			wantRef:  "github.com/owner/repo#123",
			wantKind: "pull_request",
		},
		{
			raw:      "https://user:secret@gitlab.example.com/group/project/-/merge_requests/42",
			wantRef:  "",
			wantKind: "",
		},
	}
	for _, tc := range refCases {
		gotRef, gotKind := taskapp.InboxLinkRef(tc.raw)
		if gotRef != tc.wantRef || gotKind != tc.wantKind {
			t.Errorf("InboxLinkRef(%q) = (%q, %q), want (%q, %q)", tc.raw, gotRef, gotKind, tc.wantRef, tc.wantKind)
		}
	}

	// Verify InboxRefs extracts identical canonical refs from prose containing GitLab MR subpaths.
	prose := "Please check https://gitlab.example.com/Group/Sub/Project/-/merge_requests/42/diffs#note_9 and https://gitlab.example.com/Group/Project/-/issues/88."
	allRefs := taskapp.InboxRefs(prose, false)
	if len(allRefs) != 2 ||
		allRefs[0] != "https://gitlab.example.com/group/sub/project/-/merge_requests/42" ||
		allRefs[1] != "https://gitlab.example.com/group/project/-/issues/88" {
		t.Fatalf("InboxRefs(all) = %v", allRefs)
	}
	issueRefs := taskapp.InboxRefs(prose, true)
	if len(issueRefs) != 1 || issueRefs[0] != "https://gitlab.example.com/group/project/-/issues/88" {
		t.Fatalf("InboxRefs(issuesOnly) = %v", issueRefs)
	}

	// Verify NormalizePRURL matches canonical GitLab MR URLs across subpaths, legacy gitlab.com paths, and casing.
	pairs := [][2]string{
		{
			"https://gitlab.example.com/Group/Sub/Project/-/merge_requests/42/diffs?view=inline#note_1",
			"https://gitlab.example.com/group/sub/project/-/merge_requests/42",
		},
		{
			"https://gitlab.com/Group/Project/merge_requests/9/commits",
			"https://gitlab.com/group/project/-/merge_requests/9/",
		},
		{
			"https://www.gitlab.com/Group/Project/-/merge_requests/9/pipelines",
			"https://gitlab.com/group/project/-/merge_requests/9",
		},
		{
			"https://github.com/Owner/Repo/pull/5/files?w=1",
			"https://github.com/owner/repo/pull/5/",
		},
		{
			"https://custom.example.test/reviews/99?tab=1#top",
			"https://custom.example.test/reviews/99/",
		},
	}
	for _, p := range pairs {
		a, b := taskapp.NormalizePRURL(p[0]), taskapp.NormalizePRURL(p[1])
		if a == "" || a != b {
			t.Errorf("NormalizePRURL mismatch: %q -> %q vs %q -> %q", p[0], a, p[1], b)
		}
	}
}

// PRObjectURL keeps a page below a PR distinct from the PR, where NormalizePRURL folds it in: a park's evidence must name
// the PR itself (#24499).
func TestPRObjectURLKeepsPagesBelowThePR(t *testing.T) {
	for _, c := range []struct{ raw, object, normalized string }{
		{"https://github.com/Example/App/pull/12/", "https://github.com/example/app/pull/12", "https://github.com/example/app/pull/12"},
		{" https://github.com/example/app/pull/12?w=1#top ", "https://github.com/example/app/pull/12", "https://github.com/example/app/pull/12"},
		{"https://github.com/example/app/pull/12/files", "https://github.com/example/app/pull/12/files", "https://github.com/example/app/pull/12"},
		{"https://example.org/releases/next/", "https://example.org/releases/next", "https://example.org/releases/next"},
	} {
		if got := taskapp.PRObjectURL(c.raw); got != c.object {
			t.Errorf("PRObjectURL(%q) = %q, want %q", c.raw, got, c.object)
		}
		if got := taskapp.NormalizePRURL(c.raw); got != c.normalized {
			t.Errorf("NormalizePRURL(%q) = %q, want %q", c.raw, got, c.normalized)
		}
	}
}
