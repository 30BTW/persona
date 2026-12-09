package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	oldHub   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	newHub   = "cccccccccccccccccccccccccccccccccccccccc"
	mergeSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func TestParseDeployedCommits(t *testing.T) {
	l := parseDeployedCommits(DeployedCommitsHeader + "\n# repo: Owner/Repo.git\n" +
		newHub + " feat: the newest (#12)\n" +
		mergeSHA + " Merge pull request #9 from someone/branch\n" +
		oldHub + " fix: an older one (#12)\n" +
		"not a line\n")
	if l == nil || l.repo != "owner/repo" || l.head != newHub || len(l.history) != 3 {
		t.Fatalf("%+v", l)
	}
	if l.prs[12] != (deploymentReceipt{sha: newHub}) || l.prs[9] != (deploymentReceipt{sha: mergeSHA}) || len(l.prs) != 2 {
		t.Fatalf("prs %+v", l.prs)
	}
	if !l.runs(newHub[:9]) || !l.runs(strings.ToUpper(newHub)) || l.runs(oldHub) || l.runs("cccc") {
		t.Fatal("runs")
	}
	for _, bad := range []string{"", "# repo: o/r\n" + newHub + " x (#1)\n", DeployedCommitsHeader + "\n" + newHub + " x (#1)\n",
		DeployedCommitsHeader + "\n# repo: o/r\n"} {
		if parseDeployedCommits(bad) != nil {
			t.Errorf("read %q as a file", bad)
		}
	}
}

func TestDeployedCommitsPRHeads(t *testing.T) {
	head, unlisted := strings.Repeat("d", 40), strings.Repeat("e", 40)
	l := parseDeployedCommits(DeployedCommitsHeader + "\n# repo: o/r\n# pr: 31 " + strings.ToUpper(head) + "\n# pr: #32 " + unlisted +
		"\n# pr: 9 " + oldHub + "\n# pr: x " + head + "\n" +
		newHub + " Merge branch 'fix/31-thing' into local\n" +
		head + " feat: the open PR's head\n" +
		mergeSHA + " Merge pull request #9 from someone/branch\n" +
		oldHub + " fix: an older one (#12)\n")
	if l == nil || l.head != newHub || len(l.history) != 4 {
		t.Fatalf("%+v", l)
	}
	if l.prs[31] != (deploymentReceipt{sha: head, byHead: true}) ||
		l.prs[9] != (deploymentReceipt{sha: mergeSHA}) || l.prs[12] != (deploymentReceipt{sha: oldHub}) || len(l.prs) != 3 {
		t.Fatalf("prs %+v", l.prs)
	}
}

func TestPruneStaleDeployedCommits(t *testing.T) {
	dir := t.TempDir()
	oldSHA := "1111111111111111111111111111111111111111"
	curSHA := "2222222222222222222222222222222222222222"
	stale := filepath.Join(dir, "stale.txt")
	matching := filepath.Join(dir, "matching.txt")
	other := filepath.Join(dir, "other.txt")
	target := filepath.Join(dir, "target.txt")
	link := filepath.Join(dir, "link.txt")
	for path, body := range map[string]string{
		stale:    DeployedCommitsHeader + "\n# repo: example/persona\n" + oldSHA + " fix: old (#1)\n",
		matching: DeployedCommitsHeader + "\n# repo: example/persona\n" + curSHA + " fix: current (#2)\n",
		other:    "not a deployed commits manifest\n",
		target:   DeployedCommitsHeader + "\n# repo: example/persona\n" + oldSHA + " fix: linked (#1)\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	paths := []string{stale, stale, matching, other, link, filepath.Join(dir, "missing.txt")}

	// Unknown or too-short head must not remove anything.
	if removed, err := PruneStaleDeployedCommits(paths, "short"); err != nil || len(removed) != 0 {
		t.Fatalf("short head: removed=%v err=%v", removed, err)
	}
	removed, err := PruneStaleDeployedCommits(paths, curSHA)
	if err != nil {
		t.Fatalf("PruneStaleDeployedCommits: %v", err)
	}
	if len(removed) != 1 || removed[0] != stale {
		t.Fatalf("removed = %v, want [%s]", removed, stale)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale file still present: %v", err)
	}
	for _, keep := range []string{matching, other, target, link} {
		if _, err := os.Lstat(keep); err != nil {
			t.Fatalf("expected %s to remain: %v", filepath.Base(keep), err)
		}
	}
}
