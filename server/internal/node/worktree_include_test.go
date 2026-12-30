//go:build !node_shard || node_extgate

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
)

func includeWrite(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func includeRead(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

// Every way the node makes a worktree brings the local files along: an Agent's own (git), "New worktree…" through
// herdr, and a reviewer's copy.
func TestNodeWorktreesGetLocalFiles(t *testing.T) {
	w := worktreeNode(t)
	ctx := context.Background()
	includeWrite(t, w.repo, ".gitignore", ".env\n")
	includeWrite(t, w.repo, localws.WorktreeIncludeFile, ".env\n")
	runPullGit(t, w.repo, "add", ".gitignore", localws.WorktreeIncludeFile)
	runPullGit(t, w.repo, "commit", "-m", "local files")
	includeWrite(t, w.repo, ".env", "TOKEN=1\n")

	a, err := w.n.worktreeAdd(ctx, "", w.repo, "", "env check")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(w.home, ".herdr", "worktrees", "proj", "feat-env")
	res, err := request(t, w.n, "worktree.create", map[string]any{"workspace_id": "w1", "branch": "feat/env", "path": dest})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := w.n.localWorkspace().SnapshotCheckout(ctx, nil, w.repo, "env review")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{a.Path, str(res["path"]), snap.Path} {
		if got := includeRead(p, ".env"); got != "TOKEN=1\n" {
			t.Errorf("%s: .env = %q", p, got)
		}
		if st := runPullGit(t, p, "status", "--porcelain"); strings.Contains(st, ".env") {
			t.Errorf("%s: status %q", p, st)
		}
	}
}
