package readonlycmd

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestRapidGitRemergeDiffAndDiffMergesGuard(t *testing.T) {
	cwd := t.TempDir()
	subs := []string{"range-diff", "log", "show", "diff-tree", "diff", "diff-index", "diff-files", "shortlog", "stash list", "stash show", "reflog"}
	remergeFlags := []string{
		"--remerge-diff",
		"--remerge",
		"--diff-merges=remerge",
		"--diff-merges remerge",
		"--diff-merges=r",
		"--diff-merges r",
		"--diff-merges=",
		"--diff-merges=unknown",
	}
	safeDiffMergeSubs := []string{"range-diff", "log", "show", "diff-tree"}
	safeModes := []string{"off", "none", "on", "first-parent", "1", "separate", "m", "combined", "c", "dense-combined", "cc"}

	rapid.Check(t, func(rt *rapid.T) {
		sub := rapid.SampledFrom(subs).Draw(rt, "sub")
		flag := rapid.SampledFrom(remergeFlags).Draw(rt, "remerge_flag")
		ref := rapid.SampledFrom([]string{"HEAD", "A...B", "origin/main..HEAD"}).Draw(rt, "ref")
		cmd := strings.Join([]string{"git", sub, flag, ref}, " ")
		raw, err := json.Marshal(map[string]string{"command": cmd})
		if err != nil {
			rt.Fatal(err)
		}
		if Safe(raw, cwd) || SafeCard(raw, cwd, false) || SafeForDispatch(raw, cwd) ||
			EvaluateForDispatch(raw, cwd, nil).Allowed || WorkspaceReadAt(raw, cwd, cwd, nil) {
			rt.Fatalf("readonlycmd allowed remerge/invalid diff-merges git command: %q", cmd)
		}

		safeSub := rapid.SampledFrom(safeDiffMergeSubs).Draw(rt, "safe_sub")
		mode := rapid.SampledFrom(safeModes).Draw(rt, "safe_mode")
		var modeFlag string
		if rapid.Bool().Draw(rt, "inline_eq") {
			modeFlag = "--diff-merges=" + mode
		} else {
			modeFlag = "--diff-merges " + mode
		}
		safeCmd := strings.Join([]string{"git", safeSub, modeFlag, ref}, " ")
		safeRaw, err := json.Marshal(map[string]string{"command": safeCmd})
		if err != nil {
			rt.Fatal(err)
		}
		if !Safe(safeRaw, cwd) || !EvaluateForDispatch(safeRaw, cwd, nil).Allowed {
			rt.Fatalf("readonlycmd rejected safe diff-merges git command: %q", safeCmd)
		}
	})
}
