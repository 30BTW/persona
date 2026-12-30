package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

// A reviewer's copy (#2173): the agent's HEAD detached, with its staged, unstaged and untracked change, under the
// repository's checkouts directory; what the reviewer does there never reaches the agent's tree, and the copy is one
// worktree.remove takes away (forced: it carries the change).
func TestWorktreeSnapshot(t *testing.T) {
	repo := portRepo(t)
	home := filepath.Dir(repo)
	svc := New(new(State), home, filepath.Join(home, ".persona"), nil, false, testHost{})
	ctx := context.Background()
	expectedPath := filepath.Join(home, ".herdr", "worktrees", filepath.Base(repo), "review-fix-the-login-crash")
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(dir, name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "<" + err.Error() + ">"
		}
		return string(b)
	}
	write(repo, "app.txt", "one\ntwo\n") // unstaged
	write(repo, "staged.txt", "staged\n")
	runPullGit(t, repo, "add", "staged.txt")
	write(repo, "notes/new.txt", "untracked\n")
	write(repo, ".gitignore", "build/\n")
	write(repo, "build/out.bin", "ignored\n")
	head := strings.TrimSpace(runPullGit(t, repo, "rev-parse", "HEAD"))

	snap, err := svc.SnapshotCheckout(ctx, nil, filepath.Join(repo, "notes"), "Fix the login crash")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Path != expectedPath || snap.Head != head || resolved(t, snap.Root) != resolved(t, repo) {
		t.Fatalf("snapshot %+v (expected %s, head %s)", snap, expectedPath, head)
	}
	for name, want := range map[string]string{"app.txt": "one\ntwo\n", "staged.txt": "staged\n", "notes/new.txt": "untracked\n", ".gitignore": "build/\n"} {
		if got := read(snap.Path, name); got != want {
			t.Errorf("%s in the copy = %q, want %q", name, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(snap.Path, "build", "out.bin")); !os.IsNotExist(err) {
		t.Errorf("an ignored file was copied: %v", err)
	}
	if b := strings.TrimSpace(runPullGit(t, snap.Path, "branch", "--show-current")); b != "" {
		t.Fatalf("the copy is on branch %q, not detached", b)
	}

	// The reviewer writes, commits and checks out in its copy: the agent's tree, branch and index stay as they were.
	write(snap.Path, "app.txt", "rewritten by the reviewer\n")
	write(snap.Path, "reviewer.txt", "scratch\n")
	runPullGit(t, snap.Path, "add", "-A")
	runPullGit(t, snap.Path, "commit", "-m", "reviewer scratch")
	if got := read(repo, "app.txt"); got != "one\ntwo\n" {
		t.Fatalf("the agent's file changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "reviewer.txt")); !os.IsNotExist(err) {
		t.Fatalf("the reviewer's file reached the agent's tree: %v", err)
	}
	if got := strings.TrimSpace(runPullGit(t, repo, "rev-parse", "HEAD")); got != head {
		t.Fatalf("the agent's HEAD moved: %s", got)
	}
	if got := strings.TrimSpace(runPullGit(t, repo, "diff", "--cached", "--name-only")); got != "staged.txt" {
		t.Fatalf("the agent's index changed: %q", got)
	}

	// A second copy gets a folder of its own.
	again, err := svc.SnapshotCheckout(ctx, nil, repo, "Fix the login crash")
	if err != nil || again.Path != snap.Path+"-2" {
		t.Fatalf("again: %+v %v", again, err)
	}

	// Removed (forced, it is dirty): gone, and the agent's tree untouched.
	if _, err := removeTestTree(t, svc, snap.Path, false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(snap.Path); !os.IsNotExist(err) {
		t.Fatalf("the copy is still there: %v", err)
	}
	if got := read(repo, "notes/new.txt"); got != "untracked\n" {
		t.Fatalf("the agent's untracked file: %q", got)
	}

	_, err = svc.SnapshotCheckout(ctx, nil, t.TempDir(), "x")
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != "not_a_repository" {
		t.Fatalf("not a repository: %v", err)
	}
}
