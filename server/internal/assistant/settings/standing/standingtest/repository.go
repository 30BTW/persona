// Package standingtest supplies repository fixtures for tests of the standing authorization owner.
//
//persona:layer testkit
package standingtest

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"github.com/nwverse/persona/server/internal/proto"
)

// RepositoryFixture describes a main clone, linked worktree and independent clone.
type RepositoryFixture struct {
	Main  string
	Tree  string
	Other string
}

// NewRepositoryFixture creates the repository topology used by directory-scope tests.
func NewRepositoryFixture(t *testing.T) RepositoryFixture {
	t.Helper()
	root := t.TempDir()
	f := RepositoryFixture{
		Main:  filepath.Join(root, "source"),
		Tree:  filepath.Join(root, "elsewhere", "worktree"),
		Other: filepath.Join(root, "source-copy"),
	}
	git := func(dir string, args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", dir}, args...)...)
		command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Example", "GIT_AUTHOR_EMAIL=dev@example.com",
			"GIT_COMMITTER_NAME=Example", "GIT_COMMITTER_EMAIL=dev@example.com")
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	git(root, "init", "--initial-branch=main", f.Main)
	if err := os.MkdirAll(filepath.Join(f.Main, "server"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.Main, "server", "app.txt"), []byte("example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(f.Main, "add", ".")
	git(f.Main, "commit", "-m", "Add example")
	git(f.Main, "remote", "add", "origin", "https://example.com/team/app.git")
	git(f.Main, "worktree", "add", "-b", "worker", f.Tree)
	git(root, "init", "--initial-branch=main", f.Other)
	git(f.Other, "remote", "add", "origin", "https://example.com/team/app.git")
	return f
}

// RepositoryIdentity reads the Git identity exposed to the node for cwd.
func RepositoryIdentity(t *testing.T, cwd string) proto.RepositoryIdentity {
	t.Helper()
	read := func(args ...string) string {
		command := exec.Command("git", append([]string{"-C", cwd}, args...)...)
		out, err := command.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	physical, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	root := read("rev-parse", "--show-toplevel")
	if root == "" {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, Cwd: physical}
	}
	common := read("rev-parse", "--git-common-dir")
	if !filepath.IsAbs(common) {
		common = filepath.Join(physical, common)
	}
	return proto.RepositoryIdentity{
		Version: 1, PathResolved: true, IsRepo: true, Cwd: physical,
		Root: root, CommonDir: filepath.Clean(common), Origin: read("config", "--get", "remote.origin.url"),
	}
}

// ScopeMatches checks one machine-scoped merge grant through the standing owner.
func ScopeMatches(t *testing.T, source standing.Source, scope, cwd string) bool {
	t.Helper()
	list := standing.StandingAuthorizations{Authorizations: []standing.StandingAuthorization{{
		ID: "sa_scope", MachineID: "box", Directory: scope, Actions: []string{"merge"},
		Conditions: []string{}, Reversible: true,
	}}}
	grants, err := standing.InDirectory(context.Background(), source, list, "box", cwd)
	if err != nil {
		t.Fatal(err)
	}
	return len(grants) == 1
}

// IdentityNode registers the verified git.status answer used by repository-scope tests.
func IdentityNode(t *testing.T, register func(string, func(string, json.RawMessage) (any, error))) {
	t.Helper()
	register("git.status", func(_ string, args json.RawMessage) (any, error) {
		var params struct {
			Cwd          string `json:"cwd"`
			IdentityOnly bool   `json:"identity_only"`
		}
		if err := json.Unmarshal(args, &params); err != nil {
			t.Fatal(err)
		}
		if !params.IdentityOnly {
			t.Fatal("authorization matching requested full status")
		}
		return RepositoryIdentity(t, params.Cwd), nil
	})
}

// CommitAnswerer records the grant committed by a standing approval.
type CommitAnswerer struct {
	Commits int
	GrantID string
}

// TaskAllows always permits the test task's actions.
func (a *CommitAnswerer) TaskAllows(context.Context, string) bool { return true }

// CommitStanding records the committed authorization identifier.
func (a *CommitAnswerer) CommitStanding(_ string, _ proto.Resolution, grantID, _, _, _ string) (time.Time, error) {
	a.Commits++
	a.GrantID = grantID
	return time.Now().UTC(), nil
}
