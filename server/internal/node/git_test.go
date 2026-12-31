package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
)

type pullFixture struct {
	node  *Node
	seed  string
	local string
}

func newPullFixture(t *testing.T) pullFixture {
	t.Helper()
	base := t.TempDir()
	t.Setenv("HOME", base)
	t.Setenv("USERPROFILE", base) // os.UserHomeDir on Windows
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	remote, seed, local := filepath.Join(base, "remote.git"), filepath.Join(base, "seed"), filepath.Join(base, "local")
	runPullGit(t, base, "init", "--bare", "--initial-branch=main", remote)
	// Cloning the empty remote would put seed on the client's default branch
	// unless protocol v2 advertises the unborn HEAD, so seed starts on main itself.
	runPullGit(t, base, "init", "--initial-branch=main", seed)
	runPullGit(t, seed, "remote", "add", "origin", remote)
	f := pullFixture{node: &Node{home: base, state: newRecords()}, seed: seed, local: local}
	f.commit(t, seed, "app.txt", "first\n")
	runPullGit(t, seed, "push", "-u", "origin", "main")
	runPullGit(t, base, "clone", remote, local)
	return f
}

func runPullGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func (f pullFixture) commit(t *testing.T, dir, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, dir, "add", "--", name)
	runPullGit(t, dir, "commit", "-m", "Update sample file")
}

func (f pullFixture) upstreamCommit(t *testing.T) {
	t.Helper()
	f.commit(t, f.seed, "app.txt", "latest\n")
	runPullGit(t, f.seed, "push")
}

// Pure git.pull refusal, divergence, stash-preservation and timeout behavior lives in
// server/internal/node/workspace/gitops/git_pull_test.go. This test exercises the node RPC
// dispatch for git.pull end-to-end.
func TestGitPullFastForwardRPC(t *testing.T) {
	f := newPullFixture(t)
	f.upstreamCommit(t)
	params, _ := json.Marshal(map[string]string{"cwd": f.local})
	out, err := f.node.handle(context.Background(), "git.pull", params)
	if err != nil {
		t.Fatal(err)
	}
	result := out.(*gitops.GitPullResult)
	if !result.Updated || result.Status.Behind != 0 || result.Status.Ahead != 0 || len(result.Status.Commits) != 2 {
		t.Fatalf("status after pull: %+v", result)
	}
	if result.Status.Head.Hash != runPullGit(t, f.seed, "rev-parse", "HEAD") {
		t.Fatal("did not pull latest commit")
	}
}
