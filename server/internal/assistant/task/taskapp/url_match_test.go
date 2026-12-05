package taskapp_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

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
