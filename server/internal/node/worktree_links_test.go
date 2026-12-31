//go:build !node_shard || node_extgate

package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// linkHome moves w onto a home reached through a link (as a container's /home/me is the host's /data/home/me): the
// node's home and every path the test passes it are spelled through the link, while git writes the links between a
// worktree and its repository with it resolved. It returns the resolved home.
func linkHome(t *testing.T, w *worktreeFixture) string {
	t.Helper()
	real := resolved(t, w.home)
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	w.n.home, w.n.dir = link, filepath.Join(link, ".persona")
	w.home, w.repo = link, filepath.Join(link, "proj")
	return real
}

// gitLinks are the two links of the linked worktree at dest: its .git file's gitdir, and the one back from the
// repository's admin folder.
func gitLinks(t *testing.T, dest string) (forward, back string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dest, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	forward = strings.TrimSpace(strings.TrimPrefix(string(b), "gitdir: "))
	admin := forward
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(dest, admin)
	}
	b, err = os.ReadFile(filepath.Join(admin, "gitdir"))
	if err != nil {
		t.Fatal(err)
	}
	return forward, strings.TrimSpace(string(b))
}

// assertHomeLinks: both links of dest are spelled through home, none through the resolved home, and git works there
// and still lists the worktree as a live one.
func assertHomeLinks(t *testing.T, home, real, repo, dest string) {
	t.Helper()
	forward, back := gitLinks(t, dest)
	for _, l := range []string{forward, back} {
		if !strings.HasPrefix(l, home+string(filepath.Separator)) || strings.HasPrefix(l, real+string(filepath.Separator)) {
			t.Errorf("link %q of %s is not spelled through the home %s (resolved %s)", l, dest, home, real)
		}
	}
	if back != filepath.Join(dest, ".git") {
		t.Errorf("repository's link back = %q, want %q", back, filepath.Join(dest, ".git"))
	}
	runPullGit(t, dest, "status", "--porcelain")
	if list := runPullGit(t, repo, "worktree", "list", "--porcelain"); strings.Contains(list, "prunable") {
		t.Errorf("the worktree reads as prunable:\n%s", list)
	}
}

// A task checkout made by git (herdr-core, or a host that makes none) on a linked home: git resolved the paths it wrote,
// and the node rewrites both links to the home's spelling a container's terminal has (#10365).
func TestWorktreeByGitWritesHomeSpelledLinks(t *testing.T) {
	w, _ := herdrCoreWorktreeNode(t)
	real := linkHome(t, &w)
	prep, err := request(t, w.n, "worktree.prepare", map[string]any{"cwd": w.repo})
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(str(prep["path"]), "task-x")
	if !strings.HasPrefix(dest, w.home+string(filepath.Separator)) {
		t.Fatalf("checkouts folder %q is not under the home's spelling", dest)
	}
	if _, err := request(t, w.n, "worktree.create", map[string]any{"cwd": w.repo, "branch": "task/x", "path": dest}); err != nil {
		t.Fatal(err)
	}
	assertHomeLinks(t, w.home, real, w.repo, dest)
}

// An Agent's own worktree (worktree.add) and a review copy get the same links.
func TestWorktreeAddAndReviewSnapshotWriteHomeSpelledLinks(t *testing.T) {
	w := worktreeNode(t)
	real := linkHome(t, &w)
	ctx := t.Context()
	added, err := w.n.worktreeAdd(ctx, "", w.repo, "", "Fix the login")
	if err != nil {
		t.Fatal(err)
	}
	assertHomeLinks(t, w.home, real, w.repo, added.Path)
	if err := os.WriteFile(filepath.Join(w.repo, "app.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := w.n.localWorkspace().SnapshotCheckout(ctx, nil, w.repo, "Review the login")
	if err != nil {
		t.Fatal(err)
	}
	assertHomeLinks(t, w.home, real, w.repo, snap.Path)
}

// worktree.prepare's branch lookup on a linked home: git lists a checkout made through the resolved spelling, and
// the node answers the checkouts folder's own spelling, says it is in that folder and makes its links portable (the
// repair of a leftover made before this change). The branch of the main checkout is not in that folder.
func TestWorktreePrepareBranchReportsCheckoutsSpelling(t *testing.T) {
	w := worktreeNode(t)
	real := linkHome(t, &w)
	prep, err := request(t, w.n, "worktree.prepare", map[string]any{"cwd": w.repo})
	if err != nil {
		t.Fatal(err)
	}
	checkouts := str(prep["path"])
	want := filepath.Join(checkouts, "task-todo-x")
	rest, _ := filepath.Rel(w.home, want)
	viaReal := filepath.Join(real, rest)
	if err := os.MkdirAll(filepath.Dir(viaReal), 0o755); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, filepath.Join(real, "proj"), "worktree", "add", "-b", "task/todo_x", "--", viaReal)

	got, err := request(t, w.n, "worktree.prepare", map[string]any{"cwd": w.repo, "branch": "task/todo_x"})
	if err != nil {
		t.Fatal(err)
	}
	existing, _ := got["existing"].(map[string]any)
	if str(existing["path"]) != want || existing["in_checkouts"] != true || str(existing["branch"]) != "task/todo_x" {
		t.Fatalf("existing = %v, want path %s in the checkouts folder", existing, want)
	}
	assertHomeLinks(t, w.home, real, w.repo, want)

	got, err = request(t, w.n, "worktree.prepare", map[string]any{"cwd": w.repo, "branch": "main"})
	if err != nil {
		t.Fatal(err)
	}
	existing, _ = got["existing"].(map[string]any)
	if str(existing["path"]) != w.repo || existing["in_checkouts"] == true {
		t.Fatalf("the main checkout = %v, want %s outside the checkouts folder", existing, w.repo)
	}
}

// workspace.resolve with terminal: the cwd is the home's own spelling of the directory, while its id stays the
// physical path; without terminal it is the physical path as before. (The hub folds the home's two spellings when it
// compares task folders.)
func TestWorkspaceResolveTerminalSpelling(t *testing.T) {
	home, real := linkedHome(t)
	if err := os.MkdirAll(filepath.Join(real, "src", "app"), 0o700); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home, state: newRecords()}
	for _, asked := range []string{"~/src/app", filepath.Join(real, "src", "app")} {
		w, err := n.localWorkspace().ResolveWorkspace(localWorkspaceHost{n}, asked, true)
		if err != nil || w.Cwd != filepath.Join(home, "src", "app") || w.ID != filepath.Join(real, "src", "app") {
			t.Fatalf("terminal resolve of %s = %+v, %v", asked, w, err)
		}
		if w, err = n.localWorkspace().ResolveWorkspace(localWorkspaceHost{n}, asked, false); err != nil || w.Cwd != filepath.Join(real, "src", "app") {
			t.Fatalf("plain resolve of %s = %+v, %v", asked, w, err)
		}
	}
	raw, err := n.handle(t.Context(), "workspace.resolve", []byte(`{"path":"~/src/app","terminal":true}`))
	if err != nil || raw.(proto.Workspace).Cwd != filepath.Join(home, "src", "app") {
		t.Fatalf("resolve RPC = %+v, %v", raw, err)
	}
}

// realSpelledLinks: both links of dest name the resolved home, as git wrote them before the node made them portable.
func realSpelledLinks(t *testing.T, real, dest string) bool {
	t.Helper()
	forward, back := gitLinks(t, dest)
	return strings.HasPrefix(forward, real+string(filepath.Separator)) && strings.HasPrefix(back, real+string(filepath.Separator))
}

// workspace.resolve for a terminal in a checkout git made before (or a folder inside it) makes its links portable; a
// plain resolve leaves the files alone.
func TestWorkspaceResolveTerminalMakesWorktreeLinksPortable(t *testing.T) {
	w := worktreeNode(t)
	real := linkHome(t, &w)
	at := filepath.Join(real, "trees", "old")
	runPullGit(t, filepath.Join(real, "proj"), "worktree", "add", "-b", "old", "--", at)
	mkdir(t, filepath.Join(at, "sub"))
	if _, err := w.n.localWorkspace().ResolveWorkspace(localWorkspaceHost{w.n}, "~/trees/old/sub", false); err != nil || !realSpelledLinks(t, real, at) {
		t.Fatalf("a plain resolve changed the links (or failed: %v)", err)
	}
	got, err := w.n.localWorkspace().ResolveWorkspace(localWorkspaceHost{w.n}, "~/trees/old/sub", true)
	if err != nil || got.Cwd != filepath.Join(w.home, "trees", "old", "sub") {
		t.Fatalf("terminal resolve = %+v, %v", got, err)
	}
	assertHomeLinks(t, w.home, real, w.repo, filepath.Join(w.home, "trees", "old"))
	// The main checkout's .git is a folder: nothing to rewrite, and the resolve still answers.
	if got, err := w.n.localWorkspace().ResolveWorkspace(localWorkspaceHost{w.n}, "~/proj", true); err != nil || got.Cwd != w.repo {
		t.Fatalf("terminal resolve of the main checkout = %+v, %v", got, err)
	}
}
