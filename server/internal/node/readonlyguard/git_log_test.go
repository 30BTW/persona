package readonlyguard

import "testing"

func TestCheckGitLogShowDiffShortlogFlags(t *testing.T) {
	allowSafe := func(s string) bool { return s != ".env" && s != "/etc/passwd" }

	allowed := []struct {
		name string
		sub  string
		args []string
	}{
		{"shortlog -sn", "shortlog", []string{"-sn"}},
		{"shortlog -sne HEAD", "shortlog", []string{"-sne", "HEAD"}},
		{"shortlog -ns range", "shortlog", []string{"-ns", "HEAD~5..HEAD"}},
		{"shortlog -s -n", "shortlog", []string{"-s", "-n"}},
		{"shortlog -s --committer", "shortlog", []string{"-s", "--committer"}},
		{"shortlog --committer -sn HEAD", "shortlog", []string{"--committer", "-sn", "HEAD"}},
		{"shortlog negations", "shortlog", []string{"--no-numbered", "--no-committer", "--no-summary", "--no-email", "--no-group", "HEAD"}},
		{"shortlog --group inline and space", "shortlog", []string{"--group=committer", "--group", "trailer:Signed-off-by", "-s"}},
		{"shortlog -w default", "shortlog", []string{"-w", "HEAD"}},
		{"shortlog -w width and indents", "shortlog", []string{"-w80,6,9", "HEAD"}},
		{"shortlog -sw80", "shortlog", []string{"-sw80", "HEAD"}},
		{"log -n digits", "log", []string{"-n", "5", "--committer", "Alice"}},
		{"log -n5 inline", "log", []string{"-n5", "--committer=Alice"}},
		{"diff -wb boolean w", "diff", []string{"-wb", "HEAD~1", "HEAD"}},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if !CheckGitLogShowDiff(tc.sub, tc.args, allowSafe, allowSafe) {
				t.Fatalf("CheckGitLogShowDiff(%q, %q) = false, want true", tc.sub, tc.args)
			}
		})
	}

	rejected := []struct {
		name string
		sub  string
		args []string
	}{
		{"shortlog --committer inline value", "shortlog", []string{"--committer=Alice"}},
		{"shortlog --committer followed by --output", "shortlog", []string{"--committer", "--output=/tmp/out"}},
		{"shortlog --committer followed by secret", "shortlog", []string{"--committer", ".env"}},
		{"shortlog -sn followed by secret", "shortlog", []string{"-sn", "--", ".env"}},
		{"shortlog --group empty inline", "shortlog", []string{"--group="}},
		{"shortlog --group missing value", "shortlog", []string{"--group"}},
		{"shortlog -w non-numeric", "shortlog", []string{"-wfoo"}},
		{"shortlog -w too many commas", "shortlog", []string{"-w80,6,9,1"}},
		{"shortlog --no-numbered inline value", "shortlog", []string{"--no-numbered=1"}},
		{"log -n missing count", "log", []string{"-n"}},
		{"log -ne non-numeric", "log", []string{"-ne", "HEAD"}},
		{"log --committer missing value", "log", []string{"--committer"}},
		{"log --group scoped to shortlog", "log", []string{"--group=author"}},
		{"diff --no-committer scoped to shortlog", "diff", []string{"--no-committer"}},
		{"nil callback fails closed", "shortlog", []string{"-sn"}},
	}
	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			op := allowSafe
			if tc.name == "nil callback fails closed" {
				op = nil
			}
			if CheckGitLogShowDiff(tc.sub, tc.args, allowSafe, op) {
				t.Fatalf("CheckGitLogShowDiff(%q, %q) = true, want false", tc.sub, tc.args)
			}
		})
	}
}

func TestGitGlobalFlagsAndVersion(t *testing.T) {
	for _, flag := range []string{
		"--no-pager", "-P", "--literal-pathspecs", "--no-literal-pathspecs",
		"--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs",
		"--no-optional-locks", "--bare", "--no-replace-objects",
		"--no-lazy-fetch", "--no-advice",
	} {
		if !IsReadOnlyGitGlobalFlag(flag) {
			t.Fatalf("IsReadOnlyGitGlobalFlag(%q) = false, want true", flag)
		}
	}
	for _, flag := range []string{"-c", "--config-env", "--git-dir", "--work-tree", "--exec-path", "-v"} {
		if IsReadOnlyGitGlobalFlag(flag) {
			t.Fatalf("IsReadOnlyGitGlobalFlag(%q) = true, want false", flag)
		}
	}
	if !CheckGitVersion(nil) || !CheckGitVersion([]string{"--build-options"}) {
		t.Fatal("expected git version and git version --build-options to be allowed")
	}
	if CheckGitVersion([]string{"--extra"}) || CheckGitVersion([]string{"--build-options", "--extra"}) {
		t.Fatal("expected unexpected git version arguments to be rejected")
	}
}

func TestCheckGitRangeDiffFlags(t *testing.T) {
	allowSafe := func(s string) bool { return s != ".env" }
	allowed := [][]string{
		{"origin/main..old", "origin/main..new"},
		{"--dual-color", "--creation-factor=60", "A...B"},
		{"--creation-factor", "60", "--left-only", "A..B", "C..D"},
		{"--no-dual-color", "--diff-merges", "remerge", "--remerge-diff", "A...B"},
		{"--diff-merges=remerge", "A...B", "--", "src"},
	}
	for _, args := range allowed {
		if !CheckGitLogShowDiff("range-diff", args, allowSafe, allowSafe) {
			t.Errorf("CheckGitLogShowDiff(range-diff, %q) = false, want true", args)
		}
	}
	refused := []struct {
		sub  string
		args []string
	}{
		{"range-diff", []string{"--output=/tmp/out", "A...B"}},
		{"range-diff", []string{"--ext-diff", "A...B"}},
		{"range-diff", []string{"--dual-color=1", "A...B"}},
		{"range-diff", []string{"--creation-factor=abc", "A...B"}},
		{"range-diff", []string{"--creation-factor"}},
		{"range-diff", []string{"--diff-merges"}},
		{"range-diff", []string{"--diff-merges=", "A...B"}},
		{"range-diff", []string{"A...B", "--", ".env"}},
		{"diff", []string{"--dual-color", "HEAD"}},
		{"diff", []string{"--creation-factor=60", "HEAD"}},
		{"log", []string{"--remerge-diff", "HEAD"}},
	}
	for _, tc := range refused {
		if CheckGitLogShowDiff(tc.sub, tc.args, allowSafe, allowSafe) {
			t.Errorf("CheckGitLogShowDiff(%q, %q) = true, want false", tc.sub, tc.args)
		}
	}
}
