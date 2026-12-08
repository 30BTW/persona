package update

import (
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
