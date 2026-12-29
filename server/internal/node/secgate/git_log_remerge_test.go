package secgate

import (
	"encoding/json"
	"testing"

	"pgregory.net/rapid"
)

func TestCheckGitRangeDiffRejectsRemergeFlags(t *testing.T) {
	allowAll := func(string) bool { return true }
	denied := [][]string{
		{"--remerge-diff", "A...B"},
		{"--no-dual-color", "--remerge-diff", "A...B"},
		{"--diff-merges=remerge", "A...B"},
		{"--diff-merges", "remerge", "A...B"},
		{"--diff-merges=r", "A...B"},
		{"--diff-merges", "r", "A...B"},
		{"--diff-merges=unknown", "A...B"},
	}
	for _, args := range denied {
		if CheckGitLogShowDiff("range-diff", args, allowAll, allowAll) {
			t.Errorf("CheckGitLogShowDiff(range-diff, %q) = true, want false (remerge invokes external merge drivers)", args)
		}
	}

	allowed := [][]string{
		{"--no-dual-color", "--diff-merges", "first-parent", "A...B"},
		{"--diff-merges=combined", "A...B", "--", "src"},
	}
	for _, args := range allowed {
		if !CheckGitLogShowDiff("range-diff", args, allowAll, allowAll) {
			t.Errorf("CheckGitLogShowDiff(range-diff, %q) = false, want true", args)
		}
	}
}

func TestRapidGitLogShowDiffNeverAllowsRemerge(t *testing.T) {
	allowAll := func(string) bool { return true }
	subs := []string{"log", "show", "diff", "diff-tree", "diff-index", "diff-files", "range-diff", "shortlog", "stash-show"}
	remergeForms := [][]string{
		{"--remerge-diff"},
		{"--diff-merges=remerge"},
		{"--diff-merges", "remerge"},
		{"--diff-merges=r"},
		{"--diff-merges", "r"},
	}
	safePrefixFlags := [][]string{
		{},
		{"--stat"},
		{"--no-color"},
		{"--no-dual-color"},
	}
	rapid.Check(t, func(rt *rapid.T) {
		sub := rapid.SampledFrom(subs).Draw(rt, "sub")
		prefix := rapid.SampledFrom(safePrefixFlags).Draw(rt, "prefix")
		remerge := rapid.SampledFrom(remergeForms).Draw(rt, "remerge")
		ref := rapid.SampledFrom([]string{"HEAD", "A...B", "origin/main..HEAD"}).Draw(rt, "ref")

		args := make([]string, 0, len(prefix)+len(remerge)+1)
		args = append(args, prefix...)
		args = append(args, remerge...)
		args = append(args, ref)
		if CheckGitLogShowDiff(sub, args, allowAll, allowAll) {
			rt.Fatalf("CheckGitLogShowDiff(%q, %q) allowed remerge option", sub, args)
		}
	})
}

func TestEvaluateWithServerRejectsGitRangeDiffRemerge(t *testing.T) {
	cwd := t.TempDir()
	denied := []string{
		`git range-diff --remerge-diff A...B`,
		`git range-diff --no-dual-color --remerge-diff A...B`,
		`git range-diff --diff-merges remerge A...B`,
		`git range-diff --diff-merges=remerge A...B`,
		`git range-diff --diff-merges r A...B`,
		`git range-diff --diff-merges=r A...B`,
		`git range-diff --diff-merges=unknown A...B`,
	}
	for _, cmd := range denied {
		raw, err := json.Marshal(map[string]string{"command": cmd})
		if err != nil {
			t.Fatal(err)
		}
		if res := EvaluateWithServer("Bash", "", raw, cwd, nil); res.Allowed {
			t.Errorf("EvaluateWithServer(Bash, %q) allowed, want denied", cmd)
		}
	}

	allowed := []string{
		`git range-diff --diff-merges first-parent --no-dual-color A...B`,
		`git range-diff --diff-merges=combined A...B`,
	}
	for _, cmd := range allowed {
		raw, err := json.Marshal(map[string]string{"command": cmd})
		if err != nil {
			t.Fatal(err)
		}
		if res := EvaluateWithServer("Bash", "", raw, cwd, nil); !res.Allowed {
			t.Errorf("EvaluateWithServer(Bash, %q) denied (%+v), want allowed", cmd, res)
		}
	}
}
